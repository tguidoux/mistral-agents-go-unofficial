// Command parity runs one parity scenario on the Go SDK and prints its trace as JSON, the shape
// parity/python/run_scenario.py prints: the events, the turn records and the errors, without ids or cursors.
//
// Usage: go run ./parity/go SCENARIO
//
// The model calls go to MISTRAL_API_URL, the parity fake server, which records the requests. Each scenario mirrors
// the Python driver's scenario of the same name: the same agent, the same calls.
package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
)

const model = "mistral-large-latest"

type trace struct {
	mu      sync.Mutex
	Events  []any    `json:"events"`
	Results []any    `json:"results"`
	Errors  []string `json:"errors"`
}

func (t *trace) onEvent(_ context.Context, event agents.Event) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.Events = append(t.Events, normEvent(event))
	return nil
}

func (t *trace) result(state agents.TurnState, err error) {
	if err != nil {
		t.error(err)
		return
	}
	t.Results = append(t.Results, normState(state))
}

func (t *trace) error(err error) { t.Errors = append(t.Errors, err.Error()) }

func raw(value json.RawMessage) any {
	if len(value) == 0 {
		return nil
	}
	var out any
	if json.Unmarshal(value, &out) != nil {
		return string(value)
	}
	return out
}

func blocks(content agents.ContentBlocks) []any {
	out := []any{}
	for _, block := range content {
		encoded, _ := json.Marshal(block)
		var view map[string]any
		_ = json.Unmarshal(encoded, &view)
		if view["type"] == "text" {
			out = append(out, map[string]any{"type": "text", "text": view["text"]})
			continue
		}
		out = append(out, view)
	}
	return out
}

func normEntry(entry agents.Entry) any {
	switch e := entry.(type) {
	case agents.MessageEntry:
		return map[string]any{"type": "MessageEntry", "role": e.Role, "content": blocks(e.Content)}
	case agents.ContextMessage:
		return map[string]any{"type": "ContextMessage", "role": e.Role, "content": blocks(e.Content), "kind": e.Kind}
	case agents.ToolCallEntry:
		return map[string]any{"type": "ToolCallEntry", "name": e.Name, "tool_call_id": e.ToolCallID,
			"arguments": raw(e.Arguments)}
	case agents.ToolResultEntry:
		return map[string]any{"type": "ToolResultEntry", "name": e.Name, "tool_call_id": e.ToolCallID,
			"content": blocks(e.Content), "structured_content": raw(e.StructuredContent), "is_error": e.IsError}
	}
	if _, ok := entry.(agents.UnknownEntry); ok {
		return map[string]any{"type": "UnknownEntry"}
	}
	return map[string]any{"type": fmt.Sprintf("%T", entry)}
}

func normCallback(callback agents.OpenCallback) any {
	header := callback.Header()
	out := map[string]any{"kind": header.Kind, "title": header.Title}
	switch c := callback.(type) {
	case agents.OpenApproval:
		out["type"] = "OpenApproval"
		out["request"] = map[string]any{"tool": map[string]any{"id": c.Request.Tool.ID, "name": c.Request.Tool.Name,
			"kind": c.Request.Tool.Kind}, "title": c.Request.Title, "input": raw(c.Request.Input), "hook": c.Request.Hook}
	case agents.OpenClientToolCall:
		out["type"] = "OpenClientToolCall"
		encoded, _ := json.Marshal(c.Call.Arguments)
		out["call"] = map[string]any{"name": c.Call.Name, "arguments": raw(encoded)}
	case agents.OpenSignIn:
		out["type"] = "OpenSignIn"
	default:
		out["type"] = "UnknownOpenCallback"
	}
	return out
}

func normState(state agents.TurnState) any {
	record := state.Record()
	out := map[string]any{"text": record.Text}
	switch s := state.(type) {
	case agents.Completed:
		out["type"] = "Completed"
		out["output"] = raw(s.Output)
		if s.InvalidOutput != nil {
			out["invalid_output"] = map[string]any{"raw": raw(s.InvalidOutput.Raw), "error": s.InvalidOutput.Error}
		}
		out["stop_reason"] = s.StopReason
		calls := []any{}
		for _, call := range s.ToolCalls {
			calls = append(calls, map[string]any{"name": call.Name, "arguments": raw(call.Arguments)})
		}
		out["tool_calls"] = calls
	case agents.Failed:
		out["type"] = "Failed"
		out["error"] = map[string]any{"message": s.Error.Message, "code": s.Error.Code, "retryable": s.Error.Retryable}
	case agents.Interrupted:
		out["type"] = "Interrupted"
		out["cause"] = s.Cause
	case agents.Blocked:
		out["type"] = "Blocked"
		callbacks := []any{}
		for _, callback := range s.Callbacks {
			callbacks = append(callbacks, normCallback(callback))
		}
		out["callbacks"] = callbacks
	case agents.Running:
		out["type"] = "Running"
	default:
		out["type"] = "UnknownOutcome"
	}
	return out
}

