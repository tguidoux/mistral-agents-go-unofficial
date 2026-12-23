// Package localdocker is the Docker container sandbox (Python LocalDockerSandboxDriver), on the Docker Engine API
// over its Unix socket. It backs agents.LocalDockerSandbox.
package localdocker

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/tguidoux/mistralai-agents-go/internal/sandbox"
)

// DefaultImage is the image a sandbox without one runs.
const DefaultImage = "python:3.12-bookworm"

// DefaultSocket is where the Docker Engine listens.
const DefaultSocket = "/var/run/docker.sock"

// The defaults of the container sandbox.
const (
	DefaultExecTimeoutSeconds  = 600
	DefaultSetupTimeoutSeconds = 300
	killGraceSeconds           = 5
	setupPollInterval          = 100 * time.Millisecond
	adapterSlackSeconds        = 15
)

// Definition is the container sandbox as declared (Python LocalDockerSandboxDefinition).
type Definition struct {
	// Image is the container image; "" for DefaultImage.
	Image string
	// Shell runs the agent's commands: "bash" (the default) or "sh".
	Shell string
	// DefaultExecTimeoutSeconds bounds a command that sets no timeout; 0 for 600.
	DefaultExecTimeoutSeconds int
	// SetupScript runs once after the container starts.
	SetupScript string
	// SetupScriptTimeoutSeconds bounds SetupScript; 0 for 300.
	SetupScriptTimeoutSeconds int
	// Network is "none" (no network but loopback) or "all" (Docker's default network).
	Network string
}

// Client talks to the Docker Engine.
type Client struct {
	// HTTP sends requests to the engine; nil uses a client on the Unix socket.
	HTTP *http.Client
	// Socket is the engine's Unix socket, for the default client.
	Socket string
	// APIVersion is pinned in request paths when set (for example "v1.43").
	APIVersion string
}

// NewClient returns a client on the Docker socket.
func NewClient(socket string) *Client {
	if socket == "" {
		socket = DefaultSocket
	}
	return &Client{Socket: socket, HTTP: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}}
}

func (c *Client) client() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return NewClient(c.Socket).HTTP
}

func (c *Client) path(p string) string {
	if c.APIVersion != "" {
		return "/" + c.APIVersion + p
	}
	return p
}

// Available reports whether the Docker Engine answers.
func (c *Client) Available(ctx context.Context) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker"+c.path("/_ping"), nil)
	if err != nil {
		return false
	}
	resp, err := c.client().Do(req)
	if err != nil {
		return false
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// Sandbox is the container of one session.
type Sandbox struct {
	def    Definition
	client *Client
	// Pull, when set, pulls the image before the container starts.
	Pull func(ctx context.Context, image string) error

	mu        sync.Mutex
	state     sandbox.State
	fileRoots []string
	processes *sandbox.HostProcesses
}

// New returns the container sandbox of definition on client.
func New(def Definition, client *Client) *Sandbox {
	if client == nil {
		client = NewClient(DefaultSocket)
	}
	if def.Image == "" {
		def.Image = DefaultImage
	}
	if def.Shell == "" {
		def.Shell = "bash"
	}
	if def.Network == "" {
		def.Network = "all"
	}
	s := &Sandbox{def: def, client: client}
	s.processes = sandbox.NewHostProcesses()
	s.processes.Start = s.startBackground
	return s
}

// Kind names the sandbox in metrics.
func (*Sandbox) Kind() string { return "local_docker" }

// Workspace is the container's workspace.
func (*Sandbox) Workspace() string { return sandbox.DefaultWorkspace }

// State is what a resumed session restores the sandbox from.
func (s *Sandbox) State() map[string]json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return map[string]json.RawMessage(s.state.Clone())
}

// Restore returns the sandbox a resumed session continues.
func Restore(def Definition, client *Client, state map[string]json.RawMessage) (*Sandbox, error) {
	decoded, err := sandbox.DecodeState(state)
	if err != nil {
		return nil, err
	}
	s := New(def, client)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state = decoded
	s.fileRoots = decoded.Strings("file_roots")
	return s, nil
}

