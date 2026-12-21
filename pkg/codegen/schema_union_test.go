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
	"os"
	"strings"
	"testing"

	"github.com/pb33f/libopenapi/datamodel/high/base"
	v3 "github.com/pb33f/libopenapi/datamodel/high/v3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func loadUnionDocument(t *testing.T) v3.Document {
	t.Helper()
	content, err := os.ReadFile("testdata/unions.yml")
	require.NoError(t, err)

	srcDoc, err := LoadDocumentFromContents(content)
	require.NoError(t, err)

	v3Model, err := srcDoc.BuildV3Model()
	if err != nil {
		t.Fatalf("error building model: %v", err)
	}

	return v3Model.Model
}

func getOperationResponse(t *testing.T, doc v3.Document, path, method string) *base.SchemaProxy {
	t.Helper()
	pathItem := doc.Paths.PathItems.Value(path)
	require.NotNil(t, pathItem, "Path item not found for path: %s", path)

	op := pathItem.GetOperations().Value(method)
	require.NotNil(t, op, "Operation not found for method: %s", method)

	resp := op.Responses.Codes.Value("200")
	require.NotNil(t, resp, "Response not found for status code: 200")

	mediaType := resp.Content.Value("application/json")
	require.NotNil(t, mediaType, "Media type not found for content type: application/json")

	return mediaType.Schema
}

func TestGenerateGoSchema_generateUnion(t *testing.T) {
	t.Run("one-of 1 possible values produces no union", func(t *testing.T) {
		doc := loadUnionDocument(t)
		getUser := getOperationResponse(t, doc, "/one-of-1", "get")

		// Use a path that doesn't match the referenced schema name to avoid self-reference detection
		res, err := GenerateGoSchema(getUser, ParseOptions{typeTracker: newTypeTracker()}.WithPath([]string{"GetUserResponse"}))
		require.NoError(t, err)

		// With single element oneOf, it should just return the User type directly
		assert.Equal(t, "User", res.GoType)
		assert.True(t, res.DefineViaAlias)
		assert.Nil(t, res.UnionElements)
		assert.Equal(t, 0, len(res.AdditionalTypes))
	})

	t.Run("one-of 2 possible values", func(t *testing.T) {
		doc := loadUnionDocument(t)
		getUser := getOperationResponse(t, doc, "/one-of-2", "get")

		res, err := GenerateGoSchema(getUser, ParseOptions{typeTracker: newTypeTracker()}.WithPath([]string{"User"}))
		require.NoError(t, err)

		assert.Equal(t, "struct {\n    User_OneOf *User_OneOf`json:\"-\"`\n}", res.GoType)
		assert.Equal(t, 1, len(res.AdditionalTypes))
		assert.Equal(t, "User_OneOf", res.AdditionalTypes[0].Name)
		assert.Equal(t, "struct {\nruntime.Either[User, string]\n}", res.AdditionalTypes[0].Schema.GoType)
		assert.True(t, res.AdditionalTypes[0].Schema.IsUnionWrapper, "Union wrapper should have IsUnionWrapper=true")
	})

	t.Run("one-of 3 possible values", func(t *testing.T) {
		doc := loadUnionDocument(t)
		getUser := getOperationResponse(t, doc, "/one-of-3", "get")

		res, err := GenerateGoSchema(getUser, ParseOptions{typeTracker: newTypeTracker()}.WithPath([]string{"User"}))
		require.NoError(t, err)

		assert.Equal(t, "struct {\n    User_OneOf *User_OneOf`json:\"-\"`\n}", res.GoType)
		assert.Nil(t, res.UnionElements)
		assert.Equal(t, 1, len(res.AdditionalTypes))
		assert.Equal(t, "User_OneOf", res.AdditionalTypes[0].Name)
		assert.Equal(t, "struct {\nunion json.RawMessage\n}", res.AdditionalTypes[0].Schema.GoType)
		assert.Equal(t, 3, len(res.AdditionalTypes[0].Schema.UnionElements))
		assert.Equal(t, "User", res.AdditionalTypes[0].Schema.UnionElements[0].TypeName)
		assert.Equal(t, "Error", res.AdditionalTypes[0].Schema.UnionElements[1].TypeName)
		assert.Equal(t, "string", res.AdditionalTypes[0].Schema.UnionElements[2].TypeName)
		assert.True(t, res.AdditionalTypes[0].Schema.IsUnionWrapper, "Union wrapper should have IsUnionWrapper=true")
	})
}

