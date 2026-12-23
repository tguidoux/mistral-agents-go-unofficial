package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/evanw/esbuild/pkg/api"
)

// programBudgetCode is the error code of a program whose time budget ran out.
const programBudgetCode = "ProgramBudgetExceeded"

// programAttempt is a call of a program and its outcome, counted towards max_identical_tool_failures once the
// program ends.
type programAttempt struct {
	pending *pendingCall
	outcome ToolOutcome
}

// programAttempts collects the calls of a program; its goroutines add to it concurrently.
type programAttempts struct {
	mu       sync.Mutex
	attempts []programAttempt
	// failing is the first outcome of a tool call that ends the turn (tool_errors "raise").
	failing *ToolOutcome
}

func (a *programAttempts) add(pending *pendingCall, outcome ToolOutcome) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.attempts = append(a.attempts, programAttempt{pending, outcome})
	if outcome.FailTurn && a.failing == nil {
		failed := outcome
		a.failing = &failed
	}
}

// runTypescript runs the program of a run_typescript call, round after round, and returns what the model reads:
// the value main() returned, or "run_typescript failed: <error>" with the calls the program made, then its
// console output.
func (l *loop) runTypescript(ctx context.Context, call ToolInvocation) ToolOutcome {
	var input struct {
		Code string `json:"code"`
	}
	if err := json.Unmarshal(call.Arguments, &input); err != nil {
		return ErrorOutcome(CodeInvalidToolCall, msgSchemaMismatch+err.Error())
	}
	if strings.TrimSpace(input.Code) == "" {
		return ErrorOutcome(CodeInvalidToolCall, "code must hold the TypeScript program to run")
	}
	javascript, err := transpileProgram(input.Code)
	if err != nil {
		return programFailure(errorResult(nil, "SyntaxError", err.Error()))
	}
	budget := l.config.ProgramTimeout
	if budget <= 0 {
		budget = l.runtime.programTimeout
	}
	if budget <= 0 {
		budget = DefaultProgramTimeout
	}
	scheduler := l.newProgramScheduler(call, input.Code, javascript, budget)
	out, err := scheduler.run(ctx)
	if err != nil {
		return ErrorOutcome(CodeToolCallCancelled, "The turn ended before the program finished.")
	}
	// tool_errors "raise": a tool the program called raised, so the turn ends as a direct call's would, whatever
	// the program did with the ToolError it was rejected with (Python: "the caller ends the turn instead").
	if failed := scheduler.attempts.failing; failed != nil {
		return *failed
	}
	if out.Result == nil || out.Result.Type != "success" {
		// A failed program counts as one failure of run_typescript, which the loop counts.
		return programFailure(out)
	}
	innerKey, stopped := scheduler.countAttempts()
	if stopped {
		return ToolOutcome{Content: TextContent(msgRepeatedFailure), StopReason: StopRepeatedToolFailure}
	}
	outcome := programSuccess(out)
	outcome.InnerFailureKey = innerKey
	return outcome
}

// countAttempts counts the failed calls of a program that succeeded towards max_identical_tool_failures, in order.
// It returns the failure key of the last one, and whether one reached the limit.
func (s *programScheduler) countAttempts() (string, bool) {
	s.attempts.mu.Lock()
	attempts := append([]programAttempt(nil), s.attempts.attempts...)
	s.attempts.mu.Unlock()
	s.loop.lock()
	defer s.loop.unlock()
	innerKey := ""
	for _, attempt := range attempts {
		if !attempt.outcome.IsError {
			continue
		}
		if s.loop.countFailure(attempt.pending, attempt.outcome) {
			return "", true
		}
		innerKey = s.loop.turn.failureKey
	}
	return innerKey, false
}

// programSuccess is what the model reads of a program whose main() returned: the value as JSON, then stdout and
// stderr.
func programSuccess(out programOutput) ToolOutcome {
	value := out.Result.Value
	if len(value) == 0 {
		value = json.RawMessage("null")
	}
	outcome := ToolOutcome{Content: joinedText(append([]string{string(value)}, programLogs(out)...))}
	if string(value) != "null" {
		outcome.StructuredContent = value
	}
	return outcome
}

