package tests

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/worker"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// fakeLocalSession is an in-process Session the mailbox holds.
type fakeLocalSession struct {
	mu        sync.Mutex
	prompts   []string
	contexts  []*string
	admitErr  error
	running   bool
	cancelled bool
}

func (s *fakeLocalSession) ID() string { return "local-session" }

func (s *fakeLocalSession) Admit(_ context.Context, delivery sessionworkflow.InboundEventDelivery, prompt string,
	context *string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.admitErr != nil {
		return "", s.admitErr
	}
	s.prompts = append(s.prompts, prompt)
	s.contexts = append(s.contexts, context)
	return "turn-" + delivery.DedupKey, nil
}

func (s *fakeLocalSession) TurnRunning(context.Context, string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.running, nil
}

func (s *fakeLocalSession) Cancel(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cancelled = true
	return nil
}

// fakeHandlers runs a scripted handler for the inbound "in".
type fakeHandlers struct {
	mu       sync.Mutex
	requests []worker.InboundHandlerRequest
	handle   func(request worker.InboundHandlerRequest) (worker.InboundHandlerOutcome, error)
}

func (h *fakeHandlers) InboundIDs() []string { return []string{"in"} }

func (h *fakeHandlers) RunHandler(_ context.Context, request worker.InboundHandlerRequest) (worker.InboundHandlerOutcome, error) {
	h.mu.Lock()
	h.requests = append(h.requests, request)
	h.mu.Unlock()
	return h.handle(request)
}

func text(value string) *string { return &value }

type mailboxFixture struct {
	env      *testsuite.TestWorkflowEnvironment
	host     *worker.MailboxHost
	session  *fakeLocalSession
	handlers *fakeHandlers
	opens    int
	run      func(workflow.Context, sessionworkflow.SessionWorkflowStartInput) (sessionworkflow.SessionWorkflowOutput, error)
}

func newMailbox(t *testing.T, handle func(worker.InboundHandlerRequest) (worker.InboundHandlerOutcome, error)) *mailboxFixture {
	t.Helper()
	fixture := &mailboxFixture{host: worker.NewMailboxHost(), session: &fakeLocalSession{},
		handlers: &fakeHandlers{handle: handle}}
	opener := func(context.Context) (worker.MailboxSession, error) {
		fixture.opens++
		return fixture.session, nil
	}
	name, run, err := worker.BuildMailboxWorkflow(worker.MailboxConfig{AgentName: "my-agent",
		IdleLimit: time.Hour, LifetimeLimit: 24 * time.Hour}, fixture.host, opener, fixture.handlers)
	require.NoError(t, err)
	assert.Equal(t, "my-agent_listen", name)
	fixture.run = run
	var suite testsuite.WorkflowTestSuite
	fixture.env = suite.NewTestWorkflowEnvironment()
	fixture.env.SetTestTimeout(30 * time.Second)
	fixture.env.RegisterWorkflowWithOptions(run, workflow.RegisterOptions{Name: name})
	worker.RegisterMailboxActivities(fixture.env, fixture.host)
	worker.RegisterActivitiesForTest(fixture.env, worker.Options{Agent: nil, SharedWorker: true})
	return fixture
}

func routedStart() sessionworkflow.SessionWorkflowStartInput {
	return sessionworkflow.SessionWorkflowStartInput{SessionID: "22222222-2222-4222-8222-222222222222",
		ApplicationID: "app", AgentID: "agent", AgentName: "my-agent", CreatedAt: "2026-01-01T00:00:00Z",
		InboundStart: &sessionworkflow.InboundSessionStart{InboundID: "in"}}
}

func (f *mailboxFixture) deliver(at time.Duration, key string, result *error) {
	f.env.RegisterDelayedCallback(func() {
		f.env.UpdateWorkflow(sessionworkflow.DeliverInboundEventUpdateName, fmt.Sprint(key, "@", at), &testsuite.TestUpdateCallback{
			OnAccept:   func() {},
			OnReject:   func(err error) { *result = err },
			OnComplete: func(_ any, err error) { *result = err },
		}, sessionworkflow.InboundEventDelivery{InboundID: "in", DedupKey: key, Body: map[string]any{"text": key}})
	}, at)
}

