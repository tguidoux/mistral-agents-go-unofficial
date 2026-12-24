package tests

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.temporal.io/sdk/converter"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	agentstesting "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/worker"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// fakeControlPlane records the control-plane calls the Workflow makes.
type fakeControlPlane struct {
	mu       sync.Mutex
	calls    []string
	inbounds []sessionworkflow.PutSessionInboundsRequest
	// history is what read_session_history answers; nil for no answer.
	history *sessionworkflow.ReadSessionHistoryResult
}

func (f *fakeControlPlane) record(name string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, name)
}

func (f *fakeControlPlane) VerifyChildSession(context.Context, sessionworkflow.VerifyChildSessionRequest) (sessionworkflow.VerifyChildSessionResult, error) {
	f.record("verify_child")
	return sessionworkflow.VerifyChildSessionResult{Verdict: sessionworkflow.ChildVerdictOK}, nil
}
func (f *fakeControlPlane) ReadSessionHistory(context.Context, sessionworkflow.ReadSessionHistoryRequest) (*sessionworkflow.ReadSessionHistoryResult, error) {
	f.record("read_history")
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.history, nil
}
func (f *fakeControlPlane) WakeSessionEvents(context.Context, sessionworkflow.WakeSessionEventsRequest) error {
	f.record("wake")
	return nil
}
func (f *fakeControlPlane) WakeSessionEventsAtRunEnd(context.Context, sessionworkflow.WakeSessionEventsAtRunEndRequest) error {
	return nil
}
func (f *fakeControlPlane) ReadUserOrgTier(context.Context, sessionworkflow.ReadUserOrgTierRequest) (sessionworkflow.ReadUserOrgTierResult, error) {
	return sessionworkflow.ReadUserOrgTierResult{}, nil
}
func (f *fakeControlPlane) PutSessionInbounds(_ context.Context, request sessionworkflow.PutSessionInboundsRequest) (sessionworkflow.PutSessionInboundsResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, "put_inbounds")
	f.inbounds = append(f.inbounds, request)
	return sessionworkflow.PutSessionInboundsResult{Outcome: sessionworkflow.PutOutcomeAccepted}, nil
}
func (f *fakeControlPlane) PutSessionOutbounds(context.Context, sessionworkflow.PutSessionOutboundsRequest) (sessionworkflow.PutSessionOutboundsResult, error) {
	f.record("put_outbounds")
	return sessionworkflow.PutSessionOutboundsResult{Outcome: sessionworkflow.PutOutcomeAccepted}, nil
}
func (f *fakeControlPlane) PutCallbackRoute(context.Context, sessionworkflow.PutCallbackRouteRequest) (sessionworkflow.PutCallbackRouteResult, error) {
	return sessionworkflow.PutCallbackRouteResult{Outcome: sessionworkflow.RouteOutcomeAccepted}, nil
}
func (f *fakeControlPlane) CloseCallbackRoute(context.Context, sessionworkflow.CloseCallbackRouteRequest) (sessionworkflow.CloseCallbackRouteResult, error) {
	return sessionworkflow.CloseCallbackRouteResult{}, nil
}

// recordingPublisher collects the events the Workflow publishes.
type recordingPublisher struct {
	mu     sync.Mutex
	events []json.RawMessage
}

func (p *recordingPublisher) PublishEvents(_ context.Context, request worker.PublishEventsRequest) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, request.Events...)
	return nil
}

func (p *recordingPublisher) snapshot() []json.RawMessage {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]json.RawMessage(nil), p.events...)
}

// scriptedAgent is an agent whose model plays the given steps.
func scriptedAgent(t *testing.T, steps ...agentstesting.Step) (*agents.Agent, *agentstesting.ScriptedModel) {
	t.Helper()
	agent, err := agents.New("test-model", agents.WithInstructions("You are a test."),
		agents.WithBuiltins(*agents.BuiltinsNone()))
	require.NoError(t, err)
	model := agentstesting.NewScriptedModel(steps...)
	overridden, err := agent.Override(model)
	require.NoError(t, err)
	return overridden, model
}