// programFailure is what the model reads of a program that failed: the error, the calls it made, then stdout and
// stderr. The error's code is a ToolError's code, or the error's name.
func programFailure(out programOutput) ToolOutcome {
	raw := json.RawMessage("null")
	if out.Result != nil && len(out.Result.Error) > 0 {
		raw = out.Result.Error
	}
	parts := []string{"run_typescript failed: " + string(raw)}
	if summary := callsSummary(out); summary != "" {
		parts = append(parts, summary)
	}
	parts = append(parts, programLogs(out)...)
	code, message, details := programErrorFields(raw)
	return ToolOutcome{Content: joinedText(parts), IsError: true,
		Error: &ProtocolError{Code: code, Message: message, Details: details}}
}

// programErrorFields are the code, message and details of a serialized program error.
func programErrorFields(raw json.RawMessage) (string, string, json.RawMessage) {
	var fields struct {
		Name    *string         `json:"name"`
		Message *string         `json:"message"`
		Code    *string         `json:"code"`
		Details json.RawMessage `json:"details"`
	}
	if json.Unmarshal(raw, &fields) != nil || fields.Name == nil || fields.Message == nil {
		return "ExecutionError", string(raw), nil
	}
	code := *fields.Name
	if code == "ToolError" && fields.Code != nil {
		code = *fields.Code
	}
	if string(fields.Details) == "null" {
		fields.Details = nil
	}
	return code, *fields.Message, fields.Details
}

// programLogs are the stdout and stderr parts of a program's output.
func programLogs(out programOutput) []string {
	stdout, stderr := out.Stdout, out.Stderr
	if out.Logs != nil {
		stdout, stderr = out.Logs.Stdout, out.Logs.Stderr
	}
	var parts []string
	if stdout != nil {
		parts = append(parts, "stdout:\n"+*stdout)
	}
	if stderr != nil {
		parts = append(parts, "stderr:\n"+*stderr)
	}
	return parts
}

// joinedText is the parts of a program's result as the model reads them: the harness gives a tool message whose
// content is all text as one string, its parts joined with "\n".
func joinedText(parts []string) Content {
	return TextContent(strings.Join(parts, "\n"))
}

// summaryGroup is one line of a failed program's call summary: a run of console.log lines, or of calls to the
// same function that ended the same way.
type summaryGroup struct {
	name     string
	status   string
	from, to int
}

// callsSummary lists, in order, the console.log lines and the tool calls of a failed program, so the model does
// not repeat the calls that already ran.
func callsSummary(out programOutput) string {
	operations, positions := out.ToolState, out.LogPositions
	if out.Logs != nil {
		positions = out.Logs.LogPositions
	}
	external := 0
	for _, op := range operations {
		if op.Kind != "internal" {
			external++
		}
	}
	if external == 0 {
		return ""
	}
	var groups []summaryGroup
	add := func(name, status string, number int) {
		if n := len(groups); n > 0 && groups[n-1].name == name && groups[n-1].status == status &&
			groups[n-1].to == number-1 {
			groups[n-1].to = number
			return
		}
		groups = append(groups, summaryGroup{name: name, status: status, from: number, to: number})
	}
	logs, calls := 0, 0
	addLogsBefore := func(index int) {
		for logs < len(positions) && positions[logs] <= index {
			logs++
			add("console.log", "", logs)
		}
	}
	done := false
	for i, op := range operations {
		addLogsBefore(i)
		if op.Kind == "internal" {
			continue
		}
		calls++
		status := callStatus(op)
		done = done || status == "done"
		add(programDisplayName(op.Function.Name), status, calls)
	}
	addLogsBefore(len(operations))
	lines := []string{"Calls, in order:"}
	for _, group := range groups {
		line := fmt.Sprintf("%s %d", group.name, group.from)
		if group.to > group.from {
			line = fmt.Sprintf("%s %d-%d", group.name, group.from, group.to)
		}
		if group.status != "" {
			line += ": " + group.status
		}
		lines = append(lines, line)
	}
	if done {
		lines = append(lines, "Do not repeat done calls; continue with the rest.")
	}
	return strings.Join(lines, "\n")
}

// transpileProgram turns TypeScript into the JavaScript goja runs.
func transpileProgram(code string) (string, error) {
	result := api.Transform(code, api.TransformOptions{
		Loader: api.LoaderTS,
		Target: api.ES2022,
		Format: api.FormatDefault,
	})
	if len(result.Errors) > 0 {
		var messages []string
		for _, e := range result.Errors {
			message := e.Text
			if e.Location != nil {
				message += fmt.Sprintf("\n    at file:///run_typescript.ts:%d:%d", e.Location.Line, e.Location.Column+1)
			}
			messages = append(messages, message)
		}
		return "", errors.New("SyntaxError: " + strings.Join(messages, "; "))
	}
	return string(result.Code), nil
}
