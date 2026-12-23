package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"
)

// runTurn runs one turn's agent loop (Python: the harness Runtime's turn), from its input to its termination.
func (rt *Runtime) runTurn(ctx context.Context, t *turn, message Content, contextInput []Content) {
	l := &loop{runtime: rt, turn: t, session: t.s, config: t.s.cfg}
	term := l.run(ctx, message, contextInput)
	rt.finishTurn(t, term)
}

type loop struct {
	runtime *Runtime
	turn    *turn
	session *session
	config  *AgentConfig
	// outputRetries counts the answers asked again for not matching the output type.
	outputRetries int
	// cutOffRetries counts the answers asked again, shorter, for reaching the output token limit.
	cutOffRetries int
}

// maxCutOffRetries is how many times a turn asks for a shorter answer than one the output token limit cut
// (Python: "after up to 6 asks for a shorter one").
const maxCutOffRetries = 6

func (l *loop) lock()   { l.runtime.mu.Lock() }
func (l *loop) unlock() { l.runtime.mu.Unlock() }

func completed(stopReason string, output Content) *Termination {
	term := &Termination{Outcome: OutcomeCompleted, Output: output}
	if stopReason != "" {
		term.StopReason = &stopReason
	}
	return term
}

func failed(code, message string, retryable bool) *Termination {
	return &Termination{Outcome: OutcomeFailed, Error: &ProtocolError{Code: code, Message: message, Retryable: retryable}}
}

func interrupted(ctx context.Context) *Termination {
	cause := CauseInterrupted
	if errors.Is(context.Cause(ctx), errCancelled) {
		cause = CauseCancelled
	}
	return &Termination{Outcome: OutcomeCancelled, Cause: &cause}
}

func (l *loop) run(ctx context.Context, message Content, contextInput []Content) *Termination {
	if term := l.prepareSources(ctx); term != nil {
		return term
	}
	turnID := l.turn.idPtr()
	// pre_agent_turn: a hook may change the user content or skip the turn.
	outcome, err := l.runHooks(ctx, HookCall{Point: PointPreAgentTurn, UserContent: message, InputKind: l.turn.inputKind,
		ContextMessages: contextInput}, "")
	if err != nil {
		return failed(CodeHookFailed, err.Error(), false)
	}
	if outcome.Kind == HookContinue && outcome.Content != nil {
		message = outcome.Content
	}
	l.lock()
	for _, c := range contextInput {
		l.session.addEntry(Entry{ID: l.runtime.idFunc(), TurnID: turnID, Type: EntryMessage, Role: RoleContext, Kind: "input",
			Content: c.Clone()}, false)
	}
	if message != nil {
		l.session.addEntry(Entry{ID: l.runtime.idFunc(), TurnID: turnID, Type: EntryMessage, Role: RoleUser, Content: message}, false)
	}
	l.unlock()
	if outcome.Kind == HookSkip {
		return completed(StopSkipped, outcome.Content)
	}

	for {
		if ctx.Err() != nil {
			return interrupted(ctx)
		}
		l.takeSteering()
		if l.config.MaxIterations > 0 && l.turn.iterations >= l.config.MaxIterations {
			return completed(StopIterationLimit, nil)
		}
		l.turn.iterations++
		if err := l.compactIfNeeded(ctx); err != nil {
			if ctx.Err() != nil {
				return interrupted(ctx)
			}
			return failed(CodeCompletionFailed, err.Error(), AsCompletionError(err).Retryable)
		}
		pre, err := l.runHooks(ctx, HookCall{Point: PointPreLlmCall}, "")
		if err != nil {
			return failed(CodeHookFailed, err.Error(), false)
		}
		if pre.Kind == HookSkip {
			return completed(StopSkipped, pre.Content)
		}
		reply, err := l.callModel(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return interrupted(ctx)
			}
			completion := AsCompletionError(err)
			return failed(CodeCompletionFailed, completion.Message, completion.Retryable)
		}
		post, err := l.runHooks(ctx, HookCall{Point: PointPostLlmCall, Reply: &reply}, "")
		if err != nil {
			return failed(CodeHookFailed, err.Error(), false)
		}
		switch post.Kind {
		case HookRetry:
			l.addFeedback(post.Content)
			continue
		case HookReject:
			return completed(StopRejected, post.Content)
		}
		if post.Content != nil {
			l.replaceReply(&reply, post.Content)
		}
		if len(reply.ToolCalls) == 0 {
			if l.hasSteering() {
				continue
			}
			if reply.FinishReason == FinishLength {
				if l.cutOffRetries < maxCutOffRetries {
					l.cutOffRetries++
					l.discardReply()
					l.addFeedback(TextContent(msgCutOffAnswer))
					continue
				}
				return completed(StopOutputLimit, reply.Content)
			}
			if output := l.turn.outputType; output != nil {
				if err := ValidateJSON(output.Schema, json.RawMessage(reply.Text())); err != nil {
					if l.outputRetries < l.config.OutputRetries {
						l.outputRetries++
						l.addFeedback(TextContent(msgOutputTypeMismatch + err.Error()))
						continue
					}
					term := completed("", reply.Content)
					message := err.Error()
					term.InvalidOutput = &message
					return term
				}
			}
			end, err := l.runHooks(ctx, HookCall{Point: PointPostAgentTurn, Reply: &reply}, "")
			if err != nil {
				return failed(CodeHookFailed, err.Error(), false)
			}
			switch end.Kind {
			case HookRetry:
				l.addFeedback(end.Content)
				continue
			case HookReject:
				return completed(StopRejected, end.Content)
			}
			if end.Content != nil {
				l.replaceReply(&reply, end.Content)
			}
			return completed("", reply.Content)
		}
		if term := l.runToolCalls(ctx, reply.ToolCalls); term != nil {
			return term
		}
	}
}

