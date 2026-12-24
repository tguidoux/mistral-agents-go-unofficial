package harness

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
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
		// The model reads the content the hook gave instead of the user's.
		l.lock()
		for i := len(l.session.entries) - 1; i >= 0; i-- {
			entry := &l.session.entries[i]
			if entry.Type == EntryMessage && entry.Role == RoleUser && entry.TurnID != nil && *entry.TurnID == *turnID {
				entry.Content = message.Clone()
				break
			}
		}
		l.unlock()
	}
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
			l.discardReply()
			l.addFeedback(post.Content)
			continue
		case HookReject:
			return completed(StopRejected, post.Content)
		}
		if post.Content != nil {
			l.replaceReply(&reply, post.Content)
		}
		if len(reply.ToolCalls) == 0 {
			if l.endUnlessSteered() {
				continue
			}
			if reply.FinishReason == FinishLength {
				if l.cutOffRetries < maxCutOffRetries {
					l.cutOffRetries++
					l.discardReply()
					l.addFeedback(TextContent(cutOffMessage(reply.Usage)))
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
				l.discardReply()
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

// takeSteering clears the count of the messages that steered the turn since the last model call, and adds the
// results of children that ended while no turn ran: the model reads them in this call.
func (l *loop) takeSteering() {
	l.lock()
	defer l.unlock()
	l.turn.steered = 0
	l.addNotifications()
}

// addNotifications adds the results of children waiting for the model as context entries of the turn. The caller
// holds the lock.
func (l *loop) addNotifications() {
	for _, note := range l.session.notifications {
		l.session.addEntry(Entry{ID: l.runtime.idFunc(), TurnID: l.turn.idPtr(), Type: EntryMessage, Role: RoleContext,
			Kind: resultKind, Content: note.content}, false)
	}
	l.session.notifications = nil
}

func (l *loop) hasSteering() bool {
	l.lock()
	defer l.unlock()
	return l.turn.steered > 0
}

// endUnlessSteered reports whether a message steered the turn since the last model call; when none did, the turn
// takes no steer from now on.
func (l *loop) endUnlessSteered() bool {
	l.lock()
	defer l.unlock()
	if l.turn.steered > 0 {
		return true
	}
	l.turn.ending = true
	return false
}

// addFeedback adds a user message only the model reads: a hook's feedback, the ask for a shorter answer or an
// output type mismatch.
func (l *loop) addFeedback(content Content) {
	l.lock()
	defer l.unlock()
	if content.IsBlank() {
		content = TextContent("Try again.")
	}
	l.session.entries = append(l.session.entries, Entry{ID: l.runtime.idFunc(), TurnID: l.turn.idPtr(), Type: EntryMessage,
		Role: RoleUser, Kind: feedbackKind, Content: content.Clone()})
}

// discardReply takes the reply the model just gave out of the history the model reads next, as Python does for a
// reply a hook asks again and one the output token limit cut. The history keeps it.
func (l *loop) discardReply() {
	l.lock()
	defer l.unlock()
	for i := len(l.session.entries) - 1; i >= l.session.compactedAt; i-- {
		entry := &l.session.entries[i]
		if entry.TurnID == nil || *entry.TurnID != l.turn.id {
			return
		}
		if entry.Type == EntryMessage && entry.Role == RoleAssistant {
			entry.Discarded = true
			return
		}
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
	call.SessionInputs = l.session.sessionInputs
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
	var firstToken *time.Duration
	var finished *Reply
	defer func() {
		call := ModelCall{SessionID: l.session.id, TurnID: l.turn.id, ActionID: request.ActionID,
			Model: request.Model, Purpose: request.Purpose, Status: modelCallStatus(ctx, callCtx, attemptErr),
			ErrorType: modelCallErrorType(attemptErr), Duration: l.runtime.now().Sub(started), Usage: builder.usage(),
			TimeToFirstToken: firstToken, Provider: ProviderTypeOf(l.config.Provider), HistoryMode: HistoryModeOff}
		if attemptErr != nil {
			call.StopReason = "error"
			var failed *CompletionError
			if errors.As(attemptErr, &failed) {
				call.StatusCode = failed.StatusCode
			}
		} else if finished != nil {
			call.StopReason = finished.FinishReason
			call.EmptyReply = strings.TrimSpace(finished.Text()) == "" && len(finished.ToolCalls) == 0
		}
		l.runtime.reportModelCall(call)
	}()
	for item, err := range l.config.Provider.Complete(callCtx, request) {
		if err == nil && firstToken == nil {
			elapsed := l.runtime.now().Sub(started)
			firstToken = &elapsed
		}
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
				// Python opens the message with the text of its first delta.
				l.session.emit(turnID, EventEntryAdded, map[string]any{"entry": Entry{ID: entryID, TurnID: turnID,
					Type: EntryMessage, Role: RoleAssistant, Content: TextContent(text)}})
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
	finished = &reply
	l.lock()
	defer l.unlock()
	l.nameToolCalls(request.ActionID, reply.ToolCalls)
	if reply.Usage != nil {
		l.session.lastInput = reply.Usage.InputTokens + reply.Usage.OutputTokens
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

// nameToolCalls gives the calls of a reply the harness's ids (Python model_tool_call_id): 9 characters drawn from
// the SHA-256 of the model call's action id and the call's index, unique in the session's history. The model's own
// id stays the call's ProviderID. The caller holds the lock.
func (l *loop) nameToolCalls(actionID string, calls []ModelToolCall) {
	taken := map[string]bool{}
	for _, entry := range l.session.entries {
		if entry.Type == EntryToolCall || entry.Type == EntryToolResult {
			taken[entry.ToolCallID] = true
		}
	}
	for i := range calls {
		calls[i].ProviderID = calls[i].ID
		calls[i].ID = ModelToolCallID(actionID, i, taken)
		taken[calls[i].ID] = true
	}
}

const (
	toolCallIDAlphabet = "0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ"
	toolCallIDLength   = 9
)

// ModelToolCallID is Python model_tool_call_id: the first id of the seeds action\x00index, then
// action\x00index\x00attempt, that taken does not hold.
func ModelToolCallID(actionID string, index int, taken map[string]bool) string {
	for attempt := 0; ; attempt++ {
		seed := fmt.Sprintf("%s\x00%d", actionID, index)
		if attempt > 0 {
			seed += fmt.Sprintf("\x00%d", attempt)
		}
		sum := sha256.Sum256([]byte(seed))
		value := new(big.Int).SetBytes(sum[:])
		base := big.NewInt(int64(len(toolCallIDAlphabet)))
		digit := new(big.Int)
		id := make([]byte, toolCallIDLength)
		for i := range id {
			value.DivMod(value, base, digit)
			id[i] = toolCallIDAlphabet[digit.Int64()]
		}
		if !taken[string(id)] {
			return string(id)
		}
	}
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
	request.Metadata = l.metadata(purpose, l.turn.iterations-1)
	request.Messages = l.messages()
	if purpose == PurposeAgent && l.turn.outputType != nil {
		request.Messages = withStructuredOutput(request.Messages)
	}
	for _, tool := range l.tools() {
		request.Tools = append(request.Tools, FunctionSpec{Name: tool.ModelName, Description: tool.Description,
			Parameters: tool.InputSchema})
	}
	return request
}

// metadata is the attribution of a model call (Python with_host_completion_metadata): the session's ids and the
// call type, or nil when the configuration sends none. iteration counts the turn's model calls from 0.
func (l *loop) metadata(purpose string, iteration int) map[string]string {
	if !l.config.CompletionMetadata {
		return nil
	}
	metadata := map[string]string{"session_id": l.session.id, "call_type": callType(purpose, iteration)}
	if l.session.parentID != nil {
		metadata["parent_session_id"] = *l.session.parentID
	}
	return metadata
}

// messages is the transcript the model reads; the caller holds the lock.
func (l *loop) messages() []Message {
	return l.view(len(l.session.entries), -1)
}

// view is the transcript of the entries before end, as the Python harness renders it: the system prompt; after a
// compaction its preface; then the messages. Context notes (keyed instructions and their changes, context input)
// are folded as <Context> blocks into the next user message. The tool results from index placeholders on are
// replaced by the compaction placeholder (-1: none).
func (l *loop) view(end, placeholders int) []Message {
	messages := []Message{{Role: RoleSystem, Content: TextContent(l.withSourcesPrompt(l.systemPrompt()))}}
	var notes []string
	for _, key := range l.session.baseOrder {
		notes = append(notes, fill(instructionsNote, map[string]string{"key": key, "content": l.session.base[key]}))
	}
	user := func(content Content) Message {
		if len(notes) > 0 {
			content = withContexts(notes, content)
			notes = nil
		}
		return Message{Role: RoleUser, Content: content}
	}
	if l.session.summary != "" {
		messages = append(messages, user(TextContent(compactionPreface)))
		for _, text := range l.session.previousUsers {
			messages = append(messages, Message{Role: RoleUser, Content: TextContent(text)})
		}
		messages = append(messages, Message{Role: RoleUser,
			Content: TextContent(fill(compactionSummary, map[string]string{"summary": l.session.summary}))})
	}
	var pending *Message
	flush := func() {
		if pending != nil {
			messages = append(messages, *pending)
			pending = nil
		}
	}
	for i := l.session.compactedAt; i < end; i++ {
		entry := l.session.entries[i]
		if entry.Kind == programCallKind {
			// The model reads the program's result, not the calls the program made.
			continue
		}
		switch entry.Type {
		case EntryMessage:
			if entry.Discarded {
				continue
			}
			flush()
			switch {
			case entry.Role == RoleAssistant:
				pending = &Message{Role: RoleAssistant, Content: entry.Content}
			case entry.Role == RoleContext && entry.Kind != resultKind:
				notes = append(notes, entry.Content.Text())
			default:
				messages = append(messages, user(entry.Content))
			}
		case EntryToolCall:
			if pending == nil {
				pending = &Message{Role: RoleAssistant}
			}
			pending.ToolCalls = append(pending.ToolCalls, ModelToolCall{ID: entry.wireCallID(),
				Name: l.modelName(stringValue(entry.Name)), Arguments: string(rawOrEmptyObject(entry.Arguments))})
		case EntryToolResult:
			flush()
			content := entry.Content
			if len(content) == 0 && len(entry.StructuredContent) > 0 {
				// A result with only structured content reads as its JSON (Python).
				content = TextContent(CanonicalJSON(entry.StructuredContent))
			}
			if placeholders >= 0 && i >= placeholders {
				content = TextContent(compactionToolResultPlaceholder)
			}
			messages = append(messages, Message{Role: RoleTool, ToolCallID: entry.wireCallID(),
				Name: l.modelName(stringValue(entry.Name)), Content: content})
		}
	}
	flush()
	if len(notes) > 0 {
		messages = append(messages, Message{Role: RoleUser, Content: withContexts(notes, nil)})
	}
	return messages
}

// withContexts puts each note in a <Context> block before the message's text, on lines of their own.
func withContexts(notes []string, content Content) Content {
	blocks := make([]string, len(notes))
	for i, note := range notes {
		blocks[i] = contextOpen + contextEndTag.ReplaceAllString(note, `<\/$1`) + contextClose
	}
	lead := strings.Join(blocks, "\n")
	if len(content) == 0 {
		return TextContent(lead)
	}
	if allText(content) {
		return TextContent(lead + "\n" + blocksJoined(content))
	}
	return append(TextContent(lead), content.Clone()...)
}

// allText reports whether every block of content is a text block.
func allText(content Content) bool {
	for _, block := range content {
		if ViewOf(block).Type != "text" {
			return false
		}
	}
	return true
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

// tools are the tools the model can call directly, in the Python harness's order: the agent's direct tools, then
// with programmatic tool calling on search_tool_functions and run_typescript, then wait when subagents are
// offered. A programmatic-only tool, and the agents.* functions, are reached inside run_typescript, as
// tools.<group>.<function>.
func (l *loop) tools() []*ToolSpec {
	var tools []*ToolSpec
	for _, tool := range l.configTools() {
		if l.config.Programmatic && tool.ProgrammaticOnly {
			continue
		}
		tools = append(tools, tool)
	}
	tools = append(tools, l.programToolSpecs()...)
	if l.agentsEnabled() {
		tools = append(tools, l.waitTool())
	}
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

// agentsEnabled reports whether the session's tree has subagents: the agents.* functions and wait are offered.
func (l *loop) agentsEnabled() bool {
	return l.config.SubagentsEnabled && (len(l.config.Subagents) > 0 || l.config.GenericSubagents)
}

// subagentsOffered reports whether the session may start children: subagents are on and it is above the tree's
// maximum depth (Python: a session at that depth keeps only send_message).
func (l *loop) subagentsOffered() bool {
	if !l.agentsEnabled() {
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
	// ran is set when the call ran after its checks, hooks and permission let it.
	ran bool
}

// checkCall validates a call the model made: its tool, its arguments as a JSON object, and its input schema. It
// returns the tool's ID, the arguments to record and the refused call's outcome (or nil).
func (l *loop) checkCall(tool *ToolSpec, name string, arguments json.RawMessage) (string, json.RawMessage, *ToolOutcome) {
	if tool == nil {
		outcome := ErrorOutcome(CodeInvalidToolCall, fmt.Sprintf("Unknown tool %q: call one of the tools "+
			"in your tool list.", name))
		return name, jsonOrString(arguments), &outcome
	}
	if tool.ID == subagentWaitID {
		// The harness core checks its built-in wait itself.
		schema, _ := parseJSONNode(tool.InputSchema)
		if root, err := parseJSONNode(arguments); err == nil {
			if issue, failed := checkArguments(schema, root); failed {
				outcome := invalidBuiltinCall(issue.text)
				return tool.ID, arguments, &outcome
			}
			return tool.ID, arguments, nil
		}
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

// runToolCalls runs the calls of one reply as the Python harness does: every call is first opened, in order, with
// the arguments the model wrote (the model reads them as one assistant message); the search_tool_functions calls
// are answered at once; then each other call in order is checked, hooked and permitted, completed, and its result
// opened (a refused call's result completed at once). The permitted calls then run in parallel, and their results
// complete in order. It returns the turn's termination when the calls end it.
func (l *loop) runToolCalls(ctx context.Context, calls []ModelToolCall) *Termination {
	pending := make([]*pendingCall, len(calls))
	opened := make([]int, len(calls))
	results := make([]int, len(calls))
	for i, call := range calls {
		p := &pendingCall{model: call, toolID: call.Name}
		pending[i] = p
		p.tool = l.toolByModelName(call.Name)
		arguments := json.RawMessage(strings.TrimSpace(call.Arguments))
		if len(arguments) == 0 {
			arguments = json.RawMessage("{}")
		}
		if p.searches() {
			p.toolID, p.arguments = SearchToolFunctionsID, arguments
		} else {
			p.toolID, p.arguments, p.outcome = l.checkCall(p.tool, call.Name, arguments)
		}
		opened[i] = l.openCall(p)
	}
	for _, p := range pending {
		if p.searches() {
			l.runSearch(p)
		}
	}
	for i, p := range pending {
		call := p.model
		if p.searches() {
			l.lock()
			results[i] = l.closeCall(p, opened[i], searchKind, true)
			l.unlock()
			continue
		}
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
		if p.outcome == nil {
			p.outcome = l.permit(ctx, p)
		}
		l.lock()
		kind, hidden := p.entryKind()
		results[i] = l.closeCall(p, opened[i], kind, hidden)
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
			outcome := l.runPermitted(ctx, p)
			p.outcome = &outcome
		}()
		p.ran = true
	}
	wg.Wait()

	var failTurn *ProtocolError
	stop := false
	for i, p := range pending {
		outcome := *p.outcome
		if outcome.FailTurn && failTurn == nil {
			failTurn = outcome.Error
		}
		if p.ran {
			l.lock()
			finished := l.session.entries[results[i]]
			l.session.completeEntry(results[i], resultEntry(finished, outcome), finished.Kind == programKind)
			l.unlock()
		}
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

// searches reports whether the call is a search_tool_functions call: Python answers it apart from the other calls,
// without hooks or permission, and shows it as a notice instead of its entries.
func (p *pendingCall) searches() bool { return p.tool != nil && p.tool.ID == SearchToolFunctionsID }

// entryKind is the kind of the call's entries, and whether the history and the events leave them out: a
// run_typescript call and its result are what the model reads, while the history shows the calls its program makes
// (Python's program projection); a search shows as a notice.
func (p *pendingCall) entryKind() (string, bool) {
	switch {
	case p.searches():
		return searchKind, true
	case p.toolID == RunTypescriptID:
		return programKind, true
	}
	return "", false
}

// openCall adds the call's entry with the arguments the model wrote, and returns its index. A search's entry is
// complete at once, since its arguments are final.
func (l *loop) openCall(p *pendingCall) int {
	l.lock()
	defer l.unlock()
	name := p.toolID
	kind, hidden := p.entryKind()
	entry := Entry{ID: l.runtime.idFunc(), TurnID: l.turn.idPtr(), Type: EntryToolCall, ToolCallID: p.model.ID,
		Name: &name, ProviderCallID: p.model.ProviderID, Kind: kind}
	if p.searches() {
		entry.Arguments = jsonOrString(p.arguments)
	}
	index := l.session.openEntry(entry, hidden)
	if !hidden {
		l.session.emit(l.turn.idPtr(), EventToolCallArgumentsDelta, map[string]any{"entry_id": entry.ID,
			"json": p.model.Arguments})
	}
	return index
}

// closeCall completes the call's entry with its final arguments and opens its result, completed at once when the
// call already has its outcome. It returns the result's index; the caller holds the lock.
func (l *loop) closeCall(p *pendingCall, index int, kind string, hidden bool) int {
	entry := l.session.entries[index]
	if !p.searches() {
		entry.Arguments = p.arguments
		l.session.completeEntry(index, entry, hidden)
	}
	result := Entry{ID: l.runtime.idFunc(), TurnID: l.turn.idPtr(), Type: EntryToolResult, ToolCallID: p.model.ID,
		Name: entry.Name, Content: Content{}, ProviderCallID: p.model.ProviderID, Kind: kind}
	if p.outcome != nil {
		result = resultEntry(result, *p.outcome)
	}
	resultIndex := l.session.openEntry(result, hidden)
	if p.outcome != nil {
		l.session.completeEntry(resultIndex, result, hidden)
	}
	return resultIndex
}

// runSearch answers a search_tool_functions call. A valid search gives an info notice (Python's tool discovery
// notice); an invalid one gives none.
func (l *loop) runSearch(p *pendingCall) {
	outcome, summary := l.searchToolFunctions(p.arguments)
	p.outcome = &outcome
	if summary == nil {
		return
	}
	l.lock()
	defer l.unlock()
	l.session.emit(l.turn.idPtr(), EventNotice, map[string]any{"message": searchNotice, "level": "info",
		"source": nil, "details": map[string]any{"mode": summary.mode, "tool_count": summary.toolCount,
			"connector_notice_count": 0}})
}

// resultEntry is the result entry of a call with its outcome.
func resultEntry(entry Entry, outcome ToolOutcome) Entry {
	entry.Content = outcome.Content
	if entry.Content == nil {
		entry.Content = Content{}
	}
	entry.StructuredContent, entry.IsError = outcome.StructuredContent, outcome.IsError
	entry.Meta, entry.Error = outcome.Meta, outcome.Error
	return entry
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
	return l.runPermitted(ctx, p)
}

// runPermitted runs one checked and permitted call, then post_tool_call.
func (l *loop) runPermitted(ctx context.Context, p *pendingCall) ToolOutcome {
	var outcome ToolOutcome
	switch {
	case p.tool.Client:
		outcome = l.clientCall(ctx, p)
	case p.tool.Run != nil:
		outcome = p.tool.Run(ctx, ToolInvocation{SessionID: l.session.id, TurnID: l.turn.id, ToolCallID: p.model.ID,
			Arguments: p.arguments, OpenSignIn: l.signInOpener(p.model.ID), SessionInputs: l.session.sessionInputs})
	default:
		outcome = ErrorOutcome(CodeToolFailed, fmt.Sprintf("Tool %s cannot run here", p.tool.ID))
	}
	if ctx.Err() != nil {
		if errors.Is(context.Cause(ctx), errInterrupted) {
			return ErrorOutcome(CodeToolCallCancelled, msgInterruptRequested)
		}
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
	// The program tools ask nothing themselves: the calls a program makes are decided one by one (Python).
	switch {
	case p.tool.Kind == "builtin" && strings.HasPrefix(p.tool.ID, "agents.list"),
		p.tool.ID == subagentWaitID, p.tool.ID == RunTypescriptID, p.tool.ID == SearchToolFunctionsID:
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
			message = *answer.Reason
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
	return answer, ok
}

// compactIfNeeded summarizes the history when the last model call's tokens (prompt and completion) reached the
// threshold, as the Python harness does: the summary covers the history up to the input that came after the last
// reply, and the last reply with its tool results stays verbatim after it.
func (l *loop) compactIfNeeded(ctx context.Context) error {
	threshold := l.config.AutoCompactThreshold
	if threshold <= 0 {
		threshold = DefaultAutoCompactThreshold
	}
	l.lock()
	end, tail := l.compactionRange()
	due := l.session.lastInput >= int64(threshold) && tail > l.session.compactedAt
	var request *CompletionRequest
	checkpoint := -1
	if due {
		request = &CompletionRequest{ActionID: l.runtime.idFunc(), TurnID: l.turn.id, Purpose: PurposeCompaction,
			Model: l.config.Model, Messages: l.view(end, tail), Metadata: l.metadata(PurposeCompaction, 0)}
		request.Messages = append(request.Messages, Message{Role: RoleUser, Content: TextContent(compactionPrompt)})
		for _, tool := range l.tools() {
			request.Tools = append(request.Tools, FunctionSpec{Name: tool.ModelName, Description: tool.Description,
				Parameters: tool.InputSchema})
		}
		checkpoint = l.session.openEntry(Entry{ID: l.runtime.idFunc(), TurnID: l.turn.idPtr(), Type: EntryCheckpoint},
			false)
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
	var failure error
	for item, err := range provider.Complete(ctx, request) {
		if err != nil {
			failure = err
			break
		}
		builder.add(item)
	}
	l.lock()
	defer l.unlock()
	l.session.completeEntry(checkpoint, l.session.entries[checkpoint], false)
	if failure != nil {
		return failure
	}
	reply := builder.build()
	summary := reply.Text()
	if start := strings.Index(summary, "<summary>"); start >= 0 {
		summary = summary[start+len("<summary>"):]
		if stop := strings.Index(summary, "</summary>"); stop >= 0 {
			summary = summary[:stop]
		}
	}
	users := l.session.previousUsers
	for _, entry := range l.session.entries[l.session.compactedAt:tail] {
		if entry.Type == EntryMessage && entry.Role == RoleUser && entry.Kind == "" {
			users = append(users, entry.Content.Text())
		}
	}
	if len(users) > maxPreviousUsers {
		users = users[len(users)-maxPreviousUsers:]
	}
	l.session.previousUsers = users
	l.session.summary = strings.TrimSpace(summary)
	l.session.compactedAt = tail
	l.session.lastInput = 0
	l.session.base = map[string]string{}
	for key, value := range l.session.instructions {
		l.session.base[key] = value
	}
	l.session.baseOrder = append([]string(nil), l.session.instrOrder...)
	return nil
}

// maxPreviousUsers is how many of the last user messages a compaction keeps verbatim.
const maxPreviousUsers = 5

// compactionRange is the end of the history a compaction summarizes (the input that came after the last reply is
// left out) and the start of the last reply it keeps verbatim; the caller holds the lock.
func (l *loop) compactionRange() (end, tail int) {
	entries := l.session.entries
	last := -1
	for i := len(entries) - 1; i >= l.session.compactedAt; i-- {
		entry := entries[i]
		if entry.Type == EntryToolCall || entry.Type == EntryMessage && entry.Role == RoleAssistant && !entry.Discarded {
			last = i
			break
		}
	}
	if last < 0 {
		return len(entries), l.session.compactedAt
	}
	end = len(entries)
	for i := last + 1; i < len(entries); i++ {
		if entries[i].Type == EntryMessage {
			end = i
			break
		}
	}
	tail = last
	for tail > l.session.compactedAt && entries[tail].Type == EntryToolCall {
		previous := entries[tail-1]
		if previous.Type != EntryToolCall && !(previous.Type == EntryMessage && previous.Role == RoleAssistant) {
			break
		}
		tail--
	}
	return end, tail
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
	// A message sent as the turn ended starts the next turn, so that no message is lost.
	queued := t.queued
	t.queued = nil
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
	if len(queued) > 0 && s.status != SessionTerminated && !rt.closed {
		var contextInput []Content
		var message Content
		for _, item := range queued {
			if isContextMarker(item) {
				contextInput = append(contextInput, item[1:])
			} else {
				message = append(message, item...)
			}
		}
		rt.startTurn(s, message, contextInput, "user", nil, "")
	}
	rt.save(s)
}
