package tests

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/agentsclient"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app"
)

// controlPlane is a fake Agents API: it answers the routes the CLI uses from the JSON the test registered.
type controlPlane struct {
	*httptest.Server
	agents   map[string]agentsclient.AgentDetailResponse
	listed   []agentsclient.AgentResponse
	nextPage *string
	shutdown []string
	created  []agentsclient.CreateManagedAgentRequest
	// createdBodies are the raw deploy bodies, as the control plane receives them.
	createdBodies []map[string]any
	// createStatus is the status a deploy answers; 0 for 201.
	createStatus int
	createBody   string
}

func newControlPlane(t *testing.T) *controlPlane {
	t.Helper()
	plane := &controlPlane{agents: map[string]agentsclient.AgentDetailResponse{}}
	plane.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/agents":
			next := plane.nextPage
			if r.URL.Query().Get("cursor") != "" {
				// The page after the cursor ends the listing.
				next = nil
			}
			plane.writeJSON(t, w, agentsclient.ListAgentsResponse{Items: plane.listed, NextCursor: next})
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/agents/by-name/"):
			name := strings.TrimPrefix(r.URL.Path, "/agents/by-name/")
			agent, ok := plane.agents[name]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"detail":"not found"}`))
				return
			}
			plane.writeJSON(t, w, agent)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/agents/"):
			id := strings.TrimPrefix(r.URL.Path, "/agents/")
			for _, agent := range plane.agents {
				if agent.AgentID == id {
					plane.writeJSON(t, w, agent)
					return
				}
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"detail":"not found"}`))
		case r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/agents/"):
			plane.shutdown = append(plane.shutdown, strings.TrimPrefix(r.URL.Path, "/agents/"))
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/agents":
			body, _ := io.ReadAll(r.Body)
			var request agentsclient.CreateManagedAgentRequest
			require.NoError(t, json.Unmarshal(body, &request))
			plane.created = append(plane.created, request)
			var raw map[string]any
			_ = json.Unmarshal(body, &raw)
			plane.createdBodies = append(plane.createdBodies, raw)
			if plane.createStatus != 0 {
				w.WriteHeader(plane.createStatus)
				_, _ = w.Write([]byte(plane.createBody))
				return
			}
			w.WriteHeader(http.StatusCreated)
			plane.writeJSON(t, w, agentsclient.ManagedAgentResponse{AgentID: "ag-1", AgentName: request.AgentName,
				Hosting: "managed", ServiceID: stringPointer("dep-1"), IsDefault: true})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(plane.Close)
	return plane
}

func (p *controlPlane) writeJSON(t *testing.T, w http.ResponseWriter, value any) {
	t.Helper()
	require.NoError(t, json.NewEncoder(w).Encode(value))
}

func stringPointer(value string) *string { return &value }

func (p *controlPlane) env() app.Env {
	return app.Env{"MISTRAL_API_KEY": "key", "AGENTS_SDK_DEPLOY_CONTROL_PLANE_URL": p.URL}
}

func TestListWorkspaceAgentsKeepsTheWorkspacesOwn(t *testing.T) {
	plane := newControlPlane(t)
	plane.listed = []agentsclient.AgentResponse{{AgentName: "builtin.x", Source: "builtin"},
		{AgentName: "weather", Source: "workspace", IsActive: true, Managed: true}}
	agents, err := app.ListWorkspaceAgentsFromEnv(context.Background(), plane.env(), false)
	require.NoError(t, err)
	require.Len(t, agents, 1)
	assert.Equal(t, "weather", agents[0].AgentName)
}

func TestListWorkspaceAgentsFollowsEveryPage(t *testing.T) {
	plane := newControlPlane(t)
	plane.listed = []agentsclient.AgentResponse{{AgentName: "a", Source: "workspace"}}
	// The first page names a cursor; the page read with it ends the listing.
	plane.nextPage = stringPointer("cursor-2")
	agents, err := app.ListWorkspaceAgents(context.Background(), "key", plane.URL, nil, false)
	require.NoError(t, err)
	assert.Len(t, agents, 2, "the second page is read with the cursor")
}

