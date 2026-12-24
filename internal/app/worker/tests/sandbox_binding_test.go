package tests

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	agentstesting "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/worker"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// fakeBlokhusAPI answers the Blokhus calls a sandbox makes, and records the snapshots.
type fakeBlokhusAPI struct {
	mu        sync.Mutex
	snapshots int
}

func (f *fakeBlokhusAPI) server(t *testing.T) *httptest.Server {
	mux := http.NewServeMux()
	reply := func(w http.ResponseWriter, body any) { _ = json.NewEncoder(w).Encode(body) }
	mux.HandleFunc("POST /v1/blokhus/sandboxes", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"sandbox_id": "sbx-1"})
	})
	mux.HandleFunc("GET /v1/blokhus/sandboxes/{id}", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"phase": "RUNNING"})
	})
	mux.HandleFunc("DELETE /v1/blokhus/sandboxes/{id}", func(w http.ResponseWriter, _ *http.Request) {})
	mux.HandleFunc("PUT /v1/blokhus/sandboxes/{id}/ttl", func(w http.ResponseWriter, _ *http.Request) {})
	mux.HandleFunc("PUT /v1/blokhus/sandboxes/{id}/files", func(w http.ResponseWriter, _ *http.Request) {})
	mux.HandleFunc("POST /v1/blokhus/sandboxes/{id}/commands", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"stdout": "ok\n", "stderr": "", "exit_code": 0})
	})
	mux.HandleFunc("GET /v1/blokhus/checkpoints", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, map[string]any{"checkpoints": []any{}})
	})
	mux.HandleFunc("POST /v1/blokhus/sandboxes/{id}/snapshot", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		f.snapshots++
		f.mu.Unlock()
		reply(w, map[string]any{"checkpoint_id": "cp-1"})
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func TestSessionSandboxShowsItsProvisioningAndCheckpointsWhenIdle(t *testing.T) {
	api := &fakeBlokhusAPI{}
	server := api.server(t)
	t.Setenv("MISTRAL_API_URL", server.URL)
	t.Setenv("MISTRAL_API_KEY", "key")
	box, err := agents.NewBlokhusSandbox(agents.BlokhusSandboxOptions{MistralSandboxOptions: agents.MistralSandboxOptions{
		Image: ptrString("test/image")}})
	require.NoError(t, err)
	agent, err := agents.New("test-model", agents.WithInstructions("You are a test."),
		agents.WithBuiltins(*agents.BuiltinsNone()), agents.WithEnvironment(box))
	require.NoError(t, err)
	agent, err = agent.Override(agentstesting.NewScriptedModel(
		agentstesting.Call("bash", map[string]any{"command": "ls"}), agentstesting.Reply("done")))
	require.NoError(t, err)

	reader := sdkmetric.NewManualReader()
	metrics := worker.NewRuntimeMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)), func() bool { return true })
	publisher := &recordingPublisher{}
	env := newEnv(t, worker.Options{Agent: agent, EventPublisher: publisher, IdleTimeoutSeconds: 3600,
		RuntimeMetrics: metrics})
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow("submit_command", &sessionworkflow.SystemCommand{Type: "system", Action: "stop"})
	}, time.Second)
	env.ExecuteWorkflow(testSessionWorkflow, startInput(agent, "hi"))
	require.NoError(t, env.GetWorkflowError())

	// The provisioning showed one progress notice, completed ready, as the Task Protocol's progress rows.
	var progress []map[string]any
	for _, event := range publisher.snapshot() {
		var decoded struct {
			Entry struct {
				ID               string `json:"id"`
				GenerationStatus string `json:"generationStatus"`
				Payload          struct {
					Type    string          `json:"type"`
					Content json.RawMessage `json:"content"`
				} `json:"payload"`
			} `json:"entry"`
		}
		require.NoError(t, json.Unmarshal(event, &decoded))
		if decoded.Entry.Payload.Type == sessionworkflow.StateProgress {
			var content map[string]any
			require.NoError(t, json.Unmarshal(decoded.Entry.Payload.Content, &content))
			progress = append(progress, map[string]any{"id": decoded.Entry.ID, "status": decoded.Entry.GenerationStatus,
				"content": content})
		}
	}
	require.Len(t, progress, 2, "opened, then completed")
	assert.Equal(t, progress[0]["id"], progress[1]["id"])
	assert.Equal(t, map[string]any{"status": "started", "title": "Preparing environment", "content": "creating sandbox...",
		"code": "setup_sandbox_create"}, progress[0]["content"])
	assert.Equal(t, map[string]any{"status": "success", "title": "Preparing environment", "content": "environment ready",
		"code": "setup_sandbox_ready"}, progress[1]["content"])
	assert.Equal(t, "complete", progress[1]["status"])

	names := metricNames(t, reader)
	require.Contains(t, names, "agents_platform.agent_runtime.sandbox.provisioning.duration_seconds")
	assert.Equal(t, map[string]any{"service": "agent_runtime", "agent_engine": "agents_sdk", "sandbox": "blokhus",
		"outcome": "ready", "stage": "none", "replacement": "false"},
		names["agents_platform.agent_runtime.sandbox.provisioning.duration_seconds"][0])

	toolCalls := 0.0
	for _, row := range collect(t, reader) {
		if row.([]any)[0] == "agents_platform.agent_runtime.agent_turn.tool_calls" {
			toolCalls += row.([]any)[4].([]any)[0].(float64)
		}
	}
	assert.Equal(t, 1.0, toolCalls, "the Turn's bash call is counted")

	api.mu.Lock()
	defer api.mu.Unlock()
	assert.Equal(t, 1, api.snapshots, "the idle Session's sandbox was checkpointed once")
}

func ptrString(value string) *string { return &value }
