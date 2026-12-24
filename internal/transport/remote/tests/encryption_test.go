package tests

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistralai-agents-go/agents"
	"github.com/tguidoux/mistralai-agents-go/internal/transport/remote"
)

// A key the Python Workflows codec sealed a document with (AES-GCM, partial mode): the test checks the Go
// codec opens what Python sealed and seals what Python opens.
const (
	testKey         = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	testPreviousKey = "1f1e1d1c1b1a191817161514131211100f0e0d0c0b0a09080706050403020100"
)

func TestContentKeySealsAndOpensAValue(t *testing.T) {
	key, err := remote.NewContentKey(testKey, "")
	require.NoError(t, err)
	sealed, err := key.Seal(map[string]any{"type": "text", "text": "hello"})
	require.NoError(t, err)
	// The sealed value is the wire EncryptedValue: its data holds the codec's base64 of nonce and ciphertext.
	assert.Equal(t, "__encrypted_str__", sealed.FieldType)
	var document map[string]any
	require.NoError(t, json.Unmarshal([]byte(sealed.Data), &document))
	assert.Equal(t, "__encrypted_str__", document["field_type"])
	encoded, ok := document["data"].(string)
	require.True(t, ok)
	assert.NotContains(t, encoded, "hello")

	opened, err := key.Open(sealed)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"type": "text", "text": "hello"}, opened)
}

func TestContentKeyOpensWithThePreviousKey(t *testing.T) {
	old, err := remote.NewContentKey(testPreviousKey, "")
	require.NoError(t, err)
	sealed, err := old.Seal("a string")
	require.NoError(t, err)
	// The new key opens what the previous one sealed.
	rotated, err := remote.NewContentKey(testKey, testPreviousKey)
	require.NoError(t, err)
	opened, err := rotated.Open(sealed)
	require.NoError(t, err)
	assert.Equal(t, "a string", opened)
	// A key that is neither refuses.
	other, _ := remote.NewContentKey("ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff", "")
	_, err = other.Open(sealed)
	var decrypt *agents.SessionDecryptionError
	require.ErrorAs(t, err, &decrypt)
}

func TestContentKeyRefusesAKeyThatIsNotAES(t *testing.T) {
	_, err := remote.NewContentKey("not hex", "")
	var sdk *agents.SdkError
	require.ErrorAs(t, err, &sdk)
	_, err = remote.NewContentKey("abcd", "")
	require.ErrorAs(t, err, &sdk, "a key of 2 bytes is not an AES key")
}

func TestSealedMessageSealsBlocksAndOutputType(t *testing.T) {
	key, err := remote.NewContentKey(testKey, "")
	require.NoError(t, err)
	blocks := agents.UserText("secret")
	sealed, err := remote.SealedBlocks(key, blocks)
	require.NoError(t, err)
	require.Len(t, sealed, 1)
	// A sealed block is the wire's encrypted content block: type "encrypted" and the sealed block.
	var block map[string]any
	require.NoError(t, json.Unmarshal(sealed[0], &block))
	assert.Equal(t, "encrypted", block["type"])
	inner, ok := block["encrypted"].(map[string]any)
	require.True(t, ok, "%v", block)
	assert.Equal(t, "__encrypted_str__", inner["field_type"])
	opened, err := key.Open(remote.EncryptedValue{FieldType: inner["field_type"].(string), Data: inner["data"].(string)})
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"type": "text", "text": "secret"}, opened)
}

