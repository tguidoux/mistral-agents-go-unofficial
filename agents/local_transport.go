package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/agentsinternal"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// localTransport runs sessions in this process on a harness.Runtime (Python transport.local).
type localTransport struct {
	runtime *LocalRuntime
	mu      sync.Mutex
	// configs are the harness configurations of the sessions' agents, by root session.
	configs map[string]*harness.AgentConfig
}

func newLocalTransport(runtime *LocalRuntime) *localTransport {
	return &localTransport{runtime: runtime, configs: map[string]*harness.AgentConfig{}}
}

func (t *localTransport) Backend() string { return "local" }

func (t *localTransport) rt() *harness.Runtime { return t.runtime.harness() }

// config returns the configuration of the session, or nil when this process never ran it.
func (t *localTransport) config(sessionID string) *harness.AgentConfig {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.configs[sessionID]
}

func (t *localTransport) Open(ctx context.Context, agent *Agent, sessionID string) error {
	if t.config(sessionID) != nil {
		return nil
	}
	var cfg *harness.AgentConfig
	if agent != nil {
		assembled, err := agent.assemble()
		if err != nil {
			return err
		}
		cfg = assembled
	}
	info, err := t.rt().Session(sessionID, cfg)
	if err != nil {
		return t.publicError(err, sessionID, "")
	}
	if cfg != nil && info.ParentID == nil {
		t.mu.Lock()
		t.configs[sessionID] = cfg
		t.mu.Unlock()
	}
	return nil
}

func (t *localTransport) StartSession(ctx context.Context, agent *Agent, request StartRequest) (string, string, error) {
	if request.Agent != nil {
		if changed := request.Agent.changedSettings(); len(changed) > 0 {
			return "", "", NewSdkError(fmt.Sprintf("agent= settings %s apply only to a Session of a deployed agent; "+
				"a local Session takes model, reasoning_effort and additional_instructions", strings.Join(changed, ", ")))
		}
	}
	cfg, err := agent.assemble()
	if err != nil {
		return "", "", err
	}
	if request.Agent != nil {
		if err := agent.customizeRoot(cfg, *request.Agent); err != nil {
			return "", "", err
		}
	}
	// Checked before the sources start: a session missing a declared input can never run, so it fails without
	// side effects.
	sessionInputs, err := agent.startInputs(request)
	if err != nil {
		return "", "", err
	}
	leftOut, err := startSources(ctx, cfg)
	if err != nil {
		return "", "", err
	}
	params := harness.StartParams{Config: cfg, IdempotencyKey: request.IdempotencyKey,
		Message: toHarnessContent(request.Message), OutputType: outputType(request.OutputSchema),
		SessionInputs: sessionInputs}
	for _, entry := range request.History {
		imported, err := importEntry(entry)
		if err != nil {
			return "", "", err
		}
		params.History = append(params.History, imported)
	}
	sessionID, turnID, err := t.rt().StartSession(params)
	if err != nil {
		return "", "", t.publicError(err, "", "")
	}
	t.mu.Lock()
	_, known := t.configs[sessionID]
	if !known {
		t.configs[sessionID] = cfg
	}
	t.mu.Unlock()
	if !known {
		t.runtime.telemetry.started(sessionID, cfg.Name)
	}
	if err := t.raiseIfSourcesLeftOut(ctx, sessionID, leftOut); err != nil {
		return "", "", err
	}
	return sessionID, turnID, nil
}

func outputType(schema json.RawMessage) *harness.OutputType {
	if len(schema) == 0 {
		return nil
	}
	return &harness.OutputType{Name: outputTypeName(schema), Schema: schema}
}

