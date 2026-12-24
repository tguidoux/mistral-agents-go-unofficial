package harness

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Journal saves one root session tree, so that a later runtime continues it (Python SessionJournal).
type Journal interface {
	// Load returns the saved state, or nil when nothing is saved.
	Load() ([]byte, error)
	// Save replaces the saved state.
	Save(state []byte) error
}

// EventJournal is a Journal that keeps the session tree's events in an append-only log next to the saved state,
// so a save writes only the events emitted since the last one. The saved state records the log's size at each
// save: a log longer than that (a save that appended its events but not its state) is cut back to it.
type EventJournal interface {
	Journal
	// AppendEvents writes data, JSON lines, at offset, dropping whatever the log holds after offset, and returns
	// the log's new size.
	AppendEvents(offset int64, data []byte) (int64, error)
	// LoadEvents returns the log's first size bytes.
	LoadEvents(size int64) ([]byte, error)
}

// JournalFactory returns the journal of a root session.
type JournalFactory func(sessionID string) (Journal, error)

// FileJournal saves a session in one JSON file, written atomically (Python JsonFileSessionJournal).
type FileJournal struct{ Path string }

// Load reads the file; a missing file is nothing saved.
func (j FileJournal) Load() ([]byte, error) {
	data, err := os.ReadFile(j.Path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return data, err
}

// Save writes the file through a temporary file and a rename.
func (j FileJournal) Save(state []byte) error {
	if err := os.MkdirAll(filepath.Dir(j.Path), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(j.Path), "."+filepath.Base(j.Path)+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(state); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), j.Path)
}

// eventsPath is the event log of the journal: session.json keeps its events in session.events.jsonl.
func (j FileJournal) eventsPath() string {
	return strings.TrimSuffix(j.Path, filepath.Ext(j.Path)) + ".events.jsonl"
}

// AppendEvents writes data at offset of the journal's event log and syncs it.
func (j FileJournal) AppendEvents(offset int64, data []byte) (int64, error) {
	if err := os.MkdirAll(filepath.Dir(j.Path), 0o755); err != nil {
		return 0, err
	}
	file, err := os.OpenFile(j.eventsPath(), os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	if err := file.Truncate(offset); err != nil {
		return 0, err
	}
	if _, err := file.WriteAt(data, offset); err != nil {
		return 0, err
	}
	if err := file.Sync(); err != nil {
		return 0, err
	}
	return offset + int64(len(data)), nil
}

// LoadEvents reads the first size bytes of the journal's event log.
func (j FileJournal) LoadEvents(size int64) ([]byte, error) {
	if size == 0 {
		return nil, nil
	}
	file, err := os.Open(j.eventsPath())
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data := make([]byte, size)
	if _, err := io.ReadFull(file, data); err != nil {
		return nil, fmt.Errorf("the event log is shorter than its saved size: %w", err)
	}
	return data, nil
}

// CheckSessionDirName refuses a session ID that cannot name a directory.
func CheckSessionDirName(sessionID, what string) error {
	if sessionID == "" || sessionID == "." || sessionID == ".." || filepath.Base(sessionID) != sessionID ||
		filepath.IsAbs(sessionID) {
		return fmt.Errorf("Session id %q cannot name %s", sessionID, what)
	}
	return nil
}

// FileJournalsIn saves each root session in dir/<session id>/session.json.
func FileJournalsIn(dir string) JournalFactory {
	return func(sessionID string) (Journal, error) {
		if err := CheckSessionDirName(sessionID, "a journal directory"); err != nil {
			return nil, err
		}
		return FileJournal{Path: filepath.Join(dir, sessionID, "session.json")}, nil
	}
}

// MemoryJournals keeps the saved sessions in memory, for tests and for a runtime restarted in one process.
type MemoryJournals struct {
	mu    sync.Mutex
	saved map[string][]byte
}

// NewMemoryJournals returns empty journals.
func NewMemoryJournals() *MemoryJournals { return &MemoryJournals{saved: map[string][]byte{}} }

// Factory returns the journal factory of the store.
func (m *MemoryJournals) Factory() JournalFactory {
	return func(sessionID string) (Journal, error) { return memoryJournal{m, sessionID}, nil }
}

// IDs are the saved sessions.
func (m *MemoryJournals) IDs() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Sorted(maps.Keys(m.saved))
}

type memoryJournal struct {
	m  *MemoryJournals
	id string
}

func (j memoryJournal) Load() ([]byte, error) {
	j.m.mu.Lock()
	defer j.m.mu.Unlock()
	return slices.Clone(j.m.saved[j.id]), nil
}

