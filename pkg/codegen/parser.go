// Copyright 2025 DoorDash, Inc.
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software distributed under the License is distributed on an "AS IS" BASIS, WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied. See the License for the specific language governing permissions and limitations under the License.

package codegen

import (
	"bufio"
	"bytes"
	"embed"
	"fmt"
	"go/format"
	"log/slog"
	"os"
	"slices"
	"sort"
	"strings"
	"text/template"

	v3high "github.com/pb33f/libopenapi/datamodel/high/v3"

	"github.com/iancoleman/strcase"
	"golang.org/x/tools/imports"
)

// Embed the templates directory
//
//go:embed templates
var templates embed.FS

// GeneratedCode is a map of file names to generated code content.
// Scaffold files (service, middleware, server/main) are prefixed with "scaffold:" in the key.
type GeneratedCode map[string]string

// GetCombined returns the combined single-file output (the "all" key).
func (g GeneratedCode) GetCombined() string {
	return g["all"]
}

// scaffoldPrefix is the prefix used to identify scaffold files in GeneratedCode.
const scaffoldPrefix = "scaffold:"

// IsScaffoldFile returns true if the file name indicates a scaffold file.
func IsScaffoldFile(name string) bool {
	return strings.HasPrefix(name, scaffoldPrefix)
}

// ScaffoldFileName returns the actual file name without the scaffold prefix.
func ScaffoldFileName(name string) string {
	return strings.TrimPrefix(name, scaffoldPrefix)
}

// Parser uses the provided ParseContext to generate Go code for the API.
type Parser struct {
	tpl *template.Template
	ctx *ParseContext
	cfg Configuration
}

type ParseOptions struct {
	OmitDescription        bool
	DefaultIntType         string
	FreeFormSchemaType     string
	AlwaysPrefixEnumValues bool
	AdditionalTags         []string
	SkipValidation         bool

	// ClientStreaming gates sequential-response detection. Off means no
	// per-frame item types and an empty ResponseDefinition.Streams, so output
	// is bit-for-bit what it was before streaming support existed.
	ClientStreaming bool

	// ClientWithResponse resolves the `default` response next to explicit
	// error codes, which only the envelope client consumes. Off means no type
	// generated for it there, so output is unchanged without the envelope.
	ClientWithResponse bool

	// ErrorMapping maps response type names to the field that should be used
	// for the Error() method. When a response type has error mapping configured,
	// it cannot be an alias (aliases don't support methods).
	ErrorMapping map[string]string

	// runtime options
	typeTracker  *TypeTracker
	reference    string
	path         []string
	specLocation SpecLocation

	// Track visited schema paths to prevent infinite recursion
	visited map[string]bool

	// imports collects the packages the generated Go types refer to, so only
	// the ones in use are imported. Like visited, every copy of the options shares it.
	imports importMap

	// unimported collects, by package name, the schemas whose x-go-type names a package
	// without giving an x-go-type-import. Every copy of the options shares it too.
	unimported map[string][]string

	// model is the high-level OpenAPI model, used to resolve $ref to mutated schemas
	// instead of following stale low-level references
	model *v3high.Document
}

func (o ParseOptions) WithReference(reference string) ParseOptions {
	o.reference = reference
	return o
}

func (o ParseOptions) WithPath(path []string) ParseOptions {
	o.path = slices.Clone(path)
	return o
}

func (o ParseOptions) WithSpecLocation(specLocation SpecLocation) ParseOptions {
	o.specLocation = specLocation
	return o
}

// addImport records a package that a generated Go type refers to.
// Options built without a registry, as the unit tests do, record nothing.
func (o ParseOptions) addImport(gi goImport) {
	if o.imports != nil {
		o.imports[gi.String()] = gi
	}
}

// addUnimported records the packages an x-go-type value names, for a schema that gives no x-go-type-import.
// Options built without a registry record nothing.
func (o ParseOptions) addUnimported(goType string) {
	if o.unimported == nil {
		return
	}

	for _, name := range goTypePackages(goType) {
		o.unimported[name] = append(o.unimported[name], strings.Join(o.path, "."))
	}
}

type EnumContext struct {
	Enums       []EnumDefinition
	Imports     []string
	Config      Configuration
	WithHeader  bool
	TypeTracker *TypeTracker
}

