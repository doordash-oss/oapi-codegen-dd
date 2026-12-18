package gen

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Decoding a union that lists itself as an arm used to recurse until the
// goroutine stack ran out, which is a fatal error that no test can recover from.
func TestSelfReferencingUnionDecodes(t *testing.T) {
	t.Run("oneOf drops the arm that is the union", func(t *testing.T) {
		var node Node
		require.NoError(t, json.Unmarshal([]byte(`{"since":"2020"}`), &node))

		require.NotNil(t, node.Since)
		assert.Equal(t, "2020", *node.Since)
	})

	t.Run("anyOf keeps its other arms", func(t *testing.T) {
		var choice Choice
		require.NoError(t, json.Unmarshal([]byte(`{"id":"abc"}`), &choice))

		require.NotNil(t, choice.Choice_AnyOf)
		assert.NotNil(t, choice.Choice_AnyOf.Value())
	})

	t.Run("recursion through a property is left alone", func(t *testing.T) {
		var tree Tree
		require.NoError(t, json.Unmarshal([]byte(`{"child":{"child":{"id":"leaf"}}}`), &tree))

		require.NotNil(t, tree.Child)
		require.NotNil(t, tree.Child.Tree_Child_OneOf)
		inner, ok := tree.Child.Tree_Child_OneOf.Value().(Tree)
		require.True(t, ok, "the arm that is Tree must stay, got %T", tree.Child.Tree_Child_OneOf.Value())
		require.NotNil(t, inner.Child)
	})
}
