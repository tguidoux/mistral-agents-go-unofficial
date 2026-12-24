package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// sleepInputSchema is the input schema of tools.self.sleep: at most MaxProgramSleep.
var sleepInputSchema = json.RawMessage(`{"type":"object","properties":{"seconds":{"type":"number",` +
	`"exclusiveMinimum":0,"maximum":30.0}},"required":["seconds"]}`)

// execute runs one call of a program as a direct call runs (input schema, pre_tool_call, permission, the call,
// post_tool_call), and returns its outcome. The budget is paused while the call waits for a hook or an approval.
// callCtx ends when the program stops waiting for the call; turnCtx when the turn ends. started is closed once the
// call opened its callback or got past the point where it would, so the next call of the batch opens its own after
// it, in the order the program made them.
func (s *programScheduler) execute(callCtx, turnCtx context.Context, op programOperation, started func()) ToolOutcome {
	defer started()
	stopWatching := s.whenCallbackOpens(callCtx, op.ID, started)
	defer stopWatching()
	arguments := op.Function.Arguments
	if len(arguments) == 0 {
		arguments = json.RawMessage("{}")
	}
	if op.Function.Name == SleepID {
		return s.sleep(callCtx, op, arguments)
	}
	tool := s.tools[op.Function.Name]
	if tool == nil {
		return ErrorOutcome(CodeInvalidToolCall, fmt.Sprintf("Unknown tool %q", op.Function.Name))
	}
	display := programDisplayName(tool.ID)
	if refused := s.loop.invalidToolArguments(tool, arguments, display); refused != nil {
		if toolGroup(tool.ID) == "agents" {
			// The history shows a refused agents.* call with its result (Python).
			return s.recordRefused(op.ID, tool.ID, arguments, *refused)
		}
		return *refused
	}
	// The approval names the function as the program calls it.
	approvalTool := *tool
	approvalTool.ModelName, approvalTool.Title = display, display
	pending := &pendingCall{model: ModelToolCall{ID: op.ID, Name: tool.ModelName}, tool: &approvalTool, toolID: tool.ID,
		arguments: arguments}

	s.clock.pause()
	hook, err := s.loop.runHooks(turnCtx, HookCall{Point: PointPreToolCall, ToolID: tool.ID, ToolName: toolFunction(tool.ID),
		ToolCallID: op.ID, Arguments: arguments}, tool.ID)
	s.clock.resume()
	if err != nil {
		return s.recordRefused(op.ID, tool.ID, pending.arguments, ToolOutcome{Content: TextContent(err.Error()),
			IsError: true, FailTurn: true, Error: &ProtocolError{Code: CodeHookFailed, Message: err.Error()}})
	}
	if hook.Kind == HookSkip {
		return s.recordRefused(op.ID, tool.ID, pending.arguments, s.counted(pending, ToolOutcome{Content: hook.Content,
			IsError: true, Error: &ProtocolError{Code: CodeToolSkipped, Message: hook.Content.Text()}}))
	}
	if hook.Arguments != nil {
		pending.arguments = hook.Arguments
	}

	s.clock.pause()
	refused := s.loop.permit(turnCtx, pending)
	s.clock.resume()
	if refused != nil {
		return s.recordRefused(op.ID, tool.ID, pending.arguments, s.counted(pending, *refused))
	}
	// The history and the events show the call the program made, with its result (Python's program projection),
	// once its hooks and approval have let it run.
	record := s.openProgramCall(op.ID, tool.ID, pending.arguments)
	defer record.close()
	if !tool.Client {
		started()
	}
	pending.tool = tool
	outcome := s.runWithinBudget(callCtx, op, func(ctx context.Context) ToolOutcome {
		switch {
		case tool.Client:
			return s.loop.clientCall(ctx, pending)
		case tool.Run != nil:
			return tool.Run(ctx, ToolInvocation{SessionID: s.loop.session.id, TurnID: s.loop.turn.id,
				ToolCallID: op.ID, Arguments: pending.arguments, SessionInputs: s.loop.session.sessionInputs})
		}
		return ErrorOutcome(CodeToolFailed, fmt.Sprintf("Tool %s cannot run here", tool.ID))
	})
	if callCtx.Err() != nil {
		return record.finish(ErrorOutcome(CodeToolCallCancelled, "The turn ended before the tool call finished."))
	}
	if !outcome.FailTurn {
		s.clock.pause()
		post, err := s.loop.runHooks(turnCtx, HookCall{Point: PointPostToolCall, ToolID: tool.ID,
			ToolName: toolFunction(tool.ID), ToolCallID: op.ID, Arguments: pending.arguments, Result: &outcome}, tool.ID)
		s.clock.resume()
		if err != nil {
			outcome = ToolOutcome{Content: TextContent(err.Error()), IsError: true, FailTurn: true,
				Error: &ProtocolError{Code: CodeHookFailed, Message: err.Error()}}
		} else if post.Result != nil {
			outcome = *post.Result
		}
	}
	return record.finish(s.counted(pending, outcome))
}

