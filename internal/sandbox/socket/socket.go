// Package socket is the sandbox a caller serves on a Unix socket (Python socket.py, SocketSandbox): the agent
// socket protocol of Vibe, version 2, over JSON-RPC. The caller runs the session's commands and file reads wherever
// its workspace lives, and the SDK's own tools run unchanged on top of them.
package socket

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/tguidoux/mistralai-agents-go/internal/sandbox"
)

// The protocol constants (Python socket.py).
const (
	// ProtocolVersion is the version of the agent socket protocol the SDK speaks.
	ProtocolVersion = 2
	// TimeoutErrorCode is the error code of a command that outlived its timeout.
	TimeoutErrorCode = -32001
	// AbortErrorCode is the error code with which the caller aborts the session.
	AbortErrorCode = -32002
	// TimeoutExitCode is the exit code a timed-out command reports.
	TimeoutExitCode = 124
	// RequestTimeout bounds the handshake and a file read.
	RequestTimeout = 60 * time.Second
	// ExecuteGrace is how long past its own timeout a command's reply may take to arrive.
	ExecuteGrace = 30 * time.Second
	// UntimedCommandLimit bounds a command with no timeout of its own.
	UntimedCommandLimit = time.Hour
	// UploadPartBytes is the size of one uploaded part.
	UploadPartBytes = 64 * 1024
	// UploadStepTimeout bounds the command that writes one part.
	UploadStepTimeout = 120
	// UploadConcurrency is how many parts are written at once.
	UploadConcurrency = 4
)

// Error is the caller's sandbox failing to answer a request (Python SocketSandboxError).
type Error struct{ Message string }

func (e *Error) Error() string { return e.Message }

// AbortedError says the caller aborted the session (Python SocketSandboxAbortedError).
type AbortedError struct{ Message string }

func (e *AbortedError) Error() string { return e.Message }

// RPCError is a JSON-RPC error answer.
type RPCError struct {
	Code    int
	Message string
	Data    json.RawMessage
}

func (e *RPCError) Error() string { return fmt.Sprintf("%s (%d)", e.Message, e.Code) }

// Sandbox is the sandbox a caller serves on a Unix socket.
type Sandbox struct {
	path string
	// Dial connects to the socket; nil dials the Unix socket at path.
	Dial func(ctx context.Context) (net.Conn, error)

	mu           sync.Mutex
	workspace    string
	python       string
	initializing bool
}

// New returns the sandbox served at the Unix socket path.
func New(path string) *Sandbox { return &Sandbox{path: path} }

// Path is the environment socket the caller serves.
func (s *Sandbox) Path() string { return s.path }

// Kind names the sandbox in metrics.
func (*Sandbox) Kind() string { return "socket" }

// Workspace is the sandbox's workspace, as the handshake named it.
func (s *Sandbox) Workspace() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.workspace
}

// State is the socket path, so a restored copy reaches the same server.
func (s *Sandbox) State() map[string]json.RawMessage {
	return map[string]json.RawMessage{"path": sandbox.Raw(s.path)}
}

// Start performs the handshake, once.
func (s *Sandbox) Start(ctx context.Context, _ sandbox.ProvisioningIdentity) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.workspace != "" {
		return nil
	}
	var result struct {
		ProtocolVersion int     `json:"protocolVersion"`
		Workspace       *string `json:"workspace"`
		Python          *string `json:"python"`
	}
	if err := s.call(ctx, "agent/initialize", map[string]any{"protocolVersion": ProtocolVersion,
		"vibeVersion": "1.2.1"}, &result, RequestTimeout, false); err != nil {
		return err
	}
	if result.ProtocolVersion != ProtocolVersion {
		return &Error{Message: fmt.Sprintf("the environment socket speaks protocol %d; this SDK speaks protocol %d",
			result.ProtocolVersion, ProtocolVersion)}
	}
	if result.Workspace == nil || *result.Workspace == "" {
		return &Error{Message: "the environment socket serves no sandbox: its handshake names no workspace"}
	}
	s.workspace = *result.Workspace
	if result.Python != nil {
		s.python = *result.Python
	}
	return nil
}