// Start creates the container, or restarts the one State names, and runs the setup script.
func (s *Sandbox) Start(ctx context.Context, identity sandbox.ProvisioningIdentity) error {
	s.mu.Lock()
	if s.state.String("container_name") != "" {
		s.mu.Unlock()
		return s.ensureRunning(ctx)
	}
	sandboxID := s.state.String("sandbox_id")
	if sandboxID == "" {
		digest := sha256.Sum256([]byte(fmt.Sprintf("%d-%d", time.Now().UnixNano(), identity.Generation)))
		sandboxID = "agents-sdk-local-" + hex.EncodeToString(digest[:])[:20]
	}
	home, _ := os.UserHomeDir()
	hostWorkspace := filepath.Join(home, ".cache", "mistral-vibe-harness-local-docker", stableSlug(sandboxID))
	containerName := "vibe-harness-local-" + stableSlug(sandboxID)
	s.mu.Unlock()
	if err := os.MkdirAll(hostWorkspace, 0o755); err != nil {
		return err
	}
	if s.Pull != nil {
		if err := s.Pull(ctx, s.def.Image); err != nil {
			return err
		}
	}
	timeout := s.def.DefaultExecTimeoutSeconds
	if timeout <= 0 {
		timeout = DefaultExecTimeoutSeconds
	}
	s.mu.Lock()
	s.state = sandbox.State{}
	s.state.Set("sandbox_id", sandboxID)
	s.state.Set("host_workspace", hostWorkspace)
	s.state.Set("container_name", containerName)
	s.state.Set("workspace", sandbox.DefaultWorkspace)
	s.state.Set("shell", s.def.Shell)
	s.state.Set("timeout_seconds", timeout)
	s.mu.Unlock()
	if err := s.createContainer(ctx, containerName, hostWorkspace); err != nil {
		_ = s.removeContainer(ctx, containerName)
		return err
	}
	if err := s.ensureRunning(ctx); err != nil {
		_ = s.removeContainer(ctx, containerName)
		return err
	}
	if s.def.SetupScript != "" {
		if err := s.runSetupScript(ctx, containerName, hostWorkspace); err != nil {
			_ = s.removeContainer(ctx, containerName)
			return err
		}
	}
	return nil
}

func (s *Sandbox) createContainer(ctx context.Context, name, hostWorkspace string) error {
	payload := map[string]any{
		"Image":      s.def.Image,
		"Cmd":        []string{"sleep", "infinity"},
		"HostConfig": map[string]any{"Binds": []string{hostWorkspace + ":" + sandbox.DefaultWorkspace + ":rw"}},
	}
	if s.def.Network == "none" {
		payload["HostConfig"].(map[string]any)["NetworkMode"] = "none"
	}
	body, _ := json.Marshal(payload)
	status, err := s.call(ctx, http.MethodPost, "/containers/create?name="+name, body, nil)
	if err != nil {
		return err
	}
	if status == http.StatusConflict {
		// A container of that name exists: reuse it.
		return nil
	}
	if status >= 400 {
		return fmt.Errorf("docker: creating container %s: HTTP %d", name, status)
	}
	return nil
}

func (s *Sandbox) ensureRunning(ctx context.Context) error {
	s.mu.Lock()
	name := s.state.String("container_name")
	s.mu.Unlock()
	if name == "" {
		return errors.New("Local Docker sandbox is not created")
	}
	var inspected struct {
		State *struct {
			Running bool `json:"Running"`
		} `json:"State"`
	}
	if err := s.getJSON(ctx, "/containers/"+name+"/json", &inspected); err != nil {
		return err
	}
	if inspected.State != nil && inspected.State.Running {
		return nil
	}
	status, err := s.call(ctx, http.MethodPost, "/containers/"+name+"/start", nil, nil)
	if err != nil {
		return err
	}
	if status >= 400 && status != http.StatusNotModified {
		return fmt.Errorf("docker: starting container %s: HTTP %d", name, status)
	}
	return nil
}

