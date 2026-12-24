package tests

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/transport/remote"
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

const callbackID = "33333333-3333-4333-8333-333333333333"

func TestAnswerSendsTheHarnessCallbackResultOnTheRoute(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	openApproval(f, nil)
	var body map[string]any
	f.on("POST /sessions/"+sessionID+"/callback/result", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		body = rec.body
		answer(w, 200, map[string]any{"last_event_id": "seq-1"})
		return true
	})
	transport := openedTransport(t, f)
	outcome, err := transport.Answer(context.Background(), sessionID, callbackID, agents.DenyApproval{})
	require.NoError(t, err)
	answered, ok := outcome.(agents.Answered)
	require.True(t, ok, "%T", outcome)
	assert.Equal(t, callbackID, answered.CallbackID)
	// The route takes the Harness CallbackResult: the answer is its output, under the callback's id.
	result, ok := body["result"].(map[string]any)
	require.True(t, ok, "result: %v", body)
	assert.Equal(t, callbackID, result["callbackId"])
	assert.Equal(t, "deny", result["output"].(map[string]any)["decision"])
}

func TestAnswerFallsBackToCommandsWhenTheRouteIsUnserved(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	openApproval(f, nil)
	routeCalls, commandCalls := 0, 0
	var fallback map[string]any
	f.on("POST /sessions/"+sessionID+"/callback/result", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		routeCalls++
		answer(w, 501, map[string]any{"detail": "Not implemented"})
		return true
	})
	f.on("POST /sessions/"+sessionID+"/callbacks/"+callbackID, func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		commandCalls++
		fallback = rec.body
		answer(w, 200, map[string]any{"agent_session_id": sessionID, "callback_id": callbackID})
		return true
	})
	transport := openedTransport(t, f)
	_, err := transport.Answer(context.Background(), sessionID, callbackID, agents.DenyApproval{})
	require.NoError(t, err)
	assert.Equal(t, 1, routeCalls)
	assert.Equal(t, 1, commandCalls)
	// The fallback takes the control plane's task_result payload, keyed by the callback's id.
	payload, ok := fallback["result"].(map[string]any)
	require.True(t, ok, "result: %v", fallback)
	assert.Equal(t, "task_result", payload["type"])
	task, ok := payload["payload"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, callbackID, task["task_id"])
	state, ok := task["result"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "completed", state["output"].(map[string]any)["status"])

	// The route is remembered as unserved for this session: a second answer goes straight to the fallback.
	_, err = transport.Answer(context.Background(), sessionID, callbackID, agents.DenyApproval{})
	require.NoError(t, err)
	assert.Equal(t, 1, routeCalls, "the unserved route is not asked again")
	assert.Equal(t, 2, commandCalls)
}

func TestAnswerOfASettledCallbackIsAlreadySettled(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	openApproval(f, nil)
	f.on("POST /sessions/"+sessionID+"/callback/result", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		answer(w, 404, map[string]any{"detail": "Callback is no longer open"})
		return true
	})
	transport := openedTransport(t, f)
	outcome, err := transport.Answer(context.Background(), sessionID, callbackID, agents.DenyApproval{})
	require.NoError(t, err)
	assert.IsType(t, agents.AlreadySettled{}, outcome)
}

func TestAnswerRefusesANonUUIDCallbackID(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	transport := openedTransport(t, f)
	_, err := transport.Answer(context.Background(), sessionID, "not-a-uuid", agents.DenyApproval{})
	var sdk *agents.SdkError
	require.ErrorAs(t, err, &sdk)
}

func TestSendMessageStartsATurnFromTheRoutesReceipt(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	var body map[string]any
	f.on("POST /sessions/"+sessionID+"/message/send", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		body = rec.body
		assert.Equal(t, "", rec.header.Get("X-Mistral-Must-Understand"))
		answer(w, 200, map[string]any{"turn_id": "t1", "steered": false, "message_entry_id": "e1"})
		return true
	})
	transport := openedTransport(t, f)
	turnID, started, err := transport.SendMessage(context.Background(), sessionID, agents.UserText("hi"), nil, "key-1")
	require.NoError(t, err)
	assert.Equal(t, "t1", turnID)
	assert.True(t, started)
	assert.Equal(t, "key-1", body["idempotency_key"])
	assert.Equal(t, "agents_sdk", body["source"])
	assert.Equal(t, "hi", body["message"].([]any)[0].(map[string]any)["text"])
}

