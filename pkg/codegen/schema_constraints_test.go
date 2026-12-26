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
	"testing"

	"github.com/pb33f/libopenapi/datamodel/high/base"
	"github.com/stretchr/testify/assert"
)

func TestNewConstraints(t *testing.T) {
	t.Run("integer constraints", func(t *testing.T) {
		minValue := float64(10)
		maxValue := float64(99)
		schema := &base.Schema{
			Type:     []string{"integer"},
			Format:   "int32",
			Minimum:  &minValue,
			Maximum:  &maxValue,
			Required: []string{"foo"},
			ExclusiveMaximum: &base.DynamicValue[bool, float64]{
				N: 1,
				B: 99,
			},
		}

		res := newConstraints(schema, ConstraintsContext{
			hasNilType: false,
			required:   true,
		})

		// required is dropped for integer types because the validator library
		// treats zero as "not set", which would reject valid zero values.
		assert.Equal(t, Constraints{
			Min: &minValue,
			Max: &maxValue,
			ValidationTags: []string{
				"gte=10",
				"lt=99",
			},
		}, res)
	})

	t.Run("required integer with minimum=0 should not have required tag", func(t *testing.T) {
		minValue := float64(0)
		schema := &base.Schema{
			Type:    []string{"integer"},
			Format:  "int32",
			Minimum: &minValue,
		}

		res := newConstraints(schema, ConstraintsContext{
			hasNilType: false,
			required:   true,
		})

		// required is dropped for integer types because the validator library
		// treats zero as "not set", which would reject valid zero values.
		assert.Equal(t, Constraints{
			Min: &minValue,
			ValidationTags: []string{
				"gte=0",
			},
		}, res)
	})

	t.Run("required number should not have required tag", func(t *testing.T) {
		minValue := float64(0)
		schema := &base.Schema{
			Type:    []string{"number"},
			Format:  "float",
			Minimum: &minValue,
		}

		res := newConstraints(schema, ConstraintsContext{
			hasNilType: false,
			required:   true,
		})

		// required is dropped for number types because the validator library
		// treats zero as "not set", which would reject valid zero values.
		assert.Equal(t, Constraints{
			Min: &minValue,
			ValidationTags: []string{
				"gte=0",
			},
		}, res)
	})

	t.Run("number constraints", func(t *testing.T) {
		minValue := float64(10)
		maxValue := float64(100)
		schema := &base.Schema{
			Type:    []string{"number"},
			Minimum: &minValue,
			Maximum: &maxValue,
			ExclusiveMaximum: &base.DynamicValue[bool, float64]{
				N: 0,
				A: true,
			},
		}

		res := newConstraints(schema, ConstraintsContext{})

		assert.Equal(t, Constraints{
			Min:      &minValue,
			Max:      &maxValue,
			Nullable: ptr(true),
			ValidationTags: []string{
				"omitempty",
				"gte=10",
				"lt=100",
			},
		}, res)
	})

	t.Run("optional string with max length", func(t *testing.T) {
		maxLn := int64(100)
		schema := &base.Schema{
			Type:      []string{"string"},
			MaxLength: &maxLn,
		}

		res := newConstraints(schema, ConstraintsContext{})

		assert.Equal(t, Constraints{
			MaxLength: &maxLn,
			Nullable:  ptr(true),
			ValidationTags: []string{
				"omitempty",
				"max=100",
			},
		}, res)
	})

	t.Run("string with pattern", func(t *testing.T) {
		pattern := "^[0-9]{4,7}$"
		schema := &base.Schema{
			Type:    []string{"string"},
			Pattern: pattern,
		}

		res := newConstraints(schema, ConstraintsContext{})

		assert.Equal(t, Constraints{
			Pattern:  &pattern,
			Nullable: ptr(true),
			// ValidationTags is nil because "omitempty" alone gets cleared
		}, res)
	})

	t.Run("boolean type", func(t *testing.T) {
		schema := &base.Schema{
			Type:     []string{"boolean"},
			Required: []string{"foo"},
		}

		res := newConstraints(schema, ConstraintsContext{
			hasNilType: false,
			required:   true,
		})

		// For boolean types, required is set to false to avoid validation failures with false values
		// Since required=false, we don't set the Required pointer (it remains nil)
		assert.Equal(t, Constraints{}, res)
	})

	t.Run("array with minItems and maxItems", func(t *testing.T) {
		minItems := int64(1)
		maxItems := int64(10)
		schema := &base.Schema{
			Type:     []string{"array"},
			MinItems: &minItems,
			MaxItems: &maxItems,
		}

		res := newConstraints(schema, ConstraintsContext{})

		assert.Equal(t, Constraints{
			MinItems: &minItems,
			MaxItems: &maxItems,
			Nullable: ptr(true),
		}, res)
	})

	t.Run("object with minProperties and maxProperties", func(t *testing.T) {
		minProps := int64(1)
		maxProps := int64(5)
		schema := &base.Schema{
			Type:          []string{"object"},
			MinProperties: &minProps,
			MaxProperties: &maxProps,
		}

		res := newConstraints(schema, ConstraintsContext{})

		assert.Equal(t, Constraints{
			MinProperties: &minProps,
			MaxProperties: &maxProps,
			Nullable:      ptr(true),
		}, res)
	})

	t.Run("readOnly required field should not be required", func(t *testing.T) {
		schema := &base.Schema{
			Type:     []string{"string"},
			Required: []string{"foo"},
			ReadOnly: ptr(true),
		}

		// ReadOnly fields should not have struct-level required validation
		// regardless of specLocation (component schemas are shared)
		res := newConstraints(schema, ConstraintsContext{
			required: true,
		})

		assert.Equal(t, Constraints{
			ReadOnly: ptr(true),
			Nullable: ptr(true),
		}, res)
	})

	t.Run("writeOnly required field should not be required", func(t *testing.T) {
		schema := &base.Schema{
			Type:      []string{"string"},
			Required:  []string{"foo"},
			WriteOnly: ptr(true),
		}

		// WriteOnly fields should not have struct-level required validation
		// regardless of specLocation (component schemas are shared)
		res := newConstraints(schema, ConstraintsContext{
			required: true,
		})

		assert.Equal(t, Constraints{
			WriteOnly: ptr(true),
			Nullable:  ptr(true),
		}, res)
	})

	t.Run("required string with maxLength=0 should not be required", func(t *testing.T) {
		maxLn := int64(0)
		schema := &base.Schema{
			Type:      []string{"string"},
			MaxLength: &maxLn,
		}

		res := newConstraints(schema, ConstraintsContext{
			required: true,
		})

		assert.Equal(t, Constraints{
			MaxLength: &maxLn,
			ValidationTags: []string{
				"max=0",
			},
		}, res)
	})

	t.Run("integer with maxLength - invalid spec, should be ignored", func(t *testing.T) {
		maxLn := int64(8)
		schema := &base.Schema{
			Type:      []string{"integer"},
			Format:    "int32",
			MaxLength: &maxLn,
		}

		res := newConstraints(schema, ConstraintsContext{})

		// maxLength on integer is invalid per OpenAPI spec
		// We should NOT store it at all
		assert.Equal(t, Constraints{
			Nullable: ptr(true),
		}, res)
	})

	t.Run("number with minLength and maxLength - invalid spec, should be ignored", func(t *testing.T) {
		minLn := int64(2)
		maxLn := int64(11)
		schema := &base.Schema{
			Type:      []string{"number"},
			Format:    "float",
			MinLength: &minLn,
			MaxLength: &maxLn,
		}

		res := newConstraints(schema, ConstraintsContext{})

		// minLength/maxLength on number is invalid per OpenAPI spec
		// We should NOT store them at all
		assert.Equal(t, Constraints{
			Nullable: ptr(true),
		}, res)
	})

	t.Run("string with minimum and maximum - invalid spec, should be ignored", func(t *testing.T) {
		minVal := float64(10)
		maxVal := float64(100)
		schema := &base.Schema{
			Type:    []string{"string"},
			Minimum: &minVal,
			Maximum: &maxVal,
		}

		res := newConstraints(schema, ConstraintsContext{})

		// minimum/maximum on string is invalid per OpenAPI spec
		// We should NOT store them at all
		assert.Equal(t, Constraints{
			Nullable: ptr(true),
		}, res)
	})
}

