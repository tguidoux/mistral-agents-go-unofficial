package sandbox

import (
	"context"
	cryptoRand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"sync"
	"unicode/utf8"
)

// ExecutionResult is the result of a command a hook or a tool runs (Python SandboxExecutionResult).
type ExecutionResult struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

// ExecuteOptions are the options of HookSandbox.Execute.
type ExecuteOptions struct {
	// Cwd defaults to the workspace.
	Cwd            string
	TimeoutSeconds int
	Env            map[string]string
}

// HookSandbox is the sandbox as a sandbox hook or an SDK tool reaches it (Python contracts.HookSandbox): commands
// run at most once, files are read from and written to the sandbox.
type HookSandbox struct {
	runtime Runtime
	// inline makes WriteFile carry the content in the request, as a workflow-hosted hook must.
	inline bool
}

// NewHookSandbox returns the sandbox a hook reaches through runtime.
func NewHookSandbox(runtime Runtime) *HookSandbox { return &HookSandbox{runtime: runtime} }

// Runtime is the sandbox behind the hook sandbox; nil when the session has none.
func (h *HookSandbox) Runtime() Runtime { return h.runtime }

// IsExecutable reports whether the session has a sandbox that runs commands.
func (h *HookSandbox) IsExecutable() bool { return h.runtime != nil && h.runtime.Workspace() != "" }

// Workspace is the sandbox's workspace directory, or "" when it has none.
func (h *HookSandbox) Workspace() string {
	if h.runtime == nil {
		return ""
	}
	return h.runtime.Workspace()
}

// Execute runs a command in the sandbox, at most once.
func (h *HookSandbox) Execute(ctx context.Context, command string, options ExecuteOptions) (ExecutionResult, error) {
	if !h.IsExecutable() {
		return ExecutionResult{}, errors.New("The current session has no accessible executable sandbox")
	}
	cwd := options.Cwd
	if cwd == "" {
		cwd = h.Workspace()
	}
	result, err := h.runtime.Execute(ctx, ExecuteRequest{Command: command, OperationName: "hook.execute", Cwd: cwd,
		TimeoutSeconds: options.TimeoutSeconds, Env: options.Env, RetryMode: AtMostOnce})
	if err != nil {
		return ExecutionResult{}, err
	}
	return ExecutionResult{ExitCode: result.ExitCode, Stdout: result.Stdout, Stderr: result.Stderr}, nil
}

// ReadFile reads a whole file; a relative path is under the workspace. A file over maxBytes is refused, never cut.
func (h *HookSandbox) ReadFile(ctx context.Context, file string, maxBytes int) ([]byte, error) {
	if !h.IsExecutable() {
		return nil, errors.New("The current session has no accessible executable sandbox")
	}
	if maxBytes <= 0 {
		maxBytes = 1024 * 1024
	}
	if !strings.HasPrefix(file, "/") {
		file = h.Workspace() + "/" + file
	}
	result, err := h.runtime.ReadFile(ctx, ReadFileRequest{Path: file, MaxBytes: maxBytes})
	if err != nil {
		return nil, err
	}
	return result.Content, nil
}

// WriteFile writes content to a file outside the workspace and returns its path in the sandbox. name is a relative
// path under the folder the sandbox keeps for hook files.
func (h *HookSandbox) WriteFile(ctx context.Context, name string, content []byte) (string, error) {
	if !h.IsExecutable() {
		return "", errors.New("The current session has no accessible executable sandbox")
	}
	relative, err := NormalizedRelativePath(name)
	if err != nil {
		return "", err
	}
	var source FileSource
	if h.inline {
		text, ok := utf8Text(content)
		if !ok {
			return "", errors.New("A served sandbox hook can write only UTF-8 text with write_file")
		}
		source, err = InlineFileSource(relative, text)
		if err != nil {
			return "", err
		}
	} else {
		key, err := registerPendingFile(relative, content)
		if err != nil {
			return "", err
		}
		defer forgetPendingFile(key)
		source = FileSource{Resolver: HookFilesResolver, Refs: rawJSON(key)}
	}
	written, err := h.runtime.WriteFiles(ctx, WriteFilesRequest{Root: HookFilesRoot, Source: source})
	if err != nil {
		return "", err
	}
	return path.Join(written.Root, relative), nil
}

func utf8Text(content []byte) (string, bool) {
	text := string(content)
	if !utf8Valid(text) {
		return "", false
	}
	return text, true
}

// HookFilesResolver resolves the files a hook wrote in this process.
const HookFilesResolver = "agents-sdk-hook-files"

var pendingFiles = pendingFileStore{}

type pendingFileStore struct {
	mu      sync.Mutex
	pending map[string]ResolvedFile
}

func registerPendingFile(relative string, content []byte) (string, error) {
	pendingFiles.mu.Lock()
	defer pendingFiles.mu.Unlock()
	if pendingFiles.pending == nil {
		pendingFiles.pending = map[string]ResolvedFile{}
	}
	key := newHexID()
	pendingFiles.pending[key] = ResolvedFile{Path: relative, Content: content}
	return key, nil
}

func forgetPendingFile(key string) {
	pendingFiles.mu.Lock()
	defer pendingFiles.mu.Unlock()
	delete(pendingFiles.pending, key)
}

func init() {
	_ = RegisterFileResolver(HookFilesResolver, func(_ context.Context, refs json.RawMessage) (ResolvedFiles, error) {
		var key string
		if err := json.Unmarshal(refs, &key); err != nil {
			return ResolvedFiles{}, err
		}
		pendingFiles.mu.Lock()
		defer pendingFiles.mu.Unlock()
		file, ok := pendingFiles.pending[key]
		if !ok {
			return ResolvedFiles{}, fmt.Errorf("hook file %q is no longer pending", key)
		}
		return ResolvedFiles{Files: []ResolvedFile{file}}, nil
	})
}

func newHexID() string {
	var b [16]byte
	_, _ = cryptoRand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func utf8Valid(text string) bool { return utf8.ValidString(text) }

func rawJSON(value any) json.RawMessage {
	encoded, _ := json.Marshal(value)
	return json.RawMessage(encoded)
}
