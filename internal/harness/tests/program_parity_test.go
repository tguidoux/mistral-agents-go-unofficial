package harness_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"regexp"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
)

// The run_typescript parity tests run the programs of testdata/programs/cases.json and compare what the model
// reads back, and the callbacks the turn blocks on, with what the Python SDK gave (testdata/programs/expected.json,
// captured by testdata/programs/oracle.py; see testdata/programs/README.md).

// programCase is one program of cases.json.
type programCase struct {
	Name           string            `json:"name"`
	Code           string            `json:"code"`
	Tools          []string          `json:"tools"`
	PermissionMode string            `json:"permission_mode"`
	Answers        []json.RawMessage `json:"answers"`
	ProgramTimeout float64           `json:"program_timeout"`
	Hooks          []string          `json:"hooks"`
}

// programExpectation is the oracle's record of one case.
type programExpectation struct {
	Name        string        `json:"name"`
	Outcome     string        `json:"outcome"`
	Blocked     [][]blockedOn `json:"blocked"`
	ToolMessage *string       `json:"tool_message"`
}

// blockedOn is one open callback of a Blocked turn.
type blockedOn struct {
	Kind  string          `json:"kind"`
	Title *string         `json:"title"`
	Input json.RawMessage `json:"input"`
	Call  *struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	} `json:"call"`
}

func TestRunTypescriptMatchesThePythonHarness(t *testing.T) {
	var cases []programCase
	readJSON(t, "testdata/programs/cases.json", &cases)
	var expected []programExpectation
	readJSON(t, "testdata/programs/expected.json", &expected)
	require.Len(t, expected, len(cases))
	for i, c := range cases {
		want := expected[i]
		require.Equal(t, c.Name, want.Name)
		t.Run(c.Name, func(t *testing.T) {
			t.Parallel()
			outcome, blocked, message := runProgramCase(t, c)
			assert.Equal(t, want.Outcome, outcome)
			assert.Equal(t, normalizeBlocked(t, want.Blocked), normalizeBlocked(t, blocked))
			require.NotNil(t, want.ToolMessage)
			assert.Equal(t, normalizeToolMessage(*want.ToolMessage), normalizeToolMessage(message))
		})
	}
}

func readJSON(t *testing.T, path string, into any) {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, into))
}

// parityTools are the tools of oracle.py, as the agents package compiles them.
func parityTools(names []string) []*harness.ToolSpec {
	all := map[string]*harness.ToolSpec{
		"get_weather": {ID: "client.get_weather", ModelName: "get_weather", Kind: "client", ProgrammaticOnly: true,
			Description: "Get the weather.", InputSchema: json.RawMessage(`{"properties":{"city":{"title":"City",` +
				`"type":"string"}},"required":["city"],"title":"GetWeatherArgs","type":"object"}`),
			Run: func(_ context.Context, call harness.ToolInvocation) harness.ToolOutcome {
				var input struct {
					City string `json:"city"`
				}
				_ = json.Unmarshal(call.Arguments, &input)
				structured, _ := json.Marshal(map[string]string{"forecast": "Sunny in " + input.City})
				return harness.ToolOutcome{Content: harness.TextContent(string(structured)), StructuredContent: structured}
			}},
		"ping": {ID: "client.ping", ModelName: "ping", Kind: "client", ProgrammaticOnly: true,
			Description: "Replies pong.", InputSchema: json.RawMessage(`{"properties":{},"type":"object"}`),
			Run: func(context.Context, harness.ToolInvocation) harness.ToolOutcome {
				return harness.ToolOutcome{Content: harness.TextContent("pong"), StructuredContent: json.RawMessage(`"pong"`)}
			}},
		"fail": {ID: "client.fail", ModelName: "fail", Kind: "client", ProgrammaticOnly: true,
			Description: "Always fails.", InputSchema: json.RawMessage(`{"properties":{"reason":{"type":"string"}},` +
				`"required":["reason"],"type":"object"}`),
			Run: func(context.Context, harness.ToolInvocation) harness.ToolOutcome {
				return harness.ErrorOutcome(harness.CodeToolFailed, "The tool failed with an unexpected error.")
			}},
		"aslow": {ID: "client.aslow", ModelName: "aslow", Kind: "client", ProgrammaticOnly: true,
			Description: "Sleeps then answers.", InputSchema: json.RawMessage(`{"properties":{"seconds":` +
				`{"type":"number"}},"required":["seconds"],"type":"object"}`),
			Run: func(ctx context.Context, call harness.ToolInvocation) harness.ToolOutcome {
				var input struct {
					Seconds float64 `json:"seconds"`
				}
				_ = json.Unmarshal(call.Arguments, &input)
				select {
				case <-time.After(time.Duration(input.Seconds * float64(time.Second))):
				case <-ctx.Done():
					return harness.ErrorOutcome(harness.CodeToolCallCancelled, "cancelled")
				}
				return harness.ToolOutcome{Content: harness.TextContent("slept"), StructuredContent: json.RawMessage(`"slept"`)}
			}},
		"lookup": {ID: "client.lookup", ModelName: "lookup", Kind: "client", Client: true, ProgrammaticOnly: true,
			Description: "Look a key up on the client.", InputSchema: json.RawMessage(`{"properties":{"key":` +
				`{"type":"string"}},"required":["key"],"type":"object"}`)},
	}
	var tools []*harness.ToolSpec
	for _, name := range names {
		tools = append(tools, all[name])
	}
	return tools
}