func TestNewConstraints_ExclusiveBounds(t *testing.T) {
	type bound = base.DynamicValue[bool, float64]
	flag := func(v bool) *bound { return &bound{N: 0, A: v} }
	num := func(v float64) *bound { return &bound{N: 1, B: v} }

	tests := []struct {
		name   string
		schema *base.Schema
		min    *float64
		max    *float64
		tags   []string
	}{
		{
			name:   "numbers without minimum and maximum",
			schema: &base.Schema{Type: []string{"number"}, ExclusiveMinimum: num(0), ExclusiveMaximum: num(99.5)},
			min:    ptr(0.0),
			max:    ptr(99.5),
			tags:   []string{"gt=0", "lt=99.5"},
		},
		{
			name:   "numbers on an integer without minimum and maximum",
			schema: &base.Schema{Type: []string{"integer"}, ExclusiveMinimum: num(0), ExclusiveMaximum: num(100)},
			min:    ptr(0.0),
			max:    ptr(100.0),
			tags:   []string{"gt=0", "lt=100"},
		},
		{
			name: "tighter than minimum and maximum",
			schema: &base.Schema{
				Type:    []string{"integer"},
				Minimum: ptr(5.0), ExclusiveMinimum: num(10),
				Maximum: ptr(100.0), ExclusiveMaximum: num(50),
			},
			min:  ptr(10.0),
			max:  ptr(50.0),
			tags: []string{"gt=10", "lt=50"},
		},
		{
			name: "looser than minimum and maximum",
			schema: &base.Schema{
				Type:    []string{"integer"},
				Minimum: ptr(10.0), ExclusiveMinimum: num(5),
				Maximum: ptr(50.0), ExclusiveMaximum: num(100),
			},
			min:  ptr(10.0),
			max:  ptr(50.0),
			tags: []string{"gte=10", "lte=50"},
		},
		{
			name: "booleans modify minimum and maximum",
			schema: &base.Schema{
				Type:    []string{"integer"},
				Minimum: ptr(10.0), ExclusiveMinimum: flag(true),
				Maximum: ptr(50.0), ExclusiveMaximum: flag(false),
			},
			min:  ptr(10.0),
			max:  ptr(50.0),
			tags: []string{"gt=10", "lte=50"},
		},
		{
			name:   "booleans without minimum and maximum",
			schema: &base.Schema{Type: []string{"integer"}, ExclusiveMinimum: flag(true), ExclusiveMaximum: flag(true)},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res := newConstraints(tt.schema, ConstraintsContext{required: true})
			assert.Equal(t, Constraints{Min: tt.min, Max: tt.max, ValidationTags: tt.tags}, res)
		})
	}
}