// TplTypeContext is the context passed to templates to generate code for type definitions.
type TplTypeContext struct {
	Types []TypeDefinition

	// Map of type names to schemas for cross-referencing
	TypeSchemaMap  map[string]GoSchema
	Imports        []string
	SpecLocation   string
	Config         Configuration
	WithHeader     bool
	ResponseErrors map[string]bool
	TypeTracker    *TypeTracker
}

// TplOperationsContext is the context passed to templates to generate client code.
type TplOperationsContext struct {
	Operations    []OperationDefinition
	Imports       []string
	Config        Configuration
	WithHeader    bool
	ServerOptions *ServerOptions
	PackageName   string

	// ErrorConstructors holds the error types that have a generated New<Type>(message string) constructor.
	ErrorConstructors map[string]bool
}

// TplClientTestsContext is the data for client-tests.tmpl.
type TplClientTestsContext struct {
	Cases  []ClientTestCase
	Config Configuration
}

// NewParser creates a new Parser with the provided ParseConfig and ParseContext.
func NewParser(cfg Configuration, ctx *ParseContext) (*Parser, error) {
	cfg = cfg.WithDefaults()
	cfg.ErrorMapping = applicableErrorMapping(cfg.ErrorMapping, ctx)

	tpl, err := loadTemplates(cfg)
	if err != nil {
		return nil, fmt.Errorf("loading templates: %w", err)
	}

	// load user-provided templates. Will Override built-in versions.
	for name, tplContents := range cfg.UserTemplates {
		userTpl := tpl.New(name)

		txt, err := getUserTemplateText(tplContents)
		if err != nil {
			return nil, fmt.Errorf("error loading user-provided template %q: %w", name, err)
		}

		_, err = userTpl.Parse(txt)
		if err != nil {
			return nil, fmt.Errorf("error parsing user-provided template %q: %w", name, err)
		}
	}

	return &Parser{
		tpl: tpl,
		ctx: ctx,
		cfg: cfg,
	}, nil
}