func normEvent(event agents.Event) any {
	switch e := event.(type) {
	case agents.Notice:
		return map[string]any{"type": "Notice", "level": e.Level, "message": e.Message, "source": e.Source}
	case agents.EntryAdded:
		return map[string]any{"type": "EntryAdded", "entry": normEntry(e.Entry)}
	case agents.EntryCompleted:
		return map[string]any{"type": "EntryCompleted", "entry": normEntry(e.Entry)}
	case agents.TextDelta:
		return map[string]any{"type": "TextDelta", "text": e.Text}
	case agents.ToolCallArgumentsDelta:
		return map[string]any{"type": "ToolCallArgumentsDelta", "json": e.JSON}
	case agents.CallbackOpened:
		return map[string]any{"type": "CallbackOpened", "callback": normCallback(e.Callback)}
	case agents.CallbackResolved:
		return map[string]any{"type": "CallbackResolved"}
	case agents.TurnStarted:
		return map[string]any{"type": "TurnStarted"}
	case agents.TurnEnded:
		return map[string]any{"type": "TurnEnded", "state": normState(e.State)}
	case agents.TurnUpdated:
		return map[string]any{"type": "TurnUpdated", "status": e.Status}
	case agents.SessionUpdated:
		return map[string]any{"type": "SessionUpdated", "status": e.Status, "title": e.Title, "archived": e.Archived}
	}
	return map[string]any{"type": event.EventType()}
}

// RuntimeError is the error the Python driver's flaky tool raises: the SDK names a tool's error by its type.
type RuntimeError struct{ message string }

func (e *RuntimeError) Error() string { return e.message }

// The input types carry the names and titles Pydantic gives the Python functions' arguments (<Function>Args and
// the field name in title case), so that both SDKs send the same schemas.
type Answer struct {
	City  string `json:"city" jsonschema:"title=City"`
	Score int    `json:"score" jsonschema:"title=Score"`
}

type GetWeatherArgs struct {
	City string `json:"city" jsonschema:"title=City"`
}

type DirectWeatherArgs struct {
	City string `json:"city" jsonschema:"title=City"`
}

type ReadRepoFileArgs struct {
	Path string `json:"path" jsonschema:"title=Path"`
}

// Repository is the session input of the session_inputs scenario (Python class Repository).
type Repository struct {
	Name   string `json:"name"`
	Branch string `json:"branch"`
}

func (Repository) InputID() string { return "repository" }

func readRepoFile() agents.Tool {
	return must(agents.NewTool("read_repo_file", func(ctx context.Context, in ReadRepoFileArgs) (string, error) {
		repo, err := agents.SessionInputValue[Repository](ctx, "tool 'read_repo_file'")
		if err != nil {
			return "", err
		}
		return in.Path + " of " + repo.Name + "@" + repo.Branch, nil
	}, agents.ToolDescription("Read a file of the repository."), agents.ToolAccess(agents.ToolAccessDirect),
		agents.ToolDepends(agents.Depends[Repository]())))
}

func sessionInputs(ctx context.Context, t *trace) {
	agent := newAgent(agents.WithInstructions("Be brief."), agents.WithTools(readRepoFile()))
	openaws := Repository{Name: "openaws", Branch: "main"}
	temperature := 0.5
	// Each refusal comes before the Session exists.
	for _, opts := range [][]agents.RunOption{
		nil,
		{agents.WithSessionInputs(map[string]agents.SessionInput{"repo": openaws})},
		{agents.WithSessionInputs(map[string]agents.SessionInput{"repository": openaws}),
			agents.WithSessionAgent(agents.SessionAgentCustomization{
				SessionAgentSettingsPatch: agents.SessionAgentSettingsPatch{Temperature: &temperature}})},
	} {
		if _, err := agent.StartSession(ctx, opts...); err != nil {
			t.error(err)
		}
	}
	low := agents.ReasoningEffort("low")
	session, err := agent.StartSession(ctx, agents.WithSessionInputs(map[string]agents.SessionInput{"repository": openaws}),
		agents.WithSessionAgent(agents.SessionAgentCustomization{AdditionalInstructions: "Answer in French.",
			SessionAgentSettingsPatch: agents.SessionAgentSettingsPatch{ReasoningEffort: &low}}))
	if err != nil {
		t.error(err)
		return
	}
	state, _, err := session.Run(ctx, agents.UserText("What is in the README?"), agents.OnEvent(t.onEvent))
	t.result(state, err)
}

