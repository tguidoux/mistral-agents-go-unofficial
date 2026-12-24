package tests

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	script "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
)

// newRuntime returns a runtime closed at the end of the test.
func newRuntime(t *testing.T, options agents.LocalRuntimeOptions) *agents.LocalRuntime {
	t.Helper()
	runtime, err := agents.NewLocalRuntime(options)
	require.NoError(t, err)
	t.Cleanup(runtime.Close)
	return runtime
}

// scripted returns the agent answering with steps on its own runtime.
func scripted(t *testing.T, agent *agents.Agent, steps ...script.Step) (*agents.Agent, *script.ScriptedModel) {
	t.Helper()
	model := script.NewScriptedModel(steps...)
	overridden, err := agent.Override(model)
	require.NoError(t, err)
	return overridden.OnRuntime(newRuntime(t, agents.LocalRuntimeOptions{})), model
}

func newAgent(t *testing.T, opts ...agents.Option) *agents.Agent {
	t.Helper()
	agent, err := agents.New("mistral-medium-latest", opts...)
	require.NoError(t, err)
	return agent
}

type weatherIn struct {
	City string `json:"city"`
}

type weatherOut struct {
	Forecast string `json:"forecast"`
}

// weatherTool is a direct tool: these tests script a direct call to it. A tool with the default access is
// called from run_typescript (see TestRunTypescript).
func weatherTool(t *testing.T, opts ...agents.ToolOption) *agents.FuncTool {
	t.Helper()
	tool, err := agents.NewTool("get_weather", func(ctx context.Context, in weatherIn) (weatherOut, error) {
		return weatherOut{Forecast: "Sunny in " + in.City}, nil
	}, append([]agents.ToolOption{agents.ToolDescription("Get the weather of a city."),
		agents.ToolAccess(agents.ToolAccessDirect)}, opts...)...)
	require.NoError(t, err)
	return tool
}

func completed(t *testing.T, state agents.TurnState) agents.Completed {
	t.Helper()
	done, ok := state.(agents.Completed)
	require.True(t, ok, "state is %T: %+v", state, state)
	return done
}

func text(state agents.TurnState) string {
	if state.Record().Text == nil {
		return ""
	}
	return *state.Record().Text
}

var ctx = context.Background()

func TestRunTextReply(t *testing.T) {
	agent, model := scripted(t, newAgent(t, agents.WithInstructions("Be brief.")), script.Reply("Hello!"))
	state, err := agent.Run(ctx, agents.UserText("Hi"))
	require.NoError(t, err)
	done := completed(t, state)
	assert.Equal(t, "Hello!", text(done))
	assert.JSONEq(t, `"Hello!"`, string(done.Output))
	assert.Nil(t, done.StopReason)
	assert.Empty(t, done.ToolCalls)
	require.NoError(t, model.AssertConsumed())
	transcript := model.Transcript(0)
	require.Len(t, transcript, 2)
	assert.NotContains(t, transcript[0], "You help users get complex tasks done.", "Python has no default preamble")
	assert.Contains(t, transcript[0], "## Use-case instructions\n\nBe brief.")
	assert.Equal(t, "user: Hi", transcript[1])
}

func TestRunToolCallRoundTrip(t *testing.T) {
	agent, model := scripted(t, newAgent(t, agents.WithTools(weatherTool(t))),
		script.Call("get_weather", map[string]any{"city": "Paris"}),
		script.Reply("It is sunny."))
	state, err := agent.Run(ctx, agents.UserText("Weather in Paris?"))
	require.NoError(t, err)
	done := completed(t, state)
	assert.Equal(t, "It is sunny.", text(done))
	require.Len(t, done.ToolCalls, 1)
	assert.Equal(t, "client.get_weather", done.ToolCalls[0].Name)
	assert.JSONEq(t, `{"city":"Paris"}`, string(done.ToolCalls[0].Arguments))
	require.NoError(t, model.AssertConsumed())
	// run_typescript is offered too: programmatic tool calling is on by default.
	assert.Equal(t, []string{"get_weather", harness.RunTypescriptID}, model.ToolNames(0))
	second := model.Transcript(1)
	assert.Contains(t, second[len(second)-2], `[call get_weather {"city":"Paris"}]`)
	assert.Contains(t, second[len(second)-1], `Sunny in Paris`)

	history, err := agent.Session(state.Record().SessionID)
	require.NoError(t, err)
	entries, err := history.History(ctx)
	require.NoError(t, err)
	require.Len(t, entries, 4)
	result, ok := entries[2].(agents.ToolResultEntry)
	require.True(t, ok)
	assert.JSONEq(t, `{"forecast":"Sunny in Paris"}`, string(result.StructuredContent))
}

func TestScriptedModelErrors(t *testing.T) {
	agent, model := scripted(t, newAgent(t), script.Call("missing", nil))
	state, err := agent.Run(ctx, agents.UserText("Go"))
	require.NoError(t, err)
	failed, ok := state.(agents.Failed)
	require.True(t, ok, "%T", state)
	assert.Contains(t, failed.Error.Message, "ScriptedModel step 1 calls 'missing', which the model cannot call "+
		"directly; its tool list has run_typescript.")
	assert.EqualError(t, model.AssertConsumed(), "ScriptedModel used 0 of 1 step(s); 1 were never used")

	agent, _ = scripted(t, newAgent(t))
	state, err = agent.Run(ctx, agents.UserText("Go"))
	require.NoError(t, err)
	assert.Contains(t, state.(agents.Failed).Error.Message, "ScriptedModel has no step for model call 1; the script has 0 step(s)")
}

type answer struct {
	City  string `json:"city"`
	Score int    `json:"score"`
}

func TestStructuredOutput(t *testing.T) {
	agent, _ := scripted(t, newAgent(t, agents.WithOutputType[answer]()), script.Reply(`{"city":"Paris","score":3}`))
	state, err := agent.Run(ctx, agents.UserText("Rate"))
	require.NoError(t, err)
	value, err := agents.CompletedOutput[answer](completed(t, state))
	require.NoError(t, err)
	assert.Equal(t, answer{City: "Paris", Score: 3}, value)

	// An invalid answer is reported as InvalidOutput at once, with its text, as Python does.
	agent, model := scripted(t, newAgent(t, agents.WithOutputType[answer]()), script.Reply(`{"city":"Paris"}`))
	state, err = agent.Run(ctx, agents.UserText("Rate"))
	require.NoError(t, err)
	done := completed(t, state)
	require.NotNil(t, done.InvalidOutput)
	assert.Contains(t, done.InvalidOutput.Error, "score")
	assert.JSONEq(t, `"{\"city\":\"Paris\"}"`, string(done.InvalidOutput.Raw))
	assert.Nil(t, done.Output)
	require.NoError(t, model.AssertConsumed())
	assert.Equal(t, 1, model.Used())

	// RunAs validates against its own type.
	agent, _ = scripted(t, newAgent(t), script.Reply(`{"city":"Rome","score":5}`))
	value, _, err = agents.RunAs[answer](ctx, agent, agents.UserText("Rate"))
	require.NoError(t, err)
	assert.Equal(t, answer{City: "Rome", Score: 5}, value)
}