// Parse generates Go code for the API using the provided ParseContext.
// It returns a map of generated code for each type of definition.
func (p *Parser) Parse() (GeneratedCode, error) {
	typesOut := make(map[string]string)
	scaffoldOut := make(map[string]string)

	useSingleFile := p.cfg.Output != nil && p.cfg.Output.UseSingleFile
	withHeader := !useSingleFile
	typeSchemaMap := buildTypeSchemaMap(p.ctx)

	// Bind the real models-package qualifier now that typeSchemaMap - the
	// set of type names the models run would emit for this spec - is known.
	// A nil/empty alias keeps modelType/modelsPrefix as no-ops, so output is
	// unchanged when models-package isn't configured.
	var modelsPackageAlias string
	if p.cfg.Generate.Handler != nil && p.cfg.Generate.Handler.ModelsPackage != nil {
		modelsPackageAlias = p.cfg.Generate.Handler.ModelsPackage.Alias
	}
	p.tpl.Funcs(newModelsQualifier(modelsPackageAlias, typeSchemaMap).funcMap())

	// Only generate models if Models is not explicitly false
	shouldGenerateModels := p.cfg.Generate == nil || p.cfg.Generate.Models == nil || *p.cfg.Generate.Models
	if useSingleFile {
		out, err := p.ParseTemplates([]string{"header-inc.tmpl"}, EnumContext{
			Imports:    p.ctx.Imports,
			Config:     p.cfg,
			WithHeader: true,
		})
		if err != nil {
			return nil, fmt.Errorf("error generating code for header: %w", err)
		}
		typesOut["header"] = out

		// Generate validator declaration for single file mode (only if generating models)
		if shouldGenerateModels && !p.cfg.Generate.Validation.Skip {
			out, err := p.ParseTemplates([]string{"common.tmpl"}, EnumContext{
				Imports:    p.ctx.Imports,
				Config:     p.cfg,
				WithHeader: false,
			})
			if err != nil {
				return nil, fmt.Errorf("error generating code for validator: %w", err)
			}
			typesOut["validator"] = out
		}
	}

	// When envelope generation is on, pre-compute the wrapper and per-status
	// header type names once so they're stable across every emission step
	// (response types append, client-with-response template, etc.).
	if p.cfg.Generate.ClientWithResponse {
		assignWithResponseTypeNames(p.ctx.Operations, p.ctx.TypeTracker)
	}

	if p.cfg.Generate.ClientStreaming {
		assignStreamMethodNames(p.ctx.Operations, p.ctx.TypeTracker)
	}

	if p.cfg.Generate.Client || p.cfg.Generate.ClientWithResponse {
		opsCtx := &TplOperationsContext{
			Operations: p.ctx.Operations,
			Imports:    p.ctx.Imports,
			Config:     p.cfg,
			WithHeader: withHeader,
		}
		// client-options runs whenever any client style is enabled - the
		// envelope function calls into RequestOptions just like the classic
		// client does.
		tmpls := []string{"client-options"}
		if p.cfg.Generate.Client {
			tmpls = append(tmpls, "client")
		}
		if p.cfg.Generate.ClientWithResponse {
			tmpls = append(tmpls, "client-with-response")
		}
		if p.cfg.Generate.ClientStreaming {
			tmpls = append(tmpls, "client-stream")
		}
		for _, tmpl := range tmpls {
			out, err := p.ParseTemplates([]string{tmpl + ".tmpl"}, opsCtx)
			if err != nil {
				return nil, fmt.Errorf("error generating code for %s: %w", tmpl, err)
			}
			formatted := out
			if !useSingleFile {
				formatted, err = p.formatCode(out)
				if err != nil {
					return nil, err
				}
			}
			typesOut[strcase.ToSnake(tmpl)] = formatted
		}
	}

	// Contract tests are their own file in both output modes: test code can't
	// be part of the combined single-file output.
	var clientTests string
	if p.cfg.Generate.ClientTests {
		cases, err := buildClientTestCases(p.ctx.Operations, typeSchemaMap)
		if err != nil {
			return nil, err
		}
		out, err := p.ParseTemplates([]string{"client-tests.tmpl"}, &TplClientTestsContext{
			Cases:  cases,
			Config: p.cfg,
		})
		if err != nil {
			return nil, fmt.Errorf("error generating code for client tests: %w", err)
		}
		clientTests, err = p.formatCode(out)
		if err != nil {
			return nil, fmt.Errorf("error formatting client tests: %w", err)
		}
	}

	// Generate handler code if handler generation is enabled
	if p.cfg.Generate.Handler != nil {
		if err := p.cfg.Generate.Handler.Validate(); err != nil {
			return nil, fmt.Errorf("invalid handler options: %w", err)
		}
		// Determine which templates to use based on handler kind
		handlerKind := p.cfg.Generate.Handler.Kind

		// Filter out conflicting routes for frameworks that don't support ambiguous patterns
		ops := filterRouteConflicts(p.ctx.Operations, handlerKind)

		opsCtx := &TplOperationsContext{
			Operations:        ops,
			Imports:           p.ctx.Imports,
			Config:            p.cfg,
			WithHeader:        withHeader,
			ErrorConstructors: errorConstructors(p.cfg.ErrorMapping, typeSchemaMap),
		}
		templatePrefix := "handler/" + string(handlerKind) + "/"
		sharedPrefix := "handler/"

		// Generate handler files
		if useSingleFile {
			// In single-file mode, use the router-specific template which includes all shared templates
			out, err := p.ParseTemplates([]string{templatePrefix + "handler.tmpl"}, opsCtx)
			if err != nil {
				return nil, fmt.Errorf("error generating code for handler: %w", err)
			}
			typesOut["handler"] = out
		} else {
			// In multi-file mode, generate separate files from shared templates
			for _, tmpl := range []string{"errors", "adapter", "router"} {
				out, err := p.ParseTemplates([]string{sharedPrefix + tmpl + ".tmpl"}, opsCtx)
				if err != nil {
					return nil, fmt.Errorf("error generating code for %s: %w", tmpl, err)
				}
				formatted, err := p.formatCode(out)
				if err != nil {
					return nil, err
				}
				typesOut[strcase.ToSnake(tmpl)] = formatted
			}
		}

		// Generate shared templates (router-agnostic) - these are regenerated files
		for _, tmpl := range []string{"response-data", "service-options"} {
			out, err := p.ParseTemplates([]string{sharedPrefix + tmpl + ".tmpl"}, opsCtx)
			if err != nil {
				return nil, fmt.Errorf("error generating code for %s: %w", tmpl, err)
			}
			formatted := out
			if !useSingleFile {
				formatted, err = p.formatCode(out)
				if err != nil {
					return nil, fmt.Errorf("error formatting %s: %w", tmpl, err)
				}
			}
			typesOut[strcase.ToSnake(tmpl)] = formatted
		}

		// Resolve scaffold output once for service and middleware
		scaffoldOutput := p.cfg.Generate.Handler.ResolveScaffoldOutput(p.cfg.Output)
		scaffoldPackage := scaffoldOutput.Package
		if scaffoldPackage == "" {
			scaffoldPackage = p.cfg.PackageName
		}

		// Generate middleware if enabled - scaffolded file
		if p.cfg.Generate.Handler.Middleware != nil {
			middlewareCtx := &TplOperationsContext{
				Operations:  ops,
				Imports:     p.ctx.Imports,
				Config:      p.cfg,
				WithHeader:  withHeader,
				PackageName: scaffoldPackage,
			}
			middlewareTmpl := templatePrefix + "middleware.tmpl"
			middlewareOut, err := p.ParseTemplates([]string{middlewareTmpl}, middlewareCtx)
			if err != nil {
				// Fall back to shared middleware template
				middlewareOut, err = p.ParseTemplates([]string{sharedPrefix + "middleware.tmpl"}, middlewareCtx)
				if err != nil {
					return nil, fmt.Errorf("error generating code for middleware: %w", err)
				}
			}
			// Scaffold files are always separate files, so always format them
			formattedMiddleware, err := p.formatCode(middlewareOut)
			if err != nil {
				return nil, fmt.Errorf("error formatting middleware: %w", err)
			}

			// Use directory path as key if scaffold has different output directory
			middlewareKey := "middleware"
			if scaffoldOutput.Directory != "" && scaffoldOutput.Directory != p.cfg.Output.Directory {
				middlewareKey = scaffoldOutput.Directory + "/middleware"
			}
			scaffoldOut[middlewareKey] = formattedMiddleware
		}

		// Generate service implementation stub if enabled - scaffolded file
		if p.cfg.Generate.Handler.Service != nil {
			serviceCtx := &TplOperationsContext{
				Operations:  ops,
				Imports:     p.ctx.Imports,
				Config:      p.cfg,
				WithHeader:  withHeader,
				PackageName: scaffoldPackage,
			}
			out, err := p.ParseTemplates([]string{sharedPrefix + "service.tmpl"}, serviceCtx)
			if err != nil {
				return GeneratedCode{}, fmt.Errorf("error generating code for handler implementation: %w", err)
			}

			// Scaffold files are always separate files, so always format them
			formatted, err := p.formatCode(out)
			if err != nil {
				return nil, fmt.Errorf("error formatting service: %w", err)
			}

			// Use directory path as key if scaffold has different output directory
			serviceKey := "service"
			if scaffoldOutput.Directory != "" && scaffoldOutput.Directory != p.cfg.Output.Directory {
				serviceKey = scaffoldOutput.Directory + "/service"
			}
			scaffoldOut[serviceKey] = formatted
		} else {
			slog.Info("service.go scaffold not generated. To generate, add 'service: {}' under 'generate.handler' in your config")
		}

		// Generate server main.go if server generation is enabled - scaffolded file
		if p.cfg.Generate.Handler.Server != nil {
			serverOpts := p.cfg.Generate.Handler.Server.WithDefaults()
			if err := serverOpts.Validate(); err != nil {
				return nil, fmt.Errorf("invalid server options: %w", err)
			}
			serverOutput := p.cfg.Generate.Handler.ResolveServerOutput()
			serverCtx := &TplOperationsContext{
				Operations:    ops,
				Imports:       p.ctx.Imports,
				Config:        p.cfg,
				WithHeader:    withHeader,
				ServerOptions: &serverOpts,
				PackageName:   serverOutput.Package,
			}

			// Try framework-specific server template first, fall back to shared
			serverTmpl := templatePrefix + "server.tmpl"
			out, err := p.ParseTemplates([]string{serverTmpl}, serverCtx)
			if err != nil {
				// Fall back to shared server template
				out, err = p.ParseTemplates([]string{sharedPrefix + "server.tmpl"}, serverCtx)
				if err != nil {
					return nil, fmt.Errorf("error generating code for server: %w", err)
				}
			}

			formatted, err := p.formatCode(out)
			if err != nil {
				return nil, fmt.Errorf("error formatting server: %w", err)
			}
			scaffoldOut[serverOutput.Directory+"/main"] = formatted
		}
	}

	// Generate MCP server tools if MCP server generation is enabled
	if p.cfg.Generate.MCPServer != nil {
		if !p.cfg.Generate.Client {
			return nil, fmt.Errorf("MCP server generation requires client generation to be enabled (set generate.client: true)")
		}
		opsCtx := &TplOperationsContext{
			Operations: p.ctx.Operations,
			Imports:    p.ctx.Imports,
			Config:     p.cfg,
			WithHeader: withHeader,
		}
		out, err := p.ParseTemplates([]string{"mcp/tools.tmpl"}, opsCtx)
		if err != nil {
			return nil, fmt.Errorf("error generating code for MCP tools: %w", err)
		}
		formatted := out
		if !useSingleFile {
			formatted, err = p.formatCode(out)
			if err != nil {
				return nil, fmt.Errorf("error formatting MCP tools: %w", err)
			}
		}
		typesOut["mcp_tools"] = formatted
	}

	// Generate validator file if validation is not skipped, not using single file, and generating models
	if shouldGenerateModels && !useSingleFile && !p.cfg.Generate.Validation.Skip {
		out, err := p.ParseTemplates([]string{"common.tmpl"}, EnumContext{
			Imports:    p.ctx.Imports,
			Config:     p.cfg,
			WithHeader: withHeader,
		})
		if err != nil {
			return nil, fmt.Errorf("error generating code for validator: %w", err)
		}
		formatted, err := p.formatCode(out)
		if err != nil {
			return nil, err
		}
		typesOut["common"] = formatted
	}
	if shouldGenerateModels && len(p.ctx.Enums) > 0 {
		out, err := p.ParseTemplates([]string{"enums.tmpl"}, EnumContext{
			Enums:       p.ctx.Enums,
			Imports:     p.ctx.Imports,
			Config:      p.cfg,
			WithHeader:  withHeader,
			TypeTracker: p.ctx.TypeTracker,
		})
		if err != nil {
			return nil, fmt.Errorf("error generating code for type enums: %w", err)
		}
		formatted := out
		if !useSingleFile {
			formatted, err = p.formatCode(out)
			if err != nil {
				return nil, err
			}
		}
		typesOut["enums"] = formatted
	}

	responseErrs := make(map[string]bool)
	for _, respErr := range p.ctx.ResponseErrors {
		responseErrs[respErr] = true
	}

	// Only generate model types if Models is not explicitly false
	if shouldGenerateModels {
		for sl, tds := range p.ctx.TypeDefinitions {
			if len(tds) == 0 {
				continue
			}
			typesCtx := &TplTypeContext{
				Types:          tds,
				TypeSchemaMap:  typeSchemaMap,
				SpecLocation:   string(sl),
				Imports:        p.ctx.Imports,
				Config:         p.cfg,
				WithHeader:     withHeader,
				ResponseErrors: responseErrs,
				TypeTracker:    p.ctx.TypeTracker,
			}
			out, err := p.ParseTemplates([]string{"types.tmpl"}, typesCtx)
			if err != nil {
				return nil, fmt.Errorf("error generating code for %s type definitions: %w", sl, err)
			}
			formatted := out
			if !useSingleFile {
				formatted, err = p.formatCode(out)
				if err != nil {
					return nil, err
				}
			}
			typesOut[getSpecLocationOutName(sl)] = formatted
		}

		// When envelope client generation is on, emit the wrapper struct and
		// per-status header structs into responses.go so they sit alongside
		// the body type aliases they reference. goimports adds net/http on
		// format. If the spec produced no other SpecLocationResponse types
		// (e.g. operations only reference component schemas), the responses
		// file may not exist yet - seed it with a package-decl header in
		// multi-file mode so my types-only append produces compilable Go.
		if p.cfg.Generate.ClientWithResponse {
			respKey := getSpecLocationOutName(SpecLocationResponse)
			if _, ok := typesOut[respKey]; !ok {
				if useSingleFile {
					typesOut[respKey] = ""
				} else {
					seedCtx := &TplTypeContext{
						Types:          nil,
						TypeSchemaMap:  typeSchemaMap,
						SpecLocation:   string(SpecLocationResponse),
						Imports:        p.ctx.Imports,
						Config:         p.cfg,
						WithHeader:     withHeader,
						ResponseErrors: responseErrs,
						TypeTracker:    p.ctx.TypeTracker,
					}
					seed, err := p.ParseTemplates([]string{"types.tmpl"}, seedCtx)
					if err != nil {
						return nil, fmt.Errorf("error seeding responses.go for envelope: %w", err)
					}
					typesOut[respKey] = seed
				}
			}

			opsCtx := &TplOperationsContext{
				Operations: p.ctx.Operations,
				Imports:    p.ctx.Imports,
				Config:     p.cfg,
				WithHeader: false,
			}
			extra, err := p.ParseTemplates([]string{"client-with-response-types.tmpl"}, opsCtx)
			if err != nil {
				return nil, fmt.Errorf("error generating envelope response types: %w", err)
			}

			combined := typesOut[respKey] + "\n" + extra
			if !useSingleFile {
				combined, err = p.formatCode(combined)
				if err != nil {
					return nil, fmt.Errorf("error formatting responses.go after envelope append: %w", err)
				}
			}
			typesOut[respKey] = combined
		}

		if len(p.ctx.UnionTypes) > 0 {
			out, err := p.ParseTemplates([]string{"types.tmpl", "union.tmpl"}, &TplTypeContext{
				Types:          p.ctx.UnionTypes,
				TypeSchemaMap:  typeSchemaMap,
				SpecLocation:   "union",
				Imports:        p.ctx.Imports,
				Config:         p.cfg,
				WithHeader:     withHeader,
				ResponseErrors: responseErrs,
				TypeTracker:    p.ctx.TypeTracker,
			})
			if err != nil {
				return nil, fmt.Errorf("error generating code for union types: %w", err)
			}
			formatted := out
			if !useSingleFile {
				formatted, err = p.formatCode(out)
				if err != nil {
					return nil, err
				}
			}
			typesOut["unions"] = formatted
		}
	}

	if useSingleFile {
		res := ""
		if header, ok := typesOut["header"]; ok {
			res += header + "\n"
			delete(typesOut, "header")
		}

		// sort the types out by name
		typeNames := make([]string, 0, len(typesOut))
		for name := range typesOut {
			typeNames = append(typeNames, name)
		}

		sort.Strings(typeNames)

		for _, name := range typeNames {
			code, ok := typesOut[name]
			if !ok {
				continue
			}
			res += code + "\n"
		}

		formatted, err := p.formatCode(res)
		if err != nil {
			println(res)
			return nil, err
		}
		typesOut = map[string]string{"all": formatted}
	}

	if clientTests != "" {
		typesOut[clientTestsFileName] = clientTests
	}

	// Merge scaffold files into the main map with prefix
	for name, content := range scaffoldOut {
		typesOut[scaffoldPrefix+name] = content
	}

	return typesOut, nil
}

