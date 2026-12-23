package tests

// fake.go is an in-process control plane for the sessions API, driven by a test. It serves the routes the remote
// transport calls with the wire shapes of Session v1 (camelCase), so each Transport method is verified against
// what the real Agents API sends.

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// fakeControlPlane is a scripted Agents control plane.
type fakeControlPlane struct {
	*httptest.Server
	mu sync.Mutex
	// sessions are the rows by ID.
	sessions map[string]map[string]any
	// events are the retained retainedFrames by session ID, in order.
	events map[string][]retainedFrame
	// requests logs every request the transport sent.
	requests []fakeRequest
	// handlers, by method and path prefix, override the default answer.
	handlers map[string]fakeHandler
	// streams are the event streams a test opens, to push retainedFrames into a live reader.
	streams map[string][]chan string
	// streamFailures are the event streams left to fail, by session ID.
	streamFailures map[string]int
	// opened is closed once the transport opened its first event stream.
	opened chan struct{}
	// openedOnce guards opened.
	openedOnce sync.Once
}

// retainedFrame is one retained event.
type retainedFrame struct {
	sequence string
	event    map[string]any
}

type fakeRequest struct {
	method, path, query string
	header              http.Header
	body                map[string]any
	rawBody             []byte
}

type fakeHandler func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool

func newControlPlane(t *testing.T) *fakeControlPlane {
	f := &fakeControlPlane{sessions: map[string]map[string]any{}, events: map[string][]retainedFrame{},
		handlers: map[string]fakeHandler{}, streams: map[string][]chan string{}, streamFailures: map[string]int{},
		opened: make(chan struct{})}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := fakeRequest{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, header: r.Header.Clone()}
		if r.Body != nil {
			rec.rawBody, _ = readAll(r)
			_ = json.Unmarshal(rec.rawBody, &rec.body)
		}
		f.mu.Lock()
		f.requests = append(f.requests, rec)
		f.mu.Unlock()
		if handler := f.handlerFor(r.Method, r.URL.Path); handler != nil {
			if handler(w, r, rec) {
				return
			}
		}
		f.route(w, r, rec)
	}))
	t.Cleanup(f.Close)
	return f
}

func (f *fakeControlPlane) handlerFor(method, path string) fakeHandler {
	f.mu.Lock()
	defer f.mu.Unlock()
	if h, ok := f.handlers[method+" "+path]; ok {
		return h
	}
	// A handler registered for a path prefix serves its sub-paths.
	for key, h := range f.handlers {
		if strings.HasPrefix(method+" "+path, key) {
			return h
		}
	}
	return nil
}

// on routes "METHOD /path" (an exact path, or a prefix such as "POST /sessions") to handler. Handler returns
// true when it answered.
func (f *fakeControlPlane) on(route string, handler fakeHandler) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handlers[route] = handler
}

// addSession stores a session row and returns it.
func (f *fakeControlPlane) addSession(id string, fields map[string]any) map[string]any {
	row := map[string]any{"agent_session_id": id, "status": "running", "session_protocol": "session_v1",
		"application_id": "app-1", "application_name": "app", "agent_id": "agent-1", "agent_name": "deployed-agent",
		"workflow_name": "wf", "deployment_name": "dep", "created_at": "2026-12-22T10:00:00Z",
		"updated_at": "2026-12-22T10:00:01Z", "last_event_insert_seq": 0}
	for key, value := range fields {
		row[key] = value
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sessions[id] = row
	return row
}

// setSession replaces fields of a session row.
func (f *fakeControlPlane) setSession(id string, fields map[string]any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	row, ok := f.sessions[id]
	if !ok {
		row = map[string]any{}
		f.sessions[id] = row
	}
	for key, value := range fields {
		row[key] = value
	}
}

// addEvent appends a retained retainedFrame to a session, with the next sequence.
func (f *fakeControlPlane) addEvent(sessionID string, event map[string]any) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	sequence := fmt.Sprintf("seq-%d", len(f.events[sessionID])+1)
	f.events[sessionID] = append(f.events[sessionID], retainedFrame{sequence: sequence, event: event})
	return sequence
}

