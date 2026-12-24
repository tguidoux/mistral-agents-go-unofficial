package tests

import (
	_ "embed"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/worker"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// compact_sealed.json is written by testdata/compact_sealed.py with Python seal_compact_for_codec.
//
//go:embed testdata/compact_sealed.json
var compactSealedOracle []byte

func TestOpenCompactFromCodecOpensPythonZstdValue(t *testing.T) {
	var oracle struct {
		Sealed map[string]any `json:"sealed"`
		Value  any            `json:"value"`
	}
	require.NoError(t, json.Unmarshal(compactSealedOracle, &oracle))
	require.True(t, strings.HasPrefix(oracle.Sealed["data"].(string), "zstd:"))
	opened, err := worker.OpenCompactFromCodec(oracle.Sealed)
	require.NoError(t, err)
	assert.Equal(t, oracle.Value, opened)
}

func TestSealCompactForCodecCompressesFrom64KiB(t *testing.T) {
	small, err := worker.SealCompactForCodec(map[string]any{"x": strings.Repeat("a", 100)})
	require.NoError(t, err)
	assert.Equal(t, `{"x":"`+strings.Repeat("a", 100)+`"}`, small["data"])

	below := strings.Repeat("a", 64*1024-9) // {"x":"…"} is one byte under 64 KiB
	sealed, err := worker.SealCompactForCodec(map[string]any{"x": below})
	require.NoError(t, err)
	assert.False(t, strings.HasPrefix(sealed["data"].(string), "zstd:"))
	sealed, err = worker.SealCompactForCodec(map[string]any{"x": below + "a"})
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(sealed["data"].(string), "zstd:"))
	opened, err := worker.OpenCompactFromCodec(sealed)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"x": below + "a"}, opened)
}

func TestContinueAsNewCompressesLargeContinuationState(t *testing.T) {
	protocol := "session_v1"
	params := sessionworkflow.SessionWorkflowStartInput{SessionID: "s", AgentName: "a"}
	params.ContentEncrypted, params.SessionProtocol = true, &protocol
	big := strings.Repeat("é", 40*1024)
	params.ContinuationState = map[string]any{"history": big}
	params.AppContext = map[string]any{"continue_as_new": map[string]any{"carried": big}}
	sealed, err := worker.SealedContinueAsNewInput(params)
	require.NoError(t, err)
	assert.True(t, strings.HasPrefix(sealed.EncryptedContinuationState["data"].(string), "zstd:"))
	wrapped := sealed.AppContext["continue_as_new"].(map[string]any)["encrypted"].(map[string]any)
	assert.True(t, strings.HasPrefix(wrapped["data"].(string), "zstd:"))

	key, err := worker.WorkerContentKey(keyEnv(map[string]string{worker.EncryptionKeyEnv: testKey}))
	require.NoError(t, err)
	back, err := worker.OpenStartInput(sealed, key, true)
	require.NoError(t, err)
	assert.Equal(t, big, back.ContinuationState["history"])
	assert.Equal(t, map[string]any{"carried": big}, back.AppContext["continue_as_new"])
}