func (s *Sandbox) runSetupScript(ctx context.Context, container, hostWorkspace string) error {
	timeout := s.def.SetupScriptTimeoutSeconds
	if timeout <= 0 {
		timeout = DefaultSetupTimeoutSeconds
	}
	setupName := fmt.Sprintf(".vibe-setup-%d.sh", time.Now().UnixNano())
	outputName := strings.TrimSuffix(setupName, ".sh") + ".output"
	// The workspace is writable from the container: never follow a link it holds out of it.
	workspace, err := os.OpenRoot(hostWorkspace)
	if err != nil {
		return err
	}
	defer workspace.Close()
	if err := workspace.WriteFile(setupName, []byte(s.def.SetupScript), 0o644); err != nil {
		return err
	}
	if err := workspace.WriteFile(outputName, nil, 0o666); err != nil {
		return err
	}
	defer func() {
		_ = workspace.Remove(setupName)
		_ = workspace.Remove(outputName)
	}()
	script := fmt.Sprintf(". %s > %s 2>&1", sandbox.ShellQuote(sandbox.DefaultWorkspace+"/"+setupName),
		sandbox.ShellQuote(sandbox.DefaultWorkspace+"/"+outputName))
	body, _ := json.Marshal(map[string]any{
		"AttachStdin": false, "AttachStdout": false, "AttachStderr": false, "Detach": true,
		"Cmd": []string{s.def.Shell, "-lc", script}, "WorkingDir": sandbox.DefaultWorkspace,
	})
	var created struct {
		ID string `json:"Id"`
	}
	if err := s.postJSON(ctx, "/containers/"+container+"/exec", body, &created); err != nil {
		return err
	}
	if err := s.postJSON(ctx, "/exec/"+created.ID+"/start", []byte(`{"Detach":true}`), nil); err != nil {
		return err
	}
	deadline := time.Now().Add(time.Duration(timeout) * time.Second)
	for {
		var inspected struct {
			Running  *bool `json:"Running"`
			ExitCode *int  `json:"ExitCode"`
		}
		if err := s.getJSON(ctx, "/exec/"+created.ID+"/json", &inspected); err != nil {
			return err
		}
		if inspected.Running != nil && !*inspected.Running {
			if inspected.ExitCode != nil && *inspected.ExitCode != 0 {
				output, _ := workspace.ReadFile(outputName)
				return sandbox.NewSetupScriptFailedError("Local Docker", *inspected.ExitCode, string(output))
			}
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("Local Docker setup script timed out after %d seconds", timeout)
		}
		time.Sleep(setupPollInterval)
	}
}

// Stop removes the container and its host workspace.
func (s *Sandbox) Stop(ctx context.Context) error {
	s.mu.Lock()
	name := s.state.String("container_name")
	host := s.state.String("host_workspace")
	s.state = sandbox.State{}
	s.fileRoots = nil
	s.mu.Unlock()
	if name == "" {
		return nil
	}
	err := s.removeContainer(ctx, name)
	_ = sandbox.RemoveTree(host)
	return err
}

func (s *Sandbox) removeContainer(ctx context.Context, name string) error {
	status, err := s.call(ctx, http.MethodDelete, "/containers/"+name+"?force=1", nil, nil)
	if err != nil {
		return err
	}
	if status >= 400 && status != http.StatusNotFound {
		return fmt.Errorf("docker: removing container %s: HTTP %d", name, status)
	}
	return nil
}

// ResolveFilesRoot maps a sandbox namespace to a folder of the container.
func (s *Sandbox) ResolveFilesRoot(namespace string) (string, bool) {
	normalized, err := sandbox.NormalizedRoot(namespace)
	if err != nil {
		return "", false
	}
	if sandbox.PathsOverlap(normalized, sandbox.DefaultWorkspace) {
		return "", false
	}
	if sandbox.PreviousFilesFolder(normalized) == normalized {
		return normalized, true
	}
	return sandbox.FilesRoot + "/" + stableSlug(normalized), true
}