// importEntry turns an imported history entry into a harness entry.
func importEntry(entry HistoryImportEntry) (harness.Entry, error) {
	switch e := entry.(type) {
	case HistoryImportMessage:
		if err := e.Validate(); err != nil {
			return harness.Entry{}, err
		}
		role := e.Role
		if role == "system" {
			role = harness.RoleContext
		}
		return harness.Entry{Type: harness.EntryMessage, Role: role, Content: toHarnessContent(e.Content),
			Kind: map[bool]string{true: "input"}[role == harness.RoleContext]}, nil
	case HistoryImportToolCall:
		name := e.Name
		return harness.Entry{Type: harness.EntryToolCall, ToolCallID: e.ToolCallID, Name: &name,
			Arguments: e.Arguments}, nil
	case HistoryImportToolResult:
		if err := e.Validate(); err != nil {
			return harness.Entry{}, err
		}
		content := harness.TextContent(string(e.Result))
		var text string
		if json.Unmarshal(e.Result, &text) == nil {
			content = harness.TextContent(text)
		}
		result := harness.Entry{Type: harness.EntryToolResult, ToolCallID: e.ToolCallID, Name: e.Name,
			Content: content, StructuredContent: e.Result}
		if e.Error != nil {
			result.IsError = true
			result.Content = harness.TextContent(e.Error.Message)
			result.StructuredContent = nil
		}
		return result, nil
	}
	return harness.Entry{}, NewUnsupportedSessionProcedureError("start_session", "local",
		fmt.Sprintf("the local runtime does not import %T history entries", entry))
}

func (t *localTransport) StartTurn(ctx context.Context, sessionID string, content ContentBlocks, key string,
	schema json.RawMessage) (string, *Busy, error) {
	turnID, err := t.rt().StartTurn(sessionID, t.config(sessionID), toHarnessContent(content), key, outputType(schema))
	if procedure := harness.AsError(err); procedure != nil && procedure.Code == harness.ErrBusy {
		return "", &Busy{SessionID: sessionID, ActiveTurnID: procedure.ActiveTurnID}, nil
	}
	if err != nil {
		return "", nil, t.publicError(err, sessionID, "start_turn")
	}
	return turnID, nil, nil
}

func (t *localTransport) SendMessage(ctx context.Context, sessionID string, content ContentBlocks, contextText *string,
	key string) (string, bool, error) {
	var contexts []harness.Content
	if contextText != nil {
		contexts = append(contexts, harness.TextContent(*contextText))
	}
	turnID, started, err := t.rt().SendMessage(sessionID, t.config(sessionID), toHarnessContent(content), contexts, key)
	if err != nil {
		return "", false, t.publicError(err, sessionID, "send_message")
	}
	return turnID, started, nil
}

func conflict(sessionID, turnID, active string) *TurnConflict {
	c := &TurnConflict{SessionID: sessionID, ExpectedTurnID: turnID}
	if active != "" {
		c.ActiveTurnID = &active
	}
	return c
}

func (t *localTransport) Steer(ctx context.Context, sessionID, turnID string, content ContentBlocks) (*TurnConflict, error) {
	ok, active, err := t.rt().Steer(sessionID, turnID, toHarnessContent(content))
	if err != nil {
		return nil, t.publicError(err, sessionID, "steer")
	}
	if !ok {
		return conflict(sessionID, turnID, active), nil
	}
	return nil, nil
}

func (t *localTransport) Interrupt(ctx context.Context, sessionID, turnID string) (*TurnConflict, error) {
	ok, active, err := t.rt().Interrupt(sessionID, turnID)
	if err != nil {
		return nil, t.publicError(err, sessionID, "interrupt")
	}
	if !ok {
		return conflict(sessionID, turnID, active), nil
	}
	return nil, nil
}

func (t *localTransport) Cancel(ctx context.Context, sessionID string) error {
	err := t.rt().Cancel(sessionID)
	if procedure := harness.AsError(err); procedure != nil && procedure.Code == harness.ErrUnsupported {
		return NewUnsupportedSessionProcedureError("cancel", "local", "a subagent cannot be cancelled on its own: "+
			"cancel its root session")
	}
	return t.publicError(err, sessionID, "cancel")
}

func (t *localTransport) Answer(ctx context.Context, sessionID, callbackID string, answer any) (AnswerOutcome, error) {
	callbackID, err := CanonicalCallbackID(callbackID)
	if err != nil {
		return nil, err
	}
	open, found, err := t.Callback(ctx, sessionID, callbackID)
	if err != nil {
		return nil, err
	}
	var wire harness.CallbackAnswer
	if found {
		wire, err = callbackAnswer(open, answer)
		if err != nil {
			return nil, err
		}
	}
	outcome, err := t.rt().Answer(sessionID, callbackID, wire)
	if err != nil {
		return nil, t.publicError(err, sessionID, "answer")
	}
	switch outcome {
	case harness.AnswerAnswered:
		answered := Answered{SessionID: open.Header().SessionID, CallbackID: callbackID}
		if approval, ok := answer.(ApprovalAnswer); ok {
			answered.Answer = approval
		}
		return answered, nil
	case harness.AnswerAlreadySettled:
		return AlreadySettled{SessionID: sessionID, CallbackID: callbackID}, nil
	}
	return NotFound{SessionID: sessionID, CallbackID: callbackID}, nil
}

