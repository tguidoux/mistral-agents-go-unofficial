package tests

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistralai-agents-go/agents"
	"github.com/tguidoux/mistralai-agents-go/internal/transport/remote"
)

func deployment(t *testing.T, f *fakeControlPlane) *remote.Deployment {
	d, err := remote.NewDeployment(f.URL, "test-key", "", "deployed-agent")
	require.NoError(t, err)
	return d
}

func TestOpenReadsTheBoundSessionRow(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, map[string]any{"status": "waiting", "title": "A title"})
	transport, err := remote.NewTransport(deployment(t, f))
	require.NoError(t, err)
	defer transport.Close()

	bound := transport.Bind(sessionID)
	require.NoError(t, bound.Open(context.Background(), nil, sessionID))
	info, err := bound.SessionInfo(context.Background(), sessionID)
	require.NoError(t, err)
	assert.Equal(t, sessionID, info.ID)
	assert.Equal(t, agents.SessionWaiting, info.Status)
	require.NotNil(t, info.Title)
	assert.Equal(t, "A title", *info.Title)
}

func TestOpenOfUnknownSessionIsNotFound(t *testing.T) {
	f := newControlPlane(t)
	transport, _ := remote.NewTransport(deployment(t, f))
	defer transport.Close()
	err := transport.Open(context.Background(), nil, sessionID)
	var notFound *agents.SessionNotFoundError
	require.ErrorAs(t, err, &notFound)
	assert.Equal(t, sessionID, notFound.SessionID)
}

func TestOpenRefusesALegacySession(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, map[string]any{"session_protocol": "legacy_task_protocol"})
	transport, _ := remote.NewTransport(deployment(t, f))
	defer transport.Close()
	err := transport.Open(context.Background(), nil, sessionID)
	var legacy *agents.LegacySessionError
	require.ErrorAs(t, err, &legacy)
}

func TestOpenRefusesANonUUIDSessionID(t *testing.T) {
	f := newControlPlane(t)
	transport, _ := remote.NewTransport(deployment(t, f))
	defer transport.Close()
	err := transport.Open(context.Background(), nil, "not-a-uuid")
	var sdk *agents.SdkError
	require.ErrorAs(t, err, &sdk)
}

func TestOpenMapsAnErrorStatusToAPIStatusError(t *testing.T) {
	f := newControlPlane(t)
	f.on("GET /sessions/"+sessionID, func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		answer(w, 401, map[string]any{"detail": "invalid key"})
		return true
	})
	transport, _ := remote.NewTransport(deployment(t, f))
	defer transport.Close()
	err := transport.Open(context.Background(), nil, sessionID)
	var auth *agents.AuthenticationError
	require.ErrorAs(t, err, &auth)
	assert.ErrorIs(t, err, agents.ErrAgents)
}

func TestOpenBindsTheTransportTheHandleKeeps(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, map[string]any{"status": "running"})
	f.addEvent(sessionID, map[string]any{"type": "event", "payload": map[string]any{"type": "turn_started",
		"turn": map[string]any{"id": "turn-1", "status": "running"}}})
	transport, _ := remote.NewTransport(deployment(t, f))
	defer transport.Close()
	// A Session handle calls Open on its own transport, then reads through the same one.
	require.NoError(t, transport.Open(context.Background(), nil, sessionID))
	state, err := transport.ReadTurn(context.Background(), sessionID, "turn-1")
	require.NoError(t, err)
	assert.Equal(t, "turn-1", state.Record().TurnID)
	assert.IsType(t, agents.Running{}, state)
}

func turnEvent(kind, id, status string, extra map[string]any) map[string]any {
	turn := map[string]any{"id": id, "status": status}
	for key, value := range extra {
		turn[key] = value
	}
	return map[string]any{"type": "event", "payload": map[string]any{"type": kind, "turn": turn}}
}

func messageEntry(id, turnID, role, text string, index int) map[string]any {
	return map[string]any{"type": "event", "payload": map[string]any{"type": "history_entry_added",
		"entry": map[string]any{"type": "message", "id": id, "turn_id": turnID, "role": role, "index": float64(index),
			"content": []any{map[string]any{"type": "text", "text": text}}}}}
}

func readTurn(t *testing.T, f *fakeControlPlane, turnID string) agents.TurnState {
	transport, err := remote.NewTransport(deployment(t, f))
	require.NoError(t, err)
	defer transport.Close()
	require.NoError(t, transport.Open(context.Background(), nil, sessionID))
	state, err := transport.ReadTurn(context.Background(), sessionID, turnID)
	require.NoError(t, err)
	return state
}

