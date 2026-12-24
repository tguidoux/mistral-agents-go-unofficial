package harness

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// Runtime is the in-process session host (Python LocalSessionManager behind the local transport): it keeps every
// session of the process, runs their turns, and answers the session procedures.
type Runtime struct {
	mu       sync.Mutex
	changed  chan struct{}
	sessions map[string]*session
	order    []string
	// startKeys maps a start's idempotency key to its session.
	startKeys map[string]string
	closed    bool

	journals    JournalFactory
	eventLogDir string
	nowFunc     func() time.Time
	idFunc      func() string
	// ApprovalTimeout bounds an open approval or sign-in; zero for DefaultApprovalTimeout.
	approvalTimeout time.Duration
	// programTimeout bounds each run_typescript program.
	programTimeout time.Duration
	// observeModelCall sees each model attempt, or nil.
	observeModelCall func(ModelCall)

	wg sync.WaitGroup
}

// RuntimeOptions configure a Runtime.
type RuntimeOptions struct {
	// Journals saves each root session; nil saves none.
	Journals JournalFactory
	// EventLogDir appends each event to <dir>/<session id>/events.jsonl; "" writes none.
	EventLogDir string
	// Now and NewID make times and IDs deterministic in tests.
	Now   func() time.Time
	NewID func() string
	// ApprovalTimeout bounds an open approval; zero for an hour.
	ApprovalTimeout time.Duration
	// ProgramTimeout bounds each run_typescript program; zero for 60 seconds.
	ProgramTimeout time.Duration
	// ObserveModelCall sees each model attempt the runtime makes, as it ends; nil observes none. A host that
	// reports a Session's token usage installs it (the worker's usage telemetry).
	ObserveModelCall func(ModelCall)
}

// ModelCall is one model attempt the runtime made (Python ModelAttemptFinished).
type ModelCall struct {
	SessionID string
	TurnID    string
	// ActionID names the model call.
	ActionID string
	Model    string
	// Purpose is "agent" or "compaction".
	Purpose string
	// Status is "success", "error" or "cancelled".
	Status string
	// ErrorType is the completion failure's kind, or "".
	ErrorType string
	// Duration is how long the attempt took.
	Duration time.Duration
	// Usage is what the provider reported; nil when it reported none.
	Usage *Usage
	// StopReason is the reply's finish reason, "error" for a failed attempt, or "" when it was cut off.
	StopReason string
	// StatusCode is the provider's HTTP status of a failed attempt, or 0.
	StatusCode int
	// TimeToFirstToken is how long the first stream item took; nil when none came.
	TimeToFirstToken *time.Duration
	// EmptyReply says the attempt completed with neither visible text nor a tool call.
	EmptyReply bool
	// Provider is the provider's completion config type, or "" when it names none.
	Provider string
	// HistoryMode is the completion history mode the call ran with (Python completion_history_mode).
	HistoryMode string
}

// NewRuntime returns an empty runtime.
func NewRuntime(options RuntimeOptions) *Runtime {
	rt := &Runtime{changed: make(chan struct{}), sessions: map[string]*session{}, startKeys: map[string]string{},
		journals: options.Journals, eventLogDir: options.EventLogDir, nowFunc: options.Now, idFunc: options.NewID,
		approvalTimeout: options.ApprovalTimeout, programTimeout: options.ProgramTimeout,
		observeModelCall: options.ObserveModelCall}
	if rt.nowFunc == nil {
		rt.nowFunc = time.Now
	}
	if rt.idFunc == nil {
		rt.idFunc = newID
	}
	if rt.approvalTimeout <= 0 {
		rt.approvalTimeout = DefaultApprovalTimeout
	}
	return rt
}

func (rt *Runtime) now() time.Time { return rt.nowFunc() }

// reportModelCall reports one model attempt to the runtime's observer, when it holds one.
func (rt *Runtime) reportModelCall(call ModelCall) {
	if rt.observeModelCall != nil {
		rt.observeModelCall(call)
	}
}

func newID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}

// broadcast wakes every waiter; the caller holds the lock.
func (rt *Runtime) broadcast() {
	close(rt.changed)
	rt.changed = make(chan struct{})
}