// WriteFiles puts the files of source under root in the container.
func (s *Sandbox) WriteFiles(ctx context.Context, request sandbox.WriteFilesRequest) (sandbox.WriteFilesResult, error) {
	s.mu.Lock()
	name := s.state.String("container_name")
	s.mu.Unlock()
	if name == "" {
		return sandbox.WriteFilesResult{}, errors.New("Local Docker sandbox is not created")
	}
	root, ok := s.ResolveFilesRoot(request.Root)
	if !ok {
		return sandbox.WriteFilesResult{}, fmt.Errorf("files cannot be written at %q: it overlaps the workspace",
			request.Root)
	}
	resolved, err := sandbox.ResolveFileSource(ctx, request.Source)
	if err != nil {
		return sandbox.WriteFilesResult{}, err
	}
	archive, err := sandbox.FilesToTar(resolved.Files)
	if err != nil {
		return sandbox.WriteFilesResult{}, err
	}
	prepare := "mkdir -p -- " + sandbox.ShellQuote(root)
	if request.Replace {
		prepare = "rm -rf -- " + sandbox.ShellQuote(root) + " && " + prepare
	}
	result, err := s.execRaw(ctx, name, []string{"sh", "-c", prepare}, "/", nil, 60)
	if err != nil {
		return sandbox.WriteFilesResult{}, err
	}
	if result.ExitCode != 0 {
		return sandbox.WriteFilesResult{}, fmt.Errorf("cannot prepare %q in the container: %s", root, result.Stderr)
	}
	status, err := s.putArchive(ctx, name, root, archive)
	if err != nil {
		return sandbox.WriteFilesResult{}, err
	}
	if status >= 400 {
		return sandbox.WriteFilesResult{}, fmt.Errorf("cannot write files under %q in the container: HTTP %d", root,
			status)
	}
	s.mu.Lock()
	known := false
	for _, existing := range s.fileRoots {
		known = known || existing == root
	}
	if !known {
		s.fileRoots = append(s.fileRoots, root)
		s.state.Set("file_roots", s.fileRoots)
	}
	s.mu.Unlock()
	return sandbox.WriteFilesResult{Root: root, SourceResult: resolved.Result}, nil
}

// executeScript is the shell wrapper that stops a command at its time limit, with SIGTERM then SIGKILL, as the
// Python driver's _LOCAL_DOCKER_EXECUTE_SCRIPT.
const executeScript = `command -v setsid >/dev/null 2>&1 || {
  echo "The Local Docker sandbox image has no setsid command, which the sandbox needs to stop a command at its time limit: use an image with util-linux or BusyBox" >&2
  exit 127
}
timed_out=
trap 'timed_out=1' USR1
setsid "$3" -lc "$4" &
command=$!
setsid sh -c 'sleep "$1"; kill -s USR1 "$2"
  kill -s TERM -- "-$3"; sleep "$4"; kill -s KILL -- "-$3"'   vibe-timeout "$1" "$$" "$command" "$2" </dev/null >/dev/null 2>&1 &
watchdog=$!
while :; do
  wait "$command"
  status=$?
  kill -0 "$command" 2>/dev/null || break
done
kill -s KILL -- "-$watchdog" 2>/dev/null
wait "$watchdog" 2>/dev/null
if [ -n "$timed_out" ]; then
  kill -s KILL -- "-$command" 2>/dev/null
  echo "Local Docker sandbox command timed out after $1 seconds" >&2
  exit 124
fi
exit "$status"
`