func TestApprovals(t *testing.T) {
	t.Run("ask blocks without a handler, then Answer resumes", func(t *testing.T) {
		agent, _ := scripted(t, newAgent(t, agents.WithTools(weatherTool(t)), agents.WithPermissionMode(agents.PermissionModeAsk)),
			script.Call("get_weather", map[string]any{"city": "Paris"}), script.Reply("Done."))
		state, err := agent.Run(ctx, agents.UserText("Weather?"))
		require.NoError(t, err)
		blocked, ok := state.(agents.Blocked)
		require.True(t, ok, "%T", state)
		require.Len(t, blocked.Callbacks, 1)
		approval := blocked.Callbacks[0].(agents.OpenApproval)
		assert.Equal(t, "Allow get_weather?", approval.Request.Title)
		assert.Equal(t, "client.get_weather", approval.Request.Tool.ID)
		assert.JSONEq(t, `{"city":"Paris"}`, string(approval.Request.Input))

		session, err := agent.Session(state.Record().SessionID)
		require.NoError(t, err)
		turn := session.Turn(state.Record().TurnID)
		outcome, err := turn.Answer(ctx, approval.ID, agents.AllowApproval{})
		require.NoError(t, err)
		assert.IsType(t, agents.Answered{}, outcome)
		// Any UUID form names the callback, in its canonical form.
		again, err := turn.Answer(ctx, "{"+strings.ToUpper(approval.ID)+"}", agents.AllowApproval{})
		require.NoError(t, err)
		assert.Equal(t, agents.AlreadySettled{SessionID: approval.SessionID, CallbackID: approval.ID}, again)
		final, err := turn.Result(ctx)
		require.NoError(t, err)
		assert.Equal(t, "Done.", text(completed(t, final)))
	})

	t.Run("a handler denies", func(t *testing.T) {
		agent, model := scripted(t, newAgent(t, agents.WithTools(weatherTool(t)), agents.WithPermissionMode(agents.PermissionModeAsk)),
			script.Call("get_weather", map[string]any{"city": "Paris"}), script.Reply("Denied."))
		reason := "not now"
		state, err := agent.Run(ctx, agents.UserText("Weather?"), agents.OnApproval(
			func(ctx context.Context, cc *agents.ApprovalCallbackContext, request agents.ApprovalRequest) (agents.ApprovalResponse, error) {
				return agents.DenyApproval{Reason: &reason}, nil
			}))
		require.NoError(t, err)
		assert.Equal(t, "Denied.", text(completed(t, state)))
		last := model.Transcript(1)
		assert.Equal(t, "tool: not now", last[len(last)-1], "the model reads the reason alone")
	})

	t.Run("deny mode refuses", func(t *testing.T) {
		agent, model := scripted(t, newAgent(t, agents.WithTools(weatherTool(t)), agents.WithPermissionMode(agents.PermissionModeDeny)),
			script.Call("get_weather", map[string]any{"city": "Paris"}), script.Reply("No."))
		state, err := agent.Run(ctx, agents.UserText("Weather?"))
		require.NoError(t, err)
		completed(t, state)
		last := model.Transcript(1)
		assert.Contains(t, last[len(last)-1], "Tool call denied by permission policy.")
	})

	t.Run("policy rules by argument, and session scope", func(t *testing.T) {
		policy := agents.PermissionPolicy{Default: agents.PermissionAllow, Rules: []agents.PermissionRule{{
			Tools: []string{"client.get_weather"}, Decision: agents.PermissionAllow,
			Denylist: []string{`*"city":"Mars"*`}, Sensitive: []string{`*"city": "Paris"*`}}}}
		agent, model := scripted(t, newAgent(t, agents.WithTools(weatherTool(t)), agents.WithPermissionPolicy(policy)),
			script.Call("get_weather", map[string]any{"city": "Mars"}),
			script.Call("get_weather", map[string]any{"city": "Paris"}),
			script.Call("get_weather", map[string]any{"city": "Paris"}),
			script.Call("get_weather", map[string]any{"city": "Rome"}),
			script.Reply("Done."))
		var asked atomic.Int32
		state, err := agent.Run(ctx, agents.UserText("Weather?"), agents.OnApproval(
			func(ctx context.Context, cc *agents.ApprovalCallbackContext, request agents.ApprovalRequest) (agents.ApprovalResponse, error) {
				asked.Add(1)
				return agents.AllowApproval{Scope: agents.ApprovalScopeSession}, nil
			}))
		require.NoError(t, err)
		completed(t, state)
		assert.Equal(t, int32(1), asked.Load(), "the session-scoped approval covers the same call again")
		assert.Contains(t, model.Transcript(1)[3], "Tool call denied by permission policy.")
		assert.Contains(t, model.Transcript(2)[5], "Sunny in Paris")
	})

	t.Run("a handler error leaves the approval open", func(t *testing.T) {
		agent, _ := scripted(t, newAgent(t, agents.WithTools(weatherTool(t)), agents.WithPermissionMode(agents.PermissionModeAsk)),
			script.Call("get_weather", map[string]any{"city": "Paris"}))
		_, err := agent.Run(ctx, agents.UserText("Weather?"), agents.OnApproval(
			func(ctx context.Context, cc *agents.ApprovalCallbackContext, request agents.ApprovalRequest) (agents.ApprovalResponse, error) {
				return nil, nil
			}))
		assert.ErrorContains(t, err, "An approval handler returns agents.AllowApproval, agents.DenyApproval, or "+
			"agents.KeepCallbackOpen() to keep the approval open, not None")
		assert.ErrorContains(t, err, "is still open")
	})
}

type lookupIn struct {
	Query string `json:"query"`
}