func (f *mailboxFixture) stopAt(at time.Duration) {
	f.env.RegisterDelayedCallback(func() {
		f.env.SignalWorkflow("submit_command", &sessionworkflow.SystemCommand{Type: "system", Action: "stop"})
	}, at)
}

func (f *mailboxFixture) output(t *testing.T) sessionworkflow.SessionWorkflowOutput {
	t.Helper()
	require.True(t, f.env.IsWorkflowCompleted())
	require.NoError(t, f.env.GetWorkflowError())
	var output sessionworkflow.SessionWorkflowOutput
	require.NoError(t, f.env.GetWorkflowResult(&output))
	return output
}

func TestMailboxAdmitsTheHandlersPromptToTheInProcessSession(t *testing.T) {
	f := newMailbox(t, func(request worker.InboundHandlerRequest) (worker.InboundHandlerOutcome, error) {
		return worker.InboundHandlerOutcome{Prompt: text("prompt of " + request.Delivery.DedupKey),
			Context: text("ctx"), State: map[string]any{"seen": request.Delivery.DedupKey}}, nil
	})
	var first, second, duplicate error
	f.deliver(time.Second, "k1", &first)
	f.deliver(2*time.Second, "k2", &second)
	f.deliver(3*time.Second, "k1", &duplicate)
	f.stopAt(4 * time.Second)
	f.env.ExecuteWorkflow(f.run, routedStart())
	output := f.output(t)
	require.NoError(t, first)
	require.NoError(t, second)
	require.Error(t, duplicate, "a handled event is refused by the validator")
	assert.Contains(t, duplicate.Error(), sessionworkflow.InboundEventAlreadyHandled)
	assert.Equal(t, []string{"prompt of k1", "prompt of k2"}, f.session.prompts)
	assert.Equal(t, "ctx", *f.session.contexts[0])
	assert.Equal(t, 1, f.opens, "one in-process Session per mailbox")
	assert.True(t, f.session.cancelled, "an ending mailbox cancels its in-process Session")
	f.handlers.mu.Lock()
	assert.True(t, f.handlers.requests[0].StartsSession, "the router's event opens the Session")
	assert.False(t, f.handlers.requests[1].StartsSession)
	assert.Equal(t, map[string]any{"seen": "k1"}, f.handlers.requests[1].State, "the handlers keep their state")
	f.handlers.mu.Unlock()
	assert.Equal(t, sessionworkflow.TerminationStopped, *output.TerminationReason)
	assert.Equal(t, worker.PublicFinalMessage(sessionworkflow.TerminationStopped, nil), *output.PublicFinalMessage)
}

func TestMailboxCompletesWhenTheOpeningEventIsDropped(t *testing.T) {
	f := newMailbox(t, func(worker.InboundHandlerRequest) (worker.InboundHandlerOutcome, error) {
		return worker.InboundHandlerOutcome{}, nil
	})
	var delivered error
	f.deliver(time.Second, "k1", &delivered)
	f.env.ExecuteWorkflow(f.run, routedStart())
	output := f.output(t)
	require.NoError(t, delivered)
	assert.Equal(t, sessionworkflow.TerminationCompleted, *output.TerminationReason,
		"a dropped opening event frees the router's key")
	assert.Equal(t, 0, f.opens, "no Session opens for a dropped event")
}

func TestMailboxFailsTheUpdateWhenTheHandlerFails(t *testing.T) {
	f := newMailbox(t, func(worker.InboundHandlerRequest) (worker.InboundHandlerOutcome, error) {
		return worker.InboundHandlerOutcome{}, &worker.InboundEventRefusedError{Message: "bad body"}
	})
	var delivered error
	f.deliver(time.Second, "k1", &delivered)
	f.env.ExecuteWorkflow(f.run, routedStart())
	output := f.output(t)
	require.Error(t, delivered)
	assert.Contains(t, delivered.Error(), sessionworkflow.InboundHandlerFailed)
	assert.Equal(t, sessionworkflow.TerminationCompleted, *output.TerminationReason)
	f.handlers.mu.Lock()
	assert.Len(t, f.handlers.requests, 1, "a refused event is not retried")
	f.handlers.mu.Unlock()
}

