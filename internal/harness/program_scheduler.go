package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"strconv"
	"sync"
	"time"
)

// A program runs in rounds (the harness's replayable workflow): each round runs it from the start in a fresh VM,
// replaying the results of the tool calls earlier rounds recorded. A round that reaches new tool calls ends with
// them pending; the scheduler runs that batch (approvals, hooks and client tool callbacks included), then starts the
// next round once every call of the batch has settled. Time, randomness and promise selection are recorded as steps,
// so every round sees the same values.

// programClock measures a program's time budget. The budget is paused while one of its calls waits for an approval
// or a hook (Python: "Time spent waiting for approvals and hooks does not count").
type programClock struct {
	mu      sync.Mutex
	now     func() time.Time
	started time.Time
	paused  time.Duration
	waiting int
	since   time.Time
	// changed receives a value when the clock pauses or resumes.
	changed chan struct{}
}

func newProgramClock(now func() time.Time) *programClock {
	return &programClock{now: now, started: now(), changed: make(chan struct{}, 1)}
}

// used is the time the program used of its budget.
func (c *programClock) used() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	used := c.now().Sub(c.started) - c.paused
	if c.waiting > 0 {
		used -= c.now().Sub(c.since)
	}
	return used
}

// isPaused reports whether a call of the program waits for an approval or a hook.
func (c *programClock) isPaused() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.waiting > 0
}

// pause stops the clock until the matching resume.
func (c *programClock) pause() {
	c.mu.Lock()
	c.waiting++
	if c.waiting == 1 {
		c.since = c.now()
	}
	c.mu.Unlock()
	c.signal()
}

func (c *programClock) resume() {
	c.mu.Lock()
	c.waiting--
	if c.waiting == 0 {
		c.paused += c.now().Sub(c.since)
	}
	c.mu.Unlock()
	c.signal()
}

func (c *programClock) signal() {
	select {
	case c.changed <- struct{}{}:
	default:
	}
}

// programCompletion is the outcome of one tool call of a program.
type programCompletion struct {
	id      string
	outcome ToolOutcome
}

// inflightCall is a call of the current batch.
type inflightCall struct {
	cancel context.CancelFunc
	done   bool
}

// programScheduler runs one run_typescript program.
type programScheduler struct {
	loop       *loop
	call       ToolInvocation
	code       string
	javascript string
	budget     time.Duration
	clock      *programClock
	bindings   []programBinding
	tools      map[string]*ToolSpec
	random     *rand.Rand
	attempts   programAttempts
}

func (l *loop) newProgramScheduler(call ToolInvocation, code, javascript string, budget time.Duration) *programScheduler {
	s := &programScheduler{loop: l, call: call, code: code, javascript: javascript, budget: budget,
		clock: newProgramClock(l.runtime.nowFunc), tools: map[string]*ToolSpec{},
		random: rand.New(rand.NewPCG(rand.Uint64(), rand.Uint64()))}
	for _, tool := range l.programmaticTools() {
		s.bindings = append(s.bindings, programBinding{Namespace: toolGroup(tool.ID), FunctionName: toolFunction(tool.ID),
			RuntimeName: tool.ID})
		s.tools[tool.ID] = tool
	}
	if l.config.ProgramSleep {
		s.bindings = append(s.bindings, programBinding{Namespace: "self", FunctionName: "sleep", RuntimeName: SleepID})
	}
	return s
}

// run runs the program's rounds until it ends. It returns the last round's code_result, or an error when ctx ended.
func (s *programScheduler) run(ctx context.Context) (programOutput, error) {
	var operations []programOperation
	expired := false
	for round := 0; ; round++ {
		var budgetError json.RawMessage
		if expired || s.clock.used() >= s.budget {
			expired = true
			budgetError = s.budgetError()
		}
		out, err := runProgramRound(ctx, programRound{previous: operations, bindings: s.bindings,
			executionID: fmt.Sprintf("typescript:%s:%d", s.call.ToolCallID, round), round: round, code: s.code,
			javascript: s.javascript, timeUnixMs: s.loop.runtime.nowFunc().UnixMilli(), seed: s.random.Uint32(),
			budgetError: budgetError})
		if err != nil {
			return programOutput{}, err
		}
		if out.Type != "partial_evaluation" || out.Partial == nil {
			return out, nil
		}
		operations = out.Partial.ToolState
		if expired || s.clock.used() >= s.budget {
			// The budget ran out: the program stops before its new calls, which never start.
			return s.stopAtBudget(out), nil
		}
		if err := s.runBatch(ctx, operations); err != nil {
			return programOutput{}, err
		}
		if s.clock.used() >= s.budget {
			expired = true
		}
	}
}

// stopAtBudget is the result of a program whose budget ran out before the new calls of its last round.
func (s *programScheduler) stopAtBudget(out programOutput) programOutput {
	budgetError := s.budgetError()
	var details struct {
		Message string          `json:"message"`
		Details json.RawMessage `json:"details"`
	}
	_ = json.Unmarshal(budgetError, &details)
	operations := out.Partial.ToolState
	for i, op := range operations {
		if op.Type == operationPending {
			operations[i] = rejectedOperation(op, programBudgetCode, details.Message, details.Details, nil)
		}
	}
	result := programOutput{Type: "code_result", ToolState: operations,
		Result: &programOutcome{Type: "error", Error: budgetError}}
	if out.Logs != nil {
		result.Stdout, result.Stderr, result.LogPositions = out.Logs.Stdout, out.Logs.Stderr, out.Logs.LogPositions
	}
	return result
}