// The error codes of the procedures.
const (
	ErrSessionNotFound    = "session_not_found"
	ErrSessionTerminated  = "session_terminated"
	ErrTurnNotFound       = "turn_not_found"
	ErrBusy               = "session_busy"
	ErrUnsupported        = "unsupported_procedure"
	ErrInvalidArgument    = "invalid_argument"
	ErrConfigMismatch     = "config_mismatch"
	ErrRuntimeClosed      = "runtime_closed"
	ErrChildLimit         = "child_turn_limit"
	ErrInvalidCursor      = "invalid_cursor"
	ErrInstructionsRefuse = "instructions_rejected"
)

// Error is a refused procedure.
type Error struct {
	Code         string
	Message      string
	SessionID    string
	TurnID       string
	ActiveTurnID string
}

func (e *Error) Error() string { return e.Message }

// AsError returns err as an *Error, or nil.
func AsError(err error) *Error {
	var procedure *Error
	if errors.As(err, &procedure) {
		return procedure
	}
	return nil
}

func notFound(id string) *Error {
	return &Error{Code: ErrSessionNotFound, SessionID: id, Message: fmt.Sprintf("Session %s was not found", id)}
}

// lookup returns the session, reopening it from its journal; the caller holds the lock.
func (rt *Runtime) lookup(id string, cfg *AgentConfig) (*session, error) {
	if rt.closed {
		return nil, &Error{Code: ErrRuntimeClosed, SessionID: id, Message: "The local runtime is closed"}
	}
	if s, ok := rt.sessions[id]; ok {
		return s, nil
	}
	if cfg != nil && rt.journals != nil {
		s, err := rt.reopen(id, cfg)
		if err != nil {
			return nil, err
		}
		if s != nil {
			return s, nil
		}
	}
	return nil, notFound(id)
}

// StartParams start a session.
type StartParams struct {
	Config         *AgentConfig
	IdempotencyKey string
	// History seeds the session's history.
	History []Entry
	// Message starts a first turn when it is not empty.
	Message    Content
	OutputType *OutputType
	// SessionInputs are the session's inputs by input ID, fixed for the session tree's lifetime.
	SessionInputs map[string]json.RawMessage
}

// StartSession starts a session, and its first turn when params name a message. It returns the session's ID and the
// first turn's, or "".
func (rt *Runtime) StartSession(params StartParams) (string, string, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.closed {
		return "", "", &Error{Code: ErrRuntimeClosed, Message: "The local runtime is closed"}
	}
	if params.IdempotencyKey != "" {
		if id, ok := rt.startKeys[params.IdempotencyKey]; ok {
			s := rt.sessions[id]
			first := ""
			if s != nil && len(s.turns) > 0 {
				first = s.turns[0].id
			}
			return id, first, nil
		}
	}
	s := rt.newSession(params.Config, nil, "/root", "root", 0)
	s.sessionInputs = params.SessionInputs
	for _, entry := range params.History {
		entry.ID = rt.idFunc()
		entry.TurnID = nil
		s.addEntry(entry, false)
	}
	if params.IdempotencyKey != "" {
		rt.startKeys[params.IdempotencyKey] = s.id
	}
	turnID := ""
	if !params.Message.IsBlank() {
		t := rt.startTurn(s, params.Message, nil, "user", params.OutputType, params.IdempotencyKey)
		turnID = t.id
	}
	rt.save(s)
	return s.id, turnID, nil
}