func TestReadTurnCompletedFromAssistantText(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	f.addEvent(sessionID, messageEntry("e1", "t1", "user", "hi", 0))
	f.addEvent(sessionID, messageEntry("e2", "t1", "assistant", "hello", 1))
	f.addEvent(sessionID, turnEvent("turn_terminated", "t1", "terminated", map[string]any{
		"termination": map[string]any{"outcome": "completed", "output": nil}, "terminatedEventId": "end-1"}))
	state := readTurn(t, f, "t1")
	completed, ok := state.(agents.Completed)
	require.True(t, ok, "%T", state)
	assert.JSONEq(t, `"hello"`, string(completed.Output))
	require.NotNil(t, completed.Text)
	assert.Equal(t, "hello", *completed.Text)
	// The cursor is the transport's own id of the frame that ended the Turn, never the worker's.
	cursor, _, start, err := remote.DecodeEventID(completed.Cursor, sessionID)
	require.NoError(t, err)
	assert.False(t, start)
	assert.Equal(t, "seq-3", cursor)
}

func TestReadTurnCompletedFromTerminationOutput(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	f.addEvent(sessionID, turnEvent("turn_terminated", "t1", "terminated", map[string]any{
		"termination": map[string]any{"outcome": "completed", "output": map[string]any{"answer": float64(42)},
			"stopReason": "iteration_limit"}}))
	state := readTurn(t, f, "t1")
	completed := state.(agents.Completed)
	assert.JSONEq(t, `{"answer":42}`, string(completed.Output))
	require.NotNil(t, completed.StopReason)
	assert.Equal(t, agents.StopIterationLimit, *completed.StopReason)
}

func TestReadTurnInterruptedAndFailed(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	f.addEvent(sessionID, turnEvent("turn_terminated", "t1", "terminated", map[string]any{
		"termination": map[string]any{"outcome": "cancelled", "cause": "interrupted"}}))
	f.addEvent(sessionID, turnEvent("turn_terminated", "t2", "terminated", map[string]any{
		"termination": map[string]any{"outcome": "failed", "error": map[string]any{
			"message": "boom", "code": "completion_failed", "retryable": true}}}))
	assert.IsType(t, agents.Interrupted{}, readTurn(t, f, "t1"))
	failed, ok := readTurn(t, f, "t2").(agents.Failed)
	require.True(t, ok)
	assert.Equal(t, "boom", failed.Error.Message)
	require.NotNil(t, failed.Error.Code)
	assert.Equal(t, "completion_failed", *failed.Error.Code)
}

func TestReadTurnBlockedOnAnApproval(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	f.addEvent(sessionID, turnEvent("turn_started", "t1", "running", nil))
	f.addEvent(sessionID, map[string]any{"type": "event", "payload": map[string]any{"type": "callback_opened",
		"callback": map[string]any{"id": "cb-1", "kind": "approval", "turnId": "t1", "title": "Run rm?",
			"toolCallId": "call-1", "name": "bash", "input": map[string]any{"cmd": "rm -rf /"}}}})
	state := readTurn(t, f, "t1")
	blocked, ok := state.(agents.Blocked)
	require.True(t, ok, "%T", state)
	require.Len(t, blocked.Callbacks, 1)
	approval, ok := blocked.Callbacks[0].(agents.OpenApproval)
	require.True(t, ok)
	assert.Equal(t, "Run rm?", approval.Request.Title)
	assert.JSONEq(t, `{"cmd":"rm -rf /"}`, string(approval.Request.Input))
}

func TestReadTurnOfUnknownTurnIsNotFound(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	transport, _ := remote.NewTransport(deployment(t, f))
	defer transport.Close()
	require.NoError(t, transport.Open(context.Background(), nil, sessionID))
	_, err := transport.ReadTurn(context.Background(), sessionID, "nope")
	var notFound *agents.TurnNotFoundError
	require.ErrorAs(t, err, &notFound)
}

func TestHistoryDecodesEntriesOfTheSession(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	f.addEvent(sessionID, messageEntry("e1", "t1", "user", "hi", 0))
	f.addEvent(sessionID, map[string]any{"type": "event", "payload": map[string]any{"type": "history_entry_added",
		"entry": map[string]any{"type": "tool_call", "id": "e2", "turn_id": "t1", "tool_call_id": "call-1",
			"name": "bash", "arguments": map[string]any{"cmd": "ls"}, "index": float64(1)}}})
	transport, _ := remote.NewTransport(deployment(t, f))
	defer transport.Close()
	require.NoError(t, transport.Open(context.Background(), nil, sessionID))
	entries, err := transport.History(context.Background(), sessionID)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	message, ok := entries[0].(agents.MessageEntry)
	require.True(t, ok, "%T", entries[0])
	assert.Equal(t, "hi", message.Text())
	call, ok := entries[1].(agents.ToolCallEntry)
	require.True(t, ok, "%T", entries[1])
	assert.Equal(t, "bash", call.Name)
}

