// Package bashkit is the in-process virtual bash (Python BashkitSandboxDriver on the bashkit dependency): the
// model's shell commands run in the agent's process, on an in-memory filesystem, with no container, no real process
// and no Python. It backs agents.BashkitSandbox.
package bashkit

import (
	"context"
	cryptoRand "crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox"
)

// DefaultWorkspace is the sandbox's workspace.
const DefaultWorkspace = "/workspace"

// Definition is the virtual bash sandbox as declared (Python BashkitSandboxDefinition).
type Definition struct {
	// InstanceID names the sandbox's folders on the host, together with the session's.
	InstanceID string
	// Network is the policy of outbound requests; nil refuses all.
	Network *NetworkPolicy
}

// Sandbox is the virtual bash of one session.
type Sandbox struct {
	def       Definition
	mu        sync.Mutex
	state     sandbox.State
	fs        *fileSystem
	fileRoots map[string]string
	// processes are the background commands, each a goroutine.
	processes map[string]*virtualProcess
	next      int
}

type virtualProcess struct {
	status sandbox.ProcessStatus
	done   chan struct{}
	cancel context.CancelFunc
	stdout *limitedBuffer
	stderr *limitedBuffer
	read   int
}

// New returns the virtual bash of definition.
func New(def Definition) *Sandbox {
	if def.InstanceID == "" {
		def.InstanceID = newID()
	}
	return &Sandbox{def: def, fs: NewFileSystem(), fileRoots: map[string]string{}, processes: map[string]*virtualProcess{}}
}

// Kind names the sandbox in metrics.
func (*Sandbox) Kind() string { return "bashkit" }

// Workspace is the sandbox's workspace.
func (*Sandbox) Workspace() string { return DefaultWorkspace }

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
	return s, nil
}

// Start creates the workspace folder on the host.
func (s *Sandbox) Start(_ context.Context, _ sandbox.ProvisioningIdentity) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.String("host_workspace") != "" {
		return nil
	}
	host := s.state.String("host_workspace")
	if host == "" {
		host = filepath.Join(os.TempDir(), "mistral-vibe-harness-bashkit", s.def.InstanceID)
	}
	if err := os.MkdirAll(host, 0o755); err != nil {
		return err
	}
	s.fs.Mount(DefaultWorkspace, host, true)
	s.state.Set("host_workspace", host)
	s.state.Set("active", true)
	return nil
}

// Stop deletes the workspace and the file folders.
func (s *Sandbox) Stop(_ context.Context) error {
	s.mu.Lock()
	host := s.state.String("host_workspace")
	roots := make([]string, 0, len(s.fileRoots))
	for _, folder := range s.fileRoots {
		roots = append(roots, folder)
	}
	processes := make([]*virtualProcess, 0, len(s.processes))
	for _, process := range s.processes {
		processes = append(processes, process)
	}
	s.state = sandbox.State{}
	s.fileRoots = map[string]string{}
	s.processes = map[string]*virtualProcess{}
	s.fs = NewFileSystem()
	s.mu.Unlock()
	for _, process := range processes {
		process.cancel()
	}
	_ = sandbox.RemoveTree(host)
	for _, folder := range roots {
		_ = sandbox.RemoveTree(folder)
	}
	return nil
}

// ResolveFilesRoot keeps the namespace as the sandbox path.
func (s *Sandbox) ResolveFilesRoot(namespace string) (string, bool) {
	normalized, err := sandbox.NormalizedRoot(namespace)
	if err != nil {
		return "", false
	}
	return normalized, true
}