// ReopenSession restores a Session a host carries across its own runs (the worker's Continue-As-New and a
// revived run): it opens a Session under sessionID with history as its conversation and no event emitted for
// it, so the host does not publish the restored entries again. A Session the runtime already holds under
// sessionID is returned as it is. sessionInputs are the Session's, fixed for its lifetime.
func (rt *Runtime) ReopenSession(sessionID string, cfg *AgentConfig, history []Entry,
	sessionInputs map[string]json.RawMessage) (string, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rt.closed {
		return "", &Error{Code: ErrRuntimeClosed, Message: "The local runtime is closed"}
	}
	if s, ok := rt.sessions[sessionID]; ok {
		return s.id, nil
	}
	s := rt.newSession(cfg, nil, "/root", "root", 0)
	delete(rt.sessions, s.id)
	rt.order = rt.order[:len(rt.order)-1]
	s.id = sessionID
	s.rootID = sessionID
	s.sessionInputs = sessionInputs
	rt.sessions[sessionID] = s
	rt.order = append(rt.order, sessionID)
	for _, entry := range history {
		entry.ID = rt.idFunc()
		entry.TurnID = nil
		s.entries = append(s.entries, entry)
	}
	rt.save(s)
	return s.id, nil
}

func (rt *Runtime) newSession(cfg *AgentConfig, parent *session, path, name string, depth int) *session {
	now := rt.now()
	s := &session{rt: rt, id: rt.idFunc(), cfg: cfg, status: SessionWaiting, createdAt: now, updatedAt: now,
		callbacks: map[string]*callback{}, approved: map[string]bool{}, idempotency: map[string]string{},
		instructionKeys: map[string]bool{}, childResults: map[string]string{}, path: path, name: name, depth: depth,
		instructions: map[string]string{}, base: map[string]string{}}
	if parent == nil {
		s.rootID = s.id
		for _, key := range cfg.KeyedOrder {
			s.instructions[key] = cfg.KeyedInstructions[key]
			s.base[key] = cfg.KeyedInstructions[key]
		}
		s.instrOrder = slices.Clone(cfg.KeyedOrder)
		s.baseOrder = slices.Clone(cfg.KeyedOrder)
	} else {
		parentID := parent.id
		s.parentID = &parentID
		s.rootID = parent.rootID
		s.sessionInputs = parent.sessionInputs
		parent.children = append(parent.children, s)
	}
	rt.sessions[s.id] = s
	rt.order = append(rt.order, s.id)
	return s
}

// startTurn starts a turn and its loop; the caller holds the lock.
func (rt *Runtime) startTurn(s *session, message Content, contextInput []Content, kind string, output *OutputType,
	key string) *turn {
	return rt.startTurnID(s, rt.idFunc(), message, contextInput, kind, output, key)
}

// startTurnID is startTurn under a caller-chosen id.
func (rt *Runtime) startTurnID(s *session, id string, message Content, contextInput []Content, kind string,
	output *OutputType, key string) *turn {
	if output == nil {
		output = s.cfg.OutputType
	}
	t := &turn{s: s, id: id, status: TurnRunning, inputKind: kind, outputType: output, idempotencyKey: key,
		startedAt: rt.now(), done: make(chan struct{})}
	t.startSeq = s.seq
	if key != "" {
		s.idempotency[key] = t.id
	}
	s.turns = append(s.turns, t)
	s.activeTurn = t
	// The turn's input comes first, then its start (Python: the user message's entry, TurnStarted, then the
	// session running).
	for _, c := range contextInput {
		s.addEntry(Entry{ID: rt.idFunc(), TurnID: t.idPtr(), Type: EntryMessage, Role: RoleContext, Kind: "input",
			Content: c.Clone()}, false)
	}
	// Agent messages that waited for this turn come before its input (Python).
	for _, pending := range s.pendingMessages {
		s.addEntry(Entry{ID: rt.idFunc(), TurnID: t.idPtr(), Type: EntryMessage, Role: RoleUser, Content: pending},
			false)
	}
	s.pendingMessages = nil
	if message != nil {
		s.addEntry(Entry{ID: rt.idFunc(), TurnID: t.idPtr(), Type: EntryMessage, Role: RoleUser, Content: message.Clone()},
			false)
	}
	s.status = SessionRunning
	s.emit(t.idPtr(), EventTurnStarted, map[string]any{})
	s.emit(nil, EventSessionUpdated, map[string]any{"status": s.status, "title": s.title, "archived": false})
	ctx, cancel := context.WithCancelCause(context.Background())
	t.cancel = cancel
	rt.wg.Add(1)
	go func() {
		defer rt.wg.Done()
		rt.runTurn(ctx, t, message.Clone(), contextInput)
	}()
	return t
}