func TestMailboxRefusesAStartTheRouterDidNotMake(t *testing.T) {
	f := newMailbox(t, nil)
	start := routedStart()
	start.InboundStart = nil
	f.env.ExecuteWorkflow(f.run, start)
	output := f.output(t)
	assert.Equal(t, sessionworkflow.TerminationFailed, *output.TerminationReason)
	assert.Equal(t, sessionworkflow.FailureStartInputInvalid, *output.FailureCode)
	assert.Contains(t, *output.FinalMessage, "only those events start its sessions")
}

func TestMailboxRefusesConsoleMessagesAndInstructions(t *testing.T) {
	f := newMailbox(t, func(worker.InboundHandlerRequest) (worker.InboundHandlerOutcome, error) {
		return worker.InboundHandlerOutcome{Prompt: text("p")}, nil
	})
	var opened error
	f.deliver(time.Second, "k1", &opened)
	var message sessionworkflow.SessionMessageVerdict
	var instructions, verdict sessionworkflow.SessionCommandVerdict
	f.env.RegisterDelayedCallback(func() {
		f.env.UpdateWorkflow(sessionworkflow.SendMessageUpdateName, "m", &testsuite.TestUpdateCallback{
			OnAccept: func() {}, OnReject: func(error) {},
			OnComplete: func(value any, _ error) { message = value.(sessionworkflow.SessionMessageVerdict) },
		}, map[string]any{"message": []any{}})
		f.env.UpdateWorkflow(sessionworkflow.UpsertInstructionsUpdateName, "i", &testsuite.TestUpdateCallback{
			OnAccept: func() {}, OnReject: func(error) {},
			OnComplete: func(value any, _ error) { instructions = value.(sessionworkflow.SessionCommandVerdict) },
		}, map[string]any{"key": "k"})
		f.env.UpdateWorkflow("submit_command_for_verdict", "s", &testsuite.TestUpdateCallback{
			OnAccept: func() {}, OnReject: func(error) {},
			OnComplete: func(value any, _ error) { verdict = value.(sessionworkflow.SessionCommandVerdict) },
		}, &sessionworkflow.SystemCommand{Type: "system", Action: "stop"})
	}, 2*time.Second)
	f.env.ExecuteWorkflow(f.run, routedStart())
	output := f.output(t)
	require.NoError(t, opened)
	assert.False(t, message.Accepted)
	assert.Equal(t, sessionworkflow.VerdictMessageRejected, *message.Reason)
	assert.Contains(t, *message.Message, "Talk to the agent where it runs")
	assert.Equal(t, sessionworkflow.VerdictInstructionsRejected, *instructions.Reason)
	assert.True(t, verdict.Accepted, "a stop ends the mailbox")
	assert.Equal(t, sessionworkflow.TerminationStopped, *output.TerminationReason)
}

func TestMailboxStopsAtTheIdleLimitOnceTheTurnEnded(t *testing.T) {
	f := newMailbox(t, func(worker.InboundHandlerRequest) (worker.InboundHandlerOutcome, error) {
		return worker.InboundHandlerOutcome{Prompt: text("p")}, nil
	})
	var opened error
	f.deliver(time.Second, "k1", &opened)
	f.env.ExecuteWorkflow(f.run, routedStart())
	output := f.output(t)
	require.NoError(t, opened)
	assert.Equal(t, sessionworkflow.TerminationStopped, *output.TerminationReason)
	assert.Equal(t, sessionworkflow.LimitIdle, *output.EndCause)
	assert.True(t, f.session.cancelled)
}

