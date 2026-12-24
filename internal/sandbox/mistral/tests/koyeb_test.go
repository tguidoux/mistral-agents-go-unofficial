package tests

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	mistralapi "github.com/tguidoux/mistral-agents-go-unofficial/internal/mistral"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox/mistral"
)

// fakeKoyeb answers the Koyeb API and the sandbox executor.
type fakeKoyeb struct {
	mu          sync.Mutex
	apps        int
	services    map[string]map[string]any
	deleted     []string
	execCalls   []map[string]any
	healthCalls int
	// Ready controls whether the deployment is HEALTHY.
	ready bool
	// Exec answers each command.
	exec   func(command string) (stdout string, code int)
	server *httptest.Server
	mux    *http.ServeMux
}

func newKoyeb(t *testing.T) *fakeKoyeb {
	t.Helper()
	k := &fakeKoyeb{services: map[string]map[string]any{}, ready: true}
	k.exec = func(command string) (string, int) {
		switch {
		case strings.Contains(command, "echo ok"):
			return "ok\n", 0
		case strings.Contains(command, "mkdir -p"):
			return "", 0
		case strings.Contains(command, "exit 7"):
			return "", 7
		}
		return "", 0
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/apps", func(w http.ResponseWriter, _ *http.Request) {
		k.mu.Lock()
		k.apps++
		id := fmt.Sprintf("app-%d", k.apps)
		k.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"app": map[string]any{"id": id}})
	})
	mux.HandleFunc("GET /v1/apps", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"apps": []any{}})
	})
	mux.HandleFunc("DELETE /v1/apps/{id}", func(w http.ResponseWriter, r *http.Request) {
		k.mu.Lock()
		k.deleted = append(k.deleted, r.PathValue("id"))
		k.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("POST /v1/services", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		k.mu.Lock()
		id := fmt.Sprintf("svc-%d", len(k.services)+1)
		k.services[id] = body
		k.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"service": map[string]any{"id": id}})
	})
	mux.HandleFunc("GET /v1/services/{id}", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"service": map[string]any{
			"id": r.PathValue("id"), "app_id": "app-1", "name": "svc-name", "active_deployment_id": "dep-1",
			"latest_deployment_id": "dep-1", "status": "HEALTHY", "created_at": "1970-01-12T13:46:30Z"}})
	})
	mux.HandleFunc("PUT /v1/services/{id}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /v1/deployments/{id}", func(w http.ResponseWriter, _ *http.Request) {
		k.mu.Lock()
		ready := k.ready
		k.mu.Unlock()
		status := "HEALTHY"
		if !ready {
			status = "BUILDING"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"deployment": map[string]any{"status": status,
			"definition": map[string]any{"env": []map[string]string{{"key": "SANDBOX_SECRET", "value": "secret-1"}}},
			"metadata":   map[string]any{"sandbox": map[string]any{"public_url": k.server.URL, "routing_key": "rk"}}}})
	})
	mux.HandleFunc("GET /koyeb-sandbox/health", func(w http.ResponseWriter, _ *http.Request) {
		k.mu.Lock()
		k.healthCalls++
		k.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{"status": "ok"})
	})
	mux.HandleFunc("POST /koyeb-sandbox/run_streaming", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		k.mu.Lock()
		k.execCalls = append(k.execCalls, body)
		command, _ := body["cmd"].(string)
		exec := k.exec
		k.mu.Unlock()
		stdout, code := exec(command)
		w.Header().Set("Content-Type", "text/event-stream")
		for _, line := range strings.SplitAfter(stdout, "\n") {
			if line == "" {
				continue
			}
			event, _ := json.Marshal(map[string]any{"stream": "stdout", "data": line})
			_, _ = fmt.Fprintf(w, "data: %s\n", event)
		}
		event, _ := json.Marshal(map[string]any{"code": code})
		_, _ = fmt.Fprintf(w, "data: %s\n", event)
	})
	mux.HandleFunc("POST /koyeb-sandbox/write_file", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
	})
	k.mux = mux
	k.server = httptest.NewServer(mux)
	t.Cleanup(k.server.Close)
	return k
}

func newSandbox(t *testing.T, k *fakeKoyeb) *mistral.Sandbox {
	t.Helper()
	s := mistral.New(mistral.Definition{Image: "test/image", InstanceType: "small", Region: "fra",
		NamePrefix: "test", TTLSeconds: 600}, mistral.Settings{Token: "tok", Host: k.server.URL})
	s.HTTP = k.server.Client()
	s.RootSessionID = "root-session"
	fakeClock(s)
	require.NoError(t, s.Start(context.Background(), sandbox.FirstIdentity))
	return s
}

// fakeClock makes the sandbox's waits instant: every sleep advances its clock by the sleep.
func fakeClock(s *mistral.Sandbox) {
	now := time.Unix(1_000_000, 0)
	s.Now = func() time.Time { return now }
	s.Sleep = func(d time.Duration) { now = now.Add(d) }
}

