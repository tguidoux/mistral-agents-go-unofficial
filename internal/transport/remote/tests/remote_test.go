package tests

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionsclient"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/transport/remote"
)

const (
	sessionID = "0199c5e1-8a3b-7d42-9f20-3c5e7a2b1d84"
	childOne  = "11111111-1111-4111-8111-111111111111"
	childTwo  = "22222222-2222-4222-8222-222222222222"
)

func TestEventIDRoundTrip(t *testing.T) {
	id := remote.EncodeEventID(sessionID, "cursor one", -1)
	cursor, index, start, err := remote.DecodeEventID(id, sessionID)
	require.NoError(t, err)
	assert.Equal(t, "cursor one", cursor)
	assert.Equal(t, -1, index)
	assert.False(t, start)

	sub := remote.EncodeEventID(sessionID, "c", 2)
	cursor, index, start, err = remote.DecodeEventID(sub, sessionID)
	require.NoError(t, err)
	assert.Equal(t, "c", cursor)
	assert.Equal(t, 2, index)
	assert.False(t, start)

	_, _, start, err = remote.DecodeEventID(remote.EmptyCursorOf(sessionID), sessionID)
	require.NoError(t, err)
	assert.True(t, start)
}

func TestDecodeEventIDRefusesOtherSessionAndGarbage(t *testing.T) {
	other := "11111111-1111-1111-1111-111111111111"
	_, _, _, err := remote.DecodeEventID(remote.EncodeEventID(other, "c", -1), sessionID)
	var invalid *agents.InvalidCursorError
	require.ErrorAs(t, err, &invalid)

	_, _, _, err = remote.DecodeEventID("local:5", sessionID)
	require.ErrorAs(t, err, &invalid)

	_, _, _, err = remote.DecodeEventID(remote.EncodeEventID(sessionID, "c", -1)+".x", sessionID)
	require.ErrorAs(t, err, &invalid)
}

func TestReconciledEventID(t *testing.T) {
	id := remote.EncodeReconciledEventID(sessionID, "c", 1)
	cursor, index, err := remote.SplitReconciledEventID(id, sessionID)
	require.NoError(t, err)
	assert.Equal(t, remote.EncodeEventID(sessionID, "c", -1), cursor)
	assert.Equal(t, 1, index)
}

func product(status sessionsclient.AgentSessionStatus) *sessionsclient.AgentSessionResponse {
	return &sessionsclient.AgentSessionResponse{AgentSessionID: sessionID, Status: status,
		SessionProtocol: sessionsclient.ProtocolSessionV1}
}

func frame(sequence string, event map[string]any) *sessionsclient.ObservedControllerEventResponse {
	return &sessionsclient.ObservedControllerEventResponse{Sequence: sequence, Event: event}
}

func payload(kind string, fields map[string]any) map[string]any {
	fields["type"] = kind
	return map[string]any{"type": "event", "payload": fields}
}

func TestProjectionListsTurnOfUserMessageBeforeItStarts(t *testing.T) {
	p, err := remote.NewProjection(product(sessionsclient.StatusRunning), nil)
	require.NoError(t, err)
	p.Apply(frame("1", payload("history_entry_added", map[string]any{"entry": map[string]any{
		"type": "message", "id": "e1", "role": "user", "turn_id": "turn-1", "index": float64(0)}})))
	assert.Equal(t, "turn-1", p.ActiveTurnID())
	assert.Equal(t, agents.SessionRunning, p.Status())
}

func TestProjectionRefusesLegacySession(t *testing.T) {
	legacy := product(sessionsclient.StatusRunning)
	legacy.SessionProtocol = sessionsclient.ProtocolLegacyTaskProtocol
	_, err := remote.NewProjection(legacy, nil)
	var legacyErr *agents.LegacySessionError
	require.ErrorAs(t, err, &legacyErr)
}

func TestProjectionSkipsMalformedAndLegacyFrames(t *testing.T) {
	p, _ := remote.NewProjection(product(sessionsclient.StatusRunning), nil)
	out := p.Apply(frame("1", map[string]any{"type": "history_update"}))
	assert.Empty(t, out)
	out = p.Apply(frame("2", map[string]any{"type": "event", "payload": map[string]any{"type": "turn_started"}}))
	assert.Empty(t, out)
	assert.Equal(t, 1, p.InvalidFrameCount())
}
