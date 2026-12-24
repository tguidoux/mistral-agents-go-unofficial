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
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox/blokhus"
)

type fakeBlokhus struct {
	mu       sync.Mutex
	created  []map[string]any
	commands []map[string]any
	killed   []string
	ttls     []map[string]any
	// delay holds every command this long before it answers.
	delay time.Duration
	// createFor answers a create; nil creates "sbx-1".
	createFor func(body map[string]any) (int, map[string]any)
	// dockerExit is the exit code of the Docker readiness probe.
	dockerExit int
	paused     []map[string]any
	server     *httptest.Server
	mux        *http.ServeMux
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
		createFor := b.createFor
		b.mu.Unlock()
		if createFor != nil {
			status, reply := createFor(body)
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(reply)
			return
		}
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
		case strings.Contains(command, "docker info"):
			b.mu.Lock()
			code = b.dockerExit
			b.mu.Unlock()
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"stdout": stdout, "stderr": "", "exit_code": code})
	})
	mux.HandleFunc("PUT /v1/blokhus/sandboxes/{id}/files", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("POST /v1/blokhus/sandboxes/{id}/pause", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		b.mu.Lock()
		b.paused = append(b.paused, map[string]any{"id": r.PathValue("id"), "body": body})
		b.mu.Unlock()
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
	b.mux = mux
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

func newDefinitionSandbox(t *testing.T, b *fakeBlokhus, def blokhus.Definition) *blokhus.Sandbox {
	t.Helper()
	s, err := blokhus.New(def)
	require.NoError(t, err)
	s.HTTP = b.server.Client()
	s.BaseURL = b.server.URL
	s.APIKey = func(context.Context) (string, error) { return "key", nil }
	s.RootSessionID = "root-session"
	return s
}

// TestBlokhusCheckpointRefusedFallsBack starts empty when Blokhus refuses the checkpoint, as Python does for a
// missing or refused one, under a key of its own.
func TestBlokhusCheckpointRefusedFallsBack(t *testing.T) {
	b := newBlokhus(t)
	b.createFor = func(body map[string]any) (int, map[string]any) {
		if body["snapshot_id"] != nil {
			return http.StatusBadRequest, map[string]any{"detail": "checkpoint cannot be restored"}
		}
		return http.StatusOK, map[string]any{"sandbox_id": "sbx-empty"}
	}
	recorder := &recordingMetrics{}
	s := newDefinitionSandbox(t, b, blokhus.Definition{Image: "img", NamePrefix: "test", TTLSeconds: 600})
	s.Metrics = recorder
	require.NoError(t, s.StartFromCheckpoint(context.Background(), sandbox.FirstIdentity, "cp-old"))
	require.Len(t, b.created, 2)
	assert.Equal(t, "cp-old", b.created[0]["snapshot_id"])
	assert.True(t, strings.HasSuffix(b.created[1]["idempotency_key"].(string), "-empty"))
	assert.Equal(t, "sbx-empty", sandbox.State(s.State()).String("sandbox_id"))
	assert.Equal(t, []string{"blokhus fresh success none"}, recorder.creates)
}

// TestBlokhusTagWithoutDockerFallsBack pauses a tagged sandbox Docker does not run in and starts an empty one.
func TestBlokhusTagWithoutDockerFallsBack(t *testing.T) {
	b := newBlokhus(t)
	b.dockerExit = 1
	created := 0
	b.createFor = func(body map[string]any) (int, map[string]any) {
		created++
		if created == 2 {
			b.dockerExit = 0
		}
		return http.StatusOK, map[string]any{"sandbox_id": fmt.Sprintf("sbx-%d", created)}
	}
	recorder := &recordingMetrics{}
	s := newDefinitionSandbox(t, b, blokhus.Definition{Image: "img", NamePrefix: "test", TTLSeconds: 600,
		DockerDaemonEnabled: true, CheckpointTag: "team/base", SetupScript: "true"})
	s.Metrics = recorder
	require.NoError(t, s.Start(context.Background(), sandbox.FirstIdentity))
	require.Len(t, b.created, 2)
	assert.Equal(t, "tag:team/base", b.created[0]["snapshot_id"])
	assert.Nil(t, b.created[1]["snapshot_id"])
	assert.Equal(t, true, b.created[1]["docker"])
	require.Len(t, b.paused, 1)
	assert.Equal(t, "sbx-1", b.paused[0]["id"])
	assert.Equal(t, map[string]any{"wait": false, "ttl_seconds": float64(7200)}, b.paused[0]["body"])
	assert.Equal(t, "sbx-2", sandbox.State(s.State()).String("sandbox_id"))
	assert.Equal(t, []string{"blokhus checkpoint_tag_fallback success none"}, recorder.creates)
}

// TestBlokhusMountRefusals turns the mount failures Python treats as final into refusals with its messages.
func TestBlokhusMountRefusals(t *testing.T) {
	cases := []struct {
		status  int
		detail  string
		message string
	}{
		{409, "volume_source_unauthorized", "The volume source refused the sandbox's credentials for a, b " +
			"(volume_source_unauthorized)"},
		{503, "volume_mount_failed: no such volume", "Blokhus could not mount a, b: check that each volume exists " +
			"(volume_mount_failed)"},
	}
	for _, c := range cases {
		b := newBlokhus(t)
		b.createFor = func(map[string]any) (int, map[string]any) { return c.status, map[string]any{"detail": c.detail} }
		s := newDefinitionSandbox(t, b, blokhus.Definition{Image: "img", NamePrefix: "test", TTLSeconds: 600,
			Volumes: []blokhus.Volume{{Volume: "b", Path: "/mnt/b"}, {Volume: "a", Path: "/mnt/a"}}})
		s.VolumeSource = func(context.Context, []blokhus.Volume) (blokhus.VolumeSource, error) {
			return blokhus.VolumeSource{URL: "https://v", ExpiresAt: int(time.Now().Unix()) + 7200}, nil
		}
		err := s.Start(context.Background(), sandbox.FirstIdentity)
		var refused *sandbox.RefusedError
		require.ErrorAs(t, err, &refused, "%v", err)
		assert.Equal(t, c.message, refused.Message)
	}
	// A mount that timed out may succeed on another host: it stays retryable.
	b := newBlokhus(t)
	b.createFor = func(map[string]any) (int, map[string]any) {
		return 503, map[string]any{"detail": "volume_mount_failed: timed out: host"}
	}
	s := newDefinitionSandbox(t, b, blokhus.Definition{Image: "img", NamePrefix: "test", TTLSeconds: 600,
		Volumes: []blokhus.Volume{{Volume: "a", Path: "/mnt/a"}}})
	s.VolumeSource = func(context.Context, []blokhus.Volume) (blokhus.VolumeSource, error) {
		return blokhus.VolumeSource{URL: "https://v", ExpiresAt: int(time.Now().Unix()) + 7200}, nil
	}
	err := s.Start(context.Background(), sandbox.FirstIdentity)
	require.Error(t, err)
	assert.False(t, sandbox.IsRefusal(err))
}

// TestBlokhusCreateBody sends the extra environment, runtime memory limits and the TTL capped by the volume
// credentials, as Python's create does.
func TestBlokhusCreateBody(t *testing.T) {
	b := newBlokhus(t)
	s := newDefinitionSandbox(t, b, blokhus.Definition{Image: "img", InstanceType: "small", NamePrefix: "test",
		TTLSeconds: 86400, LimitRuntimeMemory: true, Volumes: []blokhus.Volume{{Volume: "a", Path: "/mnt/a"}}})
	s.ExtraEnv = map[string]string{"A": "1"}
	now := time.Now()
	s.Now = func() time.Time { return now }
	s.VolumeSource = func(context.Context, []blokhus.Volume) (blokhus.VolumeSource, error) {
		return blokhus.VolumeSource{URL: "https://v", ExpiresAt: int(now.Unix()) + 3600}, nil
	}
	require.NoError(t, s.Start(context.Background(), sandbox.FirstIdentity))
	require.Len(t, b.created, 1)
	assert.Equal(t, map[string]any{"A": "1", "GOMEMLIMIT": "768MiB", "NODE_OPTIONS": "--max-old-space-size=768"},
		b.created[0]["env"])
	// 3600 s of credentials, minus the 15-minute margin.
	assert.Equal(t, float64(2700), b.created[0]["ttl_seconds"])
}

// TestBlokhusVolumeValidationMessages matches Python's BlokhusVolume and check_volumes messages.
func TestBlokhusVolumeValidationMessages(t *testing.T) {
	_, err := blokhus.New(blokhus.Definition{Volumes: []blokhus.Volume{{Volume: "b", Path: "/a"},
		{Volume: "b", Path: "/b", ReadOnly: true}, {Volume: "a", Path: "/c"}, {Volume: "a", Path: "/d", ReadOnly: true}}})
	assert.EqualError(t, err, "BlokhusSandbox mounts every mount of a volume read-only, or every one read-write: a, b")
	_, err = blokhus.New(blokhus.Definition{Volumes: []blokhus.Volume{{Volume: "a b ", Path: "/a"}}})
	assert.EqualError(t, err, "BlokhusVolume takes a volume name, not 'a b '")
}

// recordingMetrics records the creates as "kind source outcome reason".
type recordingMetrics struct {
	mu      sync.Mutex
	creates []string
}

func (r *recordingMetrics) RecordSandboxCreate(kind, source, outcome, reason string, _ bool, _ float64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.creates = append(r.creates, kind+" "+source+" "+outcome+" "+reason)
}

func (r *recordingMetrics) RecordSandboxExec(string, string, float64) {}