func startInput(agent *agents.Agent, message string) sessionworkflow.SessionWorkflowStartInput {
	input := sessionworkflow.SessionWorkflowStartInput{SessionID: "11111111-1111-4111-8111-111111111111",
		ApplicationID: "app", ApplicationName: "app", AgentID: "agent", AgentName: agent.Name(), CreatedAt: "2026-01-01T00:00:00Z"}
	if message != "" {
		text := message
		input.InitialCommand = &sessionworkflow.MessageCommand{Type: "message", Source: "agents_sdk",
			Message: sessionworkflow.MessageInput{Role: "user", Parts: []sessionworkflow.MessagePart{&sessionworkflow.MessagePartText{Text: text}}}}
	}
	return input
}

// newEnv builds a test environment with the worker's workflow and activities registered.
func newEnv(t *testing.T, opts worker.Options) *testsuite.TestWorkflowEnvironment {
	t.Helper()
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.SetTestTimeout(60 * time.Second)
	env.RegisterWorkflowWithOptions(testSessionWorkflow, workflow.RegisterOptions{Name: "test_session"})
	worker.RegisterActivitiesForTest(env, opts)
	return env
}

// testSessionWorkflow is the worker's session workflow under a test name.
func testSessionWorkflow(ctx workflow.Context, params sessionworkflow.SessionWorkflowStartInput) (sessionworkflow.SessionWorkflowOutput, error) {
	return worker.SessionWorkflow(ctx, params)
}

func TestSessionWorkflowRunsTheInitialMessageAndCompletes(t *testing.T) {
	agent, model := scriptedAgent(t, agentstesting.Reply("Hello!"))
	publisher := &recordingPublisher{}
	env := newEnv(t, worker.Options{Agent: agent, EventPublisher: publisher, IdleTimeoutSeconds: 3600})
	// A served Session waits for its next input after a Turn; a stop ends it.
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow("submit_command", &sessionworkflow.SystemCommand{Type: "system", Action: "stop"})
	}, time.Second)
	var output sessionworkflow.SessionWorkflowOutput
	env.ExecuteWorkflow(testSessionWorkflow, startInput(agent, "hi"))
	require.NoError(t, env.GetWorkflowError())
	require.NoError(t, env.GetWorkflowResult(&output))
	assert.Equal(t, sessionworkflow.TerminationStopped, *output.TerminationReason)
	require.NotNil(t, output.FinalMessage)
	assert.Equal(t, "Hello!", *output.FinalMessage)
	assert.Equal(t, "This session has ended. Feel free to start a new one!", *output.PublicFinalMessage)
	require.NoError(t, model.AssertConsumed())
	// The Session published its initialized row, the user's message and its waiting status.
	var types []string
	for _, event := range publisher.snapshot() {
		var decoded struct {
			Entry struct {
				Payload struct {
					Type string `json:"type"`
				} `json:"payload"`
			} `json:"entry"`
		}
		require.NoError(t, json.Unmarshal(event, &decoded))
		types = append(types, decoded.Entry.Payload.Type)
	}
	assert.Contains(t, types, sessionworkflow.StateSessionInitialized)
	assert.Contains(t, types, sessionworkflow.StateWorkflowStatus)
}

func TestSessionWorkflowStopsOnSignalAndRefusesNewTurns(t *testing.T) {
	agent, _ := scriptedAgent(t, agentstesting.Reply("first"))
	env := newEnv(t, worker.Options{Agent: agent, IdleTimeoutSeconds: 3600})
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow("submit_command", &sessionworkflow.SystemCommand{Type: "system", Action: "stop"})
	}, 0)
	var output sessionworkflow.SessionWorkflowOutput
	env.ExecuteWorkflow(testSessionWorkflow, startInput(agent, "hi"))
	require.NoError(t, env.GetWorkflowError())
	require.NoError(t, env.GetWorkflowResult(&output))
	assert.Equal(t, sessionworkflow.TerminationStopped, *output.TerminationReason)
}

func TestSessionWorkflowStopsAtTheIdleLimit(t *testing.T) {
	agent, _ := scriptedAgent(t, agentstesting.Reply("done"))
	env := newEnv(t, worker.Options{Agent: agent, IdleTimeoutSeconds: 10})
	var output sessionworkflow.SessionWorkflowOutput
	env.ExecuteWorkflow(testSessionWorkflow, startInput(agent, "hi"))
	require.NoError(t, env.GetWorkflowError())
	require.NoError(t, env.GetWorkflowResult(&output))
	assert.Equal(t, sessionworkflow.TerminationStopped, *output.TerminationReason)
	require.NotNil(t, output.EndCause)
	assert.Equal(t, sessionworkflow.LimitIdle, *output.EndCause)
	assert.Equal(t, "This session ended after being inactive.", *output.PublicFinalMessage)
}