// programCallRecord is the history entry pair of one call a program made.
type programCallRecord struct {
	scheduler   *programScheduler
	resultIndex int
	result      Entry
	done        bool
}

// openProgramCall adds the call entry of a program's call, and opens its result entry.
func (s *programScheduler) openProgramCall(callID, toolID string, arguments json.RawMessage) *programCallRecord {
	l := s.loop
	l.lock()
	defer l.unlock()
	name := toolID
	call := Entry{ID: l.runtime.idFunc(), TurnID: l.turn.idPtr(), Type: EntryToolCall, ToolCallID: callID, Name: &name,
		Arguments: arguments, Kind: programCallKind}
	l.session.addEntry(call, false)
	result := Entry{ID: l.runtime.idFunc(), TurnID: l.turn.idPtr(), Type: EntryToolResult, ToolCallID: callID,
		Name: &name, Content: Content{}, Kind: programCallKind}
	return &programCallRecord{scheduler: s, resultIndex: l.session.openEntry(result, false), result: result}
}

// recordRefused adds the entries of a call that never ran: its call and its finished result (Python adds the result
// complete), and returns outcome.
func (s *programScheduler) recordRefused(callID, toolID string, arguments json.RawMessage, outcome ToolOutcome) ToolOutcome {
	l := s.loop
	l.lock()
	defer l.unlock()
	name := toolID
	l.session.addEntry(Entry{ID: l.runtime.idFunc(), TurnID: l.turn.idPtr(), Type: EntryToolCall, ToolCallID: callID,
		Name: &name, Arguments: arguments, Kind: programCallKind}, false)
	l.session.addEntry(resultEntry(Entry{ID: l.runtime.idFunc(), TurnID: l.turn.idPtr(), Type: EntryToolResult,
		ToolCallID: callID, Name: &name, Kind: programCallKind}, outcome), false)
	return outcome
}

// finish completes the call's result entry with outcome, and returns outcome.
func (r *programCallRecord) finish(outcome ToolOutcome) ToolOutcome {
	if r.done {
		return outcome
	}
	r.done = true
	l := r.scheduler.loop
	l.lock()
	l.session.completeEntry(r.resultIndex, resultEntry(r.result, outcome), false)
	l.unlock()
	return outcome
}

// close completes a result entry the call never finished, such as one whose hook failed.
func (r *programCallRecord) close() {
	if !r.done {
		r.finish(ErrorOutcome(CodeToolCallCancelled, "The program stopped before the tool call finished."))
	}
}

// whenCallbackOpens calls opened once the session opens a callback for the call toolCallID. It returns a function
// that stops watching.
func (s *programScheduler) whenCallbackOpens(ctx context.Context, toolCallID string, opened func()) func() {
	watchCtx, cancel := context.WithCancel(ctx)
	go func() {
		for {
			changed := s.loop.runtime.Changed()
			s.loop.lock()
			open := false
			for _, callback := range s.loop.session.callbacks {
				open = open || callback.toolCallID == toolCallID
			}
			s.loop.unlock()
			if open {
				opened()
				return
			}
			select {
			case <-changed:
			case <-watchCtx.Done():
				return
			}
		}
	}()
	return cancel
}

// runWithinBudget runs a call for at most the program's whole budget: a call still running then fails with
// tool_timeout, and the program stops waiting for it (a tool that ignores its context keeps running).
func (s *programScheduler) runWithinBudget(ctx context.Context, op programOperation,
	run func(context.Context) ToolOutcome) ToolOutcome {
	callCtx, cancel := context.WithTimeout(ctx, s.budget)
	defer cancel()
	done := make(chan ToolOutcome, 1)
	go func() { done <- run(callCtx) }()
	select {
	case outcome := <-done:
		if ctx.Err() == nil && callCtx.Err() != nil {
			return s.timedOut(op)
		}
		return outcome
	case <-callCtx.Done():
		if ctx.Err() != nil {
			return ErrorOutcome(CodeToolCallCancelled, "The turn ended before the tool call finished.")
		}
		return s.timedOut(op)
	}
}

// counted keeps a call's outcome, to count it towards max_identical_tool_failures once the program ends.
func (s *programScheduler) counted(pending *pendingCall, outcome ToolOutcome) ToolOutcome {
	s.attempts.add(pending, outcome)
	return outcome
}

