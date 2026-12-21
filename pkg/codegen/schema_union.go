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
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/pb33f/libopenapi/datamodel/high/base"
)

// UnionElement describes a union element with its type and schema (including constraints).
type UnionElement struct {
	// TypeName is the Go type name (e.g., "User", "string", "int")
	TypeName string

	// Schema contains the full schema including constraints (minLength, minimum, etc.)
	Schema GoSchema
}

// String returns the type name for backward compatibility with templates
func (u UnionElement) String() string {
	return u.TypeName
}

// Method generates union method name for template functions `As/From`.
func (u UnionElement) Method() string {
	var method string
	for _, part := range strings.Split(u.TypeName, `.`) {
		method += UppercaseFirstCharacter(part)
	}
	return method
}

func generateUnion(elements []*base.SchemaProxy, discriminator *base.Discriminator, options ParseOptions) (GoSchema, error) {
	outSchema := GoSchema{}
	path := options.path

	if discriminator != nil {
		outSchema.Discriminator = &Discriminator{
			Property: discriminator.PropertyName,
			Mapping:  make(map[string]string),
		}
	}

	// isSelfReference checks if a schema reference points to the current schema being defined.
	// This prevents generating invalid recursive type aliases like "type Foo = Foo".
	isSelfReference := func(ref string) bool {
		if ref == "" {
			return false
		}
		// Construct the current schema's reference from the path if options.reference is empty
		// This handles component schemas where the schema itself doesn't have a reference
		// The path may be ["SchemaName", "oneOf"] so we check the first element
		currentRef := options.reference
		if currentRef == "" && len(options.path) >= 1 {
			currentRef = "#/components/schemas/" + options.path[0]
		}
		return currentRef != "" && ref == currentRef
	}

	// Early return for single element unions (no null involved)
	// Skip this optimization if:
	// - the single element is a self-reference (would create invalid recursive type alias)
	// - there's a discriminator (implies polymorphism where child extends parent via allOf)
	if len(elements) == 1 && discriminator == nil {
		ref := elements[0].GoLow().GetReference()
		if !isSelfReference(ref) {
			opts := options.WithReference(ref).WithPath(options.path)
			return GenerateGoSchema(elements[0], opts)
		}
		// Fall through to create a proper union wrapper for self-references
	}

	// Filter out null types from union elements
	var nonNullElements []*base.SchemaProxy
	hasNull := false
	for _, element := range elements {
		if element == nil {
			continue
		}
		schema := element.Schema()
		if schema == nil {
			continue
		}
		if isNullSchema(schema) {
			hasNull = true
			continue
		}
		nonNullElements = append(nonNullElements, element)
	}

	// If after filtering we have only 1 element, return it as a nullable type
	// Skip this optimization if:
	// - the single element is a self-reference (would create invalid recursive type alias)
	// - there's a discriminator (implies polymorphism where child extends parent via allOf)
	if len(nonNullElements) == 1 && discriminator == nil {
		ref := nonNullElements[0].GoLow().GetReference()
		if !isSelfReference(ref) {
			opts := options.WithReference(ref).WithPath(options.path)
			schema, err := GenerateGoSchema(nonNullElements[0], opts)
			if err != nil {
				return GoSchema{}, err
			}
			if hasNull {
				schema.Constraints.Nullable = ptr(true)
			}
			return schema, nil
		}
		// Fall through to create a proper union wrapper for self-references
	}

	// Use the filtered elements for union generation
	elements = nonNullElements

	for i, element := range elements {
		if element == nil {
			continue
		}
		elementPath := append(path, fmt.Sprint(i))
		ref := element.GoLow().GetReference()
		opts := options.WithReference(ref).WithPath(elementPath)
		elementSchema, err := GenerateGoSchema(element, opts)
		if err != nil {
			return GoSchema{}, err
		}

		// define new types only for non-primitive types
		if ref == "" && !isPrimitiveType(elementSchema.GoType) {
			elementName := pathToTypeName(elementPath)
			if elementSchema.TypeDecl() != elementName {
				td := TypeDefinition{
					Schema:         elementSchema,
					Name:           elementName,
					SpecLocation:   SpecLocationUnion,
					JsonName:       "-",
					NeedsMarshaler: needsMarshaler(elementSchema),
				}
				options.typeTracker.register(td, "")
				outSchema.AdditionalTypes = append(outSchema.AdditionalTypes, td)
			}
			elementSchema.GoType = elementName
			outSchema.AdditionalTypes = append(outSchema.AdditionalTypes, elementSchema.AdditionalTypes...)
		} else if ref != "" && !isPrimitiveType(elementSchema.GoType) {
			// Handle path-based references (not component refs)
			// For path-based references to inline schemas, we need to create type definitions
			if !isStandardComponentReference(ref) && strings.HasPrefix(elementSchema.GoType, "struct") {
				elementName := pathToTypeName(elementPath)
				// Check if a type definition already exists
				typeExists := false
				for _, at := range elementSchema.AdditionalTypes {
					if at.Name == elementName {
						typeExists = true
						break
					}
				}

				if !typeExists {
					td := TypeDefinition{
						Schema:         elementSchema,
						Name:           elementName,
						SpecLocation:   SpecLocationUnion,
						JsonName:       "-",
						NeedsMarshaler: needsMarshaler(elementSchema),
					}
					options.typeTracker.register(td, "")
					outSchema.AdditionalTypes = append(outSchema.AdditionalTypes, td)
					elementSchema.GoType = elementName
				}
			}
			outSchema.AdditionalTypes = append(outSchema.AdditionalTypes, elementSchema.AdditionalTypes...)
		}

		if discriminator != nil {
			// Explicit mapping.
			// Note: We don't break after finding a match because the same reference
			// can appear multiple times in the oneOf with different discriminator values.
			// For example, TextValue might be mapped by both "text" and "filterable-text".
			var mapped bool
			for k, v := range discriminator.Mapping.FromOldest() {
				if v == element.GetReference() {
					outSchema.Discriminator.Mapping[k] = elementSchema.GoType
					mapped = true
					// Don't break - continue to find all mappings for this reference
				}
			}
			// Implicit mapping.
			if !mapped {
				var discriminatorValue string

				// Try to extract the discriminator value from the schema's enum first.
				// This works for both inline and referenced schemas.
				discriminatorValue = extractDiscriminatorValue(element, discriminator.PropertyName)

				if discriminatorValue == "" {
					if element.GetReference() == "" {
						// For inline schemas without an enum value, we can't determine the discriminator
						if discriminator.Mapping.Len() != 0 {
							return GoSchema{}, ErrAmbiguousDiscriminatorMapping
						}
						// Otherwise, skip this element (it won't be mapped)
						continue
					}
					// For referenced schemas without an enum value, fall back to the reference name
					discriminatorValue = refPathToObjName(element.GetReference())
				}

				outSchema.Discriminator.Mapping[discriminatorValue] = elementSchema.GoType
			}
		}
		// Skip struct{} elements - they have no data to marshal/unmarshal
		// and would generate invalid method names like AsStruct{}()
		if elementSchema.GoType == "struct{}" {
			continue
		}

		outSchema.UnionElements = append(outSchema.UnionElements, UnionElement{
			TypeName: elementSchema.GoType,
			Schema:   elementSchema,
		})
	}

	// Deduplicate union elements to avoid generating duplicate methods
	outSchema.UnionElements = deduplicateUnionElements(outSchema.UnionElements)

	// Verify that all union elements have at least one discriminator mapping.
	// Note: Multiple discriminator values can map to the same schema (e.g., different event types
	// mapping to the same event schema), so we check that all element types are covered,
	// not that the mapping count equals the element count.
	if outSchema.Discriminator != nil {
		mappedTypes := make(map[string]bool)
		for _, typeName := range outSchema.Discriminator.Mapping {
			mappedTypes[typeName] = true
		}
		for _, elem := range outSchema.UnionElements {
			if !mappedTypes[elem.TypeName] {
				return GoSchema{}, ErrDiscriminatorNotAllMapped
			}
		}
	}

	return outSchema, nil
}

