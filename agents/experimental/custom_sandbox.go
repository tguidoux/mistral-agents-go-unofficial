package experimental

import (
	"context"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
)

// CustomSandbox is a sandbox you implement, for a provider the SDK does not ship (Python
// mistralai.agents.experimental.CustomSandbox). Implement CustomSandboxProvider (Create and Execute), and
// optionally CustomSandboxDeleter, CustomSandboxFiles and CustomSandboxSessionHooks, then build it with
// NewCustomSandbox.
type CustomSandbox = agents.CustomSandbox

// CustomSandboxOptions are the arguments of NewCustomSandbox: the policy the provider enforces
// (SupportedNetwork, SupportedHeaderBindings, SupportedAccess) and the sandbox's own options.
type CustomSandboxOptions = agents.CustomSandboxOptions

// CustomSandboxProvider is what a CustomSandbox runs on: Create and Execute.
type CustomSandboxProvider = agents.CustomSandboxProvider

// CustomSandboxDeleter is a provider that needs cleaning up (Python CustomSandbox.delete).
type CustomSandboxDeleter = agents.CustomSandboxDeleter

// CustomSandboxFiles is a provider that receives files from the SDK (Python CustomSandbox.read_file and
// write_files).
type CustomSandboxFiles = agents.CustomSandboxFiles

// CustomSandboxSessionHooks is a provider told when a Session starts and ends (Python
// CustomSandbox.on_session_start and on_session_end).
type CustomSandboxSessionHooks = agents.CustomSandboxSessionHooks

// CustomSandboxExecuteRequest is one command (Python CustomSandboxExecuteRequest).
type CustomSandboxExecuteRequest = agents.CustomSandboxExecuteRequest

// CustomSandboxExecuteResult is the outcome of a command (Python CustomSandboxExecuteResult).
type CustomSandboxExecuteResult = agents.CustomSandboxExecuteResult

// CustomSandboxReadFileRequest reads a file (Python CustomSandboxReadFileRequest).
type CustomSandboxReadFileRequest = agents.CustomSandboxReadFileRequest

// CustomSandboxReadFileResult is a file's content (Python CustomSandboxReadFileResult).
type CustomSandboxReadFileResult = agents.CustomSandboxReadFileResult

// CustomSandboxWriteFilesRequest writes the files of a source under a root (Python
// CustomSandboxWriteFilesRequest).
type CustomSandboxWriteFilesRequest = agents.CustomSandboxWriteFilesRequest

// CustomSandboxWriteFilesResult is where the files were written (Python CustomSandboxWriteFilesResult).
type CustomSandboxWriteFilesResult = agents.CustomSandboxWriteFilesResult

// FileSource names a resolver and the references it resolves (Python FileSource).
type FileSource = agents.FileSource

// ResolvedFile is one file of a resolved source.
type ResolvedFile = agents.ResolvedFile

// ResolvedFiles is what ResolveFileSource returns.
type ResolvedFiles = agents.ResolvedFiles

// ErrSandboxFileNotFound is the error CustomSandboxFiles.ReadFile wraps for a missing file.
var ErrSandboxFileNotFound = agents.ErrSandboxFileNotFound

// NewCustomSandbox returns a CustomSandbox whose Sessions each run on a provider newProvider returns.
func NewCustomSandbox(newProvider func() (CustomSandboxProvider, error), options CustomSandboxOptions) (
	*CustomSandbox, error) {
	return agents.NewCustomSandbox(newProvider, options)
}

// NewCustomSandboxReadFileResult returns the result of a read of content.
func NewCustomSandboxReadFileResult(content []byte) CustomSandboxReadFileResult {
	return agents.NewCustomSandboxReadFileResult(content)
}

// ResolveFileSource resolves the references of a write request into its files (Python
// mistralai.agents.experimental.resolve_file_source).
func ResolveFileSource(ctx context.Context, source FileSource) (ResolvedFiles, error) {
	return agents.ResolveFileSource(ctx, source)
}

// SandboxExists reports whether the session has a sandbox now, from the ctx a tool or a hook got (Python
// mistralai.agents.experimental.sandbox_exists).
func SandboxExists(ctx any) (bool, error) {
	return agents.SandboxExists(ctx)
}