// sleep runs tools.self.sleep({seconds}): it waits, at most until the program's budget runs out.
func (s *programScheduler) sleep(ctx context.Context, op programOperation, arguments json.RawMessage) ToolOutcome {
	if refused := invalidProgramArguments(sleepInputSchema, arguments, "tools.self.sleep", "sleep"); refused != nil {
		return *refused
	}
	var input struct {
		Seconds float64 `json:"seconds"`
	}
	_ = json.Unmarshal(arguments, &input)
	requested := time.Duration(input.Seconds * float64(time.Second))
	remaining := s.budget - s.clock.used()
	timer := time.NewTimer(min(requested, max(remaining, 0)))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ErrorOutcome(CodeToolCallCancelled, "The turn ended before the sleep ended.")
	case <-timer.C:
	}
	if requested > remaining {
		message := "This sleep ended early because run_typescript used its " + pythonSeconds(s.budget) +
			" s time budget. The program stops before its next tool call."
		return ToolOutcome{Content: TextContent(message), IsError: true,
			Error: &ProtocolError{Code: programBudgetCode, Message: message, Details: s.budgetDetails()}}
	}
	return ToolOutcome{Content: Content{}, StructuredContent: json.RawMessage(mustJSON(map[string]float64{
		"seconds": input.Seconds}))}
}

// programDisplayName is the path a program calls a tool by: tools.<group>.<function>.
func programDisplayName(toolID string) string {
	return "tools." + toolGroup(toolID) + "." + toolFunction(toolID)
}

// argumentValidationError is the details of an invalid_arguments ToolError, its members in the harness's order.
type argumentValidationError struct {
	Type         string          `json:"type"`
	FunctionName string          `json:"functionName"`
	Issues       []argumentIssue `json:"argumentsValidationErrors"`
}

// argumentIssue is one reason arguments do not match an input schema, as the harness reports it.
type argumentIssue struct {
	InstancePath string          `json:"instancePath"`
	SchemaPath   string          `json:"schemaPath"`
	Keyword      string          `json:"keyword"`
	Params       json.RawMessage `json:"params"`
	Message      string          `json:"message"`
	// text is the issue in the ToolError's message.
	text string
}

// invalidToolArguments refuses a program's call whose arguments do not match the tool's input schema. The
// harness core checks its built-in agents.* functions itself, in the order the arguments were written, and names
// them agents_<function>; spawn explains the variant of its schema the call meant.
func (l *loop) invalidToolArguments(tool *ToolSpec, arguments json.RawMessage, display string) *ToolOutcome {
	if toolGroup(tool.ID) != "agents" {
		return invalidProgramArguments(tool.InputSchema, arguments, display,
			"provided_tool::"+toolGroup(tool.ID)+"::"+toolFunction(tool.ID))
	}
	if tool.ID == subagentSpawnID {
		_, invalid := l.parseSpawnArguments(arguments)
		return invalid
	}
	schema, _ := parseJSONNode(tool.InputSchema)
	root, err := parseJSONNode(arguments)
	if err != nil {
		outcome := ErrorOutcome("invalid_arguments", "Invalid arguments for "+display+": "+err.Error())
		return &outcome
	}
	issue, failed := checkArguments(schema, fromProgram(root))
	if !failed {
		return nil
	}
	outcome := invalidArgumentsOutcome("Invalid arguments for "+display+": "+issue.text,
		"agents_"+toolFunction(tool.ID), issue)
	return &outcome
}

// invalidArgumentsOutcome is the invalid_arguments ToolError of one issue.
func invalidArgumentsOutcome(message, function string, issue argumentIssue) ToolOutcome {
	details := json.RawMessage(mustJSON(argumentValidationError{Type: "jsonSchemaArgumentValidationError",
		FunctionName: function, Issues: []argumentIssue{issue}}))
	return ToolOutcome{Content: TextContent(message), IsError: true,
		Error: &ProtocolError{Code: "invalid_arguments", Message: message, Details: details}}
}

// invalidProgramArguments refuses arguments that do not match schema with the harness's invalid_arguments
// ToolError: the call never runs.
func invalidProgramArguments(schema, arguments json.RawMessage, display, function string) *ToolOutcome {
	if len(schema) == 0 {
		return nil
	}
	err := ValidateJSON(schema, arguments)
	if err == nil {
		return nil
	}
	issue, ok := firstArgumentIssue(schema, arguments)
	if !ok {
		message := "Invalid arguments for " + display + ": " + err.Error()
		outcome := ErrorOutcome("invalid_arguments", message)
		return &outcome
	}
	outcome := invalidArgumentsOutcome("Invalid arguments for "+display+": "+issue.text, function, issue)
	return &outcome
}

