package tests

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/orderedjson"
)

func TestRoundTripKeepsTheKeyOrder(t *testing.T) {
	data := `{"z":"1","a":"2","m":"\u003c3\u003e"}`
	pairs, err := orderedjson.Unmarshal([]byte(data))
	require.NoError(t, err)
	assert.Equal(t, []orderedjson.Pair{{Key: "z", Value: "1"}, {Key: "a", Value: "2"}, {Key: "m", Value: "<3>"}}, pairs)
	encoded, err := orderedjson.Marshal(pairs)
	require.NoError(t, err)
	assert.Equal(t, data, string(encoded))
}

func TestUnmarshalEdgeCases(t *testing.T) {
	pairs, err := orderedjson.Unmarshal([]byte(`null`))
	require.NoError(t, err)
	assert.Nil(t, pairs)
	pairs, err = orderedjson.Unmarshal([]byte(`{}`))
	require.NoError(t, err)
	assert.Equal(t, []orderedjson.Pair{}, pairs)
	pairs, err = orderedjson.Unmarshal([]byte(`{"b":"1","a":"2","b":"3"}`))
	require.NoError(t, err)
	assert.Equal(t, []orderedjson.Pair{{Key: "b", Value: "3"}, {Key: "a", Value: "2"}}, pairs)
	for _, bad := range []string{`[]`, `"x"`, `{"a":1}`, `{"a":"1"`} {
		_, err = orderedjson.Unmarshal([]byte(bad))
		assert.Error(t, err, bad)
	}
}

func TestMarshalNilAndEmpty(t *testing.T) {
	encoded, err := orderedjson.Marshal(nil)
	require.NoError(t, err)
	assert.Equal(t, "null", string(encoded))
	encoded, err = orderedjson.Marshal([]orderedjson.Pair{})
	require.NoError(t, err)
	assert.Equal(t, "{}", string(encoded))
}