func TestExtractDiscriminatorValue(t *testing.T) {
	t.Run("extracts discriminator value from inline schema with enum", func(t *testing.T) {
		// Create a simple inline schema with a discriminator property that has an enum value
		yamlContent := `
openapi: 3.0.0
info:
  title: Test
  version: 1.0.0
paths:
  /test:
    get:
      operationId: test
      responses:
        '200':
          description: OK
          content:
            application/json:
              schema:
                oneOf:
                  - type: object
                    properties:
                      type:
                        type: string
                        enum:
                          - dog
                      name:
                        type: string
                  - type: object
                    properties:
                      type:
                        type: string
                        enum:
                          - cat
                      lives:
                        type: integer
                discriminator:
                  propertyName: type
`
		srcDoc, err := LoadDocumentFromContents([]byte(yamlContent))
		require.NoError(t, err)

		v3Model, err := srcDoc.BuildV3Model()
		require.NoError(t, err)

		doc := v3Model.Model
		schemaProxy := getOperationResponse(t, doc, "/test", "get")
		require.NotNil(t, schemaProxy)

		schema := schemaProxy.Schema()
		require.NotNil(t, schema)
		require.NotNil(t, schema.OneOf)
		require.Len(t, schema.OneOf, 2)

		// Test extracting discriminator value from first element (dog)
		dogValue := extractDiscriminatorValue(schema.OneOf[0], "type")
		assert.Equal(t, "dog", dogValue)

		// Test extracting discriminator value from second element (cat)
		catValue := extractDiscriminatorValue(schema.OneOf[1], "type")
		assert.Equal(t, "cat", catValue)
	})

	t.Run("returns empty string when discriminator property not found", func(t *testing.T) {
		yamlContent := `
openapi: 3.0.0
info:
  title: Test
  version: 1.0.0
paths:
  /test:
    get:
      operationId: test
      responses:
        '200':
          description: OK
          content:
            application/json:
              schema:
                oneOf:
                  - type: object
                    properties:
                      name:
                        type: string
`
		srcDoc, err := LoadDocumentFromContents([]byte(yamlContent))
		require.NoError(t, err)

		v3Model, err := srcDoc.BuildV3Model()
		require.NoError(t, err)

		doc := v3Model.Model
		schemaProxy := getOperationResponse(t, doc, "/test", "get")
		require.NotNil(t, schemaProxy)

		schema := schemaProxy.Schema()
		require.NotNil(t, schema)
		require.NotNil(t, schema.OneOf)
		require.Len(t, schema.OneOf, 1)

		// Test with non-existent discriminator property
		value := extractDiscriminatorValue(schema.OneOf[0], "type")
		assert.Equal(t, "", value)
	})

	t.Run("returns empty string when property has no enum", func(t *testing.T) {
		yamlContent := `
openapi: 3.0.0
info:
  title: Test
  version: 1.0.0
paths:
  /test:
    get:
      operationId: test
      responses:
        '200':
          description: OK
          content:
            application/json:
              schema:
                oneOf:
                  - type: object
                    properties:
                      type:
                        type: string
`
		srcDoc, err := LoadDocumentFromContents([]byte(yamlContent))
		require.NoError(t, err)

		v3Model, err := srcDoc.BuildV3Model()
		require.NoError(t, err)

		doc := v3Model.Model
		schemaProxy := getOperationResponse(t, doc, "/test", "get")
		require.NotNil(t, schemaProxy)

		schema := schemaProxy.Schema()
		require.NotNil(t, schema)
		require.NotNil(t, schema.OneOf)
		require.Len(t, schema.OneOf, 1)

		// Test with property that has no enum
		value := extractDiscriminatorValue(schema.OneOf[0], "type")
		assert.Equal(t, "", value)
	})

	t.Run("extracts discriminator value from referenced schema with enum", func(t *testing.T) {
		// This tests the fix for the Spotify API issue where referenced schemas
		// like TrackObject have type: { enum: [track] } but the discriminator
		// was incorrectly using the reference name "TrackObject" instead of "track"
		yamlContent := `
openapi: 3.0.0
info:
  title: Test
  version: 1.0.0
paths:
  /test:
    get:
      operationId: test
      responses:
        '200':
          description: OK
          content:
            application/json:
              schema:
                oneOf:
                  - $ref: '#/components/schemas/TrackObject'
                  - $ref: '#/components/schemas/EpisodeObject'
                discriminator:
                  propertyName: type
components:
  schemas:
    TrackObject:
      type: object
      properties:
        type:
          type: string
          enum:
            - track
        name:
          type: string
    EpisodeObject:
      type: object
      properties:
        type:
          type: string
          enum:
            - episode
        title:
          type: string
`
		srcDoc, err := LoadDocumentFromContents([]byte(yamlContent))
		require.NoError(t, err)

		v3Model, err := srcDoc.BuildV3Model()
		require.NoError(t, err)

		doc := v3Model.Model
		schemaProxy := getOperationResponse(t, doc, "/test", "get")
		require.NotNil(t, schemaProxy)

		schema := schemaProxy.Schema()
		require.NotNil(t, schema)
		require.NotNil(t, schema.OneOf)
		require.Len(t, schema.OneOf, 2)

		// Test extracting discriminator value from referenced TrackObject
		trackValue := extractDiscriminatorValue(schema.OneOf[0], "type")
		assert.Equal(t, "track", trackValue, "Should extract 'track' from TrackObject's type enum")

		// Test extracting discriminator value from referenced EpisodeObject
		episodeValue := extractDiscriminatorValue(schema.OneOf[1], "type")
		assert.Equal(t, "episode", episodeValue, "Should extract 'episode' from EpisodeObject's type enum")
	})

	t.Run("extracts discriminator value from const property", func(t *testing.T) {
		// This tests the fix for specs that use const instead of enum for discriminator values
		// (common in OpenAPI 3.1 specs like Fordefi)
		yamlContent := `
openapi: 3.0.0
info:
  title: Test
  version: 1.0.0
paths:
  /test:
    get:
      operationId: test
      responses:
        '200':
          description: OK
          content:
            application/json:
              schema:
                oneOf:
                  - $ref: '#/components/schemas/OrganizationKeyset'
                  - $ref: '#/components/schemas/UserKeyset'
                discriminator:
                  propertyName: scope
components:
  schemas:
    OrganizationKeyset:
      type: object
      properties:
        scope:
          const: organization
        name:
          type: string
    UserKeyset:
      type: object
      properties:
        scope:
          const: user
        name:
          type: string
`
		srcDoc, err := LoadDocumentFromContents([]byte(yamlContent))
		require.NoError(t, err)

		v3Model, err := srcDoc.BuildV3Model()
		require.NoError(t, err)

		doc := v3Model.Model
		schemaProxy := getOperationResponse(t, doc, "/test", "get")
		require.NotNil(t, schemaProxy)

		schema := schemaProxy.Schema()
		require.NotNil(t, schema)
		require.NotNil(t, schema.OneOf)
		require.Len(t, schema.OneOf, 2)

		// Test extracting discriminator value from OrganizationKeyset with const
		orgValue := extractDiscriminatorValue(schema.OneOf[0], "scope")
		assert.Equal(t, "organization", orgValue, "Should extract 'organization' from OrganizationKeyset's scope const")

		// Test extracting discriminator value from UserKeyset with const
		userValue := extractDiscriminatorValue(schema.OneOf[1], "scope")
		assert.Equal(t, "user", userValue, "Should extract 'user' from UserKeyset's scope const")
	})
}