// WriteFiles writes files under root, a sandbox path outside the workspace.
func (s *Sandbox) WriteFiles(ctx context.Context, request sandbox.WriteFilesRequest) (sandbox.WriteFilesResult, error) {
	s.mu.Lock()
	if s.state.String("host_workspace") == "" {
		s.mu.Unlock()
		return sandbox.WriteFilesResult{}, errors.New("Bashkit sandbox is not created")
	}
	if sandbox.PathsOverlap(request.Root, DefaultWorkspace) {
		s.mu.Unlock()
		return sandbox.WriteFilesResult{}, fmt.Errorf("files cannot be attached at %q: it overlaps the workspace",
			request.Root)
	}
	for root := range s.fileRoots {
		if root != request.Root && sandbox.PathsOverlap(root, request.Root) {
			s.mu.Unlock()
			return sandbox.WriteFilesResult{}, fmt.Errorf("files at %q would overlap the files at %q", request.Root, root)
		}
	}
	host, ok := s.fileRoots[request.Root]
	if !ok {
		digest := sha256.Sum256([]byte(request.Root))
		host = filepath.Join(os.TempDir(), "mistral-vibe-harness-bashkit-files", s.def.InstanceID,
			hex.EncodeToString(digest[:])[:16])
		s.fileRoots[request.Root] = host
		s.state.Set("file_roots", s.fileRoots)
		s.fs.Mount(request.Root, host, false)
	}
	s.mu.Unlock()
	resolved, err := sandbox.ResolveFileSource(ctx, request.Source)
	if err != nil {
		return sandbox.WriteFilesResult{}, err
	}
	if request.Replace {
		_ = sandbox.RemoveTree(host)
	}
	if err := sandbox.WriteFilesToFolder(host, resolved.Files); err != nil {
		return sandbox.WriteFilesResult{}, err
	}
	return sandbox.WriteFilesResult{Root: request.Root, SourceResult: resolved.Result}, nil
}

// Execute runs a command in the virtual bash.
func (s *Sandbox) Execute(ctx context.Context, request sandbox.ExecuteRequest) (sandbox.ExecuteResult, error) {
	s.mu.Lock()
	host := s.state.String("host_workspace")
	network := s.def.Network
	s.mu.Unlock()
	if host == "" {
		return sandbox.ExecuteResult{}, errors.New("Bashkit sandbox is not created")
	}
	if request.OperationName == "hook.execute" {
		request.OperationName = "bash"
	}
	if request.TimeoutSeconds <= 0 {
		request.TimeoutSeconds = sandbox.UnsetBashSeconds
	}
	if request.OperationName == "bash" {
		return s.runBash(ctx, request, network)
	}
	return s.runTool(ctx, request)
}

func (s *Sandbox) runBash(ctx context.Context, request sandbox.ExecuteRequest, network *NetworkPolicy) (sandbox.ExecuteResult, error) {
	interpreter := s.interpreter(request.Cwd, request.Env, network)
	result := interpreter.Execute(ctx, request.Command)
	return sandbox.ExecuteResult{ExitCode: result.ExitCode, Stdout: result.Stdout, Stderr: result.Stderr,
		StdoutTruncated: result.StdoutTruncated, StderrTruncated: result.StderrTruncated}, nil
}

func (s *Sandbox) interpreter(cwd string, env map[string]string, network *NetworkPolicy) *Interpreter {
	s.mu.Lock()
	base := make(map[string]string, len(env)+4)
	base["PATH"] = "/usr/local/bin:/usr/bin:/bin"
	base["HOME"] = "/root"
	base["PWD"] = DefaultWorkspace
	base["SHELL"] = "/bin/bash"
	for key, value := range env {
		base[key] = value
	}
	fs := s.fs
	s.mu.Unlock()
	if cwd == "" {
		cwd = DefaultWorkspace
	}
	interpreter := NewInterpreter(fs, base, cwd, Limits{Timeout: time.Duration(s.timeoutSeconds()) * time.Second})
	interpreter.SetNetwork(network)
	return interpreter
}

func (s *Sandbox) timeoutSeconds() int { return sandbox.UnsetBashSeconds }

