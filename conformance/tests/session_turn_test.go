// Package tests checks the Go port against the behaviour the Python SDK documents: each test names the
// docstring or documented rule it mirrors.
package tests

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	agentstesting "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
)

// scripted returns an agent whose model answers with steps, in order.
func scripted(t *testing.T, steps ...agentstesting.Step) (*Agent, *agentstesting.ScriptedModel) {
	t.Helper()
	agent, err := agents.New("mistral-large-latest", agents.WithName("conformance"))
	require.NoError(t, err)
	model := agentstesting.NewScriptedModel(steps...)
	agent, err = agent.Override(model)
	require.NoError(t, err)
	return agent, model
}

type Agent = agents.Agent

func replyText(t *testing.T, state agents.TurnState) string {
	t.Helper()
	require.IsType(t, agents.Completed{}, state)
	text := state.Record().Text
	require.NotNil(t, text)
	return *text
}

// Session: "Binding one with agent.session(session_id) sends no request."
func TestBindingASessionSendsNoRequest(t *testing.T) {
	agent, model := scripted(t)
	session, err := agent.Session("00000000-0000-4000-8000-000000000000")
	require.NoError(t, err)
	assert.Equal(t, "00000000-0000-4000-8000-000000000000", session.ID())
	require.NoError(t, model.AssertConsumed())
}

// Session: "Get one with await agent.start_session()".
func TestStartSessionReturnsAUsableSession(t *testing.T) {
	agent, model := scripted(t, agentstesting.Reply("hi"))
	ctx := context.Background()
	session, err := agent.StartSession(ctx)
	require.NoError(t, err)
	assert.NotEmpty(t, session.ID())
	state, _, err := session.Run(ctx, agents.UserText("hello"))
	require.NoError(t, err)
	assert.Equal(t, "hi", replyText(t, state))
	require.NoError(t, model.AssertConsumed())
}

// Session: "Both keep the agent's output_type for run, and for the get and result of the session's turns."
func TestSessionKeepsTheAgentsOutputType(t *testing.T) {
	agent, model := scripted(t, agentstesting.Reply(`{"name":"Ada","age":36}`))
	ctx := context.Background()
	session, err := agent.StartSession(ctx)
	require.NoError(t, err)
	state, _, err := session.Run(ctx, agents.UserText("who"), agents.WithOutputOf[person]())
	require.NoError(t, err)
	completed, ok := state.(agents.Completed)
	require.True(t, ok, "the turn completes: %T", state)
	who, err := agents.CompletedOutput[person](completed)
	require.NoError(t, err)
	assert.Equal(t, person{Name: "Ada", Age: 36}, who)
	require.NoError(t, model.AssertConsumed())
}

type person struct {
	Name string `json:"name"`
	Age  int    `json:"age"`
}

// Turn: "True for a turn a send started, False for a running turn a send joined. None for a handle that did
// not come from a send, such as one bound by ID."
func TestTurnStartedReflectsHowTheHandleWasObtained(t *testing.T) {
	agent, model := scripted(t, agentstesting.Reply("done"))
	ctx := context.Background()
	session, err := agent.StartSession(ctx)
	require.NoError(t, err)
	turn, err := session.SendMessage(ctx, agents.UserText("go"))
	require.NoError(t, err)
	require.NotNil(t, turn.Started())
	assert.True(t, *turn.Started())
	_, err = turn.Result(ctx)
	require.NoError(t, err)

	bound := session.Turn(turn.ID())
	assert.Nil(t, bound.Started())
	require.NoError(t, model.AssertConsumed())
}

// Turn: "Two handles of the same turn of the same session are equal."
func TestTwoHandlesOfTheSameTurnAreEqual(t *testing.T) {
	agent, _ := scripted(t)
	ctx := context.Background()
	session, err := agent.StartSession(ctx)
	require.NoError(t, err)
	first := session.Turn("turn-1")
	second := session.Turn("turn-1")
	assert.Equal(t, first.ID(), second.ID())
	assert.Equal(t, session.ID(), first.Session().ID())
}

