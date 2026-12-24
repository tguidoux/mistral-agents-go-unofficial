package harness_test

import (
	"context"
	"encoding/json"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
)

// The search_tool_functions parity tests make the calls of testdata/search/cases.json and compare what the model
// reads back, and the notices the session gives, with what the Python SDK gave (testdata/search/expected.json,
// captured by testdata/search/oracle.py; see testdata/search/README.md).

type searchCase struct {
	Name  string `json:"name"`
	Tools []struct {
		Name        string          `json:"name"`
		Group       string          `json:"group"`
		Description string          `json:"description"`
		Input       json.RawMessage `json:"input"`
		Output      json.RawMessage `json:"output"`
	} `json:"tools"`
	Calls []json.RawMessage `json:"calls"`
	// Subagents are the named configurations the agent may start children from: they offer the agents connector.
	Subagents []struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	} `json:"subagents"`
}

type searchExpectation struct {
	Name     string           `json:"name"`
	Messages []string         `json:"messages"`
	Notices  []map[string]any `json:"notices"`
}

func TestSearchToolFunctionsMatchesThePythonHarness(t *testing.T) {
	var cases []searchCase
	readJSON(t, "testdata/search/cases.json", &cases)
	var expected []searchExpectation
	readJSON(t, "testdata/search/expected.json", &expected)
	require.Len(t, expected, len(cases))
	for i, c := range cases {
		want := expected[i]
		require.Equal(t, c.Name, want.Name)
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			messages, notices, read := runSearchCase(t, c)
			require.Len(t, messages, len(want.Messages))
			for j := range want.Messages {
				assert.Equal(t, want.Messages[j], messages[j], "call %d: %s", j, c.Calls[j])
			}
			assert.Equal(t, want.Notices, notices)
			// Python lists neither the search calls nor their results: the turn records no tool call.
			assert.Empty(t, harness.TurnToolCalls(read.Entries))
			for _, entry := range read.Entries {
				assert.NotEqual(t, harness.EntryToolResult, entry.Type)
			}
		})
	}
}

// runSearchCase makes the case's calls, one per model reply, and returns the search messages the model read last,
// the details of the session's search notices, and the turn.
func runSearchCase(t *testing.T, c searchCase) ([]string, []map[string]any, harness.TurnRead) {
	t.Helper()
	var mu sync.Mutex
	var lastRequest *harness.CompletionRequest
	provider := &funcProvider{fn: func(_ context.Context, call int, request *harness.CompletionRequest,
		yield func(harness.StreamItem, error) bool) {
		mu.Lock()
		lastRequest = request
		mu.Unlock()
		if call <= len(c.Calls) {
			id := "s" + strconv.Itoa(call)
			if yield(harness.ToolCallStarted{CallID: id, Name: harness.SearchToolFunctionsID}, nil) &&
				yield(harness.ToolCallArguments{CallID: id, JSON: string(c.Calls[call-1])}, nil) {
				yield(harness.Finished{FinishReason: harness.FinishToolCall}, nil)
			}
			return
		}
		reply(yield, "done", 0)
	}}
	cfg := config(provider)
	cfg.Programmatic = true
	cfg.ProgramSleep = true
	cfg.MaxIterations = len(c.Calls) + 2
	for _, tool := range c.Tools {
		output := tool.Output
		if string(output) == "null" {
			output = nil
		}
		cfg.Tools = append(cfg.Tools, &harness.ToolSpec{ID: tool.Group + "." + tool.Name, ModelName: tool.Name,
			Kind: "client", ProgrammaticOnly: true, Description: tool.Description, InputSchema: tool.Input,
			OutputSchema: output})
	}
	for _, sub := range c.Subagents {
		cfg.SubagentsEnabled, cfg.GenericSubagents = true, true
		cfg.Subagents = append(cfg.Subagents, &harness.SubagentSpec{Name: sub.Name, Description: sub.Description,
			Config: config(provider)})
	}
	rt := harness.NewRuntime(harness.RuntimeOptions{})
	defer rt.Close()
	sessionID, turnID, err := rt.StartSession(harness.StartParams{Config: cfg, Message: harness.TextContent("Go")})
	require.NoError(t, err)
	read := waitSettled(t, rt, sessionID, turnID, time.After(20*time.Second))
	require.Equal(t, harness.OutcomeCompleted, read.Termination.Outcome)

	mu.Lock()
	defer mu.Unlock()
	var messages []string
	for _, message := range lastRequest.Messages {
		if message.Role == harness.RoleTool {
			messages = append(messages, message.Content.Text())
		}
	}
	events, _, _, err := rt.Events(sessionID, 0, nil)
	require.NoError(t, err)
	notices := []map[string]any{}
	for _, event := range events {
		if event.Type == harness.EventNotice && event.Fields["message"] == "Searched for relevant tools" {
			details, _ := json.Marshal(event.Fields["details"])
			var decoded map[string]any
			require.NoError(t, json.Unmarshal(details, &decoded))
			notices = append(notices, decoded)
		}
	}
	return messages, notices, read
}