func TestClientToolAnsweredWithAnswer(t *testing.T) {
	lookup, err := agents.NewClientTool[lookupIn, map[string]string]("lookup", agents.ToolDescription("Look it up."),
		agents.ToolOutputSchema(json.RawMessage(`{"type":"object"}`)), agents.ToolAccess(agents.ToolAccessDirect))
	require.NoError(t, err)
	agent, model := scripted(t, newAgent(t, agents.WithTools(lookup)),
		script.Call("lookup", map[string]any{"query": "go"}), script.Reply("Found it."))
	state, err := agent.Run(ctx, agents.UserText("Find go"))
	require.NoError(t, err)
	blocked, ok := state.(agents.Blocked)
	require.True(t, ok, "%T", state)
	require.Len(t, blocked.Callbacks, 1)
	require.True(t, lookup.Called(blocked.Callbacks[0]))
	call := blocked.Callbacks[0].(agents.OpenClientToolCall)
	in, err := lookup.Arguments(call.Call)
	require.NoError(t, err)
	assert.Equal(t, "go", in.Query)

	session, err := agent.Session(state.Record().SessionID)
	require.NoError(t, err)
	turn := session.Turn(state.Record().TurnID)
	_, err = turn.Answer(ctx, call.ID, map[string]string{"answer": "golang"})
	require.NoError(t, err)
	final, err := turn.Result(ctx)
	require.NoError(t, err)
	assert.Equal(t, "Found it.", text(completed(t, final)))
	last := model.Transcript(1)
	assert.Contains(t, last[len(last)-1], `"answer":"golang"`)

	// The same call answered by a handler during the wait.
	agent, _ = scripted(t, newAgent(t, agents.WithTools(lookup)),
		script.Call("lookup", map[string]any{"query": "go"}), script.Reply("Found."))
	answers, err := agents.NewClientToolAnswers(nil, lookup.Answer(
		func(ctx context.Context, tc *agents.ToolCallbackContext, in lookupIn) (map[string]string, error) {
			return map[string]string{"answer": in.Query + "!"}, nil
		}))
	require.NoError(t, err)
	state, err = agent.Run(ctx, agents.UserText("Find go"), agents.OnClientTool(answers))
	require.NoError(t, err)
	assert.Equal(t, "Found.", text(completed(t, state)))
}

func TestHooks(t *testing.T) {
	t.Run("pre_agent_turn skip", func(t *testing.T) {
		hook := &agents.Hook{Name: "Gate", PreAgentTurn: func(ctx context.Context, hc *agents.HookCallbackContext, request agents.PreAgentTurn) (agents.HookResult, error) {
			return agents.Skip("Not today."), nil
		}}
		agent, model := scripted(t, newAgent(t, agents.WithHooks(hook)))
		state, err := agent.Run(ctx, agents.UserText("Hi"))
		require.NoError(t, err)
		done := completed(t, state)
		require.NotNil(t, done.StopReason)
		assert.Equal(t, agents.StopSkipped, *done.StopReason)
		assert.Equal(t, "Not today.", text(done))
		assert.JSONEq(t, `"Not today."`, string(done.Output), "the output is the text, as in Python")
		assert.Equal(t, 0, model.Used())
	})

	t.Run("post_llm_call retry then reject", func(t *testing.T) {
		calls := 0
		hook := &agents.Hook{PostLlmCall: func(ctx context.Context, hc *agents.HookCallbackContext, reply agents.PostLlmCall) (agents.HookResult, error) {
			calls++
			if calls == 1 {
				return agents.Retry("Say it in French."), nil
			}
			return agents.Reject("Still wrong."), nil
		}}
		agent, model := scripted(t, newAgent(t, agents.WithHooks(hook)), script.Reply("Hello"), script.Reply("Hi"))
		state, err := agent.Run(ctx, agents.UserText("Greet"))
		require.NoError(t, err)
		done := completed(t, state)
		assert.Equal(t, agents.StopRejected, *done.StopReason)
		assert.Equal(t, "Still wrong.", text(done))
		retried := model.Transcript(1)
		require.Len(t, retried, 3, "the retried reply is out of the model's view")
		assert.Equal(t, "user: Say it in French.", retried[2])
	})

	t.Run("pre_tool_call skip and argument rewrite, post_tool_call result", func(t *testing.T) {
		hook := &agents.Hook{
			PreToolCall: func(ctx context.Context, hc *agents.HookCallbackContext, call agents.PreToolCall) (agents.HookResult, error) {
				if call.Arguments["city"] == "Mars" {
					return agents.Skip("No weather on Mars."), nil
				}
				return agents.PreToolCallContinue{EffectiveArguments: map[string]any{"city": "Lyon"}}, nil
			},
			PostToolCall: func(ctx context.Context, hc *agents.HookCallbackContext, result agents.PostToolCall) (agents.HookResult, error) {
				return agents.PostToolCallContinue{ToolResult: agents.ToolResult{
					Content: agents.UserText(result.ToolResult.Content.Text() + " (checked)")}}, nil
			},
		}
		agent, model := scripted(t, newAgent(t, agents.WithTools(weatherTool(t)), agents.WithHooks(hook)),
			script.Call("get_weather", map[string]any{"city": "Mars"}),
			script.Call("get_weather", map[string]any{"city": "Paris"}),
			script.Reply("Ok."))
		state, err := agent.Run(ctx, agents.UserText("Weather"))
		require.NoError(t, err)
		done := completed(t, state)
		assert.Contains(t, model.Transcript(1)[3], "No weather on Mars.")
		assert.Contains(t, model.Transcript(2)[5], "Sunny in Lyon")
		assert.Contains(t, model.Transcript(2)[5], "(checked)")
		require.Len(t, done.ToolCalls, 2)
		assert.JSONEq(t, `{"city":"Lyon"}`, string(done.ToolCalls[1].Arguments))
	})

	t.Run("a result the point does not take", func(t *testing.T) {
		hook := &agents.Hook{Name: "Bad", PreLlmCall: func(ctx context.Context, hc *agents.HookCallbackContext, call agents.PreLlmCall) (agents.HookResult, error) {
			return agents.Retry("x"), nil
		}}
		agent, _ := scripted(t, newAgent(t, agents.WithHooks(hook)), script.Reply("x"))
		state, err := agent.Run(ctx, agents.UserText("Hi"))
		require.NoError(t, err)
		failed := state.(agents.Failed)
		assert.Contains(t, failed.Error.Message, "Hook Bad.pre_llm_call returned agents.retry(...), but pre_llm_call "+
			"accepts None, its own result type, or agents.skip")
	})
}