func TestMailboxStopsWhenTheInProcessSessionEnded(t *testing.T) {
	f := newMailbox(t, func(worker.InboundHandlerRequest) (worker.InboundHandlerOutcome, error) {
		return worker.InboundHandlerOutcome{Prompt: text("p")}, nil
	})
	var first, second error
	f.deliver(time.Second, "k1", &first)
	f.env.RegisterDelayedCallback(func() {
		f.session.mu.Lock()
		f.session.admitErr = agents.NewSessionTerminatedError("gone")
		f.session.mu.Unlock()
	}, 2*time.Second)
	f.deliver(3*time.Second, "k2", &second)
	f.env.ExecuteWorkflow(f.run, routedStart())
	output := f.output(t)
	require.NoError(t, first)
	require.Error(t, second, "the event that found the Session ended is refused for now")
	assert.Contains(t, second.Error(), sessionworkflow.VerdictSessionNotAcceptingCommands)
	assert.Equal(t, sessionworkflow.TerminationStopped, *output.TerminationReason)
}

func TestMailboxAnswersBusyWhileTheSessionIsBusy(t *testing.T) {
	f := newMailbox(t, func(worker.InboundHandlerRequest) (worker.InboundHandlerOutcome, error) {
		return worker.InboundHandlerOutcome{Prompt: text("p"), State: map[string]any{"n": 1.0}}, nil
	})
	var first, second error
	f.deliver(time.Second, "k1", &first)
	f.env.RegisterDelayedCallback(func() {
		f.session.mu.Lock()
		f.session.admitErr = agents.NewSessionBusyError("busy", 0)
		f.session.mu.Unlock()
	}, 2*time.Second)
	f.deliver(3*time.Second, "k2", &second)
	f.stopAt(4 * time.Second)
	f.env.ExecuteWorkflow(f.run, routedStart())
	f.output(t)
	require.NoError(t, first)
	require.Error(t, second)
	assert.Contains(t, second.Error(), sessionworkflow.VerdictSessionBusy)
}

func TestMailboxContinuesAsNewCarryingItsLedger(t *testing.T) {
	f := newMailbox(t, func(worker.InboundHandlerRequest) (worker.InboundHandlerOutcome, error) {
		return worker.InboundHandlerOutcome{Prompt: text("p"), State: map[string]any{"n": "x"}}, nil
	})
	var opened error
	f.deliver(time.Second, "k1", &opened)
	f.env.RegisterDelayedCallback(func() { f.env.SetContinueAsNewSuggested(true) }, 2*time.Second)
	f.env.RegisterDelayedCallback(func() {
		f.env.SignalWorkflow("submit_command", &sessionworkflow.SystemCommand{Type: "system", Action: "resume"})
	}, 2*time.Second)
	f.env.ExecuteWorkflow(f.run, routedStart())
	require.True(t, f.env.IsWorkflowCompleted())
	err := f.env.GetWorkflowError()
	require.Error(t, err)
	var continued *workflow.ContinueAsNewError
	require.ErrorAs(t, err, &continued)
	require.NoError(t, opened)
}

// The messages Python 1.2.1's channels_local.too_large printed for the same outcomes (oracle virtualenv).
func TestInboundTooLargeMatchesPython(t *testing.T) {
	prompt := ""
	for range 400000 {
		prompt += "<a>"
	}
	state := ""
	for range 40000 {
		state += "é"
	}
	assert.Equal(t, "the handler sent a prompt of 1200002 bytes, over the 1048576 bytes a session takes in one message: "+
		"a served agent drops the event", worker.InboundTooLarge(worker.InboundHandlerOutcome{Prompt: &prompt}))
	assert.Equal(t, "the handler left a ctx.state of 80008 bytes, over the 65536 bytes a session saves: a served agent "+
		"drops the event", worker.InboundTooLarge(worker.InboundHandlerOutcome{Prompt: text("x"),
		State: map[string]any{"k": state}}))
	assert.Empty(t, worker.InboundTooLarge(worker.InboundHandlerOutcome{Prompt: text("x")}))
}