// takeSteering adds the messages that steered the turn to its history.
func (l *loop) takeSteering() {
	l.lock()
	defer l.unlock()
	steer := l.turn.steer
	l.turn.steer = nil
	for _, message := range steer {
		entry := Entry{ID: l.runtime.idFunc(), TurnID: l.turn.idPtr(), Type: EntryMessage, Role: RoleUser, Content: message}
		if isContextMarker(message) {
			entry.Role, entry.Kind, entry.Content = RoleContext, "input", message[1:]
		}
		l.session.addEntry(entry, false)
	}
	for _, note := range l.session.notifications {
		l.session.entries = append(l.session.entries, Entry{ID: l.runtime.idFunc(), TurnID: l.turn.idPtr(), Type: EntryMessage,
			Role: RoleContext, Kind: hiddenKind, Content: note.content})
	}
	l.session.notifications = nil
}

func (l *loop) hasSteering() bool {
	l.lock()
	defer l.unlock()
	return len(l.turn.steer) > 0
}

// addFeedback adds a message only the model reads: a hook's feedback or an output type mismatch.
func (l *loop) addFeedback(content Content) {
	l.lock()
	defer l.unlock()
	if content.IsBlank() {
		content = TextContent("Try again.")
	}
	l.session.entries = append(l.session.entries, Entry{ID: l.runtime.idFunc(), TurnID: l.turn.idPtr(), Type: EntryMessage,
		Role: RoleContext, Kind: hiddenKind, Content: content.Clone()})
}

// discardReply removes the reply the model just gave from the history the model reads next: the answer the
// output token limit cut is asked again, shorter.
func (l *loop) discardReply() {
	l.lock()
	defer l.unlock()
	last := len(l.session.entries) - 1
	if last >= l.session.compactedAt && l.session.entries[last].Type == EntryMessage && l.session.entries[last].Role == RoleAssistant {
		l.session.entries = l.session.entries[:last]
	}
}

// replaceReply replaces the content of the reply's assistant message, as a hook accepted it.
func (l *loop) replaceReply(reply *Reply, content Content) {
	l.lock()
	defer l.unlock()
	reply.Content = content.Clone()
	for i := len(l.session.entries) - 1; i >= 0; i-- {
		entry := &l.session.entries[i]
		if entry.Type == EntryMessage && entry.Role == RoleAssistant && entry.TurnID != nil && *entry.TurnID == l.turn.id {
			entry.Content = content.Clone()
			return
		}
	}
	l.session.addEntry(Entry{ID: l.runtime.idFunc(), TurnID: l.turn.idPtr(), Type: EntryMessage, Role: RoleAssistant,
		Content: content.Clone()}, false)
}

// runHooks runs every hook of point in order; the first that does not continue decides. Continue outcomes chain:
// each hook sees the content, arguments or result the previous one set.
func (l *loop) runHooks(ctx context.Context, call HookCall, toolID string) (HookOutcome, error) {
	call.SessionID, call.TurnID = l.session.id, l.turn.id
	call.MaxIterations = l.config.MaxIterations
	var merged HookOutcome
	for i, hook := range l.config.Hooks {
		fn := hook.Points[call.Point]
		if fn == nil {
			continue
		}
		if toolID != "" && hook.MatchesTool != nil && !hook.MatchesTool(toolID) {
			continue
		}
		call.HookCallID = fmt.Sprintf("%s:%d:%d", l.turn.id, l.turn.iterations, i)
		outcome, err := fn(ctx, call)
		if err != nil {
			return HookOutcome{}, err
		}
		if outcome.Kind != HookContinue {
			return outcome, nil
		}
		if outcome.Content != nil {
			merged.Content = outcome.Content
			call.UserContent = outcome.Content
		}
		if outcome.Arguments != nil {
			merged.Arguments = outcome.Arguments
			call.Arguments = outcome.Arguments
		}
		if outcome.Result != nil {
			merged.Result = outcome.Result
			call.Result = outcome.Result
		}
	}
	return merged, nil
}