// ParseTemplates parses provided templates with the given data and returns the generated code.
func (p *Parser) ParseTemplates(templates []string, data any) (string, error) {
	var generatedTemplates []string
	for _, tmpl := range templates {
		var buf bytes.Buffer
		w := bufio.NewWriter(&buf)

		if err := p.tpl.ExecuteTemplate(w, tmpl, data); err != nil {
			return "", fmt.Errorf("error generating %s: %s", tmpl, err)
		}
		if err := w.Flush(); err != nil {
			return "", fmt.Errorf("error flushing output buffer for %s: %s", tmpl, err)
		}
		generatedTemplates = append(generatedTemplates, buf.String())
	}

	return strings.Join(generatedTemplates, "\n"), nil
}

// formatCode formats the provided Go code, respecting the skip-fmt config option.
// When skip-fmt is true, only sanitization is performed (skips import optimization and gofmt).
func (p *Parser) formatCode(src string) (string, error) {
	src = strings.Trim(src, "\n") + "\n"
	if src == "\n" || src == "" {
		return src, nil
	}

	// remove any byte-order-marks which break Go-Code
	// See: https://groups.google.com/forum/#!topic/golang-nuts/OToNIPdfkks
	src = strings.ReplaceAll(src, "\uFEFF", "")

	if p.cfg.Output != nil && p.cfg.Output.SkipFmt {
		return src, nil
	}

	return FormatCode(src)
}