// Execute runs a command in the container.
func (s *Sandbox) Execute(ctx context.Context, request sandbox.ExecuteRequest) (sandbox.ExecuteResult, error) {
	s.mu.Lock()
	name := s.state.String("container_name")
	shell := s.state.String("shell")
	timeout := s.state.Int("timeout_seconds")
	s.mu.Unlock()
	if name == "" {
		return sandbox.ExecuteResult{}, &sandbox.UnavailableError{Message: "Local Docker sandbox is not created"}
	}
	if shell != "bash" && shell != "sh" {
		shell = "bash"
	}
	if request.TimeoutSeconds <= 0 {
		if timeout <= 0 {
			timeout = DefaultExecTimeoutSeconds
		}
		request.TimeoutSeconds = timeout
	}
	cwd := request.Cwd
	if cwd == "" {
		cwd = sandbox.DefaultWorkspace
	}
	args := []string{"sh", "-c", executeScript, "vibe-execute", fmt.Sprint(request.TimeoutSeconds),
		fmt.Sprint(killGraceSeconds), shell, request.Command}
	return s.execRaw(ctx, name, args, cwd, request.Env, request.TimeoutSeconds+adapterSlackSeconds)
}

func (s *Sandbox) execRaw(ctx context.Context, container string, args []string, cwd string, env map[string]string,
	timeout int) (sandbox.ExecuteResult, error) {
	body, _ := json.Marshal(map[string]any{
		"AttachStdin": false, "AttachStdout": true, "AttachStderr": true,
		"Cmd": args, "WorkingDir": cwd, "Env": envPairs(env),
	})
	var created struct {
		ID string `json:"Id"`
	}
	if err := s.postJSON(ctx, "/containers/"+container+"/exec", body, &created); err != nil {
		return sandbox.ExecuteResult{}, err
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	defer cancel()
	raw, err := s.postRaw(runCtx, "/exec/"+created.ID+"/start", []byte(`{"Detach":false}`))
	if err != nil {
		return sandbox.ExecuteResult{}, err
	}
	stdout, stderr := demultiplex(raw)
	var inspected struct {
		ExitCode *int `json:"ExitCode"`
	}
	if err := s.getJSON(ctx, "/exec/"+created.ID+"/json", &inspected); err != nil {
		return sandbox.ExecuteResult{}, err
	}
	code := 0
	if inspected.ExitCode != nil {
		code = *inspected.ExitCode
	}
	return sandbox.ExecuteResult{ExitCode: code, Stdout: stdout, Stderr: stderr}, nil
}

// demultiplex splits a Docker multiplexed stream (8-byte headers per frame) into stdout and stderr.
func demultiplex(raw []byte) (string, string) {
	var stdout, stderr bytes.Buffer
	for len(raw) >= 8 {
		size := int(raw[4]) | int(raw[5])<<8 | int(raw[6])<<16
		frame := raw[8:min(8+size, len(raw))]
		switch raw[0] {
		case 1:
			stdout.Write(frame)
		case 2:
			stderr.Write(frame)
		}
		if len(raw) < 8+size {
			break
		}
		raw = raw[8+size:]
	}
	return stdout.String(), stderr.String()
}

// ReadFile reads a file of the workspace from the host, or of a file root from the container.
func (s *Sandbox) ReadFile(ctx context.Context, request sandbox.ReadFileRequest) (sandbox.ReadFileResult, error) {
	s.mu.Lock()
	host := s.state.String("host_workspace")
	name := s.state.String("container_name")
	roots := append([]string(nil), s.fileRoots...)
	s.mu.Unlock()
	if host == "" {
		return sandbox.ReadFileResult{}, &sandbox.UnavailableError{Message: "Local Docker sandbox is not created"}
	}
	inFileRoot := false
	for _, root := range roots {
		if sandbox.PathsOverlap(request.Path, root) && request.Path != root {
			inFileRoot = true
		}
	}
	var content []byte
	var err error
	if inFileRoot && name != "" {
		content, err = s.readContainerFile(ctx, name, request.Path, request.MaxBytes)
	} else {
		relative := strings.TrimPrefix(request.Path, sandbox.DefaultWorkspace+"/")
		if relative == request.Path {
			return sandbox.ReadFileResult{}, fmt.Errorf("sandbox path %q escapes workspace %q", request.Path,
				sandbox.DefaultWorkspace)
		}
		content, err = readWorkspaceFile(host, relative)
		if os.IsNotExist(err) {
			err = fmt.Errorf("%s: %w", request.Path, sandbox.ErrFileNotFound)
		}
	}
	if err != nil {
		return sandbox.ReadFileResult{}, err
	}
	if len(content) > request.MaxBytes {
		return sandbox.ReadFileResult{}, errors.New("Sandbox file exceeds max_bytes")
	}
	return sandbox.ReadFileResult{Content: content, SizeBytes: len(content)}, nil
}

// readWorkspaceFile reads a file of the bind-mounted workspace from the host. The container can plant symlinks in
// that folder, so the read goes through an os.Root: it refuses any path or link that leads out of the workspace.
func readWorkspaceFile(host, relative string) ([]byte, error) {
	root, err := os.OpenRoot(host)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return root.ReadFile(filepath.FromSlash(relative))
}

func (s *Sandbox) readContainerFile(ctx context.Context, container, file string, maxBytes int) ([]byte, error) {
	raw, status, err := s.getRaw(ctx, "/containers/"+container+"/archive?path="+file)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotFound {
		return nil, fmt.Errorf("%s: %w", file, sandbox.ErrFileNotFound)
	}
	if status >= 400 {
		return nil, fmt.Errorf("docker: reading %s: HTTP %d", file, status)
	}
	archive := tar.NewReader(bytes.NewReader(raw))
	header, err := archive.Next()
	if err != nil || header == nil || !header.FileInfo().Mode().IsRegular() {
		return nil, fmt.Errorf("Path is not a file: %s", file)
	}
	if header.Size > int64(maxBytes) {
		return nil, errors.New("Sandbox file exceeds max_bytes")
	}
	return io.ReadAll(archive)
}

func (s *Sandbox) putArchive(ctx context.Context, container, root string, archive []byte) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut,
		"http://docker"+s.client.path("/containers/"+container+"/archive?path="+root), bytes.NewReader(archive))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/x-tar")
	resp, err := s.client.client().Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}

