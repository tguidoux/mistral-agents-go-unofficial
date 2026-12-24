package harness_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
)

// programToolCall yields a run_typescript call of code.
func programToolCall(yield func(harness.StreamItem, error) bool, id, code string) {
	arguments, _ := json.Marshal(map[string]any{"code": code})
	if !yield(harness.ToolCallStarted{CallID: id, Name: harness.RunTypescriptID}, nil) {
		return
	}
	if !yield(harness.ToolCallArguments{CallID: id, JSON: string(arguments)}, nil) {
		return
	}
	yield(harness.Finished{FinishReason: harness.FinishToolCall, Usage: &harness.Usage{}}, nil)
}

// toolResultText is the text of the n-th tool result (from 0) the model read in its last request: the history keeps
// a program's own calls, while the model reads what main() returned (Python).
func toolResultText(t *testing.T, provider *funcProvider, n int) string {
	t.Helper()
	provider.mu.Lock()
	defer provider.mu.Unlock()
	require.NotEmpty(t, provider.requests)
	count := 0
	for _, message := range provider.requests[len(provider.requests)-1].Messages {
		if message.Role == harness.RoleTool {
			if count == n {
				return message.Content.Text()
			}
			count++
		}
	}
	t.Fatalf("no tool result %d", n)
	return ""
}

// weatherTool is a programmatic tool the program calls as tools.client.weather.
func weatherTool(calls *int) *harness.ToolSpec {
	return &harness.ToolSpec{ID: "client.weather", ModelName: "weather", Kind: "client", ProgrammaticOnly: true,
		Description: "Get the weather.", InputSchema: json.RawMessage(`{"type":"object","properties":{"city":` +
			`{"type":"string"}},"required":["city"]}`),
		Run: func(_ context.Context, call harness.ToolInvocation) harness.ToolOutcome {
			*calls++
			var input struct {
				City string `json:"city"`
			}
			_ = json.Unmarshal(call.Arguments, &input)
			return harness.ToolOutcome{Content: harness.TextContent("Sunny in " + input.City),
				StructuredContent: json.RawMessage(`{"forecast":"Sunny in ` + input.City + `"}`)}
		}}
}

func TestRunTypescriptCallsToolAndReturnsResult(t *testing.T) {
	calls := 0
	provider := &funcProvider{fn: func(_ context.Context, call int, request *harness.CompletionRequest,
		yield func(harness.StreamItem, error) bool) {
		if call == 1 {
			programToolCall(yield, "c1", "async function main() {\n  const r = await tools.client.weather({city: 'Paris'});\n  "+
				"console.log('got', r.forecast);\n  return r.forecast;\n}")
			return
		}
		reply(yield, "done", 0)
	}}
	cfg := config(provider)
	cfg.Programmatic = true
	cfg.Tools = []*harness.ToolSpec{weatherTool(&calls)}
	rt := harness.NewRuntime(harness.RuntimeOptions{})
	defer rt.Close()
	sessionID, turnID, err := rt.StartSession(harness.StartParams{Config: cfg, Message: harness.TextContent("Go")})
	require.NoError(t, err)
	read := waitTurn(t, rt, sessionID, turnID)
	assert.Equal(t, harness.OutcomeCompleted, read.Termination.Outcome)
	assert.Equal(t, 1, calls)
	// The model reads the value main() returned, then the program's console output (harness code_result).
	assert.Equal(t, "\"Sunny in Paris\"\nstdout:\ngot Sunny in Paris", toolResultText(t, provider, 0))

	// The model was offered run_typescript and search_tool_functions, not the programmatic tool.
	names := toolNames(provider.requests[0])
	assert.Contains(t, names, harness.RunTypescriptID)
	assert.Contains(t, names, harness.SearchToolFunctionsID)
	assert.NotContains(t, names, "weather")
	assert.Contains(t, provider.requests[0].Messages[0].Content.Text(), "## Using tool functions via run_typescript")
}

func toolNames(request *harness.CompletionRequest) []string {
	var names []string
	for _, tool := range request.Tools {
		names = append(names, tool.Name)
	}
	return names
}

func TestRunTypescriptReportsErrorsAndTimeout(t *testing.T) {
	provider := &funcProvider{fn: func(_ context.Context, call int, _ *harness.CompletionRequest,
		yield func(harness.StreamItem, error) bool) {
		switch call {
		case 1:
			programToolCall(yield, "c1", "async function main() { throw new Error('boom'); }")
		case 2:
			programToolCall(yield, "c2", "async function main() { while (true) {} }")
		case 3:
			programToolCall(yield, "c3", "const x = 1;")
		default:
			reply(yield, "done", 0)
		}
	}}
	cfg := config(provider)
	cfg.Programmatic = true
	cfg.ProgramTimeout = 200 * time.Millisecond
	rt := harness.NewRuntime(harness.RuntimeOptions{})
	defer rt.Close()
	sessionID, turnID, err := rt.StartSession(harness.StartParams{Config: cfg, Message: harness.TextContent("Go")})
	require.NoError(t, err)
	read := waitTurn(t, rt, sessionID, turnID)
	assert.Equal(t, harness.OutcomeCompleted, read.Termination.Outcome)

	thrown := toolResultText(t, provider, 0)
	assert.True(t, strings.HasPrefix(thrown, `run_typescript failed: {"name":"Error","message":"boom"`), thrown)

	// A busy round is stopped at the harness's 2 s execution limit, whatever the program's budget.
	timedOut := toolResultText(t, provider, 1)
	assert.Contains(t, timedOut, `run_typescript failed: {"name":"ExecutionTimeoutError"`)

	noMain := toolResultText(t, provider, 2)
	assert.Contains(t, noMain, "must define async function main()")
}

func TestRunTypescriptToolErrorIsCatchable(t *testing.T) {
	provider := &funcProvider{fn: func(_ context.Context, call int, _ *harness.CompletionRequest,
		yield func(harness.StreamItem, error) bool) {
		if call == 1 {
			programToolCall(yield, "c1", "async function main() {\n  try {\n    await tools.client.weather({});\n  } "+
				"catch (e) {\n    return {name: e.name, code: e.code, tool: e.tool, message: e.message};\n  }\n}")
			return
		}
		reply(yield, "done", 0)
	}}
	cfg := config(provider)
	cfg.Programmatic = true
	calls := 0
	cfg.Tools = []*harness.ToolSpec{weatherTool(&calls)}
	rt := harness.NewRuntime(harness.RuntimeOptions{})
	defer rt.Close()
	sessionID, turnID, err := rt.StartSession(harness.StartParams{Config: cfg, Message: harness.TextContent("Go")})
	require.NoError(t, err)
	read := waitTurn(t, rt, sessionID, turnID)
	assert.Equal(t, harness.OutcomeCompleted, read.Termination.Outcome)
	assert.Equal(t, 0, calls, "the invalid call did not run")
	result := toolResultText(t, provider, 0)
	assert.Contains(t, result, `"name":"ToolError"`)
	assert.Contains(t, result, `"code":"invalid_arguments"`)
	assert.Contains(t, result, `"tool":"tools.client.weather"`)
}

func TestRunTypescriptSleep(t *testing.T) {
	provider := &funcProvider{fn: func(_ context.Context, call int, _ *harness.CompletionRequest,
		yield func(harness.StreamItem, error) bool) {
		if call == 1 {
			programToolCall(yield, "c1", "async function main() { await tools.self.sleep({seconds: 0.05}); return 'slept'; }")
			return
		}
		reply(yield, "done", 0)
	}}
	cfg := config(provider)
	cfg.Programmatic = true
	cfg.ProgramSleep = true
	rt := harness.NewRuntime(harness.RuntimeOptions{})
	defer rt.Close()
	started := time.Now()
	sessionID, turnID, err := rt.StartSession(harness.StartParams{Config: cfg, Message: harness.TextContent("Go")})
	require.NoError(t, err)
	read := waitTurn(t, rt, sessionID, turnID)
	assert.Equal(t, harness.OutcomeCompleted, read.Termination.Outcome)
	assert.GreaterOrEqual(t, time.Since(started), 50*time.Millisecond)
	assert.Equal(t, `"slept"`, toolResultText(t, provider, 0))
}

func TestSearchToolFunctions(t *testing.T) {
	provider := &funcProvider{fn: func(_ context.Context, call int, _ *harness.CompletionRequest,
		yield func(harness.StreamItem, error) bool) {
		switch call {
		case 1:
			arguments, _ := json.Marshal(map[string]any{"mode": "best_match", "query": "weather city"})
			yield(harness.ToolCallStarted{CallID: "c1", Name: harness.SearchToolFunctionsID}, nil)
			yield(harness.ToolCallArguments{CallID: "c1", JSON: string(arguments)}, nil)
			yield(harness.Finished{FinishReason: harness.FinishToolCall, Usage: &harness.Usage{}}, nil)
		case 2:
			arguments, _ := json.Marshal(map[string]any{"mode": "details", "functions": []string{"client.weather"}})
			yield(harness.ToolCallStarted{CallID: "c2", Name: harness.SearchToolFunctionsID}, nil)
			yield(harness.ToolCallArguments{CallID: "c2", JSON: string(arguments)}, nil)
			yield(harness.Finished{FinishReason: harness.FinishToolCall, Usage: &harness.Usage{}}, nil)
		default:
			reply(yield, "done", 0)
		}
	}}
	cfg := config(provider)
	cfg.Programmatic = true
	calls := 0
	cfg.Tools = []*harness.ToolSpec{weatherTool(&calls)}
	rt := harness.NewRuntime(harness.RuntimeOptions{})
	defer rt.Close()
	sessionID, turnID, err := rt.StartSession(harness.StartParams{Config: cfg, Message: harness.TextContent("Go")})
	require.NoError(t, err)
	read := waitTurn(t, rt, sessionID, turnID)
	assert.Equal(t, harness.OutcomeCompleted, read.Termination.Outcome)
	assert.Contains(t, toolResultText(t, provider, 0), "# Best Matching Tool Candidates\n\n1. client.weather - ")
	assert.Contains(t, toolResultText(t, provider, 1), "  - name: client.weather\n")
	assert.Contains(t, toolResultText(t, provider, 1), "declare namespace tools.client {\n  type WeatherArg = {")
}

func TestProgrammaticOffOffersEveryToolDirectly(t *testing.T) {
	provider := &funcProvider{fn: func(_ context.Context, _ int, _ *harness.CompletionRequest,
		yield func(harness.StreamItem, error) bool) {
		reply(yield, "done", 0)
	}}
	cfg := config(provider)
	calls := 0
	cfg.Tools = []*harness.ToolSpec{weatherTool(&calls)}
	rt := harness.NewRuntime(harness.RuntimeOptions{})
	defer rt.Close()
	sessionID, turnID, err := rt.StartSession(harness.StartParams{Config: cfg, Message: harness.TextContent("Go")})
	require.NoError(t, err)
	waitTurn(t, rt, sessionID, turnID)
	names := toolNames(provider.requests[0])
	assert.Contains(t, names, "weather")
	assert.NotContains(t, names, harness.RunTypescriptID)
	assert.NotContains(t, provider.requests[0].Messages[0].Content.Text(), "run_typescript")
}

func TestRunTypescriptRefusesForbiddenAPIs(t *testing.T) {
	provider := &funcProvider{fn: func(_ context.Context, call int, _ *harness.CompletionRequest,
		yield func(harness.StreamItem, error) bool) {
		if call == 1 {
			programToolCall(yield, "c1", "async function main() { return fetch('https://example.com'); }")
			return
		}
		reply(yield, "done", 0)
	}}
	cfg := config(provider)
	cfg.Programmatic = true
	rt := harness.NewRuntime(harness.RuntimeOptions{})
	defer rt.Close()
	sessionID, turnID, err := rt.StartSession(harness.StartParams{Config: cfg, Message: harness.TextContent("Go")})
	require.NoError(t, err)
	waitTurn(t, rt, sessionID, turnID)
	assert.Contains(t, toolResultText(t, provider, 0), "fetch() is not supported in the sandbox")
}

func TestSearchToolFunctionsEdges(t *testing.T) {
	provider := &funcProvider{fn: func(_ context.Context, call int, _ *harness.CompletionRequest,
		yield func(harness.StreamItem, error) bool) {
		switch call {
		case 1:
			arguments, _ := json.Marshal(map[string]any{"mode": "best_match", "query": "unrelated thing"})
			yield(harness.ToolCallStarted{CallID: "c1", Name: harness.SearchToolFunctionsID}, nil)
			yield(harness.ToolCallArguments{CallID: "c1", JSON: string(arguments)}, nil)
			yield(harness.Finished{FinishReason: harness.FinishToolCall, Usage: &harness.Usage{}}, nil)
		case 2:
			arguments, _ := json.Marshal(map[string]any{"mode": "details", "functions": []string{"client.nope"}})
			yield(harness.ToolCallStarted{CallID: "c2", Name: harness.SearchToolFunctionsID}, nil)
			yield(harness.ToolCallArguments{CallID: "c2", JSON: string(arguments)}, nil)
			yield(harness.Finished{FinishReason: harness.FinishToolCall, Usage: &harness.Usage{}}, nil)
		case 3:
			arguments, _ := json.Marshal(map[string]any{"mode": "best_match"})
			yield(harness.ToolCallStarted{CallID: "c3", Name: harness.SearchToolFunctionsID}, nil)
			yield(harness.ToolCallArguments{CallID: "c3", JSON: string(arguments)}, nil)
			yield(harness.Finished{FinishReason: harness.FinishToolCall, Usage: &harness.Usage{}}, nil)
		default:
			reply(yield, "done", 0)
		}
	}}
	cfg := config(provider)
	cfg.Programmatic = true
	calls := 0
	cfg.Tools = []*harness.ToolSpec{weatherTool(&calls)}
	rt := harness.NewRuntime(harness.RuntimeOptions{})
	defer rt.Close()
	sessionID, turnID, err := rt.StartSession(harness.StartParams{Config: cfg, Message: harness.TextContent("Go")})
	require.NoError(t, err)
	read := waitTurn(t, rt, sessionID, turnID)
	assert.Equal(t, harness.OutcomeCompleted, read.Termination.Outcome)
	assert.Contains(t, toolResultText(t, provider, 0), "\n---\n\nNo matching tool functions found for query \"unrelated thing\".")
	assert.Contains(t, toolResultText(t, provider, 1), "# Missing Exact Names")
	assert.Contains(t, toolResultText(t, provider, 2), "No query provided")
}

func TestRunTypescriptWithoutProgrammaticToolsOffersNoDiscovery(t *testing.T) {
	provider := &funcProvider{fn: func(_ context.Context, _ int, _ *harness.CompletionRequest,
		yield func(harness.StreamItem, error) bool) {
		reply(yield, "done", 0)
	}}
	cfg := config(provider)
	cfg.Programmatic = true
	rt := harness.NewRuntime(harness.RuntimeOptions{})
	defer rt.Close()
	sessionID, turnID, err := rt.StartSession(harness.StartParams{Config: cfg, Message: harness.TextContent("Go")})
	require.NoError(t, err)
	waitTurn(t, rt, sessionID, turnID)
	names := toolNames(provider.requests[0])
	assert.Contains(t, names, harness.RunTypescriptID)
	assert.NotContains(t, names, harness.SearchToolFunctionsID, "nothing to search without a programmatic tool")
	for _, tool := range provider.requests[0].Tools {
		if tool.Name == harness.RunTypescriptID {
			assert.Contains(t, tool.Description, "Use only documented function paths and argument shapes.")
			assert.NotContains(t, tool.Description, "search_tool_functions")
		}
	}
}

func TestRunTypescriptBudgetEndsAProgramThatAwaits(t *testing.T) {
	provider := &funcProvider{fn: func(_ context.Context, call int, _ *harness.CompletionRequest,
		yield func(harness.StreamItem, error) bool) {
		if call == 1 {
			programToolCall(yield, "c1", "async function main() { await tools.self.sleep({seconds: 20}); return 'slept'; }")
			return
		}
		reply(yield, "done", 0)
	}}
	cfg := config(provider)
	cfg.Programmatic = true
	cfg.ProgramSleep = true
	cfg.ProgramTimeout = 200 * time.Millisecond
	rt := harness.NewRuntime(harness.RuntimeOptions{})
	defer rt.Close()
	started := time.Now()
	sessionID, turnID, err := rt.StartSession(harness.StartParams{Config: cfg, Message: harness.TextContent("Go")})
	require.NoError(t, err)
	read := waitTurn(t, rt, sessionID, turnID)
	assert.Equal(t, harness.OutcomeCompleted, read.Termination.Outcome)
	assert.Less(t, time.Since(started), 3*time.Second, "the budget ends the program, not the sleep")
	assert.Contains(t, toolResultText(t, provider, 0), "ProgramBudgetExceeded")
}

func TestInterruptEndsAProgramThatAwaits(t *testing.T) {
	sleeping := make(chan struct{})
	slow := &harness.ToolSpec{ID: "client.slow", ModelName: "slow", Kind: "client", ProgrammaticOnly: true,
		Description: "Never returns.", InputSchema: json.RawMessage(`{"type":"object"}`),
		Run: func(_ context.Context, _ harness.ToolInvocation) harness.ToolOutcome {
			close(sleeping)
			select {} // a tool that ignores its context
		}}
	provider := &funcProvider{fn: func(_ context.Context, call int, _ *harness.CompletionRequest,
		yield func(harness.StreamItem, error) bool) {
		if call == 1 {
			programToolCall(yield, "c1", "async function main() { await tools.client.slow({}); return 'x'; }")
			return
		}
		reply(yield, "done", 0)
	}}
	cfg := config(provider)
	cfg.Programmatic = true
	cfg.ProgramTimeout = time.Minute
	cfg.Tools = []*harness.ToolSpec{slow}
	rt := harness.NewRuntime(harness.RuntimeOptions{})
	sessionID, turnID, err := rt.StartSession(harness.StartParams{Config: cfg, Message: harness.TextContent("Go")})
	require.NoError(t, err)
	select {
	case <-sleeping:
	case <-time.After(5 * time.Second):
		t.Fatal("the program did not call the tool")
	}
	interrupted := make(chan struct{})
	go func() {
		_, _, _ = rt.Interrupt(sessionID, turnID)
		close(interrupted)
	}()
	select {
	case <-interrupted:
	case <-time.After(3 * time.Second):
		t.Fatal("Interrupt still blocked while the program awaits")
	}
	read := waitTurn(t, rt, sessionID, turnID)
	assert.Equal(t, harness.OutcomeCancelled, read.Termination.Outcome)
}