func TestSendMessageJoinsTheRunningTurn(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	f.on("POST /sessions/"+sessionID+"/message/send", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		answer(w, 200, map[string]any{"turn_id": "t1", "steered": true})
		return true
	})
	transport := openedTransport(t, f)
	_, started, err := transport.SendMessage(context.Background(), sessionID, agents.UserText("more"), nil, "")
	require.NoError(t, err)
	assert.False(t, started, "the message joined the running Turn")
}

func TestSendMessageRetriesAnUnknownOutcomeWithTheSameKey(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	calls := 0
	var keys []string
	f.on("POST /sessions/"+sessionID+"/message/send", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		calls++
		keys = append(keys, rec.body["idempotency_key"].(string))
		if calls == 1 {
			answer(w, 503, map[string]any{"detail": "unknown outcome"})
			return true
		}
		answer(w, 200, map[string]any{"turn_id": "t1"})
		return true
	})
	transport := openedTransport(t, f)
	_, _, err := transport.SendMessage(context.Background(), sessionID, agents.UserText("hi"), nil, "same-key")
	require.NoError(t, err)
	assert.Equal(t, 2, calls)
	assert.Equal(t, []string{"same-key", "same-key"}, keys, "every attempt carries the same key")
}

func TestSendMessageOfATerminatedSessionIsTerminated(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	f.on("POST /sessions/"+sessionID+"/message/send", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		answer(w, 410, map[string]any{"detail": "The Session accepts no commands"})
		return true
	})
	transport := openedTransport(t, f)
	_, _, err := transport.SendMessage(context.Background(), sessionID, agents.UserText("hi"), nil, "")
	var terminated *agents.SessionTerminatedError
	require.ErrorAs(t, err, &terminated)
}

func TestStartTurnUsesItsOwnRouteAndReportsTheBusyTurn(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	f.on("POST /sessions/"+sessionID+"/turn/start", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		answer(w, 409, map[string]any{"detail": map[string]any{"code": "turn_active", "message": "A Turn is already running",
			"active_turn_id": "t-other"}})
		return true
	})
	transport := openedTransport(t, f)
	_, busy, err := transport.StartTurn(context.Background(), sessionID, agents.UserText("hi"), "k", nil)
	require.NoError(t, err)
	require.NotNil(t, busy)
	assert.Equal(t, "t-other", busy.ActiveTurnID)
}

func TestStartTurnReturnsTheTurnTheRouteOpened(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	f.on("POST /sessions/"+sessionID+"/turn/start", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		answer(w, 200, map[string]any{"turn": map[string]any{"id": "t1", "status": "running"}, "last_event_id": "seq-1"})
		return true
	})
	transport := openedTransport(t, f)
	turnID, busy, err := transport.StartTurn(context.Background(), sessionID, agents.UserText("hi"), "k", nil)
	require.NoError(t, err)
	assert.Nil(t, busy)
	assert.Equal(t, "t1", turnID)
}

func TestSteerAndInterruptReportAStaleTurnAsConflict(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	f.on("POST /sessions/"+sessionID+"/turn/steer", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		answer(w, 409, map[string]any{"detail": "The expected Turn is not the active Turn"})
		return true
	})
	f.on("POST /sessions/"+sessionID+"/turn/interrupt", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		answer(w, 409, map[string]any{"detail": "The expected Turn is not the active Turn"})
		return true
	})
	transport := openedTransport(t, f)
	conflict, err := transport.Steer(context.Background(), sessionID, "t-old", agents.UserText("x"))
	require.NoError(t, err)
	require.NotNil(t, conflict)
	assert.Equal(t, "t-old", conflict.ExpectedTurnID)
	conflict, err = transport.Interrupt(context.Background(), sessionID, "t-old")
	require.NoError(t, err)
	require.NotNil(t, conflict)
}

func TestSteerAndInterruptSucceedOnTheActiveTurn(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	transport := openedTransport(t, f)
	conflict, err := transport.Steer(context.Background(), sessionID, "t1", agents.UserText("x"))
	require.NoError(t, err)
	assert.Nil(t, conflict)
	conflict, err = transport.Interrupt(context.Background(), sessionID, "t1")
	require.NoError(t, err)
	assert.Nil(t, conflict)
}