// errStalled and errNoFirstOutput stop a model call that went silent.
var (
	errNoFirstOutput = errors.New("the model sent no output in time")
	errStalled       = errors.New("the model's stream stalled")
)

// callModel makes one model call, streaming its text to the session's events. A call that sends no first output in
// time is retried once; so is a stalled call that showed no output yet.
func (l *loop) callModel(ctx context.Context) (Reply, error) {
	firstOutput := l.config.FirstOutputTimeout
	if firstOutput <= 0 {
		firstOutput = DefaultFirstOutputTimeout
	}
	idle := l.config.StreamIdleTimeout
	if idle <= 0 {
		idle = DefaultStreamIdleTimeout
	}
	retried := false
	for {
		reply, shown, err := l.attempt(ctx, firstOutput, idle)
		if err == nil {
			return reply, nil
		}
		timedOut := errors.Is(err, errNoFirstOutput) || (errors.Is(err, errStalled) && !shown)
		if timedOut && !retried && ctx.Err() == nil {
			retried = true
			continue
		}
		if errors.Is(err, errNoFirstOutput) || errors.Is(err, errStalled) {
			return Reply{}, &CompletionError{Kind: FailureTimeout, Message: err.Error(), Err: err}
		}
		return Reply{}, err
	}
}

func (l *loop) attempt(ctx context.Context, firstOutput, idle time.Duration) (Reply, bool, error) {
	request := l.request(PurposeAgent)
	callCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	started := l.runtime.now()
	timer := time.AfterFunc(firstOutput, func() { cancel(errNoFirstOutput) })
	defer func() { timer.Stop() }()
	var builder replyBuilder
	entryID := ""
	shown := false
	turnID := l.turn.idPtr()
	var attemptErr error
	defer func() {
		l.runtime.reportModelCall(ModelCall{SessionID: l.session.id, TurnID: l.turn.id, ActionID: request.ActionID,
			Model: request.Model, Purpose: request.Purpose, Status: modelCallStatus(ctx, callCtx, attemptErr),
			ErrorType: modelCallErrorType(attemptErr), Duration: l.runtime.now().Sub(started), Usage: builder.usage()})
	}()
	for item, err := range l.config.Provider.Complete(callCtx, request) {
		if err != nil {
			attemptErr = err
			if cause := context.Cause(callCtx); cause != nil && ctx.Err() == nil &&
				(errors.Is(cause, errNoFirstOutput) || errors.Is(cause, errStalled)) {
				return Reply{}, shown, cause
			}
			l.dropShown(entryID)
			return Reply{}, shown, err
		}
		if context.Cause(callCtx) != nil && ctx.Err() == nil {
			return Reply{}, shown, context.Cause(callCtx)
		}
		timer.Stop()
		timer = time.AfterFunc(idle, func() { cancel(errStalled) })
		builder.add(item)
		if delta, ok := item.(ContentDelta); ok {
			text := delta.Content.Text()
			if text == "" {
				continue
			}
			l.lock()
			if entryID == "" {
				entryID = l.runtime.idFunc()
				l.session.emit(turnID, EventEntryAdded, map[string]any{"entry": Entry{ID: entryID, TurnID: turnID,
					Type: EntryMessage, Role: RoleAssistant, Content: Content{}}})
			}
			l.session.emit(turnID, EventTextDelta, map[string]any{"entry_id": entryID, "text": text})
			shown = true
			l.unlock()
		}
	}
	if cause := context.Cause(callCtx); cause != nil && ctx.Err() == nil {
		return Reply{}, shown, cause
	}
	if ctx.Err() != nil {
		return Reply{}, shown, ctx.Err()
	}
	reply := builder.build()
	l.lock()
	defer l.unlock()
	if reply.Usage != nil {
		l.session.lastInput = reply.Usage.InputTokens
	}
	if !reply.Content.IsBlank() || entryID != "" {
		if entryID == "" {
			entryID = l.runtime.idFunc()
			l.session.emit(turnID, EventEntryAdded, map[string]any{"entry": Entry{ID: entryID, TurnID: turnID,
				Type: EntryMessage, Role: RoleAssistant, Content: Content{}}})
		}
		entry := Entry{ID: entryID, TurnID: turnID, Type: EntryMessage, Role: RoleAssistant, Content: reply.Content}
		l.session.entries = append(l.session.entries, entry)
		l.session.emit(turnID, EventEntryCompleted, map[string]any{"entry": entry})
	}
	return reply, shown, nil
}