type FlakyArgs struct {
	City string `json:"city" jsonschema:"title=City"`
}

type UnavailableArgs struct {
	City string `json:"city" jsonschema:"title=City"`
}

type SlowArgs struct {
	City string `json:"city" jsonschema:"title=City"`
}

type LookupArgs struct {
	Query string `json:"query" jsonschema:"title=Query"`
}

type ListIssuesArgs struct {
	Repo  string `json:"repo" jsonschema:"title=Repo"`
	State string `json:"state,omitempty" jsonschema:"title=State"`
}

type CreateIssueArgs struct {
	Body  string `json:"body" jsonschema:"title=Body"`
	Repo  string `json:"repo" jsonschema:"title=Repo"`
	Title string `json:"title" jsonschema:"title=Title"`
}

type SendEmailArgs struct {
	Body    string `json:"body" jsonschema:"title=Body"`
	Subject string `json:"subject" jsonschema:"title=Subject"`
	To      string `json:"to" jsonschema:"title=To"`
}

type ReportArgs struct {
	Period string `json:"period" jsonschema:"title=Period"`
}

// searchTool is a programmatic tool of the search scenarios, in namespace.
func searchTool[In any](name, namespace, description string) agents.Tool {
	return must(agents.NewTool(name, func(ctx context.Context, in In) (string, error) { return "ok", nil },
		agents.ToolDescription(description), agents.ToolNamespace(namespace)))
}

// reports are the search_many scenario's 23 tools, which best_match cannot all return.
func reports() []agents.Tool {
	var tools []agents.Tool
	for i := range 23 {
		namespace := "sales"
		if i >= 12 {
			namespace = "finance"
		}
		tools = append(tools, searchTool[ReportArgs](fmt.Sprintf("report_%02d", i), namespace,
			"Build a report of the sales numbers."+strings.Repeat(" Sales sales.", i%3)))
	}
	return tools
}

func must[T any](value T, err error) T {
	if err != nil {
		panic(err)
	}
	return value
}

func weather(access agents.ToolModelAccess) agents.Tool {
	if access != "" {
		return must(agents.NewTool("get_weather", func(ctx context.Context, in DirectWeatherArgs) (string, error) {
			return "Sunny in " + in.City, nil
		}, agents.ToolDescription("Get the weather of a city."), agents.ToolAccess(access)))
	}
	return must(agents.NewTool("get_weather", func(ctx context.Context, in GetWeatherArgs) (string, error) {
		return "Sunny in " + in.City, nil
	}, agents.ToolDescription("Get the weather of a city.")))
}

func flaky() agents.Tool {
	return must(agents.NewTool("flaky", func(ctx context.Context, in FlakyArgs) (string, error) {
		return "", &RuntimeError{message: "boom"}
	}, agents.ToolDescription("Fails."), agents.ToolAccess(agents.ToolAccessDirect)))
}

func unavailable() agents.Tool {
	return must(agents.NewTool("unavailable", func(ctx context.Context, in UnavailableArgs) (string, error) {
		return "", agents.NewToolError("unavailable")
	}, agents.ToolDescription("Fails the same way."), agents.ToolAccess(agents.ToolAccessDirect)))
}

func newAgent(opts ...agents.Option) *agents.Agent { return must(agents.New(model, opts...)) }

func run(ctx context.Context, t *trace, agent *agents.Agent, content string, opts ...agents.RunOption) {
	state, err := agent.Run(ctx, agents.UserText(content), append(opts, agents.OnEvent(t.onEvent))...)
	t.result(state, err)
}

func runSession(ctx context.Context, t *trace, agent *agents.Agent, contents ...string) {
	session, err := agent.StartSession(ctx)
	if err != nil {
		t.error(err)
		return
	}
	for _, content := range contents {
		state, busy, err := session.Run(ctx, agents.UserText(content), agents.OnEvent(t.onEvent))
		if busy != nil {
			t.Results = append(t.Results, map[string]any{"type": "Busy"})
			continue
		}
		t.result(state, err)
	}
}