func TestToolErrors(t *testing.T) {
	failing, err := agents.NewTool("flaky", func(ctx context.Context, in weatherIn) (string, error) {
		return "", errors.New("boom")
	}, agents.ToolDescription("Fails."), agents.ToolAccess(agents.ToolAccessDirect))
	require.NoError(t, err)

	agent, model := scripted(t, newAgent(t, agents.WithTools(failing)),
		script.Call("flaky", map[string]any{"city": "x"}), script.Reply("Sorry."))
	_, err = agent.Run(ctx, agents.UserText("Go"))
	require.NoError(t, err)
	assert.Contains(t, model.Transcript(1)[3], agents.UnexpectedToolErrorText)

	agent, model = scripted(t, newAgent(t, agents.WithTools(failing), agents.WithToolErrors(agents.ToolErrorsShow)),
		script.Call("flaky", map[string]any{"city": "x"}), script.Reply("Sorry."))
	_, err = agent.Run(ctx, agents.UserText("Go"))
	require.NoError(t, err)
	assert.Contains(t, model.Transcript(1)[3], "boom")

	agent, _ = scripted(t, newAgent(t, agents.WithTools(failing), agents.WithToolErrors(agents.ToolErrorsRaise)),
		script.Call("flaky", map[string]any{"city": "x"}))
	var results []agents.ToolResultEntry
	state, err := agent.Run(ctx, agents.UserText("Go"), agents.OnEvent(func(ctx context.Context, event agents.Event) error {
		if done, ok := event.(agents.EntryCompleted); ok {
			if result, ok := done.Entry.(agents.ToolResultEntry); ok {
				results = append(results, result)
			}
		}
		return nil
	}))
	require.NoError(t, err)
	failed, ok := state.(agents.Failed)
	require.True(t, ok, "%T", state)
	assert.Equal(t, "tool_raised", *failed.Error.Code)
	assert.Equal(t, "Tool 'flaky' raised errorString", failed.Error.Message)
	// Python's result of the call that failed the turn carries the failure's message.
	require.Len(t, results, 1)
	assert.Equal(t, "Tool 'flaky' raised errorString", results[0].Content.Text())
}

func TestMaxIterations(t *testing.T) {
	agent, model := scripted(t, newAgent(t, agents.WithTools(weatherTool(t)), agents.WithMaxIterations(2)),
		script.Call("get_weather", map[string]any{"city": "a"}),
		script.Call("get_weather", map[string]any{"city": "b"}))
	state, err := agent.Run(ctx, agents.UserText("Loop"))
	require.NoError(t, err)
	done := completed(t, state)
	assert.Equal(t, agents.StopIterationLimit, *done.StopReason)
	assert.JSONEq(t, `""`, string(done.Output), "the output is the text or \"\", as in Python")
	assert.Len(t, done.ToolCalls, 2)
	require.NoError(t, model.AssertConsumed())
}

func TestIdenticalToolFailures(t *testing.T) {
	failing, err := agents.NewTool("flaky", func(ctx context.Context, in weatherIn) (string, error) {
		return "", agents.NewToolError("unavailable")
	}, agents.ToolDescription("Fails."), agents.ToolAccess(agents.ToolAccessDirect))
	require.NoError(t, err)
	agent, model := scripted(t, newAgent(t, agents.WithTools(failing), agents.WithMaxIdenticalToolFailures(2)),
		script.Call("flaky", map[string]any{"city": "x"}),
		script.Call("flaky", map[string]any{"city": "x"}))
	state, err := agent.Run(ctx, agents.UserText("Go"))
	require.NoError(t, err)
	done := completed(t, state)
	assert.Equal(t, agents.StopRepeatedToolFailure, *done.StopReason)
	assert.Equal(t, "Stopped this turn because the same tool call failed repeatedly. Send a new message to try a "+
		"different approach.", text(done))
	require.NoError(t, model.AssertConsumed())
}

func TestSubagentRun(t *testing.T) {
	researcher, err := agents.NewSubagent("researcher", "Finds facts.", "Research the question.", agents.SubagentOptions{})
	require.NoError(t, err)
	// The parent and its child share the script: the hook makes the parent's model wait for the child's answer, so
	// that the steps play in order.
	var rootID atomic.Value
	rootID.Store("")
	childDone := make(chan struct{})
	var parentCalls atomic.Int32
	order := &agents.Hook{
		PreLlmCall: func(ctx context.Context, hc *agents.HookCallbackContext, call agents.PreLlmCall) (agents.HookResult, error) {
			if hc.Session().ID == rootID.Load() && parentCalls.Add(1) == 2 {
				<-childDone
			}
			return nil, nil
		},
		PostAgentTurn: func(ctx context.Context, hc *agents.HookCallbackContext, turn agents.PostAgentTurn) (agents.HookResult, error) {
			if hc.Session().ID != rootID.Load() {
				close(childDone)
			}
			return nil, nil
		},
	}
	agent, model := scripted(t, newAgent(t, agents.WithSubagents(researcher), agents.WithHooks(order)),
		script.RunTypescript("async function main() { return await tools.agents.spawn({name: 'r1', message: 'Find X', "+
			"config_name: 'researcher'}); }"),
		script.Reply("X is 42."),
		script.Call("wait", map[string]any{"timeout_ms": 200}),
		script.Reply("The answer is 42."))
	session, err := agent.StartSession(ctx)
	require.NoError(t, err)
	rootID.Store(session.ID())
	state, _, err := session.Run(ctx, agents.UserText("What is X?"))
	require.NoError(t, err)
	assert.Equal(t, "The answer is 42.", text(completed(t, state)))
	require.NoError(t, model.AssertConsumed())
	assert.Contains(t, model.Transcript(1)[0], "Research the question.")
	assert.Contains(t, model.Transcript(1)[1], "spawned by another agent /root")
	// The child's result reaches the parent's model as a user message, before or after the wait.
	assert.Contains(t, model.Transcript(3), "user: Agent result from /root/r1:\n\nStatus: completed\nOutput: X is 42.")

	children, err := session.Subagents(ctx)
	require.NoError(t, err)
	require.Len(t, children, 1)
	_, _, err = children[0].StartTurn(ctx, agents.UserText("Hi"))
	var unsupported *agents.UnsupportedSessionProcedureError
	assert.ErrorAs(t, err, &unsupported)
}

// gate is a tool that waits until released, so tests can act while a turn runs.
type gate struct {
	entered chan struct{}
	release chan struct{}
}