// Stop does nothing: the caller owns the sandbox.
func (*Sandbox) Stop(context.Context) error { return nil }

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Execute runs a command through the socket.
func (s *Sandbox) Execute(ctx context.Context, request sandbox.ExecuteRequest) (sandbox.ExecuteResult, error) {
	if err := s.Start(ctx, sandbox.ProvisioningIdentity{}); err != nil {
		return sandbox.ExecuteResult{}, err
	}
	command := request.Command
	if s.python != "" {
		command = helperCommandOn(s.python, command)
	}
	if len(request.Env) > 0 {
		export, err := exportEnv(request.Env)
		if err != nil {
			return sandbox.ExecuteResult{}, err
		}
		command = export + "\n" + command
	}
	timeout := time.Duration(request.TimeoutSeconds) * time.Second
	wait := UntimedCommandLimit
	if request.TimeoutSeconds > 0 {
		wait = timeout + ExecuteGrace
	}
	var result struct {
		ExitCode int    `json:"exitCode"`
		Stdout   string `json:"stdout"`
		Stderr   string `json:"stderr"`
	}
	err := s.call(ctx, "sandbox/execute", map[string]any{"command": command, "cwd": request.Cwd,
		"timeout": request.TimeoutSeconds}, &result, wait, true)
	var rpc *RPCError
	if errors.As(err, &rpc) && rpc.Code == TimeoutErrorCode {
		limit := request.TimeoutSeconds
		var data struct {
			TimeoutSeconds *float64 `json:"timeoutSeconds"`
		}
		_ = json.Unmarshal(rpc.Data, &data)
		stderr := "Command timed out"
		if data.TimeoutSeconds != nil {
			stderr = fmt.Sprintf("Command timed out after %gs", *data.TimeoutSeconds)
		} else if limit > 0 {
			stderr = fmt.Sprintf("Command timed out after %ds", limit)
		}
		return sandbox.ExecuteResult{ExitCode: TimeoutExitCode, Stderr: stderr}, nil
	}
	if err != nil {
		return sandbox.ExecuteResult{}, err
	}
	return sandbox.ExecuteResult{ExitCode: result.ExitCode, Stdout: result.Stdout, Stderr: result.Stderr}, nil
}

// ReadFile reads a file through the socket.
func (s *Sandbox) ReadFile(ctx context.Context, request sandbox.ReadFileRequest) (sandbox.ReadFileResult, error) {
	if err := s.Start(ctx, sandbox.ProvisioningIdentity{}); err != nil {
		return sandbox.ReadFileResult{}, err
	}
	var result struct {
		ContentBase64 *string `json:"contentBase64"`
	}
	if err := s.call(ctx, "sandbox/readFile", map[string]any{"path": request.Path,
		"maxBytes": request.MaxBytes + 1}, &result, RequestTimeout, false); err != nil {
		return sandbox.ReadFileResult{}, err
	}
	if result.ContentBase64 == nil {
		return sandbox.ReadFileResult{}, fmt.Errorf("%s: %w", request.Path, sandbox.ErrFileNotFound)
	}
	content, err := base64.StdEncoding.DecodeString(*result.ContentBase64)
	if err != nil {
		return sandbox.ReadFileResult{}, &Error{Message: fmt.Sprintf(
			"the environment socket sent malformed sandbox/readFile content for %s: %v", request.Path, err)}
	}
	if len(content) > request.MaxBytes {
		return sandbox.ReadFileResult{}, &Error{Message: fmt.Sprintf("%s is larger than max_bytes=%d",
			request.Path, request.MaxBytes)}
	}
	return sandbox.ReadFileResult{Content: content, SizeBytes: len(content)}, nil
}

// WriteFiles writes the files of source under root through commands: the protocol has no file write, so the files
// travel as a gzipped tar in base64 parts, each written by one command, then extracted by one more.
func (s *Sandbox) WriteFiles(ctx context.Context, request sandbox.WriteFilesRequest) (sandbox.WriteFilesResult, error) {
	if err := s.Start(ctx, sandbox.ProvisioningIdentity{}); err != nil {
		return sandbox.WriteFilesResult{}, err
	}
	publication, isPublication := sandbox.FileMaterializationFromSource(request.Source)
	if isPublication && request.Replace {
		return sandbox.WriteFilesResult{}, errors.New("immutable materialization must not replace its shared namespace")
	}
	resolved, err := sandbox.ResolveFileSource(ctx, request.Source)
	if err != nil {
		return sandbox.WriteFilesResult{}, err
	}
	if isPublication && len(resolved.Files) == 0 {
		return sandbox.WriteFilesResult{Root: request.Root}, nil
	}
	archive, err := sandbox.FilesToTar(resolved.Files)
	if err != nil {
		return sandbox.WriteFilesResult{}, err
	}
	compressed, err := gzipBytes(archive)
	if err != nil {
		return sandbox.WriteFilesResult{}, err
	}
	prefix := sandbox.UploadPrefix()
	parts := make([]string, 0, (len(compressed)+UploadPartBytes-1)/UploadPartBytes)
	for n := 0; n < len(compressed); n += UploadPartBytes {
		parts = append(parts, fmt.Sprintf("%s.%05d", prefix, len(parts)))
	}
	var wg sync.WaitGroup
	slots := make(chan struct{}, UploadConcurrency)
	errs := make(chan error, len(parts))
	for index, part := range parts {
		start := index * UploadPartBytes
		end := min(start+UploadPartBytes, len(compressed))
		encoded := base64.StdEncoding.EncodeToString(compressed[start:end])
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			if err := s.runUploadStep(ctx, fmt.Sprintf("printf %%s %s > %s", encoded, sandbox.ShellQuote(part))); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			_ = s.runUploadStep(ctx, sandbox.ShellJoin(append([]string{"rm", "-f", "--"}, parts...)...))
			return sandbox.WriteFilesResult{}, err
		}
	}
	bundleDirectory := ""
	if isPublication {
		bundleDirectory = publication.Directory
	}
	python := s.python
	if python == "" {
		python = "python3"
	}
	if err := s.runUploadStep(ctx, sandbox.ShellJoin(python, "-I", "-c", sandbox.ExtractFilesProgram, prefix,
		fmt.Sprint(len(parts)), request.Root, map[bool]string{true: "1", false: "0"}[request.Replace],
		bundleDirectory)); err != nil {
		_ = s.runUploadStep(ctx, sandbox.ShellJoin(append([]string{"rm", "-f", "--"}, parts...)...))
		return sandbox.WriteFilesResult{}, err
	}
	return sandbox.WriteFilesResult{Root: request.Root, SourceResult: resolved.Result}, nil
}