// deduplicateUnionElements removes duplicate union elements while preserving order.
// When duplicates are found, it keeps the "stricter" one (the one with more validation constraints).
// If both have the same number of constraints, the first one wins.
func deduplicateUnionElements(elements []UnionElement) []UnionElement {
	seen := make(map[string]int) // maps TypeName to index in result
	result := make([]UnionElement, 0, len(elements))

	for _, elem := range elements {
		if existingIdx, found := seen[elem.TypeName]; !found {
			// First occurrence - add it
			seen[elem.TypeName] = len(result)
			result = append(result, elem)
		} else {
			// Duplicate found - keep the stricter one
			existing := result[existingIdx]
			if isStricterElement(elem, existing) {
				result[existingIdx] = elem
			}
		}
	}

	return result
}

// isStricterElement returns true if elem1 has more validation constraints than elem2.
// This helps us keep the more restrictive definition when deduplicating union elements.
func isStricterElement(elem1, elem2 UnionElement) bool {
	count1 := elem1.Schema.Constraints.Count()
	count2 := elem2.Schema.Constraints.Count()
	return count1 > count2
}

// extractDiscriminatorValue attempts to extract the discriminator value from a schema.
// It looks for the discriminator property and extracts its enum value.
// Works for both inline and referenced schemas (references are resolved automatically).
// Also handles allOf schemas by searching through all elements.
// Returns empty string if the value cannot be determined.
func extractDiscriminatorValue(element *base.SchemaProxy, discriminatorProp string) string {
	if element == nil {
		return ""
	}

	schema := element.Schema()
	if schema == nil {
		return ""
	}

	// Try to find the discriminator property directly in the schema
	if value := extractDiscriminatorFromProperties(schema, discriminatorProp); value != "" {
		return value
	}

	// If not found directly, search through allOf elements
	for _, allOfElement := range schema.AllOf {
		if allOfElement == nil {
			continue
		}
		allOfSchema := allOfElement.Schema()
		if allOfSchema == nil {
			continue
		}
		if value := extractDiscriminatorFromProperties(allOfSchema, discriminatorProp); value != "" {
			return value
		}
		// Recursively check nested allOf
		if value := extractDiscriminatorValue(allOfElement, discriminatorProp); value != "" {
			return value
		}
	}

	return ""
}