func (j memoryJournal) Save(state []byte) error {
	j.m.mu.Lock()
	defer j.m.mu.Unlock()
	j.m.saved[j.id] = slices.Clone(state)
	return nil
}

// savedSession is the JSON a journal holds for a session and, nested, its subagents.
type savedSession struct {
	Version     int          `json:"version"`
	ID          string       `json:"id"`
	Path        string       `json:"path"`
	Name        string       `json:"name"`
	ConfigName  string       `json:"config_name,omitempty"`
	Fingerprint string       `json:"fingerprint"`
	Title       *string      `json:"title"`
	Status      string       `json:"status"`
	CreatedAt   time.Time    `json:"created_at"`
	UpdatedAt   time.Time    `json:"updated_at"`
	Termination *Termination `json:"termination,omitempty"`
	Entries     []Entry      `json:"entries"`
	Events      []Event      `json:"events"`
	// EventsInLog says the tree's events live in the journal's event log (EventJournal), whose size was
	// EventsSize at the save, instead of in Events.
	EventsInLog   bool              `json:"events_in_log,omitempty"`
	EventsSize    int64             `json:"events_size,omitempty"`
	Turns         []savedTurn       `json:"turns"`
	Instructions  map[string]string `json:"instructions"`
	InstrOrder    []string          `json:"instructions_order"`
	Base          map[string]string `json:"base_instructions"`
	BaseOrder     []string          `json:"base_instructions_order"`
	Approved      []string          `json:"approved"`
	Idempotency   map[string]string `json:"idempotency"`
	InstrKeys     []string          `json:"instructions_keys"`
	StartKey      string            `json:"start_key,omitempty"`
	CompactedAt   int               `json:"compacted_at"`
	Summary       string            `json:"summary,omitempty"`
	PreviousUsers []string          `json:"previous_users,omitempty"`
	ChildResults  map[string]string `json:"child_results,omitempty"`
	// SessionInputs are the root session's inputs: a reopened session keeps them (Python
	// SavedLocalSession.session_inputs).
	SessionInputs map[string]json.RawMessage `json:"session_inputs,omitempty"`
	Children      []savedSession             `json:"children"`
}

type savedTurn struct {
	ID          string       `json:"id"`
	Status      string       `json:"status"`
	Termination *Termination `json:"termination,omitempty"`
	StartSeq    int64        `json:"start_seq"`
	EndSeq      int64        `json:"end_seq"`
	OutputType  *OutputType  `json:"output_type,omitempty"`
	Key         string       `json:"idempotency_key,omitempty"`
	StartedAt   time.Time    `json:"started_at"`
	EndedAt     time.Time    `json:"ended_at"`
}

const journalVersion = 1

func (rt *Runtime) snapshot(s *session) savedSession {
	saved := savedSession{Version: journalVersion, ID: s.id, Path: s.path, Name: s.name, ConfigName: s.configName,
		Fingerprint: s.cfg.Fingerprint, Title: s.title, Status: s.status, CreatedAt: s.createdAt,
		UpdatedAt: s.updatedAt, Termination: s.term, Entries: s.entries, Events: s.events,
		Instructions: s.instructions, InstrOrder: s.instrOrder, Base: s.base, BaseOrder: s.baseOrder,
		Approved: slices.Sorted(maps.Keys(s.approved)), Idempotency: s.idempotency,
		InstrKeys: slices.Sorted(maps.Keys(s.instructionKeys)), CompactedAt: s.compactedAt, Summary: s.summary,
		PreviousUsers: s.previousUsers, ChildResults: s.childResults, Children: []savedSession{}}
	if s.parentID == nil {
		saved.SessionInputs = s.sessionInputs
	}
	for key, id := range rt.startKeys {
		if id == s.id {
			saved.StartKey = key
		}
	}
	for _, t := range s.turns {
		saved.Turns = append(saved.Turns, savedTurn{ID: t.id, Status: t.status, Termination: t.term,
			StartSeq: t.startSeq, EndSeq: t.endSeq, OutputType: t.outputType, Key: t.idempotencyKey,
			StartedAt: t.startedAt, EndedAt: t.endedAt})
	}
	for _, child := range s.children {
		saved.Children = append(saved.Children, rt.snapshot(child))
	}
	return saved
}