func (s *Sandbox) call(ctx context.Context, method, path string, body []byte, out any) (int, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+s.client.path(path), reader)
	if err != nil {
		return 0, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := s.client.client().Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if out != nil {
		return resp.StatusCode, json.NewDecoder(resp.Body).Decode(out)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}

func (s *Sandbox) postJSON(ctx context.Context, path string, body []byte, out any) error {
	status, err := s.call(ctx, http.MethodPost, path, body, out)
	if err != nil {
		return err
	}
	if status >= 400 {
		return fmt.Errorf("docker: POST %s: HTTP %d", path, status)
	}
	return nil
}

func (s *Sandbox) getJSON(ctx context.Context, path string, out any) error {
	status, err := s.call(ctx, http.MethodGet, path, nil, out)
	if err != nil {
		return err
	}
	if status >= 400 {
		return fmt.Errorf("docker: GET %s: HTTP %d", path, status)
	}
	return nil
}

func (s *Sandbox) postRaw(ctx context.Context, path string, body []byte) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://docker"+s.client.path(path),
		bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := s.client.client().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("docker: POST %s: HTTP %d: %s", path, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	return raw, nil
}

func (s *Sandbox) getRaw(ctx context.Context, path string) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker"+s.client.path(path), nil)
	if err != nil {
		return nil, 0, err
	}
	resp, err := s.client.client().Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, 0, err
	}
	return raw, resp.StatusCode, nil
}

func envPairs(env map[string]string) []string {
	if len(env) == 0 {
		return nil
	}
	pairs := make([]string, 0, len(env))
	for key, value := range env {
		pairs = append(pairs, key+"="+value)
	}
	return pairs
}