// Turn.steer: "Returns TurnConflict when this turn is no longer the active one: the message is not added."
func TestSteerAfterTheTurnEndedReturnsTurnConflict(t *testing.T) {
	agent, model := scripted(t, agentstesting.Reply("done"))
	ctx := context.Background()
	session, err := agent.StartSession(ctx)
	require.NoError(t, err)
	turn, err := session.SendMessage(ctx, agents.UserText("go"))
	require.NoError(t, err)
	_, err = turn.Result(ctx)
	require.NoError(t, err)

	conflict, err := turn.Steer(ctx, agents.UserText("too late"))
	require.NoError(t, err)
	require.NotNil(t, conflict)
	assert.Equal(t, turn.ID(), conflict.ExpectedTurnID)
	require.NoError(t, model.AssertConsumed())
}

// Turn.answer: "Returns Answered when the callback was open, AlreadySettled when it is no longer open, and
// NotFound when the session never opened it."
func TestAnswerReportsNotFoundForAnUnknownCallback(t *testing.T) {
	agent, model := scripted(t, agentstesting.Reply("done"))
	ctx := context.Background()
	session, err := agent.StartSession(ctx)
	require.NoError(t, err)
	turn, err := session.SendMessage(ctx, agents.UserText("go"))
	require.NoError(t, err)
	_, err = turn.Result(ctx)
	require.NoError(t, err)

	outcome, err := turn.Answer(ctx, "00000000-0000-4000-8000-000000000000", agents.AllowApproval{})
	require.NoError(t, err)
	assert.IsType(t, agents.NotFound{}, outcome)
	require.NoError(t, model.AssertConsumed())
}

// Turn.answer: "ValueError: callback_id is not a UUID (nothing is sent)."
func TestAnswerRefusesACallbackIDThatIsNotAUUID(t *testing.T) {
	agent, _ := scripted(t)
	ctx := context.Background()
	session, err := agent.StartSession(ctx)
	require.NoError(t, err)
	turn := session.Turn("turn-1")
	_, err = turn.Answer(ctx, "not-a-uuid", agents.AllowApproval{})
	require.Error(t, err)
	assert.ErrorIs(t, err, agents.ErrSdk)
}

// Session.run with an idempotency key: a second run with the same key returns the same turn.
func TestIdempotencyKeyReturnsTheSameTurn(t *testing.T) {
	agent, model := scripted(t, agentstesting.Reply("once"))
	ctx := context.Background()
	session, err := agent.StartSession(ctx)
	require.NoError(t, err)
	first, busy, err := session.StartTurn(ctx, agents.UserText("go"), agents.WithIdempotencyKey("key-1"))
	require.Nil(t, busy)
	require.NoError(t, err)
	_, err = first.Result(ctx)
	require.NoError(t, err)
	second, busy, err := session.StartTurn(ctx, agents.UserText("go"), agents.WithIdempotencyKey("key-1"))
	require.NoError(t, err)
	assert.Nil(t, busy)
	assert.Equal(t, first.ID(), second.ID())
	require.NoError(t, model.AssertConsumed())
}

// A turn that is already running makes a second start Busy.
func TestASecondStartWhileATurnRunsIsBusy(t *testing.T) {
	release := make(chan struct{})
	agent, err := agents.New("mistral-large-latest", agents.WithName("conformance"),
		agents.WithTools(mustTool(t, "wait", func(ctx context.Context, in struct{}) (string, error) {
			<-release
			return "released", nil
		}, agents.ToolDescription("Waits until released."))))
	require.NoError(t, err)
	model := agentstesting.NewScriptedModel(
		agentstesting.RunTypescript("async function main() {\n  return await tools.client.wait({});\n}"),
		agentstesting.Reply("done"),
	)
	agent, err = agent.Override(model)
	require.NoError(t, err)
	ctx := context.Background()
	session, err := agent.StartSession(ctx)
	require.NoError(t, err)
	turn, err := session.SendMessage(ctx, agents.UserText("go"))
	require.NoError(t, err)

	// The first turn waits in its tool; a second start reports the running turn.
	_, busy, err := session.StartTurn(ctx, agents.UserText("again"))
	require.NoError(t, err)
	require.NotNil(t, busy)
	assert.Equal(t, turn.ID(), busy.ActiveTurnID)
	close(release)
	_, err = turn.Result(ctx)
	require.NoError(t, err)
	require.NoError(t, model.AssertConsumed())
}