// budgetError is the error that stops a program whose budget ran out.
func (s *programScheduler) budgetError() json.RawMessage {
	return json.RawMessage(mustJSON(struct {
		Name    string          `json:"name"`
		Message string          `json:"message"`
		Details json.RawMessage `json:"details"`
	}{programBudgetCode, "run_typescript used its " + pythonSeconds(s.budget) + " s time budget and stopped before " +
		"its next tool call.", s.budgetDetails()}))
}

// budgetDetails are the details of a ProgramBudgetExceeded error.
func (s *programScheduler) budgetDetails() json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"budget_ms":%d,"used_ms":%d}`, s.budget.Milliseconds(),
		s.clock.used().Milliseconds()))
}

// runBatch runs the pending calls of operations and records their outcomes in place. Each call runs for at most
// the program's whole budget (runWithinBudget).
func (s *programScheduler) runBatch(ctx context.Context, operations []programOperation) error {
	completions := make(chan programCompletion)
	finished := make(chan struct{})
	defer close(finished)
	inflight := map[string]*inflightCall{}
	// previous is closed once the call before in the batch opened its callback or got past it.
	previous := make(chan struct{})
	close(previous)
	for _, op := range operations {
		if op.Type != operationPending {
			continue
		}
		callCtx, cancel := context.WithCancel(ctx)
		inflight[op.ID] = &inflightCall{cancel: cancel}
		after, started := previous, make(chan struct{})
		previous = started
		var once sync.Once
		go func() {
			select {
			case <-after:
			case <-callCtx.Done():
			}
			outcome := s.execute(callCtx, ctx, op, func() { once.Do(func() { close(started) }) })
			select {
			case completions <- programCompletion{id: op.ID, outcome: outcome}:
			case <-finished:
			}
		}()
	}
	defer func() {
		for _, entry := range inflight {
			entry.cancel()
		}
	}()
	remaining := len(inflight)
	for remaining > 0 {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case completion := <-completions:
			entry := inflight[completion.id]
			if entry == nil || entry.done {
				continue
			}
			entry.done = true
			remaining--
			for i := range operations {
				if operations[i].ID == completion.id {
					operations[i] = settledOperation(operations[i], completion.outcome)
				}
			}
		}
	}
	return nil
}

// timedOut is the outcome of a call still running when the program's budget ran out.
func (s *programScheduler) timedOut(op programOperation) ToolOutcome {
	message := fmt.Sprintf("%s returned no result within the program's time budget of %d ms and was cancelled. "+
		"It may or may not have taken effect, inspect the current state before retrying.", op.Function.Name,
		s.budget.Milliseconds())
	details := json.RawMessage(mustJSON(map[string]string{"tool": op.Function.Name, "outcome": "unknown"}))
	return ToolOutcome{Content: TextContent(message), IsError: true,
		Error: &ProtocolError{Code: "tool_timeout", Message: message, Details: details}}
}

// settledOperation is op with the outcome of its call.
func settledOperation(op programOperation, outcome ToolOutcome) programOperation {
	if !outcome.IsError {
		op.Type = operationResolved
		if len(outcome.StructuredContent) > 0 {
			op.Result = outcome.StructuredContent
		} else {
			op.Result = json.RawMessage(mustJSON(outcome.Content.Text()))
		}
		return op
	}
	code, message := CodeToolFailed, outcome.Content.Text()
	var details json.RawMessage
	if outcome.Error != nil {
		code, details = outcome.Error.Code, outcome.Error.Details
		if outcome.Error.Message != "" {
			message = outcome.Error.Message
		}
	}
	return rejectedOperation(op, programErrorCode(code), message, details, outcome.StructuredContent)
}

// rejectedOperation is op rejected with a ToolError of code (the runtime reads the code from "name").
func rejectedOperation(op programOperation, code, message string, details, structured json.RawMessage) programOperation {
	record := map[string]any{"name": code, "message": message}
	if len(details) > 0 && string(details) != "null" {
		record["details"] = details
	}
	if len(structured) > 0 {
		record["structuredContent"] = structured
	}
	op.Type = operationRejected
	op.Error = json.RawMessage(mustJSON(record))
	return op
}

// programErrorCode is the ToolError code a program reads for a call that failed with code.
func programErrorCode(code string) string {
	switch code {
	case CodeToolFailed:
		return "tool_returned_error"
	case CodeToolDenied:
		return CodePermissionDenied
	case CodeInvalidToolCall:
		return "invalid_arguments"
	}
	return code
}

// pythonSeconds formats a duration in seconds as Python's str(float) does: 1.0, 0.2, 60.0.
func pythonSeconds(d time.Duration) string {
	text := strconv.FormatFloat(d.Seconds(), 'f', -1, 64)
	for _, c := range text {
		if c == '.' {
			return text
		}
	}
	return text + ".0"
}
