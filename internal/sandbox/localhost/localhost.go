// Package localhost is the host sandbox (Python LocalHostSandboxDriver): model-generated commands run directly on
// the host, with no isolation. It backs agents.DangerousLocalSandbox.
package localhost

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/tguidoux/mistralai-agents-go/internal/sandbox"
)

// AllowEnv must be "1" for the host sandbox to run commands (Python ALLOW_DANGEROUS_LOCAL_HOST).
const AllowEnv = "ALLOW_DANGEROUS_LOCAL_HOST"

// The defaults of the host sandbox (Python _DEFAULT_EXEC_TIMEOUT_SECONDS).
const (
	DefaultExecTimeoutSeconds = 600
	timeoutExitCode           = 124
	stopGrace                 = 5 * time.Second
	outputChunk               = 64 * 1024
	// MaxOutputBytes is the most a command's output keeps.
	MaxOutputBytes = 10 * 1024 * 1024
)

// Definition is the host sandbox as declared (Python LocalHostSandboxDefinition).
type Definition struct {
	Shell string
	// DefaultExecTimeoutSeconds bounds a command that sets no timeout; 0 for 600.
	DefaultExecTimeoutSeconds int
	// Workspace is the host folder commands run in; "" for a new folder under the cache.
	Workspace string
	// DeleteOnCleanup deletes the workspace when the session closes.
	DeleteOnCleanup bool
	// InstanceID names the sandbox's folders, so a reopened session finds them again.
	InstanceID string
}

// Sandbox is the host sandbox of one session.
type Sandbox struct {
	def Definition
	// Allow, when set, replaces the ALLOW_DANGEROUS_LOCAL_HOST check.
	Allow func() bool

	mu    sync.Mutex
	state sandbox.State
	// fileRoots maps each sandbox namespace to the host folder it was written to.
	fileRoots map[string]string
	// processes keeps the background processes.
	processes *sandbox.HostProcesses
}

// New returns the host sandbox of definition.
func New(def Definition) *Sandbox {
	s := &Sandbox{def: def, fileRoots: map[string]string{}}
	s.processes = sandbox.NewHostProcesses()
	s.processes.Start = s.startBackground
	return s
}

// Kind names the sandbox in metrics.
func (*Sandbox) Kind() string { return "local" }

// Workspace is the host folder commands run in.
func (s *Sandbox) Workspace() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.String("workspace")
}

// State is what a resumed session restores the sandbox from.
func (s *Sandbox) State() map[string]json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return map[string]json.RawMessage(s.state.Clone())
}

// Restore returns the sandbox a resumed session continues.
func Restore(def Definition, state map[string]json.RawMessage) (*Sandbox, error) {
	decoded, err := sandbox.DecodeState(state)
	if err != nil {
		return nil, err
	}
	s := New(def)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state = decoded
	if roots := sandbox.State(s.state).StringMap("file_roots"); len(roots) > 0 {
		s.fileRoots = roots
	}
	return s, nil
}

func (s *Sandbox) allowed() bool {
	if s.Allow != nil {
		return s.Allow()
	}
	return os.Getenv(AllowEnv) == "1"
}

