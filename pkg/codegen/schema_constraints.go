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
	"slices"
	"sort"

	"github.com/pb33f/libopenapi/datamodel/high/base"
)

type ConstraintsContext struct {
	hasNilType   bool
	required     bool
	specLocation SpecLocation
}

type Constraints struct {
	Required       *bool
	Nullable       *bool
	ReadOnly       *bool
	WriteOnly      *bool
	MinLength      *int64
	MaxLength      *int64
	Pattern        *string
	Min            *float64
	Max            *float64
	MinItems       *int64
	MaxItems       *int64
	MinProperties  *int64
	MaxProperties  *int64
	ValidationTags []string

	// RequiredKey is set for an object property listed in required: its key is written even when
	// nil, as null. Required only drives the validator tag, which some types drop. readOnly and
	// writeOnly properties don't count, as each is left out of one direction.
	RequiredKey bool
}

func (c Constraints) IsEqual(other Constraints) bool {
	return ptrEqual(c.Required, other.Required) &&
		ptrEqual(c.Nullable, other.Nullable) &&
		ptrEqual(c.ReadOnly, other.ReadOnly) &&
		ptrEqual(c.WriteOnly, other.WriteOnly) &&
		ptrEqual(c.MinLength, other.MinLength) &&
		ptrEqual(c.MaxLength, other.MaxLength) &&
		ptrEqual(c.Pattern, other.Pattern) &&
		ptrEqual(c.Min, other.Min) &&
		ptrEqual(c.Max, other.Max) &&
		ptrEqual(c.MinItems, other.MinItems) &&
		ptrEqual(c.MaxItems, other.MaxItems) &&
		ptrEqual(c.MinProperties, other.MinProperties) &&
		ptrEqual(c.MaxProperties, other.MaxProperties) &&
		slices.Equal(c.ValidationTags, other.ValidationTags) &&
		c.RequiredKey == other.RequiredKey
}

// Count returns the number of validation constraints.
// This is useful for determining which schema is "stricter" when deduplicating union elements.
func (c Constraints) Count() int {
	count := 0

	// String constraints
	if c.MinLength != nil {
		count++
	}
	if c.MaxLength != nil {
		count++
	}
	if c.Pattern != nil {
		count++
	}

	// Numeric constraints
	if c.Min != nil {
		count++
	}
	if c.Max != nil {
		count++
	}

	// Array constraints
	if c.MinItems != nil {
		count++
	}
	if c.MaxItems != nil {
		count++
	}

	// Object constraints
	if c.MinProperties != nil {
		count++
	}
	if c.MaxProperties != nil {
		count++
	}

	// ValidationTags includes additional constraints like enum, format, etc.
	// Each tag represents a constraint
	count += len(c.ValidationTags)

	return count
}

// hasPattern reports whether these constraints carry a non-empty regex pattern.
func (c Constraints) hasPattern() bool {
	return c.Pattern != nil && *c.Pattern != ""
}