// StartTurn starts a turn, or returns a Busy *Error naming the active turn. The same idempotency key returns the
// turn it started.
func (rt *Runtime) StartTurn(sessionID string, cfg *AgentConfig, message Content, key string, output *OutputType) (string, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	s, err := rt.command(sessionID, cfg, "start_turn")
	if err != nil {
		return "", err
	}
	if id, ok := s.idempotency[key]; ok && key != "" {
		return id, nil
	}
	if s.activeTurn != nil {
		return "", &Error{Code: ErrBusy, SessionID: s.id, ActiveTurnID: s.activeTurn.id,
			Message: fmt.Sprintf("Session %s is running turn %s", s.id, s.activeTurn.id)}
	}
	t := rt.startTurn(s, message, nil, "user", output, key)
	rt.save(s)
	return t.id, nil
}

// StartTurnNamed starts a turn under the caller's id, for a host that names the Turn before it runs (the worker's
// Workflow names it after the command that started it). It refuses a running turn as StartTurn does.
func (rt *Runtime) StartTurnNamed(sessionID string, cfg *AgentConfig, turnID string, message Content, contextInput []Content,
	key string, output *OutputType) (string, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	s, err := rt.command(sessionID, cfg, "start_turn")
	if err != nil {
		return "", err
	}
	if key != "" {
		if id, ok := s.idempotency[key]; ok {
			return id, nil
		}
	}
	if s.activeTurn != nil {
		return "", &Error{Code: ErrBusy, SessionID: s.id, ActiveTurnID: s.activeTurn.id,
			Message: fmt.Sprintf("Session %s is running turn %s", s.id, s.activeTurn.id)}
	}
	if s.turnByID(turnID) != nil {
		return "", &Error{Code: ErrInvalidArgument, SessionID: s.id, TurnID: turnID,
			Message: fmt.Sprintf("Session %s already has a turn %s", s.id, turnID)}
	}
	t := rt.startTurnID(s, turnID, message, contextInput, "user", output, key)
	rt.save(s)
	return t.id, nil
}

// SendMessage starts a turn, or adds the message to the running one: started says which.
func (rt *Runtime) SendMessage(sessionID string, cfg *AgentConfig, message Content, contextInput []Content, key string) (string, bool, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	s, err := rt.command(sessionID, cfg, "send_message")
	if err != nil {
		return "", false, err
	}
	if id, ok := s.idempotency[key]; ok && key != "" {
		return id, false, nil
	}
	if t := s.activeTurn; t != nil {
		if t.ending {
			t.queued = append(t.queued, message.Clone())
			for _, c := range contextInput {
				t.queued = append(t.queued, contextMarker(c))
			}
		} else {
			for _, c := range contextInput {
				s.steerTurn(t, contextMarker(c))
			}
			s.steerTurn(t, message)
		}
		if key != "" {
			s.idempotency[key] = t.id
		}
		rt.broadcast()
		return t.id, false, nil
	}
	t := rt.startTurn(s, message, contextInput, "user", nil, key)
	rt.save(s)
	return t.id, true, nil
}

// contextMarker wraps context content so the loop adds it as a context message.
func contextMarker(content Content) Content {
	return append(Content{TextBlock(contextPrefix)}, content...)
}

const contextPrefix = "\x00context"

func isContextMarker(content Content) bool {
	if len(content) == 0 {
		return false
	}
	text := ViewOf(content[0]).Text
	return text != nil && *text == contextPrefix
}

// command returns a session that takes commands; the caller holds the lock.
func (rt *Runtime) command(sessionID string, cfg *AgentConfig, method string) (*session, error) {
	s, err := rt.lookup(sessionID, cfg)
	if err != nil {
		return nil, err
	}
	if s.parentID != nil {
		return nil, &Error{Code: ErrUnsupported, SessionID: s.id, Message: method}
	}
	if s.status == SessionTerminated {
		return nil, &Error{Code: ErrSessionTerminated, SessionID: s.id,
			Message: fmt.Sprintf("Session %s has ended and takes no new command", s.id)}
	}
	return s, nil
}

