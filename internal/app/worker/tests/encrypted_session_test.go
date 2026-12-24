package tests

import (
	"bytes"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	commonpb "go.temporal.io/api/common/v1"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	agentstesting "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/worker"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/transport/remote"
)

// recordingCodec records every payload the sealing codec hands Temporal: what Temporal would store.
type recordingCodec struct {
	mu       sync.Mutex
	payloads [][]byte
}

func (c *recordingCodec) Encode(payloads []*commonpb.Payload) ([]*commonpb.Payload, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, payload := range payloads {
		c.payloads = append(c.payloads, append([]byte(nil), payload.GetData()...))
	}
	return payloads, nil
}

func (c *recordingCodec) Decode(payloads []*commonpb.Payload) ([]*commonpb.Payload, error) {
	return payloads, nil
}

func (c *recordingCodec) all() [][]byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([][]byte(nil), c.payloads...)
}

// encryptedEnv is a test environment of a worker with the key, whose payloads go through the sealing codec.
func encryptedEnv(t *testing.T, options worker.Options, key *remote.ContentKey) (*testsuite.TestWorkflowEnvironment, *recordingCodec) {
	t.Helper()
	t.Setenv(worker.EncryptionKeyEnv, testKey)
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.SetTestTimeout(60 * time.Second)
	recorder := &recordingCodec{}
	env.SetDataConverter(converter.NewCodecDataConverter(converter.GetDefaultDataConverter(), recorder,
		&worker.SealingPayloadCodec{Key: key}))
	env.RegisterWorkflowWithOptions(testSessionWorkflow, workflow.RegisterOptions{Name: "test_session"})
	worker.RegisterActivitiesWithEnvForTest(env, options, keyEnv(map[string]string{worker.EncryptionKeyEnv: testKey}))
	return env, recorder
}

const secretQuestion = "what is the launch code"
const secretAnswer = "the code is swordfish"

func TestEncryptedSessionKeepsItsContentSealed(t *testing.T) {
	key, err := worker.WorkerContentKey(keyEnv(map[string]string{worker.EncryptionKeyEnv: testKey}))
	require.NoError(t, err)
	agent, model := scriptedAgent(t, agentstesting.Reply(secretAnswer), agentstesting.Reply("second "+secretAnswer))
	publisher := &recordingPublisher{}
	env, recorder := encryptedEnv(t, worker.Options{Agent: agent, EventPublisher: publisher, IdleTimeoutSeconds: 3600}, key)

	// A message a client sealed: its one block is the wire's encrypted content block.
	block, err := key.Seal(map[string]any{"type": "text", "text": secretQuestion + " again"})
	require.NoError(t, err)
	var verdict sessionworkflow.SessionMessageVerdict
	var updateErr error
	env.RegisterDelayedCallback(func() {
		env.UpdateWorkflow(sessionworkflow.SendMessageUpdateName, "send-1", &testsuite.TestUpdateCallback{
			OnAccept: func() {}, OnReject: func(err error) { updateErr = err },
			OnComplete: func(result any, err error) {
				updateErr = err
				if err == nil {
					verdict = result.(sessionworkflow.SessionMessageVerdict)
				}
			},
		}, &sessionworkflow.SendMessageInput{Message: []map[string]any{{"type": "encrypted",
			"encrypted": map[string]any{"field_type": block.FieldType, "data": block.Data}}},
			Source: "agents_sdk", IdempotencyKey: "33333333-3333-4333-8333-333333333333"})
	}, time.Second)
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow("submit_command", &sessionworkflow.SystemCommand{Type: "system", Action: "stop"})
	}, 3*time.Second)

	sealedInputs, err := worker.SealValue(key, map[string]any{"topic": secretQuestion})
	require.NoError(t, err)
	start := startInput(agent, "")
	protocol := "session_v1"
	start.ContentEncrypted, start.SessionProtocol = true, &protocol
	start.EncryptedSessionInputs = sealedInputs
	firstBlock, err := key.Seal(map[string]any{"type": "text", "text": secretQuestion})
	require.NoError(t, err)
	start.InitialTurn = &sessionworkflow.SessionWorkflowInitialTurn{TurnID: "t1",
		WorkflowUserMessage: sessionworkflow.WorkflowUserMessage{Message: []map[string]any{{"type": "encrypted",
			"encrypted": map[string]any{"field_type": firstBlock.FieldType, "data": firstBlock.Data}}}}}
	env.ExecuteWorkflow(testSessionWorkflow, start)
	require.NoError(t, env.GetWorkflowError())
	var output sessionworkflow.SessionWorkflowOutput
	require.NoError(t, env.GetWorkflowResult(&output))
	require.NoError(t, updateErr)
	assert.True(t, verdict.Accepted)
	require.NoError(t, model.AssertConsumed(), "both Turns ran on the opened messages")
	assert.Equal(t, sessionworkflow.TerminationStopped, *output.TerminationReason)
	assert.Nil(t, output.FinalMessage, "the control plane reads the answer from the sealed events only")

	// No payload Temporal stores holds the Session's content in clear.
	payloads := recorder.all()
	require.NotEmpty(t, payloads)
	sealedPayloads := 0
	for _, payload := range payloads {
		for _, secret := range []string{secretQuestion, "swordfish", "launch code"} {
			assert.NotContains(t, string(payload), secret, "a payload holds content in clear: %s", payload)
		}
		if bytes.Contains(payload, []byte("__encrypted_str__")) {
			sealedPayloads++
		}
	}
	assert.Greater(t, sealedPayloads, 4, "the content-carrying activities ran sealed")

	// The published events are Session v1 states whose entries are sealed with the key; opened, they hold the answer.
	var answers []string
	for _, event := range publisher.snapshot() {
		assert.NotContains(t, string(event), "swordfish")
		var state struct {
			SessionID string         `json:"session_id"`
			Entry     map[string]any `json:"entry"`
		}
		require.NoError(t, json.Unmarshal(event, &state))
		require.Equal(t, "encrypted", state.Entry["type"], "%s", event)
		sealed := state.Entry["encrypted"].(map[string]any)
		// Sealed with the Session's key: a client opens it with its ContentKey, as it opens Python's events.
		opened, err := key.Open(remote.EncryptedValue{FieldType: "__encrypted_str__", Data: sealed["data"].(string)})
		require.NoError(t, err)
		entry := opened.(map[string]any)
		if entry["role"] == "assistant" && entry["generation_status"] == "complete" {
			content := entry["content"].([]any)
			answers = append(answers, content[0].(map[string]any)["text"].(string))
		}
	}
	assert.Equal(t, []string{secretAnswer, "second " + secretAnswer}, answers)
}

