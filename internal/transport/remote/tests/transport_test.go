package tests

import (
	"context"
	"net/http"
	"testing"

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