// callbackAnswer checks answer against the callback's kind and builds its wire answer.
func callbackAnswer(open OpenCallback, answer any) (harness.CallbackAnswer, error) {
	if err := CheckCallbackAnswer(open, answer); err != nil {
		return harness.CallbackAnswer{}, err
	}
	switch a := answer.(type) {
	case AllowApproval:
		scope := string(a.Scope)
		if scope == "" {
			scope = string(ApprovalScopeOnce)
		}
		return harness.CallbackAnswer{Decision: harness.DecisionAllow, Scope: scope}, nil
	case DenyApproval:
		return harness.CallbackAnswer{Decision: harness.DecisionDeny, Reason: a.Reason}, nil
	case SignInAnswer:
		return harness.CallbackAnswer{Connected: a.Connected, Denied: a.Denied}, nil
	}
	result, err := toToolOutcome(answer)
	if err != nil {
		return harness.CallbackAnswer{}, err
	}
	return harness.CallbackAnswer{Result: &result}, nil
}

func (t *localTransport) Callback(ctx context.Context, sessionID, callbackID string) (OpenCallback, bool, error) {
	turnID, err := t.rt().LastTurn(sessionID)
	if err != nil {
		return nil, false, t.publicError(err, sessionID, "")
	}
	if turnID == "" {
		return nil, false, nil
	}
	read, err := t.rt().ReadTurn(sessionID, turnID, nil)
	if err != nil {
		return nil, false, t.publicError(err, sessionID, turnID)
	}
	for _, callback := range read.Callbacks {
		if callback.ID == callbackID {
			open, err := toOpenCallback(callback)
			return open, err == nil, err
		}
	}
	// A callback of another, older turn of a subagent: look through the tree.
	children, err := t.rt().Subagents(sessionID)
	if err != nil {
		return nil, false, nil
	}
	for _, child := range children {
		if open, ok, err := t.Callback(ctx, child.ID, callbackID); err == nil && ok {
			return open, true, nil
		}
	}
	return nil, false, nil
}

func (t *localTransport) UpsertInstructions(ctx context.Context, sessionID, key, content, idempotencyKey string) error {
	err := t.rt().UpsertInstructions(sessionID, t.config(sessionID), key, content, idempotencyKey)
	return t.publicError(err, sessionID, "upsert_instructions")
}

func (t *localTransport) DeleteInstructions(ctx context.Context, sessionID, key, idempotencyKey string) error {
	err := t.rt().DeleteInstructions(sessionID, t.config(sessionID), key, idempotencyKey)
	return t.publicError(err, sessionID, "delete_instructions")
}

func (t *localTransport) ReadTurn(ctx context.Context, sessionID, turnID string) (TurnState, error) {
	read, err := t.rt().ReadTurn(sessionID, turnID, t.config(sessionID))
	if err != nil {
		return nil, t.publicError(err, sessionID, turnID)
	}
	return turnState(read)
}

func (t *localTransport) LastTurn(ctx context.Context, sessionID string) (string, error) {
	id, err := t.rt().LastTurn(sessionID)
	return id, t.publicError(err, sessionID, "")
}

func (t *localTransport) ReadEvents(ctx context.Context, sessionID, after string) ([]Event, bool, error) {
	position, err := localPosition(sessionID, after)
	if err != nil {
		return nil, false, err
	}
	events, ended, _, err := t.rt().Events(sessionID, position, t.config(sessionID))
	if procedure := harness.AsError(err); procedure != nil && procedure.Code == harness.ErrInvalidCursor {
		return nil, false, NewInvalidCursorError(fmt.Sprintf("after=%s is not an event cursor of session %s: pass "+
			"a cursor this session gave, or after=None", pyfmt.Repr(after), sessionID), &after)
	}
	if err != nil {
		return nil, false, t.publicError(err, sessionID, "")
	}
	out := make([]Event, 0, len(events))
	for _, event := range events {
		decoded, err := t.publicEvent(event)
		if err != nil {
			return nil, false, err
		}
		out = append(out, decoded)
	}
	return out, ended, nil
}