// FormatCode formats the provided Go code by optimizing imports and running gofmt.
func FormatCode(src string) (string, error) {
	res, err := imports.Process("gen.go", []byte(src), nil)
	if err != nil {
		return "", fmt.Errorf("error optimizing imports: %w", err)
	}

	res, err = format.Source(res)
	if err != nil {
		return "", fmt.Errorf("error formatting code: %w", err)
	}

	return string(res), nil
}

func loadTemplates(cfg Configuration) (*template.Template, error) {
	tpl := template.New("templates").Funcs(TemplateFunctions)

	// Load templates from specific directories in order:
	// 1. Root templates (templates/*.tmpl)
	// 2. Handler shared templates (templates/handler/*.tmpl)
	// 3. Selected framework templates (templates/handler/{kind}/*.tmpl)
	dirs := []string{
		"templates",
		"templates/handler",
	}

	// Add framework-specific directory if handler is configured
	if cfg.Generate != nil && cfg.Generate.Handler != nil && cfg.Generate.Handler.Kind != "" {
		dirs = append(dirs, "templates/handler/"+string(cfg.Generate.Handler.Kind))
	}

	// Add MCP templates directory if MCP server is configured
	if cfg.Generate != nil && cfg.Generate.MCPServer != nil {
		dirs = append(dirs, "templates/mcp")
	}

	for _, dir := range dirs {
		entries, err := templates.ReadDir(dir)
		if err != nil {
			// Skip if directory doesn't exist
			continue
		}

		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}

			path := dir + "/" + entry.Name()
			buf, err := templates.ReadFile(path)
			if err != nil {
				return nil, fmt.Errorf("error reading file '%s': %w", path, err)
			}

			templateName := strings.TrimPrefix(path, "templates/")
			tmpl := tpl.New(templateName)
			_, err = tmpl.Parse(string(buf))
			if err != nil {
				return nil, fmt.Errorf("parsing template '%s': %w", path, err)
			}
		}
	}

	return tpl, nil
}