// modelCallStatus is how a model attempt ended (Python _status of ModelAttemptFinished).
func modelCallStatus(ctx, callCtx context.Context, err error) string {
	if err == nil {
		return "success"
	}
	if callCtx.Err() != nil && context.Cause(callCtx) != nil && !errors.Is(context.Cause(callCtx), errNoFirstOutput) &&
		!errors.Is(context.Cause(callCtx), errStalled) {
		return "cancelled"
	}
	if ctx.Err() != nil {
		return "cancelled"
	}
	return "error"
}

// modelCallErrorType is the completion failure's kind, or "".
func modelCallErrorType(err error) string {
	var failed *CompletionError
	if errors.As(err, &failed) {
		return failed.Kind
	}
	return ""
}

// dropShown completes an assistant message whose call failed, with the text it showed.
func (l *loop) dropShown(entryID string) {
	if entryID == "" {
		return
	}
	l.lock()
	defer l.unlock()
	l.session.emit(l.turn.idPtr(), EventEntryCompleted, map[string]any{"entry": Entry{ID: entryID, TurnID: l.turn.idPtr(),
		Type: EntryMessage, Role: RoleAssistant, Content: Content{}}})
}

// request builds the model call from the session's history.
func (l *loop) request(purpose string) *CompletionRequest {
	l.lock()
	defer l.unlock()
	request := &CompletionRequest{ActionID: l.runtime.idFunc(), TurnID: l.turn.id, Purpose: purpose, Iteration: l.turn.iterations,
		MaxIterations: l.config.MaxIterations, Model: l.config.Model, ReasoningEffort: l.config.ReasoningEffort,
		Temperature: l.config.Temperature, OutputType: l.turn.outputType}
	request.Messages = l.messages()
	for _, tool := range l.tools() {
		request.Tools = append(request.Tools, FunctionSpec{Name: tool.ModelName, Description: tool.Description,
			Parameters: tool.InputSchema})
	}
	return request
}

// messages is the transcript the model reads; the caller holds the lock.
func (l *loop) messages() []Message {
	system := l.withSourcesPrompt(systemPrompt(l.config, l.subagentsOffered()))
	for _, key := range l.session.baseOrder {
		system += "\n\n" + fill(instructionsNote, map[string]string{"key": key, "content": l.session.base[key]})
	}
	messages := []Message{{Role: RoleSystem, Content: TextContent(system)}}
	if l.session.summary != "" {
		var b strings.Builder
		b.WriteString(compactionPreface)
		b.WriteString("<previous_user_messages>")
		for _, text := range l.session.previousUsers {
			b.WriteString("\n" + text)
		}
		b.WriteString("\n</previous_user_messages>\n<compaction_summary>\n")
		b.WriteString(l.session.summary)
		b.WriteString("\n</compaction_summary>")
		messages = append(messages, Message{Role: RoleUser, Content: TextContent(b.String())})
	}
	var pending *Message
	var sourceContext []Content
	flush := func() {
		if pending != nil {
			messages = append(messages, *pending)
			pending = nil
		}
		if sourceContext != nil {
			messages = append(messages, Message{Role: RoleUser, Content: wrapContext(sourceContext)})
			sourceContext = nil
		}
	}
	for _, entry := range l.session.entries[l.session.compactedAt:] {
		switch entry.Type {
		case EntryMessage:
			if isSourceContext(entry) {
				if pending != nil {
					messages = append(messages, *pending)
					pending = nil
				}
				sourceContext = append(sourceContext, entry.Content)
				continue
			}
			if entry.Role == RoleUser && sourceContext != nil {
				messages = append(messages, Message{Role: RoleUser, Content: append(wrapContext(sourceContext),
					entry.Content...)})
				sourceContext = nil
				continue
			}
			flush()
			if entry.Role == RoleAssistant {
				pending = &Message{Role: RoleAssistant, Content: entry.Content}
				continue
			}
			messages = append(messages, Message{Role: RoleUser, Content: entry.Content})
		case EntryToolCall:
			if pending == nil {
				pending = &Message{Role: RoleAssistant}
			}
			pending.ToolCalls = append(pending.ToolCalls, ModelToolCall{ID: entry.ToolCallID,
				Name: l.modelName(stringValue(entry.Name)), Arguments: string(rawOrEmptyObject(entry.Arguments))})
		case EntryToolResult:
			flush()
			messages = append(messages, Message{Role: RoleTool, ToolCallID: entry.ToolCallID,
				Name: l.modelName(stringValue(entry.Name)), Content: entry.Content})
		}
	}
	flush()
	return messages
}