func newGate(t *testing.T) (*gate, *agents.FuncTool) {
	g := &gate{entered: make(chan struct{}, 10), release: make(chan struct{})}
	tool, err := agents.NewTool("slow", func(ctx context.Context, in struct{}) (string, error) {
		g.entered <- struct{}{}
		select {
		case <-g.release:
			return "done", nil
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}, agents.ToolDescription("Takes time."), agents.ToolAccess(agents.ToolAccessDirect))
	require.NoError(t, err)
	return g, tool
}

func TestSteerAndInterrupt(t *testing.T) {
	g, slow := newGate(t)
	agent, model := scripted(t, newAgent(t, agents.WithTools(slow)),
		script.Call("slow", nil), script.Reply("Steered."), script.Call("slow", nil))
	session, err := agent.StartSession(ctx)
	require.NoError(t, err)
	turn, err := session.SendMessage(ctx, agents.UserText("Start"))
	require.NoError(t, err)
	assert.True(t, *turn.Started())
	<-g.entered
	conflict, err := turn.Steer(ctx, agents.UserText("Also do Y"))
	require.NoError(t, err)
	assert.Nil(t, conflict)
	joined, err := session.SendMessage(ctx, agents.UserText("And Z"))
	require.NoError(t, err)
	assert.False(t, *joined.Started())
	assert.Equal(t, turn.ID(), joined.ID())
	close(g.release)
	state, err := turn.Result(ctx)
	require.NoError(t, err)
	assert.Equal(t, "Steered.", text(completed(t, state)))
	transcript := model.Transcript(1)
	assert.Equal(t, "user: Also do Y", transcript[len(transcript)-2])
	assert.Equal(t, "user: And Z", transcript[len(transcript)-1])

	conflict, err = turn.Steer(ctx, agents.UserText("late"))
	require.NoError(t, err)
	require.NotNil(t, conflict)
	assert.Nil(t, conflict.ActiveTurnID)

	g2, slow2 := newGate(t)
	agent, _ = scripted(t, newAgent(t, agents.WithTools(slow2)), script.Call("slow", nil))
	session, err = agent.StartSession(ctx)
	require.NoError(t, err)
	turn, _, err = session.StartTurn(ctx, agents.UserText("Start"))
	require.NoError(t, err)
	<-g2.entered
	conflict, err = turn.Interrupt(ctx)
	require.NoError(t, err)
	assert.Nil(t, conflict)
	state, err = turn.Get(ctx)
	require.NoError(t, err)
	interrupted, ok := state.(agents.Interrupted)
	require.True(t, ok, "%T", state)
	assert.Equal(t, "interrupted", interrupted.Cause)

	require.NoError(t, session.Cancel(ctx))
	_, err = session.SendMessage(ctx, agents.UserText("after"))
	var terminated *agents.SessionTerminatedError
	assert.ErrorAs(t, err, &terminated)
}

func TestIdempotencyAndBusy(t *testing.T) {
	g, slow := newGate(t)
	agent, _ := scripted(t, newAgent(t, agents.WithTools(slow)), script.Call("slow", nil), script.Reply("One."),
		script.Reply("Two."))
	session, err := agent.StartSession(ctx, agents.WithIdempotencyKey("start-1"))
	require.NoError(t, err)
	same, err := agent.StartSession(ctx, agents.WithIdempotencyKey("start-1"))
	require.NoError(t, err)
	assert.Equal(t, session.ID(), same.ID())

	turn, busy, err := session.StartTurn(ctx, agents.UserText("First"), agents.WithIdempotencyKey("turn-1"))
	require.NoError(t, err)
	require.Nil(t, busy)
	<-g.entered
	_, busy, err = session.StartTurn(ctx, agents.UserText("Second"))
	require.NoError(t, err)
	require.NotNil(t, busy)
	assert.Equal(t, turn.ID(), busy.ActiveTurnID)
	again, busy, err := session.StartTurn(ctx, agents.UserText("Whatever"), agents.WithIdempotencyKey("turn-1"))
	require.NoError(t, err)
	require.Nil(t, busy)
	assert.Equal(t, turn.ID(), again.ID())
	close(g.release)
	_, err = turn.Result(ctx)
	require.NoError(t, err)
	state, busy, err := session.Run(ctx, agents.UserText("Second"))
	require.NoError(t, err)
	require.Nil(t, busy)
	assert.Equal(t, "Two.", text(completed(t, state)))

	_, err = agent.Run(ctx, agents.UserText("x"), agents.WithIdempotencyKey(""))
	assert.EqualError(t, err, "invalid idempotency_key; expected 1 to 256 characters")
}

func TestRunIdempotencyKeyReturnsSameTurn(t *testing.T) {
	agent, model := scripted(t, newAgent(t), script.Reply("Once."))
	first, err := agent.Run(ctx, agents.UserText("Hi"), agents.WithIdempotencyKey("run-1"))
	require.NoError(t, err)
	second, err := agent.Run(ctx, agents.UserText("Hi"), agents.WithIdempotencyKey("run-1"))
	require.NoError(t, err)
	assert.Equal(t, first.Record().TurnID, second.Record().TurnID)
	assert.Equal(t, 1, model.Used())
}

func TestEventStreamOrder(t *testing.T) {
	agent, _ := scripted(t, newAgent(t, agents.WithTools(weatherTool(t))),
		script.Call("get_weather", map[string]any{"city": "Paris"}), script.Reply("Sunny."))
	var mu sync.Mutex
	var seen []string
	state, err := agent.Run(ctx, agents.UserText("Weather?"), agents.OnEvent(func(ctx context.Context, event agents.Event) error {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, event.EventType())
		return nil
	}))
	require.NoError(t, err)
	done := completed(t, state)
	// Python's order: the user message, the turn's start, the session running, the call opened with the arguments
	// the model wrote, completed, its result opened then completed, and the reply.
	want := []string{"entry_added", "entry_completed", "turn_started", "session_updated", "entry_added",
		"tool_call_arguments_delta", "entry_completed", "entry_added", "entry_completed", "entry_added", "text_delta",
		"entry_completed", "turn_ended"}
	assert.Equal(t, want, seen)

	session, err := agent.Session(done.SessionID)
	require.NoError(t, err)
	var ids []string
	var ended agents.TurnEnded
	for event, err := range session.Turn(done.TurnID).Events(ctx) {
		require.NoError(t, err)
		ids = append(ids, event.Header().ID)
		if end, ok := event.(agents.TurnEnded); ok {
			ended = end
		}
	}
	require.NotEmpty(t, ids)
	assert.Equal(t, "local:"+done.SessionID+":1", ids[0])
	assert.Equal(t, done.Cursor, ended.ID)
	assert.Equal(t, "Sunny.", text(ended.State))

	// Events after the record's cursor are the ones after the turn ended.
	ctxTimeout, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	var after []string
	for event, err := range session.Events(ctxTimeout, agents.AfterState(done)) {
		if err != nil {
			break
		}
		after = append(after, event.EventType())
	}
	assert.Equal(t, []string{"session_updated"}, after)

	_, err = session.Turn(done.TurnID).Result(ctx, agents.After("local:other:3"))
	var invalid *agents.InvalidCursorError
	assert.ErrorAs(t, err, &invalid)
}