func getSpecLocationOutName(specLocation SpecLocation) string {
	switch specLocation {
	case SpecLocationPath:
		return "paths"
	case SpecLocationQuery:
		return "queries"
	case SpecLocationHeader:
		return "headers"
	case SpecLocationBody:
		return "payloads"
	case SpecLocationResponse:
		return "responses"
	case SpecLocationSchema:
		return "types"
	case SpecLocationUnion:
		return "unions"
	case SpecLocationWebhook:
		return "webhooks"
	default:
		return string(specLocation)
	}
}

// buildTypeSchemaMap maps type names to schemas for cross-referencing.
func buildTypeSchemaMap(ctx *ParseContext) map[string]GoSchema {
	res := make(map[string]GoSchema)
	for _, tds := range ctx.TypeDefinitions {
		for _, td := range tds {
			res[td.Name] = td.Schema
		}
	}
	for _, td := range ctx.UnionTypes {
		res[td.Name] = td.Schema
	}
	return res
}

// getUserTemplateText attempts to retrieve the template text from a passed string or file..
func getUserTemplateText(inputData string) (template string, err error) {
	// if the input data is more than one line, assume its a template and return that data.
	if strings.Contains(inputData, "\n") {
		return inputData, nil
	}

	// load data from file
	// #nosec G304 -- CLI tool intentionally reads user-specified template files
	data, err := os.ReadFile(inputData)
	// return data if found and loaded
	if err == nil {
		return string(data), nil
	}

	// check for non "not found" errors
	if !os.IsNotExist(err) {
		return "", fmt.Errorf("failed to open file %s: %w", inputData, err)
	}

	return string(data), nil
}