func TestDeduplicateUnionElements_StricterWins(t *testing.T) {
	t.Run("keeps element with more constraints", func(t *testing.T) {
		minLen := int64(3)
		maxLen := int64(10)
		min := float64(1)

		elements := []UnionElement{
			{
				TypeName: "string",
				Schema: GoSchema{
					GoType: "string",
					Constraints: Constraints{
						MinLength: &minLen,
					},
				},
			},
			{
				TypeName: "string",
				Schema: GoSchema{
					GoType: "string",
					Constraints: Constraints{
						MinLength: &minLen,
						MaxLength: &maxLen,
					},
				},
			},
			{
				TypeName: "int",
				Schema: GoSchema{
					GoType: "int",
					Constraints: Constraints{
						Min: &min,
					},
				},
			},
		}

		result := deduplicateUnionElements(elements)

		assert.Len(t, result, 2)
		assert.Equal(t, "string", result[0].TypeName)
		assert.Equal(t, "int", result[1].TypeName)

		// Should keep the stricter string (with both minLength and maxLength)
		assert.NotNil(t, result[0].Schema.Constraints.MinLength)
		assert.NotNil(t, result[0].Schema.Constraints.MaxLength)
		assert.Equal(t, int64(3), *result[0].Schema.Constraints.MinLength)
		assert.Equal(t, int64(10), *result[0].Schema.Constraints.MaxLength)
	})

	t.Run("first wins when constraints are equal", func(t *testing.T) {
		minLen1 := int64(3)
		minLen2 := int64(5)

		elements := []UnionElement{
			{
				TypeName: "string",
				Schema: GoSchema{
					GoType: "string",
					Constraints: Constraints{
						MinLength: &minLen1,
					},
				},
			},
			{
				TypeName: "string",
				Schema: GoSchema{
					GoType: "string",
					Constraints: Constraints{
						MinLength: &minLen2,
					},
				},
			},
		}

		result := deduplicateUnionElements(elements)

		assert.Len(t, result, 1)
		assert.Equal(t, "string", result[0].TypeName)
		// Should keep the first one (minLength: 3)
		assert.Equal(t, int64(3), *result[0].Schema.Constraints.MinLength)
	})

	t.Run("preserves order", func(t *testing.T) {
		elements := []UnionElement{
			{TypeName: "User", Schema: GoSchema{GoType: "User"}},
			{TypeName: "Error", Schema: GoSchema{GoType: "Error"}},
			{TypeName: "string", Schema: GoSchema{GoType: "string"}},
			{TypeName: "User", Schema: GoSchema{GoType: "User"}}, // duplicate
		}

		result := deduplicateUnionElements(elements)

		assert.Len(t, result, 3)
		assert.Equal(t, "User", result[0].TypeName)
		assert.Equal(t, "Error", result[1].TypeName)
		assert.Equal(t, "string", result[2].TypeName)
	})
}

