package tests

import (
	"context"
	"encoding/json"
	"strings"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistralai-agents-go/agents"
	agentstesting "github.com/tguidoux/mistralai-agents-go/agents/testing"
)

// Agent: "max_iterations: The most steps of the agent loop in one turn."
func TestMaxIterationsStopsTheLoop(t *testing.T) {
	tool := mustTool(t, "ping", func(ctx context.Context, in struct{}) (string, error) { return "pong", nil },
		agents.ToolDescription("Replies pong."))
	agent, model := scripted(t,
		agentstesting.RunTypescript("async function main() {\n  return await tools.client.ping({});\n}"),
		agentstesting.RunTypescript("async function main() {\n  return await tools.client.ping({});\n}"),
		agentstesting.RunTypescript("async function main() {\n  return await tools.client.ping({});\n}"),
		agentstesting.Reply("never reached"),
	)
	agent, err := agent.With(agents.WithTools(tool), agents.WithMaxIterations(2))
	require.NoError(t, err)

	state, err := agent.Run(context.Background(), agents.UserText("go"))
	require.NoError(t, err)
	// The loop stops before the scripted reply: the model's last step is not consumed.
	assert.NotEqual(t, "never reached", textOf(state))
	assert.EqualError(t, model.AssertConsumed(), "ScriptedModel used 2 of 4 step(s); 2 were never used")
}

func textOf(state agents.TurnState) string {
	if completed, ok := state.(agents.Completed); ok && completed.Text != nil {
		return *completed.Text
	}
	return ""
}

// Agent: "tool_errors: 'hide', the default, a generic message, 'show' the exception's type and message, and
// 'raise' fails the turn".
func TestToolErrorsHideShowAndRaise(t *testing.T) {
	boom := func(ctx context.Context, in struct{}) (string, error) {
		return "", errors.New("secret: the disk is on fire")
	}
	program := "async function main() {\n  return await tools.client.boom({});\n}"
	newAgent := func(t *testing.T, toolErrors agents.ToolErrors) (*Agent, *agentstesting.ScriptedModel) {
		tool := mustTool(t, "boom", boom, agents.ToolDescription("Fails."))
		agent, model := scripted(t, agentstesting.RunTypescript(program), agentstesting.Reply("recovered"))
		agent, err := agent.With(agents.WithTools(tool), agents.WithToolErrors(toolErrors))
		require.NoError(t, err)
		return agent, model
	}
	ctx := context.Background()

	hidden, hiddenModel := newAgent(t, agents.ToolErrorsHide)
	state, err := hidden.Run(ctx, agents.UserText("go"))
	require.NoError(t, err)
	assert.Equal(t, "recovered", textOf(state))
	require.NoError(t, hiddenModel.AssertConsumed())
	for _, entry := range mustHistory(t, hidden, state) {
		if message := programErrorText(t, entry); message != "" {
			assert.Equal(t, "The tool failed with an unexpected error.", message, "hide gives a generic message")
		}
	}

	shown, shownModel := newAgent(t, agents.ToolErrorsShow)
	state, err = shown.Run(ctx, agents.UserText("go"))
	require.NoError(t, err)
	require.NoError(t, shownModel.AssertConsumed())
	found := false
	for _, entry := range mustHistory(t, shown, state) {
		if message := programErrorText(t, entry); message != "" {
			found = true
			assert.Contains(t, message, "the disk is on fire", "show gives the model the message")
		}
	}
	assert.True(t, found, "the failed call is in the history")

	raised, _ := newAgent(t, agents.ToolErrorsRaise)
	state, err = raised.Run(ctx, agents.UserText("go"))
	require.NoError(t, err)
	assert.IsType(t, agents.Failed{}, state, "raise fails the turn")
}

// programError returns the error a run_typescript program failed with: the model reads
// "run_typescript failed: <error JSON>" first. ok is false for a program that succeeded.
func programError(t *testing.T, entry agents.Entry) (programFailure, bool) {
	t.Helper()
	result, isResult := entry.(agents.ToolResultEntry)
	if !isResult || result.Name == nil || *result.Name != "run_typescript" || len(result.Content) == 0 {
		return programFailure{}, false
	}
	first, isText := result.Content[0].(agents.TextContentBlock)
	text, failed := strings.CutPrefix(first.Text, "run_typescript failed: ")
	if !isText || !failed {
		return programFailure{}, false
	}
	// The error JSON is followed by the call summary and the program's output.
	var failure programFailure
	require.NoError(t, json.NewDecoder(strings.NewReader(text)).Decode(&failure))
	return failure, true
}