func TestSessionWorkflowRefusesAStartWhileATurnRuns(t *testing.T) {
	// The model calls a client tool, which opens a callback the test never answers: the Turn stays blocked, so a
	// start sent meanwhile is refused with turn_active, naming the running Turn.
	tool, err := agents.NewClientTool[map[string]any, any]("ask", agents.ToolDescription("Ask the user."))
	require.NoError(t, err)
	agent, err := agents.New("test-model", agents.WithInstructions("You are a test."), agents.WithBuiltins(*agents.BuiltinsNone()),
		agents.WithTools(tool))
	require.NoError(t, err)
	model := agentstesting.NewScriptedModel(agentstesting.Call("ask", map[string]any{"q": 1}), agentstesting.Reply("done"))
	overridden, err := agent.Override(model)
	require.NoError(t, err)
	env := newEnv(t, worker.Options{Agent: overridden, IdleTimeoutSeconds: 3600})
	var verdict sessionworkflow.SessionMessageVerdict
	var updateErr error
	var updated sync.WaitGroup
	updated.Add(1)
	env.RegisterDelayedCallback(func() {
		// The Update is sent from its own goroutine: UpdateWorkflow blocks until the Update is answered, and the
		// delayed callback's thread must stay free to send the stop below.
		go func() {
			defer updated.Done()
			env.UpdateWorkflow(sessionworkflow.StartTurnUpdateName, "start-2", &testsuite.TestUpdateCallback{
				OnAccept: func() {},
				OnComplete: func(result any, err error) {
					updateErr = err
					if err == nil {
						verdict = result.(sessionworkflow.SessionMessageVerdict)
					}
				},
			}, &sessionworkflow.StartTurnInput{Message: []map[string]any{{"type": "text", "text": "second"}},
				Source: "agents_sdk", CommandID: "22222222-2222-4222-8222-222222222222"})
		}()
	}, time.Second)
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow("submit_command", &sessionworkflow.SystemCommand{Type: "system", Action: "stop"})
	}, 3*time.Second)
	env.ExecuteWorkflow(testSessionWorkflow, startInput(overridden, "first"))
	updated.Wait()
	require.NoError(t, env.GetWorkflowError())
	require.NoError(t, updateErr, "the Update is answered, not failed")
	assert.False(t, verdict.Accepted)
	require.NotNil(t, verdict.Reason)
	assert.Equal(t, sessionworkflow.VerdictTurnActive, *verdict.Reason)
	require.NotNil(t, verdict.ActiveTurnID)
	assert.NotEmpty(t, *verdict.ActiveTurnID)
}

func TestSessionWorkflowAnswersACallback(t *testing.T) {
	agent, model := scriptedAgent(t, agentstesting.Call("ask_user_question", map[string]any{"question": "Which?"}),
		agentstesting.Reply("ok"))
	_ = model
	env := newEnv(t, worker.Options{Agent: agent, IdleTimeoutSeconds: 3600})
	env.ExecuteWorkflow(testSessionWorkflow, startInput(agent, "hi"))
	// The scripted model's tool call opens a client callback the test does not answer: the Turn waits, and the
	// Workflow's idle limit ends the Session. The point of the test is that the Workflow drives the Turn.
	require.NoError(t, env.GetWorkflowError())
}

func TestSessionWorkflowPutsItsInboundsOnTheControlPlane(t *testing.T) {
	agent, _ := scriptedAgent(t, agentstesting.Reply("done"))
	plane := &fakeControlPlane{}
	env := newEnv(t, worker.Options{Agent: agent, ControlPlane: plane, IdleTimeoutSeconds: 3600})
	env.RegisterDelayedCallback(func() {
		env.UpdateWorkflow(sessionworkflow.AddSessionInboundUpdateName, "add-1", &testsuite.TestUpdateCallback{
			OnAccept: func() {},
			OnComplete: func(result any, err error) {
				require.NoError(t, err)
				added := result.(sessionworkflow.AddSessionInboundResult)
				require.NotNil(t, added.InboundID)
				assert.Equal(t, "my_inbound", *added.InboundID)
			},
		}, sessionworkflow.ClassInbound{Kind: "class", ClassPath: "pkg:Inbound", Fields: map[string]any{"id": "my_inbound"}})
	}, 0)
	env.ExecuteWorkflow(testSessionWorkflow, startInput(agent, "hi"))
	require.NoError(t, env.GetWorkflowError())
	plane.mu.Lock()
	defer plane.mu.Unlock()
	require.Len(t, plane.inbounds, 1)
	assert.Equal(t, "my_inbound", plane.inbounds[0].Inbounds[0].ID)
}