// save writes the session's root tree to its journal; the caller holds the lock. A failure is logged: the session
// keeps running in this process. An EventJournal gets only the events emitted since the last save.
func (rt *Runtime) save(s *session) {
	if rt.journals == nil {
		return
	}
	root := s.root()
	journal, err := rt.journals(root.id)
	if err != nil {
		slog.Warn("session journal unavailable", "session_id", root.id, "error", err)
		return
	}
	saved := rt.snapshot(root)
	events, appendsEvents := journal.(EventJournal)
	size := root.journalSize
	if appendsEvents {
		var lines []byte
		forTree(root, func(node *session) {
			for _, event := range node.events[node.journaledEvents:] {
				if line, err := json.Marshal(event); err == nil {
					lines = append(append(lines, line...), '\n')
				}
			}
		})
		if len(lines) > 0 {
			if size, err = events.AppendEvents(root.journalSize, lines); err != nil {
				slog.Warn("session journal not saved", "session_id", root.id, "error", err)
				return
			}
		}
		withoutEvents(&saved)
		saved.EventsInLog, saved.EventsSize = true, size
	}
	data, err := json.Marshal(saved)
	if err == nil {
		err = journal.Save(data)
	}
	if err != nil {
		slog.Warn("session journal not saved", "session_id", root.id, "error", err)
		return
	}
	if appendsEvents {
		root.journalSize = size
		forTree(root, func(node *session) { node.journaledEvents = len(node.events) })
	}
}

// withoutEvents drops the events of a saved tree whose events live in the journal's event log.
func withoutEvents(saved *savedSession) {
	saved.Events = nil
	for i := range saved.Children {
		withoutEvents(&saved.Children[i])
	}
}

// withLoggedEvents puts the events of the journal's event log back in the saved tree, by session.
func withLoggedEvents(saved *savedSession, data []byte) error {
	bySession := map[string][]Event{}
	for line := range bytes.Lines(data) {
		var event Event
		if err := json.Unmarshal(line, &event); err != nil {
			return err
		}
		bySession[event.SessionID] = append(bySession[event.SessionID], event)
	}
	var fill func(*savedSession)
	fill = func(node *savedSession) {
		node.Events = bySession[node.ID]
		for i := range node.Children {
			fill(&node.Children[i])
		}
	}
	fill(saved)
	return nil
}

// savedEventCounts counts the events of each session of a saved tree.
func savedEventCounts(saved *savedSession, counts map[string]int) map[string]int {
	counts[saved.ID] = len(saved.Events)
	for i := range saved.Children {
		savedEventCounts(&saved.Children[i], counts)
	}
	return counts
}

// forTree calls fn on the session and each of its descendants.
func forTree(s *session, fn func(*session)) {
	fn(s)
	for _, child := range s.children {
		forTree(child, fn)
	}
}

// reopen loads a saved root session; nil when the journal holds none. The caller holds the lock.
func (rt *Runtime) reopen(id string, cfg *AgentConfig) (*session, error) {
	journal, err := rt.journals(id)
	if err != nil {
		return nil, nil
	}
	data, err := journal.Load()
	if err != nil {
		return nil, fmt.Errorf("reading the journal of session %s: %w", id, err)
	}
	if data == nil {
		return nil, nil
	}
	var saved savedSession
	if err := json.Unmarshal(data, &saved); err != nil {
		return nil, fmt.Errorf("reading the journal of session %s: %w", id, err)
	}
	if saved.ID != id {
		return nil, nil
	}
	if saved.Fingerprint != cfg.Fingerprint {
		return nil, &Error{Code: ErrConfigMismatch, SessionID: id, Message: fmt.Sprintf("Session %s was saved by "+
			"an agent with other tools, hooks or sandbox", id)}
	}
	if saved.EventsInLog {
		events, ok := journal.(EventJournal)
		if !ok {
			return nil, fmt.Errorf("reading the journal of session %s: its events are in an event log the journal "+
				"does not keep", id)
		}
		logged, err := events.LoadEvents(saved.EventsSize)
		if err == nil {
			err = withLoggedEvents(&saved, logged)
		}
		if err != nil {
			return nil, fmt.Errorf("reading the journal of session %s: %w", id, err)
		}
	}
	journaled := savedEventCounts(&saved, map[string]int{})
	s := rt.restore(saved, cfg, nil, 0)
	if saved.EventsInLog {
		// The log holds the saved events; the ones restore emitted are appended at the next save.
		s.journalSize = saved.EventsSize
		forTree(s, func(node *session) { node.journaledEvents = journaled[node.id] })
	}
	return s, nil
}