// programFailure is the error a run_typescript program failed with.
type programFailure struct {
	Message string `json:"message"`
	Tool    string `json:"tool"`
}

// programErrorText returns the message of the error a run_typescript program failed with, or "".
func programErrorText(t *testing.T, entry agents.Entry) string {
	t.Helper()
	failure, _ := programError(t, entry)
	return failure.Message
}

func mustHistory(t *testing.T, agent *Agent, state agents.TurnState) []agents.Entry {
	t.Helper()
	session, err := agent.Session(state.Record().SessionID)
	require.NoError(t, err)
	history, err := session.History(context.Background())
	require.NoError(t, err)
	return history
}

// Agent: "permission_mode: 'ask' opens an approval for each call, and 'deny' refuses them."
func TestPermissionModeAskOpensAnApprovalAndDenyRefuses(t *testing.T) {
	tool := mustTool(t, "ping", func(ctx context.Context, in struct{}) (string, error) { return "pong", nil },
		agents.ToolDescription("Replies pong."))
	program := "async function main() {\n  return await tools.client.ping({});\n}"
	ctx := context.Background()

	asked, model := scripted(t, agentstesting.RunTypescript(program), agentstesting.Reply("allowed"))
	asked, err := asked.With(agents.WithTools(tool), agents.WithPermissionMode(agents.PermissionModeAsk))
	require.NoError(t, err)
	var askedRequest *agents.ApprovalRequest
	state, err := asked.Run(ctx, agents.UserText("go"), agents.OnApproval(
		func(ctx context.Context, cc *agents.ApprovalCallbackContext, request agents.ApprovalRequest) (agents.ApprovalResponse, error) {
			askedRequest = &request
			return agents.AllowApproval{}, nil
		}))
	require.NoError(t, err)
	require.NotNil(t, askedRequest, "ask opens an approval")
	assert.Equal(t, "allowed", textOf(state))
	require.NoError(t, model.AssertConsumed())

	denied, _ := scripted(t, agentstesting.RunTypescript(program), agentstesting.Reply("refused"))
	denied, err = denied.With(agents.WithTools(tool), agents.WithPermissionMode(agents.PermissionModeDeny))
	require.NoError(t, err)
	state, err = denied.Run(ctx, agents.UserText("go"))
	require.NoError(t, err)
	assert.Equal(t, "refused", textOf(state))
	for _, entry := range mustHistory(t, denied, state) {
		if result, ok := entry.(agents.ToolResultEntry); ok {
			assert.True(t, result.IsError, "deny refuses the call")
		}
	}
}

// Agent: "permission_policy: Rules that decide per tool, and per argument, whether a call runs, asks or is
// refused. It needs permission_mode='auto'."
func TestPermissionPolicyDecidesPerTool(t *testing.T) {
	ping := mustTool(t, "ping", func(ctx context.Context, in struct{}) (string, error) { return "pong", nil },
		agents.ToolDescription("Replies pong."))
	transfer := mustTool(t, "transfer", func(ctx context.Context, in struct{ Amount int `json:"amount"` }) (string, error) {
		return "sent", nil
	}, agents.ToolDescription("Sends money."))
	program := "async function main() {\n  await tools.client.ping({});\n  return await tools.client.transfer({amount: 10});\n}"
	agent, model := scripted(t, agentstesting.RunTypescript(program), agentstesting.Reply("done"))
	agent, err := agent.With(agents.WithTools(ping, transfer),
		agents.WithPermissionPolicy(agents.PermissionPolicy{Default: agents.PermissionAllow, Rules: []agents.PermissionRule{
			{Tools: []string{"client.transfer"}, Decision: agents.PermissionDeny},
		}}))
	require.NoError(t, err)

	state, err := agent.Run(context.Background(), agents.UserText("go"))
	require.NoError(t, err)
	require.NoError(t, model.AssertConsumed())
	// Both tools run inside one program: the allowed one resolves, the refused one rejects it.
	var messages []string
	for _, entry := range mustHistory(t, agent, state) {
		if message := programErrorText(t, entry); message != "" {
			messages = append(messages, message)
		}
	}
	require.Len(t, messages, 1, "the program ends on the refused call")
	assert.Equal(t, "Tool call denied by permission policy.", messages[0])
	// The ToolError names the refused tool, so the program can branch on it.
	var refused programFailure
	for _, entry := range mustHistory(t, agent, state) {
		if failure, ok := programError(t, entry); ok {
			refused = failure
		}
	}
	assert.Equal(t, "tools.client.transfer", refused.Tool)
}