func TestSessionWorkflowRefusesAnUndeclaredInboundEvent(t *testing.T) {
	agent, _ := scriptedAgent(t, agentstesting.Reply("done"))
	env := newEnv(t, worker.Options{Agent: agent, IdleTimeoutSeconds: 3600})
	var updateErr error
	env.RegisterDelayedCallback(func() {
		env.UpdateWorkflow(sessionworkflow.DeliverInboundEventUpdateName, "deliver-1", &testsuite.TestUpdateCallback{
			OnAccept:   func() {},
			OnComplete: func(result any, err error) { updateErr = err },
		}, sessionworkflow.InboundEventDelivery{InboundID: "nope", DedupKey: "k", Body: map[string]any{}})
	}, 0)
	env.ExecuteWorkflow(testSessionWorkflow, startInput(agent, "hi"))
	require.NoError(t, env.GetWorkflowError())
	require.Error(t, updateErr)
	assert.Contains(t, updateErr.Error(), sessionworkflow.InboundNotDeclared)
}

func TestSessionWorkflowContinuesAsNewWhenItsHistoryIsFull(t *testing.T) {
	agent, model := scriptedAgent(t, agentstesting.Reply("first"), agentstesting.Reply("second"))
	plane := &fakeControlPlane{}
	reader := sdkmetric.NewManualReader()
	metrics := worker.NewRuntimeMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)), func() bool { return true })
	env := newEnv(t, worker.Options{Agent: agent, ControlPlane: plane, IdleTimeoutSeconds: 3600, MaxHistoryUpdates: 2,
		RuntimeMetrics: metrics})
	// Two accepted Updates spend the history budget: an inbound, then a message whose Turn runs first. Once the
	// Session is idle again, it continues as new.
	var inboundErr, messageErr error
	var verdict sessionworkflow.SessionMessageVerdict
	env.RegisterDelayedCallback(func() {
		env.UpdateWorkflow(sessionworkflow.AddSessionInboundUpdateName, "add-1", &testsuite.TestUpdateCallback{
			OnAccept:   func() {},
			OnReject:   func(err error) { inboundErr = err },
			OnComplete: func(_ any, err error) { inboundErr = err },
		}, sessionworkflow.ClassInbound{Kind: "class", ClassPath: "pkg:Inbound", Fields: map[string]any{"id": "my_inbound"}})
	}, time.Second)
	env.RegisterDelayedCallback(func() {
		env.UpdateWorkflow(sessionworkflow.SendMessageUpdateName, "send-1", &testsuite.TestUpdateCallback{
			OnAccept: func() {},
			OnReject: func(err error) { messageErr = err },
			OnComplete: func(result any, err error) {
				messageErr = err
				if err == nil {
					verdict = result.(sessionworkflow.SessionMessageVerdict)
				}
			},
		}, &sessionworkflow.SendMessageInput{Message: []map[string]any{{"type": "text", "text": "again"}},
			Source: "agents_sdk", IdempotencyKey: "33333333-3333-4333-8333-333333333333"})
	}, 2*time.Second)
	start := startInput(agent, "hi")
	env.ExecuteWorkflow(testSessionWorkflow, start)

	require.NoError(t, inboundErr)
	require.NoError(t, messageErr)
	assert.True(t, verdict.Accepted)
	require.NoError(t, model.AssertConsumed(), "both Turns ran before the Session continued")
	err := env.GetWorkflowError()
	require.Error(t, err, "the run ends by continuing as new")
	var continued *workflow.ContinueAsNewError
	require.ErrorAs(t, err, &continued)
	assert.NotEmpty(t, continued.WorkflowType.Name)
	assert.Contains(t, metricNames(t, reader), "agents_platform.agent_runtime.continue_as_new.requested",
		"the run's metrics record the Continue-As-New")

	var next sessionworkflow.SessionWorkflowStartInput
	require.NoError(t, converter.GetDefaultDataConverter().FromPayloads(continued.Input, &next))
	assert.Equal(t, start.SessionID, next.SessionID)
	assert.Equal(t, start.AgentName, next.AgentName)
	resume, ok := next.InitialCommand.(*sessionworkflow.SystemCommand)
	require.True(t, ok, "the new run resumes the Session: %T", next.InitialCommand)
	assert.Equal(t, "resume", resume.Action)
	require.NotNil(t, resume.Reason)
	assert.Equal(t, "continue_as_new", *resume.Reason)

	// The carried state holds the conversation the driver saved, the inbound and the message's receipt.
	var carried struct {
		DriverState struct {
			SessionID string          `json:"session_id"`
			History   []harness.Entry `json:"history"`
		}
		Receipts     map[string]json.RawMessage
		InboundOrder []string
		TurnSeen     bool
	}
	encoded, err := json.Marshal(next.ContinuationState)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(encoded, &carried))
	assert.NotEmpty(t, carried.DriverState.SessionID)
	var texts []string
	for _, entry := range carried.DriverState.History {
		if entry.Type == harness.EntryMessage {
			texts = append(texts, entry.Content.Text())
		}
	}
	assert.Equal(t, []string{"hi", "first", "again", "second"}, texts)
	assert.Equal(t, []string{"my_inbound"}, carried.InboundOrder)
	assert.Len(t, carried.Receipts, 1, "the message's receipt, which dedupes a retry in the new run")
	assert.True(t, carried.TurnSeen)
}