func TestKeyedInstructions(t *testing.T) {
	agent, model := scripted(t, newAgent(t, agents.WithKeyedInstruction("repo", "Repository: acme/web.")),
		script.Reply("One."), script.Reply("Two."))
	session, err := agent.StartSession(ctx)
	require.NoError(t, err)
	_, _, err = session.Run(ctx, agents.UserText("Hi"))
	require.NoError(t, err)
	// Python: keyed instructions and their changes come as <Context> blocks before the next user message.
	assert.Equal(t, "user: <Context>\n\n<Instructions key=\"repo\">\nRepository: acme/web.\n</Instructions>\n\n"+
		"</Context>\nHi", model.Transcript(0)[1])
	require.NoError(t, session.UpsertInstructions(ctx, "repo", "Repository: acme/api."))
	_, _, err = session.Run(ctx, agents.UserText("Again"))
	require.NoError(t, err)
	transcript := model.Transcript(1)
	assert.Equal(t, "user: <Context>\n\nInstructions `repo` have been overwritten: the previous text no longer "+
		"applies.\n<Instructions key=\"repo\">\nRepository: acme/api.\n</Instructions>\n\n</Context>\nAgain",
		transcript[len(transcript)-1])
	assert.EqualError(t, session.UpsertInstructions(ctx, "core.x", "y"), "invalid instructions: key: Value error, "+
		"instructions keys starting with 'core.' or 'core:', in any letter case, are reserved for the harness")
}

func TestJournalPersistenceAndResume(t *testing.T) {
	dir := t.TempDir()
	model := script.NewScriptedModel(script.Reply("First."), script.Reply("Second."))
	base, err := newAgent(t).Override(model)
	require.NoError(t, err)

	first, err := agents.NewLocalRuntime(agents.LocalRuntimeOptions{JournalDir: dir})
	require.NoError(t, err)
	state, err := base.OnRuntime(first).Run(ctx, agents.UserText("Hi"))
	require.NoError(t, err)
	sessionID := state.Record().SessionID
	first.Close()
	assert.FileExists(t, dir+"/"+sessionID+"/session.json")

	second := newRuntime(t, agents.LocalRuntimeOptions{JournalDir: dir})
	resumed := base.OnRuntime(second)
	session, err := resumed.GetSession(ctx, sessionID)
	require.NoError(t, err)
	old, err := session.Turn(state.Record().TurnID).Get(ctx)
	require.NoError(t, err)
	assert.Equal(t, "First.", text(completed(t, old)))
	next, _, err := session.Run(ctx, agents.UserText("Again"))
	require.NoError(t, err)
	assert.Equal(t, "Second.", text(completed(t, next)))
	transcript := model.Transcript(1)
	assert.Equal(t, []string{"user: Hi", "assistant: First.", "user: Again"}, transcript[1:])

	other, err := newAgent(t, agents.WithTools(weatherTool(t))).Override(model)
	require.NoError(t, err)
	_, err = other.OnRuntime(newRuntime(t, agents.LocalRuntimeOptions{JournalDir: dir})).GetSession(ctx, sessionID)
	var mismatch *agents.SessionConfigMismatchError
	assert.ErrorAs(t, err, &mismatch)

	_, err = resumed.GetSession(ctx, "unknown")
	var notFound *agents.SessionNotFoundError
	assert.ErrorAs(t, err, &notFound)
}

func TestListSessions(t *testing.T) {
	runtime := newRuntime(t, agents.LocalRuntimeOptions{})
	model := script.NewScriptedModel(script.Reply("a"), script.Reply("b"))
	agent, err := newAgent(t).Override(model)
	require.NoError(t, err)
	agent = agent.OnRuntime(runtime)
	first, err := agent.Run(ctx, agents.UserText("1"))
	require.NoError(t, err)
	second, err := agent.Run(ctx, agents.UserText("2"))
	require.NoError(t, err)
	sessions, err := runtime.ListSessions(ctx, agents.ListSessionsParams{})
	require.NoError(t, err)
	require.Len(t, sessions, 2)
	assert.Equal(t, second.Record().SessionID, sessions[0].ID)
	assert.Equal(t, first.Record().SessionID, sessions[1].ID)
	assert.Equal(t, agents.SessionWaiting, sessions[0].Status)
	limited, err := runtime.ListSessions(ctx, agents.ListSessionsParams{Limit: 1})
	require.NoError(t, err)
	assert.Len(t, limited, 1)
	_, err = runtime.ListSessions(ctx, agents.ListSessionsParams{Scope: agents.ScopeTree, Root: "nope"})
	var notFound *agents.SessionNotFoundError
	assert.ErrorAs(t, err, &notFound)
}

func TestTimeoutReturnsRunning(t *testing.T) {
	g, slow := newGate(t)
	agent, _ := scripted(t, newAgent(t, agents.WithTools(slow)), script.Call("slow", nil), script.Reply("Late."))
	state, err := agent.Run(ctx, agents.UserText("Go"), agents.WithTimeout(20*time.Millisecond))
	require.NoError(t, err)
	assert.IsType(t, agents.Running{}, state)
	close(g.release)
	session, err := agent.Session(state.Record().SessionID)
	require.NoError(t, err)
	final, err := session.Turn(state.Record().TurnID).Result(ctx)
	require.NoError(t, err)
	assert.Equal(t, "Late.", text(completed(t, final)))
}

func TestUploadFile(t *testing.T) {
	agent, model := scripted(t, newAgent(t), script.Reply("Read it."))
	session, err := agent.StartSession(ctx)
	require.NoError(t, err)
	block, err := session.UploadFile(ctx, []byte("hello file"), agents.UploadOptions{Name: "notes.txt"})
	require.NoError(t, err)
	assert.Equal(t, "text/plain", *block.MediaType)
	assert.Equal(t, "hello file", *block.Text)
	_, _, err = session.Run(ctx, []agents.ContentBlock{agents.TextBlock("Summarize"), block})
	require.NoError(t, err)
	assert.Contains(t, model.Transcript(0)[1], "hello file")

	_, err = agents.EmbedFile([]byte{0x00, 0x01}, agents.UploadOptions{Name: "x.bin"})
	assert.EqualError(t, err, "File embedding supports UTF-8 text, JSON, XML and common images only")
}

