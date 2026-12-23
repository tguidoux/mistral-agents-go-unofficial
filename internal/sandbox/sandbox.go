// Package sandbox is the Go port of the sandbox half of mistralai-agents 1.2.1: the contracts of
// mistralai.vibe.harness.runtime.sandbox (the SandboxDriver port, execute/read/write requests, file sources) and of
// mistralai.vibe_agents.sdk.sandbox (the managed drivers and their helpers).
//
// A [Runtime] is one session's sandbox: it starts and stops, runs commands with a timeout, reads, writes and lists
// files, uploads and downloads, and keeps background processes. The drivers live in subpackages: [localhost] (the
// host, Python LocalHostSandboxDriver), [localdocker] (a Docker container), [bashkit] (a virtual bash in this
// process), [mistral] (Mistral Cloud, on Koyeb), [blokhus] (experimental microVMs) and [socket] (a sandbox a caller
// serves on a Unix socket). [Manager] provisions one for a session: it creates it, runs the sandbox hooks, and
// gives the file, shell and process tools the model gets.
package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// DefaultWorkspace is the workspace of a sandbox that is not the host (Python DEFAULT_WORKSPACE).
const DefaultWorkspace = "/workspace"

// ExecuteRequest is one command (Python SandboxExecuteRequest).
type ExecuteRequest struct {
	Command        string
	OperationName  string
	Arguments      map[string]json.RawMessage
	Cwd            string
	TimeoutSeconds int
	// Env is added to the sandbox's environment.
	Env map[string]string
	// RetryMode is RetrySafe (the default) or AtMostOnce.
	RetryMode RetryMode
}

// RetryMode says whether a failed call may run the command again.
type RetryMode string

// The retry modes.
const (
	// RetrySafe lets a driver retry a call that failed before or while the command ran.
	RetrySafe RetryMode = "retry_safe"
	// AtMostOnce runs the command at most once: a retry could repeat its effects.
	AtMostOnce RetryMode = "at_most_once"
)

// ExecuteResult is the outcome of a command. A non-zero exit code is a result, not an error.
type ExecuteResult struct {
	ExitCode        int
	Stdout          string
	Stderr          string
	StdoutTruncated bool
	StderrTruncated bool
}

// ReadFileRequest reads at most MaxBytes of Path.
type ReadFileRequest struct {
	Path     string
	MaxBytes int
}

// ReadFileResult is a file's content.
type ReadFileResult struct {
	Content   []byte
	SizeBytes int
}

// WriteFilesRequest writes the files a file source resolves under Root.
type WriteFilesRequest struct {
	Root    string
	Source  FileSource
	Replace bool
}

// WriteFilesResult is where the files were written.
type WriteFilesResult struct {
	Root string
	// SourceResult is what the source's resolver reported, or nil.
	SourceResult json.RawMessage
}

// ProvisioningIdentity names one provisioning attempt of one generation of the sandbox.
type ProvisioningIdentity struct {
	Generation int
	Attempt    int
}

// FirstIdentity is the first attempt of the first sandbox.
var FirstIdentity = ProvisioningIdentity{Generation: 1, Attempt: 1}

// NextAttempt is the next attempt of the same generation.
func (i ProvisioningIdentity) NextAttempt() ProvisioningIdentity {
	return ProvisioningIdentity{Generation: i.Generation, Attempt: i.Attempt + 1}
}

// NextGeneration is the first attempt of a replacement sandbox.
func (i ProvisioningIdentity) NextGeneration() ProvisioningIdentity {
	return ProvisioningIdentity{Generation: i.Generation + 1, Attempt: 1}
}

// Runtime is one session's sandbox (Python SandboxDriver): what every driver, built-in or custom, provides.
//
// Every method takes the session's context. A call that finds the sandbox gone returns an error for which
// [IsLost] is true; the session then provisions a replacement.
type Runtime interface {
	// Workspace is the directory commands run in, or "" before Start.
	Workspace() string
	// State is what a resumed session restores the sandbox from; it never holds a credential.
	State() map[string]json.RawMessage
	// Start creates the sandbox, or reattaches the one State names.
	Start(ctx context.Context, identity ProvisioningIdentity) error
	// Stop deletes the sandbox; a sandbox that was never started is left alone.
	Stop(ctx context.Context) error
	// Execute runs a command.
	Execute(ctx context.Context, request ExecuteRequest) (ExecuteResult, error)
	// ReadFile reads a file; a missing file returns an error for which errors.Is(err, ErrFileNotFound).
	ReadFile(ctx context.Context, request ReadFileRequest) (ReadFileResult, error)
	// WriteFiles writes the files of a source under root.
	WriteFiles(ctx context.Context, request WriteFilesRequest) (WriteFilesResult, error)
}

// NativeFileTools is a Runtime that runs the built-in file tools itself, on its own filesystem (Python
// bashkit_tools.dispatch): the tools call it instead of reading and writing through the runtime.
type NativeFileTools interface {
	Runtime
	// RunFileTool runs "read_file", "write_file" or "edit" and returns its JSON result, or a *ToolFailure.
	RunFileTool(ctx context.Context, operation string, arguments map[string]json.RawMessage) (json.RawMessage, error)
}

// ToolFailure is a file tool's failure, with the code the model reads.
type ToolFailure struct {
	Code    string
	Message string
}

func (e *ToolFailure) Error() string { return e.Message }

// FileHolder is a Runtime whose files live under a root it maps (Python resolve_files_root): nil when it holds none.
type FileHolder interface {
	Runtime
	ResolveFilesRoot(namespace string) (string, bool)
}