// openStream registers a live event stream for a session; the test writes SSE lines into the channel. A
// stream the transport opens afterwards follows it.
func (f *fakeControlPlane) openStream(sessionID string) chan string {
	f.mu.Lock()
	defer f.mu.Unlock()
	ch := make(chan string, 64)
	f.streams[sessionID] = append(f.streams[sessionID], ch)
	return ch
}

// failStreams makes the next count event streams of sessionID fail at once, as a dropped connection does:
// the server closes the connection without an answer.
func (f *fakeControlPlane) failStreams(sessionID string, count int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.streamFailures[sessionID] += count
}

// waitOpened waits until the transport opened an event stream.
func (f *fakeControlPlane) waitOpened(t *testing.T) {
	select {
	case <-f.opened:
	case <-time.After(5 * time.Second):
		t.Fatal("the transport opened no event stream")
	}
}

// sent is the requests the transport sent, for assertions.
func (f *fakeControlPlane) sent() []fakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeRequest(nil), f.requests...)
}

func (f *fakeControlPlane) route(w http.ResponseWriter, r *http.Request, rec fakeRequest) {
	path := r.URL.Path
	switch {
	case r.Method == "GET" && path == "/controller":
		answer(w, 200, map[string]any{"version": "test", "features": []string{"encrypted_sessions", "non_default_agents"}})
	case r.Method == "POST" && path == "/sessions":
		f.createSession(w, rec)
	case r.Method == "GET" && path == "/sessions":
		f.listSessions(w, r)
	case strings.HasPrefix(path, "/sessions/"):
		f.sessionRoute(w, r, rec, strings.TrimPrefix(path, "/sessions/"))
	default:
		answer(w, 404, map[string]any{"detail": "Not Found"})
	}
}

func (f *fakeControlPlane) createSession(w http.ResponseWriter, rec fakeRequest) {
	id := rec.body["idempotency_key"].(string)
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, row := range f.sessions {
		if row["idempotency_key"] == id {
			answer(w, 200, map[string]any{"agent_session": row})
			return
		}
	}
	row := map[string]any{"agent_session_id": newID(), "status": "starting", "session_protocol": "session_v1",
		"idempotency_key": id, "application_id": "app-1", "application_name": "app", "agent_id": "agent-1",
		"agent_name": "deployed-agent", "workflow_name": "wf", "deployment_name": "dep",
		"created_at": "2026-12-22T10:00:00Z", "updated_at": "2026-12-22T10:00:01Z", "last_event_insert_seq": 0,
		"content_encrypted": rec.body["content_encrypted"] == true, "created_by_start": true}
	f.sessions[row["agent_session_id"].(string)] = row
	answer(w, 200, map[string]any{"agent_session": row})
}

func (f *fakeControlPlane) listSessions(w http.ResponseWriter, r *http.Request) {
	scope := r.URL.Query().Get("scope")
	f.mu.Lock()
	defer f.mu.Unlock()
	var items []map[string]any
	for _, row := range f.sessions {
		switch scope {
		case "direct_children":
			if row["parent_session_id"] == r.URL.Query().Get("parent_session_id") {
				items = append(items, row)
			}
		default:
			if row["parent_session_id"] == nil {
				items = append(items, row)
			}
		}
	}
	if items == nil {
		items = []map[string]any{}
	}
	answer(w, 200, map[string]any{"items": items, "next": nil})
}