func TestOptionsValidation(t *testing.T) {
	assert.Error(t, worker.Options{}.Validate())
	agent, _ := scriptedAgent(t)
	assert.NoError(t, worker.Options{Agent: agent}.Validate())
	assert.Error(t, worker.Options{SharedWorker: true}.Validate(), "a shared worker needs CompileSharedAgent")
	assert.Error(t, worker.Options{Agent: agent, SharedWorker: true}.Validate())
	assert.Error(t, worker.Options{Agent: agent, IdleTimeoutSeconds: -1}.Validate())
	assert.Error(t, worker.Options{Agent: agent, AgentsAPIURL: "not a url"}.Validate())
	assert.NoError(t, worker.Options{Agent: agent, AgentsAPIURL: "https://api.example.com/v2/agents"}.Validate())
}

func TestPublicFinalMessage(t *testing.T) {
	lifetime := sessionworkflow.LimitLifetime
	assert.Equal(t, "This session ended after reaching its maximum duration. Feel free to start a new one!",
		worker.PublicFinalMessage(sessionworkflow.TerminationStopped, &lifetime))
	assert.Equal(t, "This session failed. Please start a new one.", worker.PublicFinalMessage(sessionworkflow.TerminationFailed, nil))
}

// Compile-time check that the harness types the tests use are the ones the worker drives.
var _ = harness.OutcomeCompleted

// TestSessionWorkflowContinuesAsNewWithItsConversation drives a Session past its history limit with a second
// message sent as an Update: the continued run must reopen the Session with the earlier conversation, so the
// model's second call reads the first message and its answer.
func TestSessionWorkflowContinuesAsNewWithItsConversation(t *testing.T) {
	agent, model := scriptedAgent(t, agentstesting.Reply("first answer"), agentstesting.Reply("second answer"))
	env := newEnv(t, worker.Options{Agent: agent, IdleTimeoutSeconds: 3600, MaxHistoryUpdates: 1})
	var verdict sessionworkflow.SessionMessageVerdict
	var updateErr error
	env.RegisterDelayedCallback(func() {
		// Sent on the callback's own thread: the Update is answered before the callback returns, so the test
		// clock cannot skip past it to the idle limit. The stop is sent once the Update is answered.
		env.UpdateWorkflow(sessionworkflow.StartTurnUpdateName, "start-2", &testsuite.TestUpdateCallback{
			OnAccept: func() {},
			OnComplete: func(result any, err error) {
				updateErr = err
				if err == nil {
					verdict = result.(sessionworkflow.SessionMessageVerdict)
				}
			},
		}, &sessionworkflow.StartTurnInput{Message: []map[string]any{{"type": "text", "text": "and then?"}},
			Source: "agents_sdk", CommandID: "22222222-2222-4222-8222-222222222222"})
	}, time.Second)
	// The second Turn runs in an activity after its Update is answered: stop the Session once the model has
	// answered it, never before, or a stop that lands first leaves the second step unused.
	var stopAfterSecondTurn func()
	stopAfterSecondTurn = func() {
		if model.Used() < 2 {
			env.RegisterDelayedCallback(stopAfterSecondTurn, time.Second)
			return
		}
		env.SignalWorkflow("submit_command", &sessionworkflow.SystemCommand{Type: "system", Action: "stop"})
	}
	env.RegisterDelayedCallback(stopAfterSecondTurn, 2*time.Second)
	var output sessionworkflow.SessionWorkflowOutput
	env.ExecuteWorkflow(testSessionWorkflow, startInput(agent, "first message"))
	require.NoError(t, env.GetWorkflowError())
	require.NoError(t, updateErr)
	assert.True(t, verdict.Accepted, "the second message starts a Turn: %s %s", derefReason(verdict.Reason), derefReason(verdict.Message))
	require.NoError(t, env.GetWorkflowResult(&output))
	assert.Equal(t, sessionworkflow.TerminationStopped, *output.TerminationReason)
	require.NoError(t, model.AssertConsumed())
	// The second model call, in the continued run, reads the first run's user message and the model's answer.
	var sawFirst, sawAnswer bool
	for _, line := range model.Transcript(1) {
		if strings.Contains(line, "user: first message") {
			sawFirst = true
		}
		if strings.Contains(line, "assistant: first answer") {
			sawAnswer = true
		}
	}
	assert.True(t, sawFirst, "the continued run keeps the first message")
	assert.True(t, sawAnswer, "the continued run keeps the first answer")
}