func rawOrEmptyObject(value json.RawMessage) json.RawMessage {
	if len(value) == 0 {
		return json.RawMessage("{}")
	}
	var text string
	if json.Unmarshal(value, &text) == nil {
		return json.RawMessage(text)
	}
	return value
}

func (l *loop) modelName(toolID string) string {
	for _, tool := range l.tools() {
		if tool.ID == toolID {
			return tool.ModelName
		}
	}
	return toolID
}

// tools are the tools the model can call directly: the agent's direct tools, the built-in subagent tools and,
// with programmatic tool calling on, run_typescript and search_tool_functions. A programmatic-only tool is reached
// inside run_typescript, as tools.<group>.<function>.
func (l *loop) tools() []*ToolSpec {
	var tools []*ToolSpec
	for _, tool := range l.configTools() {
		if l.config.Programmatic && tool.ProgrammaticOnly {
			continue
		}
		tools = append(tools, tool)
	}
	if l.subagentsOffered() {
		tools = append(tools, l.subagentTools()...)
	}
	tools = append(tools, l.programToolSpecs()...)
	return append(tools, l.trailingSourceTools()...)
}

// directTools are the tools the model calls directly, without run_typescript.
func (l *loop) directTools() []*ToolSpec {
	var tools []*ToolSpec
	for _, tool := range l.configTools() {
		if !tool.ProgrammaticOnly {
			tools = append(tools, tool)
		}
	}
	return tools
}

func (l *loop) subagentsOffered() bool {
	if !l.config.SubagentsEnabled || (len(l.config.Subagents) == 0 && !l.config.GenericSubagents) {
		return false
	}
	maxDepth := l.config.SubagentPolicy.MaxDepth
	if maxDepth <= 0 {
		maxDepth = 2
	}
	return l.session.depth < maxDepth
}

func (l *loop) toolByModelName(name string) *ToolSpec {
	for _, tool := range l.tools() {
		if tool.ModelName == name {
			return tool
		}
	}
	return nil
}

// pendingCall is one tool call of a reply on its way.
type pendingCall struct {
	model     ModelToolCall
	tool      *ToolSpec
	toolID    string
	arguments json.RawMessage
	outcome   *ToolOutcome
}

// checkCall validates a call the model made: its tool, its arguments as a JSON object, and its input schema. It
// returns the tool's ID, the arguments to record and the refused call's outcome (or nil).
func (l *loop) checkCall(tool *ToolSpec, name string, arguments json.RawMessage) (string, json.RawMessage, *ToolOutcome) {
	if tool == nil {
		outcome := ErrorOutcome(CodeInvalidToolCall, fmt.Sprintf("Unknown tool %q: call one of the tools "+
			"in your tool list.", name))
		return name, jsonOrString(arguments), &outcome
	}
	var decoded map[string]json.RawMessage
	if json.Unmarshal(arguments, &decoded) != nil {
		outcome := ErrorOutcome(CodeInvalidToolCall, "tool arguments are not a valid JSON object")
		return tool.ID, jsonOrString(arguments), &outcome
	}
	if len(tool.InputSchema) > 0 {
		if err := ValidateJSON(tool.InputSchema, arguments); err != nil {
			outcome := ErrorOutcome(CodeInvalidToolCall, msgSchemaMismatch+err.Error())
			return tool.ID, arguments, &outcome
		}
	}
	return tool.ID, arguments, nil
}