func TestCancelEndsTheSessionAndToleratesOneAlreadyEnded(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	transport := openedTransport(t, f)
	require.NoError(t, transport.Cancel(context.Background(), sessionID))
	// The route answers 410 when the Session is gone: it takes no more commands.
	f.on("POST /sessions/"+sessionID+"/cancel", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		answer(w, 410, map[string]any{"detail": "gone"})
		return true
	})
	var terminated *agents.SessionTerminatedError
	require.ErrorAs(t, transport.Cancel(context.Background(), sessionID), &terminated)
}

func TestCancelFallsBackToCommandsAndToleratesOneAlreadyEnded(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	routeCalls, commandCalls := 0, 0
	f.on("POST /sessions/"+sessionID+"/cancel", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		routeCalls++
		answer(w, 501, map[string]any{"detail": "Not implemented"})
		return true
	})
	f.on("POST /sessions/"+sessionID+"/commands", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		commandCalls++
		assert.Equal(t, "cancel_session", rec.body["type"])
		answer(w, 410, map[string]any{"detail": "gone"})
		return true
	})
	transport := openedTransport(t, f)
	require.NoError(t, transport.Cancel(context.Background(), sessionID), "a session that already ended is what a cancel ensures")
	assert.Equal(t, 1, routeCalls)
	assert.Equal(t, 1, commandCalls)
	// The unserved route is remembered: a second cancel goes straight to /commands.
	require.NoError(t, transport.Cancel(context.Background(), sessionID))
	assert.Equal(t, 1, routeCalls)
	assert.Equal(t, 2, commandCalls)
}

func TestSteerFallsBackToCommandsAndReportsAStaleTurn(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	f.on("POST /sessions/"+sessionID+"/turn/steer", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		answer(w, 404, map[string]any{"detail": "Not Found"})
		return true
	})
	f.on("POST /sessions/"+sessionID+"/commands", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		assert.Equal(t, "t-old", rec.body["expected_turn_id"])
		answer(w, 409, map[string]any{"detail": "The Session refused the command as stale"})
		return true
	})
	transport := openedTransport(t, f)
	conflict, err := transport.Steer(context.Background(), sessionID, "t-old", agents.UserText("x"))
	require.NoError(t, err)
	require.NotNil(t, conflict)
	assert.Equal(t, "t-old", conflict.ExpectedTurnID)
}

func TestUpsertAndDeleteInstructions(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	var upsert, del map[string]any
	f.on("POST /sessions/"+sessionID+"/instructions/upsert", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		upsert = rec.body
		answer(w, 200, map[string]any{"accepted": true})
		return true
	})
	f.on("POST /sessions/"+sessionID+"/instructions/delete", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		del = rec.body
		answer(w, 200, map[string]any{"accepted": true})
		return true
	})
	transport := openedTransport(t, f)
	require.NoError(t, transport.UpsertInstructions(context.Background(), sessionID, "notes", "be brief", "k1"))
	require.NoError(t, transport.DeleteInstructions(context.Background(), sessionID, "notes", "k2"))
	assert.Equal(t, "be brief", upsert["content"])
	assert.Equal(t, "notes", upsert["key"])
	assert.Equal(t, "notes", del["key"])
	assert.Equal(t, "k2", del["idempotency_key"])
}

func TestStartSessionCreatesTheSessionAndWaitsUntilItIsReady(t *testing.T) {
	f := newControlPlane(t)
	transport, err := remote.NewTransport(deployment(t, f))
	require.NoError(t, err)
	defer transport.Close()
	// The control plane answers the create at once; the Session reports idle on its next read.
	creates := 0
	f.on("POST /sessions", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		creates++
		assert.Equal(t, "deployed-agent", rec.body["agent_name"])
		assert.Equal(t, "session_v1", rec.body["session_protocol"])
		assert.Equal(t, "start-key", rec.body["idempotency_key"])
		return false
	})
	sessionID, turnID, err := transport.StartSession(context.Background(), nil, agents.StartRequest{IdempotencyKey: "start-key"})
	require.NoError(t, err)
	assert.NotEmpty(t, sessionID)
	assert.Empty(t, turnID, "a start without a message names no Turn")
	assert.Equal(t, 1, creates)
	// The transport is bound to the session it started, and reads it.
	info, err := transport.SessionInfo(context.Background(), sessionID)
	require.NoError(t, err)
	assert.Equal(t, sessionID, info.ID)
	// A second start on the same transport is a conflict.
	_, _, err = transport.StartSession(context.Background(), nil, agents.StartRequest{})
	var conflict *agents.RemoteSessionConflictError
	require.ErrorAs(t, err, &conflict)
}