// filterRouteConflicts removes operations with route patterns that would conflict.
// Filters applied:
// - Duplicate param names (e.g., /teams/{id}/members/{id}) - all frameworks
// - Ambiguous patterns (e.g., /{a}/b vs /a/{b}) - std-http only
func filterRouteConflicts(ops []OperationDefinition, kind HandlerKind) []OperationDefinition {
	framework := string(kind)

	// Filter duplicates (all frameworks)
	result := make([]OperationDefinition, 0, len(ops))
	for _, op := range ops {
		if hasDuplicateParamNames(op.Path) {
			slog.Warn(framework+": skipping route with duplicate param names",
				"path", op.Method+" "+op.Path)
			continue
		}
		result = append(result, op)
	}

	// Filter ambiguous patterns (std-http only)
	if kind == HandlerKindStdHTTP {
		result = filterAmbiguousRoutes(result, framework)
	}

	return result
}

// filterAmbiguousRoutes removes operations with ambiguous route patterns.
// Only needed for Go 1.22+ ServeMux which rejects ambiguous patterns.
func filterAmbiguousRoutes(ops []OperationDefinition, framework string) []OperationDefinition {
	type patternInfo struct {
		op       OperationDefinition
		segments []string
	}

	patterns := make([]patternInfo, 0, len(ops))
	for _, op := range ops {
		path := strings.ReplaceAll(op.Path, "/**", "/{path...}")
		segments := strings.Split(strings.Trim(path, "/"), "/")
		patterns = append(patterns, patternInfo{op: op, segments: segments})
	}

	conflicts := make(map[int]bool)
	for i := 0; i < len(patterns); i++ {
		for j := i + 1; j < len(patterns); j++ {
			if patterns[i].op.Method != patterns[j].op.Method {
				continue
			}
			if hasRouteConflict(patterns[i].segments, patterns[j].segments) {
				conflicts[j] = true
				slog.Warn(framework+": skipping conflicting route",
					"skipped", patterns[j].op.Method+" "+patterns[j].op.Path,
					"conflicts_with", patterns[i].op.Method+" "+patterns[i].op.Path)
			}
		}
	}

	result := make([]OperationDefinition, 0, len(patterns)-len(conflicts))
	for i, p := range patterns {
		if !conflicts[i] {
			result = append(result, p.op)
		}
	}
	return result
}

