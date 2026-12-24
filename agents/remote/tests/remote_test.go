package tests

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental"
	_ "github.com/tguidoux/mistral-agents-go-unofficial/agents/remote"
)

const sessionID = "0199c5e1-8a3b-7d42-9f20-3c5e7a2b1d84"

// controlPlane is a minimal Agents control plane: a session row, its retained events and the procedure routes.
type controlPlane struct {
	*httptest.Server
	mu       sync.Mutex
	sessions map[string]map[string]any
	events   map[string][]map[string]any
	requests []string
	// startBodies are the bodies of the session starts, as sent.
	startBodies [][]byte
	// streamOpened and streamClosed receive once per event stream the client opened and went away from.
	streamOpened chan struct{}
	streamClosed chan struct{}
}

func newControlPlane(t *testing.T) *controlPlane {
	c := &controlPlane{sessions: map[string]map[string]any{}, events: map[string][]map[string]any{},
		streamOpened: make(chan struct{}, 16), streamClosed: make(chan struct{}, 16)}
	c.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The control plane is served under the Mistral API root's /v2/agents, where a client with only a
		// server_url finds it.
		r.URL.Path = strings.TrimPrefix(r.URL.Path, "/v2/agents")
		c.mu.Lock()
		c.requests = append(c.requests, r.Method+" "+r.URL.Path)
		c.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/sessions":
			body, _ := io.ReadAll(r.Body)
			c.mu.Lock()
			c.startBodies = append(c.startBodies, body)
			row := map[string]any{"agent_session_id": sessionID, "status": "waiting", "session_protocol": "session_v1",
				"application_id": "app", "application_name": "app", "agent_id": "agent", "agent_name": "deployed-agent",
				"workflow_name": "wf", "deployment_name": "dep", "created_at": "2026-12-22T10:00:00Z",
				"updated_at": "2026-12-22T10:00:01Z"}
			c.sessions[sessionID] = row
			// The worker reports the Session up and waiting, as its first event.
			c.events[sessionID] = []map[string]any{{"sequence": "seq-1", "event": map[string]any{"type": "event",
				"payload": map[string]any{"type": "session_updated", "session": map[string]any{"id": sessionID,
					"status": "waiting"}}}}}
			c.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"agent_session": row})
		case r.Method == "GET" && r.URL.Path == "/controller":
			_ = json.NewEncoder(w).Encode(map[string]any{"version": "test", "features": []string{"encrypted_sessions"}})
		case r.Method == "GET" && r.URL.Path == "/sessions":
			c.mu.Lock()
			items := []map[string]any{}
			for _, row := range c.sessions {
				items = append(items, row)
			}
			c.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"items": items, "next": nil})
		case r.Method == "GET" && r.URL.Path == "/sessions/"+sessionID+"/events/history":
			c.mu.Lock()
			events := c.events[sessionID]
			c.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"events": events, "nextCursor": nil})
		case r.Method == "GET" && r.URL.Path == "/sessions/"+sessionID+"/events":
			// A live stream that stays open and quiet until the client goes away.
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(200)
			w.(http.Flusher).Flush()
			c.streamOpened <- struct{}{}
			<-r.Context().Done()
			c.streamClosed <- struct{}{}
		case r.Method == "GET" && r.URL.Path == "/sessions/"+sessionID:
			c.mu.Lock()
			row := c.sessions[sessionID]
			c.mu.Unlock()
			_ = json.NewEncoder(w).Encode(row)
		case r.Method == "POST" && r.URL.Path == "/sessions/"+sessionID+"/message/send":
			_ = json.NewEncoder(w).Encode(map[string]any{"turn_id": "t1", "steered": false})
		default:
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"detail":"Not Found"}`))
		}
	}))
	t.Cleanup(c.Close)
	return c
}

func TestLoadFromRunsATurnOnADeployedAgent(t *testing.T) {
	c := newControlPlane(t)
	agent, err := agents.LoadFrom(agents.LoadFromOptions{AgentName: "deployed-agent", ServerURL: c.URL, APIKey: "k"})
	require.NoError(t, err)
	require.NotNil(t, agent.Remote())
	assert.Equal(t, "deployed-agent", agent.Name())
	ctx := context.Background()
	session, err := agent.StartSession(ctx)
	require.NoError(t, err)
	assert.Equal(t, sessionID, session.ID())
	turn, err := session.SendMessage(ctx, agents.UserText("hi"))
	require.NoError(t, err)
	assert.Equal(t, "t1", turn.ID())
}

func TestLoadFromRefusesBothOfNameAndID(t *testing.T) {
	_, err := agents.LoadFrom(agents.LoadFromOptions{AgentName: "a", AgentID: sessionID})
	var sdk *agents.SdkError
	require.ErrorAs(t, err, &sdk)
	_, err = agents.LoadFrom(agents.LoadFromOptions{AgentID: "not-a-uuid"})
	require.ErrorAs(t, err, &sdk)
}

func TestClientListsDeployedSessions(t *testing.T) {
	c := newControlPlane(t)
	client, err := agents.NewClient(agents.ClientOptions{APIKey: "k", AgentsURL: c.URL})
	require.NoError(t, err)
	defer client.Close()
	// A session exists once a start created it.
	agent, err := agents.LoadFrom(agents.LoadFromOptions{AgentName: "deployed-agent", Client: client})
	require.NoError(t, err)
	_, err = agent.StartSession(context.Background())
	require.NoError(t, err)
	infos, err := client.ListSessions(context.Background(), agents.ListSessionsParams{})
	require.NoError(t, err)
	require.Len(t, infos, 1)
	assert.Equal(t, sessionID, infos[0].ID)
	// The client binds a session by its ID alone.
	session, err := client.Session(sessionID)
	require.NoError(t, err)
	info, err := session.Info(context.Background())
	require.NoError(t, err)
	assert.Equal(t, sessionID, info.ID)
	// A closed client refuses.
	require.NoError(t, client.Close())
	_, err = client.ListSessions(context.Background(), agents.ListSessionsParams{})
	var sdk *agents.SdkError
	require.ErrorAs(t, err, &sdk)
}

func TestListSessionsOnDeploysThroughTheDefaultClient(t *testing.T) {
	c := newControlPlane(t)
	t.Setenv("MISTRAL_API_KEY", "k")
	t.Setenv("MISTRAL_API_URL", c.URL)
	t.Setenv("AGENTS_SDK_DEPLOY_CONTROL_PLANE_URL", c.URL)
	client, err := agents.NewClient(agents.ClientOptions{})
	require.NoError(t, err)
	infos, err := agents.ListSessionsOn(context.Background(), agents.ListSessionsParams{}, "deployed", client)
	require.NoError(t, err)
	assert.Empty(t, infos)
	_, err = agents.ListSessionsOn(context.Background(), agents.ListSessionsParams{}, "local", client)
	var sdk *agents.SdkError
	require.ErrorAs(t, err, &sdk)
}

func TestLoadSessionReattachesByID(t *testing.T) {
	c := newControlPlane(t)
	agent, err := agents.LoadFrom(agents.LoadFromOptions{AgentName: "deployed-agent", ServerURL: c.URL, APIKey: "k"})
	require.NoError(t, err)
	_, err = agent.StartSession(context.Background())
	require.NoError(t, err)
	session, err := agents.LoadSession(context.Background(), sessionID, c.URL, "k", nil)
	require.NoError(t, err)
	assert.Equal(t, sessionID, session.ID())
}

func TestAgentUploadFileOnADeployedAgent(t *testing.T) {
	c := newControlPlane(t)
	agent, err := agents.LoadFrom(agents.LoadFromOptions{AgentName: "deployed-agent", ServerURL: c.URL, APIKey: "k"})
	require.NoError(t, err)
	// The control plane reserves the upload and confirms its content.
	c.mu.Lock()
	c.requests = nil
	c.mu.Unlock()
	_, err = agent.UploadFile(context.Background(), []byte("hello"), agents.UploadOptions{Name: "notes.txt"})
	// No upload route: the control plane predates uploads.
	var unsupported *agents.UnsupportedSessionProcedureError
	require.ErrorAs(t, err, &unsupported)
}

func TestLocalAgentUploadFileIsUnsupported(t *testing.T) {
	agent, err := agents.New("mistral-small-latest")
	require.NoError(t, err)
	_, err = agent.UploadFile(context.Background(), []byte("hello"), agents.UploadOptions{Name: "notes.txt"})
	var unsupported *agents.UnsupportedSessionProcedureError
	require.ErrorAs(t, err, &unsupported)
}

func TestSessionProtocolClientReadsAndRenamesADeployedSession(t *testing.T) {
	c := newControlPlane(t)
	agent, err := agents.LoadFrom(agents.LoadFromOptions{AgentName: "deployed-agent", ServerURL: c.URL, APIKey: "k"})
	require.NoError(t, err)
	session, err := agent.StartSession(context.Background())
	require.NoError(t, err)
	client := experimental.Attach(session)
	defer client.Close()
	ctx := context.Background()
	info, err := client.Info(ctx)
	require.NoError(t, err)
	assert.Equal(t, "vibe_agents", info.ServerInfo.Name)
	assert.Equal(t, sessionID, client.SessionID())
	sessionInfo, _, err := client.ReadSession(ctx)
	require.NoError(t, err)
	assert.Equal(t, sessionID, sessionInfo.ID)
	assert.NotEmpty(t, client.LastEventID())
	// The control plane has no rename route: the catalog procedure is refused as unsupported.
	_, err = client.Rename(ctx, nil)
	require.Error(t, err)
	_, err = client.ListHistory(ctx, "")
	require.NoError(t, err)
}

func TestSessionProtocolClientOfALocalSessionRefusesTheCatalog(t *testing.T) {
	agent, err := agents.New("mistral-small-latest")
	require.NoError(t, err)
	session, err := agent.Session("local-session")
	require.NoError(t, err)
	client := experimental.Attach(session)
	defer client.Close()
	_, err = client.Rename(context.Background(), nil)
	var unsupported *agents.UnsupportedSessionProcedureError
	require.ErrorAs(t, err, &unsupported)
}

func TestSessionEventsClosesItsStreamWhenTheReaderStops(t *testing.T) {
	c := newControlPlane(t)
	agent, err := agents.LoadFrom(agents.LoadFromOptions{AgentName: "deployed-agent", ServerURL: c.URL, APIKey: "k"})
	require.NoError(t, err)
	session, err := agent.StartSession(context.Background())
	require.NoError(t, err)
	for event, err := range session.Events(context.Background()) {
		require.NoError(t, err)
		require.NotNil(t, event)
		// The pass's watch is following the stream when the reader stops.
		select {
		case <-c.streamOpened:
		case <-time.After(5 * time.Second):
			t.Fatal("the watch opened no stream")
		}
		break
	}
	select {
	case <-c.streamClosed:
	case <-time.After(5 * time.Second):
		t.Fatal("the event stream outlived the reader that stopped")
	}
}