// BackgroundProcesses is a Runtime that keeps processes running between commands (Python SandboxPausing is not
// this: see [Pauser]).
type BackgroundProcesses interface {
	Runtime
	// SupportsBackgroundProcesses reports whether the model may keep commands running.
	SupportsBackgroundProcesses() bool
	// StartProcess starts a command in the background and returns its ID.
	StartProcess(ctx context.Context, command string, cwd string, env map[string]string) (string, error)
	// ProcessOutput returns what a process wrote since the last call, and whether it ended.
	ProcessOutput(ctx context.Context, id string, wait time.Duration) (ProcessStatus, error)
	// ProcessWait waits for a process to end, or for the timeout.
	ProcessWait(ctx context.Context, id string, wait time.Duration) (ProcessStatus, error)
	// StopProcess ends a process.
	StopProcess(ctx context.Context, id string) error
	// DisposeProcess forgets a process that ended.
	DisposeProcess(ctx context.Context, id string) error
}

// ProcessStatus is what a background process did.
type ProcessStatus struct {
	ID       string
	Stdout   string
	Stderr   string
	ExitCode *int
	Running  bool
}

// Pauser is a Runtime that can be paused on a checkpoint instead of deleted (Python SandboxPausing).
type Pauser interface {
	Runtime
	Pause(ctx context.Context) (checkpointID string, err error)
	Resume(ctx context.Context) error
}

// Checkpointer is a Runtime that takes disk checkpoints (Python SandboxCheckpointing).
type Checkpointer interface {
	Runtime
	// Checkpoint takes a checkpoint of the running sandbox.
	Checkpoint(ctx context.Context, idempotencyKey, sessionID string, changeGeneration int) (string, error)
	// StartFromCheckpoint creates the sandbox from a checkpoint.
	StartFromCheckpoint(ctx context.Context, identity ProvisioningIdentity, checkpointID string) error
}

// ErrFileNotFound is the error of a missing file (Python SandboxFileNotFoundError).
var ErrFileNotFound = errors.New("no such file in the sandbox")

// LostError says the provider confirmed the sandbox is gone (Python WorkflowSandboxLostError).
type LostError struct{ Message string }

func (e *LostError) Error() string { return e.Message }

// UnavailableError says no sandbox can run the call now (Python WorkflowSandboxUnavailableError): none is
// configured, or it is being replaced.
type UnavailableError struct{ Message string }

func (e *UnavailableError) Error() string { return e.Message }

// IsLost reports whether err says the sandbox is gone.
func IsLost(err error) bool {
	var lost *LostError
	return errors.As(err, &lost)
}

// IsUnavailable reports whether err says no sandbox can run the call.
func IsUnavailable(err error) bool {
	var unavailable *UnavailableError
	return errors.As(err, &unavailable)
}

// SetupScriptFailedError is a setup script that exited non-zero (Python SandboxSetupScriptFailedError).
type SetupScriptFailedError struct {
	Sandbox  string
	ExitCode int
	Output   string
}

// setupScriptOutputTail is the most of the output the message keeps.
const setupScriptOutputTail = 2048

// NewSetupScriptFailedError builds the error of a failed setup script.
func NewSetupScriptFailedError(sandbox string, exitCode int, output string) *SetupScriptFailedError {
	output = strings.TrimSpace(output)
	if output == "" {
		output = "<empty output>"
	}
	if len(output) > setupScriptOutputTail {
		output = "..." + output[len(output)-setupScriptOutputTail:]
	}
	return &SetupScriptFailedError{Sandbox: sandbox, ExitCode: exitCode, Output: output}
}

func (e *SetupScriptFailedError) Error() string {
	return fmt.Sprintf("%s setup script failed (exit code %d): %s", e.Sandbox, e.ExitCode, e.Output)
}

// IsSetupScriptFailure reports whether err is a failed setup script.
func IsSetupScriptFailure(err error) bool {
	var failed *SetupScriptFailedError
	return errors.As(err, &failed)
}

// ProvisioningError says the sandbox could not be created (Python SandboxProvisioningError).
type ProvisioningError struct {
	Message   string
	Stage     string
	Retryable bool
	// Replacing says a replacement sandbox is on its way.
	Replacing bool
}

func (e *ProvisioningError) Error() string { return e.Message }

// RefusedError is a sandbox start that failed for good (Python refusal.ApplicationError types): asking again
// gets the same answer.
type RefusedError struct {
	// Type is one of the refusal types below.
	Type    string
	Message string
}

func (e *RefusedError) Error() string { return e.Message }

// The refusal types (Python refusal.py).
const (
	RefusalAccessDenied     = "MistralSandboxAccessDeniedError"
	RefusalQuotaExceeded    = "MistralSandboxQuotaExceededError"
	RefusalDeploymentFailed = "KoyebSandboxDeploymentFailedError"
	RefusalCreateRefused    = "SandboxCreateRefusedError"
	RefusalBorrowRefused    = "SandboxBorrowRefused"
	RefusalBootstrapRefused = "SandboxBootstrapRefusedError"
)

// IsRefusal reports whether err is a refusal: the create failed for good.
func IsRefusal(err error) bool {
	var refused *RefusedError
	return errors.As(err, &refused)
}

// CreateFailureReason classifies a failed create (Python sandbox_create_failure_reason).
func CreateFailureReason(err error) string {
	var refused *RefusedError
	if !errors.As(err, &refused) {
		return "other"
	}
	switch refused.Type {
	case RefusalAccessDenied:
		return "access_denied"
	case RefusalQuotaExceeded:
		return "quota_exceeded"
	case RefusalDeploymentFailed:
		return "deployment_failed"
	case RefusalCreateRefused:
		return "refused"
	}
	return "other"
}