// Steer adds a message to the active turn turnID, or returns the active turn's ID (or "") when it is another.
func (rt *Runtime) Steer(sessionID, turnID string, message Content) (bool, string, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	s, err := rt.command(sessionID, nil, "steer")
	if err != nil {
		return false, "", err
	}
	if s.activeTurn == nil || s.activeTurn.id != turnID || s.activeTurn.ending {
		return false, activeID(s), nil
	}
	s.steerTurn(s.activeTurn, message)
	return true, "", nil
}

func activeID(s *session) string {
	if s.activeTurn == nil {
		return ""
	}
	return s.activeTurn.id
}

// Interrupt interrupts the active turn turnID, or returns the active turn's ID (or "") when it is another.
func (rt *Runtime) Interrupt(sessionID, turnID string) (bool, string, error) {
	rt.mu.Lock()
	s, err := rt.lookup(sessionID, nil)
	if err != nil {
		rt.mu.Unlock()
		return false, "", err
	}
	t := s.activeTurn
	if t == nil || t.id != turnID {
		rt.mu.Unlock()
		return false, activeID(s), nil
	}
	t.cancel(errInterrupted)
	rt.mu.Unlock()
	<-t.done
	return true, "", nil
}

var (
	errInterrupted = errors.New(CauseInterrupted)
	errCancelled   = errors.New(CauseCancelled)
)

// Cancel ends the session and its subagents: running turns are interrupted with cause "cancelled".
func (rt *Runtime) Cancel(sessionID string) error {
	rt.mu.Lock()
	s, err := rt.lookup(sessionID, nil)
	if err != nil {
		rt.mu.Unlock()
		return err
	}
	if s.parentID != nil {
		rt.mu.Unlock()
		return &Error{Code: ErrUnsupported, SessionID: s.id, Message: "cancel"}
	}
	if s.status == SessionTerminated {
		rt.mu.Unlock()
		return nil
	}
	var waits []chan struct{}
	var visit func(*session)
	visit = func(node *session) {
		if t := node.activeTurn; t != nil {
			t.cancel(errCancelled)
			waits = append(waits, t.done)
		}
		for _, child := range node.children {
			visit(child)
		}
	}
	visit(s)
	rt.mu.Unlock()
	for _, done := range waits {
		<-done
	}
	rt.mu.Lock()
	var end func(*session)
	end = func(node *session) {
		if node.status != SessionTerminated {
			cause := CauseCancelled
			node.status = SessionTerminated
			node.term = &Termination{Outcome: OutcomeCancelled, Cause: &cause}
			node.emit(nil, EventSessionUpdated, map[string]any{"status": node.status, "title": node.title,
				"archived": false})
		}
		for _, child := range node.children {
			end(child)
		}
	}
	end(s)
	rt.save(s)
	// The session's sandbox goes with it; the hooks' on_destroy runs outside the lock.
	var hosts []SandboxHost
	var collect func(*session)
	collect = func(node *session) {
		if host := node.sandboxOf(); host != nil && !node.sandboxReleased {
			node.sandboxReleased = true
			hosts = append(hosts, host)
		}
		for _, child := range node.children {
			collect(child)
		}
	}
	collect(s)
	rt.mu.Unlock()
	for _, host := range hosts {
		ctx, cancel := context.WithTimeout(context.Background(), sandboxStopTimeout)
		if err := host.Stop(ctx); err != nil {
			slog.Warn("Sandbox release failed", "session", s.id, "error", err)
		}
		cancel()
	}
	return nil
}