func (f *fakeControlPlane) sessionRoute(w http.ResponseWriter, r *http.Request, rec fakeRequest, rest string) {
	parts := strings.Split(rest, "/")
	sessionID := parts[0]
	f.mu.Lock()
	row, known := f.sessions[sessionID]
	f.mu.Unlock()
	if !known {
		answer(w, 404, map[string]any{"detail": "Session " + sessionID + " was not found"})
		return
	}
	if len(parts) == 1 {
		if r.Method == "GET" {
			answer(w, 200, row)
			return
		}
		answer(w, 405, map[string]any{"detail": "Method Not Allowed"})
		return
	}
	if len(parts) == 2 && r.Method == "POST" && parts[1] == "commands" {
		f.command(w, r, rec, sessionID)
		return
	}
	if len(parts) == 3 && r.Method == "POST" && parts[1] == "callbacks" {
		if handler := f.handlerFor(r.Method, r.URL.Path); handler != nil && handler(w, r, rec) {
			return
		}
		answer(w, 200, map[string]any{"agent_session_id": sessionID, "callback_id": parts[2]})
		return
	}
	switch {
	case parts[1] == "events" && len(parts) == 3 && parts[2] == "history":
		f.history(w, r, sessionID)
	case parts[1] == "events" && r.Method == "GET":
		f.streamEvents(w, r, sessionID)
	case r.Method == "POST":
		f.procedure(w, r, rec, sessionID, strings.Join(parts[1:], "/"))
	default:
		answer(w, 404, map[string]any{"detail": "Not Found"})
	}
}

func (f *fakeControlPlane) history(w http.ResponseWriter, r *http.Request, sessionID string) {
	cursor := r.URL.Query().Get("cursor")
	f.mu.Lock()
	f.workerReady(sessionID)
	retainedFrames := f.events[sessionID]
	f.mu.Unlock()
	start := 0
	if cursor != "" {
		start = len(retainedFrames)
		for i, fr := range retainedFrames {
			if fr.sequence == cursor {
				start = i + 1
				break
			}
		}
	}
	limit := 200
	_, _ = fmt.Sscanf(r.URL.Query().Get("limit"), "%d", &limit)
	end := min(start+limit, len(retainedFrames))
	var out []map[string]any
	for _, fr := range retainedFrames[start:end] {
		out = append(out, map[string]any{"sequence": fr.sequence, "event": fr.event})
	}
	var next any
	if end < len(retainedFrames) && end > start {
		next = retainedFrames[end-1].sequence
	}
	answer(w, 200, map[string]any{"events": out, "nextCursor": next})
}

func (f *fakeControlPlane) streamEvents(w http.ResponseWriter, r *http.Request, sessionID string) {
	f.openedOnce.Do(func() { close(f.opened) })
	f.mu.Lock()
	if f.streamFailures[sessionID] > 0 {
		f.streamFailures[sessionID]--
		f.mu.Unlock()
		if hijacker, ok := w.(http.Hijacker); ok {
			conn, _, err := hijacker.Hijack()
			if err == nil {
				_ = conn.Close()
				return
			}
		}
		answer(w, 500, map[string]any{"detail": "stream failed"})
		return
	}
	f.workerReady(sessionID)
	f.mu.Unlock()
	flusher, ok := w.(http.Flusher)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(200)
	flusher.Flush()
	// Replay the retained history after the cursor, then follow the live channel.
	cursor := r.URL.Query().Get("cursor")
	f.mu.Lock()
	retainedFrames := f.events[sessionID]
	f.mu.Unlock()
	after := false
	if cursor == "" {
		after = true
	}
	for _, fr := range retainedFrames {
		if !after {
			if fr.sequence == cursor {
				after = true
			}
			continue
		}
		writeSSE(w, fr.sequence, fr.event)
	}
	flusher.Flush()
	// A real server keeps the stream open. The test's channel, when it registers one after the open, is
	// waited for; until the client goes away the stream stays open.
	// Each stream follows the next channel the test registered, in order; one registered later is waited for.
	var live chan string
	deadline := time.After(5 * time.Second)
	for live == nil {
		f.mu.Lock()
		if len(f.streams[sessionID]) > 0 {
			live = f.streams[sessionID][0]
			f.streams[sessionID] = f.streams[sessionID][1:]
		}
		f.mu.Unlock()
		if live != nil {
			break
		}
		select {
		case <-r.Context().Done():
			return
		case <-deadline:
			return
		case <-time.After(5 * time.Millisecond):
		}
	}
	for {
		select {
		case <-r.Context().Done():
			return
		case line, open := <-live:
			if !open {
				// The test closed its channel: the server ends the stream.
				return
			}
			_, _ = w.Write([]byte(line))
			flusher.Flush()
		}
	}
}