func TestInvalidConstraintsCodegen(t *testing.T) {
	t.Run("integer and number with minLength/maxLength should not fail", func(t *testing.T) {
		spec, err := os.ReadFile("testdata/invalid-constraints.yaml")
		assert.NoError(t, err)

		opts := Configuration{
			PackageName: "testpkg",
			Output: &Output{
				UseSingleFile: true,
			},
		}

		code, err := Generate(spec, opts)
		assert.NoError(t, err)
		assert.NotEmpty(t, code)

		combined := code.GetCombined()

		// Verify integer field has minimum/maximum validation but NOT minLength/maxLength
		assert.Contains(t, combined, "Age")
		assert.Contains(t, combined, `validate:"omitempty,gte=18,lte=99"`)

		// Verify number field has minimum/maximum validation but NOT minLength/maxLength
		assert.Contains(t, combined, "Price")
		assert.Contains(t, combined, `validate:"omitempty,gte=0.01,lte=999.99"`)

		// Verify boolean field has no validation tags (minLength/maxLength ignored)
		assert.Contains(t, combined, "Active")
		assert.Contains(t, combined, `Active`)
		assert.NotContains(t, combined, `Active *bool    `+"`json:\"active,omitempty\" validate:") // No validate tag

		// Verify string field HAS minLength/maxLength validation
		assert.Contains(t, combined, "Name")
		assert.Contains(t, combined, `validate:"omitempty,max=50,min=2"`)

		// Verify string field with invalid minimum/maximum has only minLength/maxLength
		assert.Contains(t, combined, "Description")
		assert.Contains(t, combined, `validate:"omitempty,max=200,min=5"`)
	})
}