// runTool runs one of the file tools natively on the virtual filesystem (Python bashkit_tools.dispatch).
func (s *Sandbox) runTool(_ context.Context, request sandbox.ExecuteRequest) (sandbox.ExecuteResult, error) {
	operation := strings.TrimPrefix(request.OperationName, "file_system.")
	var output any
	switch operation {
	case "read_file":
		output = s.toolReadFile(request.Arguments)
	case "write_file":
		output = s.toolWriteFile(request.Arguments)
	case "edit":
		output = s.toolEdit(request.Arguments)
	case "grep":
		output = s.toolGrep(request.Arguments)
	default:
		return sandbox.ExecuteResult{ExitCode: 2, Stderr: fmt.Sprintf("Unsupported Bashkit tool metadata: %s",
			request.OperationName)}, nil
	}
	encoded, _ := json.Marshal(output)
	return sandbox.ExecuteResult{Stdout: string(encoded)}, nil
}

func decodeArguments(arguments map[string]json.RawMessage, out any) error {
	encoded, _ := json.Marshal(arguments)
	return json.Unmarshal(encoded, out)
}

func (s *Sandbox) toolReadFile(arguments map[string]json.RawMessage) any {
	var input struct {
		Path   string `json:"path"`
		Offset int    `json:"offset"`
		Limit  int    `json:"limit"`
	}
	if err := decodeArguments(arguments, &input); err != nil {
		return toolFailure("invalid_arguments", err.Error())
	}
	full, err := s.sandboxPath(input.Path)
	if err != nil {
		return toolFailure("invalid_arguments", err.Error())
	}
	content, err := s.fs.ReadFile(full)
	if err != nil {
		return toolFailure("missing_file", fmt.Sprintf("File not found at: %s", full))
	}
	lines := strings.SplitAfter(string(content), "\n")
	if input.Offset > 0 {
		lines = lines[min(input.Offset, len(lines)):]
	}
	if input.Limit > 0 && input.Limit < len(lines) {
		lines = lines[:input.Limit]
	}
	return map[string]any{"path": full, "content": strings.Join(lines, ""), "file_size_bytes": len(content),
		"offset": input.Offset, "lines_read": len(lines), "was_truncated": false}
}

func (s *Sandbox) toolWriteFile(arguments map[string]json.RawMessage) any {
	var input struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := decodeArguments(arguments, &input); err != nil {
		return toolFailure("invalid_arguments", err.Error())
	}
	full, err := s.sandboxPath(input.Path)
	if err != nil {
		return toolFailure("invalid_arguments", err.Error())
	}
	existed := s.fs.Exists(full)
	if err := s.fs.WriteFile(full, []byte(input.Content), 0o644); err != nil {
		return toolFailure("tool_failed", err.Error())
	}
	return map[string]any{"path": full, "bytes_written": len(input.Content), "file_existed": existed}
}

// RunFileTool runs a built-in file tool on the virtual filesystem (Python bashkit_tools.dispatch).
func (s *Sandbox) RunFileTool(ctx context.Context, operation string, arguments map[string]json.RawMessage) (json.RawMessage, error) {
	if !s.started() {
		return nil, errors.New("Bashkit sandbox is not created")
	}
	var output any
	switch operation {
	case "read_file":
		output = s.toolReadFile(arguments)
	case "write_file":
		output = s.toolWriteFile(arguments)
	case "edit":
		output = s.toolEdit(arguments)
	default:
		return nil, fmt.Errorf("Unsupported Bashkit tool metadata: file_system.%s", operation)
	}
	if failure, ok := output.(map[string]any)["outcome"]; ok {
		if failed, ok := failure.(map[string]any)["failure"].(map[string]any); ok {
			code, _ := failed["code"].(string)
			message, _ := failed["message"].(string)
			return nil, &sandbox.ToolFailure{Code: code, Message: message}
		}
	}
	return json.Marshal(output)
}

func (s *Sandbox) started() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.String("host_workspace") != ""
}