func TestOpenedFrameOpensSealedParts(t *testing.T) {
	key, err := remote.NewContentKey(testKey, "")
	require.NoError(t, err)
	sealedEntry, err := key.Seal(map[string]any{"type": "message", "id": "e1", "role": "user",
		"content": []any{map[string]any{"type": "text", "text": "secret"}}})
	require.NoError(t, err)
	frame := map[string]any{"type": "event", "payload": map[string]any{"type": "history_entry_added",
		"entry": map[string]any{"type": "encrypted", "id": "e1", "index": float64(2), "generation_status": "done",
			"updated_at": "2026-12-22T10:00:00Z", "encrypted": map[string]any{
				"field_type": sealedEntry.FieldType, "data": sealedEntry.Data}}}}
	opened, err := remote.OpenedFrame(key, frame)
	require.NoError(t, err)
	entry := opened["payload"].(map[string]any)["entry"].(map[string]any)
	assert.Equal(t, "message", entry["type"])
	assert.Equal(t, float64(2), entry["index"], "the control plane's own fields stay")
	assert.Equal(t, "secret", entry["content"].([]any)[0].(map[string]any)["text"])

	// A sealed termination output opens too.
	sealedOutput, err := key.Seal(map[string]any{"answer": float64(42)})
	require.NoError(t, err)
	frame = map[string]any{"type": "event", "payload": map[string]any{"type": "turn_terminated",
		"turn": map[string]any{"id": "t1", "status": "terminated", "termination": map[string]any{"outcome": "completed",
			"output": nil, "encryptedOutput": map[string]any{"field_type": sealedOutput.FieldType, "data": sealedOutput.Data}}}}}
	opened, err = remote.OpenedFrame(key, frame)
	require.NoError(t, err)
	termination := opened["payload"].(map[string]any)["turn"].(map[string]any)["termination"].(map[string]any)
	assert.Equal(t, map[string]any{"answer": float64(42)}, termination["output"])
	_, hasSealed := termination["encryptedOutput"]
	assert.False(t, hasSealed)
}

func TestOpenedFrameRaisesDecryptionErrorOnAWrongKey(t *testing.T) {
	key, _ := remote.NewContentKey(testKey, "")
	other, _ := remote.NewContentKey("ffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff", "")
	sealed, err := other.Seal(map[string]any{"type": "text", "text": "x"})
	require.NoError(t, err)
	frame := map[string]any{"type": "event", "payload": map[string]any{"type": "callback_opened",
		"callback": map[string]any{"kind": "encrypted", "id": "cb-1", "encrypted": map[string]any{
			"field_type": sealed.FieldType, "data": sealed.Data}}}}
	_, err = remote.OpenedFrame(key, frame)
	var decrypt *agents.SessionDecryptionError
	require.ErrorAs(t, err, &decrypt)
}

// pythonSealedText is {"type":"text","text":"interop"} sealed as the Python Workflows codec seals it: AES-GCM
// under testKey, nonce 0..11, data = base64(nonce || ciphertext || tag).
const pythonSealedText = "AAECAwQFBgcICQoLPCCiYrWA4CGvNfLzxctUT/ez/0DSQX0VVhOA93IZIs9Y7eGFZ0t9CluaVu2i1jQZ"

func TestContentKeyOpensWhatThePythonCodecSealed(t *testing.T) {
	key, err := remote.NewContentKey(testKey, "")
	require.NoError(t, err)
	// The wire EncryptedValue's data is the sealed document: the codec's encrypted field, as JSON.
	document, err := json.Marshal(map[string]any{"field_type": "__encrypted_str__", "data": pythonSealedText})
	require.NoError(t, err)
	opened, err := key.Open(remote.EncryptedValue{FieldType: "__encrypted_str__", Data: string(document)})
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"type": "text", "text": "interop"}, opened)
}

func TestAnEncryptedTransportSealsWhatItSendsAndOpensWhatItReads(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, map[string]any{"content_encrypted": true})
	key, err := remote.NewContentKey(testKey, "")
	require.NoError(t, err)
	d := deployment(t, f)
	d.ContentKey = key
	transport, err := remote.NewTransport(d)
	require.NoError(t, err)
	defer transport.Close()
	require.NoError(t, transport.Open(context.Background(), nil, sessionID))

	// A message is sealed: its blocks are the wire's encrypted blocks.
	var body map[string]any
	f.on("POST /sessions/"+sessionID+"/message/send", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		body = rec.body
		answer(w, 200, map[string]any{"turn_id": "t1"})
		return true
	})
	_, _, err = transport.SendMessage(context.Background(), sessionID, agents.UserText("secret"), nil, "")
	require.NoError(t, err)
	blocks, ok := body["message"].([]any)
	require.True(t, ok, "%v", body)
	sealed, ok := blocks[0].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "encrypted", sealed["type"])
	assert.NotContains(t, fmt.Sprint(body), "secret")

	// A sealed frame the server sends opens before it reaches the reader.
	sealedEntry, err := key.Seal(map[string]any{"type": "message", "id": "e1", "turn_id": "t1", "role": "assistant",
		"index": float64(0), "content": []any{map[string]any{"type": "text", "text": "the answer"}}})
	require.NoError(t, err)
	f.addEvent(sessionID, map[string]any{"type": "event", "payload": map[string]any{"type": "history_entry_added",
		"entry": map[string]any{"type": "encrypted", "id": "e1", "turn_id": "t1", "role": "assistant", "index": float64(0),
			"encrypted": map[string]any{"field_type": sealedEntry.FieldType, "data": sealedEntry.Data}}}})
	events, _, err := transport.ReadEvents(context.Background(), sessionID, "")
	require.NoError(t, err)
	require.Len(t, events, 1)
	added, ok := events[0].(agents.EntryAdded)
	require.True(t, ok, "%T", events[0])
	message, ok := added.Entry.(agents.MessageEntry)
	require.True(t, ok, "%T", added.Entry)
	assert.Equal(t, "the answer", message.Text())
}

