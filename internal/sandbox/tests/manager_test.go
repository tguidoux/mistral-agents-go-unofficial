package tests

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox/localhost"
)

func newHost(t *testing.T) *sandbox.Manager {
	t.Helper()
	factory := func() sandbox.Runtime {
		s := localhost.New(localhost.Definition{Workspace: t.TempDir(), DeleteOnCleanup: false, Shell: "bash"})
		s.Allow = func() bool { return true }
		return s
	}
	return sandbox.NewManager(factory, nil)
}

func TestManagerProvisionsOnceAndRunsHooks(t *testing.T) {
	created, destroyed := 0, 0
	hook := sandbox.HookFuncs{
		Create: func(ctx context.Context, box *sandbox.HookSandbox) error {
			created++
			result, err := box.Execute(ctx, "echo hook", sandbox.ExecuteOptions{})
			require.NoError(t, err)
			assert.Equal(t, "hook\n", result.Stdout)
			return nil
		},
		Destroy: func(context.Context, *sandbox.HookSandbox) error { destroyed++; return nil },
	}
	factory := func() sandbox.Runtime {
		s := localhost.New(localhost.Definition{Workspace: t.TempDir(), DeleteOnCleanup: false, Shell: "bash"})
		s.Allow = func() bool { return true }
		return s
	}
	manager := sandbox.NewManager(factory, []sandbox.Hook{hook})
	runtime, err := manager.Runtime(context.Background())
	require.NoError(t, err)
	assert.Equal(t, 1, created)
	again, err := manager.Runtime(context.Background())
	require.NoError(t, err)
	assert.Same(t, runtime, again)
	assert.Equal(t, 1, created)
	require.NoError(t, manager.Stop(context.Background()))
	assert.Equal(t, 1, destroyed)
	_, err = manager.Runtime(context.Background())
	assert.True(t, sandbox.IsUnavailable(err))
}

func TestManagerHookFailureStopsSandbox(t *testing.T) {
	failing := sandbox.HookFuncs{Create: func(context.Context, *sandbox.HookSandbox) error {
		return errors.New("boom")
	}}
	factory := func() sandbox.Runtime {
		s := localhost.New(localhost.Definition{Workspace: t.TempDir(), DeleteOnCleanup: false, Shell: "bash"})
		s.Allow = func() bool { return true }
		return s
	}
	manager := sandbox.NewManager(factory, []sandbox.Hook{failing})
	_, err := manager.Runtime(context.Background())
	assert.ErrorContains(t, err, "sandbox hook on_create: boom")
}

func TestManagerTools(t *testing.T) {
	manager := newHost(t)
	tools := sandbox.NewTools(manager, sandbox.AccessFull, sandbox.BashTimeouts{}).WithProcesses()
	byName := map[string]sandbox.Tool{}
	for _, tool := range tools.Specs() {
		byName[tool.Name] = tool
	}
	require.Contains(t, byName, "bash")
	require.Contains(t, byName, "read_file")
	require.Contains(t, byName, "write_file")
	require.Contains(t, byName, "edit")
	require.Contains(t, byName, "process_start")

	workspace, err := manager.WorkspaceOf(context.Background())
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "note.txt"), []byte("hello world\nsecond line\n"), 0o644))

	outcome := byName["read_file"].Run(context.Background(), raw(`{"file_path":"note.txt"}`))
	assert.False(t, outcome.IsError, outcome.Content)
	assert.Contains(t, outcome.Content, "hello world")

	outcome = byName["edit"].Run(context.Background(), raw(`{"file_path":"note.txt","old_string":"second","new_string":"2nd"}`))
	assert.False(t, outcome.IsError, outcome.Content)
	data, _ := os.ReadFile(filepath.Join(workspace, "note.txt"))
	assert.Equal(t, "hello world\n2nd line\n", string(data))

	outcome = byName["write_file"].Run(context.Background(), raw(`{"file_path":"sub/new.txt","content":"N"}`))
	assert.False(t, outcome.IsError, outcome.Content)
	data, _ = os.ReadFile(filepath.Join(workspace, "sub", "new.txt"))
	assert.Equal(t, "N", string(data))

	outcome = byName["bash"].Run(context.Background(), raw(`{"command":"echo one; echo two >&2; exit 0"}`))
	assert.False(t, outcome.IsError)
	var result map[string]any
	require.NoError(t, json.Unmarshal(outcome.Structured, &result))
	assert.Equal(t, "one\n", result["stdout"])
	assert.Equal(t, "two\n", result["stderr"])

	outcome = byName["bash"].Run(context.Background(), raw(`{"command":"exit 9"}`))
	assert.True(t, outcome.IsError)
	assert.Equal(t, sandbox.CodeCommandFailed, outcome.Code)

	outcome = byName["read_file"].Run(context.Background(), raw(`{"file_path":"missing.txt"}`))
	assert.Equal(t, sandbox.CodeMissingFile, outcome.Code)

	outcome = byName["process_start"].Run(context.Background(), raw(`{"command":"echo bg"}`))
	require.False(t, outcome.IsError, outcome.Content)
	var started map[string]any
	require.NoError(t, json.Unmarshal(outcome.Structured, &started))
	id, _ := started["process_id"].(string)
	outcome = byName["process_wait"].Run(context.Background(), raw(`{"process_id":"`+id+`","timeout_ms":10000}`))
	require.False(t, outcome.IsError, outcome.Content)
	assert.Contains(t, outcome.Content, "bg")
}