// Agent: "permission_policy ... It needs permission_mode='auto'."
func TestPermissionPolicyNeedsAutoMode(t *testing.T) {
	_, err := agents.New("mistral-large-latest",
		agents.WithPermissionMode(agents.PermissionModeAsk),
		agents.WithPermissionPolicy(agents.PermissionPolicy{Default: agents.PermissionAllow}))
	require.Error(t, err)
	assert.ErrorIs(t, err, agents.ErrSdk)
}

// Agent: "max_identical_tool_failures: the most times in a row that the same tool call, with the same
// arguments, may fail the same way before the turn returns Completed with stop reason repeated_tool_failure".
func TestMaxIdenticalToolFailuresStopsTheTurn(t *testing.T) {
	boom := mustTool(t, "boom", func(ctx context.Context, in struct{}) (string, error) {
		return "", errors.New("always")
	}, agents.ToolDescription("Fails."))
	program := "async function main() {\n  return await tools.client.boom({});\n}"
	agent, _ := scripted(t, agentstesting.RunTypescript(program), agentstesting.RunTypescript(program),
		agentstesting.RunTypescript(program), agentstesting.Reply("never reached"))
	agent, err := agent.With(agents.WithTools(boom), agents.WithMaxIdenticalToolFailures(2))
	require.NoError(t, err)

	state, err := agent.Run(context.Background(), agents.UserText("go"))
	require.NoError(t, err)
	completed, ok := state.(agents.Completed)
	require.True(t, ok, "%T", state)
	require.NotNil(t, completed.StopReason)
	require.NotNil(t, completed.StopReason)
	assert.Equal(t, agents.StopRepeatedToolFailure, *completed.StopReason)
	assert.NotEqual(t, "never reached", textOf(state))
}

// Agent: "output_type: A Pydantic model that the final answer of every turn must match."
func TestAnAnswerOutsideTheOutputSchemaIsInvalidOutput(t *testing.T) {
	agent, model := scripted(t, agentstesting.Reply("just a string"))
	agent, err := agent.With(agents.WithOutputSchema(mustSchema(t, `{"type":"object","properties":{"name":{"type":"string"},`+
		`"age":{"type":"integer"}},"required":["name","age"],"additionalProperties":false}`)))
	require.NoError(t, err)

	state, err := agent.Run(context.Background(), agents.UserText("who"))
	require.NoError(t, err)
	// Python asks no second answer: the invalid one is the turn's InvalidOutput, with its text.
	completed, ok := state.(agents.Completed)
	require.True(t, ok, "%T", state)
	require.NotNil(t, completed.InvalidOutput)
	assert.JSONEq(t, `"just a string"`, string(completed.InvalidOutput.Raw))
	assert.Nil(t, completed.Output)
	require.NoError(t, model.AssertConsumed())
}

func mustSchema(t *testing.T, schema string) []byte {
	t.Helper()
	var decoded map[string]any
	require.NoError(t, json.Unmarshal([]byte(schema), &decoded))
	return []byte(schema)
}

// Hook: "pre_tool_call: PreToolCallSkip skips the call; the model reads Reason."
func TestAPreToolCallHookCanSkipTheCall(t *testing.T) {
	calls := 0
	tool := mustTool(t, "ping", func(ctx context.Context, in struct{}) (string, error) {
		calls++
		return "pong", nil
	}, agents.ToolDescription("Replies pong."))
	program := "async function main() {\n  return await tools.client.ping({});\n}"
	agent, model := scripted(t, agentstesting.RunTypescript(program), agentstesting.Reply("skipped"))
	hook := &agents.Hook{PreToolCall: func(ctx context.Context, hc *agents.HookCallbackContext, call agents.PreToolCall) (agents.HookResult, error) {
		return agents.PreToolCallSkip{Reason: agents.ContentBlocks{agents.TextBlock("not today")}}, nil
	}}
	agent, err := agent.With(agents.WithTools(tool), agents.WithHooks(hook))
	require.NoError(t, err)

	state, err := agent.Run(context.Background(), agents.UserText("go"))
	require.NoError(t, err)
	assert.Equal(t, "skipped", textOf(state))
	assert.Equal(t, 0, calls, "the skipped call never runs")
	require.NoError(t, model.AssertConsumed())
}