func stableSlug(raw string) string {
	safe := make([]byte, 0, len(raw))
	for _, r := range []byte(raw) {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.' {
			safe = append(safe, r)
		} else {
			safe = append(safe, '-')
		}
	}
	name := strings.Trim(string(safe), "-_.")
	if len(name) > 48 {
		name = name[:48]
	}
	if name == "" {
		name = "sandbox"
	}
	digest := sha256.Sum256([]byte(raw))
	return name + "-" + hex.EncodeToString(digest[:])[:8]
}

// startBackground starts a command the container keeps running.
func (s *Sandbox) startBackground(ctx context.Context, command, cwd string, env map[string]string) (*sandbox.HostProcess, error) {
	s.mu.Lock()
	name := s.state.String("container_name")
	shell := s.state.String("shell")
	s.mu.Unlock()
	if name == "" {
		return nil, errors.New("Local Docker sandbox is not created")
	}
	if shell != "bash" && shell != "sh" {
		shell = "bash"
	}
	if cwd == "" {
		cwd = sandbox.DefaultWorkspace
	}
	process := &sandbox.HostProcess{Done: make(chan struct{}), Stdout: &sandbox.LockedBuffer{},
		Stderr: &sandbox.LockedBuffer{}}
	body, _ := json.Marshal(map[string]any{
		"AttachStdin": false, "AttachStdout": true, "AttachStderr": true, "Detach": true,
		"Cmd": []string{"setsid", shell, "-lc", command}, "WorkingDir": cwd, "Env": envPairs(env),
	})
	var created struct {
		ID string `json:"Id"`
	}
	if err := s.postJSON(ctx, "/containers/"+name+"/exec", body, &created); err != nil {
		return nil, err
	}
	if err := s.postJSON(ctx, "/exec/"+created.ID+"/start", []byte(`{"Detach":true}`), nil); err != nil {
		return nil, err
	}
	process.Stop = func() {
		killCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, _ = s.execRaw(killCtx, name, []string{"sh", "-c", "pkill -KILL -f " + sandbox.ShellQuote(command)}, "/", nil, 10)
	}
	go func() {
		for {
			var inspected struct {
				Running  *bool `json:"Running"`
				ExitCode *int  `json:"ExitCode"`
			}
			if err := s.getJSON(context.Background(), "/exec/"+created.ID+"/json", &inspected); err != nil {
				break
			}
			if inspected.Running != nil && !*inspected.Running {
				if inspected.ExitCode != nil {
					process.ExitCode = *inspected.ExitCode
				}
				break
			}
			time.Sleep(200 * time.Millisecond)
		}
		close(process.Done)
	}()
	return process, nil
}

// SupportsBackgroundProcesses is true.
func (s *Sandbox) SupportsBackgroundProcesses() bool { return true }

// StartProcess starts a background process.
func (s *Sandbox) StartProcess(ctx context.Context, command, cwd string, env map[string]string) (string, error) {
	return s.processes.StartProcess(ctx, command, cwd, env)
}

// ProcessOutput returns what a background process wrote.
func (s *Sandbox) ProcessOutput(ctx context.Context, id string, wait time.Duration) (sandbox.ProcessStatus, error) {
	return s.processes.ProcessOutput(ctx, id, wait)
}

// ProcessWait waits for a background process.
func (s *Sandbox) ProcessWait(ctx context.Context, id string, wait time.Duration) (sandbox.ProcessStatus, error) {
	return s.processes.ProcessWait(ctx, id, wait)
}

// StopProcess ends a background process.
func (s *Sandbox) StopProcess(ctx context.Context, id string) error {
	return s.processes.StopProcess(ctx, id)
}

// DisposeProcess forgets a background process.
func (s *Sandbox) DisposeProcess(ctx context.Context, id string) error {
	return s.processes.DisposeProcess(ctx, id)
}

var (
	_ sandbox.Runtime             = (*Sandbox)(nil)
	_ sandbox.FileHolder          = (*Sandbox)(nil)
	_ sandbox.BackgroundProcesses = (*Sandbox)(nil)
)