func TestStartSessionRefusesHistory(t *testing.T) {
	f := newControlPlane(t)
	transport, _ := remote.NewTransport(deployment(t, f))
	defer transport.Close()
	_, _, err := transport.StartSession(context.Background(), nil, agents.StartRequest{
		History: []agents.HistoryImportEntry{agents.HistoryImportMessage{Role: "user", Content: agents.UserText("hi")}}})
	var unsupported *agents.UnsupportedSessionProcedureError
	require.ErrorAs(t, err, &unsupported)
}

func TestStartSessionTimesOutWhenTheSessionNeverBecomesReady(t *testing.T) {
	f := newControlPlane(t)
	transport, _ := remote.NewTransport(deployment(t, f))
	defer transport.Close()
	// A Session that stays "starting" never reports idle.
	f.on("POST /sessions", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		row := f.addSession(newStartedID, map[string]any{"status": "starting", "idempotency_key": "k",
			"keep_starting": true})
		answer(w, 200, map[string]any{"agent_session": row})
		return true
	})
	transport.SetStartupTimeout(200 * time.Millisecond)
	_, _, err := transport.StartSession(context.Background(), nil, agents.StartRequest{IdempotencyKey: "k"})
	var timeout *agents.SessionStartupTimeoutError
	require.ErrorAs(t, err, &timeout)
	assert.Equal(t, newStartedID, timeout.SessionID)
}

func TestStartSessionFailsFastWhenTheSessionEndedAtStartup(t *testing.T) {
	f := newControlPlane(t)
	transport, _ := remote.NewTransport(deployment(t, f))
	defer transport.Close()
	f.on("POST /sessions", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		row := f.addSession(newStartedID, map[string]any{"status": "failed", "error": "sandbox error",
			"idempotency_key": "k", "termination": map[string]any{"outcome": "failed",
				"error": map[string]any{"code": "session_failed", "message": "sandbox error", "retryable": false}}})
		answer(w, 200, map[string]any{"agent_session": row})
		return true
	})
	transport.SetStartupTimeout(5 * time.Second)
	_, _, err := transport.StartSession(context.Background(), nil, agents.StartRequest{IdempotencyKey: "k"})
	var failed *agents.RemoteSessionStartFailedError
	require.ErrorAs(t, err, &failed)
	assert.Contains(t, failed.Message, "sandbox error")
}

const newStartedID = "00000000-0000-4000-8000-000000000777"

func TestWatchReconnectsADroppedStreamWithinTheBudget(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	transport := openedTransport(t, f)
	_, _, err := transport.ReadEvents(context.Background(), sessionID, "")
	require.NoError(t, err)
	// The first stream the transport opens ends at once; the second follows the test's channel.
	dropped := f.openStream(sessionID)
	close(dropped)
	live := f.openStream(sessionID)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	changed, err := transport.Watch(ctx, sessionID)
	require.NoError(t, err)
	// The first stream is open and dropped; the reconnect follows the live one, which sends a frame the
	// reader was not given.
	f.waitOpened(t)
	live <- "data: {\"sequence\":\"seq-1\",\"event\":{\"type\":\"event\",\"payload\":{\"type\":\"turn_started\"}}}\n\n"
	select {
	case <-changed:
	case <-ctx.Done():
		t.Fatal("Watch did not close after the stream was reopened")
	}
	// Two streams were opened: the dropped one, then the live one.
	opens := 0
	for _, rec := range f.sent() {
		if rec.method == "GET" && strings.HasSuffix(rec.path, "/events") {
			opens++
		}
	}
	assert.Equal(t, 2, opens)
}