func TestIsNullableUnion(t *testing.T) {
	typed := func(types ...string) *base.SchemaProxy {
		return base.CreateSchemaProxy(&base.Schema{Type: types})
	}

	tests := []struct {
		name   string
		schema *base.Schema
		want   bool
	}{
		{
			name:   "anyOf of a type and null",
			schema: &base.Schema{AnyOf: []*base.SchemaProxy{typed("string"), typed("null")}},
			want:   true,
		},
		{
			name:   "oneOf listing null first",
			schema: &base.Schema{OneOf: []*base.SchemaProxy{typed("null"), typed("object")}},
			want:   true,
		},
		{
			name:   "two types besides null make a union",
			schema: &base.Schema{AnyOf: []*base.SchemaProxy{typed("string"), typed("integer"), typed("null")}},
		},
		{
			name:   "no null option",
			schema: &base.Schema{AnyOf: []*base.SchemaProxy{typed("string"), typed("integer")}},
		},
		{
			name:   "only null",
			schema: &base.Schema{AnyOf: []*base.SchemaProxy{typed("null")}},
		},
		{
			name:   "a type of its own excludes null",
			schema: &base.Schema{Type: []string{"string"}, AnyOf: []*base.SchemaProxy{typed("string"), typed("null")}},
		},
		{
			name: "no schema",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, isNullableUnion(tt.schema))
		})
	}
}

// A union that lists itself as an arm decoded itself before consuming any
// input, so every non-null value overflowed the stack, a fatal error.
func TestSelfReferencingUnionArms(t *testing.T) {
	logs := captureLogs(t)

	code, err := Generate([]byte(readTestdata(t, "union-self-reference.yml")), Configuration{
		PackageName: "testpkg",
		Output:      &Output{UseSingleFile: true},
		Generate:    &GenerateOptions{Client: true},
	})
	require.NoError(t, err)
	combined := code.GetCombined()
	warnings := logs.String()

	t.Run("a oneOf of the union and one other arm becomes that arm", func(t *testing.T) {
		assert.Contains(t, combined, "type Node = Gone")
		assert.NotContains(t, combined, "Either[Gone, Node]")
	})

	t.Run("an anyOf keeps the arms that remain", func(t *testing.T) {
		assert.Contains(t, combined, "type Choice_AnyOf struct {\n\truntime.Either[Gone, Other]\n}")
		assert.NotContains(t, combined, ", Choice]")
	})

	t.Run("a null arm does not bring the dropped arm back", func(t *testing.T) {
		assert.Contains(t, combined, "type NullableNode = Gone")
	})

	t.Run("a union whose only arm is itself is left as it was", func(t *testing.T) {
		assert.Contains(t, combined, "type OnlySelf struct")
		assert.NotContains(t, warnings, "OnlySelf")
	})

	t.Run("recursion through a property stays", func(t *testing.T) {
		assert.Contains(t, combined, "type Tree_Child_OneOf struct {\n\truntime.Either[Tree, Other]\n}")
		assert.NotContains(t, warnings, "schemas/Tree")
	})

	t.Run("a request body named like the schema keeps its arm for the schema", func(t *testing.T) {
		// The body is its own union, so its arm Multi is not the body itself.
		assert.Contains(t, combined, "type PostMultiBody_OneOf struct {\n\truntime.Either[Gone, Multi]\n}")
		assert.NotContains(t, warnings, "schemas/Multi")
	})

	t.Run("each dropped arm is reported once", func(t *testing.T) {
		for _, name := range []string{"Node", "Choice", "NullableNode"} {
			assert.Equal(t, 1, strings.Count(warnings, "schema=#/components/schemas/"+name+"\n"), name)
		}
		assert.Contains(t, warnings, "oneOf: dropping the arm that refers to the union itself")
		assert.Contains(t, warnings, "anyOf: dropping the arm that refers to the union itself")
	})
}

