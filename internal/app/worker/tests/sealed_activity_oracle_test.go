package tests

import (
	_ "embed"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	commonpb "go.temporal.io/api/common/v1"
	"go.temporal.io/sdk/temporal"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/worker"
)

// sealed_activity.json is written by testdata/sealed_activity.py with the Python oracle.
//
//go:embed testdata/sealed_activity.json
var sealedActivityOracle []byte

type codecPayload struct {
	Metadata map[string]string `json:"metadata"`
	Data     string            `json:"data"`
}

func (p codecPayload) proto() *commonpb.Payload {
	metadata := map[string][]byte{}
	for key, value := range p.Metadata {
		metadata[key] = []byte(value)
	}
	return &commonpb.Payload{Metadata: metadata, Data: []byte(p.Data)}
}

type sealedActivityCase struct {
	Argument       map[string]any `json:"argument"`
	SealedArgument map[string]any `json:"sealed_argument"`
	Big            map[string]any `json:"big"`
	SealedBig      map[string]any `json:"sealed_big"`
	Failure        struct {
		Message      string           `json:"message"`
		Type         string           `json:"type"`
		NonRetryable bool             `json:"non_retryable"`
		Details      []map[string]any `json:"details"`
	} `json:"failure"`
	CodecArgument      codecPayload `json:"codec_argument"`
	CodecFailureDetail codecPayload `json:"codec_failure_detail"`
}

func TestSealedActivityValuesMatchPython(t *testing.T) {
	var oracle sealedActivityCase
	require.NoError(t, json.Unmarshal(sealedActivityOracle, &oracle))

	// The sealed form of an argument is Python's: an EncryptedValue of its compact JSON (Go writes a map's keys
	// sorted where Python keeps their order, so the two compare opened), and of a value over 64 KiB, its zstd form.
	sealed, err := worker.SealCompactForCodec(oracle.Argument)
	require.NoError(t, err)
	assert.Equal(t, oracle.SealedArgument["field_type"], sealed["field_type"])
	mine, err := worker.OpenCompactFromCodec(sealed)
	require.NoError(t, err)
	theirs, err := worker.OpenCompactFromCodec(oracle.SealedArgument)
	require.NoError(t, err)
	assert.Equal(t, theirs, mine)
	assert.Equal(t, oracle.Argument, mine)
	opened, err := worker.OpenCompactFromCodec(oracle.SealedBig)
	require.NoError(t, err)
	assert.Equal(t, oracle.Big, opened)

	// A failure travels as Python's: the fixed readable text, the type kept, the message and details sealed.
	failure := worker.SealFailureForTest(temporal.NewApplicationErrorWithOptions("the secret failed",
		"start_input_invalid", temporal.ApplicationErrorOptions{NonRetryable: true, Details: []any{map[string]any{"why": "secret"}}}))
	var app *temporal.ApplicationError
	require.ErrorAs(t, failure, &app)
	assert.Equal(t, oracle.Failure.Message, app.Message())
	assert.Equal(t, oracle.Failure.Type, app.Type())
	assert.Equal(t, oracle.Failure.NonRetryable, app.NonRetryable())
	var detail map[string]any
	require.NoError(t, app.Details(&detail))
	assert.Equal(t, oracle.Failure.Details[0], detail)

	// The Workflow opens the failure Python's sealed form carries.
	pythonFailure := temporal.NewApplicationErrorWithOptions(oracle.Failure.Message, oracle.Failure.Type,
		temporal.ApplicationErrorOptions{NonRetryable: true, Details: []any{oracle.Failure.Details[0]}})
	openedErr := worker.OpenFailureForTest(pythonFailure)
	var openedApp *temporal.ApplicationError
	require.True(t, errors.As(openedErr, &openedApp))
	assert.Equal(t, "the secret failed", openedApp.Message())
	assert.Equal(t, "start_input_invalid", openedApp.Type())
	assert.True(t, openedApp.NonRetryable())
	var details map[string]any
	require.NoError(t, openedApp.Details(&details))
	assert.Equal(t, map[string]any{"why": "secret"}, details)
}

func TestSealingCodecOpensWhatPythonsCodecSealed(t *testing.T) {
	var oracle sealedActivityCase
	require.NoError(t, json.Unmarshal(sealedActivityOracle, &oracle))
	key, err := worker.WorkerContentKey(keyEnv(map[string]string{worker.EncryptionKeyEnv: testKey}))
	require.NoError(t, err)
	codec := &worker.SealingPayloadCodec{Key: key}

	for _, c := range []struct {
		payload codecPayload
		want    map[string]any
	}{{oracle.CodecArgument, oracle.SealedArgument}, {oracle.CodecFailureDetail, oracle.Failure.Details[0]}} {
		assert.NotContains(t, c.payload.Data, "secret")
		decoded, err := codec.Decode([]*commonpb.Payload{c.payload.proto()})
		require.NoError(t, err)
		_, tagged := decoded[0].Metadata["encoding_options"]
		assert.False(t, tagged, "the codec removes the option it applied")
		var value map[string]any
		require.NoError(t, json.Unmarshal(decoded[0].Data, &value))
		assert.Equal(t, c.want, value)
	}

	// What Go's codec seals carries Python's metadata and opens back.
	plain, err := json.Marshal(oracle.SealedArgument)
	require.NoError(t, err)
	encoded, err := codec.Encode([]*commonpb.Payload{{Metadata: map[string][]byte{"encoding": []byte("json/plain")}, Data: plain}})
	require.NoError(t, err)
	assert.Equal(t, "encrypted-partial", string(encoded[0].Metadata["encoding_options"]))
	assert.NotContains(t, string(encoded[0].Data), "secret")
	decoded, err := codec.Decode(encoded)
	require.NoError(t, err)
	var back map[string]any
	require.NoError(t, json.Unmarshal(decoded[0].Data, &back))
	assert.Equal(t, oracle.SealedArgument, back)

	// A payload with no EncryptedValue passes as it is.
	same, err := codec.Encode([]*commonpb.Payload{{Data: []byte(`{"plain":1}`)}})
	require.NoError(t, err)
	assert.Equal(t, `{"plain":1}`, string(same[0].Data))
	assert.Empty(t, same[0].Metadata)
}

func TestScheduledArgumentBytesCountsTheSealedGrowth(t *testing.T) {
	argument := map[string]any{"text": "hello"}
	plain := worker.ScheduledArgumentBytesForTest(false, argument)
	sealed := worker.ScheduledArgumentBytesForTest(true, argument)
	// Python's figures for the same value: the wrapper's JSON, then the base64 growth of nonce, tag and ciphertext
	// (4*ceil((16+28)/3)-16 = 44).
	assert.Equal(t, 16, plain)
	assert.Equal(t, 64+44, sealed)
}
