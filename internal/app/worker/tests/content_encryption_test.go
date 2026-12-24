package tests

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/worker"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

const testKey = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"

func keyEnv(values map[string]string) func(string) string {
	return func(k string) string { return values[k] }
}

func TestWorkerContentEncryptionMatchesPython(t *testing.T) {
	var oracle map[string]any
	require.NoError(t, json.Unmarshal([]byte(contentEncryptionOracle), &oracle))
	key, err := worker.WorkerContentKey(keyEnv(map[string]string{worker.EncryptionKeyEnv: testKey}))
	require.NoError(t, err)
	require.NotNil(t, key)
	protocol := "session_v1"
	base := func() sessionworkflow.SessionWorkflowStartInput {
		params := sessionworkflow.SessionWorkflowStartInput{SessionID: "s", AgentName: "a"}
		params.SessionProtocol = &protocol
		params.ContentEncrypted = true
		params.EncryptedSessionInputs = oracle["sealed_inputs"].(map[string]any)
		params.EncryptedAdditionalInstructions = oracle["sealed_instr"].(map[string]any)
		model := "m"
		params.Agent = &sessionworkflow.SessionAgentCustomization{Model: &model}
		params.InitialTurn = &sessionworkflow.SessionWorkflowInitialTurn{TurnID: "t1",
			WorkflowUserMessage: sessionworkflow.WorkflowUserMessage{Message: []map[string]any{
				{"type": "encrypted", "encrypted": oracle["sealed_block"]}, {"type": "text", "text": "plain"}}}}
		return params
	}
	opened, err := worker.OpenStartInput(base(), key, false)
	require.NoError(t, err)
	got := map[string]any{"session_inputs": opened.SessionInputs, "additional_instructions": opened.Agent.AdditionalInstructions,
		"model": *opened.Agent.Model, "message": opened.InitialTurn.Message, "encrypted_session_inputs": nil,
		"encrypted_additional_instructions": nil}
	if opened.EncryptedSessionInputs != nil || opened.EncryptedAdditionalInstructions != nil {
		got["encrypted_session_inputs"] = "left"
	}
	encoded, _ := json.Marshal(got)
	want, _ := json.Marshal(oracle["opened"])
	assert.JSONEq(t, string(want), string(encoded), "Go opens what Python sealed, as Python does")

	var refusals []any
	noProtocol := base()
	noProtocol.SessionProtocol = nil
	badSeal := base()
	badSeal.EncryptedSessionInputs = map[string]any{"field_type": "__encrypted_str__", "data": "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}
	for _, params := range []sessionworkflow.SessionWorkflowStartInput{noProtocol, badSeal} {
		_, err := worker.OpenStartInput(params, key, false)
		var refusal *worker.StartInputRefusal
		require.ErrorAs(t, err, &refusal)
		assert.Equal(t, sessionworkflow.FailureStartInputInvalid, refusal.Code)
		refusals = append(refusals, refusal.Message)
	}
	assert.Equal(t, oracle["refusals"], refusals)
	_, err = worker.OpenStartInput(base(), nil, false)
	var refusal *worker.StartInputRefusal
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, oracle["no_key"], refusal.Message)

	continued := base()
	continued.EncryptedSessionInputs, continued.EncryptedAdditionalInstructions, continued.InitialTurn = nil, nil, nil
	continued.SessionInputs = map[string]any{"k": "é"}
	model := "m"
	continued.Agent = &sessionworkflow.SessionAgentCustomization{Model: &model, AdditionalInstructions: "Hi"}
	continued.AppContext = map[string]any{"continue_as_new": map[string]any{"s": 1.0}, "other": 2.0}
	sealed, err := worker.SealedContinueAsNewInput(continued)
	require.NoError(t, err)
	var sessionInputs any
	if sealed.SessionInputs != nil {
		sessionInputs = sealed.SessionInputs
	}
	gotSealed, _ := json.Marshal(map[string]any{"session_inputs": sessionInputs, "encrypted_session_inputs": sealed.EncryptedSessionInputs,
		"encrypted_additional_instructions": sealed.EncryptedAdditionalInstructions, "app_context": sealed.AppContext,
		"agent_instr": sealed.Agent.AdditionalInstructions})
	wantSealed, _ := json.Marshal(oracle["sealed_can"])
	assert.JSONEq(t, string(wantSealed), string(gotSealed))
	back, err := worker.OpenStartInput(sealed, key, true)
	require.NoError(t, err)
	gotBack, _ := json.Marshal(map[string]any{"session_inputs": back.SessionInputs, "instr": back.Agent.AdditionalInstructions,
		"app_context": back.AppContext})
	wantBack, _ := json.Marshal(oracle["round_trip"])
	assert.JSONEq(t, string(wantBack), string(gotBack))
}

func TestWorkerContentKeySettings(t *testing.T) {
	key, err := worker.WorkerContentKey(keyEnv(nil))
	require.NoError(t, err)
	assert.Nil(t, key)
	_, err = worker.WorkerContentKey(keyEnv(map[string]string{worker.EncryptionPreviousKeyEnv: testKey}))
	require.EqualError(t, err, "AGENTS_SDK_ENCRYPTION_PREVIOUS_KEY needs AGENTS_SDK_ENCRYPTION_KEY")
	_, err = worker.WorkerContentKey(keyEnv(map[string]string{worker.EncryptionKeyEnv: "nothex"}))
	require.Error(t, err)
}

func TestSealedCallbackAnswersOpenOnlyInAnEncryptedSession(t *testing.T) {
	key, err := worker.WorkerContentKey(keyEnv(map[string]string{worker.EncryptionKeyEnv: testKey}))
	require.NoError(t, err)
	sealed, err := worker.SealValue(key, map[string]any{"callback_id": "cb", "output": "yes"})
	require.NoError(t, err)
	answer, err := worker.OpenCallbackResult(map[string]any{"callback_id": "cb", "encrypted": sealed}, key, true)
	require.NoError(t, err)
	assert.Equal(t, "yes", answer["output"])
	_, err = worker.OpenCallbackResult(map[string]any{"callback_id": "other", "encrypted": sealed}, key, true)
	require.EqualError(t, err, "A sealed answer names another callback than its plain id")
	_, err = worker.OpenCallbackResult(map[string]any{"callback_id": "cb", "encrypted": sealed}, key, false)
	require.Error(t, err, "a plain Session opens nothing sealed")
	text, err := worker.OpenSealedText("plain", nil, nil, false)
	require.NoError(t, err)
	assert.Equal(t, "plain", text)
}
