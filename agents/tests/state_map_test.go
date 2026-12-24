package tests

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
)

func big(prefix string, n int) json.RawMessage {
	return json.RawMessage(prefix + `"x":"` + strings.Repeat("a", n) + `"}`)
}

// The messages and sizes are Python's StateMap.set for the same values.
func TestStateMapBoundsTheSavedValues(t *testing.T) {
	values, err := agents.NewStateMap(nil)
	require.NoError(t, err)

	err = values.Set("k", big(`{"polymorphic_type":"pkg.mod:Counter",`, 70000))
	var tooLarge *agents.SavedStateTooLargeError
	require.ErrorAs(t, err, &tooLarge)
	assert.Equal(t, "the saved value of Counter is 70045 bytes, over the limit of 65536 bytes for one object; keep "+
		"its fields small, and anything else in a PrivateAttr", err.Error())
	assert.True(t, errors.Is(err, agents.ErrAgents))
	err = values.Set("k", big(`{`, 70000))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the saved value of k is 70008 bytes")
	err = values.Set("k", big(`{"polymorphic_type":{"origin":"m:G","args":["m:A",{"origin":"n:H","args":["n:B"]}]},`, 70000))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the saved value of G[A, H[B]] is 70091 bytes")

	for _, key := range []string{"a", "b", "c", "d"} {
		require.NoError(t, values.Set(key, big(`{`, 65000)))
	}
	err = values.Set("e", big(`{"polymorphic_type":"m:Big",`, 3000))
	require.ErrorAs(t, err, &tooLarge)
	assert.Equal(t, "saving Big would make the Session's saved values 263067 bytes, over the limit of 262144 bytes; "+
		"keep Hook fields small, and anything else in a PrivateAttr", err.Error())
	assert.Len(t, values.Values(), 4, "a refused value is not saved")
	// Replacing a value counts its new size only.
	require.NoError(t, values.Set("a", big(`{`, 60000)))
	require.NoError(t, values.Set("e", big(`{`, 1000)))
	assert.Len(t, values.Values(), 5)

	// Starting values are not bounded, as in Python.
	restored, err := agents.NewStateMap(map[string]json.RawMessage{"z": big(`{`, 70000)})
	require.NoError(t, err)
	assert.Len(t, restored.Values(), 1)
}

// A value's size is the length of Python's compact json.dumps, whose floats are their repr: 1e-05, not 0.00001.
func TestStateMapCountsSizesAsPythonDoes(t *testing.T) {
	values, err := agents.NewStateMap(nil)
	require.NoError(t, err)
	// json.dumps of this value is 123 bytes in Python; 65536-123 more bytes of padding fit exactly.
	sample := `{"a":1.5e-7,"b":"é","c":1e16,"d":1e-5,"e":[1,2],"f":100.0,"g":12345678901234567890,"h":"\u0001\"<","i":-0.0,"j":0.0001`
	fits := json.RawMessage(sample + `,"p":"` + strings.Repeat("a", 65536-123-7) + `"}`)
	require.NoError(t, values.Set("k", fits))
	over := json.RawMessage(sample + `,"p":"` + strings.Repeat("a", 65536-123-6) + `"}`)
	err = values.Set("k", over)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is 65537 bytes")
	saved, ok := values.Get("k")
	require.True(t, ok)
	assert.True(t, strings.HasPrefix(string(saved), `{"a":1.5e-7,"b":"é","c":1e+16,"d":0.00001,`), string(saved[:60]))
}

func TestStateMapCallSavesOnlyWhatSucceeds(t *testing.T) {
	ctx := context.Background()
	values, err := agents.NewStateMap(nil)
	require.NoError(t, err)
	increment := func(ctx context.Context, current json.RawMessage) (json.RawMessage, error) {
		var counter struct {
			Count int `json:"count"`
		}
		require.NoError(t, json.Unmarshal(current, &counter))
		counter.Count++
		return json.Marshal(counter)
	}
	initial := json.RawMessage(`{"count":0}`)
	require.NoError(t, values.Call(ctx, "counter", initial, increment))
	require.NoError(t, values.Call(ctx, "counter", initial, increment))
	saved, _ := values.Get("counter")
	assert.JSONEq(t, `{"count":2}`, string(saved))

	failure := errors.New("tool failed")
	err = values.Call(ctx, "counter", initial, func(ctx context.Context, current json.RawMessage) (json.RawMessage, error) {
		return json.RawMessage(`{"count":99}`), failure
	})
	assert.ErrorIs(t, err, failure)
	saved, _ = values.Get("counter")
	assert.JSONEq(t, `{"count":2}`, string(saved), "a failed call leaves the saved value as it was")

	// Calls of one key run one at a time.
	var running, most atomic.Int32
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			assert.NoError(t, values.Call(ctx, "counter", initial, func(ctx context.Context, current json.RawMessage) (json.RawMessage, error) {
				now := running.Add(1)
				defer running.Add(-1)
				for {
					seen := most.Load()
					if now <= seen || most.CompareAndSwap(seen, now) {
						break
					}
				}
				return increment(ctx, current)
			}))
		}()
	}
	wg.Wait()
	assert.Equal(t, int32(1), most.Load())
	saved, _ = values.Get("counter")
	assert.JSONEq(t, `{"count":22}`, string(saved))
}