// parityHooks are the hooks of oracle.py.
var parityHooks = map[string]*harness.HookSpec{
	"skip_ping": {Name: "SkipPing", Points: map[string]func(context.Context, harness.HookCall) (harness.HookOutcome, error){
		harness.PointPreToolCall: func(_ context.Context, call harness.HookCall) (harness.HookOutcome, error) {
			if call.ToolID == "client.ping" {
				return harness.HookOutcome{Kind: harness.HookSkip, Content: harness.TextContent("not today")}, nil
			}
			return harness.HookOutcome{}, nil
		}}},
}

// runProgramCase runs c as oracle.py does and returns the turn's outcome, the callbacks it blocked on and the
// run_typescript message the model read.
func runProgramCase(t *testing.T, c programCase) (string, [][]blockedOn, string) {
	t.Helper()
	var mu sync.Mutex
	var lastRequest *harness.CompletionRequest
	provider := &funcProvider{fn: func(_ context.Context, call int, request *harness.CompletionRequest,
		yield func(harness.StreamItem, error) bool) {
		mu.Lock()
		lastRequest = request
		mu.Unlock()
		if call == 1 {
			programToolCall(yield, "c1", c.Code)
			return
		}
		reply(yield, "done", 0)
	}}
	cfg := config(provider)
	cfg.Programmatic = true
	cfg.ProgramSleep = true
	if c.PermissionMode == "ask" {
		// Python's "ask" opens an approval for each call a program makes, not for run_typescript itself: the same
		// decisions as this policy (see README.md).
		cfg.Policy = &harness.Policy{Default: harness.DecisionAsk, Rules: []harness.PolicyRule{
			{Tools: []string{harness.RunTypescriptID, harness.SearchToolFunctionsID}, Decision: harness.DecisionAllow}}}
	}
	cfg.Tools = parityTools(c.Tools)
	for _, name := range c.Hooks {
		cfg.Hooks = append(cfg.Hooks, parityHooks[name])
	}
	if c.ProgramTimeout > 0 {
		cfg.ProgramTimeout = time.Duration(c.ProgramTimeout * float64(time.Second))
	}
	rt := harness.NewRuntime(harness.RuntimeOptions{})
	defer rt.Close()
	sessionID, turnID, err := rt.StartSession(harness.StartParams{Config: cfg, Message: harness.TextContent("Go")})
	require.NoError(t, err)

	answers := c.Answers
	var blocked [][]blockedOn
	deadline := time.After(20 * time.Second)
	for {
		read := waitSettled(t, rt, sessionID, turnID, deadline)
		if read.Status == harness.TurnTerminated {
			mu.Lock()
			defer mu.Unlock()
			return outcomeName(read.Termination), blocked, lastToolMessage(t, lastRequest)
		}
		var open []blockedOn
		for _, callback := range read.Callbacks {
			open = append(open, blockedFrom(t, callback))
		}
		blocked = append(blocked, open)
		require.NotEmpty(t, answers, "the turn blocked again")
		answer := answers[0]
		answers = answers[1:]
		answerCallback(t, rt, sessionID, read.Callbacks[0], answer)
	}
}