// Forget removes an ended root session and its subagents from the runtime, so a long-lived host does not keep
// every session it served: a later read of the session finds none. A session the runtime does not hold is
// forgotten already. Forget refuses a session with a running turn; Cancel it first.
func (rt *Runtime) Forget(sessionID string) error {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	s, ok := rt.sessions[sessionID]
	if !ok {
		return nil
	}
	if s.parentID != nil {
		return &Error{Code: ErrUnsupported, SessionID: s.id, Message: "forget"}
	}
	forgotten := map[string]bool{}
	var busy bool
	var visit func(*session)
	visit = func(node *session) {
		if node.activeTurn != nil {
			busy = true
		}
		forgotten[node.id] = true
		for _, child := range node.children {
			visit(child)
		}
	}
	visit(s)
	if busy {
		return &Error{Code: ErrBusy, SessionID: s.id, Message: fmt.Sprintf("Session %s has a running turn", s.id)}
	}
	for id := range forgotten {
		rt.sessions[id].closeEventLog()
		delete(rt.sessions, id)
	}
	rt.order = slices.DeleteFunc(rt.order, func(id string) bool { return forgotten[id] })
	for key, id := range rt.startKeys {
		if forgotten[id] {
			delete(rt.startKeys, key)
		}
	}
	return nil
}

// Answer answers an open callback of the session or one of its subagents.
func (rt *Runtime) Answer(sessionID, callbackID string, answer CallbackAnswer) (string, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	s, err := rt.lookup(sessionID, nil)
	if err != nil {
		return "", err
	}
	cb := findCallback(s, callbackID)
	if cb == nil {
		if s.rt.settledCallback(s, callbackID) {
			return AnswerAlreadySettled, nil
		}
		return AnswerNotFound, nil
	}
	if cb.settled {
		return AnswerAlreadySettled, nil
	}
	cb.settled = true
	cb.answer <- answer
	return AnswerAnswered, nil
}

func findCallback(s *session, id string) *callback {
	if cb, ok := s.callbacks[id]; ok {
		return cb
	}
	for _, child := range s.children {
		if cb := findCallback(child, id); cb != nil {
			return cb
		}
	}
	return nil
}

func (rt *Runtime) settledCallback(s *session, id string) bool {
	for _, event := range s.events {
		if event.Type == EventCallbackResolved && event.Fields["callback_id"] == id {
			return true
		}
	}
	for _, child := range s.children {
		if rt.settledCallback(child, id) {
			return true
		}
	}
	return false
}

// UpsertInstructions sets the instructions held under key. The model reads the change at its next call.
func (rt *Runtime) UpsertInstructions(sessionID string, cfg *AgentConfig, key, content, idempotencyKey string) error {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	s, err := rt.command(sessionID, cfg, "upsert_instructions")
	if err != nil {
		return err
	}
	if idempotencyKey != "" {
		if s.instructionKeys[idempotencyKey] {
			return nil
		}
		s.instructionKeys[idempotencyKey] = true
	}
	template := instructionsNote
	if _, ok := s.instructions[key]; ok {
		template = instructionsOverwriteNote
	} else {
		s.instrOrder = append(s.instrOrder, key)
	}
	s.instructions[key] = content
	rt.addHidden(s, nil, fill(template, map[string]string{"key": key, "content": content}))
	rt.save(s)
	return nil
}

// DeleteInstructions deletes the instructions held under key; a key that holds none changes nothing.
func (rt *Runtime) DeleteInstructions(sessionID string, cfg *AgentConfig, key, idempotencyKey string) error {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	s, err := rt.command(sessionID, cfg, "delete_instructions")
	if err != nil {
		return err
	}
	if idempotencyKey != "" {
		if s.instructionKeys[idempotencyKey] {
			return nil
		}
		s.instructionKeys[idempotencyKey] = true
	}
	if _, ok := s.instructions[key]; !ok {
		return nil
	}
	delete(s.instructions, key)
	s.instrOrder = slices.DeleteFunc(s.instrOrder, func(k string) bool { return k == key })
	rt.addHidden(s, nil, fill(instructionsDeletionNote, map[string]string{"key": key}))
	rt.save(s)
	return nil
}

// addHidden adds a context entry only the model reads; the caller holds the lock.
func (rt *Runtime) addHidden(s *session, turnID *string, text string) {
	s.entries = append(s.entries, Entry{ID: rt.idFunc(), TurnID: turnID, Type: EntryMessage, Role: RoleContext,
		Kind: hiddenKind, Content: TextContent(text)})
}

