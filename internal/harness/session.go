package harness

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"time"
)

// session is one session of a Runtime: its history, events, turns and callbacks. Its fields are guarded by the
// runtime's lock; the loop of its active turn runs outside the lock.
type session struct {
	rt        *Runtime
	id        string
	parentID  *string
	rootID    string
	path      string
	name      string
	depth     int
	cfg       *AgentConfig
	title     *string
	status    string
	createdAt time.Time
	updatedAt time.Time
	term      *Termination

	entries []Entry
	events  []Event
	seq     int64

	turns      []*turn
	activeTurn *turn
	callbacks  map[string]*callback
	cbOrder    []string

	// instructions are the session's keyed instructions now; base are the ones its system prompt holds.
	instructions map[string]string
	instrOrder   []string
	base         map[string]string
	baseOrder    []string

	// approved holds the calls an approval allowed for the session: tool ID + canonical arguments.
	approved map[string]bool
	// idempotency maps a key to the turn it named.
	idempotency map[string]string
	// instructionKeys maps an instructions idempotency key to nothing: the change was applied.
	instructionKeys map[string]bool

	children []*session

	// compaction: the history before compactedAt is replaced by summary.
	compactedAt   int
	summary       string
	previousUsers []string
	lastInput     int64

	// notifications are results of children that the model reads at its next call.
	notifications []notification
	// openEntries holds the IDs of the entries opened and not complete yet, such as a running call's result.
	openEntries map[string]bool
	// pendingMessages are agent messages that could not start the idle session's turn: its next turn reads them
	// first.
	pendingMessages []Content
	// started and failed by turns of children, for wait.
	childResults map[string]string
	// configName is the subagent configuration a child runs, "" for a generic child.
	configName string
	// sessionInputs are the inputs the root session started with, by input ID: fixed for the tree's lifetime, so
	// every child shares its root's (Python: a child's StartSessionRequest carries the parent's session_inputs).
	sessionInputs map[string]json.RawMessage
	// sandboxReleased records that the session's sandbox was stopped.
	sandboxReleased bool

	// journaledEvents counts the session's events its journal's event log holds; journalSize is that log's size,
	// kept on the root session.
	journaledEvents int
	journalSize     int64

	// logFile is the session's open event log, once it logged an event; logOff says it logs no more.
	logFile *os.File
	logOff  bool
}

// notification is a child's result the parent's model reads at its next call.
type notification struct {
	path    string
	content Content
}

// turn is one turn of a session.
type turn struct {
	s              *session
	id             string
	status         string
	term           *Termination
	startSeq       int64
	endSeq         int64
	inputKind      string
	outputType     *OutputType
	idempotencyKey string
	iterations     int
	failureKey     string
	failureCount   int
	startedAt      time.Time
	endedAt        time.Time

	// steered counts the messages that steered the turn since its last model call. ending is set once the loop
	// decided to end the turn: a steer is refused then, and a sent message waits in queued for the next turn.
	steered int
	ending  bool
	queued  []Content
	// interruptReason is the reason a parent gave when it interrupted the turn.
	interruptReason string
	cancel          context.CancelCauseFunc
	done            chan struct{}
}

// callback is an open callback and where its answer goes.
type callback struct {
	Callback
	openSeq    int64
	toolCallID string
	answer     chan CallbackAnswer
	settled    bool
}

func (s *session) info() SessionInfo {
	info := SessionInfo{ID: s.id, ParentID: s.parentID, RootID: s.rootID, Title: s.title, Status: s.status,
		CreatedAt: s.createdAt.UTC().Format(time.RFC3339Nano), UpdatedAt: s.updatedAt.UTC().Format(time.RFC3339Nano),
		Termination: s.term, AgentPath: s.path, Name: s.name, ConfigName: s.configName}
	return info
}

// emit appends an event; the caller holds the runtime's lock.
func (s *session) emit(turnID *string, kind string, fields map[string]any) Event {
	s.seq++
	event := Event{Seq: s.seq, ID: EventID(s.id, s.seq), SessionID: s.id, TurnID: turnID, Type: kind, Fields: fields}
	s.events = append(s.events, event)
	s.updatedAt = s.rt.now()
	s.rt.logEvent(s, event)
	s.rt.broadcast()
	return event
}

func (s *session) turnByID(id string) *turn {
	for _, t := range s.turns {
		if t.id == id {
			return t
		}
	}
	return nil
}

// lastTurn is the session's latest turn, or nil.
func (s *session) lastTurn() *turn {
	if len(s.turns) == 0 {
		return nil
	}
	return s.turns[len(s.turns)-1]
}

func (t *turn) idPtr() *string { id := t.id; return &id }

// openEntry adds an entry that is not complete yet, with its EntryAdded event; hidden entries emit nothing. It
// returns the entry's index.
func (s *session) openEntry(entry Entry, hidden bool) int {
	s.entries = append(s.entries, entry)
	if s.openEntries == nil {
		s.openEntries = map[string]bool{}
	}
	s.openEntries[entry.ID] = true
	if !hidden {
		s.emit(entry.TurnID, EventEntryAdded, map[string]any{"entry": entry})
	}
	return len(s.entries) - 1
}

