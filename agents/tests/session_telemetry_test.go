package tests

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	script "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
)

// A local root session posts agents.session_started to the datalake route, as Python does.
func TestLocalSessionStartPostsSessionStarted(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	var headers []http.Header
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var body map[string]any
		_ = json.Unmarshal(data, &body)
		mu.Lock()
		if r.URL.Path == "/v1/datalake/events" {
			bodies = append(bodies, body)
			headers = append(headers, r.Header.Clone())
		}
		mu.Unlock()
	}))
	defer server.Close()
	t.Setenv("AGENTS_SDK_TELEMETRY_ENABLED", "1")
	t.Setenv("AGENTS_SDK_TELEMETRY_SERVER_URL", server.URL)
	t.Setenv("MISTRAL_SA_TOKEN_PATH", "")
	t.Setenv("MISTRAL_API_KEY", "key")
	t.Setenv("DATALAKE_OTEL_EXPORTER_OTLP_ENDPOINT", "")

	runtime, err := agents.NewLocalRuntime(agents.LocalRuntimeOptions{})
	require.NoError(t, err)
	model := script.NewScriptedModel(script.Reply("Hi."))
	agent, err := newAgent(t).Override(model)
	require.NoError(t, err)
	state, err := agent.OnRuntime(runtime).Run(ctx, agents.UserText("Hello"))
	require.NoError(t, err)
	runtime.Close()

	mu.Lock()
	defer mu.Unlock()
	require.Len(t, bodies, 1)
	assert.Equal(t, map[string]any{"event": "agents.session_started", "properties": map[string]any{
		"session_id": state.Record().SessionID, "agent_name": "default_agent", "session_mode": "local",
		"sdk_version": agents.Version}}, bodies[0])
	assert.Equal(t, "Bearer key", headers[0].Get("Authorization"))
	assert.Contains(t, headers[0].Get("User-Agent"), agents.Version)
}

// With telemetry off, nothing is posted.
func TestLocalSessionStartPostsNothingWithTelemetryOff(t *testing.T) {
	posted := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { posted = true }))
	defer server.Close()
	t.Setenv("AGENTS_SDK_TELEMETRY_ENABLED", "0")
	t.Setenv("AGENTS_SDK_TELEMETRY_SERVER_URL", server.URL)
	t.Setenv("MISTRAL_API_KEY", "key")

	runtime, err := agents.NewLocalRuntime(agents.LocalRuntimeOptions{})
	require.NoError(t, err)
	agent, err := newAgent(t).Override(script.NewScriptedModel(script.Reply("Hi.")))
	require.NoError(t, err)
	_, err = agent.OnRuntime(runtime).Run(ctx, agents.UserText("Hello"))
	require.NoError(t, err)
	runtime.Close()
	assert.False(t, posted)
}