func whileSlow(ctx context.Context, t *trace, action string) {
	started := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	slow := must(agents.NewTool("slow", func(ctx context.Context, in SlowArgs) (string, error) {
		once.Do(func() { close(started) })
		select {
		case <-release:
		case <-time.After(10 * time.Second):
		}
		return "Done in " + in.City, nil
	}, agents.ToolDescription("Waits for a signal."), agents.ToolAccess(agents.ToolAccessDirect)))
	session, err := newAgent(agents.WithTools(slow)).StartSession(ctx)
	if err != nil {
		t.error(err)
		return
	}
	turn, busy, err := session.StartTurn(ctx, agents.UserText("Wait in Paris"))
	if err != nil || busy != nil {
		t.error(fmt.Errorf("start turn: %v %v", err, busy))
		return
	}
	<-started
	var conflict *agents.TurnConflict
	if action == "steer" {
		conflict, err = turn.Steer(ctx, agents.UserText("Also check Rome."))
	} else {
		conflict, err = turn.Interrupt(ctx)
	}
	if err != nil {
		t.error(err)
	}
	outcome := "Turn"
	if conflict != nil {
		outcome = "TurnConflict"
	}
	t.Results = append(t.Results, map[string]any{"type": "Command", "outcome": outcome})
	close(release)
	t.result(turn.Result(ctx, agents.OnEvent(t.onEvent)))
}