func TestLastTurnIsTheNewestTurn(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	f.addEvent(sessionID, turnEvent("turn_started", "t1", "running", nil))
	f.addEvent(sessionID, turnEvent("turn_terminated", "t1", "terminated",
		map[string]any{"termination": map[string]any{"outcome": "completed"}}))
	f.addEvent(sessionID, turnEvent("turn_started", "t2", "running", nil))
	transport, _ := remote.NewTransport(deployment(t, f))
	defer transport.Close()
	require.NoError(t, transport.Open(context.Background(), nil, sessionID))
	last, err := transport.LastTurn(context.Background(), sessionID)
	require.NoError(t, err)
	assert.Equal(t, "t2", last)
}

func TestSubagentsListsDirectChildrenNewestFirst(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	f.addSession(childOne, map[string]any{"parent_session_id": sessionID, "status": "waiting"})
	f.addSession(childTwo, map[string]any{"parent_session_id": sessionID})
	transport, _ := remote.NewTransport(deployment(t, f))
	defer transport.Close()
	require.NoError(t, transport.Open(context.Background(), nil, sessionID))
	children, err := transport.Subagents(context.Background(), sessionID)
	require.NoError(t, err)
	require.Len(t, children, 2)
	require.NotNil(t, children[0].ParentID)
	assert.Equal(t, sessionID, *children[0].ParentID)
	var ids []string
	for _, child := range children {
		ids = append(ids, child.ID)
	}
	assert.ElementsMatch(t, []string{childOne, childTwo}, ids)
	// The listing asks for the direct children of the session, archived ones included.
	var asked bool
	for _, rec := range f.sent() {
		if rec.path == "/sessions" && rec.query != "" {
			asked = strings.Contains(rec.query, "scope=direct_children") &&
				strings.Contains(rec.query, "include_archived=true")
		}
	}
	assert.True(t, asked, "the listing names the scope")
}

func TestListSessionsFiltersByStatusAndStopsAtLimit(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, map[string]any{"status": "waiting"})
	f.addSession(childOne, map[string]any{"status": "running"})
	f.addSession(childTwo, map[string]any{"status": "waiting"})
	transport, _ := remote.NewTransport(deployment(t, f))
	defer transport.Close()
	infos, err := transport.ListSessions(context.Background(), agents.ListSessionsParams{
		Status: agents.SessionWaiting, Limit: 1})
	require.NoError(t, err)
	require.Len(t, infos, 1)
	assert.Equal(t, agents.SessionWaiting, infos[0].Status)
}

func TestListSessionsOfAnUnknownRootIsNotFound(t *testing.T) {
	f := newControlPlane(t)
	f.on("GET /sessions", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		answer(w, 404, map[string]any{"detail": "no such root"})
		return true
	})
	transport, _ := remote.NewTransport(deployment(t, f))
	defer transport.Close()
	_, err := transport.ListSessions(context.Background(), agents.ListSessionsParams{Scope: agents.ScopeTree,
		Root: sessionID})
	var notFound *agents.SessionNotFoundError
	require.ErrorAs(t, err, &notFound)
	assert.Equal(t, sessionID, notFound.SessionID)
}

func openedTransport(t *testing.T, f *fakeControlPlane) *remote.Transport {
	transport, err := remote.NewTransport(deployment(t, f))
	require.NoError(t, err)
	t.Cleanup(transport.Close)
	require.NoError(t, transport.Open(context.Background(), nil, sessionID))
	return transport
}