func TestComponentSelfRef(t *testing.T) {
	doc, err := LoadDocumentFromContents([]byte(readTestdata(t, "union-self-reference.yml")))
	require.NoError(t, err)
	v3Model, err := doc.BuildV3Model()
	require.NoError(t, err)
	model := &v3Model.Model

	node, ok := model.Components.Schemas.Get("Node")
	require.True(t, ok)
	multiBody, ok := model.Components.RequestBodies.Get("Multi")
	require.True(t, ok)
	bodySchema := multiBody.Content.GetOrZero("application/json").Schema

	opts := ParseOptions{model: model}

	t.Run("the schema registered under the name", func(t *testing.T) {
		assert.Equal(t, "#/components/schemas/Node", componentSelfRef(node, opts.WithPath([]string{"Node"})))
	})

	t.Run("another schema with the same name is not it", func(t *testing.T) {
		assert.Empty(t, componentSelfRef(bodySchema, opts.WithPath([]string{"Multi"})))
	})

	t.Run("a nested path is not a component", func(t *testing.T) {
		assert.Empty(t, componentSelfRef(node, opts.WithPath([]string{"Node", "oneOf"})))
	})

	t.Run("no model, no proxy", func(t *testing.T) {
		assert.Empty(t, componentSelfRef(node, ParseOptions{path: []string{"Node"}}))
		assert.Empty(t, componentSelfRef(nil, opts.WithPath([]string{"Node"})))
	})
}

func TestWithoutSelfArms(t *testing.T) {
	ref := func(name string) *base.SchemaProxy {
		return base.CreateSchemaProxyRef("#/components/schemas/" + name)
	}
	self, other, third := ref("Node"), ref("Gone"), ref("Other")
	const selfRef = "#/components/schemas/Node"

	tests := []struct {
		name string
		arms []*base.SchemaProxy
		self string
		want []*base.SchemaProxy
	}{
		{name: "drops the arm that is the union", arms: []*base.SchemaProxy{other, self}, self: selfRef, want: []*base.SchemaProxy{other}},
		{name: "keeps the order of the rest", arms: []*base.SchemaProxy{self, other, third}, self: selfRef, want: []*base.SchemaProxy{other, third}},
		{name: "not a component", arms: []*base.SchemaProxy{other, self}, want: []*base.SchemaProxy{other, self}},
		{name: "another union's arm stays", arms: []*base.SchemaProxy{other, third}, self: selfRef, want: []*base.SchemaProxy{other, third}},
		{name: "a lone arm stays", arms: []*base.SchemaProxy{self}, self: selfRef, want: []*base.SchemaProxy{self}},
		{name: "arms that are all the union stay", arms: []*base.SchemaProxy{self, self}, self: selfRef, want: []*base.SchemaProxy{self, self}},
		{name: "a nil arm is kept", arms: []*base.SchemaProxy{nil, self}, self: selfRef, want: []*base.SchemaProxy{nil}},
		{name: "no arms"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, withoutSelfArms(tt.arms, tt.self, "oneOf"))
		})
	}
}

// Two unions that list each other decoded each other before consuming any
// input, a stack overflow. Each now accepts the other's remaining arms.
func TestMutuallyReferencingUnionArms(t *testing.T) {
	code, err := Generate([]byte(readTestdata(t, "union-mutual-reference.yml")), Configuration{
		PackageName: "testpkg",
		Output:      &Output{UseSingleFile: true},
		Generate:    &GenerateOptions{Client: true},
	})
	require.NoError(t, err)
	combined := code.GetCombined()

	assert.Contains(t, combined, "runtime.Either[Other, Gone]")
	assert.Contains(t, combined, "runtime.Either[Gone, Other]")
	assert.NotContains(t, combined, "Either[B, Gone]")
	assert.NotContains(t, combined, "Either[A, Other]")
}