func TestListWorkspaceAgentsWordsARefusal(t *testing.T) {
	plane := newControlPlane(t)
	plane.listed = nil
	_, err := app.ListWorkspaceAgents(context.Background(), "key", plane.URL+"/missing", nil, false)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Failed to list agents")
}

func TestShutdownResolvesTheNameThenShutsTheVersionDown(t *testing.T) {
	plane := newControlPlane(t)
	plane.agents["weather"] = agentsclient.AgentDetailResponse{AgentID: "ag-1", AgentName: "weather",
		DeploymentName: "weather", Source: "workspace", Managed: true, IsDefault: true}
	result, err := app.Shutdown(context.Background(), plane.env(), "weather", "")
	require.NoError(t, err)
	assert.Equal(t, "weather", result.AgentName)
	assert.True(t, result.Managed)
	assert.Equal(t, []string{"ag-1"}, plane.shutdown)
}

func TestShutdownRefusesABuiltIn(t *testing.T) {
	plane := newControlPlane(t)
	plane.agents["builtin.x"] = agentsclient.AgentDetailResponse{AgentID: "ag-b", AgentName: "builtin.x", Source: "builtin"}
	_, err := app.Shutdown(context.Background(), plane.env(), "builtin.x", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is a built-in agent and cannot be shut down")
}

func TestShutdownRefusesBothANameAndAnID(t *testing.T) {
	_, err := app.ShutdownAgent(context.Background(), "weather", "ag-1", "key", "http://127.0.0.1:1", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Name the agent, or give the ID of one of its versions, but not both.")
}

func TestShutdownNamesAnUnknownAgent(t *testing.T) {
	plane := newControlPlane(t)
	_, err := app.Shutdown(context.Background(), plane.env(), "nobody", "")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "No agent named nobody in this workspace.")
}

func TestResolveLogSourceRefusesAServedAgent(t *testing.T) {
	plane := newControlPlane(t)
	plane.agents["weather"] = agentsclient.AgentDetailResponse{AgentID: "ag-1", AgentName: "weather",
		DeploymentName: "weather", Source: "workspace", Managed: false}
	_, err := app.ResolveLogSourceOn(context.Background(), "weather", "key", plane.URL, plane.URL, nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is served, not deployed")
}

func TestReadLogsParsesEachFormat(t *testing.T) {
	plane := newControlPlane(t)
	plane.agents["weather"] = agentsclient.AgentDetailResponse{AgentID: "ag-1", AgentName: "weather",
		DeploymentName: "weather", Source: "workspace", Managed: true}
	logs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/weather/logs", r.URL.Path)
		assert.Equal(t, "runtime", r.URL.Query().Get("log_type"))
		assert.Equal(t, "desc", r.URL.Query().Get("order"))
		_, _ = w.Write([]byte(`{"results":[{"body":"2026-10-21T12:00:24Z ERROR core::loop: boom","log_attributes":{"stream":"stderr"}},
			{"body":"{\"event\":\"started\",\"level\":\"info\",\"request_id\":\"r1\"}","log_attributes":{"stream":"stdout"}},
			{"body":"Traceback (most recent call last):","log_attributes":{"stream":"stderr"}},
			{"body":"  File \"x.py\", line 1","log_attributes":{"stream":"stderr"}},
			{"body":"plain text","log_attributes":{"stream":"koyeb"}}]}`))
	}))
	t.Cleanup(logs.Close)
	source := &app.LogSource{AgentName: "weather", DeploymentName: "weather", APIKey: "key", DeploymentsURL: logs.URL}
	lines, err := app.ReadLogs(context.Background(), source, 100, nil)
	require.NoError(t, err)
	require.Len(t, lines, 5)
	// The route answers newest first; ReadLogs returns oldest first.
	assert.True(t, lines[0].IsPlatform())
	assert.True(t, lines[1].IsContinuation(), "a traceback frame follows its line")
	assert.Equal(t, LevelError, *lines[2].Level, "a traceback is an error")
	assert.Equal(t, "started", lines[3].Message)
	assert.Equal(t, "r1", lines[3].Fields["request_id"])
	assert.Equal(t, "core::loop", *lines[4].Logger)
	assert.Equal(t, "boom", lines[4].Message)
}

const (
	LevelError = app.LevelError
)