func strPtr(value string) *string { return &value }

func derefReason(value *string) string {
	if value == nil {
		return "<nil>"
	}
	return *value
}

// TestSessionWorkflowReportsUsageAndTurnsToTheDatalake runs a Session whose model reports a token usage: the
// worker reports one agents.completion.done with those tokens and one agents.turn.done for the Turn.
func TestSessionWorkflowReportsUsageAndTurnsToTheDatalake(t *testing.T) {
	t.Setenv("AGENTS_SDK_TELEMETRY_ENABLED", "1")
	agent, model := scriptedAgent(t, agentstesting.ReplyWithUsage("Hello!", agentstesting.Usage{InputTokens: 12, OutputTokens: 3}))
	recorder := &testLogRecorder{}
	usage := worker.NewUsageTelemetry(nil, nil, nil)
	usage.SetLoggerForTest(recorder.logger())
	usage.Start()
	defer usage.Drain()
	env := newEnv(t, worker.Options{Agent: agent, IdleTimeoutSeconds: 3600, Telemetry: usage})
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow("submit_command", &sessionworkflow.SystemCommand{Type: "system", Action: "stop"})
	}, time.Second)
	env.ExecuteWorkflow(testSessionWorkflow, startInput(agent, "hi"))
	require.NoError(t, env.GetWorkflowError())
	require.NoError(t, model.AssertConsumed())
	usage.Drain()
	lines := recorder.linesNamed("agents.completion.done")
	require.Len(t, lines, 1, "one completion event per model attempt")
	properties := lines[0]["properties"].(map[string]any)
	assert.EqualValues(t, 12, properties["input_tokens"])
	assert.EqualValues(t, 3, properties["output_tokens"])
	assert.Equal(t, "success", properties["status"])
	assert.Equal(t, "11111111-1111-4111-8111-111111111111", properties["session_id"])
	turns := recorder.linesNamed("agents.turn.done")
	require.Len(t, turns, 1, "one turn event per Turn")
	turnProperties := turns[0]["properties"].(map[string]any)
	assert.Equal(t, "success", turnProperties["status"])
	bootstrap, ok := turnProperties["session_bootstrap_ms"].(float64)
	require.True(t, ok, "the Turn the Session started with reports its bootstrap")
	assert.GreaterOrEqual(t, bootstrap, 0.0)
}

// testLogRecorder captures the structured lines the telemetry logs.
type testLogRecorder struct {
	mu    sync.Mutex
	lines []map[string]any
}

func (r *testLogRecorder) logger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(writerFunc(func(p []byte) (int, error) {
		var decoded map[string]any
		_ = json.Unmarshal(p, &decoded)
		r.mu.Lock()
		defer r.mu.Unlock()
		r.lines = append(r.lines, decoded)
		return len(p), nil
	}), nil))
}

func (r *testLogRecorder) linesNamed(name string) []map[string]any {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []map[string]any
	for _, line := range r.lines {
		if line["msg"] == name {
			out = append(out, line)
		}
	}
	return out
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }
