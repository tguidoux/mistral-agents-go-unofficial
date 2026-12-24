package harness_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
)

// The agents.* parity tests make the calls of testdata/agents/cases.json and compare each result or error, and
// what the model reads for each direct wait call, with what the Python SDK gave (testdata/agents/expected.json,
// captured by testdata/agents/oracle.py; see testdata/agents/README.md).

// agentsCase is one session of cases.json: its program's agents.* calls, then its direct wait calls.
type agentsCase struct {
	Name  string               `json:"name"`
	Calls [][2]json.RawMessage `json:"calls"`
	Wait  []json.RawMessage    `json:"wait"`
}

// agentsExpectation is the oracle's record of one case.
type agentsExpectation struct {
	Name  string            `json:"name"`
	Calls []json.RawMessage `json:"calls"`
	Wait  []string          `json:"wait"`
}

func TestAgentFunctionsMatchThePythonHarness(t *testing.T) {
	var cases []agentsCase
	readJSON(t, "testdata/agents/cases.json", &cases)
	var expected []agentsExpectation
	readJSON(t, "testdata/agents/expected.json", &expected)
	require.Len(t, expected, len(cases))
	for i, c := range cases {
		want := expected[i]
		require.Equal(t, c.Name, want.Name)
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			calls, waits := runAgentsCase(t, c)
			require.Len(t, calls, len(want.Calls))
			for j := range want.Calls {
				assert.JSONEq(t, string(want.Calls[j]), string(calls[j]), "call %d: %s(%s)", j, c.Calls[j][0],
					c.Calls[j][1])
				// The results keep Python's key order: a program reads them with JSON.stringify.
				assert.Equal(t, compactJSON(t, want.Calls[j]), compactJSON(t, calls[j]), "call %d", j)
			}
			assert.Equal(t, want.Wait, waits)
		})
	}
}

// runAgentsCase runs the case as oracle.py does: one run_typescript program with every call, each error caught,
// then each wait call; a child replies at once.
func runAgentsCase(t *testing.T, c agentsCase) ([]json.RawMessage, []string) {
	t.Helper()
	var program strings.Builder
	program.WriteString("async function main() {\n  const out = [];\n")
	for _, call := range c.Calls {
		var function string
		require.NoError(t, json.Unmarshal(call[0], &function))
		fmt.Fprintf(&program, "  try { out.push(await tools.agents.%s(%s)); } catch (e) { out.push({code: e.code, "+
			"message: e.message, details: e.details ?? null}); }\n", function, call[1])
	}
	program.WriteString("  return out;\n}")
	var steps []string
	if len(c.Calls) > 0 {
		code, _ := json.Marshal(map[string]string{"code": program.String()})
		steps = append(steps, harness.RunTypescriptID+" "+string(code))
	}
	for _, arguments := range c.Wait {
		steps = append(steps, "wait "+string(arguments))
	}

	var mu sync.Mutex
	var rootRequests []*harness.CompletionRequest
	provider := &funcProvider{fn: func(_ context.Context, _ int, request *harness.CompletionRequest,
		yield func(harness.StreamItem, error) bool) {
		if isChildRequest(request) {
			reply(yield, "child done", 0)
			return
		}
		mu.Lock()
		rootRequests = append(rootRequests, request)
		step := len(rootRequests) - 1
		mu.Unlock()
		if step >= len(steps) {
			reply(yield, "done", 0)
			return
		}
		name, arguments, _ := strings.Cut(steps[step], " ")
		id := fmt.Sprintf("c%d", step)
		if yield(harness.ToolCallStarted{CallID: id, Name: name}, nil) &&
			yield(harness.ToolCallArguments{CallID: id, JSON: arguments}, nil) {
			yield(harness.Finished{FinishReason: harness.FinishToolCall}, nil)
		}
	}}
	cfg := config(provider)
	cfg.Programmatic = true
	cfg.MaxIterations = len(steps) + 2
	cfg.SubagentsEnabled, cfg.GenericSubagents = true, true
	cfg.Subagents = []*harness.SubagentSpec{{Name: "researcher", Description: "Finds facts.", Config: config(provider)}}
	rt := harness.NewRuntime(harness.RuntimeOptions{})
	defer rt.Close()
	sessionID, turnID, err := rt.StartSession(harness.StartParams{Config: cfg, Message: harness.TextContent("Go")})
	require.NoError(t, err)
	read := waitSettled(t, rt, sessionID, turnID, time.After(30*time.Second))
	require.Equal(t, harness.OutcomeCompleted, read.Termination.Outcome)

	mu.Lock()
	defer mu.Unlock()
	var messages []string
	for _, message := range rootRequests[len(rootRequests)-1].Messages {
		if message.Role == harness.RoleTool {
			messages = append(messages, message.Content.Text())
		}
	}
	var calls []json.RawMessage
	if len(c.Calls) > 0 {
		require.NoError(t, json.Unmarshal([]byte(messages[0]), &calls), messages[0])
		messages = messages[1:]
	}
	return calls, messages
}

// isChildRequest reports whether a model call is a child's: its conversation holds a task from another agent.
func isChildRequest(request *harness.CompletionRequest) bool {
	for _, message := range request.Messages {
		if message.Role == harness.RoleUser && strings.HasPrefix(message.Content.Text(), "Agent task from") {
			return true
		}
	}
	return false
}

// compactJSON is the JSON text without spaces, its members in their order.
func compactJSON(t *testing.T, value json.RawMessage) string {
	t.Helper()
	var b bytes.Buffer
	require.NoError(t, json.Compact(&b, value))
	return b.String()
}