// TurnRead is a turn as a read gives it.
type TurnRead struct {
	SessionID string
	TurnID    string
	// Cursor is the position the read is at: the turn's end event for an ended turn.
	Cursor string
	// Status is "running", "blocked" or "terminated".
	Status      string
	Termination *Termination
	Entries     []Entry
	// Callbacks are the open callbacks the turn waits on: its own, then its subagents'.
	Callbacks  []Callback
	OutputType *OutputType
	// StartSeq is the position before the turn's first event.
	StartSeq int64
}

// ReadTurn reads a turn now.
func (rt *Runtime) ReadTurn(sessionID, turnID string, cfg *AgentConfig) (TurnRead, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	s, err := rt.lookup(sessionID, cfg)
	if err != nil {
		return TurnRead{}, err
	}
	t := s.turnByID(turnID)
	if t == nil {
		return TurnRead{}, &Error{Code: ErrTurnNotFound, SessionID: s.id, TurnID: turnID,
			Message: fmt.Sprintf("Session %s has no turn %s", s.id, turnID)}
	}
	return rt.readTurn(s, t), nil
}

func (rt *Runtime) readTurn(s *session, t *turn) TurnRead {
	read := TurnRead{SessionID: s.id, TurnID: t.id, Cursor: s.lastEventID(), Status: t.status,
		Entries: s.visibleEntries(t.id), OutputType: t.outputType, StartSeq: t.startSeq}
	if t.status == TurnTerminated {
		read.Cursor = EventID(s.id, t.endSeq)
		read.Termination = t.term
		return read
	}
	read.Callbacks = s.openCallbacks(t.id)
	if s.activeTurn == t {
		read.Callbacks = append(read.Callbacks, s.treeCallbacks()...)
	}
	if len(read.Callbacks) > 0 {
		read.Status = TurnBlocked
	}
	return read
}

// LastTurn is the ID of the session's newest turn, or "".
func (rt *Runtime) LastTurn(sessionID string) (string, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	s, err := rt.lookup(sessionID, nil)
	if err != nil {
		return "", err
	}
	if len(s.turns) == 0 {
		return "", nil
	}
	return s.turns[len(s.turns)-1].id, nil
}

// Events returns the session's events after position after (0 for the start), whether the session ended, and a
// channel closed at the next change.
func (rt *Runtime) Events(sessionID string, after int64, cfg *AgentConfig) ([]Event, bool, <-chan struct{}, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	s, err := rt.lookup(sessionID, cfg)
	if err != nil {
		return nil, false, nil, err
	}
	if after > s.seq {
		return nil, false, nil, &Error{Code: ErrInvalidCursor, SessionID: s.id,
			Message: fmt.Sprintf("cursor %s is not a position of session %s", EventID(s.id, after), s.id)}
	}
	start := int(after)
	if start < 0 {
		start = 0
	}
	out := make([]Event, 0, len(s.events)-start)
	for _, event := range s.events[start:] {
		if event.droppedBefore > 0 && after < event.droppedBefore {
			continue
		}
		out = append(out, event)
	}
	return out, s.status == SessionTerminated && s.activeTurn == nil, rt.changed, nil
}

// Changed is a channel closed at the next change of any session.
func (rt *Runtime) Changed() <-chan struct{} {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.changed
}

// Session describes a session.
func (rt *Runtime) Session(sessionID string, cfg *AgentConfig) (SessionInfo, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	s, err := rt.lookup(sessionID, cfg)
	if err != nil {
		return SessionInfo{}, err
	}
	return s.info(), nil
}

// History is the session's history entries.
func (rt *Runtime) History(sessionID string) ([]Entry, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	s, err := rt.lookup(sessionID, nil)
	if err != nil {
		return nil, err
	}
	return s.visibleEntries(""), nil
}

// Subagents are the session's direct subagents, newest first.
func (rt *Runtime) Subagents(sessionID string) ([]SessionInfo, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	s, err := rt.lookup(sessionID, nil)
	if err != nil {
		return nil, err
	}
	var out []SessionInfo
	for i := len(s.children) - 1; i >= 0; i-- {
		out = append(out, s.children[i].info())
	}
	return out, nil
}