// publicEvent decodes a harness event; a TurnEnded carries the turn's record.
func (t *localTransport) publicEvent(event harness.Event) (Event, error) {
	if event.Type == harness.EventTurnEnded && event.TurnID != nil {
		header := EventHeader{ID: event.ID, SessionID: event.SessionID, TurnID: event.TurnID}
		read, err := t.rt().ReadTurn(event.SessionID, *event.TurnID, nil)
		if err != nil {
			return nil, t.publicError(err, event.SessionID, *event.TurnID)
		}
		state, err := turnState(read)
		if err != nil {
			return nil, err
		}
		return TurnEnded{EventHeader: header, State: state}, nil
	}
	if event.Type == harness.EventCallbackOpened {
		raw, _ := json.Marshal(event.Fields["callback"])
		var callback harness.Callback
		if err := json.Unmarshal(raw, &callback); err == nil {
			open, err := toOpenCallback(callback)
			if err != nil {
				return nil, err
			}
			return CallbackOpened{EventHeader: EventHeader{ID: event.ID, SessionID: event.SessionID,
				TurnID: event.TurnID}, Callback: open}, nil
		}
	}
	encoded, err := json.Marshal(event)
	if err != nil {
		return nil, err
	}
	return DecodeEvent(encoded)
}

// localPosition is the number of a cursor of the session: "" and "local:0" are the start.
func localPosition(sessionID, cursor string) (int64, error) {
	if cursor == "" || cursor == "local:0" {
		return 0, nil
	}
	invalid := func(reason string) error {
		return NewInvalidCursorError(fmt.Sprintf("after=%s %s: pass a cursor this session gave, or after=None",
			pyfmt.Repr(cursor), reason), &cursor)
	}
	rest, ok := strings.CutPrefix(cursor, "local:")
	if !ok {
		return 0, invalid(fmt.Sprintf("is not an event cursor of session %s", sessionID))
	}
	owner, number, found := strings.Cut(rest, ":")
	if !found {
		number, owner = owner, sessionID
	}
	if owner != sessionID {
		return 0, invalid(fmt.Sprintf("is a cursor of session %s, not of %s", owner, sessionID))
	}
	n, err := strconv.ParseInt(number, 10, 64)
	if err != nil || n < 0 {
		return 0, invalid(fmt.Sprintf("is not an event cursor of session %s", sessionID))
	}
	return n, nil
}

func (t *localTransport) Watch(ctx context.Context, sessionID string) (<-chan struct{}, error) {
	return t.rt().Changed(), nil
}

func (t *localTransport) Subagents(ctx context.Context, sessionID string) ([]SessionInfo, error) {
	infos, err := t.rt().Subagents(sessionID)
	if err != nil {
		return nil, t.publicError(err, sessionID, "")
	}
	return publicInfos(infos)
}

// subagentLinks returns the path, name and configuration of each direct subagent of sessionID.
func (t *localTransport) subagentLinks(sessionID string) (map[string]agentsinternal.SubagentLink, error) {
	infos, err := t.rt().Subagents(sessionID)
	if err != nil {
		return nil, t.publicError(err, sessionID, "")
	}
	links := make(map[string]agentsinternal.SubagentLink, len(infos))
	for _, info := range infos {
		links[info.ID] = agentsinternal.SubagentLink{AgentPath: info.AgentPath, Name: info.Name,
			ConfigName: info.ConfigName}
	}
	return links, nil
}

func (t *localTransport) SessionInfo(ctx context.Context, sessionID string) (SessionInfo, error) {
	info, err := t.rt().Session(sessionID, t.config(sessionID))
	if err != nil {
		return SessionInfo{}, t.publicError(err, sessionID, "")
	}
	return publicInfo(info)
}

func (t *localTransport) ListSessions(ctx context.Context, params ListSessionsParams) ([]SessionInfo, error) {
	infos, err := t.rt().ListSessions(harness.ListParams{Scope: string(params.Scope), Root: params.Root,
		Parent: params.Parent, Status: string(params.Status), Limit: params.Limit})
	if procedure := harness.AsError(err); procedure != nil && procedure.Code == harness.ErrSessionNotFound {
		if strings.Contains(procedure.Message, "subagent, not a tree root") {
			return nil, &SessionNotFoundError{AgentsError: AgentsError{Message: procedure.Message},
				SessionID: procedure.SessionID}
		}
		return nil, NewLocalSessionNotFoundError(procedure.SessionID, "it is not a session of this local runtime")
	}
	if procedure := harness.AsError(err); procedure != nil {
		return nil, NewSdkError(procedure.Message)
	}
	return publicInfos(infos)
}