func (s *Sandbox) toolEdit(arguments map[string]json.RawMessage) any {
	var input struct {
		Path       string `json:"path"`
		OldString  string `json:"old_string"`
		NewString  string `json:"new_string"`
		ReplaceAll bool   `json:"replace_all"`
	}
	if err := decodeArguments(arguments, &input); err != nil {
		return toolFailure("invalid_arguments", err.Error())
	}
	full, err := s.sandboxPath(input.Path)
	if err != nil {
		return toolFailure("invalid_arguments", err.Error())
	}
	content, err := s.fs.ReadFile(full)
	if err != nil {
		return toolFailure("missing_file", fmt.Sprintf("File not found at: %s", full))
	}
	text := string(content)
	count := strings.Count(text, input.OldString)
	switch {
	case input.OldString == "" || count == 0:
		return toolFailure("tool_failed", "old_string was not found in the file")
	case count > 1 && !input.ReplaceAll:
		return toolFailure("tool_failed", fmt.Sprintf("old_string occurs %d times; make it unique or set replace_all=true",
			count))
	}
	if input.ReplaceAll {
		text = strings.ReplaceAll(text, input.OldString, input.NewString)
	} else {
		text = strings.Replace(text, input.OldString, input.NewString, 1)
	}
	if err := s.fs.WriteFile(full, []byte(text), 0o644); err != nil {
		return toolFailure("tool_failed", err.Error())
	}
	replaced := 1
	if input.ReplaceAll {
		replaced = count
	}
	return map[string]any{"path": full, "replaced": replaced}
}

func (s *Sandbox) toolGrep(arguments map[string]json.RawMessage) any {
	var input struct {
		Pattern    string `json:"pattern"`
		Path       string `json:"path"`
		MaxMatches int    `json:"max_matches"`
	}
	if err := decodeArguments(arguments, &input); err != nil {
		return toolFailure("invalid_arguments", err.Error())
	}
	if input.MaxMatches <= 0 {
		input.MaxMatches = 100
	}
	full, err := s.sandboxPath(input.Path)
	if err != nil {
		return toolFailure("invalid_arguments", err.Error())
	}
	content, err := s.fs.ReadFile(full)
	if err != nil {
		return toolFailure("missing_file", err.Error())
	}
	expression, err := regexpCompile(input.Pattern)
	if err != nil {
		return toolFailure("invalid_arguments", err.Error())
	}
	var matches []string
	for _, line := range strings.Split(string(content), "\n") {
		if expression.MatchString(line) {
			matches = append(matches, line)
			if len(matches) == input.MaxMatches {
				break
			}
		}
	}
	return map[string]any{"matches": strings.Join(matches, "\n"), "match_count": len(matches),
		"was_truncated": false}
}

func regexpCompile(pattern string) (*regexp.Regexp, error) {
	return regexp.Compile(pattern)
}

func toolFailure(code, message string) map[string]any {
	return map[string]any{"outcome": map[string]any{"failure": map[string]any{"code": code, "message": message}}}
}

// sandboxPath resolves a tool path against the workspace (Python bashkit_tools.sandbox_path).
func (s *Sandbox) sandboxPath(name string) (string, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "", errors.New("Path cannot be empty")
	}
	candidate := trimmed
	if !strings.HasPrefix(candidate, "/") {
		candidate = DefaultWorkspace + "/" + candidate
	}
	normalized := path.Clean(candidate)
	if strings.ContainsRune(normalized, 0) {
		return "", fmt.Errorf("sandbox path cannot contain NUL bytes: %q", name)
	}
	for _, part := range strings.Split(normalized, "/") {
		if part == ".." {
			return "", fmt.Errorf("sandbox path cannot contain parent traversal: %q", name)
		}
	}
	return normalized, nil
}

// ReadFile reads a file of the virtual filesystem.
func (s *Sandbox) ReadFile(_ context.Context, request sandbox.ReadFileRequest) (sandbox.ReadFileResult, error) {
	full, err := s.sandboxPath(request.Path)
	if err != nil {
		return sandbox.ReadFileResult{}, err
	}
	content, err := s.fs.ReadFile(full)
	if err != nil {
		return sandbox.ReadFileResult{}, fmt.Errorf("%s: %w", request.Path, sandbox.ErrFileNotFound)
	}
	if len(content) > request.MaxBytes {
		return sandbox.ReadFileResult{}, errors.New("Sandbox file exceeds max_bytes")
	}
	return sandbox.ReadFileResult{Content: content, SizeBytes: len(content)}, nil
}

