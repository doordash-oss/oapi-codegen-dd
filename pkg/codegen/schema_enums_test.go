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
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNeedsQuotesForEnumValue(t *testing.T) {
	tests := []struct {
		name     string
		value    string
		goType   string
		expected bool
	}{
		{
			name:     "string type always needs quotes",
			value:    "test",
			goType:   "string",
			expected: true,
		},
		{
			name:     "numeric value with int type doesn't need quotes",
			value:    "123",
			goType:   "int",
			expected: false,
		},
		{
			name:     "string value with int type needs quotes",
			value:    "asc",
			goType:   "int",
			expected: true,
		},
		{
			name:     "string value with int32 type needs quotes",
			value:    "desc",
			goType:   "int32",
			expected: true,
		},
		{
			name:     "numeric value with float32 type doesn't need quotes",
			value:    "1.5",
			goType:   "float32",
			expected: false,
		},
		{
			name:     "string value with float64 type needs quotes",
			value:    "high",
			goType:   "float64",
			expected: true,
		},
		{
			name:     "boolean value with bool type doesn't need quotes",
			value:    "true",
			goType:   "bool",
			expected: false,
		},
		{
			name:     "string value with bool type needs quotes",
			value:    "yes",
			goType:   "bool",
			expected: true,
		},
		{
			name:     "negative number with int type doesn't need quotes",
			value:    "-42",
			goType:   "int",
			expected: false,
		},
		{
			name:     "decimal number with int type needs quotes (not a valid int)",
			value:    "1.5",
			goType:   "int",
			expected: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := needsQuotesForEnumValue(tt.value, tt.goType)
			if result != tt.expected {
				t.Errorf("needsQuotesForEnumValue(%q, %q) = %v, want %v", tt.value, tt.goType, result, tt.expected)
			}
		})
	}
}

func TestEnumKeepsNullString(t *testing.T) {
	codes, err := Generate([]byte(readTestdata(t, "enum-null-string.yml")), Configuration{
		PackageName: "api",
		Output:      &Output{UseSingleFile: true},
	})
	require.NoError(t, err)
	code := codes.GetCombined()

	// "null" the string is a valid value and must be accepted by Validate;
	// only the YAML null is left out of the constants.
	assert.Contains(t, code, `= "null"`)
	assert.Contains(t, code, `= "on"`)
}

func generateEnumOptions(t *testing.T, generate GenerateOptions) string {
	t.Helper()

	codes, err := Generate([]byte(readTestdata(t, "enum-options.yml")), Configuration{
		PackageName: "api",
		SkipPrune:   true,
		Output:      &Output{UseSingleFile: true},
		Generate:    &generate,
	})
	require.NoError(t, err)
	return codes.GetCombined()
}

func TestEnumStringMethod(t *testing.T) {
	t.Run("off by default", func(t *testing.T) {
		code := generateEnumOptions(t, GenerateOptions{})

		assert.NotContains(t, code, "String() string")
	})

	t.Run("generated for string enums", func(t *testing.T) {
		code := generateEnumOptions(t, GenerateOptions{Enums: EnumOptions{StringMethod: true}})

		assert.Contains(t, code, "// String returns the ProductVariations value as a string.\nfunc (p ProductVariations) String() string {\n\treturn string(p)\n}")
		assert.Contains(t, code, "func (s Status) String() string {\n\treturn string(s)\n}")
	})

	t.Run("not generated for integer enums", func(t *testing.T) {
		code := generateEnumOptions(t, GenerateOptions{Enums: EnumOptions{StringMethod: true}})

		require.Contains(t, code, "type ProductLevel int")
		assert.NotContains(t, code, "func (p ProductLevel) String()")
	})

	t.Run("kept when validation is skipped", func(t *testing.T) {
		code := generateEnumOptions(t, GenerateOptions{
			Enums:      EnumOptions{StringMethod: true},
			Validation: ValidationOptions{Skip: true},
		})

		assert.Contains(t, code, "func (p ProductVariations) String() string")
		assert.NotContains(t, code, "ProductVariations) Validate()")
	})
}

func TestEnumAlwaysPrefixValues(t *testing.T) {
	t.Run("values are bare by default", func(t *testing.T) {
		code := generateEnumOptions(t, GenerateOptions{})

		assert.Contains(t, code, "A ProductVariations = \"A\"")
		assert.NotContains(t, code, "ProductVariationsA ")
	})

	t.Run("the new option prefixes them", func(t *testing.T) {
		code := generateEnumOptions(t, GenerateOptions{Enums: EnumOptions{AlwaysPrefixValues: true}})

		assert.Contains(t, code, "ProductVariationsA ProductVariations = \"A\"")
	})

	t.Run("the deprecated option still does, and warns", func(t *testing.T) {
		logs := captureLogs(t)

		deprecated := generateEnumOptions(t, GenerateOptions{AlwaysPrefixEnumValues: true})
		warnings := logs.String()
		current := generateEnumOptions(t, GenerateOptions{Enums: EnumOptions{AlwaysPrefixValues: true}})

		assert.Equal(t, current, deprecated, "both keys must generate the same code")
		assert.Equal(t, 1, strings.Count(warnings, "generate.always-prefix-enum-values is deprecated"))
	})

	t.Run("the new option does not warn", func(t *testing.T) {
		logs := captureLogs(t)

		generateEnumOptions(t, GenerateOptions{Enums: EnumOptions{AlwaysPrefixValues: true, StringMethod: true}})

		assert.NotContains(t, logs.String(), "deprecated")
	})
}