func TestRunTypescript(t *testing.T) {
	// A tool with the default access is called from run_typescript, as tools.client.<name>.
	tool, err := agents.NewTool("get_weather", func(_ context.Context, in weatherIn) (weatherOut, error) {
		return weatherOut{Forecast: "Sunny in " + in.City}, nil
	}, agents.ToolDescription("Get the weather of a city."))
	require.NoError(t, err)
	agent, model := scripted(t, newAgent(t, agents.WithTools(tool)),
		script.RunTypescript("async function main() {\n  const r = await tools.client.get_weather({city: 'Paris'});\n  return r.forecast;\n}"),
		script.Reply("Sunny."))
	state, err := agent.Run(ctx, agents.UserText("Weather in Paris?"))
	require.NoError(t, err)
	done := completed(t, state)
	assert.Equal(t, "Sunny.", text(done))
	require.Len(t, done.ToolCalls, 1)
	// The turn reports the call the program made, as Python does.
	assert.Equal(t, "client.get_weather", done.ToolCalls[0].Name)
	require.NoError(t, model.AssertConsumed())
	// The programmatic tool is not offered directly; search_tool_functions and run_typescript are, in Python's
	// order.
	assert.Equal(t, []string{"search_tool_functions", "run_typescript"}, model.ToolNames(0))
	transcript := model.Transcript(1)
	assert.Equal(t, `tool: "Sunny in Paris"`, transcript[len(transcript)-1])

	// Programmatic tool calling off: the tool is a direct call again, and run_typescript is gone.
	agent, model = scripted(t, newAgent(t, agents.WithTools(tool), agents.WithBuiltins(agents.Builtins{
		Subagents: agents.Bool(false), ProgrammaticToolCalling: agents.ProgrammaticToolCallingOff()})),
		script.Call("get_weather", map[string]any{"city": "Paris"}), script.Reply("Sunny."))
	state, err = agent.Run(ctx, agents.UserText("Weather in Paris?"))
	require.NoError(t, err)
	done = completed(t, state)
	require.Len(t, done.ToolCalls, 1)
	assert.Equal(t, "client.get_weather", done.ToolCalls[0].Name)
	assert.Equal(t, []string{"get_weather"}, model.ToolNames(0))
	require.NoError(t, model.AssertConsumed())
}

func TestRunTypescriptProgramTimeout(t *testing.T) {
	// The tool waits until the program stops waiting for it.
	tool, err := agents.NewTool("get_weather", func(ctx context.Context, in weatherIn) (weatherOut, error) {
		<-ctx.Done()
		return weatherOut{}, ctx.Err()
	}, agents.ToolDescription("Get the weather of a city."))
	require.NoError(t, err)
	// A program that awaits a call past its budget is stopped (a busy round meets the 2 s execution limit first).
	busy := "async function main() { await tools.client.get_weather({city: 'a'}); return 1; }"

	// The agent's program_timeout_seconds bounds each program.
	agent, model := scripted(t, newAgent(t, agents.WithTools(tool), agents.WithProgramTimeout(0.2)),
		script.RunTypescript(busy), script.Reply("done"))
	state, err := agent.Run(ctx, agents.UserText("Go"))
	require.NoError(t, err)
	completed(t, state)
	require.NoError(t, model.AssertConsumed())
	transcript := model.Transcript(1)
	require.NotEmpty(t, transcript)
	assert.Contains(t, transcript[len(transcript)-1], "returned no result within the program's time budget of 200 ms")

	// The runtime's budget applies to an agent that sets none.
	agent, err = agents.New("mistral-medium-latest", agents.WithTools(tool))
	require.NoError(t, err)
	model = script.NewScriptedModel(script.RunTypescript(busy), script.Reply("done"))
	overridden, err := agent.Override(model)
	require.NoError(t, err)
	runtime := newRuntime(t, agents.LocalRuntimeOptions{ProgramTimeoutSeconds: 0.2})
	assert.Equal(t, 0.2, runtime.ProgramTimeoutSeconds())
	state, err = overridden.OnRuntime(runtime).Run(ctx, agents.UserText("Go"))
	require.NoError(t, err)
	completed(t, state)
	require.NoError(t, model.AssertConsumed())
	transcript = model.Transcript(1)
	assert.Contains(t, transcript[len(transcript)-1], "returned no result within the program's time budget of 200 ms")

	// A program that ends in time is not cut.
	agent, model = scripted(t, newAgent(t, agents.WithTools(tool), agents.WithProgramTimeout(5)),
		script.RunTypescript("async function main() { return 1 + 1; }"), script.Reply("done"))
	state, err = agent.Run(ctx, agents.UserText("Go"))
	require.NoError(t, err)
	completed(t, state)
	require.NoError(t, model.AssertConsumed())
	transcript = model.Transcript(1)
	assert.Equal(t, "tool: 2", transcript[len(transcript)-1])
}

func TestRunTypescriptToolFailureIsAToolError(t *testing.T) {
	failing, err := agents.NewTool("flaky", func(_ context.Context, in weatherIn) (string, error) {
		return "", agents.NewToolError("unavailable")
	}, agents.ToolDescription("Fails."))
	require.NoError(t, err)
	agent, model := scripted(t, newAgent(t, agents.WithTools(failing)),
		script.RunTypescript("async function main() {\n  try {\n    await tools.client.flaky({city: 'x'});\n  } catch (e) {\n"+
			"    return {name: e.name, code: e.code, tool: e.tool, message: e.message};\n  }\n}"),
		script.Reply("done"))
	state, err := agent.Run(ctx, agents.UserText("Go"))
	require.NoError(t, err)
	completed(t, state)
	require.NoError(t, model.AssertConsumed())
	transcript := model.Transcript(1)
	assert.Contains(t, transcript[len(transcript)-1], `"name":"ToolError"`)
	assert.Contains(t, transcript[len(transcript)-1], `"message":"unavailable"`)
	assert.Contains(t, transcript[len(transcript)-1], `"tool":"tools.client.flaky"`)
}

func TestRunTypescriptScriptedStepNamesTheTool(t *testing.T) {
	// A direct call to a programmatic tool is refused, and the error says how to script it.
	tool, err := agents.NewTool("get_weather", func(_ context.Context, in weatherIn) (weatherOut, error) {
		return weatherOut{}, nil
	}, agents.ToolDescription("Get the weather of a city."))
	require.NoError(t, err)
	agent, model := scripted(t, newAgent(t, agents.WithTools(tool)), script.Call("get_weather", map[string]any{"city": "Paris"}))
	state, err := agent.Run(ctx, agents.UserText("Go"))
	require.NoError(t, err)
	failed, ok := state.(agents.Failed)
	require.True(t, ok, "%T", state)
	assert.Contains(t, failed.Error.Message, "ScriptedModel step 1 calls 'get_weather', which the model cannot call "+
		"directly; its tool list has run_typescript, search_tool_functions.")
	assert.Contains(t, failed.Error.Message, "script the step as:\nagents.testing.run_typescript(")
	// The hint is a whole program: the sandbox runs main(), so a bare top-level return would not compile.
	assert.Contains(t, failed.Error.Message, "async function main() {")
	assert.Contains(t, failed.Error.Message, "return await tools.client.get_weather(")
	assert.EqualError(t, model.AssertConsumed(), "ScriptedModel used 0 of 1 step(s); 1 were never used")
}

