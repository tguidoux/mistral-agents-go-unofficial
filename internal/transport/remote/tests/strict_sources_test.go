package tests

import (
	"context"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/transport/remote"
)

func TestStrictSourcesCancelsASessionThatStartedWithoutASource(t *testing.T) {
	t.Setenv("AGENTS_SDK_STRICT_SOURCES", "1")
	assert.True(t, remote.StrictSources())
	f := newControlPlane(t)
	cancels := 0
	f.on("POST /sessions", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		row := f.addSession(newStartedID, map[string]any{"status": "starting", "idempotency_key": "k",
			"created_by_start": true})
		// The start's notice: the connector is not signed in.
		f.events[newStartedID] = append(f.events[newStartedID], retainedFrame{sequence: "seq-1", event: map[string]any{
			"type": "event", "payload": map[string]any{"type": "history_entry_added", "entry": map[string]any{
				"type": "notice", "id": "n1", "index": float64(0), "message": "Connector github is not signed in",
				"details": map[string]any{"source_id": "github", "reason": "not_signed_in"}}}}})
		answer(w, 200, map[string]any{"agent_session": row})
		return true
	})
	f.on("POST /sessions/"+newStartedID+"/cancel", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		cancels++
		answer(w, 200, map[string]any{"accepted": true})
		return true
	})
	transport, _ := remote.NewTransport(deployment(t, f))
	defer transport.Close()
	_, _, err := transport.StartSession(context.Background(), nil, agents.StartRequest{IdempotencyKey: "k"})
	var leftOut *agents.SourcesLeftOutError
	require.ErrorAs(t, err, &leftOut)
	assert.Contains(t, leftOut.Message, "Connector github is not signed in")
	assert.Equal(t, 1, cancels, "the Session is cancelled, so its first Turn stops too")
}

func TestStrictSourcesKeepsASessionWhoseSourcesWork(t *testing.T) {
	t.Setenv("AGENTS_SDK_STRICT_SOURCES", "true")
	f := newControlPlane(t)
	f.on("POST /sessions", func(w http.ResponseWriter, r *http.Request, rec fakeRequest) bool {
		row := f.addSession(newStartedID, map[string]any{"status": "starting", "idempotency_key": "k",
			"created_by_start": true})
		// Only some of the server's tools were left out: the server works.
		f.events[newStartedID] = append(f.events[newStartedID], retainedFrame{sequence: "seq-1", event: map[string]any{
			"type": "event", "payload": map[string]any{"type": "history_entry_added", "entry": map[string]any{
				"type": "notice", "id": "n1", "index": float64(0), "message": "Some tools of fs were left out",
				"details": map[string]any{"source_id": "fs", "reason": "tool_schema_not_object"}}}}})
		answer(w, 200, map[string]any{"agent_session": row})
		return true
	})
	transport, _ := remote.NewTransport(deployment(t, f))
	defer transport.Close()
	sessionID, _, err := transport.StartSession(context.Background(), nil, agents.StartRequest{IdempotencyKey: "k"})
	require.NoError(t, err)
	assert.Equal(t, newStartedID, sessionID)
}

func TestStrictSourcesIsOffByDefaultAndWhenEmpty(t *testing.T) {
	assert.False(t, remote.StrictSources())
	t.Setenv("AGENTS_SDK_STRICT_SOURCES", "  ")
	assert.False(t, remote.StrictSources())
}