func (s *Sandbox) runUploadStep(ctx context.Context, command string) error {
	result, err := s.Execute(ctx, sandbox.ExecuteRequest{Command: command, OperationName: "write_files", Cwd: "/",
		TimeoutSeconds: UploadStepTimeout})
	if err != nil {
		return err
	}
	if result.ExitCode != 0 {
		return &Error{Message: fmt.Sprintf("writing files into the sandbox failed: %s",
			firstNonEmpty(result.Stderr, result.Stdout))}
	}
	return nil
}

func firstNonEmpty(first, second string) string {
	if first != "" {
		return first
	}
	return second
}

// call sends one request to the caller; every failure is an *Error.
func (s *Sandbox) call(ctx context.Context, method string, params any, out any, timeout time.Duration,
	keepTimeout bool) error {
	dial := s.Dial
	if dial == nil {
		dial = func(ctx context.Context) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", s.path)
		}
	}
	callCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	conn, err := dial(callCtx)
	if err != nil {
		return &Error{Message: fmt.Sprintf("the environment socket at %s failed %s: %v", s.path, method, err)}
	}
	defer conn.Close()
	requestID := time.Now().UnixNano()
	encoded, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": requestID, "method": method, "params": params})
	if _, err := conn.Write(append(encoded, '\n')); err != nil {
		return &Error{Message: fmt.Sprintf("the environment socket at %s failed %s: %v", s.path, method, err)}
	}
	reader := bufio.NewReader(conn)
	line, err := reader.ReadString('\n')
	if err != nil {
		if callCtx.Err() != nil {
			return &Error{Message: fmt.Sprintf("the environment socket did not answer %s in time", method)}
		}
		return &Error{Message: fmt.Sprintf("the environment socket at %s failed %s: %v", s.path, method, err)}
	}
	var reply struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int             `json:"code"`
			Message string          `json:"message"`
			Data    json.RawMessage `json:"data"`
		} `json:"error"`
	}
	if err := json.Unmarshal([]byte(line), &reply); err != nil {
		return &Error{Message: fmt.Sprintf("the environment socket sent a malformed %s result: %v", method, err)}
	}
	if reply.Error != nil {
		rpc := &RPCError{Code: reply.Error.Code, Message: reply.Error.Message, Data: reply.Error.Data}
		if rpc.Code == AbortErrorCode {
			return &AbortedError{Message: rpc.Message}
		}
		if rpc.Code == TimeoutErrorCode && keepTimeout {
			return rpc
		}
		return &Error{Message: fmt.Sprintf("the environment socket failed %s: %s (%d)", method, rpc.Message, rpc.Code)}
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(reply.Result, out); err != nil {
		return &Error{Message: fmt.Sprintf("the environment socket sent a malformed %s result: %v", method, err)}
	}
	return nil
}

// helperCommandOn runs command with the sandbox's own Python in place of python3 (Python helper_command_on).
func helperCommandOn(python, command string) string {
	return strings.ReplaceAll(command, "python3 ", python+" ")
}

// exportEnv is shell source exporting env: each value is quoted, and each name must be a portable variable name.
func exportEnv(env map[string]string) (string, error) {
	var invalid []string
	for name := range env {
		if !envName.MatchString(name) {
			invalid = append(invalid, name)
		}
	}
	if len(invalid) > 0 {
		return "", &Error{Message: fmt.Sprintf("the command's environment has invalid variable names: %v", invalid)}
	}
	names := make([]string, 0, len(env))
	for name := range env {
		names = append(names, name)
	}
	// sorted for a stable command
	for i := 1; i < len(names); i++ {
		for j := i; j > 0 && names[j] < names[j-1]; j-- {
			names[j], names[j-1] = names[j-1], names[j]
		}
	}
	pairs := make([]string, 0, len(names))
	for _, name := range names {
		pairs = append(pairs, name+"="+sandbox.ShellQuote(env[name]))
	}
	return "export " + strings.Join(pairs, " "), nil
}

func gzipBytes(data []byte) ([]byte, error) {
	var buffer bytes.Buffer
	writer := gzip.NewWriter(&buffer)
	if _, err := writer.Write(data); err != nil {
		return nil, err
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}