// waitSettled waits until the turn ended or blocks on callbacks. A program opens the callbacks of a batch one after
// the other (Python opens them at once), so it waits until no new one opens for a moment.
func waitSettled(t *testing.T, rt *harness.Runtime, sessionID, turnID string, deadline <-chan time.Time) harness.TurnRead {
	t.Helper()
	for {
		changed := rt.Changed()
		read, err := rt.ReadTurn(sessionID, turnID, nil)
		require.NoError(t, err)
		if read.Status == harness.TurnTerminated {
			return read
		}
		quiet := time.After(time.Hour)
		if len(read.Callbacks) > 0 {
			quiet = time.After(100 * time.Millisecond)
		}
		select {
		case <-changed:
		case <-quiet:
			return read
		case <-deadline:
			t.Fatal("the turn did not settle")
		}
	}
}

func answerCallback(t *testing.T, rt *harness.Runtime, sessionID string, callback harness.Callback, raw json.RawMessage) {
	t.Helper()
	var delayed struct {
		Delay  float64         `json:"delay"`
		Answer json.RawMessage `json:"answer"`
	}
	if json.Unmarshal(raw, &delayed) == nil && delayed.Answer != nil {
		time.Sleep(time.Duration(delayed.Delay * float64(time.Second)))
		raw = delayed.Answer
	}
	var answer harness.CallbackAnswer
	var decision string
	switch {
	case json.Unmarshal(raw, &decision) == nil && (decision == "allow" || decision == "deny"):
		answer.Decision = decision
	default:
		// A client tool's result, as the SDK sends a JSON value: its text and structured content.
		var compact bytes.Buffer
		require.NoError(t, json.Compact(&compact, raw))
		answer.Result = &harness.ToolOutcome{Content: harness.TextContent(harness.SpacedJSON(raw)),
			StructuredContent: compact.Bytes()}
	}
	outcome, err := rt.Answer(sessionID, callback.ID, answer)
	require.NoError(t, err)
	require.Equal(t, harness.AnswerAnswered, outcome)
}

func blockedFrom(t *testing.T, callback harness.Callback) blockedOn {
	t.Helper()
	open := blockedOn{Kind: callback.Kind, Title: callback.Title}
	if callback.Request != nil {
		open.Input = callback.Request.Input
	}
	if callback.Call != nil {
		arguments, err := json.Marshal(callback.Call.Arguments)
		require.NoError(t, err)
		open.Call = &struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}{callback.Call.Name, arguments}
	}
	return open
}

// normalizeBlocked is the callbacks as canonical JSON, so field order and spacing do not count.
func normalizeBlocked(t *testing.T, blocked [][]blockedOn) string {
	t.Helper()
	if blocked == nil {
		blocked = [][]blockedOn{}
	}
	encoded, err := json.Marshal(blocked)
	require.NoError(t, err)
	return harness.CanonicalJSON(encoded)
}

func outcomeName(term *harness.Termination) string {
	switch term.Outcome {
	case harness.OutcomeCompleted:
		return "Completed"
	case harness.OutcomeFailed:
		return "Failed"
	case harness.OutcomeCancelled:
		return "Interrupted"
	}
	return term.Outcome
}

// lastToolMessage is the text of the last tool message of request.
func lastToolMessage(t *testing.T, request *harness.CompletionRequest) string {
	t.Helper()
	require.NotNil(t, request)
	for i := len(request.Messages) - 1; i >= 0; i-- {
		if request.Messages[i].Role == harness.RoleTool {
			return request.Messages[i].Content.Text()
		}
	}
	t.Fatal("no tool message")
	return ""
}

var (
	// stackMember is the "stack" member of a serialized error: V8's and goja's stack traces differ.
	stackMember = regexp.MustCompile(`,"stack":"(?:[^"\\]|\\.)*"`)
	// usedMember is the "used_ms" member of a budget error: the time the program used varies run to run.
	usedMember = regexp.MustCompile(`"used_ms":\d+`)
)

// normalizeToolMessage drops what is engine- or timing-specific from a run_typescript message: stack traces and the
// time a program used.
func normalizeToolMessage(message string) string {
	message = stackMember.ReplaceAllString(message, "")
	return usedMember.ReplaceAllString(message, `"used_ms":"<ms>"`)
}