// SupportsBackgroundProcesses is true: a background command is a goroutine.
func (*Sandbox) SupportsBackgroundProcesses() bool { return true }

// StartProcess starts a command in the background.
func (s *Sandbox) StartProcess(ctx context.Context, command, cwd string, env map[string]string) (string, error) {
	s.mu.Lock()
	if s.state.String("host_workspace") == "" {
		s.mu.Unlock()
		return "", errors.New("Bashkit sandbox is not created")
	}
	s.next++
	id := fmt.Sprintf("proc-%d", s.next)
	runCtx, cancel := context.WithCancel(ctx)
	process := &virtualProcess{status: sandbox.ProcessStatus{ID: id, Running: true}, done: make(chan struct{}),
		cancel: cancel, stdout: &limitedBuffer{}, stderr: &limitedBuffer{}}
	s.processes[id] = process
	network := s.def.Network
	s.mu.Unlock()
	go func() {
		defer close(process.done)
		interpreter := s.interpreter(cwd, env, network)
		interpreter.limits.Timeout = 0
		result := interpreter.Execute(runCtx, command)
		s.mu.Lock()
		process.status.Running = false
		process.status.ExitCode = &result.ExitCode
		process.status.Stdout = result.Stdout
		process.status.Stderr = result.Stderr
		s.mu.Unlock()
	}()
	return id, nil
}

// ProcessOutput returns what a background process wrote.
func (s *Sandbox) ProcessOutput(ctx context.Context, id string, wait time.Duration) (sandbox.ProcessStatus, error) {
	process, err := s.process(id)
	if err != nil {
		return sandbox.ProcessStatus{}, err
	}
	if wait > 0 {
		select {
		case <-process.done:
		case <-time.After(wait):
		case <-ctx.Done():
			return sandbox.ProcessStatus{}, ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	status := process.status
	if status.Running {
		combined := process.stdout.String() + process.stderr.String()
		if len(combined) > process.read {
			status.Stdout = combined[process.read:]
			process.read = len(combined)
		}
	}
	return status, nil
}

// ProcessWait waits for a background process.
func (s *Sandbox) ProcessWait(ctx context.Context, id string, wait time.Duration) (sandbox.ProcessStatus, error) {
	process, err := s.process(id)
	if err != nil {
		return sandbox.ProcessStatus{}, err
	}
	if wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		select {
		case <-process.done:
		case <-timer.C:
		case <-ctx.Done():
			return sandbox.ProcessStatus{}, ctx.Err()
		}
	} else {
		select {
		case <-process.done:
		case <-ctx.Done():
			return sandbox.ProcessStatus{}, ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return process.status, nil
}

// StopProcess ends a background process.
func (s *Sandbox) StopProcess(_ context.Context, id string) error {
	process, err := s.process(id)
	if err != nil {
		return err
	}
	process.cancel()
	return nil
}

// DisposeProcess forgets a background process.
func (s *Sandbox) DisposeProcess(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	process, ok := s.processes[id]
	if !ok {
		return fmt.Errorf("no background process %s", id)
	}
	if process.status.Running {
		return fmt.Errorf("background process %s is still running: stop it first", id)
	}
	delete(s.processes, id)
	return nil
}

func (s *Sandbox) process(id string) (*virtualProcess, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	process, ok := s.processes[id]
	if !ok {
		return nil, fmt.Errorf("no background process %s", id)
	}
	return process, nil
}

func newID() string {
	var b [16]byte
	_, _ = cryptoRand.Read(b[:])
	return hex.EncodeToString(b[:])
}

var (
	_ sandbox.Runtime             = (*Sandbox)(nil)
	_ sandbox.FileHolder          = (*Sandbox)(nil)
	_ sandbox.BackgroundProcesses = (*Sandbox)(nil)
	_ sandbox.NativeFileTools     = (*Sandbox)(nil)
)