// ListParams select the sessions of a listing.
type ListParams struct {
	// Scope is "roots", "children" (of Parent) or "tree" (Root and its subagents).
	Scope  string
	Root   string
	Parent string
	Status string
	Limit  int
}

// ListSessions lists the sessions, newest first.
func (rt *Runtime) ListSessions(params ListParams) ([]SessionInfo, error) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	var candidates []*session
	switch params.Scope {
	case "", "roots":
		for _, id := range rt.order {
			if s := rt.sessions[id]; s.parentID == nil {
				candidates = append(candidates, s)
			}
		}
	case "children":
		parent, ok := rt.sessions[params.Parent]
		if !ok {
			return nil, notFound(params.Parent)
		}
		candidates = slices.Clone(parent.children)
	case "tree":
		root, ok := rt.sessions[params.Root]
		if !ok {
			return nil, notFound(params.Root)
		}
		if root.parentID != nil {
			return nil, &Error{Code: ErrSessionNotFound, SessionID: params.Root, Message: fmt.Sprintf(
				"Session %s was not found in this local runtime: it is a subagent, not a tree root; pass root=%q, "+
					"the root of its tree", params.Root, root.rootID)}
		}
		var visit func(*session)
		visit = func(node *session) {
			candidates = append(candidates, node)
			for _, child := range node.children {
				visit(child)
			}
		}
		visit(root)
	default:
		return nil, &Error{Code: ErrInvalidArgument, Message: fmt.Sprintf("scope must be 'roots', 'children' or 'tree', not %q", params.Scope)}
	}
	var out []SessionInfo
	// Newest first: later creations, and for equal times the later in creation order.
	index := map[string]int{}
	for i, id := range rt.order {
		index[id] = i
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		if !candidates[i].createdAt.Equal(candidates[j].createdAt) {
			return candidates[i].createdAt.After(candidates[j].createdAt)
		}
		return index[candidates[i].id] > index[candidates[j].id]
	})
	for _, s := range candidates {
		if params.Status != "" && s.status != params.Status {
			continue
		}
		out = append(out, s.info())
		if params.Limit > 0 && len(out) >= params.Limit {
			break
		}
	}
	return out, nil
}

// Close ends every session: running turns are interrupted and the runtime takes no new command.
func (rt *Runtime) Close() {
	rt.mu.Lock()
	if rt.closed {
		rt.mu.Unlock()
		return
	}
	var roots []string
	for _, id := range rt.order {
		if s := rt.sessions[id]; s.parentID == nil {
			roots = append(roots, id)
		}
	}
	rt.mu.Unlock()
	for _, id := range roots {
		rt.mu.Lock()
		s := rt.sessions[id]
		var waits []chan struct{}
		var visit func(*session)
		visit = func(node *session) {
			if t := node.activeTurn; t != nil {
				t.cancel(errCancelled)
				waits = append(waits, t.done)
			}
			for _, child := range node.children {
				visit(child)
			}
		}
		if s != nil {
			visit(s)
		}
		rt.mu.Unlock()
		for _, done := range waits {
			<-done
		}
	}
	rt.mu.Lock()
	var hosts []SandboxHost
	for _, id := range rt.order {
		if node := rt.sessions[id]; node != nil {
			if host := node.sandboxOf(); host != nil && !node.sandboxReleased {
				node.sandboxReleased = true
				hosts = append(hosts, host)
			}
		}
	}
	rt.closed = true
	rt.broadcast()
	rt.mu.Unlock()
	rt.wg.Wait()
	rt.mu.Lock()
	for _, node := range rt.sessions {
		node.closeEventLog()
	}
	rt.mu.Unlock()
	for _, host := range hosts {
		ctx, cancel := context.WithTimeout(context.Background(), sandboxStopTimeout)
		if err := host.Stop(ctx); err != nil {
			slog.Warn("Sandbox release failed", "error", err)
		}
		cancel()
	}
}

func truncate(text string, n int) string {
	if len(text) <= n {
		return text
	}
	return strings.TrimSpace(text[:n]) + "…"
}
