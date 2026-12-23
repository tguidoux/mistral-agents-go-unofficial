package tests

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistralai-agents-go/internal/sandbox"
	"github.com/tguidoux/mistralai-agents-go/internal/sandbox/localhost"
)

func newSandbox(t *testing.T) *localhost.Sandbox {
	t.Helper()
	s := localhost.New(localhost.Definition{Workspace: t.TempDir(), DeleteOnCleanup: false, Shell: "bash"})
	s.Allow = func() bool { return true }
	require.NoError(t, s.Start(context.Background(), sandbox.FirstIdentity))
	return s
}

func TestHostSandboxRefusesWithoutAllow(t *testing.T) {
	t.Setenv(localhost.AllowEnv, "")
	s := localhost.New(localhost.Definition{Workspace: t.TempDir()})
	err := s.Start(context.Background(), sandbox.FirstIdentity)
	assert.ErrorContains(t, err, "ALLOW_DANGEROUS_LOCAL_HOST=1")
}

func TestHostSandboxExecutesAndTimesOut(t *testing.T) {
	s := newSandbox(t)
	result, err := s.Execute(context.Background(), sandbox.ExecuteRequest{Command: "echo hello; echo err >&2",
		TimeoutSeconds: 10})
	require.NoError(t, err)
	assert.Equal(t, 0, result.ExitCode)
	assert.Equal(t, "hello\n", result.Stdout)
	assert.Equal(t, "err\n", result.Stderr)

	result, err = s.Execute(context.Background(), sandbox.ExecuteRequest{Command: "exit 3", TimeoutSeconds: 10})
	require.NoError(t, err)
	assert.Equal(t, 3, result.ExitCode)

	result, err = s.Execute(context.Background(), sandbox.ExecuteRequest{Command: "sleep 5", TimeoutSeconds: 1})
	require.NoError(t, err)
	assert.Equal(t, 124, result.ExitCode)
	assert.Contains(t, result.Stderr, "timed out")
}

func TestHostSandboxFiles(t *testing.T) {
	s := newSandbox(t)
	workspace := s.Workspace()
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "a.txt"), []byte("A"), 0o644))
	result, err := s.ReadFile(context.Background(), sandbox.ReadFileRequest{Path: filepath.Join(workspace, "a.txt"), MaxBytes: 100})
	require.NoError(t, err)
	assert.Equal(t, "A", string(result.Content))
	_, err = s.ReadFile(context.Background(), sandbox.ReadFileRequest{Path: filepath.Join(workspace, "missing.txt"), MaxBytes: 100})
	assert.ErrorIs(t, err, sandbox.ErrFileNotFound)

	source, _ := sandbox.InlineFileSource("skill/SKILL.md", "# skill")
	written, err := s.WriteFiles(context.Background(), sandbox.WriteFilesRequest{Root: "/skills", Source: source})
	require.NoError(t, err)
	assert.NotEqual(t, "/skills", written.Root)
	result, err = s.ReadFile(context.Background(), sandbox.ReadFileRequest{Path: "/skills/skill/SKILL.md", MaxBytes: 100})
	require.NoError(t, err)
	assert.Equal(t, "# skill", string(result.Content))
}

func TestHostSandboxBackgroundProcesses(t *testing.T) {
	s := newSandbox(t)
	id, err := s.StartProcess(context.Background(), "echo out; echo err >&2; sleep 1", "", nil)
	require.NoError(t, err)
	status, err := s.ProcessWait(context.Background(), id, 10*time.Second)
	require.NoError(t, err)
	assert.False(t, status.Running)
	require.NotNil(t, status.ExitCode)
	assert.Equal(t, 0, *status.ExitCode)
	assert.Contains(t, status.Stdout, "out")
	require.NoError(t, s.DisposeProcess(context.Background(), id))
	_, err = s.ProcessOutput(context.Background(), id, 0)
	assert.Error(t, err)
}

func TestHostSandboxStop(t *testing.T) {
	folder := t.TempDir()
	s := localhost.New(localhost.Definition{Workspace: folder, DeleteOnCleanup: true, Shell: "bash"})
	s.Allow = func() bool { return true }
	require.NoError(t, s.Start(context.Background(), sandbox.FirstIdentity))
	require.NoError(t, s.Stop(context.Background()))
	_, err := os.Stat(folder)
	assert.True(t, errors.Is(err, os.ErrNotExist), "the workspace is deleted")
}