func TestAnEncryptedTransportRefusesAPlainSession(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, map[string]any{"content_encrypted": false})
	key, _ := remote.NewContentKey(testKey, "")
	d := deployment(t, f)
	d.ContentKey = key
	transport, _ := remote.NewTransport(d)
	defer transport.Close()
	err := transport.Open(context.Background(), nil, sessionID)
	var mismatch *agents.SessionEncryptionMismatchError
	require.ErrorAs(t, err, &mismatch)
}

func TestAnEncryptedStartSealsTheInitialTurnAndRefusesAPlainController(t *testing.T) {
	f := newControlPlane(t)
	key, _ := remote.NewContentKey(testKey, "")
	d := deployment(t, f)
	d.ContentKey = key
	var body map[string]any
	f.on("POST /sessions", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		body = rec.body
		return false
	})
	transport, err := remote.NewTransport(d)
	require.NoError(t, err)
	defer transport.Close()
	sessionID, _, err := transport.StartSession(context.Background(), nil, agents.StartRequest{IdempotencyKey: "k",
		Message: agents.UserText("secret")})
	require.NoError(t, err)
	assert.NotEmpty(t, sessionID)
	assert.Equal(t, true, body["content_encrypted"], "the start says the Session is encrypted")
	initial, ok := body["initial_turn"].(map[string]any)
	require.True(t, ok, "%v", body)
	blocks, ok := initial["message"].([]any)
	require.True(t, ok)
	assert.Equal(t, "encrypted", blocks[0].(map[string]any)["type"])
	assert.NotContains(t, fmt.Sprint(body), "secret")

	// A control plane that does not run encrypted Sessions is refused before anything is sent.
	f.on("GET /controller", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		answer(w, 200, map[string]any{"version": "test", "features": []string{}})
		return true
	})
	plainDeployment := deployment(t, f)
	plainDeployment.ContentKey = key
	plain, _ := remote.NewTransport(plainDeployment)
	defer plain.Close()
	_, _, err = plain.StartSession(context.Background(), nil, agents.StartRequest{})
	var sdk *agents.SdkError
	require.ErrorAs(t, err, &sdk)
	assert.Contains(t, sdk.Message, "does not run encrypted Sessions")
}

type failingReader struct{}

func (failingReader) Read([]byte) (int, error) { return 0, errors.New("no entropy") }

// withoutEntropy makes every seal fail to draw a nonce while fn runs.
func withoutEntropy(t *testing.T, fn func()) {
	saved := rand.Reader
	rand.Reader = failingReader{}
	defer func() { rand.Reader = saved }()
	fn()
}

func TestSealDocumentFailsClosed(t *testing.T) {
	key, err := remote.NewContentKey(testKey, "")
	require.NoError(t, err)
	withoutEntropy(t, func() {
		_, err = key.Seal("secret")
	})
	require.Error(t, err)
}

