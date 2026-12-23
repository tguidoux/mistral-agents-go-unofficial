// Package testing tests an agent without a real model: a ScriptedModel answers each model call in order (Python
// mistralai.agents.testing).
//
// Pass the model to (*agents.Agent).Override in a test:
//
//	model := testing.NewScriptedModel(
//		testing.Call("get_weather", map[string]any{"city": "Paris"}),
//		testing.Reply("Sunny."),
//	)
//	overridden, _ := agent.Override(model)
//	state, err := overridden.Run(ctx, agents.UserText("Weather in Paris?"))
//	// state.(agents.Completed).ToolCalls[0].Arguments is {"city":"Paris"}; its Text is "Sunny."
//	err = model.AssertConsumed()
package testing

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/tguidoux/mistralai-agents-go/internal/agentsinternal"
	"github.com/tguidoux/mistralai-agents-go/internal/harness"
)

func init() {
	agentsinternal.ScriptedProvider = func(model any) harness.CompletionProvider {
		return scriptedProvider{model.(*ScriptedModel)}
	}
}

// scriptedProvider is the completion provider the runtime calls for a ScriptedModel.
type scriptedProvider struct{ model *ScriptedModel }

func (p scriptedProvider) Complete(ctx context.Context, request *harness.CompletionRequest) iter.Seq2[harness.StreamItem, error] {
	return p.model.complete(ctx, request)
}

// Usage is the token usage a scripted model call reports (Python's usage of a completion).
type Usage struct {
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	ReasoningTokens  int64
}

func (u *Usage) harness() *harness.Usage {
	if u == nil {
		return &harness.Usage{}
	}
	return &harness.Usage{InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
		CacheReadTokens: u.CacheReadTokens, CacheWriteTokens: u.CacheWriteTokens, ReasoningTokens: u.ReasoningTokens}
}

// Step is one scripted model call: a ToolCallStep, a ReplyStep or an ErrorStep.
type Step interface{ step() }

// ToolCallStep is one model call that asks to run a tool.
type ToolCallStep struct {
	Name      string
	Arguments map[string]any
}

// ReplyStep is one model call that answers with text.
type ReplyStep struct {
	Text string
	// Usage is the token usage the call reports; nil reports none, as a provider that sends no usage does.
	Usage *Usage
}

// ErrorStep is one model call that fails as a provider error. Go only: Python scripts no failure.
type ErrorStep struct {
	Message   string
	Retryable bool
}

func (ToolCallStep) step() {}
func (ReplyStep) step()    {}
func (ErrorStep) step()    {}

// runTypescript is the tool name of a run_typescript step.
const runTypescript = "run_typescript"

// Call scripts a model call that asks for the tool name, the name the model sees, with arguments. The model must be
// able to call name directly: a tool with the default model access is called from run_typescript, so script it
// with RunTypescript.
func Call(name string, arguments map[string]any) ToolCallStep {
	if arguments == nil {
		arguments = map[string]any{}
	}
	return ToolCallStep{Name: name, Arguments: arguments}
}

// RunTypescript scripts a model call that runs code in run_typescript. The program calls a tool as
// tools.<namespace>.<name>(...), as a real model would.
func RunTypescript(code string) ToolCallStep {
	return ToolCallStep{Name: runTypescript, Arguments: map[string]any{"code": code}}
}

// Reply scripts a model call that answers with text.
func Reply(text string) ReplyStep { return ReplyStep{Text: text} }

// ReplyWithUsage scripts a model call that answers with text and reports a token usage, for a test that reads
// what the runtime measured.
func ReplyWithUsage(text string, usage Usage) ReplyStep {
	return ReplyStep{Text: text, Usage: &usage}
}

// Fail scripts a model call that fails with message; the loop does not retry it.
func Fail(message string) ErrorStep { return ErrorStep{Message: message} }

// ScriptedModel answers each model call with the next step of the script, in order. A model call past the last step
// fails with an error that gives the script's length, and a tool call step fails its model call when that call does
// not offer the tool. It is safe for concurrent use: subagents play the same script.
type ScriptedModel struct {
	mu       sync.Mutex
	steps    []Step
	used     int
	requests []*harness.CompletionRequest
}

// NewScriptedModel returns a model that plays steps.
func NewScriptedModel(steps ...Step) *ScriptedModel {
	return &ScriptedModel{steps: slices.Clone(steps)}
}

