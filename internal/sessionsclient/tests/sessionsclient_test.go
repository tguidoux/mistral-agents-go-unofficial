package tests

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionsclient"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/vibehttp"
)

func TestApplyPatchOperations(t *testing.T) {
	doc := func() map[string]any {
		return map[string]any{"a": map[string]any{"b": "x", "n": float64(1)}, "list": []any{"p", "q"}}
	}
	d := doc()
	require.True(t, sessionsclient.ApplyPatch(d, map[string]any{"op": "append", "path": "/a/b", "value": "y"}))
	assert.Equal(t, "xy", d["a"].(map[string]any)["b"])

	d = doc()
	require.True(t, sessionsclient.ApplyPatch(d, map[string]any{"op": "replace", "path": "/a/n", "value": float64(2)}))
	assert.Equal(t, float64(2), d["a"].(map[string]any)["n"])

	d = doc()
	require.True(t, sessionsclient.ApplyPatch(d, map[string]any{"op": "add", "path": "/list/1", "value": "z"}))
	assert.Equal(t, []any{"p", "z", "q"}, d["list"])

	d = doc()
	require.True(t, sessionsclient.ApplyPatch(d, map[string]any{"op": "remove", "path": "/list/0"}))
	assert.Equal(t, []any{"q"}, d["list"])

	// A replace of a missing member, an unsupported op and a bad path are refused.
	d = doc()
	assert.False(t, sessionsclient.ApplyPatch(d, map[string]any{"op": "replace", "path": "/a/missing", "value": 1}))
	assert.False(t, sessionsclient.ApplyPatch(d, map[string]any{"op": "move", "path": "/a/b"}))
	assert.False(t, sessionsclient.ApplyPatch(d, map[string]any{"op": "remove", "path": "a/b"}))
}

func TestRenderedSessionWaitingForInput(t *testing.T) {
	r := sessionsclient.NewRenderedSessionV1()
	apply := func(kind string, fields map[string]any) {
		fields["type"] = kind
		r.Apply(map[string]any{"type": "event", "payload": fields})
	}
	apply("session_updated", map[string]any{"session": map[string]any{"status": "waiting"}})
	assert.True(t, r.WaitingForInput())
	apply("history_entry_added", map[string]any{"entry": map[string]any{"type": "message", "id": "e", "index": float64(0)}})
	assert.False(t, r.WaitingForInput(), "a new turn's entry clears the latch")
	apply("history_entry_added", map[string]any{"entry": map[string]any{"type": "notice", "id": "n", "index": float64(1)}})
	assert.False(t, r.WaitingForInput(), "a sidecar entry changes nothing")
	apply("callback_opened", map[string]any{"callback": map[string]any{"id": "0199c5e1-8a3b-7d42-9f20-3c5e7a2b1d84", "kind": "approval", "title": "ok?"}})
	assert.True(t, r.WaitingForInput(), "a blocking callback blocks")
	assert.NotNil(t, r.BlockingCallback())
	r.ResolveCallback("0199c5e1-8a3b-7d42-9f20-3c5e7a2b1d84")
	assert.False(t, r.WaitingForInput())
}

// fake is a control plane whose answers a test scripts.
type fake struct {
	*httptest.Server
	requests []recorded
}

type recorded struct {
	method, path string
	header       http.Header
	body         []byte
}

func newFake(t *testing.T, handler func(w http.ResponseWriter, r *http.Request, rec recorded)) *fake {
	f := &fake{}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		rec := recorded{method: r.Method, path: r.URL.Path, header: r.Header.Clone(), body: body}
		f.requests = append(f.requests, rec)
		handler(w, r, rec)
	}))
	t.Cleanup(f.Close)
	return f
}

func jsonAnswer(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func TestCreateSessionSendsMustUnderstandHeader(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, rec recorded) {
		assert.Equal(t, "/sessions", r.URL.Path)
		var body map[string]any
		require.NoError(t, json.Unmarshal(rec.body, &body))
		assert.Equal(t, "session_v1", body["session_protocol"])
		assert.Equal(t, "deployed-agent", body["agent_name"])
		assert.Equal(t, "Bearer key", rec.header.Get("Authorization"))
		assert.Equal(t, vibehttp.UserAgent, rec.header.Get("User-Agent"))
		assert.Equal(t, "content_encrypted", rec.header.Get("X-Mistral-Must-Understand"))
		jsonAnswer(w, 200, map[string]any{"agent_session": map[string]any{
			"agent_session_id": "s1", "status": "waiting", "session_protocol": "session_v1"}})
	})
	client, err := sessionsclient.New(f.URL, "key", nil)
	require.NoError(t, err)
	started, err := client.CreateSession(context.Background(), sessionsclient.StartAgentSessionRequest{
		IDempotencyKey: "k", AgentName: strp("deployed-agent"), ContentEncrypted: true})
	require.NoError(t, err)
	assert.Equal(t, "s1", started.AgentSession.AgentSessionID)
	assert.True(t, started.AgentSession.HasEnded() == false)
}

