package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"unicode/utf8"
)

// The built-in file and shell tools of a sandbox (Python harness runtime/tools/sandbox.py: file_system.*). They run
// on any [Runtime]: the host, a container, a virtual bash or a managed sandbox.

// BashTimeouts are the limits of the bash tool (Python DeclaredBashMaxTimeout).
type BashTimeouts struct {
	// DefaultSeconds bounds a call that sets no timeout; 0 for 120.
	DefaultSeconds int
	// MaxSeconds caps a call's timeout; 0 for 300.
	MaxSeconds int
}

// UnsetBashSeconds is the timeout of a bash call that sets none (Python UNSET_BASH_TIMEOUT_SECONDS).
const UnsetBashSeconds = 300

func (t BashTimeouts) bounds() (int, int) {
	def, max := t.DefaultSeconds, t.MaxSeconds
	if def <= 0 {
		def = 120
	}
	if max <= 0 {
		max = 300
	}
	return def, max
}

// Tool is one built-in sandbox tool the model can call.
type Tool struct {
	// ID is the tool's stable ID, "file_system.<name>".
	ID string
	// Name is the name the model calls.
	Name        string
	Description string
	// ReadOnly marks the tools that change nothing.
	ReadOnly    bool
	InputSchema json.RawMessage
	Run         func(ctx context.Context, arguments json.RawMessage) Outcome
}

// Outcome is a tool call's result.
type Outcome struct {
	// Content is the text the model reads.
	Content string
	// Structured is the JSON result, when there is one.
	Structured json.RawMessage
	// Code is the failure's code, or "" on success.
	Code    string
	IsError bool
}

// The failure codes of the sandbox tools.
const (
	CodeToolFailed      = "tool_failed"
	CodeCommandFailed   = "command_failed"
	CodeToolTimeout     = "tool_timeout"
	CodeMissingFile     = "missing_file"
	CodeSandboxLost     = "sandbox_lost"
	CodeFileTooLarge    = "file_too_large"
	CodeInvalidToolCall = "invalid_tool_call"
)

// MaxReadBytes is the most read_file returns (Python _MAX_FILE_BYTES).
const MaxReadBytes = 64000

// MaxSourceBytes is the largest file read_file serves whole.
const MaxSourceBytes = 10_000_000

// ToolAccess is the level of sandbox tools the model gets: none, files or full.
type ToolAccess string

// The access levels.
const (
	AccessNone  ToolAccess = "none"
	AccessFiles ToolAccess = "files"
	AccessFull  ToolAccess = "full"
)

// Tools builds the file and shell tools that run on sandbox. access selects which: none gives no tool, files the
// file tools, full adds bash and the process tools.
type Tools struct {
	sandbox   Commands
	access    ToolAccess
	timeouts  BashTimeouts
	processes bool
}

// Commands is what the tools need from a sandbox: its commands and files. A [Manager] and a [Runtime] both are
// Commands; the Manager provisions the sandbox on the first call.
type Commands interface {
	Execute(ctx context.Context, request ExecuteRequest) (ExecuteResult, error)
	ReadFile(ctx context.Context, request ReadFileRequest) (ReadFileResult, error)
	WriteFiles(ctx context.Context, request WriteFilesRequest) (WriteFilesResult, error)
	// WorkspaceOf returns the sandbox's workspace, provisioning it when needed.
	WorkspaceOf(ctx context.Context) (string, error)
}

// NewTools returns the tools of access level that run on sandbox.
func NewTools(sandbox Commands, access ToolAccess, timeouts BashTimeouts) *Tools {
	return &Tools{sandbox: sandbox, access: access, timeouts: timeouts}
}

// WithProcesses offers the background process tools too.
func (t *Tools) WithProcesses() *Tools {
	t.processes = true
	return t
}

func objectSchema(properties string, required ...string) json.RawMessage {
	req, _ := json.Marshal(required)
	return json.RawMessage(`{"type":"object","properties":{` + properties + `},"required":` + string(req) + `}`)
}