func (t *localTransport) History(ctx context.Context, sessionID string) ([]Entry, error) {
	entries, err := t.rt().History(sessionID)
	if err != nil {
		return nil, t.publicError(err, sessionID, "")
	}
	return publicEntries(entries)
}

func publicInfos(infos []harness.SessionInfo) ([]SessionInfo, error) {
	out := make([]SessionInfo, 0, len(infos))
	for _, info := range infos {
		public, err := publicInfo(info)
		if err != nil {
			return nil, err
		}
		out = append(out, public)
	}
	return out, nil
}

func publicInfo(info harness.SessionInfo) (SessionInfo, error) {
	created, _ := time.Parse(time.RFC3339Nano, info.CreatedAt)
	updated, _ := time.Parse(time.RFC3339Nano, info.UpdatedAt)
	public := SessionInfo{ID: info.ID, ParentID: info.ParentID, RootID: info.RootID, Title: info.Title,
		Status: SessionStatus(info.Status), CreatedAt: created, UpdatedAt: updated}
	if term := info.Termination; term != nil {
		switch term.Outcome {
		case harness.OutcomeCompleted:
			var stop *StopReason
			if term.StopReason != nil {
				reason := StopReason(*term.StopReason)
				stop = &reason
			}
			public.Termination = CompletedTermination{StopReason: stop}
		case harness.OutcomeCancelled:
			public.Termination = CancelledTermination{Cause: term.Cause}
		case harness.OutcomeFailed:
			public.Termination = FailedTermination{Error: protocolError(term.Error)}
		}
	}
	return public, nil
}

func publicEntries(entries []harness.Entry) ([]Entry, error) {
	out := make([]Entry, 0, len(entries))
	for _, entry := range entries {
		encoded, err := json.Marshal(entry)
		if err != nil {
			return nil, err
		}
		decoded, err := DecodeEntry(encoded)
		if err != nil {
			return nil, err
		}
		out = append(out, decoded)
	}
	return out, nil
}

func protocolError(err *harness.ProtocolError) ProtocolError {
	if err == nil {
		return ProtocolError{Message: "the turn failed"}
	}
	out := ProtocolError{Message: err.Message, Retryable: err.Retryable, Details: err.Details}
	if err.Code != "" {
		code := err.Code
		out.Code = &code
	}
	return out
}

// toOpenCallback is the record of a harness callback.
func toOpenCallback(callback harness.Callback) (OpenCallback, error) {
	header := CallbackHeader{ID: callback.ID, SessionID: callback.SessionID, TurnID: callback.TurnID,
		Kind: callback.Kind, Title: callback.Title}
	switch callback.Kind {
	case harness.CallbackApproval:
		request := ApprovalRequest{}
		if r := callback.Request; r != nil {
			request.Title, request.Input, request.Hook = r.Title, r.Input, r.Hook
			request.Tool = ApprovalTool{ID: r.Tool.ID, Name: r.Tool.Name, Kind: ApprovalToolKind(r.Tool.Kind),
				Description: r.Tool.Description, InputSchema: r.Tool.InputSchema, OutputSchema: r.Tool.OutputSchema,
				Annotations: DefaultToolAnnotations()}
			if len(r.Tool.Annotations) > 0 {
				_ = json.Unmarshal(r.Tool.Annotations, &request.Tool.Annotations)
			}
		}
		return OpenApproval{CallbackHeader: header, Request: request}, nil
	case harness.CallbackSignIn:
		var requests []SignInRequest
		for _, r := range callback.Requests {
			requests = append(requests, SignInRequest{Source: SignInSource(r.Source), ID: r.ID, Name: r.Name,
				Mode: SignInMode(r.Mode)})
		}
		return OpenSignIn{CallbackHeader: header, Requests: requests}, nil
	case harness.CallbackClientTool:
		call := ClientToolCall{}
		if callback.Call != nil {
			call = ClientToolCall{Name: callback.Call.Name, Arguments: callback.Call.Arguments}
		}
		return OpenClientToolCall{CallbackHeader: header, Call: call}, nil
	}
	return UnknownOpenCallback{CallbackHeader: header}, nil
}

