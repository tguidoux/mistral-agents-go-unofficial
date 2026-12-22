package agents

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/tguidoux/mistralai-agents-go/internal/harness"
)

// The built-in file and shell tools of a sandbox (Python harness file_system.* tools). The Go runtime runs them for
// DangerousLocalSandbox only, on the host: the other sandboxes need a remote or container backend that a later
// phase adds, so an agent that declares one gets no file or shell tool locally.

// The bash timeouts the Agent docstring gives: 120 seconds when the call gives none, at most 300.
const (
	defaultBashSeconds = 120
	maxBashSeconds     = 300
	maxReadBytes       = 256 * 1024
)

const (
	bashDescription = "Run a shell command and capture stdout, stderr, and its return code.\nThe call blocks until " +
		"the command exits, and a command still running after `timeout_seconds` is stopped."
	readDescription  = "Read a text file of the workspace. `offset` and `limit` select lines."
	writeDescription = "Write content to a file of the workspace, creating it and its directories."
	editDescription  = "Exact string replacement in a file.\nRead the current file first. `old_string` must match " +
		"exactly, including whitespace and indentation. With `replace_all=false` (the default), `old_string` must " +
		"occur exactly once; set `replace_all=true` only to replace every occurrence. If an edit fails, re-read the " +
		"file before retrying."
)

// assembleSandboxTools builds the file and shell tools the sandbox's access level gives: none for "none", the file
// tools for "files", and bash too for "full".
func assembleSandboxTools(sandbox Sandbox, timeout *BashTimeout) ([]*harness.ToolSpec, error) {
	local, ok := sandbox.(*DangerousLocalSandbox)
	if !ok || local == nil {
		return nil, nil
	}
	access := local.Access()
	if access == "" {
		access = SandboxAccessFull
	}
	if access == SandboxAccessNone {
		return nil, nil
	}
	workspace := local.Workspace
	if workspace == "" {
		dir, err := os.MkdirTemp("", "agents-workspace-")
		if err != nil {
			return nil, NewSdkError("DangerousLocalSandbox cannot create its workspace: " + err.Error())
		}
		workspace = dir
	}
	box := &localBox{workspace: workspace, shell: string(local.Shell), defaultSeconds: defaultBashSeconds,
		maxSeconds: maxBashSeconds}
	if box.shell == "" {
		box.shell = string(ShellBash)
	}
	if local.DefaultExecTimeoutSeconds != nil {
		box.defaultSeconds = int64(*local.DefaultExecTimeoutSeconds)
	}
	if timeout != nil {
		box.defaultSeconds, box.maxSeconds = timeout.DefaultSeconds, timeout.MaxSeconds
	}
	object := func(properties string, required ...string) json.RawMessage {
		req, _ := json.Marshal(required)
		return json.RawMessage(`{"type":"object","properties":{` + properties + `},"required":` + string(req) + `}`)
	}
	readOnly, _ := json.Marshal(ToolAnnotations{ReadOnlyHint: true})
	destructive, _ := json.Marshal(DefaultToolAnnotations())
	tools := []*harness.ToolSpec{
		{ID: "file_system.read_file", ModelName: "read_file", Kind: string(ApprovalToolBuiltin),
			Description: readDescription, Annotations: readOnly,
			InputSchema: object(`"file_path":{"type":"string"},"offset":{"type":"integer","minimum":0},`+
				`"limit":{"type":"integer","minimum":1}`, "file_path"), Run: box.readFile},
		{ID: "file_system.write_file", ModelName: "write_file", Kind: string(ApprovalToolBuiltin),
			Description: writeDescription, Annotations: destructive,
			InputSchema: object(`"file_path":{"type":"string"},"content":{"type":"string"}`, "file_path", "content"),
			Run:         box.writeFile},
		{ID: "file_system.edit", ModelName: "edit", Kind: string(ApprovalToolBuiltin), Description: editDescription,
			Annotations: destructive,
			InputSchema: object(`"file_path":{"type":"string"},"old_string":{"type":"string"},`+
				`"new_string":{"type":"string"},"replace_all":{"type":"boolean"}`, "file_path", "old_string", "new_string"),
			Run: box.edit},
	}
	if access == SandboxAccessFull {
		tools = append(tools, &harness.ToolSpec{ID: "file_system.bash", ModelName: "bash",
			Kind: string(ApprovalToolBuiltin), Description: bashDescription, Annotations: destructive,
			InputSchema: object(fmt.Sprintf(`"command":{"type":"string"},"timeout_seconds":{"type":"integer",`+
				`"minimum":1,"maximum":%d}`, box.maxSeconds), "command"), Run: box.bash})
	}
	return tools, nil
}

// filterSandboxTools keeps the tools a subagent's access level gives.
func filterSandboxTools(tools []*harness.ToolSpec, access SandboxAccess) []*harness.ToolSpec {
	var kept []*harness.ToolSpec
	for _, tool := range tools {
		switch {
		case access == SandboxAccessNone:
		case access == SandboxAccessFiles && tool.ID == "file_system.bash":
		default:
			kept = append(kept, tool)
		}
	}
	return kept
}

type localBox struct {
	workspace      string
	shell          string
	defaultSeconds int64
	maxSeconds     int64
}