// Specs returns the tools the model can call.
func (t *Tools) Specs() []Tool {
	if t.access == AccessNone {
		return nil
	}
	readOnly := true
	tools := []Tool{
		{ID: "file_system.read_file", Name: "read_file", ReadOnly: readOnly,
			Description: "Read a text file of the workspace. `offset` and `limit` select lines.",
			InputSchema: objectSchema(`"file_path":{"type":"string"},"offset":{"type":"integer","minimum":0},`+
				`"limit":{"type":"integer","minimum":1}`, "file_path"),
			Run: t.readFile},
		{ID: "file_system.write_file", Name: "write_file",
			Description: "Write content to a file of the workspace, creating it and its directories.",
			InputSchema: objectSchema(`"file_path":{"type":"string"},"content":{"type":"string"}`, "file_path", "content"),
			Run:         t.writeFile},
		{ID: "file_system.edit", Name: "edit",
			Description: "Exact string replacement in a file.\nRead the current file first. `old_string` must match " +
				"exactly, including whitespace and indentation. With `replace_all=false` (the default), `old_string` " +
				"must occur exactly once; set `replace_all=true` only to replace every occurrence. If an edit fails, " +
				"re-read the file before retrying.",
			InputSchema: objectSchema(`"file_path":{"type":"string"},"old_string":{"type":"string"},`+
				`"new_string":{"type":"string"},"replace_all":{"type":"boolean"}`, "file_path", "old_string", "new_string"),
			Run: t.edit},
	}
	if t.access == AccessFull {
		tools = append(tools, Tool{ID: "file_system.bash", Name: "bash",
			Description: "Run a shell command and capture stdout, stderr, and its return code.\nThe call blocks " +
				"until the command exits, and a command still running after `timeout_seconds` is stopped.",
			InputSchema: objectSchema(fmt.Sprintf(`"command":{"type":"string"},"timeout_seconds":{"type":"integer",`+
				`"minimum":1,"maximum":%d}`, t.maxSeconds()), "command"),
			Run: t.bash})
	}
	if t.processes && t.access == AccessFull {
		tools = append(tools, processTools(t)...)
	}
	return tools
}

func (t *Tools) maxSeconds() int {
	_, max := t.timeouts.bounds()
	return max
}

func (t *Tools) defaultSeconds() int {
	def, _ := t.timeouts.bounds()
	return max(def, 1)
}

func decode[T any](arguments json.RawMessage) (T, *Outcome) {
	var input T
	if err := json.Unmarshal(arguments, &input); err != nil {
		outcome := failure(CodeInvalidToolCall, err.Error())
		return input, &outcome
	}
	return input, nil
}

func failure(code, message string) Outcome {
	return Outcome{Content: message, Code: code, IsError: true}
}

func success(content string, structured any) Outcome {
	encoded, _ := json.Marshal(structured)
	return Outcome{Content: content, Structured: encoded}
}

// toolFailure turns a sandbox error into the tool failure the model reads.
func toolFailure(err error) *Outcome {
	switch {
	case IsLost(err):
		outcome := failure(CodeSandboxLost, err.Error())
		return &outcome
	case IsUnavailable(err):
		outcome := failure(CodeToolFailed, err.Error())
		return &outcome
	}
	return nil
}

// native returns the sandbox's own file tools, when it runs them.
func (t *Tools) native(ctx context.Context) (NativeFileTools, bool) {
	holder, ok := t.sandbox.(interface {
		Native(context.Context) NativeFileTools
	})
	if !ok {
		return nil, false
	}
	native := holder.Native(ctx)
	return native, native != nil
}

// runNative runs a file tool on the sandbox's own filesystem. The arguments are the model's, with the tool's
// "file_path" renamed to the "path" the native tools take.
func (t *Tools) runNative(ctx context.Context, native NativeFileTools, operation string, arguments json.RawMessage) Outcome {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(arguments, &fields); err != nil {
		return failure(CodeInvalidToolCall, err.Error())
	}
	if path, ok := fields["file_path"]; ok {
		delete(fields, "file_path")
		fields["path"] = path
	}
	result, err := native.RunFileTool(ctx, operation, fields)
	if err != nil {
		var failed *ToolFailure
		if errors.As(err, &failed) {
			return failure(failed.Code, failed.Message)
		}
		if outcome := t.sandboxError(err); outcome != nil {
			return *outcome
		}
		return failure(CodeToolFailed, err.Error())
	}
	return Outcome{Content: string(result), Structured: result}
}

// sandboxError turns a sandbox error into the failure the model reads: lost, unavailable, or failed.
func (t *Tools) sandboxError(err error) *Outcome {
	if IsLost(err) || IsUnavailable(err) {
		return toolFailure(err)
	}
	outcome := failure(CodeToolFailed, err.Error())
	return &outcome
}