// completeEntry replaces the entry of index i with entry and emits its EntryCompleted event; hidden entries emit
// nothing.
func (s *session) completeEntry(i int, entry Entry, hidden bool) {
	delete(s.openEntries, s.entries[i].ID)
	s.entries[i] = entry
	if entry.Type == EntryToolCall {
		s.dropArgumentDeltas(entry)
	}
	if !hidden {
		s.emit(entry.TurnID, EventEntryCompleted, map[string]any{"entry": entry})
	}
}

// dropArgumentDeltas drops the arguments deltas of a completed call entry from the events a later read gets.
func (s *session) dropArgumentDeltas(entry Entry) {
	var from int64
	if entry.TurnID != nil {
		if t := s.turnByID(*entry.TurnID); t != nil {
			from = t.startSeq
		}
	}
	for i := len(s.events) - 1; i >= 0 && s.events[i].Seq > from; i-- {
		event := &s.events[i]
		if event.Type == EventToolCallArgumentsDelta && event.Fields["entry_id"] == entry.ID {
			event.droppedBefore = max(from, 1)
		}
	}
}

// addEntry adds a complete entry with its EntryAdded and EntryCompleted events; hidden entries emit nothing.
func (s *session) addEntry(entry Entry, hidden bool) Entry {
	s.entries = append(s.entries, entry)
	if !hidden {
		s.emit(entry.TurnID, EventEntryAdded, map[string]any{"entry": entry})
		s.emit(entry.TurnID, EventEntryCompleted, map[string]any{"entry": entry})
	}
	return entry
}

func (s *session) entryIndex(id string) int {
	return slices.IndexFunc(s.entries, func(e Entry) bool { return e.ID == id })
}

// visibleEntries are the history the session lists: without the entries only the model reads.
func (s *session) visibleEntries(turnID string) []Entry {
	var out []Entry
	for _, entry := range s.entries {
		if entry.Kind == hiddenKind || entry.Kind == feedbackKind || entry.Kind == programKind || entry.Kind == searchKind {
			continue
		}
		if turnID != "" && (entry.TurnID == nil || *entry.TurnID != turnID) {
			continue
		}
		out = append(out, entry.clone())
	}
	return out
}

// The kinds of the entries only the model reads.
const (
	// hiddenKind marks a context note the model reads with the next user message: instructions notes.
	hiddenKind = "harness"
	// feedbackKind marks a user message the harness wrote: a hook's feedback, or the ask for a shorter answer.
	feedbackKind = "feedback"
	// programKind marks a run_typescript call and its result: the history shows the calls the program made.
	programKind = "program"
	// searchKind marks a search_tool_functions call and its result: the history shows a notice instead.
	searchKind = "search"
	// programCallKind marks a call a program made, and its result: the history shows them, the model reads the
	// program's own result instead.
	programCallKind = "program_call"
	// resultKind marks a child's result: a context entry the model reads as a user message.
	resultKind = "result"
)

func (s *session) openCallbacks(turnID string) []Callback {
	var out []Callback
	for _, id := range s.cbOrder {
		cb := s.callbacks[id]
		if cb == nil || cb.settled || (turnID != "" && cb.TurnID != turnID) {
			continue
		}
		out = append(out, cb.Callback)
	}
	return out
}

// treeCallbacks are the open callbacks of the session's descendants, at any depth.
func (s *session) treeCallbacks() []Callback {
	var out []Callback
	for _, child := range s.children {
		out = append(out, child.openCallbacks("")...)
		out = append(out, child.treeCallbacks()...)
	}
	return out
}

func (s *session) lastEventID() string {
	if s.seq == 0 {
		return "local:0"
	}
	return EventID(s.id, s.seq)
}

func (s *session) root() *session {
	if s.parentID == nil {
		return s
	}
	if parent := s.rt.sessions[*s.parentID]; parent != nil {
		return parent.root()
	}
	return s
}

// runningChildTurns counts the running turns of the session's descendants.
func (s *session) runningChildTurns() int {
	count := 0
	for _, child := range s.children {
		if child.activeTurn != nil {
			count++
		}
		count += child.runningChildTurns()
	}
	return count
}

func (s *session) childByName(name string) *session {
	for _, child := range s.children {
		if child.name == name {
			return child
		}
	}
	return nil
}

func rawJSON(value any) json.RawMessage {
	encoded, _ := json.Marshal(value)
	return encoded
}

// steerTurn adds a message that steers the active turn t to the history now, where the model reads it at its next
// call; the caller holds the lock. A message given with the context marker is a context message.
func (s *session) steerTurn(t *turn, message Content) {
	entry := Entry{ID: s.rt.idFunc(), TurnID: t.idPtr(), Type: EntryMessage, Role: RoleUser, Content: message.Clone()}
	if isContextMarker(message) {
		entry.Role, entry.Kind, entry.Content = RoleContext, "input", message[1:].Clone()
	}
	s.addEntry(entry, false)
	t.steered++
	s.rt.broadcast()
}