func (b *localBox) resolve(path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(b.workspace, path)
}

func decodeInput[T any](arguments json.RawMessage) (T, *harness.ToolOutcome) {
	var input T
	if err := json.Unmarshal(arguments, &input); err != nil {
		outcome := harness.ErrorOutcome(harness.CodeInvalidToolCall, err.Error())
		return input, &outcome
	}
	return input, nil
}

func (b *localBox) readFile(_ context.Context, call harness.ToolInvocation) harness.ToolOutcome {
	input, failed := decodeInput[struct {
		FilePath string `json:"file_path"`
		Offset   int    `json:"offset"`
		Limit    int    `json:"limit"`
	}](call.Arguments)
	if failed != nil {
		return *failed
	}
	data, err := os.ReadFile(b.resolve(input.FilePath))
	if err != nil {
		return harness.ErrorOutcome(harness.CodeToolFailed, err.Error())
	}
	if len(data) > maxReadBytes {
		data = data[:maxReadBytes]
	}
	lines := strings.SplitAfter(string(data), "\n")
	if input.Offset > 0 {
		lines = lines[min(input.Offset, len(lines)):]
	}
	if input.Limit > 0 && input.Limit < len(lines) {
		lines = lines[:input.Limit]
	}
	return harness.ToolOutcome{Content: harness.TextContent(strings.Join(lines, ""))}
}

func (b *localBox) writeFile(_ context.Context, call harness.ToolInvocation) harness.ToolOutcome {
	input, failed := decodeInput[struct {
		FilePath string `json:"file_path"`
		Content  string `json:"content"`
	}](call.Arguments)
	if failed != nil {
		return *failed
	}
	path := b.resolve(input.FilePath)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return harness.ErrorOutcome(harness.CodeToolFailed, err.Error())
	}
	if err := os.WriteFile(path, []byte(input.Content), 0o644); err != nil {
		return harness.ErrorOutcome(harness.CodeToolFailed, err.Error())
	}
	return harness.ToolOutcome{Content: harness.TextContent(fmt.Sprintf("Wrote %d bytes to %s", len(input.Content),
		input.FilePath))}
}

func (b *localBox) edit(_ context.Context, call harness.ToolInvocation) harness.ToolOutcome {
	input, failed := decodeInput[struct {
		FilePath   string `json:"file_path"`
		OldString  string `json:"old_string"`
		NewString  string `json:"new_string"`
		ReplaceAll bool   `json:"replace_all"`
	}](call.Arguments)
	if failed != nil {
		return *failed
	}
	path := b.resolve(input.FilePath)
	data, err := os.ReadFile(path)
	if err != nil {
		return harness.ErrorOutcome(harness.CodeToolFailed, err.Error())
	}
	text := string(data)
	count := strings.Count(text, input.OldString)
	switch {
	case input.OldString == "" || count == 0:
		return harness.ErrorOutcome(harness.CodeToolFailed, "old_string was not found in the file")
	case count > 1 && !input.ReplaceAll:
		return harness.ErrorOutcome(harness.CodeToolFailed, fmt.Sprintf("old_string occurs %d times; make it "+
			"unique or set replace_all=true", count))
	}
	if input.ReplaceAll {
		text = strings.ReplaceAll(text, input.OldString, input.NewString)
	} else {
		text = strings.Replace(text, input.OldString, input.NewString, 1)
	}
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		return harness.ErrorOutcome(harness.CodeToolFailed, err.Error())
	}
	replaced := 1
	if input.ReplaceAll {
		replaced = count
	}
	return harness.ToolOutcome{Content: harness.TextContent(fmt.Sprintf("Replaced %d occurrence(s) in %s", replaced,
		input.FilePath))}
}

// bash runs a command in the workspace, stopped after its timeout: the call's timeout_seconds, else the default,
// capped at the maximum.
func (b *localBox) bash(ctx context.Context, call harness.ToolInvocation) harness.ToolOutcome {
	input, failed := decodeInput[struct {
		Command        string `json:"command"`
		TimeoutSeconds *int64 `json:"timeout_seconds"`
	}](call.Arguments)
	if failed != nil {
		return *failed
	}
	seconds := b.defaultSeconds
	if input.TimeoutSeconds != nil {
		seconds = *input.TimeoutSeconds
	}
	seconds = min(max(seconds, 1), b.maxSeconds)
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(seconds)*time.Second)
	defer cancel()
	command := exec.CommandContext(runCtx, b.shell, "-c", input.Command)
	command.Dir = b.workspace
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	err := command.Run()
	code := 0
	var exitErr *exec.ExitError
	switch {
	case errors.Is(runCtx.Err(), context.DeadlineExceeded):
		code = -1
		stderr.WriteString(fmt.Sprintf("\nThe command was stopped after %d seconds.", seconds))
	case errors.As(err, &exitErr):
		code = exitErr.ExitCode()
	case err != nil:
		return harness.ErrorOutcome(harness.CodeToolFailed, err.Error())
	}
	result := map[string]any{"stdout": stdout.String(), "stderr": stderr.String(), "return_code": code}
	structured, _ := json.Marshal(result)
	return harness.ToolOutcome{Content: harness.TextContent(string(structured)), StructuredContent: structured,
		IsError: code != 0}
}