func mustTool[In, Out any](t *testing.T, name string, fn func(ctx context.Context, in In) (Out, error), opts ...agents.ToolOption) *agents.FuncTool {
	t.Helper()
	tool, err := agents.NewTool(name, fn, opts...)
	require.NoError(t, err)
	return tool
}

// Turn.result: "At the WithTimeout deadline it returns the record at that moment."
func TestResultReturnsTheRecordAtTheDeadline(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	agent, err := agents.New("mistral-large-latest", agents.WithName("conformance"),
		agents.WithTools(mustTool(t, "wait", func(ctx context.Context, in struct{}) (string, error) {
			<-release
			return "released", nil
		}, agents.ToolDescription("Waits until released."))))
	require.NoError(t, err)
	agent, err = agent.Override(agentstesting.NewScriptedModel(
		agentstesting.RunTypescript("async function main() {\n  return await tools.client.wait({});\n}"), agentstesting.Reply("done")))
	require.NoError(t, err)
	ctx := context.Background()
	session, err := agent.StartSession(ctx)
	require.NoError(t, err)
	turn, err := session.SendMessage(ctx, agents.UserText("go"))
	require.NoError(t, err)

	state, err := turn.Result(ctx, agents.WithTimeout(200*time.Millisecond))
	require.NoError(t, err)
	assert.IsType(t, agents.Running{}, state)
}

// The ScriptedModel's hint for a tool the model cannot call directly shows a program that runs as given.
func TestTheScriptedModelsHintShowsAProgramThatRuns(t *testing.T) {
	agent, _ := scripted(t, agentstesting.Call("get_weather", map[string]any{"city": "Paris"}), agentstesting.Reply("x"))
	agent, err := agent.With(agents.WithTools(mustTool(t, "get_weather",
		func(ctx context.Context, in struct {
			City string `json:"city"`
		}) (string, error) {
			return "sunny in " + in.City, nil
		}, agents.ToolDescription("Weather."))))
	require.NoError(t, err)
	ctx := context.Background()
	state, err := agent.Run(ctx, agents.UserText("weather?"))
	require.NoError(t, err)
	failed, ok := state.(agents.Failed)
	require.True(t, ok, "%T", state)

	// The hint names the program to script, quoted as a Python string literal; run that very program.
	hint := failed.Error.Message
	start := strings.Index(hint, "agents.testing.run_typescript('")
	require.GreaterOrEqual(t, start, 0, hint)
	literal := hint[start+len("agents.testing.run_typescript('"):]
	end := strings.Index(literal, "')")
	require.GreaterOrEqual(t, end, 0, hint)
	code := strings.ReplaceAll(literal[:end], `\'`, `'`)
	code = strings.ReplaceAll(code, `\\`, `\`)
	require.Contains(t, code, "async function main()")

	agent2, model := scripted(t, agentstesting.RunTypescript(code), agentstesting.Reply("sunny"))
	agent2, err = agent2.With(agents.WithTools(mustTool(t, "get_weather",
		func(ctx context.Context, in struct {
			City string `json:"city"`
		}) (string, error) {
			return "sunny in " + in.City, nil
		}, agents.ToolDescription("Weather."))))
	require.NoError(t, err)
	state, err = agent2.Run(ctx, agents.UserText("weather?"))
	require.NoError(t, err)
	assert.Equal(t, "sunny", replyText(t, state))
	require.NoError(t, model.AssertConsumed())
}