// firstArgumentIssue explains the first mismatch of an object schema's common keywords (type, required, maximum,
// minimum) in the harness's words; false for any other mismatch.
func firstArgumentIssue(schema, arguments json.RawMessage) (argumentIssue, bool) {
	var root map[string]json.RawMessage
	if decodeNumbers(schema, &root) != nil {
		return argumentIssue{}, false
	}
	var value any
	if decodeNumbers(arguments, &value) != nil {
		return argumentIssue{}, false
	}
	if issue, failed := typeIssue(root, value, "", "#"); failed {
		return issue, true
	}
	object, isObject := value.(map[string]any)
	if !isObject {
		return argumentIssue{}, false
	}
	var required []string
	_ = json.Unmarshal(root["required"], &required)
	for _, name := range required {
		if _, present := object[name]; !present {
			return argumentIssue{InstancePath: "", SchemaPath: "#/required", Keyword: "required",
				Params:  json.RawMessage(mustJSON(map[string]string{"missingProperty": name})),
				Message: "must have required property '" + name + "'", text: mustJSON(name) + " is a required property"}, true
		}
	}
	var properties map[string]map[string]json.RawMessage
	_ = json.Unmarshal(root["properties"], &properties)
	for name, property := range properties {
		item, present := object[name]
		if !present {
			continue
		}
		path, schemaPath := "/"+name, "#/properties/"+name
		if issue, failed := typeIssue(property, item, path, schemaPath); failed {
			return issue, true
		}
		number, isNumber := item.(json.Number)
		if !isNumber {
			continue
		}
		for _, bound := range []struct{ keyword, comparison, words string }{
			{"maximum", "<=", "greater than the maximum of"}, {"minimum", ">=", "less than the minimum of"}} {
			limit, has := property[bound.keyword]
			if !has {
				continue
			}
			got, _ := number.Float64()
			var want float64
			_ = json.Unmarshal(limit, &want)
			if (bound.keyword == "maximum" && got <= want) || (bound.keyword == "minimum" && got >= want) {
				continue
			}
			return argumentIssue{InstancePath: path, SchemaPath: schemaPath + "/" + bound.keyword, Keyword: bound.keyword,
				Params: json.RawMessage(fmt.Sprintf(`{"comparison":%q,"limit":%s}`, bound.comparison,
					compactJSON(want))),
				Message: "must be " + bound.comparison + " " + string(limit),
				text:    "at " + path + ": " + number.String() + " is " + bound.words + " " + string(limit)}, true
		}
	}
	return argumentIssue{}, false
}

// typeIssue is the issue of value not being of the schema's single type, if it is not.
func typeIssue(schema map[string]json.RawMessage, value any, path, schemaPath string) (argumentIssue, bool) {
	var want string
	if json.Unmarshal(schema["type"], &want) != nil || want == "" || typeIs(want, value) {
		return argumentIssue{}, false
	}
	text := fmt.Sprintf("%s is not of type %q", compactJSON(normalizeNumbers(value)), want)
	if path != "" {
		text = "at " + path + ": " + text
	}
	return argumentIssue{InstancePath: path, SchemaPath: schemaPath + "/type", Keyword: "type",
		Params: json.RawMessage(mustJSON(map[string]string{"type": want})), Message: "must be " + want, text: text}, true
}

// decodeNumbers decodes JSON keeping numbers as written.
func decodeNumbers(data json.RawMessage, into any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	return decoder.Decode(into)
}

// neverStartedCodes are the codes of calls refused before they ran: the program summary says "never started".
var neverStartedCodes = map[string]bool{"permission_denied": true, "tool_denied": true, "policy_rejected": true,
	"invalid_arguments": true, "tool_skipped": true, "approval_failed": true, programBudgetCode: true,
	CodeInvalidToolCall: true}

// callStatus is how the summary of a failed program reports a call of its tool_state.
func callStatus(op programOperation) string {
	switch op.Type {
	case operationResolved:
		return "done"
	case operationPending:
		return "still running, check effects"
	}
	var rejection struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(op.Error, &rejection)
	if toolGroup(op.Function.Name) == "agents" {
		// The agents.* functions refuse in the runtime, once the call started; only invalid arguments refuse
		// before.
		if rejection.Name == "invalid_arguments" {
			return "never started"
		}
		return "failed, check effects"
	}
	if neverStartedCodes[rejection.Name] {
		return "never started"
	}
	return "failed, check effects"
}