func newConstraints(schema *base.Schema, opts ConstraintsContext) Constraints {
	if schema == nil {
		return Constraints{}
	}

	isInt := slices.Contains(schema.Type, "integer")
	isFloat := slices.Contains(schema.Type, "number")
	isBoolean := slices.Contains(schema.Type, "boolean")
	isString := slices.Contains(schema.Type, "string")

	// Check if the string format converts to a non-string Go type.
	// These formats do not support minLength/maxLength validation tags because
	// the Go type is not a string (e.g., time.Time, uuid.UUID).
	hasNonStringFormat := isString && (schema.Format == "date-time" || schema.Format == "date" || schema.Format == "uuid")
	isArray := slices.Contains(schema.Type, "array")
	isObject := schema.Type == nil || slices.Contains(schema.Type, "object")
	var validationTags []string

	hasNilType := opts.hasNilType

	// Use the required value from opts - it's already set correctly by the caller
	// based on the parent schema's required list.
	// We should NOT check schema.Required here because for $ref properties,
	// schema is the resolved target schema, not the property schema.
	// Checking schema.Required would incorrectly mark a property as required
	// if the resolved schema happens to have a required property with the same name.
	required := opts.required

	// ReadOnly fields should not have struct-level required validation.
	// They are only present in responses, not in requests, so requiring them
	// at the struct level would fail when validating request bodies.
	// Component schemas are shared between requests and responses, so we can't
	// rely on specLocation to determine the context.
	if required && schema.ReadOnly != nil && *schema.ReadOnly {
		required = false
	}

	// WriteOnly fields should not have struct-level required validation.
	// They are only present in requests, not in responses, so requiring them
	// at the struct level would fail when validating response bodies.
	// Component schemas are shared between requests and responses, so we can't
	// rely on specLocation to determine the context.
	if required && schema.WriteOnly != nil && *schema.WriteOnly {
		required = false
	}

	nullable := !required || hasNilType || deref(schema.Nullable)

	if required && (isBoolean || isInt || isFloat) {
		// otherwise validation will always fail with zero value.
		// The validator library treats zero as "not set" for required numeric/boolean fields.
		required = false
		nullable = hasNilType
	}

	// Don't require strings with maxLength=0 - the only valid value is ""
	// which is nonsensical as a required field (likely a broken spec generator default)
	if required && isString && schema.MaxLength != nil && *schema.MaxLength == 0 {
		required = false
	}

	// Don't add "required" validation tag for object types (structs)
	// Objects should be validated by calling their .Validate() method, not by validator.Var()
	if required && isObject {
		required = false
		// Still mark as nullable if it's not required, so we get omitempty
		if hasNilType {
			nullable = true
		}
	}

	if required && nullable {
		nullable = true
	}
	if required {
		validationTags = append(validationTags, "required")
	} else if nullable {
		validationTags = append(validationTags, "omitempty")
	}

	var readOnly *bool
	if schema.ReadOnly != nil {
		readOnly = schema.ReadOnly
	}

	var writeOnly *bool
	if schema.WriteOnly != nil {
		writeOnly = schema.WriteOnly
	}

	var minValue *float64
	// Only store minimum for numeric types (integer/number)
	// For strings, minimum is invalid per OpenAPI spec - ignore it completely
	if isInt || isFloat {
		minTag := "gte"
		minValue = schema.Minimum
		// OpenAPI 3.0 has a boolean that modifies minimum, 3.1 a bound of its own. The tighter bound wins.
		if excl := schema.ExclusiveMinimum; excl != nil {
			if excl.IsA() && excl.A {
				minTag = "gt"
			} else if excl.IsB() && (minValue == nil || excl.B >= *minValue) {
				minTag = "gt"
				minValue = &excl.B
			}
		}

		if minValue != nil {
			tag := fmt.Sprintf("%s=%g", minTag, *minValue)
			if isInt {
				tag = fmt.Sprintf("%s=%d", minTag, int64(*minValue))
			}
			validationTags = append(validationTags, tag)
		}
	}

	var maxValue *float64
	// Only store maximum for numeric types (integer/number)
	// For strings, maximum is invalid per OpenAPI spec - ignore it completely
	if isInt || isFloat {
		maxTag := "lte"
		maxValue = schema.Maximum
		// OpenAPI 3.0 has a boolean that modifies maximum, 3.1 a bound of its own. The tighter bound wins.
		if excl := schema.ExclusiveMaximum; excl != nil {
			if excl.IsA() && excl.A {
				maxTag = "lt"
			} else if excl.IsB() && (maxValue == nil || excl.B <= *maxValue) {
				maxTag = "lt"
				maxValue = &excl.B
			}
		}

		if maxValue != nil {
			tag := fmt.Sprintf("%s=%g", maxTag, *maxValue)
			if isInt {
				tag = fmt.Sprintf("%s=%d", maxTag, int64(*maxValue))
			}
			validationTags = append(validationTags, tag)
		}
	}

	var minLength *int64
	// Only store minLength for strings and arrays
	// For integers/numbers/booleans, minLength is invalid per OpenAPI spec - ignore it completely
	if schema.MinLength != nil && (isString || isArray) && !hasNonStringFormat {
		minLength = schema.MinLength
		validationTags = append(validationTags, fmt.Sprintf("min=%d", *minLength))
	}

	var maxLength *int64
	// Only store maxLength for strings and arrays
	// For integers/numbers/booleans, maxLength is invalid per OpenAPI spec - ignore it completely
	if schema.MaxLength != nil && (isString || isArray) && !hasNonStringFormat {
		maxLength = schema.MaxLength
		validationTags = append(validationTags, fmt.Sprintf("max=%d", *maxLength))
	}

	var pattern *string
	if schema.Pattern != "" {
		pattern = &schema.Pattern
	}

	var minItems *int64
	if schema.MinItems != nil {
		minItems = schema.MinItems
	}

	var maxItems *int64
	if schema.MaxItems != nil {
		maxItems = schema.MaxItems
	}

	var minProperties *int64
	if schema.MinProperties != nil {
		minProperties = schema.MinProperties
	}

	var maxProperties *int64
	if schema.MaxProperties != nil {
		maxProperties = schema.MaxProperties
	}

	if len(validationTags) == 1 && validationTags[0] == "omitempty" {
		validationTags = nil
	}

	// place required, omitempty first in the list, then sort the rest
	sort.Slice(validationTags, func(i, j int) bool {
		a, b := validationTags[i], validationTags[j]

		// Define priority order
		priority := func(tag string) int {
			switch tag {
			case "required":
				return 0
			case "omitempty":
				return 1
			default:
				return 2
			}
		}

		pa, pb := priority(a), priority(b)
		if pa != pb {
			return pa < pb
		}
		return a < b
	})

	var requiredPtr *bool
	if required {
		requiredPtr = ptr(true)
	}

	var nullablePtr *bool
	if nullable {
		nullablePtr = ptr(true)
	}

	return Constraints{
		Nullable:       nullablePtr,
		Required:       requiredPtr,
		ReadOnly:       readOnly,
		WriteOnly:      writeOnly,
		Min:            minValue,
		Max:            maxValue,
		MinLength:      minLength,
		MaxLength:      maxLength,
		Pattern:        pattern,
		MinItems:       minItems,
		MaxItems:       maxItems,
		MinProperties:  minProperties,
		MaxProperties:  maxProperties,
		ValidationTags: validationTags,
	}
}