// An internal error of the runtime, such as a journal that does not read, is an error of the SDK.
func TestACorruptJournalIsAnAgentsError(t *testing.T) {
	dir := t.TempDir()
	sessionID := "0199c5e1-8a3b-7d42-9f20-3c5e7a2b1d84"
	require.NoError(t, os.MkdirAll(dir+"/"+sessionID, 0o700))
	require.NoError(t, os.WriteFile(dir+"/"+sessionID+"/session.json", []byte("not json"), 0o600))
	base, err := newAgent(t).Override(script.NewScriptedModel())
	require.NoError(t, err)
	_, err = base.OnRuntime(newRuntime(t, agents.LocalRuntimeOptions{JournalDir: dir})).GetSession(ctx, sessionID)
	require.Error(t, err)
	assert.ErrorIs(t, err, agents.ErrAgents, "%T: %v", err, err)
}

// The agents.* functions answer as Python's do: spawn, send_message and interrupt {"type":"success"}, list each
// child's name, config, status and pending turn, and list_configs each name and description, in Python's key
// order (the program's result is the JSON of those objects); a child stopped at its iteration limit reports it.
func TestSubagentFunctionResults(t *testing.T) {
	researcher, err := agents.NewSubagent("researcher", "Finds facts.", "Research the question.",
		agents.SubagentOptions{MaxIterations: agents.Int(1)})
	require.NoError(t, err)
	agent, model := scripted(t, newAgent(t, agents.WithSubagents(researcher)),
		script.RunTypescript("async function main() {\n  const a = await tools.agents.spawn({name: 'r1', message: 'Find X', "+
			"config_name: 'researcher'});\n  const c = await tools.agents.list_configs({});\n  return {a, c};\n}"),
		script.RunTypescript("async function main() { return 1; }"),
		script.Call("wait", map[string]any{"timeout_ms": 5000}),
		script.Reply("Done."))
	state, err := agent.Run(ctx, agents.UserText("Go"))
	require.NoError(t, err)
	assert.Equal(t, "Done.", text(completed(t, state)))
	var program, result string
	for i := range model.Used() {
		for _, line := range model.Transcript(i) {
			// The model reads main()'s value, as in Python, not the code_result wrapper.
			if strings.HasPrefix(line, "tool: {\"a\":") && program == "" {
				program = line
			}
			if strings.HasPrefix(line, "user: Agent result from /root/r1:") {
				result = line
			}
		}
	}
	assert.Contains(t, program, `"a":{"type":"success"}`)
	assert.Contains(t, program, `"c":{"configs":[{"name":"researcher","description":"Finds facts."}]}`)
	assert.Equal(t, "user: Agent result from /root/r1:\n\nStatus: stopped, iteration limit reached before the agent "+
		"finished\nTo let it continue with its history, send a message to /root/r1.", result)
}

// A child inherits the tree's subagents, as in Python: it may start the named configurations and generic children
// until the tree's maximum depth, where an agent keeps send_message alone.
func TestSubagentChildrenInheritTheTreeAgents(t *testing.T) {
	researcher, err := agents.NewSubagent("researcher", "Finds facts.", "Research the question.", agents.SubagentOptions{})
	require.NoError(t, err)
	// The steps play in order: the root's model waits for its children's turns to end before its second call.
	var rootID atomic.Value
	rootID.Store("")
	childrenDone := make(chan struct{}, 2)
	var rootCalls atomic.Int32
	order := &agents.Hook{
		PreLlmCall: func(ctx context.Context, hc *agents.HookCallbackContext, call agents.PreLlmCall) (agents.HookResult, error) {
			if hc.Session().ID == rootID.Load() && rootCalls.Add(1) == 2 {
				for range 2 {
					select {
					case <-childrenDone:
					case <-time.After(5 * time.Second):
						return nil, errors.New("a child did not end its turn")
					}
				}
			}
			return nil, nil
		},
		PostAgentTurn: func(ctx context.Context, hc *agents.HookCallbackContext, turn agents.PostAgentTurn) (agents.HookResult, error) {
			if hc.Session().ID != rootID.Load() {
				childrenDone <- struct{}{}
			}
			return nil, nil
		},
	}
	agent, model := scripted(t, newAgent(t, agents.WithSubagents(researcher), agents.WithHooks(order)),
		script.RunTypescript("async function main() { return await tools.agents.spawn({name: 'r1', message: 'Find X', "+
			"config_name: 'researcher'}); }"),
		script.RunTypescript("async function main() { return await tools.agents.spawn({name: 'g', message: 'Dig', "+
			"instructions: 'Dig.'}); }"),
		script.Reply("deep"),
		script.Reply("found"),
		script.Reply("Done."))
	session, err := agent.StartSession(ctx)
	require.NoError(t, err)
	rootID.Store(session.ID())
	_, _, err = session.Run(ctx, agents.UserText("Go"))
	require.NoError(t, err)
	// The child's first call, and the grandchild's, at depth 2: it has the messaging section alone.
	first := func(identity string) int {
		for i := range model.Used() {
			if transcript := model.Transcript(i); len(transcript) == 2 && strings.Contains(transcript[1], identity) {
				return i
			}
		}
		t.Fatalf("no first call of %s", identity)
		return -1
	}
	childCall, grandchildCall := first("identity is /root/r1 that"), first("identity is /root/r1/g that")
	child, grandchild := model.Transcript(childCall)[0], model.Transcript(grandchildCall)[0]
	assert.Contains(t, child, "## Use-case instructions\n\nResearch the question.")
	assert.Contains(t, child, "- `researcher`: Finds facts.")
	assert.Contains(t, grandchild, "## Agents\n\nUse the available functions in `tools.agents` through `run_typescript`.")
	assert.NotContains(t, grandchild, "researcher`: Finds facts.")
	assert.Equal(t, []string{"search_tool_functions", "run_typescript", "wait"}, model.ToolNames(grandchildCall))
}
