package tests

import (
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/testsuite"

	agentstesting "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/worker"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// fakeRouter runs a scripted handler for one inbound.
type fakeRouter struct {
	mu       sync.Mutex
	received []worker.InboundEvent
	states   []map[string]any
	handler  func(session *worker.InboundSession, event worker.InboundEvent) error
}

func (r *fakeRouter) HoldsInbound(id string) bool { return id == "my_inbound" }

func (r *fakeRouter) Receive(_ context.Context, _ string, event worker.InboundEvent, session *worker.InboundSession) error {
	r.mu.Lock()
	r.received = append(r.received, event)
	r.states = append(r.states, session.State)
	handler := r.handler
	r.mu.Unlock()
	return handler(session, event)
}

// recordingOutbound collects the events a Session publishes.
type recordingOutbound struct {
	mu     sync.Mutex
	events []json.RawMessage
}

func (o *recordingOutbound) OnEvent(_ context.Context, _ string, event json.RawMessage) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, event)
	return nil
}

// inboundStartInput is a start input whose Session declares the inbound the fake router holds.
func inboundStartInput() sessionworkflow.SessionWorkflowStartInput {
	return sessionworkflow.SessionWorkflowStartInput{SessionID: "11111111-1111-4111-8111-111111111111",
		ApplicationID: "app", ApplicationName: "app", AgentID: "agent", AgentName: "test-agent",
		CreatedAt: "2026-01-01T00:00:00Z",
		Channels: &sessionworkflow.SessionWorkflowChannels{Inbounds: []sessionworkflow.ClassInbound{
			{Kind: "class", ClassPath: "pkg:Inbound", Fields: map[string]any{"id": "my_inbound"}},
		}}}
}

func deliverInbound(env *testsuite.TestWorkflowEnvironment, result *error) {
	env.RegisterDelayedCallback(func() {
		env.UpdateWorkflow(sessionworkflow.DeliverInboundEventUpdateName, "deliver-1", &testsuite.TestUpdateCallback{
			OnAccept:   func() {},
			OnComplete: func(_ any, err error) { *result = err },
		}, sessionworkflow.InboundEventDelivery{InboundID: "my_inbound", DedupKey: "k1", EventType: strPtr("push"),
			Body: map[string]any{"text": "hello"}})
	}, time.Second)
}

func TestInboundEventBecomesThePromptTheHandlerSends(t *testing.T) {
	agent, model := scriptedAgent(t, agentstesting.Reply("done"))
	router := &fakeRouter{handler: func(session *worker.InboundSession, event worker.InboundEvent) error {
		session.State["last"] = event.DedupKey
		return session.SendMessage("A push said hello", "From #general")
	}}
	outbound := &recordingOutbound{}
	env := newEnv(t, worker.Options{Agent: agent, IdleTimeoutSeconds: 3600, InboundRouter: router, OutboundSink: outbound})
	var delivered error
	deliverInbound(env, &delivered)
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow("submit_command", &sessionworkflow.SystemCommand{Type: "system", Action: "stop"})
	}, 3*time.Second)
	env.ExecuteWorkflow(testSessionWorkflow, inboundStartInput())
	require.NoError(t, env.GetWorkflowError())
	require.NoError(t, delivered)
	require.NoError(t, model.AssertConsumed())
	// The model reads the handler's prompt and its context, never the raw event.
	var sawPrompt, sawContext, sawRaw bool
	for _, line := range model.Transcript(0) {
		// Python folds the context into the user message as a <Context> block before the prompt.
		if line == "user: <Context>\n\nFrom #general\n\n</Context>\nA push said hello" {
			sawPrompt, sawContext = true, true
		}
	}
	sawRaw = false
	for _, line := range model.Transcript(0) {
		if len(line) > 0 && line != "" && containsAll(line, "hello") && !containsAll(line, "A push said hello") {
			sawRaw = true
		}
	}
	assert.True(t, sawPrompt, "the handler's prompt reaches the model")
	assert.True(t, sawContext, "the handler's context reaches the model")
	assert.False(t, sawRaw, "the raw event body never reaches the model")
	router.mu.Lock()
	assert.Equal(t, "k1", router.states[0]["last"], "the handler keeps state between events")
	router.mu.Unlock()
	outbound.mu.Lock()
	assert.NotEmpty(t, outbound.events, "the Session's events reach its outbounds")
	outbound.mu.Unlock()
}

func containsAll(line, part string) bool {
	return len(line) >= len(part) && (func() bool {
		for i := 0; i+len(part) <= len(line); i++ {
			if line[i:i+len(part)] == part {
				return true
			}
		}
		return false
	})()
}

func TestInboundEventIsDroppedWhenTheHandlerSendsNoPrompt(t *testing.T) {
	agent, model := scriptedAgent(t)
	router := &fakeRouter{handler: func(*worker.InboundSession, worker.InboundEvent) error { return nil }}
	env := newEnv(t, worker.Options{Agent: agent, IdleTimeoutSeconds: 3600, InboundRouter: router})
	var delivered error
	deliverInbound(env, &delivered)
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow("submit_command", &sessionworkflow.SystemCommand{Type: "system", Action: "stop"})
	}, 3*time.Second)
	env.ExecuteWorkflow(testSessionWorkflow, inboundStartInput())
	require.NoError(t, env.GetWorkflowError())
	require.NoError(t, delivered, "a dropped event is handled")
	assert.Equal(t, 0, model.Used(), "no Turn runs for a dropped event")
}

func TestInboundHandlerFailureIsReportedAndNotRetried(t *testing.T) {
	agent, _ := scriptedAgent(t)
	router := &fakeRouter{handler: func(*worker.InboundSession, worker.InboundEvent) error {
		return assert.AnError
	}}
	env := newEnv(t, worker.Options{Agent: agent, IdleTimeoutSeconds: 3600, InboundRouter: router})
	var delivered error
	deliverInbound(env, &delivered)
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow("submit_command", &sessionworkflow.SystemCommand{Type: "system", Action: "stop"})
	}, 3*time.Second)
	env.ExecuteWorkflow(testSessionWorkflow, inboundStartInput())
	require.NoError(t, env.GetWorkflowError())
	require.Error(t, delivered)
	assert.Contains(t, delivered.Error(), sessionworkflow.InboundHandlerFailed)
}

func TestInboundSessionRefusesASecondPrompt(t *testing.T) {
	session := &worker.InboundSession{}
	require.NoError(t, session.SendMessage("first"))
	assert.Equal(t, "first", session.Prompt())
	err := session.SendMessage("second")
	require.Error(t, err, "a handler sends at most one prompt per event")
	assert.Equal(t, "first", session.Prompt(), "the refusal changes nothing")
}

func TestInboundSessionRefusesAnOverlongContext(t *testing.T) {
	session := &worker.InboundSession{}
	long := make([]byte, sessionworkflow.MessageContextMaxLength+1)
	for i := range long {
		long[i] = 'a'
	}
	err := session.SendMessage("prompt", string(long))
	require.Error(t, err)
}