func TestKoyebCreatesAndExecutes(t *testing.T) {
	k := newKoyeb(t)
	s := newSandbox(t, k)
	result, err := s.Execute(context.Background(), sandbox.ExecuteRequest{Command: "echo hi", TimeoutSeconds: 10})
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)
	k.mu.Lock()
	assert.Len(t, k.services, 1)
	assert.Greater(t, k.healthCalls, 0)
	engineCalls := len(k.execCalls)
	k.mu.Unlock()
	assert.Greater(t, engineCalls, 2, "readiness probes and the command ran")

	result, err = s.Execute(context.Background(), sandbox.ExecuteRequest{Command: "exit 7", TimeoutSeconds: 10})
	require.NoError(t, err)
	assert.Equal(t, 7, result.ExitCode)
}

func TestKoyebRefusesWithoutToken(t *testing.T) {
	k := newKoyeb(t)
	s := mistral.New(mistral.Definition{NamePrefix: "test"}, mistral.Settings{Host: k.server.URL})
	s.HTTP = k.server.Client()
	err := s.Start(context.Background(), sandbox.FirstIdentity)
	var refused *sandbox.RefusedError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, sandbox.RefusalAccessDenied, refused.Type)
}

func TestKoyebDelete(t *testing.T) {
	k := newKoyeb(t)
	s := newSandbox(t, k)
	require.NoError(t, s.Stop(context.Background()))
	k.mu.Lock()
	assert.Len(t, k.deleted, 1)
	k.mu.Unlock()
}

func TestKoyebWriteFiles(t *testing.T) {
	k := newKoyeb(t)
	s := newSandbox(t, k)
	source, _ := sandbox.InlineFileSource("skill/SKILL.md", "# skill")
	written, err := s.WriteFiles(context.Background(), sandbox.WriteFilesRequest{Root: "/skills", Source: source})
	require.NoError(t, err)
	assert.Regexp(t, `^/tmp/agent-files/`, written.Root)
	k.mu.Lock()
	calls := len(k.execCalls)
	k.mu.Unlock()
	assert.Greater(t, calls, 0)
}

func TestKoyebSetupScript(t *testing.T) {
	k := newKoyeb(t)
	s := mistral.New(mistral.Definition{Image: "test/image", InstanceType: "small", Region: "fra",
		NamePrefix: "test", TTLSeconds: 600, SetupScript: "true"}, mistral.Settings{Token: "tok", Host: k.server.URL})
	s.HTTP = k.server.Client()
	s.RootSessionID = "root-session"
	fakeClock(s)
	require.NoError(t, s.Start(context.Background(), sandbox.FirstIdentity))
	require.NoError(t, s.RunSetupScript(context.Background()))
	k.mu.Lock()
	found := false
	for _, call := range k.execCalls {
		if call["cmd"] == "true" {
			found = true
		}
	}
	k.mu.Unlock()
	assert.True(t, found)
}

func TestKoyebProxyBootstrap(t *testing.T) {
	k := newKoyeb(t)
	bootstrap := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/bootstrap/mistral-api", r.URL.Path)
		_ = json.NewEncoder(w).Encode(map[string]any{"setup_env": map[string]string{"A": "1"},
			"setup_command": "echo setup", "renewal_command": "echo renew", "runtime_env": map[string]string{},
			"expires_at": int(time.Now().Unix()) + 3600})
	}))
	defer bootstrap.Close()
	client, _ := mistralapi.New(mistralapi.WithServerURL(bootstrap.URL), mistralapi.WithAPIKey("k"))
	s := mistral.New(mistral.Definition{Image: "test/image", InstanceType: "small", Region: "fra",
		NamePrefix: "test", TTLSeconds: 600, Proxy: []sandbox.ProxyIntegration{{Type: sandbox.ProxyIntegrationMistralAPI}}},
		mistral.Settings{Token: "tok", Host: k.server.URL})
	s.HTTP = k.server.Client()
	s.Bootstrap = sandbox.NewBootstrapClient(client)
	s.RootSessionID = "root-session"
	fakeClock(s)
	require.NoError(t, s.Start(context.Background(), sandbox.FirstIdentity))
	require.NoError(t, s.ConfigureNewProxy(context.Background()))
	_, err := s.Execute(context.Background(), sandbox.ExecuteRequest{Command: "echo hi", TimeoutSeconds: 10})
	require.NoError(t, err)
	k.mu.Lock()
	defer k.mu.Unlock()
	sourced := false
	for _, call := range k.execCalls {
		if cmd, _ := call["cmd"].(string); strings.HasPrefix(cmd, ". /tmp/sandbox-proxy/") {
			sourced = true
		}
	}
	assert.True(t, sourced, "commands source the proxy environment")
}

func TestKoyebCommandOutlastsTheAPITimeout(t *testing.T) {
	k := newKoyeb(t)
	s := newSandbox(t, k)
	// The production client, with an API timeout shorter than the command.
	s.HTTP = nil
	s.APITimeout = 100 * time.Millisecond
	k.mu.Lock()
	k.exec = func(string) (string, int) {
		time.Sleep(400 * time.Millisecond)
		return "done\n", 0
	}
	k.mu.Unlock()
	result, err := s.Execute(context.Background(), sandbox.ExecuteRequest{Command: "slow", TimeoutSeconds: 10})
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)
	assert.Equal(t, "done\n", result.Stdout)
}