// extractDiscriminatorFromProperties extracts the discriminator value from a schema's properties.
// It checks both enum values (single-value enum) and const values.
func extractDiscriminatorFromProperties(schema *base.Schema, discriminatorProp string) string {
	if schema.Properties == nil {
		return ""
	}

	propProxy, found := schema.Properties.Get(discriminatorProp)
	if !found || propProxy == nil {
		return ""
	}

	propSchema := propProxy.Schema()
	if propSchema == nil {
		return ""
	}

	// Check for const value first (OpenAPI 3.1 style)
	if propSchema.Const != nil {
		return propSchema.Const.Value
	}

	// Fall back to enum value (OpenAPI 3.0 style)
	if len(propSchema.Enum) == 0 {
		return ""
	}

	// Only return the enum value if there's exactly one.
	// If there are multiple enum values, we can't determine which one is the
	// correct discriminator value for this specific schema, so return empty
	// to fall back to using the reference name.
	if len(propSchema.Enum) != 1 {
		return ""
	}

	return propSchema.Enum[0].Value
}

// usableDiscriminator returns discriminator if it names each of at least two non-null elements.
// Otherwise generateUnion would stop collapsing a lone element, or fail on an untagged inline one.
func usableDiscriminator(elements []*base.SchemaProxy, discriminator *base.Discriminator) *base.Discriminator {
	if discriminator == nil {
		return nil
	}

	named := 0
	for _, element := range elements {
		if element == nil {
			continue
		}
		schema := element.Schema()
		if schema == nil || isNullSchema(schema) {
			continue
		}
		if element.GetReference() == "" && extractDiscriminatorValue(element, discriminator.PropertyName) == "" {
			return nil
		}
		named++
	}

	if named < 2 {
		return nil
	}
	return discriminator
}

// isNullSchema reports whether schema only admits null, as `{type: "null"}` does.
func isNullSchema(schema *base.Schema) bool {
	return len(schema.Type) == 1 && schema.Type[0] == "null"
}

// isNullableUnion reports whether schema is an anyOf or oneOf of one type and `{type: "null"}`.
// generateUnion collapses it to that type, dropping the null option. With a type of its own, the
// schema is null only if that type says so.
func isNullableUnion(schema *base.Schema) bool {
	if schema == nil || len(schema.Type) > 0 {
		return false
	}
	return hasNullAndOneType(schema.AnyOf) || hasNullAndOneType(schema.OneOf)
}

// hasNullAndOneType reports whether elements hold `{type: "null"}` and exactly one other schema.
func hasNullAndOneType(elements []*base.SchemaProxy) bool {
	hasNull, others := false, 0
	for _, element := range elements {
		if element == nil {
			continue
		}
		schema := element.Schema()
		if schema == nil {
			continue
		}
		if isNullSchema(schema) {
			hasNull = true
			continue
		}
		others++
	}
	return hasNull && others == 1
}

