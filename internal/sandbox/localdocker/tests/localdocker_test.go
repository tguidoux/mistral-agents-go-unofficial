package tests

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox/localdocker"
)

// fakeEngine answers the Docker Engine API the driver uses.
type fakeEngine struct {
	mu        sync.Mutex
	created   []string
	started   []string
	removed   []string
	execs     map[string]map[string]any
	execOrder []string
	archives  map[string][]byte
	server    *httptest.Server
}

func newEngine(t *testing.T) *fakeEngine {
	t.Helper()
	engine := &fakeEngine{execs: map[string]map[string]any{}, archives: map[string][]byte{}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /_ping", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("POST /containers/create", func(w http.ResponseWriter, r *http.Request) {
		engine.mu.Lock()
		engine.created = append(engine.created, r.URL.Query().Get("name"))
		engine.mu.Unlock()
		io.Copy(io.Discard, r.Body)
		_, _ = io.WriteString(w, `{"Id":"ctr-1"}`)
	})
	mux.HandleFunc("GET /containers/{name}/json", func(w http.ResponseWriter, r *http.Request) {
		engine.mu.Lock()
		running := len(engine.started) > 0
		engine.mu.Unlock()
		_, _ = io.WriteString(w, `{"State":{"Running":`+map[bool]string{true: "true", false: "false"}[running]+`}}`)
	})
	mux.HandleFunc("POST /containers/{name}/start", func(w http.ResponseWriter, r *http.Request) {
		engine.mu.Lock()
		engine.started = append(engine.started, r.PathValue("name"))
		engine.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("DELETE /containers/{name}", func(w http.ResponseWriter, r *http.Request) {
		engine.mu.Lock()
		engine.removed = append(engine.removed, r.PathValue("name"))
		engine.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /containers/{name}/exec", func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		engine.mu.Lock()
		id := "exec-" + r.PathValue("name") + "-" + itoa(len(engine.execOrder))
		engine.execOrder = append(engine.execOrder, id)
		engine.execs[id] = body
		engine.mu.Unlock()
		_, _ = io.WriteString(w, `{"Id":"`+id+`"}`)
	})
	mux.HandleFunc("POST /exec/{id}/start", func(w http.ResponseWriter, r *http.Request) {
		engine.mu.Lock()
		body := engine.execs[r.PathValue("id")]
		engine.mu.Unlock()
		var args []string
		if body != nil {
			raw, _ := json.Marshal(body["Cmd"])
			_ = json.Unmarshal(raw, &args)
		}
		command := lastArg(args)
		stdout, code := runFake(command)
		// Docker multiplexes the streams: an 8-byte header per frame.
		var out bytes.Buffer
		writeFrame := func(stream byte, data string) {
			header := []byte{stream, 0, 0, 0, byte(len(data) >> 0), byte(len(data) >> 8), byte(len(data) >> 16), 0}
			out.Write(header)
			out.WriteString(data)
		}
		writeFrame(1, stdout)
		if code != 0 {
			writeFrame(2, "exit "+itoa(code))
		}
		engine.mu.Lock()
		engine.execs[r.PathValue("id")] = map[string]any{"exit": code}
		engine.mu.Unlock()
		w.Write(out.Bytes())
	})
	mux.HandleFunc("GET /exec/{id}/json", func(w http.ResponseWriter, r *http.Request) {
		engine.mu.Lock()
		body := engine.execs[r.PathValue("id")]
		engine.mu.Unlock()
		code := 0
		if body != nil {
			if c, ok := body["exit"].(int); ok {
				code = c
			}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"Running": false, "ExitCode": code})
	})
	mux.HandleFunc("PUT /containers/{name}/archive", func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		engine.mu.Lock()
		engine.archives[r.URL.Query().Get("path")] = raw
		engine.mu.Unlock()
		_, _ = io.WriteString(w, `{}`)
	})
	mux.HandleFunc("GET /containers/{name}/archive", func(w http.ResponseWriter, r *http.Request) {
		var out bytes.Buffer
		writer := tar.NewWriter(&out)
		_ = writer.WriteHeader(&tar.Header{Name: "file.txt", Size: 5, Mode: 0o644})
		_, _ = writer.Write([]byte("hello"))
		_ = writer.Close()
		w.Write(out.Bytes())
	})
	engine.server = httptest.NewServer(mux)
	t.Cleanup(engine.server.Close)
	return engine
}

func itoa(n int) string {
	encoded, _ := json.Marshal(n)
	return string(encoded)
}

func lastArg(args []string) string {
	if len(args) == 0 {
		return ""
	}
	return args[len(args)-1]
}

// runFake answers the commands the tests send.
func runFake(command string) (string, int) {
	switch {
	case strings.Contains(command, "echo hello"):
		return "hello\n", 0
	case strings.Contains(command, "exit 3"):
		return "", 3
	case strings.Contains(command, "mkdir -p"):
		return "", 0
	}
	return "", 0
}