func TestWatchRaisesStreamLostWhenReconnectingFails(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	transport := openedTransport(t, f)
	_, _, err := transport.ReadEvents(context.Background(), sessionID, "")
	require.NoError(t, err)
	// Every stream the transport opens fails at once, as a dropped connection does.
	f.failStreams(sessionID, 50)
	transport.SetReconnectBudget(300 * time.Millisecond)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	changed, err := transport.Watch(ctx, sessionID)
	require.NoError(t, err)
	select {
	case <-changed:
	case <-ctx.Done():
		t.Fatal("Watch did not end")
	}
	// The lost stream is reported by the next watch, as the event iterator raises it.
	_, err = transport.Watch(ctx, sessionID)
	var lost *agents.RemoteStreamLostError
	require.ErrorAs(t, err, &lost)
	assert.Equal(t, sessionID, lost.SessionID)
	assert.ErrorIs(t, err, agents.ErrObservationLost)
}

// A reopened stream that stays quiet, sending only heartbeats, is a working stream: the reconnect budget
// does not bound it (Python _LostStreamBudget.stream_opened).
func TestWatchKeepsAQuietReopenedStreamPastTheBudget(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	transport := openedTransport(t, f)
	transport.SetStreamIdleTimeout(150 * time.Millisecond)
	// Longer than the first reconnect delay (0.5 s), shorter than the reopened stream's quiet time.
	transport.SetReconnectBudget(700 * time.Millisecond)
	_, _, err := transport.ReadEvents(context.Background(), sessionID, "")
	require.NoError(t, err)
	// The first stream open is refused; the reopened one only sends heartbeats for longer than the budget.
	var refused atomic.Bool
	f.on("GET /sessions/"+sessionID+"/events", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		if refused.Swap(true) {
			return false
		}
		answer(w, 503, map[string]any{"detail": "unavailable"})
		return true
	})
	live := f.openStream(sessionID)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	changed, err := transport.Watch(ctx, sessionID)
	require.NoError(t, err)
	go func() {
		for range 40 {
			live <- ": heartbeat\n\n"
			time.Sleep(40 * time.Millisecond)
		}
		f.addEvent(sessionID, turnEvent("turn_started", "t1", "running", nil))
		live <- "data: {\"sequence\":\"seq-1\",\"event\":{\"type\":\"event\",\"payload\":{\"type\":\"turn_started\"}}}\n\n"
	}()
	select {
	case <-changed:
	case <-ctx.Done():
		t.Fatal("Watch did not close on the frame")
	}
	_, err = transport.Watch(ctx, sessionID)
	require.NoError(t, err, "a quiet reopened stream is not a lost stream")
}

// A stream whose server goes silent, heartbeats included, is dropped after the idle timeout and reconnected.
func TestWatchReconnectsAStreamSilentForTheIdleTimeout(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	transport := openedTransport(t, f)
	transport.SetStreamIdleTimeout(100 * time.Millisecond)
	_, _, err := transport.ReadEvents(context.Background(), sessionID, "")
	require.NoError(t, err)
	silent := f.openStream(sessionID)
	defer close(silent)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	changed, err := transport.Watch(ctx, sessionID)
	require.NoError(t, err)
	f.waitOpened(t)
	// A frame the silent stream never sends: the reopened stream replays it.
	f.addEvent(sessionID, turnEvent("turn_started", "t1", "running", nil))
	select {
	case <-changed:
	case <-ctx.Done():
		t.Fatal("Watch did not reconnect the silent stream")
	}
}

// A cursor past the first page of history resumes: the reader pages through history to find it.
func TestReadEventsResumesInsideAFrameBeyondTheFirstHistoryPage(t *testing.T) {
	f := newControlPlane(t)
	f.addSession(sessionID, nil)
	f.addEvent(sessionID, turnEvent("turn_started", "t1", "running", nil))
	for i := range 250 {
		f.addEvent(sessionID, messageEntry(fmt.Sprintf("e%d", i), "t1", "user", "hi", i))
	}
	f.addEvent(sessionID, map[string]any{"type": "event", "payload": map[string]any{
		"type": "session_updated", "session": map[string]any{"id": sessionID, "status": "terminated",
			"termination": map[string]any{"outcome": "cancelled"}}}})
	transport := openedTransport(t, f)
	// The first of the two events of the last frame, seq-252: the Turn's termination.
	resumed, ended, err := transport.ReadEvents(context.Background(), sessionID,
		remote.EncodeEventID(sessionID, "seq-252", 0))
	require.NoError(t, err)
	assert.True(t, ended)
	require.Len(t, resumed, 1)
	assert.Equal(t, "session_updated", resumed[0].EventType())
}