func (rt *Runtime) restore(saved savedSession, cfg *AgentConfig, parent *session, depth int) *session {
	s := &session{rt: rt, id: saved.ID, cfg: cfg, path: saved.Path, name: saved.Name, depth: depth,
		configName: saved.ConfigName, title: saved.Title, status: saved.Status, createdAt: saved.CreatedAt,
		updatedAt: saved.UpdatedAt, term: saved.Termination, entries: saved.Entries, events: saved.Events,
		callbacks: map[string]*callback{}, approved: map[string]bool{}, idempotency: orEmpty(saved.Idempotency),
		instructionKeys: map[string]bool{}, instructions: orEmpty(saved.Instructions), instrOrder: saved.InstrOrder,
		base: orEmpty(saved.Base), baseOrder: saved.BaseOrder, compactedAt: saved.CompactedAt,
		summary: saved.Summary, previousUsers: saved.PreviousUsers, childResults: orEmpty(saved.ChildResults),
		sessionInputs: saved.SessionInputs}
	if parent != nil {
		s.sessionInputs = parent.sessionInputs
	}
	for _, key := range saved.Approved {
		s.approved[key] = true
	}
	for _, key := range saved.InstrKeys {
		s.instructionKeys[key] = true
	}
	if len(s.events) > 0 {
		s.seq = s.events[len(s.events)-1].Seq
	}
	if parent == nil {
		s.rootID = s.id
		if saved.StartKey != "" {
			rt.startKeys[saved.StartKey] = s.id
		}
	} else {
		parentID := parent.id
		s.parentID = &parentID
		s.rootID = parent.rootID
		parent.children = append(parent.children, s)
	}
	rt.sessions[s.id] = s
	rt.order = append(rt.order, s.id)
	for _, st := range saved.Turns {
		t := &turn{s: s, id: st.ID, status: st.Status, term: st.Termination, startSeq: st.StartSeq, endSeq: st.EndSeq,
			outputType: st.OutputType, idempotencyKey: st.Key, startedAt: st.StartedAt, endedAt: st.EndedAt,
			done: make(chan struct{})}
		close(t.done)
		t.cancel = func(error) {}
		if t.status != TurnTerminated {
			// The process that ran the turn ended with it.
			cause := CauseInterrupted
			t.status, t.term = TurnTerminated, &Termination{Outcome: OutcomeCancelled, Cause: &cause}
			t.endedAt = rt.now()
			s.emit(t.idPtr(), EventTurnEnded, map[string]any{"termination": t.term})
			t.endSeq = s.seq
		}
		s.turns = append(s.turns, t)
	}
	if s.status == SessionRunning {
		s.status = SessionWaiting
	}
	for _, child := range saved.Children {
		childCfg := cfg
		if child.ConfigName != "" {
			for _, spec := range cfg.Subagents {
				if spec.Name == child.ConfigName {
					childCfg = spec.Config
				}
			}
		}
		rt.restore(child, childCfg, s, depth+1)
	}
	return s
}

func orEmpty[V any](m map[string]V) map[string]V {
	if m == nil {
		return map[string]V{}
	}
	return m
}

// logEvent appends the event to the session's event log; the caller holds the lock. The session's log file is
// opened at its first event and stays open until the runtime closes or forgets the session, so an event costs
// one write.
func (rt *Runtime) logEvent(s *session, event Event) {
	if rt.eventLogDir == "" || s.logOff {
		return
	}
	if s.logFile == nil && !rt.openEventLog(s) {
		s.logOff = true
		return
	}
	line, err := json.Marshal(event)
	if err != nil {
		return
	}
	if _, err := s.logFile.Write(append(line, '\n')); err != nil {
		slog.Warn("event log not written", "path", s.logFile.Name(), "error", err)
	}
}

// openEventLog opens the session's event log, and starts it with a session_start line when it is new.
func (rt *Runtime) openEventLog(s *session) bool {
	if err := CheckSessionDirName(s.id, "an event log directory"); err != nil {
		return false
	}
	path := filepath.Join(rt.eventLogDir, s.id, "events.jsonl")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		slog.Warn("event log unavailable", "path", path, "error", err)
		return false
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		slog.Warn("event log unavailable", "path", path, "error", err)
		return false
	}
	if info, err := file.Stat(); err == nil && info.Size() == 0 {
		start, _ := json.Marshal(map[string]any{"type": "session_start", "state": s.info()})
		_, _ = file.Write(append(start, '\n'))
	}
	s.logFile = file
	return true
}

// closeEventLog closes the session's event log, which takes no more events; the caller holds the lock.
func (s *session) closeEventLog() {
	s.logOff = true
	if s.logFile != nil {
		_ = s.logFile.Close()
		s.logFile = nil
	}
}