func TestManagerToolsAccessLevels(t *testing.T) {
	manager := newHost(t)
	assert.Empty(t, sandbox.NewTools(manager, sandbox.AccessNone, sandbox.BashTimeouts{}).Specs())
	files := sandbox.NewTools(manager, sandbox.AccessFiles, sandbox.BashTimeouts{}).Specs()
	assert.Len(t, files, 3)
	full := sandbox.NewTools(manager, sandbox.AccessFull, sandbox.BashTimeouts{}).Specs()
	assert.Len(t, full, 4)
}

func TestMaterializerCaches(t *testing.T) {
	manager := newHost(t)
	materializer := sandbox.NewFileMaterializer(manager, nil)
	source, _ := sandbox.InlineFileSource("SKILL.md", "# skill")
	first := materializer.Materialize(context.Background(), source, "/skills", "cache-key")
	require.Equal(t, sandbox.MaterializationWritten, first.Status, first.Status)
	second := materializer.Materialize(context.Background(), source, "/skills", "cache-key")
	assert.Equal(t, sandbox.MaterializationCached, second.Status)
	assert.Equal(t, first.Result.Root, second.Result.Root)
	// A key cannot change its source.
	other, _ := sandbox.InlineFileSource("SKILL.md", "# other")
	third := materializer.Materialize(context.Background(), other, "/skills", "cache-key")
	assert.Equal(t, sandbox.MaterializationInvalid, third.Status)
}

func raw(s string) json.RawMessage { return json.RawMessage(s) }

func toolsByName(t *testing.T, manager *sandbox.Manager) map[string]sandbox.Tool {
	t.Helper()
	byName := map[string]sandbox.Tool{}
	for _, tool := range sandbox.NewTools(manager, sandbox.AccessFull, sandbox.BashTimeouts{}).Specs() {
		byName[tool.Name] = tool
	}
	return byName
}

func TestReadFileTruncatesOnACharacterBoundary(t *testing.T) {
	manager := newHost(t)
	workspace, err := manager.WorkspaceOf(context.Background())
	require.NoError(t, err)
	content := strings.Repeat("a", sandbox.MaxReadBytes-1) + "é"
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "big.txt"), []byte(content), 0o644))

	outcome := toolsByName(t, manager)["read_file"].Run(context.Background(), raw(`{"file_path":"big.txt"}`))
	require.False(t, outcome.IsError, outcome.Content)
	assert.True(t, utf8.ValidString(outcome.Content))
	assert.Len(t, outcome.Content, sandbox.MaxReadBytes-1)
	var structured struct {
		Content       string `json:"content"`
		FileSizeBytes int    `json:"file_size_bytes"`
		WasTruncated  bool   `json:"was_truncated"`
	}
	require.NoError(t, json.Unmarshal(outcome.Structured, &structured))
	assert.Equal(t, outcome.Content, structured.Content)
	assert.Equal(t, sandbox.MaxReadBytes+1, structured.FileSizeBytes)
	assert.True(t, structured.WasTruncated)
}

func TestFileToolsRefusePathsOutOfTheWorkspace(t *testing.T) {
	manager := newHost(t)
	workspace, err := manager.WorkspaceOf(context.Background())
	require.NoError(t, err)
	parent := filepath.Dir(workspace)
	tools := toolsByName(t, manager)
	for _, file := range []string{"../x", "a/../../x", "../" + filepath.Base(workspace) + "-evil/x"} {
		arguments, _ := json.Marshal(map[string]string{"file_path": file, "content": "pwned"})
		outcome := tools["write_file"].Run(context.Background(), arguments)
		assert.True(t, outcome.IsError, file)
		assert.Contains(t, outcome.Content, "escapes the workspace", file)

		arguments, _ = json.Marshal(map[string]string{"file_path": file, "old_string": "a", "new_string": "b"})
		outcome = tools["edit"].Run(context.Background(), arguments)
		assert.True(t, outcome.IsError, file)
		assert.Contains(t, outcome.Content, "escapes the workspace", file)
	}
	assert.NoFileExists(t, filepath.Join(parent, "x"))
	assert.NoDirExists(t, filepath.Join(parent, filepath.Base(workspace)+"-evil"))
}