var scenarios = map[string]func(ctx context.Context, t *trace){
	"plain_reply": func(ctx context.Context, t *trace) {
		run(ctx, t, newAgent(agents.WithInstructions("Be brief.")), "hi")
	},
	"keyed_instructions": func(ctx context.Context, t *trace) {
		run(ctx, t, newAgent(agents.WithInstructions("Be brief."), agents.WithKeyedInstruction("style", "Use French."),
			agents.WithKeyedInstruction("tone", "Be warm.")), "hi")
	},
	"run_typescript_tool": func(ctx context.Context, t *trace) {
		run(ctx, t, newAgent(agents.WithTools(weather(""))), "Weather in Paris?")
	},
	"search_best_match": func(ctx context.Context, t *trace) {
		run(ctx, t, newAgent(agents.WithTools(weather(""))), "Weather tools?")
	},
	"search_connectors": func(ctx context.Context, t *trace) {
		run(ctx, t, newAgent(agents.WithTools(
			searchTool[ListIssuesArgs]("list_issues", "github", "List the issues of a repository, filtered by state."),
			searchTool[CreateIssueArgs]("create_issue", "github", "Create an issue in a repository."),
			searchTool[SendEmailArgs]("send_email", "gmail", "Send an email message to a recipient."),
			weather(""))), "Which tools?")
	},
	"search_invalid": func(ctx context.Context, t *trace) {
		run(ctx, t, newAgent(agents.WithTools(
			searchTool[ListIssuesArgs]("list_issues", "github", "List the issues of a repository, filtered by state."))),
			"Which tools?")
	},
	"search_mixed": func(ctx context.Context, t *trace) {
		run(ctx, t, newAgent(agents.WithTools(weather(agents.ToolAccessDirect),
			searchTool[ListIssuesArgs]("list_issues", "github", "List the issues of a repository, filtered by state."))),
			"Weather in Paris?")
	},
	"search_many": func(ctx context.Context, t *trace) {
		run(ctx, t, newAgent(agents.WithTools(reports()...)), "Sales reports?")
	},
	"direct_tool": func(ctx context.Context, t *trace) {
		run(ctx, t, newAgent(agents.WithTools(weather(agents.ToolAccessDirect))), "Weather in Paris?")
	},
	"structured_output_valid": func(ctx context.Context, t *trace) {
		run(ctx, t, newAgent(agents.WithOutputType[Answer]()), "Rate Paris")
	},
	"structured_output_invalid": func(ctx context.Context, t *trace) {
		run(ctx, t, newAgent(agents.WithOutputType[Answer]()), "Rate Paris")
	},
	"tool_error_hide": func(ctx context.Context, t *trace) {
		run(ctx, t, newAgent(agents.WithTools(flaky())), "Go")
	},
	"tool_error_show": func(ctx context.Context, t *trace) {
		run(ctx, t, newAgent(agents.WithTools(flaky()), agents.WithToolErrors(agents.ToolErrorsShow)), "Go")
	},
	"tool_error_raise": func(ctx context.Context, t *trace) {
		run(ctx, t, newAgent(agents.WithTools(flaky()), agents.WithToolErrors(agents.ToolErrorsRaise)), "Go")
	},
	"permission_ask_deny": func(ctx context.Context, t *trace) {
		reason := "not now"
		deny := func(ctx context.Context, cc *agents.ApprovalCallbackContext, request agents.ApprovalRequest) (agents.ApprovalResponse, error) {
			return agents.DenyApproval{Reason: &reason}, nil
		}
		run(ctx, t, newAgent(agents.WithTools(weather(agents.ToolAccessDirect)),
			agents.WithPermissionMode(agents.PermissionModeAsk)), "Weather?", agents.OnApproval(deny))
	},
	"permission_ask_blocked": func(ctx context.Context, t *trace) {
		run(ctx, t, newAgent(agents.WithTools(weather(agents.ToolAccessDirect)),
			agents.WithPermissionMode(agents.PermissionModeAsk)), "Weather?")
	},
	"permission_ask_program": func(ctx context.Context, t *trace) {
		allow := func(ctx context.Context, cc *agents.ApprovalCallbackContext, request agents.ApprovalRequest) (agents.ApprovalResponse, error) {
			return agents.AllowApproval{}, nil
		}
		run(ctx, t, newAgent(agents.WithTools(weather("")), agents.WithPermissionMode(agents.PermissionModeAsk)),
			"Weather?", agents.OnApproval(allow))
	},
	"program_ask_deny": func(ctx context.Context, t *trace) {
		reason := "not now"
		deny := func(ctx context.Context, cc *agents.ApprovalCallbackContext, request agents.ApprovalRequest) (agents.ApprovalResponse, error) {
			return agents.DenyApproval{Reason: &reason}, nil
		}
		run(ctx, t, newAgent(agents.WithTools(weather("")), agents.WithPermissionMode(agents.PermissionModeAsk)),
			"Weather?", agents.OnApproval(deny))
	},
	"program_hook_skip": func(ctx context.Context, t *trace) {
		hook := &agents.Hook{Name: "SkipMars", PreToolCall: func(ctx context.Context, hc *agents.HookCallbackContext,
			call agents.PreToolCall) (agents.HookResult, error) {
			if call.Arguments["city"] == "Mars" {
				return agents.Skip("No weather on Mars."), nil
			}
			return nil, nil
		}}
		run(ctx, t, newAgent(agents.WithTools(weather("")), agents.WithHooks(hook)), "Weather")
	},
	"permission_deny": func(ctx context.Context, t *trace) {
		run(ctx, t, newAgent(agents.WithTools(weather(agents.ToolAccessDirect)),
			agents.WithPermissionMode(agents.PermissionModeDeny)), "Weather?")
	},
	"permission_policy": func(ctx context.Context, t *trace) {
		policy := agents.PermissionPolicy{Default: agents.PermissionAllow, Rules: []agents.PermissionRule{{
			Tools: []string{"client.get_weather"}, Decision: agents.PermissionAllow,
			Denylist: []string{`*"city":"Mars"*`}}}}
		run(ctx, t, newAgent(agents.WithTools(weather(agents.ToolAccessDirect)), agents.WithPermissionPolicy(policy)),
			"Weather?")
	},
	"hook_pre_tool_skip": func(ctx context.Context, t *trace) {
		hook := &agents.Hook{Name: "SkipMars", PreToolCall: func(ctx context.Context, hc *agents.HookCallbackContext,
			call agents.PreToolCall) (agents.HookResult, error) {
			if call.Arguments["city"] == "Mars" {
				return agents.Skip("No weather on Mars."), nil
			}
			return nil, nil
		}}
		run(ctx, t, newAgent(agents.WithTools(weather(agents.ToolAccessDirect)), agents.WithHooks(hook)), "Weather")
	},
	"hook_post_llm_retry_reject": func(ctx context.Context, t *trace) {
		calls := 0
		hook := &agents.Hook{Name: "RetryThenReject", PostLlmCall: func(ctx context.Context,
			hc *agents.HookCallbackContext, reply agents.PostLlmCall) (agents.HookResult, error) {
			calls++
			if calls == 1 {
				return agents.Retry("Say it in French."), nil
			}
			return agents.Reject("Still wrong."), nil
		}}
		run(ctx, t, newAgent(agents.WithHooks(hook)), "Greet")
	},
	"client_tool": func(ctx context.Context, t *trace) {
		lookup := must(agents.NewClientTool[LookupArgs, string]("lookup", agents.ToolDescription("Look it up."),
			agents.ToolAccess(agents.ToolAccessDirect)))
		answers := must(agents.NewClientToolAnswers(nil, lookup.Answer(
			func(ctx context.Context, tc *agents.ToolCallbackContext, in LookupArgs) (string, error) {
				return in.Query + "!", nil
			})))
		run(ctx, t, newAgent(agents.WithTools(lookup)), "Find go", agents.OnClientTool(answers))
	},
	"max_iterations": func(ctx context.Context, t *trace) {
		run(ctx, t, newAgent(agents.WithTools(weather(agents.ToolAccessDirect)), agents.WithMaxIterations(2)), "Loop")
	},
	"max_identical_tool_failures": func(ctx context.Context, t *trace) {
		run(ctx, t, newAgent(agents.WithTools(unavailable()), agents.WithMaxIdenticalToolFailures(2)), "Go")
	},
	"session_inputs": sessionInputs,
	"multi_turn": func(ctx context.Context, t *trace) {
		runSession(ctx, t, newAgent(agents.WithInstructions("Be brief.")), "My name is Theo.", "What is my name?")
	},
	"steer":     func(ctx context.Context, t *trace) { whileSlow(ctx, t, "steer") },
	"interrupt": func(ctx context.Context, t *trace) { whileSlow(ctx, t, "interrupt") },
	"subagent_spawn": func(ctx context.Context, t *trace) {
		researcher := must(agents.NewSubagent("researcher", "Finds facts.", "Research the question.",
			agents.SubagentOptions{}))
		run(ctx, t, newAgent(agents.WithSubagents(researcher)), "Find X")
	},
	"subagent_search": func(ctx context.Context, t *trace) {
		researcher := must(agents.NewSubagent("researcher", "Finds facts.", "Research the question.",
			agents.SubagentOptions{}))
		run(ctx, t, newAgent(agents.WithSubagents(researcher)), "Which agent tools?")
	},
	"subagent_errors": func(ctx context.Context, t *trace) {
		researcher := must(agents.NewSubagent("researcher", "Finds facts.", "Research the question.",
			agents.SubagentOptions{}))
		run(ctx, t, newAgent(agents.WithSubagents(researcher)), "Break the agent tools")
	},
	"subagent_depth": func(ctx context.Context, t *trace) {
		researcher := must(agents.NewSubagent("researcher", "Finds facts.", "Research the question.",
			agents.SubagentOptions{}))
		run(ctx, t, newAgent(agents.WithSubagents(researcher), agents.WithSubagentPolicy(agents.SubagentPolicy{MaxDepth: 1})),
			"Message your siblings")
	},
	"subagent_messaging": func(ctx context.Context, t *trace) {
		researcher := must(agents.NewSubagent("researcher", "Finds facts.", "Research the question.",
			agents.SubagentOptions{}))
		run(ctx, t, newAgent(agents.WithSubagents(researcher)), "Coordinate your children")
	},
	"subagent_fork": func(ctx context.Context, t *trace) {
		researcher := must(agents.NewSubagent("researcher", "Finds facts.", "Research the question.",
			agents.SubagentOptions{}))
		runSession(ctx, t, newAgent(agents.WithInstructions("Root instructions."), agents.WithSubagents(researcher)),
			"Turn one.", "Turn two.")
	},
	"output_limit": func(ctx context.Context, t *trace) {
		run(ctx, t, newAgent(), "Write a lot")
	},
	"compaction": func(ctx context.Context, t *trace) {
		runSession(ctx, t, newAgent(agents.WithAutoCompactThreshold(50000)), "First question.", "Second question.")
	},
}

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: parity SCENARIO")
		os.Exit(2)
	}
	scenario, ok := scenarios[os.Args[1]]
	if !ok {
		fmt.Fprintf(os.Stderr, "unknown scenario %q\n", os.Args[1])
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	t := &trace{Events: []any{}, Results: []any{}, Errors: []string{}}
	scenario(ctx, t)
	agents.DefaultLocalRuntime().Close()
	if err := json.NewEncoder(os.Stdout).Encode(t); err != nil {
		panic(err)
	}
}