func (t *Tools) readFile(ctx context.Context, arguments json.RawMessage) Outcome {
	if native, ok := t.native(ctx); ok {
		return t.runNative(ctx, native, "read_file", arguments)
	}
	input, failed := decode[struct {
		FilePath string `json:"file_path"`
		Offset   int    `json:"offset"`
		Limit    int    `json:"limit"`
	}](arguments)
	if failed != nil {
		return *failed
	}
	workspace, err := t.sandbox.WorkspaceOf(ctx)
	if err != nil {
		return *t.sandboxError(err)
	}
	file := input.FilePath
	if !strings.HasPrefix(file, "/") {
		file = workspace + "/" + file
	}
	file = path.Clean(file)
	result, err := t.sandbox.ReadFile(ctx, ReadFileRequest{Path: file, MaxBytes: MaxSourceBytes})
	if err != nil {
		if errors.Is(err, ErrFileNotFound) {
			return failure(CodeMissingFile, fmt.Sprintf("No file at %s in the sandbox.", file))
		}
		if outcome := t.sandboxError(err); outcome != nil {
			return *outcome
		}
		return failure(CodeToolFailed, err.Error())
	}
	data := result.Content
	if isBinary(data[:min(len(data), 4096)]) {
		return failure(CodeToolFailed, fmt.Sprintf("File is binary: %s", file))
	}
	lines := strings.SplitAfter(string(data), "\n")
	if input.Offset > 0 {
		lines = lines[min(input.Offset, len(lines)):]
	}
	wasTruncated := false
	if input.Limit > 0 && input.Limit < len(lines) {
		lines = lines[:input.Limit]
		wasTruncated = true
	}
	content := strings.Join(lines, "")
	if len(content) > MaxReadBytes {
		content = truncateUTF8(content, MaxReadBytes)
		wasTruncated = true
	}
	return Outcome{Content: content, Structured: rawJSON(map[string]any{"path": file, "content": content,
		"file_size_bytes": len(data), "offset": input.Offset, "lines_read": len(lines), "was_truncated": wasTruncated})}
}

func (t *Tools) writeFile(ctx context.Context, arguments json.RawMessage) Outcome {
	if native, ok := t.native(ctx); ok {
		return t.runNative(ctx, native, "write_file", arguments)
	}
	input, failed := decode[struct {
		FilePath string `json:"file_path"`
		Content  string `json:"content"`
	}](arguments)
	if failed != nil {
		return *failed
	}
	if len(input.Content) > MaxReadBytes {
		return failure(CodeFileTooLarge, fmt.Sprintf("Content exceeds the %d bytes limit", MaxReadBytes))
	}
	workspace, err := t.sandbox.WorkspaceOf(ctx)
	if err != nil {
		return *t.sandboxError(err)
	}
	file := path.Clean(workspace + "/" + input.FilePath)
	if !strings.HasPrefix(file, workspace+"/") && file != workspace {
		return failure(CodeToolFailed, fmt.Sprintf("Path %q escapes the workspace", input.FilePath))
	}
	existed, err := t.exists(ctx, file)
	if err != nil {
		if outcome := t.sandboxError(err); outcome != nil {
			return *outcome
		}
		return failure(CodeToolFailed, err.Error())
	}
	source, err := InlineFileSource(strings.TrimPrefix(file, workspace+"/"), input.Content)
	if err != nil {
		return failure(CodeToolFailed, err.Error())
	}
	if _, err := t.sandbox.WriteFiles(ctx, WriteFilesRequest{Root: workspace, Source: source}); err != nil {
		if outcome := t.sandboxError(err); outcome != nil {
			return *outcome
		}
		return failure(CodeToolFailed, err.Error())
	}
	return success(fmt.Sprintf("Wrote %d bytes to %s", len(input.Content), input.FilePath),
		map[string]any{"path": file, "bytes_written": len(input.Content), "file_existed": existed})
}

func (t *Tools) exists(ctx context.Context, file string) (bool, error) {
	_, err := t.sandbox.ReadFile(ctx, ReadFileRequest{Path: file, MaxBytes: 1})
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, ErrFileNotFound):
		return false, nil
	}
	return false, err
}