// generateUnionFromTypes creates a union GoSchema from a list of OpenAPI type strings.
// This handles OpenAPI 3.1 type arrays like ["string", "number"].
func generateUnionFromTypes(types []string, schema *base.Schema, constraints Constraints, options ParseOptions) (GoSchema, error) {
	outSchema := GoSchema{
		Description:   schema.Description,
		OpenAPISchema: schema,
		Constraints:   constraints,
	}

	for _, typ := range types {
		var goType string
		switch typ {
		case "string":
			goType = "string"
		case "number":
			goType = "float32"
		case "integer":
			goType = options.DefaultIntType
			if goType == "" {
				goType = "int"
			}
		case "boolean", "bool":
			goType = "bool"
		default:
			// For unknown types, use any
			goType = "any"
		}

		outSchema.UnionElements = append(outSchema.UnionElements, UnionElement{
			TypeName: goType,
			Schema: GoSchema{
				GoType:         goType,
				DefineViaAlias: true,
			},
		})
	}

	// Deduplicate union elements
	outSchema.UnionElements = deduplicateUnionElements(outSchema.UnionElements)

	// Set GoType using createGoStruct to generate proper union struct
	outSchema.GoType = outSchema.createGoStruct(nil)

	return outSchema, nil
}

// componentSelfRef returns the $ref of the components/schemas entry that
// schemaProxy defines, or "" when it defines anything else. Request bodies,
// responses and parameters share the one-element paths of schemas, so the
// path alone cannot tell them apart: the proxy has to be the model's own.
func componentSelfRef(schemaProxy *base.SchemaProxy, options ParseOptions) string {
	if schemaProxy == nil || len(options.path) != 1 || options.model == nil ||
		options.model.Components == nil || options.model.Components.Schemas == nil {
		return ""
	}
	name := options.path[0]
	if proxy, ok := options.model.Components.Schemas.Get(name); ok && proxy == schemaProxy {
		return "#/components/schemas/" + name
	}
	return ""
}

// withoutSelfArms returns the arms of a oneOf/anyOf without those that are a
// $ref to selfRef, the component the union defines:
//
//	Node:
//	  oneOf:
//	    - $ref: '#/components/schemas/Gone'
//	    - $ref: '#/components/schemas/Node'
//
// Such an arm matches only what another arm already matches, yet decoding it
// decodes Node again before any input is consumed, so the generated type
// overflows the stack on every non-null value. A union is not touched when
// that would leave it without arms. Recursion through a property is not
// affected: it is bounded by the depth of the input.
func withoutSelfArms(arms []*base.SchemaProxy, selfRef, keyword string) []*base.SchemaProxy {
	if selfRef == "" || len(arms) < 2 {
		return arms
	}

	kept := make([]*base.SchemaProxy, 0, len(arms))
	for _, arm := range arms {
		if arm != nil && arm.GetReference() == selfRef {
			continue
		}
		if flat, reaches := flattenCycle(arm, selfRef, map[string]bool{}); reaches {
			kept = append(kept, flat...)
			continue
		}
		kept = append(kept, arm)
	}
	if len(kept) == 0 || slices.Equal(kept, arms) {
		return arms
	}

	slog.Warn(keyword+": dropping the arm that refers to the union itself, it matches nothing the other arms do not and decoding it never ends",
		"schema", selfRef)
	return kept
}

// flattenCycle handles a union arm that reaches selfRef through union arms
// only, as B does here:
//
//	A: {oneOf: [B, Gone]}
//	B: {oneOf: [A, Other]}
//
// Decoding A decodes B, which decodes A, before any input is consumed. The arm
// is replaced with the arms of the union it names, minus the ones that lead
// back, so A accepts Other and Gone, as the spec means, and B likewise. The
// result depends only on the schema being generated, not on generation order.
// reaches is false, and arm is left alone, when it does not lead back to
// selfRef, or when a union on the way has a discriminator.
func flattenCycle(arm *base.SchemaProxy, selfRef string, visiting map[string]bool) (flat []*base.SchemaProxy, reaches bool) {
	if arm == nil {
		return nil, false
	}
	ref := arm.GetReference()
	if ref == selfRef {
		return nil, true
	}
	if ref == "" || visiting[ref] {
		return nil, false
	}
	schema := arm.Schema()
	if schema == nil || schema.Discriminator != nil || len(schema.AllOf) > 0 || schema.Properties != nil && schema.Properties.Len() > 0 {
		return nil, false
	}
	subArms := append(slices.Clone(schema.OneOf), schema.AnyOf...)
	if len(subArms) == 0 {
		return nil, false
	}

	visiting[ref] = true
	defer delete(visiting, ref)
	for _, sub := range subArms {
		subFlat, subReaches := flattenCycle(sub, selfRef, visiting)
		if !subReaches {
			subFlat = []*base.SchemaProxy{sub}
		}
		reaches = reaches || subReaches
		for _, f := range subFlat {
			if !slices.Contains(flat, f) {
				flat = append(flat, f)
			}
		}
	}
	if !reaches {
		return nil, false
	}
	return flat, true
}