// runToolCalls runs the calls of one reply: each is checked, hooked and recorded in order, then they run in
// parallel, and their results are recorded in order. It returns the turn's termination when the calls end it.
func (l *loop) runToolCalls(ctx context.Context, calls []ModelToolCall) *Termination {
	pending := make([]*pendingCall, len(calls))
	for i, call := range calls {
		p := &pendingCall{model: call, toolID: call.Name}
		pending[i] = p
		p.tool = l.toolByModelName(call.Name)
		arguments := json.RawMessage(strings.TrimSpace(call.Arguments))
		if len(arguments) == 0 {
			arguments = json.RawMessage("{}")
		}
		p.toolID, p.arguments, p.outcome = l.checkCall(p.tool, call.Name, arguments)
		if p.outcome == nil {
			hook, err := l.runHooks(ctx, HookCall{Point: PointPreToolCall, ToolID: p.toolID, ToolName: p.tool.ModelName,
				ToolCallID: call.ID, Arguments: p.arguments}, p.toolID)
			if err != nil {
				return failed(CodeHookFailed, err.Error(), false)
			}
			switch {
			case hook.Kind == HookSkip:
				outcome := ToolOutcome{Content: hook.Content, IsError: true,
					Error: &ProtocolError{Code: CodeToolSkipped, Message: hook.Content.Text()}}
				p.outcome = &outcome
			case hook.Arguments != nil:
				p.arguments = hook.Arguments
			}
		}
		l.lock()
		name := p.toolID
		l.session.addEntry(Entry{ID: l.runtime.idFunc(), TurnID: l.turn.idPtr(), Type: EntryToolCall, ToolCallID: call.ID,
			Name: &name, Arguments: p.arguments}, false)
		l.unlock()
	}

	var wg sync.WaitGroup
	for _, p := range pending {
		if p.outcome != nil {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			outcome := l.runCall(ctx, p)
			p.outcome = &outcome
		}()
	}
	wg.Wait()

	var failTurn *ProtocolError
	stop := false
	for _, p := range pending {
		outcome := *p.outcome
		if outcome.FailTurn && failTurn == nil {
			failTurn = outcome.Error
		}
		l.lock()
		var name *string
		if p.tool != nil {
			id := p.tool.ID
			name = &id
		} else {
			id := p.toolID
			name = &id
		}
		content := outcome.Content
		if content == nil {
			content = Content{}
		}
		l.session.addEntry(Entry{ID: l.runtime.idFunc(), TurnID: l.turn.idPtr(), Type: EntryToolResult, ToolCallID: p.model.ID,
			Name: name, Content: content, StructuredContent: outcome.StructuredContent, IsError: outcome.IsError,
			Meta: outcome.Meta, Error: outcome.Error}, false)
		l.unlock()
		if l.countFailure(p, outcome) || outcome.StopReason != "" {
			stop = true
		}
	}
	if ctx.Err() != nil {
		return interrupted(ctx)
	}
	if failTurn != nil {
		return &Termination{Outcome: OutcomeFailed, Error: failTurn}
	}
	if stop {
		return completed(StopRepeatedToolFailure, TextContent(msgRepeatedFailure))
	}
	return nil
}

func jsonOrString(arguments json.RawMessage) json.RawMessage {
	if json.Valid(arguments) {
		return arguments
	}
	return rawJSON(string(arguments))
}

// countFailure counts the same failure of the same call in a row; it reports whether the limit is reached.
func (l *loop) countFailure(p *pendingCall, outcome ToolOutcome) bool {
	if !outcome.IsError {
		if outcome.InnerFailureKey != "" {
			// A program caught the failure of a tool it called: the streak is that tool's, so the next
			// identical failure, in this program or a later one, counts towards the limit.
			l.turn.failureKey = outcome.InnerFailureKey
		} else {
			l.turn.failureKey, l.turn.failureCount = "", 0
		}
		return false
	}
	code := ""
	if outcome.Error != nil {
		code = outcome.Error.Code
	}
	key := p.toolID + "\x00" + CanonicalJSON(p.arguments) + "\x00" + code + "\x00" + outcome.Content.Text()

	if key == l.turn.failureKey {
		l.turn.failureCount++
	} else {
		l.turn.failureKey, l.turn.failureCount = key, 1
	}
	return l.config.MaxIdenticalToolFailures > 0 && l.turn.failureCount >= l.config.MaxIdenticalToolFailures
}

// runCall runs one checked call: its permission, the call itself, and post_tool_call.
func (l *loop) runCall(ctx context.Context, p *pendingCall) ToolOutcome {
	if refused := l.permit(ctx, p); refused != nil {
		return *refused
	}
	var outcome ToolOutcome
	switch {
	case p.tool.Client:
		outcome = l.clientCall(ctx, p)
	case p.tool.Run != nil:
		outcome = p.tool.Run(ctx, ToolInvocation{SessionID: l.session.id, TurnID: l.turn.id, ToolCallID: p.model.ID,
			Arguments: p.arguments, OpenSignIn: l.signInOpener(p.model.ID)})
	default:
		outcome = ErrorOutcome(CodeToolFailed, fmt.Sprintf("Tool %s cannot run here", p.tool.ID))
	}
	if ctx.Err() != nil {
		return ErrorOutcome(CodeToolCallCancelled, "The turn ended before the tool call finished.")
	}
	if outcome.FailTurn {
		return outcome
	}
	hook, err := l.runHooks(ctx, HookCall{Point: PointPostToolCall, ToolID: p.toolID, ToolName: p.tool.ModelName,
		ToolCallID: p.model.ID, Arguments: p.arguments, Result: &outcome}, p.toolID)
	if err != nil {
		return ToolOutcome{Content: TextContent(err.Error()), IsError: true, FailTurn: true,
			Error: &ProtocolError{Code: CodeHookFailed, Message: err.Error()}}
	}
	if hook.Result != nil {
		outcome = *hook.Result
	}
	return outcome
}