// Start creates the workspace.
func (s *Sandbox) Start(ctx context.Context, identity sandbox.ProvisioningIdentity) error {
	_ = ctx
	if !s.allowed() {
		return errors.New("LocalHostSandbox runs model-generated commands directly on the host with no isolation; " +
			"set " + AllowEnv + "=1 to allow it (dev/CI only)")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.String("host_workspace") != "" {
		return nil
	}
	sandboxID := s.state.String("sandbox_id")
	if sandboxID == "" {
		switch {
		case s.def.InstanceID != "":
			sandboxID = "agents-sdk-local-host-" + s.def.InstanceID
		default:
			digest := sha256.Sum256([]byte(strconv.FormatInt(time.Now().UnixNano(), 10)))
			sandboxID = "agents-sdk-local-host-" + hex.EncodeToString(digest[:])[:20]
		}
	}
	folder := s.def.Workspace
	if folder == "" {
		folder = filepath.Join(workspacesParent(), stableSlug(sandboxID))
	} else {
		folder, _ = filepath.Abs(folder)
	}
	if s.def.DeleteOnCleanup {
		if _, err := deletableWorkspace(folder, s.def.Workspace); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(folder, 0o755); err != nil {
		return err
	}
	shell := s.def.Shell
	if shell == "" {
		shell = "bash"
	}
	timeout := s.def.DefaultExecTimeoutSeconds
	if timeout <= 0 {
		timeout = DefaultExecTimeoutSeconds
	}
	s.state = sandbox.State{}
	s.state.Set("sandbox_id", sandboxID)
	s.state.Set("host_workspace", folder)
	s.state.Set("workspace", folder)
	s.state.Set("shell", shell)
	s.state.Set("timeout_seconds", timeout)
	return nil
}

// Stop deletes the workspace when the definition says so, and the file folders.
func (s *Sandbox) Stop(ctx context.Context) error {
	_ = ctx
	s.mu.Lock()
	host := s.state.String("host_workspace")
	var roots []string
	for _, folder := range s.fileRoots {
		roots = append(roots, folder)
	}
	s.state = nil
	s.fileRoots = map[string]string{}
	s.mu.Unlock()
	if host == "" {
		return nil
	}
	if s.def.DeleteOnCleanup {
		if _, err := deletableWorkspace(host, s.def.Workspace); err == nil {
			_ = sandbox.RemoveTree(host)
		}
	}
	for _, root := range roots {
		_ = sandbox.RemoveTree(ownedFileFolder(root))
	}
	return nil
}

// ResolveFilesRoot maps a sandbox namespace to a host folder; false when the sandbox is not started.
func (s *Sandbox) ResolveFilesRoot(namespace string) (string, bool) {
	s.mu.Lock()
	sandboxID := s.state.String("sandbox_id")
	s.mu.Unlock()
	if sandboxID == "" {
		return "", false
	}
	normalized, err := sandbox.NormalizedRoot(namespace)
	if err != nil {
		return "", false
	}
	return filepath.Join(filesParent(), stableSlug(sandboxID), stableSlug(normalized)), true
}

// WriteFiles writes the files of source under root: the workspace itself, or a sandbox path it maps to a host
// folder.
func (s *Sandbox) WriteFiles(ctx context.Context, request sandbox.WriteFilesRequest) (sandbox.WriteFilesResult, error) {
	s.mu.Lock()
	hostWorkspace := s.state.String("host_workspace")
	s.mu.Unlock()
	if hostWorkspace != "" && (request.Root == hostWorkspace || request.Root == sandbox.DefaultWorkspace) {
		// The workspace is a host folder: write into it directly.
		resolved, err := sandbox.ResolveFileSource(ctx, request.Source)
		if err != nil {
			return sandbox.WriteFilesResult{}, err
		}
		if request.Replace {
			_ = sandbox.RemoveTree(hostWorkspace)
		}
		if err := sandbox.WriteFilesToFolder(hostWorkspace, resolved.Files); err != nil {
			return sandbox.WriteFilesResult{}, err
		}
		return sandbox.WriteFilesResult{Root: hostWorkspace, SourceResult: resolved.Result}, nil
	}
	host, ok := s.ResolveFilesRoot(request.Root)
	if !ok {
		return sandbox.WriteFilesResult{}, errors.New("Local host sandbox is not created")
	}
	s.mu.Lock()
	if _, known := s.fileRoots[request.Root]; !known {
		s.fileRoots[request.Root] = host
		s.state.Set("file_roots", s.fileRoots)
	}
	s.mu.Unlock()
	resolved, err := sandbox.ResolveFileSource(ctx, request.Source)
	if err != nil {
		return sandbox.WriteFilesResult{}, err
	}
	folder := ownedFileFolder(host)
	if request.Replace {
		_ = sandbox.RemoveTree(folder)
	}
	if err := sandbox.WriteFilesToFolder(folder, resolved.Files); err != nil {
		return sandbox.WriteFilesResult{}, err
	}
	return sandbox.WriteFilesResult{Root: host, SourceResult: resolved.Result}, nil
}

// startBackground starts a command the session keeps running after the call returns.
func (s *Sandbox) startBackground(_ context.Context, command, cwd string, env map[string]string) (*sandbox.HostProcess, error) {
	s.mu.Lock()
	host := s.state.String("host_workspace")
	shell := s.state.String("shell")
	s.mu.Unlock()
	if host == "" {
		return nil, errors.New("Local host sandbox is not created")
	}
	if shell != "bash" && shell != "sh" {
		shell = "bash"
	}
	if cwd == "" {
		cwd = host
	}
	environment := os.Environ()
	for key, value := range env {
		environment = append(environment, key+"="+value)
	}
	process := &sandbox.HostProcess{Done: make(chan struct{}), Stdout: &sandbox.LockedBuffer{}, Stderr: &sandbox.LockedBuffer{}}
	cmd := exec.Command(shell, "-lc", command)
	cmd.Dir = cwd
	cmd.Env = environment
	cmd.Stdout, cmd.Stderr = process.Stdout, process.Stderr
	setProcessGroup(cmd)
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	process.Stop = func() { killProcessGroup(cmd) }
	go func() {
		err := cmd.Wait()
		if exitErr, ok := err.(*exec.ExitError); ok {
			process.ExitCode = exitErr.ExitCode()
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

// Execute runs a command on the host, stopped after its timeout.
func (s *Sandbox) Execute(ctx context.Context, request sandbox.ExecuteRequest) (sandbox.ExecuteResult, error) {
	s.mu.Lock()
	host := s.state.String("host_workspace")
	shell := s.state.String("shell")
	timeout := s.state.Int("timeout_seconds")
	s.mu.Unlock()
	if host == "" {
		return sandbox.ExecuteResult{}, errors.New("Local host sandbox is not created")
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
		cwd = host
	}
	env := os.Environ()
	for key, value := range request.Env {
		env = append(env, key+"="+value)
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(request.TimeoutSeconds)*time.Second)
	defer cancel()
	command := exec.CommandContext(runCtx, shell, "-lc", request.Command)
	command.Dir = cwd
	command.Env = env
	setProcessGroup(command)
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	result := sandbox.ExecuteResult{Stdout: decodeString(stdout.Bytes()), Stderr: sandbox.MaskProxyTokens(decodeString(stderr.Bytes()))}
	var exitErr *exec.ExitError
	switch {
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		result.ExitCode = timeoutExitCode
		result.Stderr = "Local host sandbox command timed out"
	case errors.As(err, &exitErr):
		result.ExitCode = exitErr.ExitCode()
	case err != nil:
		return sandbox.ExecuteResult{}, err
	default:
		result.ExitCode = 0
	}
	return result, nil
}

// ReadFile reads a file of the workspace or of a file folder.
func (s *Sandbox) ReadFile(ctx context.Context, request sandbox.ReadFileRequest) (sandbox.ReadFileResult, error) {
	_ = ctx
	s.mu.Lock()
	host := s.state.String("host_workspace")
	roots := make(map[string]string, len(s.fileRoots))
	for namespace, folder := range s.fileRoots {
		roots[namespace] = folder
	}
	s.mu.Unlock()
	if host == "" {
		return sandbox.ReadFileResult{}, errors.New("Local host sandbox is not created")
	}
	base, relative := "", ""
	for namespace, folder := range roots {
		// A file root reaches ReadFile either as its sandbox path or as the host folder WriteFiles returned.
		for _, prefix := range []string{namespace, folder} {
			if request.Path == prefix || strings.HasPrefix(request.Path, prefix+"/") {
				base = ownedFileFolder(folder)
				relative = strings.TrimPrefix(strings.TrimPrefix(request.Path, prefix), "/")
				break
			}
		}
		if base != "" {
			break
		}
	}
	if base == "" {
		base, relative = host, hostWorkspaceRelative(host, request.Path)
	}
	content, err := readUnder(base, relative)
	if err != nil {
		if os.IsNotExist(err) {
			return sandbox.ReadFileResult{}, fmt.Errorf("%s: %w", request.Path, sandbox.ErrFileNotFound)
		}
		return sandbox.ReadFileResult{}, err
	}
	if len(content) > request.MaxBytes {
		return sandbox.ReadFileResult{}, errors.New("Sandbox file exceeds max_bytes")
	}
	return sandbox.ReadFileResult{Content: content, SizeBytes: len(content)}, nil
}

// hostWorkspaceRelative is the path of requested under the workspace; a path outside it is taken as relative to it.
func hostWorkspaceRelative(hostWorkspace, requested string) string {
	if requested == hostWorkspace {
		return "."
	}
	relative := strings.TrimPrefix(requested, hostWorkspace+"/")
	if relative == requested {
		relative = strings.TrimPrefix(requested, "/")
	}
	return relative
}

// readUnder reads relative under folder through an os.Root, so neither ".." nor a symlink the model planted leads
// out of the folder.
func readUnder(folder, relative string) ([]byte, error) {
	root, err := os.OpenRoot(folder)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if relative == "" {
		relative = "."
	}
	return root.ReadFile(filepath.FromSlash(relative))
}

func decodeString(value []byte) string { return strings.ToValidUTF8(string(value), "\uFFFD") }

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

func workspacesParent() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".cache", "mistral-vibe-harness-local-host")
}

func filesParent() string {
	if info, err := os.Stat("/tmp"); err == nil && info.IsDir() {
		return filepath.Join("/tmp", "mistral-vibe-harness-local-host-files")
	}
	return filepath.Join(os.TempDir(), "mistral-vibe-harness-local-host-files")
}

// deletableWorkspace refuses a workspace the sandbox must not delete.
func deletableWorkspace(host, caller string) (string, error) {
	folder := filepath.Clean(host)
	if caller == "" {
		if filepath.Dir(folder) != workspacesParent() {
			return "", fmt.Errorf("refusing to delete unexpected local host workspace %s", folder)
		}
		return folder, nil
	}
	if !filepath.IsAbs(caller) {
		return "", fmt.Errorf("refusing to delete the relative local host workspace %q; pass an absolute path or "+
			"delete_on_cleanup=False", caller)
	}
	abs, _ := filepath.Abs(caller)
	if folder != abs {
		return "", fmt.Errorf("refusing to delete unexpected local host workspace %s", folder)
	}
	home, _ := os.UserHomeDir()
	cwd, _ := os.Getwd()
	if strings.HasPrefix(home+string(filepath.Separator), folder+string(filepath.Separator)) ||
		strings.HasPrefix(cwd+string(filepath.Separator), folder+string(filepath.Separator)) {
		return "", fmt.Errorf("refusing to delete the local host workspace %s: it contains the home folder or the "+
			"working folder; pass delete_on_cleanup=False", folder)
	}
	return folder, nil
}

func ownedFileFolder(host string) string {
	folder := filepath.Clean(host)
	if filepath.Dir(filepath.Dir(folder)) != filesParent() {
		return folder
	}
	return folder
}

var (
	_ sandbox.Runtime             = (*Sandbox)(nil)
	_ sandbox.FileHolder          = (*Sandbox)(nil)
	_ sandbox.BackgroundProcesses = (*Sandbox)(nil)
)