func newDocker(t *testing.T) (*localdocker.Sandbox, *fakeEngine) {
	t.Helper()
	engine := newEngine(t)
	client := &localdocker.Client{HTTP: engine.server.Client()}
	// The fake engine speaks plain HTTP: route the docker host to the test server.
	client.HTTP.Transport = newRewriteTransport(engine.server.URL)
	s := localdocker.New(localdocker.Definition{Image: "test/image", Shell: "bash"}, client)
	require.NoError(t, s.Start(context.Background(), sandbox.FirstIdentity))
	return s, engine
}

// rewriteTransport sends every request to the test server, whatever host the driver used.
type rewriteTransport struct {
	base http.RoundTripper
	url  string
}

func (t *rewriteTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	clone := r.Clone(r.Context())
	clone.URL.Scheme = "http"
	clone.URL.Host = strings.TrimPrefix(t.url, "http://")
	return t.base.RoundTrip(clone)
}

func newRewriteTransport(url string) http.RoundTripper {
	return &rewriteTransport{base: http.DefaultTransport, url: url}
}

func TestDockerCreatesAndExecutes(t *testing.T) {
	s, engine := newDocker(t)
	result, err := s.Execute(context.Background(), sandbox.ExecuteRequest{Command: "echo hello", TimeoutSeconds: 10})
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)
	assert.Equal(t, "hello\n", result.Stdout)
	engine.mu.Lock()
	assert.Len(t, engine.created, 1)
	assert.Len(t, engine.started, 1)
	engine.mu.Unlock()

	result, err = s.Execute(context.Background(), sandbox.ExecuteRequest{Command: "exit 3", TimeoutSeconds: 10})
	require.NoError(t, err)
	assert.Equal(t, 3, result.ExitCode)
}

func TestDockerSetupScript(t *testing.T) {
	engine := newEngine(t)
	client := &localdocker.Client{HTTP: &http.Client{Transport: newRewriteTransport(engine.server.URL)}}
	s := localdocker.New(localdocker.Definition{Image: "test/image", Shell: "bash", SetupScript: "true"}, client)
	require.NoError(t, s.Start(context.Background(), sandbox.FirstIdentity))
	engine.mu.Lock()
	assert.Len(t, engine.execs, 1)
	engine.mu.Unlock()
}

func TestDockerWriteFilesAndReadBack(t *testing.T) {
	s, engine := newDocker(t)
	source, _ := sandbox.InlineFileSource("skill/SKILL.md", "# skill")
	written, err := s.WriteFiles(context.Background(), sandbox.WriteFilesRequest{Root: "/skills", Source: source})
	require.NoError(t, err)
	assert.Regexp(t, `^/tmp/agent-files/`, written.Root)
	engine.mu.Lock()
	require.Contains(t, engine.archives, written.Root)
	archive := engine.archives[written.Root]
	engine.mu.Unlock()
	reader := tar.NewReader(bytes.NewReader(archive))
	header, err := reader.Next()
	require.NoError(t, err)
	assert.Equal(t, "skill/SKILL.md", header.Name)
}

func TestDockerStop(t *testing.T) {
	s, engine := newDocker(t)
	require.NoError(t, s.Stop(context.Background()))
	engine.mu.Lock()
	assert.Len(t, engine.removed, 1)
	engine.mu.Unlock()
}

func TestDockerAvailable(t *testing.T) {
	engine := newEngine(t)
	client := &localdocker.Client{HTTP: engine.server.Client()}
	client.HTTP.Transport = newRewriteTransport(engine.server.URL)
	assert.True(t, client.Available(context.Background()))
}

func TestDockerReadFileRefusesSymlinksOutOfTheWorkspace(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	s, _ := newDocker(t)
	var host string
	require.NoError(t, json.Unmarshal(s.State()["host_workspace"], &host))
	secret := filepath.Join(home, "secret.txt")
	require.NoError(t, os.WriteFile(secret, []byte("host secret"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(host, "inside.txt"), []byte("inside"), 0o644))
	require.NoError(t, os.Symlink(secret, filepath.Join(host, "absolute")))
	relative, err := filepath.Rel(host, secret)
	require.NoError(t, err)
	require.NoError(t, os.Symlink(relative, filepath.Join(host, "relative")))
	require.NoError(t, os.Symlink("inside.txt", filepath.Join(host, "local")))

	for _, name := range []string{"inside.txt", "local"} {
		result, err := s.ReadFile(context.Background(), sandbox.ReadFileRequest{Path: "/workspace/" + name, MaxBytes: 100})
		require.NoError(t, err, name)
		assert.Equal(t, "inside", string(result.Content), name)
	}
	for _, name := range []string{"absolute", "relative", "../secret.txt"} {
		result, err := s.ReadFile(context.Background(), sandbox.ReadFileRequest{Path: "/workspace/" + name, MaxBytes: 100})
		assert.Error(t, err, name)
		assert.NotContains(t, string(result.Content), "host secret", name)
	}
}