func TestNewConstraints_NonStringFormats(t *testing.T) {
	t.Run("date-time format with minLength should not have min validation tag", func(t *testing.T) {
		minLn := int64(1)
		schema := &base.Schema{
			Type:      []string{"string"},
			Format:    "date-time",
			MinLength: &minLn,
		}

		res := newConstraints(schema, ConstraintsContext{})

		// date-time format converts to time.Time in Go, so minLength validation
		// doesn't make sense and should be ignored
		assert.Equal(t, Constraints{
			Nullable: ptr(true),
		}, res)
	})

	t.Run("date format with minLength and maxLength should not have validation tags", func(t *testing.T) {
		minLn := int64(1)
		maxLn := int64(10)
		schema := &base.Schema{
			Type:      []string{"string"},
			Format:    "date",
			MinLength: &minLn,
			MaxLength: &maxLn,
		}

		res := newConstraints(schema, ConstraintsContext{})

		// date format converts to runtime.Date in Go, so minLength/maxLength validation
		// doesn't make sense and should be ignored
		assert.Equal(t, Constraints{
			Nullable: ptr(true),
		}, res)
	})

	t.Run("uuid format with minLength should not have min validation tag", func(t *testing.T) {
		minLn := int64(36)
		schema := &base.Schema{
			Type:      []string{"string"},
			Format:    "uuid",
			MinLength: &minLn,
		}

		res := newConstraints(schema, ConstraintsContext{})

		// uuid format converts to uuid.UUID in Go, so minLength validation
		// doesn't make sense and should be ignored
		assert.Equal(t, Constraints{
			Nullable: ptr(true),
		}, res)
	})

	t.Run("email format with minLength should still have min validation tag", func(t *testing.T) {
		minLn := int64(5)
		schema := &base.Schema{
			Type:      []string{"string"},
			Format:    "email",
			MinLength: &minLn,
		}

		res := newConstraints(schema, ConstraintsContext{})

		// email format converts to runtime.Email which is a string type alias,
		// so minLength validation should still work
		assert.Equal(t, Constraints{
			MinLength: &minLn,
			Nullable:  ptr(true),
			ValidationTags: []string{
				"omitempty",
				"min=5",
			},
		}, res)
	})

	t.Run("required date-time with minLength should only have required tag", func(t *testing.T) {
		minLn := int64(1)
		schema := &base.Schema{
			Type:      []string{"string"},
			Format:    "date-time",
			MinLength: &minLn,
			Required:  []string{"foo"},
		}

		res := newConstraints(schema, ConstraintsContext{
			required: true,
		})

		// date-time format converts to time.Time in Go, so minLength validation
		// doesn't make sense and should be ignored, but required should still work
		assert.Equal(t, Constraints{
			Required: ptr(true),
			ValidationTags: []string{
				"required",
			},
		}, res)
	})
}

func TestIsStandardUUIDLength(t *testing.T) {
	assert := assert.New(t)

	t.Run("no length constraints returns true", func(t *testing.T) {
		schema := &base.Schema{
			Type:   []string{"string"},
			Format: "uuid",
		}
		assert.True(isStandardUUIDLength(schema))
	})

	t.Run("minLength 36 returns true", func(t *testing.T) {
		minLn := int64(36)
		schema := &base.Schema{
			Type:      []string{"string"},
			Format:    "uuid",
			MinLength: &minLn,
		}
		assert.True(isStandardUUIDLength(schema))
	})

	t.Run("maxLength 36 returns true", func(t *testing.T) {
		maxLn := int64(36)
		schema := &base.Schema{
			Type:      []string{"string"},
			Format:    "uuid",
			MaxLength: &maxLn,
		}
		assert.True(isStandardUUIDLength(schema))
	})

	t.Run("minLength 32 returns true", func(t *testing.T) {
		minLn := int64(32)
		schema := &base.Schema{
			Type:      []string{"string"},
			Format:    "uuid",
			MinLength: &minLn,
		}
		assert.True(isStandardUUIDLength(schema))
	})

	t.Run("maxLength 32 returns true", func(t *testing.T) {
		maxLn := int64(32)
		schema := &base.Schema{
			Type:      []string{"string"},
			Format:    "uuid",
			MaxLength: &maxLn,
		}
		assert.True(isStandardUUIDLength(schema))
	})

	t.Run("minLength 64 returns false", func(t *testing.T) {
		minLn := int64(64)
		schema := &base.Schema{
			Type:      []string{"string"},
			Format:    "uuid",
			MinLength: &minLn,
		}
		assert.False(isStandardUUIDLength(schema))
	})

	t.Run("maxLength 64 returns false", func(t *testing.T) {
		maxLn := int64(64)
		schema := &base.Schema{
			Type:      []string{"string"},
			Format:    "uuid",
			MaxLength: &maxLn,
		}
		assert.False(isStandardUUIDLength(schema))
	})

	t.Run("minLength and maxLength both 64 returns false", func(t *testing.T) {
		ln := int64(64)
		schema := &base.Schema{
			Type:      []string{"string"},
			Format:    "uuid",
			MinLength: &ln,
			MaxLength: &ln,
		}
		assert.False(isStandardUUIDLength(schema))
	})

	t.Run("minLength 32 maxLength 36 returns true", func(t *testing.T) {
		minLn := int64(32)
		maxLn := int64(36)
		schema := &base.Schema{
			Type:      []string{"string"},
			Format:    "uuid",
			MinLength: &minLn,
			MaxLength: &maxLn,
		}
		assert.True(isStandardUUIDLength(schema))
	})
}
