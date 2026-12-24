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
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox/localhost"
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

func TestHostSandboxFilesStayInTheWorkspace(t *testing.T) {
	s := newSandbox(t)
	workspace := s.Workspace()
	outside := t.TempDir()
	secret := filepath.Join(outside, "secret.txt")
	require.NoError(t, os.WriteFile(secret, []byte("host secret"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(workspace, "inside.txt"), []byte("inside"), 0o644))
	require.NoError(t, os.Symlink(secret, filepath.Join(workspace, "absolute")))
	relative, err := filepath.Rel(workspace, secret)
	require.NoError(t, err)
	require.NoError(t, os.Symlink(relative, filepath.Join(workspace, "relative")))
	require.NoError(t, os.Symlink(outside, filepath.Join(workspace, "outdir")))
	require.NoError(t, os.Symlink("inside.txt", filepath.Join(workspace, "local")))

	result, err := s.ReadFile(context.Background(), sandbox.ReadFileRequest{Path: workspace + "/local", MaxBytes: 100})
	require.NoError(t, err)
	assert.Equal(t, "inside", string(result.Content))
	for _, name := range []string{"absolute", "relative", "outdir/secret.txt", "../" + filepath.Base(outside) + "/secret.txt"} {
		result, err := s.ReadFile(context.Background(), sandbox.ReadFileRequest{Path: workspace + "/" + name, MaxBytes: 100})
		assert.Error(t, err, name)
		assert.NotContains(t, string(result.Content), "host secret", name)
	}

	for _, name := range []string{"absolute", "outdir/new.txt"} {
		source, err := sandbox.InlineFileSource(name, "overwritten")
		require.NoError(t, err)
		_, err = s.WriteFiles(context.Background(), sandbox.WriteFilesRequest{Root: workspace, Source: source})
		_ = err
	}
	content, err := os.ReadFile(secret)
	require.NoError(t, err)
	assert.Equal(t, "host secret", string(content))
	assert.NoFileExists(t, filepath.Join(outside, "new.txt"))
}

func TestHostSandboxProcessWaitHonoursItsTimeout(t *testing.T) {
	s := newSandbox(t)
	id, err := s.StartProcess(context.Background(), "echo started; sleep 30", "", nil)
	require.NoError(t, err)
	t.Cleanup(func() { _ = s.DisposeProcess(context.Background(), id) })

	begin := time.Now()
	status, err := s.ProcessWait(context.Background(), id, 200*time.Millisecond)
	require.NoError(t, err)
	assert.Less(t, time.Since(begin), 5*time.Second)
	assert.True(t, status.Running)
	assert.Nil(t, status.ExitCode)

	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	begin = time.Now()
	_, err = s.ProcessWait(ctx, id, 0)
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Less(t, time.Since(begin), 5*time.Second)
}
