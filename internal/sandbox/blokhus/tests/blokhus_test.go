package tests

import (
	"context"
	"encoding/json"

	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistralai-agents-go/internal/sandbox"
	"github.com/tguidoux/mistralai-agents-go/internal/sandbox/blokhus"
)

type fakeBlokhus struct {
	mu       sync.Mutex
	created  []map[string]any
	commands []map[string]any
	killed   []string
	ttls     []map[string]any
	// delay holds every command this long before it answers.
	delay  time.Duration
	server *httptest.Server
}

func newBlokhus(t *testing.T) *fakeBlokhus {
	t.Helper()
	b := &fakeBlokhus{}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/blokhus/sandboxes", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		b.mu.Lock()
		b.created = append(b.created, body)
		b.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"sandbox_id": "sbx-1"})
	})
	mux.HandleFunc("GET /v1/blokhus/sandboxes/{id}", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"phase": "RUNNING", "metadata": map[string]string{
			"volumes_expire_at": "9999999999"}})
	})
	mux.HandleFunc("DELETE /v1/blokhus/sandboxes/{id}", func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		b.killed = append(b.killed, r.PathValue("id"))
		b.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("PUT /v1/blokhus/sandboxes/{id}/ttl", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		b.mu.Lock()
		b.ttls = append(b.ttls, body)
		b.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("POST /v1/blokhus/sandboxes/{id}/commands", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		b.mu.Lock()
		b.commands = append(b.commands, body)
		command, _ := body["command"].(string)
		delay := b.delay
		b.mu.Unlock()
		time.Sleep(delay)
		stdout, code := "", 0
		switch {
		case strings.Contains(command, "echo hi"):
			stdout = "hi\n"
		case strings.Contains(command, "exit 5"):
			code = 5
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"stdout": stdout, "stderr": "", "exit_code": code})
	})
	mux.HandleFunc("PUT /v1/blokhus/sandboxes/{id}/files", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("POST /v1/blokhus/sandboxes/{id}/pause", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"checkpoint_id": "cp-1"})
	})
	mux.HandleFunc("POST /v1/blokhus/sandboxes/{id}/resume", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("POST /v1/blokhus/sandboxes/{id}/snapshot", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"checkpoint_id": "cp-2"})
	})
	mux.HandleFunc("GET /v1/blokhus/checkpoints", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"checkpoints": []any{}})
	})
	b.server = httptest.NewServer(mux)
	t.Cleanup(b.server.Close)
	return b
}

func newSandbox(t *testing.T, b *fakeBlokhus) *blokhus.Sandbox {
	t.Helper()
	s, err := blokhus.New(blokhus.Definition{Image: "test/image", InstanceType: "small", NamePrefix: "test",
		TTLSeconds: 600})
	require.NoError(t, err)
	s.HTTP = b.server.Client()
	s.BaseURL = b.server.URL
	s.APIKey = func(context.Context) (string, error) { return "key", nil }
	s.RootSessionID = "root-session"
	require.NoError(t, s.Start(context.Background(), sandbox.FirstIdentity))
	return s
}

func TestBlokhusCreatesAndExecutes(t *testing.T) {
	b := newBlokhus(t)
	s := newSandbox(t, b)
	result, err := s.Execute(context.Background(), sandbox.ExecuteRequest{Command: "echo hi", TimeoutSeconds: 10})
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)
	assert.Equal(t, "hi\n", result.Stdout)
	result, err = s.Execute(context.Background(), sandbox.ExecuteRequest{Command: "exit 5", TimeoutSeconds: 10})
	require.NoError(t, err)
	assert.Equal(t, 5, result.ExitCode)
	b.mu.Lock()
	assert.Len(t, b.created, 1)
	assert.Equal(t, "1000m", b.created[0]["resources"].(map[string]any)["cpu_limit"])
	assert.Len(t, b.ttls, 1)
	b.mu.Unlock()
}

func TestBlokhusRefusesMissingCredential(t *testing.T) {
	b := newBlokhus(t)
	s, err := blokhus.New(blokhus.Definition{NamePrefix: "test"})
	require.NoError(t, err)
	s.BaseURL = b.server.URL
	t.Setenv(blokhus.EnvAPIKey, "")
	err = s.Start(context.Background(), sandbox.FirstIdentity)
	var refused *sandbox.RefusedError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, sandbox.RefusalAccessDenied, refused.Type)
}

func TestBlokhusValidate(t *testing.T) {
	_, err := blokhus.New(blokhus.Definition{InstanceType: "2xlarge"})
	assert.ErrorContains(t, err, "does not size instance type")
	_, err = blokhus.New(blokhus.Definition{CheckpointTag: "tag", SetupScript: "true"})
	require.NoError(t, err)
	_, err = blokhus.New(blokhus.Definition{CheckpointTag: "tag"})
	assert.ErrorContains(t, err, "pass a setup_script")
	_, err = blokhus.New(blokhus.Definition{PrivateHosts: []string{"grafana.example.ts.net"}})
	assert.ErrorContains(t, err, "private_hosts only with a network")
	_, err = blokhus.New(blokhus.Definition{PrivateHosts: []string{"bare"}, Egress: sandbox.EgressPolicy{Mode: "allow_all"}})
	assert.ErrorContains(t, err, "full hostname")
	_, err = blokhus.New(blokhus.Definition{Volumes: []blokhus.Volume{{Volume: "v", Path: "/mnt/v"},
		{Volume: "v", Path: "/mnt/w", ReadOnly: true}}})
	assert.ErrorContains(t, err, "read-only, or every one read-write")
	_, err = blokhus.New(blokhus.Definition{Volumes: []blokhus.Volume{{Volume: "v", Path: "relative"}}})
	assert.ErrorContains(t, err, "absolute, normalized path")
}

func TestBlokhusVolumesNeedSource(t *testing.T) {
	b := newBlokhus(t)
	s, err := blokhus.New(blokhus.Definition{NamePrefix: "test", Volumes: []blokhus.Volume{{Volume: "v", Path: "/mnt/v"}}})
	require.NoError(t, err)
	s.BaseURL = b.server.URL
	s.APIKey = func(context.Context) (string, error) { return "key", nil }
	err = s.Start(context.Background(), sandbox.FirstIdentity)
	var refused *sandbox.RefusedError
	require.ErrorAs(t, err, &refused)
	assert.Contains(t, refused.Message, "no volume source")
}

func TestBlokhusPauseResumeCheckpoint(t *testing.T) {
	b := newBlokhus(t)
	s := newSandbox(t, b)
	checkpoint, err := s.Pause(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "cp-1", checkpoint)
	require.NoError(t, s.Resume(context.Background()))
	_, err = s.Checkpoint(context.Background(), "key", "session", 1)
	require.NoError(t, err)
}

func TestBlokhusStop(t *testing.T) {
	b := newBlokhus(t)
	s := newSandbox(t, b)
	require.NoError(t, s.Stop(context.Background()))
	b.mu.Lock()
	assert.Len(t, b.killed, 1)
	b.mu.Unlock()
}

func TestBlokhusCommandOutlastsTheAPITimeout(t *testing.T) {
	b := newBlokhus(t)
	s := newSandbox(t, b)
	// The production client, with an API timeout shorter than the command.
	s.HTTP = nil
	s.APITimeout = 100 * time.Millisecond
	b.mu.Lock()
	b.delay = 400 * time.Millisecond
	b.mu.Unlock()
	result, err := s.Execute(context.Background(), sandbox.ExecuteRequest{Command: "echo hi", TimeoutSeconds: 10})
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)
	assert.Equal(t, "hi\n", result.Stdout)
}
