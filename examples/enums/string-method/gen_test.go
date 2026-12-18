package stringmethod

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestStringEnumIsStringer(t *testing.T) {
	// The assignment only compiles if the generated type has String().
	var s fmt.Stringer = ProductVariationsB

	assert.Equal(t, "B", s.String())
	assert.Equal(t, "B", fmt.Sprint(ProductVariationsB))
}

func TestIntegerEnumHasNoStringMethod(t *testing.T) {
	var v any = ProductLevelN1

	_, ok := v.(fmt.Stringer)

	assert.False(t, ok, "a number has no canonical name, so integer enums get no String()")
}