// complete streams the next step of the script.
func (m *ScriptedModel) complete(_ context.Context, request *harness.CompletionRequest) iter.Seq2[harness.StreamItem, error] {
	return func(yield func(harness.StreamItem, error) bool) {
		m.mu.Lock()
		index := m.used
		if index >= len(m.steps) {
			m.mu.Unlock()
			yield(nil, &harness.CompletionError{Kind: harness.FailureProvider, Message: fmt.Sprintf(
				"ScriptedModel has no step for model call %d; the script has %d step(s)", index+1, len(m.steps))})
			return
		}
		step := m.steps[index]
		if call, ok := step.(ToolCallStep); ok {
			if err := requireOffered(call, index, request); err != nil {
				m.mu.Unlock()
				yield(nil, err)
				return
			}
		}
		m.used++
		m.requests = append(m.requests, request)
		m.mu.Unlock()
		switch s := step.(type) {
		case ToolCallStep:
			// A tool call ID must be unique in the session, so it comes from the model call, not the step.
			callID := "call_" + request.ActionID
			arguments, _ := json.Marshal(s.Arguments)
			if !yield(harness.ToolCallStarted{CallID: callID, Name: s.Name}, nil) {
				return
			}
			if !yield(harness.ToolCallArguments{CallID: callID, JSON: string(arguments)}, nil) {
				return
			}
			yield(harness.Finished{FinishReason: harness.FinishToolCall, Usage: &harness.Usage{}}, nil)
		case ReplyStep:
			if !yield(harness.ContentDelta{Content: harness.TextContent(s.Text)}, nil) {
				return
			}
			yield(harness.Finished{FinishReason: harness.FinishStop, Usage: s.Usage.harness()}, nil)
		case ErrorStep:
			yield(nil, &harness.CompletionError{Kind: harness.FailureProvider, Message: s.Message, Retryable: s.Retryable})
		}
	}
}

// Used is how many steps the model played.
func (m *ScriptedModel) Used() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.used
}

// ToolNames are the names of the tools the n-th model call (from 0) offered.
func (m *ScriptedModel) ToolNames(n int) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n < 0 || n >= len(m.requests) {
		return nil
	}
	var names []string
	for _, tool := range m.requests[n].Tools {
		names = append(names, tool.Name)
	}
	return names
}

// Transcript is each message the n-th model call (from 0) read, as "<role>: <text>", a tool call as
// "[call <name> <arguments>]".
func (m *ScriptedModel) Transcript(n int) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if n < 0 || n >= len(m.requests) {
		return nil
	}
	var lines []string
	for _, message := range m.requests[n].Messages {
		text := message.Content.Rendered()
		for _, call := range message.ToolCalls {
			text += fmt.Sprintf("[call %s %s]", call.Name, call.Arguments)
		}
		lines = append(lines, message.Role+": "+text)
	}
	return lines
}

// AssertConsumed returns an error if a step of the script was never used.
func (m *ScriptedModel) AssertConsumed() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if left := len(m.steps) - m.used; left > 0 {
		return fmt.Errorf("ScriptedModel used %d of %d step(s); %d were never used", m.used, len(m.steps), left)
	}
	return nil
}

// requireOffered fails the model call when the model cannot call the step's tool directly.
func requireOffered(step ToolCallStep, index int, request *harness.CompletionRequest) error {
	var offered []string
	for _, tool := range request.Tools {
		offered = append(offered, tool.Name)
	}
	sort.Strings(offered)
	if slices.Contains(offered, step.Name) {
		return nil
	}
	list := strings.Join(offered, ", ")
	if list == "" {
		list = "no tool"
	}
	message := fmt.Sprintf("ScriptedModel step %d calls '%s', which the model cannot call directly; its tool list "+
		"has %s.", index+1, step.Name, list)
	namespace, name, namespaced := strings.Cut(step.Name, ".")
	if !namespaced {
		namespace, name = "", step.Name
	}
	if namespaced && slices.Contains(offered, name) {
		message += fmt.Sprintf(" Script the step with the name in that list:\n%s", callLine(name, step.Arguments))
	} else if slices.Contains(offered, runTypescript) {
		arguments, _ := json.Marshal(step.Arguments)
		// A program defines main(): the sandbox calls it, as the run_typescript description tells the model.
		code := fmt.Sprintf("async function main() {\n  return await tools.%s.%s(%s);\n}", namespaceOrClient(namespace),
			name, arguments)
		message += fmt.Sprintf(" If '%s' is a tool with the default model_access, the model calls it from "+
			"run_typescript; script the step as:\nagents.testing.run_typescript(%s)", step.Name, pyRepr(code))
		if !namespaced {
			message += "\nIf the tool has a namespace, write it in place of client."
		}
	}
	return &harness.CompletionError{Kind: harness.FailureProvider, Message: message}
}

// namespaceOrClient is the group a tool with no namespace lives in.
func namespaceOrClient(namespace string) string {
	if namespace == "" {
		return "client"
	}
	return namespace
}

// callLine is the testing.Call(...) line that scripts the tool name with arguments (Python _call_line).
func callLine(name string, arguments map[string]any) string {
	encoded, _ := json.Marshal(arguments)
	return fmt.Sprintf("testing.Call(%q, json.RawMessage(%s))", name, pyRepr(string(encoded)))
}

// pyRepr is the Python repr of a string, for messages that quote one.
func pyRepr(value string) string {
	return "'" + strings.ReplaceAll(strings.ReplaceAll(value, "\\", "\\\\"), "'", "\\'") + "'"
}