// A context message that cannot be sealed is never sent in clear.
func TestAnEncryptedSendMessageFailsClosedOnASealingError(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, map[string]any{"content_encrypted": true})
	key, _ := remote.NewContentKey(testKey, "")
	d := deployment(t, f)
	d.ContentKey = key
	transport, _ := remote.NewTransport(d)
	defer transport.Close()
	require.NoError(t, transport.Open(context.Background(), nil, sessionID))
	sent := false
	f.on("POST /sessions/"+sessionID+"/message/send", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		sent = true
		answer(w, 200, map[string]any{"turn_id": "t1"})
		return true
	})
	contextText := "secret context"
	// The message itself is already sealed, so only the context message needs a nonce.
	sealed, err := remote.SealedBlocks(key, agents.UserText("hi"))
	require.NoError(t, err)
	var message agents.ContentBlocks
	for _, raw := range sealed {
		block, err := agents.DecodeContentBlock(raw)
		require.NoError(t, err)
		message = append(message, block)
	}
	withoutEntropy(t, func() {
		_, _, err = transport.SendMessage(context.Background(), sessionID, message, &contextText, "key-1")
	})
	require.Error(t, err)
	assert.ErrorIs(t, err, agents.ErrAgents)
	assert.False(t, sent, "nothing is sent when sealing fails")
}

func TestAnEncryptedStartSealsSessionInputsAndAdditionalInstructions(t *testing.T) {
	f := newControlPlane(t)
	key, _ := remote.NewContentKey(testKey, "")
	d := deployment(t, f)
	d.ContentKey = key
	var body map[string]any
	f.on("POST /sessions", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		body = rec.body
		return false
	})
	transport, err := remote.NewTransport(d)
	require.NoError(t, err)
	defer transport.Close()
	model := "mistral-medium-latest"
	_, _, err = transport.StartSession(context.Background(), nil, agents.StartRequest{IdempotencyKey: "k",
		SessionInputs: map[string]json.RawMessage{"repository": json.RawMessage(`{"name":"secret-repo"}`)},
		Agent: &agents.SessionAgentCustomization{AdditionalInstructions: "secret instructions",
			SessionAgentSettingsPatch: agents.SessionAgentSettingsPatch{Model: &model}}})
	require.NoError(t, err)
	assert.NotContains(t, fmt.Sprint(body), "secret")
	assert.Nil(t, body["session_inputs"], "the inputs go sealed only")
	// The completion's settings go in clear; the instructions are sealed and left empty in clear.
	assert.Equal(t, map[string]any{"model": model, "additional_instructions": ""}, body["agent"])

	sealedInputs, err := json.Marshal(body["encrypted_session_inputs"])
	require.NoError(t, err)
	var inputs remote.EncryptedValue
	require.NoError(t, json.Unmarshal(sealedInputs, &inputs))
	opened, err := key.Open(inputs)
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"repository": map[string]any{"name": "secret-repo"}}, opened)

	sealedInstructions, err := json.Marshal(body["encrypted_additional_instructions"])
	require.NoError(t, err)
	var instructions remote.EncryptedValue
	require.NoError(t, json.Unmarshal(sealedInstructions, &instructions))
	opened, err = key.Open(instructions)
	require.NoError(t, err)
	assert.Equal(t, "secret instructions", opened)
}

func TestAStartOfAPatchedAgentSendsItsPatchUnderTheCallersChanges(t *testing.T) {
	f := newControlPlane(t)
	const agentID = "0199c5e1-8a3b-7d42-9f20-3c5e7a2b1d81"
	f.on("GET /agents/"+agentID, func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		answer(w, 200, map[string]any{"id": agentID, "name": "patched", "base_agent_id": "base", "is_default": true,
			"settings_patch": map[string]any{"model": "base-model", "temperature": 0.1,
				"environment": map[string]any{"kind": "mistral", "ttl_seconds": 60}}})
		return true
	})
	var body map[string]any
	f.on("POST /sessions", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		body = rec.body
		return false
	})
	d, err := remote.NewDeployment(f.URL, "test-key", agentID, "")
	require.NoError(t, err)
	transport, err := remote.NewTransport(d)
	require.NoError(t, err)
	defer transport.Close()
	model, idle := "session-model", 30
	_, _, err = transport.StartSession(context.Background(), nil, agents.StartRequest{IdempotencyKey: "k",
		Agent: &agents.SessionAgentCustomization{AdditionalInstructions: "more",
			SessionAgentSettingsPatch: agents.SessionAgentSettingsPatch{Model: &model,
				Environment: &agents.SessionSandboxSettingsPatch{IdleTimeoutSeconds: &idle}}}})
	require.NoError(t, err)
	assert.Equal(t, map[string]any{"model": "session-model", "temperature": 0.1,
		"environment":             map[string]any{"kind": "mistral", "ttl_seconds": float64(60), "idle_timeout_seconds": float64(30)},
		"additional_instructions": "more"}, body["agent"])
}
