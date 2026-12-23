package tests

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentstesting "github.com/tguidoux/mistralai-agents-go/agents/testing"
	"github.com/tguidoux/mistralai-agents-go/internal/app/worker"
	"github.com/tguidoux/mistralai-agents-go/internal/sessionworkflow"
)

// runStart runs the Session Workflow on start and returns its output.
func runStart(t *testing.T, start sessionworkflow.SessionWorkflowStartInput) sessionworkflow.SessionWorkflowOutput {
	t.Helper()
	agent, _ := scriptedAgent(t, agentstesting.Reply("never"))
	env := newEnv(t, worker.Options{Agent: agent, IdleTimeoutSeconds: 3600})
	env.ExecuteWorkflow(testSessionWorkflow, start)
	require.NoError(t, env.GetWorkflowError())
	var output sessionworkflow.SessionWorkflowOutput
	require.NoError(t, env.GetWorkflowResult(&output))
	return output
}

func encryptedStart(t *testing.T, sealedInputs map[string]any) sessionworkflow.SessionWorkflowStartInput {
	agent, _ := scriptedAgent(t)
	start := startInput(agent, "")
	protocol := "session_v1"
	start.ContentEncrypted, start.SessionProtocol = true, &protocol
	start.EncryptedSessionInputs = sealedInputs
	return start
}

func assertRefused(t *testing.T, output sessionworkflow.SessionWorkflowOutput, message string) {
	t.Helper()
	require.NotNil(t, output.FailureCode)
	assert.Equal(t, sessionworkflow.FailureStartInputInvalid, *output.FailureCode)
	assert.Equal(t, sessionworkflow.TerminationFailed, *output.TerminationReason)
	require.NotNil(t, output.FinalMessage)
	assert.Equal(t, message, *output.FinalMessage)
}

func TestSessionWorkflowOpensItsStartInputFirst(t *testing.T) {
	key, err := worker.WorkerContentKey(keyEnv(map[string]string{worker.EncryptionKeyEnv: testKey}))
	require.NoError(t, err)
	sealed, err := worker.SealValue(key, map[string]any{"k": "v"})
	require.NoError(t, err)

	t.Run("no key", func(t *testing.T) {
		t.Setenv(worker.EncryptionKeyEnv, "")
		assertRefused(t, runStart(t, encryptedStart(t, sealed)),
			"This worker has no encryption key, so it does not run encrypted Sessions")
	})
	t.Run("another key", func(t *testing.T) {
		t.Setenv(worker.EncryptionKeyEnv, "ff"+testKey[2:])
		assertRefused(t, runStart(t, encryptedStart(t, sealed)),
			"A sealed value of the start does not open with this worker's encryption key")
	})
	t.Run("opened but not sealable by this worker", func(t *testing.T) {
		t.Setenv(worker.EncryptionKeyEnv, testKey)
		assertRefused(t, runStart(t, encryptedStart(t, sealed)),
			"This worker does not seal what an encrypted Session publishes, so it does not run encrypted Sessions")
	})
	t.Run("plain Session on a keyed worker", func(t *testing.T) {
		t.Setenv(worker.EncryptionKeyEnv, testKey)
		agent, _ := scriptedAgent(t)
		assertRefused(t, runStart(t, startInput(agent, "hi")), "This worker runs only encrypted Sessions")
	})
}

func TestContinueAsNewSealsAnEncryptedSessionsContent(t *testing.T) {
	protocol := "session_v1"
	params := sessionworkflow.SessionWorkflowStartInput{SessionID: "s", AgentName: "a"}
	params.ContentEncrypted, params.SessionProtocol = true, &protocol
	params.SessionInputs = map[string]any{"k": "v"}
	carried := []byte(`{"TurnSeen":true,"History":"` + strings.Repeat("x", 70*1024) + `"}`)

	next, err := worker.ContinueAsNewInputForTest(params, carried)
	require.NoError(t, err)
	assert.Nil(t, next.ContinuationState)
	assert.Nil(t, next.SessionInputs)
	assert.True(t, strings.HasPrefix(next.EncryptedContinuationState["data"].(string), "zstd:"))
	assert.NotNil(t, next.EncryptedSessionInputs)

	key, err := worker.WorkerContentKey(keyEnv(map[string]string{worker.EncryptionKeyEnv: testKey}))
	require.NoError(t, err)
	back, err := worker.OpenStartInput(next, key, true)
	require.NoError(t, err)
	assert.Equal(t, true, back.ContinuationState["TurnSeen"])
	assert.Equal(t, map[string]any{"k": "v"}, back.SessionInputs)

	params.ContentEncrypted = false
	plain, err := worker.ContinueAsNewInputForTest(params, carried)
	require.NoError(t, err)
	assert.Nil(t, plain.EncryptedContinuationState, "a plain Session carries its state in clear")
	assert.Equal(t, true, plain.ContinuationState["TurnSeen"])
}