func TestSealedActivitiesRoundTripAndSealTheirFailures(t *testing.T) {
	key, err := worker.WorkerContentKey(keyEnv(map[string]string{worker.EncryptionKeyEnv: testKey}))
	require.NoError(t, err)
	agent, _ := scriptedAgent(t)
	// An encrypted Session whose start input names a child without a control plane: open_session refuses it, and
	// the refusal travels sealed.
	env, recorder := encryptedEnv(t, worker.Options{Agent: agent}, key)
	start := startInput(agent, "hi")
	protocol := "session_v1"
	start.ContentEncrypted, start.SessionProtocol = true, &protocol
	start.ChildSession = map[string]any{"session_id": "child"}
	start.SubagentPolicy = &sessionworkflow.SubagentPolicy{ConcurrentChildTurnLimit: 2, MaxDepth: 1}
	env.ExecuteWorkflow(testSessionWorkflow, start)
	require.NoError(t, env.GetWorkflowError())
	var output sessionworkflow.SessionWorkflowOutput
	require.NoError(t, env.GetWorkflowResult(&output))
	require.NotNil(t, output.FailureCode)
	assert.Equal(t, sessionworkflow.FailureStartInputInvalid, *output.FailureCode, "the sealed failure opened to its type")
	for _, payload := range recorder.all() {
		assert.NotContains(t, string(payload), "Child Session requires", "the failure's message stays sealed")
	}
}

func TestAKeyedWorkerRefusesThePlainFormOfItsActivities(t *testing.T) {
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestActivityEnvironment()
	agent, _ := scriptedAgent(t)
	worker.RegisterActivitiesWithEnvForTest(env, worker.Options{Agent: agent},
		keyEnv(map[string]string{worker.EncryptionKeyEnv: testKey}))
	_, err := env.ExecuteActivity("close_session", map[string]any{"SessionID": "s"})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "This worker runs only encrypted Sessions")
}