func TestGetSessionMapsErrorStatusAndDetail(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, rec recorded) {
		jsonAnswer(w, 404, map[string]any{"detail": "Session nope was not found"})
	})
	client, _ := sessionsclient.New(f.URL, "key", nil)
	_, err := client.GetSession(context.Background(), "nope")
	var apiErr *vibehttp.APIResponseError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, 404, apiErr.StatusCode)
	assert.Equal(t, "Session nope was not found", apiErr.Detail)
	assert.Contains(t, err.Error(), "Sessions API answered 404")
}

func TestStreamSessionEventsParsesSSEAndSkipsMalformedFrames(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, rec recorded) {
		assert.Equal(t, "cur", r.URL.Query().Get("cursor"))
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "id: 1\nevent: x\ndata: {\"sequence\":\"1\",\"event\":{\"type\":\"a\"}}\n\n")
		io.WriteString(w, ": heartbeat\n\n")
		io.WriteString(w, "data: not json\n\n")
		io.WriteString(w, "data: {\"sequence\":\"2\",\"event\":{\"type\":\"b\"}}\n\n")
	})
	client, _ := sessionsclient.New(f.URL, "key", nil)
	opened, activity := 0, 0
	next, closeStream, err := client.StreamSessionEvents(context.Background(), "s1", "cur",
		func() { opened++ }, func() { activity++ })
	require.NoError(t, err)
	defer closeStream()
	first, ok, err := next()
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "1", first.Sequence)
	second, ok, err := next()
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "2", second.Sequence)
	_, ok, err = next()
	require.NoError(t, err)
	assert.False(t, ok)
	assert.Equal(t, 1, opened)
	// on_activity is called for each line the server sends, heartbeat comments included.
	assert.Equal(t, 10, activity)
}

func TestStreamSessionEventsRaisesErrorStatus(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, rec recorded) {
		jsonAnswer(w, 401, map[string]any{"detail": "bad key"})
	})
	client, _ := sessionsclient.New(f.URL, "key", nil)
	_, _, err := client.StreamSessionEvents(context.Background(), "s1", "", nil, nil)
	var apiErr *vibehttp.APIResponseError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, 401, apiErr.StatusCode)
}

func TestPostProcedureLogsIgnoredFieldsHeader(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, rec recorded) {
		assert.Equal(t, "/sessions/s1/message/send", r.URL.Path)
		assert.Equal(t, "", rec.header.Get("X-Mistral-Must-Understand"))
		w.Header().Set("X-Mistral-Ignored-Fields", "output_type")
		jsonAnswer(w, 200, map[string]any{"last_event_id": "x"})
	})
	client, _ := sessionsclient.New(f.URL, "key", nil)
	raw, err := client.SendMessage(context.Background(), "s1", sessionsclient.MessageSendRequest{
		IDempotencyKey: "k", Message: json.RawMessage(`[{"type":"text","text":"hi"}]`), Source: "agents_sdk"})
	require.NoError(t, err)
	assert.JSONEq(t, `{"last_event_id":"x"}`, string(raw))
}

func TestSubmitMessageTurns409IntoCommandRejected(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, rec recorded) {
		jsonAnswer(w, 409, map[string]any{"detail": "expected turn t1, active t2"})
	})
	client, _ := sessionsclient.New(f.URL, "key", nil)
	_, err := client.SubmitMessage(context.Background(), "s1", sessionsclient.SubmitAgentMessageRequest{
		ExpectedTurnID: strp("t1")})
	var rejected *sessionsclient.CommandRejectedError
	require.ErrorAs(t, err, &rejected)
	assert.Equal(t, "expected turn t1, active t2", rejected.Message)
}

func TestListSessionsSendsScopeParameters(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, rec recorded) {
		q := r.URL.Query()
		assert.Equal(t, "direct_children", q.Get("scope"))
		assert.Equal(t, "parent-1", q.Get("parent_session_id"))
		assert.Equal(t, "true", q.Get("include_archived"))
		assert.Equal(t, "50", q.Get("limit"))
		jsonAnswer(w, 200, map[string]any{"items": []any{}, "next": nil})
	})
	client, _ := sessionsclient.New(f.URL, "key", nil)
	page, err := client.ListSessions(context.Background(), sessionsclient.DirectChildrenScope("parent-1"), true, 50, "")
	require.NoError(t, err)
	assert.Empty(t, page.Items)
}

func strp(s string) *string { return &s }

func TestStreamSessionEventsEndsAStreamSilentForTheIdleTimeout(t *testing.T) {
	f := newFake(t, func(w http.ResponseWriter, r *http.Request, rec recorded) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		for range 6 {
			io.WriteString(w, ": heartbeat\n\n")
			w.(http.Flusher).Flush()
			time.Sleep(30 * time.Millisecond)
		}
		<-r.Context().Done()
	})
	client, _ := sessionsclient.New(f.URL, "key", nil)
	client.SetStreamIdleTimeout(100 * time.Millisecond)
	activity := 0
	next, closeStream, err := client.StreamSessionEvents(context.Background(), "s1", "", nil, func() { activity++ })
	require.NoError(t, err)
	defer closeStream()
	_, _, err = next()
	var timeout *vibehttp.TimeoutError
	require.ErrorAs(t, err, &timeout)
	// The heartbeats kept the stream open until the server went silent.
	assert.Equal(t, 12, activity)
}