// permit decides the call by the permission mode and policy, and asks for an approval when they say so. It
// returns the refused call's result, or nil.
func (l *loop) permit(ctx context.Context, p *pendingCall) *ToolOutcome {
	if p.tool.Kind == "builtin" && strings.HasPrefix(p.tool.ID, "agents.list") || p.tool.ID == subagentWaitID {
		return nil
	}
	decision := DecisionAllow
	switch l.config.PermissionMode {
	case "deny":
		decision = DecisionDeny
	case "ask":
		decision = DecisionAsk
	default:
		decision = l.config.Policy.Decide(p.tool.ID, p.arguments)
	}
	switch decision {
	case DecisionAllow:
		return nil
	case DecisionDeny:
		outcome := ErrorOutcome(CodePermissionDenied, msgPermissionDenied)
		return &outcome
	}
	key := p.tool.ID + "\x00" + CanonicalJSON(p.arguments)
	l.lock()
	approved := l.session.approved[key]
	l.unlock()
	if approved {
		return nil
	}
	title := p.tool.Title
	if title == "" {
		title = p.tool.ModelName
	}
	title = "Allow " + title + "?"
	description := p.tool.Description
	request := &ApprovalRequest{Title: title, Input: p.arguments, Tool: ApprovalTool{ID: p.tool.ID,
		Name: p.tool.ModelName, Kind: orDefault(p.tool.Kind, "client"), Description: &description,
		InputSchema: p.tool.InputSchema, OutputSchema: p.tool.OutputSchema, Annotations: p.tool.Annotations}}
	answer, ok := l.openCallback(ctx, Callback{Kind: CallbackApproval, Title: &title, Request: request}, p.model.ID)
	if !ok {
		if ctx.Err() != nil {
			outcome := ErrorOutcome(CodeToolCallCancelled, "The turn ended before the call was approved.")
			return &outcome
		}
		outcome := ErrorOutcome(CodeApprovalFailed, msgApprovalTimedOut)
		return &outcome
	}
	if answer.Decision != DecisionAllow {
		message := msgApprovalRejected
		if answer.Reason != nil && strings.TrimSpace(*answer.Reason) != "" {
			message += " Reason: " + *answer.Reason
		}
		outcome := ErrorOutcome(CodeToolDenied, message)
		return &outcome
	}
	if answer.Scope == "session" {
		l.lock()
		l.session.approved[key] = true
		l.unlock()
	}
	return nil
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// clientCall opens the callback of a client tool call and waits for its answer.
func (l *loop) clientCall(ctx context.Context, p *pendingCall) ToolOutcome {
	var arguments map[string]json.RawMessage
	_ = json.Unmarshal(p.arguments, &arguments)
	if arguments == nil {
		arguments = map[string]json.RawMessage{}
	}
	answer, ok := l.openCallback(ctx, Callback{Kind: CallbackClientTool,
		Call: &ClientToolCall{Name: p.tool.ID, Arguments: arguments}}, p.model.ID)
	if !ok {
		if ctx.Err() != nil {
			return ErrorOutcome(CodeToolCallCancelled, "The turn ended before the client tool call was answered.")
		}
		return ErrorOutcome(CodeApprovalFailed, "Nobody answered the client tool call in time.")
	}
	if answer.Result == nil {
		return ToolOutcome{Content: Content{}}
	}
	return *answer.Result
}

// openCallback opens a callback and waits for its answer; false when the turn ended or the callback timed out.
func (l *loop) openCallback(ctx context.Context, cb Callback, toolCallID string) (CallbackAnswer, bool) {
	l.lock()
	cb.ID = l.runtime.idFunc()
	cb.SessionID, cb.TurnID = l.session.id, l.turn.id
	cb.Seq = l.session.seq + 1
	open := &callback{Callback: cb, toolCallID: toolCallID, answer: make(chan CallbackAnswer, 1)}
	l.session.callbacks[cb.ID] = open
	l.session.cbOrder = append(l.session.cbOrder, cb.ID)
	l.session.emit(l.turn.idPtr(), EventCallbackOpened, map[string]any{"callback": cb})
	l.session.emit(l.turn.idPtr(), EventTurnUpdated, map[string]any{"status": TurnBlocked})
	open.openSeq = l.session.seq
	l.unlock()
	timer := time.NewTimer(l.runtime.approvalTimeout)
	defer timer.Stop()
	var answer CallbackAnswer
	ok := false
	select {
	case answer = <-open.answer:
		ok = true
	case <-ctx.Done():
	case <-timer.C:
	}
	l.lock()
	defer l.unlock()
	if !ok {
		select {
		case answer = <-open.answer:
			ok = ctx.Err() == nil
		default:
		}
	}
	open.settled = true
	delete(l.session.callbacks, cb.ID)
	l.session.emit(l.turn.idPtr(), EventCallbackResolved, map[string]any{"callback_id": cb.ID})
	if len(l.session.openCallbacks(l.turn.id)) == 0 {
		l.session.emit(l.turn.idPtr(), EventTurnUpdated, map[string]any{"status": TurnRunning})
	}
	return answer, ok
}

// compactIfNeeded summarizes the history when the last model call's input reached the threshold.
func (l *loop) compactIfNeeded(ctx context.Context) error {
	threshold := l.config.AutoCompactThreshold
	if threshold <= 0 {
		threshold = DefaultAutoCompactThreshold
	}
	l.lock()
	due := l.session.lastInput >= int64(threshold) && len(l.session.entries) > l.session.compactedAt
	var request *CompletionRequest
	if due {
		request = &CompletionRequest{ActionID: l.runtime.idFunc(), TurnID: l.turn.id, Purpose: PurposeCompaction,
			Model: l.config.Model, Messages: l.messages()}
		request.Messages = append(request.Messages, Message{Role: RoleUser, Content: TextContent(compactionPrompt)})
	}
	l.unlock()
	if !due {
		return nil
	}
	provider := l.config.Provider
	if l.config.CompactionProvider != nil {
		provider = l.config.CompactionProvider
	}
	if l.config.CompactionModel != "" {
		request.Model = l.config.CompactionModel
	}
	var builder replyBuilder
	for item, err := range provider.Complete(ctx, request) {
		if err != nil {
			return err
		}
		builder.add(item)
	}
	reply := builder.build()
	summary := reply.Text()
	if start := strings.Index(summary, "<summary>"); start >= 0 {
		summary = summary[start+len("<summary>"):]
		if end := strings.Index(summary, "</summary>"); end >= 0 {
			summary = summary[:end]
		}
	} else {
		summary = compactionSummaryFallback + summary
	}
	l.lock()
	defer l.unlock()
	var users []string
	for _, entry := range l.session.entries {
		if entry.Type == EntryMessage && entry.Role == RoleUser {
			users = append(users, entry.Content.Text())
		}
	}
	if len(users) > 5 {
		users = users[len(users)-5:]
	}
	l.session.previousUsers = users
	l.session.summary = strings.TrimSpace(summary)
	l.session.compactedAt = len(l.session.entries)
	l.session.lastInput = 0
	l.session.base = map[string]string{}
	for key, value := range l.session.instructions {
		l.session.base[key] = value
	}
	l.session.baseOrder = append([]string(nil), l.session.instrOrder...)
	source := "compaction"
	l.session.emit(l.turn.idPtr(), EventNotice, map[string]any{"message": "The conversation was compacted.",
		"level": "info", "source": &source})
	return nil
}

// finishTurn records the turn's end, settles its callbacks and saves the session.
func (rt *Runtime) finishTurn(t *turn, term *Termination) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	defer close(t.done)
	s := t.s
	for _, id := range s.cbOrder {
		if cb := s.callbacks[id]; cb != nil && cb.TurnID == t.id && !cb.settled {
			cb.settled = true
			delete(s.callbacks, id)
			s.emit(t.idPtr(), EventCallbackResolved, map[string]any{"callback_id": id})
		}
	}
	// A message that steered the turn as it ended starts the next turn, so that no message is lost.
	leftover := t.steer
	t.steer = nil
	t.status = TurnTerminated
	t.term = term
	t.endedAt = rt.now()
	t.cancel(nil)
	if s.activeTurn == t {
		s.activeTurn = nil
	}
	s.emit(t.idPtr(), EventTurnEnded, map[string]any{"termination": term})
	t.endSeq = s.seq
	if s.status != SessionTerminated {
		s.status = SessionWaiting
		s.emit(nil, EventSessionUpdated, map[string]any{"status": s.status, "title": s.title, "archived": false})
	}
	if s.parentID != nil {
		if parent := rt.sessions[*s.parentID]; parent != nil {
			parent.childResult(s, t)
		}
	}
	if len(leftover) > 0 && s.status != SessionTerminated && !rt.closed {
		var contextInput []Content
		var message Content
		var rest []Content
		for _, item := range leftover {
			switch {
			case isContextMarker(item):
				contextInput = append(contextInput, item[1:])
			case message == nil:
				message = item
			default:
				rest = append(rest, item)
			}
		}
		next := rt.startTurn(s, message, contextInput, "user", nil, "")
		next.steer = rest
	}
	rt.save(s)
}