func writeSSE(w http.ResponseWriter, sequence string, event map[string]any) {
	payload, _ := json.Marshal(map[string]any{"sequence": sequence, "event": event})
	_, _ = fmt.Fprintf(w, "id: %s\ndata: %s\n\n", sequence, payload)
}

func (f *fakeControlPlane) procedure(w http.ResponseWriter, r *http.Request, rec fakeRequest, sessionID, route string) {
	// A handler registered for the route's own path answers it; one registered for "procedure <route>" answers
	// that procedure on every session.
	if handler := f.handlerFor(r.Method, r.URL.Path); handler != nil && handler(w, r, rec) {
		return
	}
	f.mu.Lock()
	handler, ok := f.handlers["procedure "+route]
	f.mu.Unlock()
	if ok && handler(w, r, rec) {
		return
	}
	switch route {
	case "message/send":
		answer(w, 200, map[string]any{"turn_id": "turn-" + newID(), "steered": false})
	case "turn/start":
		answer(w, 200, map[string]any{"turn": map[string]any{"id": "turn-" + newID(), "status": "running"},
			"last_event_id": f.lastSequence(sessionID)})
	default:
		answer(w, 200, map[string]any{"accepted": true, "last_event_id": f.lastSequence(sessionID)})
	}
}

// workerReady is the worker of a Session the test created through POST /sessions reporting it up and waiting:
// the Session's row and its session_updated event say so, once, unless the test keeps it starting or ended it
// itself. The caller holds f.mu.
func (f *fakeControlPlane) workerReady(sessionID string) {
	row, known := f.sessions[sessionID]
	if !known || row["created_by_start"] != true || row["keep_starting"] != nil || row["worker_ready"] == true {
		return
	}
	if row["status"] != "starting" {
		return
	}
	row["status"] = "waiting"
	row["worker_ready"] = true
	sequence := fmt.Sprintf("seq-%d", len(f.events[sessionID])+1)
	f.events[sessionID] = append(f.events[sessionID], retainedFrame{sequence: sequence, event: map[string]any{
		"type": "event", "payload": map[string]any{"type": "session_updated", "session": map[string]any{
			"id": sessionID, "status": "waiting"}}}})
}

// command serves /commands, the fallback of a control plane without the Session protocol routes.
func (f *fakeControlPlane) command(w http.ResponseWriter, r *http.Request, rec fakeRequest, sessionID string) {
	if handler := f.handlerFor(r.Method, r.URL.Path); handler != nil && handler(w, r, rec) {
		return
	}
	answer(w, 200, map[string]any{"agent_session_id": sessionID, "command_id": rec.body["command_id"]})
}

func (f *fakeControlPlane) lastSequence(sessionID string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	retainedFrames := f.events[sessionID]
	if len(retainedFrames) == 0 {
		return ""
	}
	return retainedFrames[len(retainedFrames)-1].sequence
}

func answer(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func sortedIDs(values map[string]any) []string {
	out := make([]string, 0, len(values))
	for key := range values {
		out = append(out, key)
	}
	sort.Strings(out)
	return out
}

func readAll(r *http.Request) ([]byte, error) {
	var buf []byte
	chunk := make([]byte, 4096)
	for {
		n, err := r.Body.Read(chunk)
		buf = append(buf, chunk[:n]...)
		if err != nil {
			return buf, nil
		}
	}
}

func newID() string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012d", idCounter())
}

var counterMu sync.Mutex

func idCounter() int {
	counterMu.Lock()
	defer counterMu.Unlock()
	counter++
	return counter
}

var counter int

var _ = require.NoError
