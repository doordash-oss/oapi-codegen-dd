package freeform

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestEventRoundTrip(t *testing.T) {
	for _, input := range []string{
		`{"data":null}`,
		`{"data":{"id":9007199254740993},"metadata":null}`,
		`{"data":[1,2],"metadata":false}`,
		`{"data":"text","metadata":42}`,
	} {
		var event Event
		require.NoError(t, json.Unmarshal([]byte(input), &event))
		got, err := json.Marshal(event)
		require.NoError(t, err)
		require.Equal(t, input, string(got))
	}
}