// hasDuplicateParamNames checks if a path has duplicate parameter names.
// e.g., /teams/{id}/members/{id} has duplicate "id" param.
func hasDuplicateParamNames(path string) bool {
	seen := make(map[string]bool)
	segments := strings.Split(path, "/")
	for _, seg := range segments {
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
			// Extract param name (handle {param} and {param:type} formats)
			paramName := strings.TrimPrefix(seg, "{")
			paramName = strings.TrimSuffix(paramName, "}")
			if idx := strings.Index(paramName, ":"); idx != -1 {
				paramName = paramName[:idx]
			}
			if seen[paramName] {
				return true
			}
			seen[paramName] = true
		}
	}
	return false
}

// hasRouteConflict checks if two route patterns would conflict.
// Patterns conflict if they could match the same path but neither is more specific.
func hasRouteConflict(a, b []string) bool {
	// Different segment counts with no wildcards can't conflict
	if len(a) != len(b) {
		// Unless one has a catch-all wildcard
		aHasCatchAll := len(a) > 0 && strings.HasSuffix(a[len(a)-1], "...}")
		bHasCatchAll := len(b) > 0 && strings.HasSuffix(b[len(b)-1], "...}")
		if !aHasCatchAll && !bHasCatchAll {
			return false
		}
	}

	// Check each segment pair
	for i := 0; i < len(a) && i < len(b); i++ {
		aIsWildcard := strings.HasPrefix(a[i], "{")
		bIsWildcard := strings.HasPrefix(b[i], "{")

		if !aIsWildcard && !bIsWildcard {
			// Both literal - must match exactly to potentially conflict
			if a[i] != b[i] {
				return false
			}
		} else if aIsWildcard != bIsWildcard {
			// One wildcard, one literal - this is a potential conflict
			// e.g., /queues/{id}/position vs /queues/functions/{id}
			// They conflict because /queues/functions/position matches both
			continue
		}
		// Both wildcards - continue checking
	}

	return true
}
