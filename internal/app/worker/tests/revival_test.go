package tests

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentstesting "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/worker"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// storedHistory is a stored conversation: the user asked, the agent answered.
func storedHistory(t *testing.T) *sessionworkflow.ReadSessionHistoryResult {
	user, err := sessionworkflow.MarshalHistoryEntry(sessionworkflow.NewMessageHistoryEntry("u1", nil,
		sessionworkflow.MessageHistoryEntryPayload{Role: "user", Content: []sessionworkflow.MessageContentBlock{
			&sessionworkflow.MessageTextContentBlock{Type: "text", Text: "earlier question"}}}))
	require.NoError(t, err)
	assistant, err := sessionworkflow.MarshalHistoryEntry(sessionworkflow.NewMessageHistoryEntry("a1", nil,
		sessionworkflow.MessageHistoryEntryPayload{Role: "assistant", Content: []sessionworkflow.MessageContentBlock{
			&sessionworkflow.MessageTextContentBlock{Type: "text", Text: "earlier answer"}}}))
	require.NoError(t, err)
	return &sessionworkflow.ReadSessionHistoryResult{Messages: []map[string]any{
		decodeEntry(t, user), decodeEntry(t, assistant)}}
}

func decodeEntry(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var decoded map[string]any
	require.NoError(t, json.Unmarshal(raw, &decoded))
	return decoded
}

func TestRevivedSessionOpensWithItsStoredConversation(t *testing.T) {
	agent, model := scriptedAgent(t, agentstesting.Reply("new answer"))
	plane := &fakeControlPlane{history: storedHistory(t)}
	env := newEnv(t, worker.Options{Agent: agent, ControlPlane: plane, IdleTimeoutSeconds: 3600})
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow("submit_command", &sessionworkflow.SystemCommand{Type: "system", Action: "stop"})
	}, time.Second)
	params := startInput(agent, "new question")
	params.IsSessionResurrection = true
	env.ExecuteWorkflow(testSessionWorkflow, params)
	require.NoError(t, env.GetWorkflowError())
	require.NoError(t, model.AssertConsumed())
	var sawQuestion, sawAnswer bool
	for _, line := range model.Transcript(0) {
		if line == "user: earlier question" {
			sawQuestion = true
		}
		if line == "assistant: earlier answer" {
			sawAnswer = true
		}
	}
	assert.True(t, sawQuestion, "the revived Session opens with the stored user message")
	assert.True(t, sawAnswer, "the revived Session opens with the stored answer")
	plane.mu.Lock()
	assert.Contains(t, plane.calls, "read_history")
	plane.mu.Unlock()
}

func TestRevivedSessionTellsTheUserWhenItsHistoryCannotBeRead(t *testing.T) {
	agent, model := scriptedAgent(t, agentstesting.Reply("new answer"))
	plane := &fakeControlPlane{}
	publisher := &recordingPublisher{}
	env := newEnv(t, worker.Options{Agent: agent, ControlPlane: plane, EventPublisher: publisher, IdleTimeoutSeconds: 3600})
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow("submit_command", &sessionworkflow.SystemCommand{Type: "system", Action: "stop"})
	}, time.Second)
	params := startInput(agent, "new question")
	params.IsSessionResurrection = true
	env.ExecuteWorkflow(testSessionWorkflow, params)
	require.NoError(t, env.GetWorkflowError())
	require.NoError(t, model.AssertConsumed())
	var sawQuestion bool
	for _, line := range model.Transcript(0) {
		if line == "user: earlier question" {
			sawQuestion = true
		}
	}
	assert.False(t, sawQuestion, "without a stored history the Session opens with none")
	var alerted bool
	for _, event := range publisher.snapshot() {
		var decoded struct {
			Entry struct {
				Payload struct {
					Type    string          `json:"type"`
					Content json.RawMessage `json:"content"`
				} `json:"payload"`
			} `json:"entry"`
		}
		require.NoError(t, json.Unmarshal(event, &decoded))
		if decoded.Entry.Payload.Type == sessionworkflow.StateAlert &&
			strings.Contains(string(decoded.Entry.Payload.Content), worker.HistoryNotRestored) {
			alerted = true
		}
	}
	assert.True(t, alerted, "the user is told the earlier conversation was lost")
}

func TestASessionThatIsNotRevivedReadsNoHistory(t *testing.T) {
	agent, _ := scriptedAgent(t, agentstesting.Reply("done"))
	plane := &fakeControlPlane{history: storedHistory(t)}
	env := newEnv(t, worker.Options{Agent: agent, ControlPlane: plane, IdleTimeoutSeconds: 3600})
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow("submit_command", &sessionworkflow.SystemCommand{Type: "system", Action: "stop"})
	}, time.Second)
	env.ExecuteWorkflow(testSessionWorkflow, startInput(agent, "hi"))
	require.NoError(t, env.GetWorkflowError())
	plane.mu.Lock()
	defer plane.mu.Unlock()
	assert.NotContains(t, plane.calls, "read_history", "a first run has no history to read")
}