func (t *Tools) edit(ctx context.Context, arguments json.RawMessage) Outcome {
	if native, ok := t.native(ctx); ok {
		return t.runNative(ctx, native, "edit", arguments)
	}
	input, failed := decode[struct {
		FilePath   string `json:"file_path"`
		OldString  string `json:"old_string"`
		NewString  string `json:"new_string"`
		ReplaceAll bool   `json:"replace_all"`
	}](arguments)
	if failed != nil {
		return *failed
	}
	workspace, err := t.sandbox.WorkspaceOf(ctx)
	if err != nil {
		return *t.sandboxError(err)
	}
	file := path.Clean(workspace + "/" + input.FilePath)
	if !strings.HasPrefix(file, workspace+"/") && file != workspace {
		return failure(CodeToolFailed, fmt.Sprintf("Path %q escapes the workspace", input.FilePath))
	}
	result, err := t.sandbox.ReadFile(ctx, ReadFileRequest{Path: file, MaxBytes: MaxSourceBytes})
	if err != nil {
		if errors.Is(err, ErrFileNotFound) {
			return failure(CodeMissingFile, fmt.Sprintf("No file at %s in the sandbox.", file))
		}
		if outcome := t.sandboxError(err); outcome != nil {
			return *outcome
		}
		return failure(CodeToolFailed, err.Error())
	}
	text := string(result.Content)
	count := strings.Count(text, input.OldString)
	switch {
	case input.OldString == "" || count == 0:
		return failure(CodeToolFailed, "old_string was not found in the file")
	case count > 1 && !input.ReplaceAll:
		return failure(CodeToolFailed, fmt.Sprintf("old_string occurs %d times; make it unique or set replace_all=true",
			count))
	}
	if input.ReplaceAll {
		text = strings.ReplaceAll(text, input.OldString, input.NewString)
	} else {
		text = strings.Replace(text, input.OldString, input.NewString, 1)
	}
	source, err := InlineFileSource(strings.TrimPrefix(file, workspace+"/"), text)
	if err != nil {
		return failure(CodeToolFailed, err.Error())
	}
	if _, err := t.sandbox.WriteFiles(ctx, WriteFilesRequest{Root: workspace, Source: source}); err != nil {
		if outcome := t.sandboxError(err); outcome != nil {
			return *outcome
		}
		return failure(CodeToolFailed, err.Error())
	}
	replaced := 1
	if input.ReplaceAll {
		replaced = count
	}
	return success(fmt.Sprintf("Replaced %d occurrence(s) in %s", replaced, input.FilePath),
		map[string]any{"path": file, "replaced": replaced})
}

func (t *Tools) bash(ctx context.Context, arguments json.RawMessage) Outcome {
	input, failed := decode[struct {
		Command        string `json:"command"`
		TimeoutSeconds *int   `json:"timeout_seconds"`
	}](arguments)
	if failed != nil {
		return *failed
	}
	seconds := t.defaultSeconds()
	if input.TimeoutSeconds != nil {
		seconds = *input.TimeoutSeconds
	}
	seconds = min(max(seconds, 1), t.maxSeconds())
	workspace, err := t.sandbox.WorkspaceOf(ctx)
	if err != nil {
		return *t.sandboxError(err)
	}
	result, err := t.sandbox.Execute(ctx, ExecuteRequest{Command: input.Command, OperationName: "bash", Cwd: workspace,
		TimeoutSeconds: seconds})
	if err != nil {
		if outcome := t.sandboxError(err); outcome != nil {
			return *outcome
		}
		return failure(CodeToolFailed, err.Error())
	}
	output := map[string]any{"command": input.Command, "stdout": result.Stdout, "stderr": result.Stderr,
		"returncode": result.ExitCode, "was_truncated": result.StdoutTruncated || result.StderrTruncated}
	encoded, _ := json.Marshal(output)
	outcome := Outcome{Content: string(encoded), Structured: encoded, IsError: result.ExitCode != 0}
	if result.ExitCode == 124 {
		outcome.Code = CodeToolTimeout
	} else if result.ExitCode != 0 {
		outcome.Code = CodeCommandFailed
	}
	return outcome
}

func isBinary(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return true
	}
	return false
}

func truncateUTF8(value string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(value) <= maxBytes {
		return value
	}
	// Drop the character the cut falls in, like Python's decode("utf-8", errors="ignore").
	for maxBytes > 0 && !utf8.RuneStart(value[maxBytes]) {
		maxBytes--
	}
	return value[:maxBytes]
}