func TestReadEventsRelaysFramesWithTheTransportsEventIDs(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	f.addEvent(sessionID, turnEvent("turn_started", "t1", "running", nil))
	f.addEvent(sessionID, messageEntry("e1", "t1", "user", "hi", 0))
	transport := openedTransport(t, f)
	events, ended, err := transport.ReadEvents(context.Background(), sessionID, "")
	require.NoError(t, err)
	assert.False(t, ended)
	require.Len(t, events, 2)
	assert.Equal(t, "turn_started", events[0].EventType())
	assert.Equal(t, "entry_added", events[1].EventType())
	// Each id names the session and the frame's sequence, and decodes back to it.
	for i, event := range events {
		cursor, index, start, err := remote.DecodeEventID(event.Header().ID, sessionID)
		require.NoError(t, err)
		assert.False(t, start)
		assert.Equal(t, fmt.Sprintf("seq-%d", i+1), cursor)
		assert.Equal(t, -1, index)
		assert.Equal(t, sessionID, event.Header().SessionID)
	}
	require.NotNil(t, events[0].Header().TurnID)
	assert.Equal(t, "t1", *events[0].Header().TurnID)
}

func TestReadEventsAfterACursorSkipsEarlierFrames(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	f.addEvent(sessionID, turnEvent("turn_started", "t1", "running", nil))
	f.addEvent(sessionID, messageEntry("e1", "t1", "user", "hi", 0))
	f.addEvent(sessionID, messageEntry("e2", "t1", "assistant", "hello", 1))
	transport := openedTransport(t, f)
	after := remote.EncodeEventID(sessionID, "seq-2", -1)
	events, _, err := transport.ReadEvents(context.Background(), sessionID, after)
	require.NoError(t, err)
	require.Len(t, events, 1)
	assert.Equal(t, "entry_added", events[0].EventType())
	cursor, _, _, _ := remote.DecodeEventID(events[0].Header().ID, sessionID)
	assert.Equal(t, "seq-3", cursor)
}

func TestReadEventsResumesInsideAFrameThatYieldedSeveralEvents(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	// A session_updated that terminates the session with a live Turn yields the Turn's termination, then
	// the event itself: two events under one frame.
	f.addEvent(sessionID, turnEvent("turn_started", "t1", "running", nil))
	seq := f.addEvent(sessionID, map[string]any{"type": "event", "payload": map[string]any{
		"type": "session_updated", "session": map[string]any{"id": sessionID, "status": "terminated",
			"termination": map[string]any{"outcome": "cancelled"}}}})
	transport := openedTransport(t, f)
	events, ended, err := transport.ReadEvents(context.Background(), sessionID, "")
	require.NoError(t, err)
	assert.True(t, ended)
	require.Len(t, events, 3, "turn_started, the Turn's termination, then session_updated")
	assert.Equal(t, "turn_ended", events[1].EventType(), "the SDK's own name for a terminated Turn")
	assert.Equal(t, "session_updated", events[2].EventType())
	// The two events of the last frame share its sequence and are told apart by their sub-index.
	first, index, _, _ := remote.DecodeEventID(events[1].Header().ID, sessionID)
	assert.Equal(t, seq, first)
	assert.Equal(t, 0, index)
	second, index, _, _ := remote.DecodeEventID(events[2].Header().ID, sessionID)
	assert.Equal(t, seq, second)
	assert.Equal(t, -1, index, "the last event of a frame carries no sub-index")

	// Resuming after the first of them yields only the second.
	resumed, _, err := transport.ReadEvents(context.Background(), sessionID, events[1].Header().ID)
	require.NoError(t, err)
	require.Len(t, resumed, 1)
	assert.Equal(t, "session_updated", resumed[0].EventType())
}

func TestReadEventsRefusesACursorOfAnotherSession(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	transport := openedTransport(t, f)
	_, _, err := transport.ReadEvents(context.Background(), sessionID, remote.EncodeEventID(childOne, "seq-1", -1))
	var invalid *agents.InvalidCursorError
	require.ErrorAs(t, err, &invalid)
}

func TestWatchClosesWhenTheServerSendsOnTheStream(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	transport := openedTransport(t, f)
	// A reader reads the events it has, then watches for the next change: as Session.Events does.
	_, _, err := transport.ReadEvents(context.Background(), sessionID, "")
	require.NoError(t, err)
	// The live stream the transport opens follows this channel.
	live := f.openStream(sessionID)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	changed, err := transport.Watch(ctx, sessionID)
	require.NoError(t, err)
	// Nothing is sent yet: the channel stays open.
	select {
	case <-changed:
		t.Fatal("Watch closed before the server sent anything")
	case <-time.After(150 * time.Millisecond):
	}
	f.addEvent(sessionID, turnEvent("turn_started", "t1", "running", nil))
	live <- "data: {\"sequence\":\"seq-1\",\"event\":{\"type\":\"event\",\"payload\":{\"type\":\"turn_started\"}}}\n\n"
	select {
	case <-changed:
	case <-ctx.Done():
		t.Fatal("Watch did not close on the server's frame")
	}
}