// turnState is the record of a turn read (Python client.turn_reads._turn_record).
func turnState(read harness.TurnRead) (TurnState, error) {
	record := TurnRecord{SessionID: read.SessionID, TurnID: read.TurnID, Cursor: read.Cursor}
	textOf := func(term *harness.Termination) *string {
		if text, ok := harness.TurnText(term, read.Entries); ok {
			return &text
		}
		return nil
	}
	term := read.Termination
	if read.Status != harness.TurnTerminated || term == nil {
		record.Text = textOf(nil)
		if len(read.Callbacks) > 0 {
			callbacks := make([]OpenCallback, 0, len(read.Callbacks))
			for _, callback := range read.Callbacks {
				open, err := toOpenCallback(callback)
				if err != nil {
					return nil, err
				}
				callbacks = append(callbacks, open)
			}
			return Blocked{TurnRecord: record, Callbacks: callbacks}, nil
		}
		return Running{TurnRecord: record}, nil
	}
	switch term.Outcome {
	case harness.OutcomeCompleted:
		record.Text = textOf(term)
		completed := Completed{TurnRecord: record}
		if term.StopReason != nil {
			reason := StopReason(*term.StopReason)
			completed.StopReason = &reason
		}
		for _, call := range harness.TurnToolCalls(read.Entries) {
			completed.ToolCalls = append(completed.ToolCalls, ToolCall{Name: stringOr(call.Name, ""),
				Arguments: call.Arguments})
		}
		text := ""
		if record.Text != nil {
			text = *record.Text
		}
		// Python: without an output type the output is the text, also when the turn stopped early; with one,
		// it is the parsed text of a turn that completed, and none otherwise.
		switch {
		case read.OutputType == nil:
			completed.Output, _ = json.Marshal(text)
		case term.InvalidOutput != nil:
			completed.InvalidOutput = &InvalidOutput{Raw: rawText(text), Error: *term.InvalidOutput}
		case completed.StopReason == nil:
			completed.Output = json.RawMessage(text)
		}
		return completed, nil
	case harness.OutcomeCancelled:
		record.Text = textOf(term)
		cause := harness.CauseInterrupted
		if term.Cause != nil {
			cause = *term.Cause
		}
		return Interrupted{TurnRecord: record, Cause: cause}, nil
	case harness.OutcomeFailed:
		record.Text = textOf(nil)
		return Failed{TurnRecord: record, Error: protocolError(term.Error)}, nil
	}
	return UnknownOutcome{TurnRecord: record, Outcome: term.Outcome}, nil
}

// rawText is the text as a JSON string (Python InvalidOutput.raw is the text).
func rawText(text string) json.RawMessage {
	encoded, _ := json.Marshal(text)
	return encoded
}

// publicError turns a harness procedure error into the SDK's error of the same meaning.
func (t *localTransport) publicError(err error, sessionID, detail string) error {
	if err == nil {
		return nil
	}
	procedure := harness.AsError(err)
	if procedure == nil {
		// The SDK's own errors and the caller's context pass as they are; an internal error of the runtime is
		// wrapped so errors.Is(err, ErrAgents) holds (Python as_agents_error).
		if errors.Is(err, ErrAgents) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return &AgentsError{Message: err.Error(), Err: err}
	}
	switch procedure.Code {
	case harness.ErrSessionNotFound:
		return NewLocalSessionNotFoundError(procedure.SessionID, "it is not a session of this local runtime")
	case harness.ErrRuntimeClosed:
		return NewSessionTerminatedError("The local runtime is closed: its sessions have ended")
	case harness.ErrSessionTerminated:
		return NewSessionTerminatedError(procedure.Message)
	case harness.ErrTurnNotFound:
		return NewTurnNotFoundError(procedure.SessionID, procedure.TurnID)
	case harness.ErrUnsupported:
		return NewUnsupportedSessionProcedureError(procedure.Message, "local", "a subagent's session takes no "+
			"command: message or steer its parent, and cancel its root session")
	case harness.ErrConfigMismatch:
		return NewSessionConfigMismatchError(procedure.SessionID)
	case harness.ErrBusy:
		return NewSessionBusyError(procedure.Message, 0)
	}
	return NewSdkError(procedure.Message)
}