// Hook: "post_llm_call: PostLlmCallHookReject rejects the model's answer, and ends the turn with reason."
func TestAPostLlmCallHookCanRejectTheAnswer(t *testing.T) {
	agent, model := scripted(t, agentstesting.Reply("a bad answer"))
	hook := &agents.Hook{PostLlmCall: func(ctx context.Context, hc *agents.HookCallbackContext, invocation agents.PostLlmCall) (agents.HookResult, error) {
		return agents.PostLlmCallReject{Reason: agents.ContentBlocks{agents.TextBlock("unsafe")}}, nil
	}}
	agent, err := agent.With(agents.WithHooks(hook))
	require.NoError(t, err)

	state, err := agent.Run(context.Background(), agents.UserText("go"))
	require.NoError(t, err)
	assert.NotEqual(t, "a bad answer", textOf(state))
	require.NoError(t, model.AssertConsumed())
}

// Hook: "post_llm_call: PostLlmCallHookRetry asks the model to answer again, with feedback."
func TestAPostLlmCallHookCanRetryTheAnswer(t *testing.T) {
	agent, model := scripted(t, agentstesting.Reply("too short"), agentstesting.Reply("a much better answer"))
	hook := &agents.Hook{PostLlmCall: func(ctx context.Context, hc *agents.HookCallbackContext, invocation agents.PostLlmCall) (agents.HookResult, error) {
		if len(invocation.Text) < 10 {
			return agents.PostLlmCallRetry{Feedback: agents.ContentBlocks{agents.TextBlock("answer more fully")}}, nil
		}
		return agents.PostLlmCallAccept{}, nil
	}}
	agent, err := agent.With(agents.WithHooks(hook))
	require.NoError(t, err)

	state, err := agent.Run(context.Background(), agents.UserText("go"))
	require.NoError(t, err)
	assert.Equal(t, "a much better answer", textOf(state))
	require.NoError(t, model.AssertConsumed())
}

// Client tools: "on_client_tool answers their client tool calls, so the wait does not return Blocked on them."
func TestOnClientToolAnswersAClientToolCall(t *testing.T) {
	lookup, err := agents.NewClientTool[struct{ Key string `json:"key"` }, string]("lookup", agents.ToolDescription("Looks a key up."))
	require.NoError(t, err)
	program := "async function main() {\n  return await tools.client.lookup({key: 'a'});\n}"
	agent, model := scripted(t, agentstesting.RunTypescript(program), agentstesting.Reply("got it"))
	agent, err = agent.With(agents.WithTools(lookup))
	require.NoError(t, err)

	state, err := agent.Run(context.Background(), agents.UserText("go"), agents.OnClientToolFunc(
		func(ctx context.Context, call agents.ClientToolCall) (any, error) {
			return "value-of-" + string(call.Arguments["key"]), nil
		}))
	require.NoError(t, err)
	assert.Equal(t, "got it", textOf(state))
	require.NoError(t, model.AssertConsumed())
}

// Client tools: without a handler the turn is Blocked on the open callback.
func TestWithoutAnHandlerTheTurnIsBlockedOnTheClientToolCall(t *testing.T) {
	lookup, err := agents.NewClientTool[struct{ Key string `json:"key"` }, string]("lookup", agents.ToolDescription("Looks a key up."))
	require.NoError(t, err)
	program := "async function main() {\n  return await tools.client.lookup({key: 'a'});\n}"
	agent, _ := scripted(t, agentstesting.RunTypescript(program), agentstesting.Reply("got it"))
	agent, err = agent.With(agents.WithTools(lookup))
	require.NoError(t, err)

	state, err := agent.Run(context.Background(), agents.UserText("go"))
	require.NoError(t, err)
	blocked, ok := state.(agents.Blocked)
	require.True(t, ok, "%T", state)
	require.Len(t, blocked.Callbacks, 1)
	_, isCall := blocked.Callbacks[0].(agents.OpenClientToolCall)
	assert.True(t, isCall)
}

// Agent: "instructions: Your instructions to the model, added to the agent loop's default system prompt."
func TestInstructionsReachTheModel(t *testing.T) {
	agent, model := scripted(t, agentstesting.Reply("ok"))
	agent, err := agent.With(agents.WithInstructions("Always answer in French."))
	require.NoError(t, err)
	_, err = agent.Run(context.Background(), agents.UserText("hi"))
	require.NoError(t, err)
	require.NoError(t, model.AssertConsumed())
	lines := model.Transcript(0)
	require.NotEmpty(t, lines)
	joined := strings.Join(lines, "\n")
	assert.Contains(t, joined, "Always answer in French.")
	assert.Contains(t, joined, "hi")
}

