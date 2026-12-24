package tests

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox"
)

func TestPaths(t *testing.T) {
	normalized, err := sandbox.NormalizedRelativePath("a/./b/")
	require.NoError(t, err)
	assert.Equal(t, "a/b", normalized)
	_, err = sandbox.NormalizedRelativePath("../escape")
	assert.ErrorContains(t, err, "must stay under the root")
	_, err = sandbox.NormalizedRelativePath("/absolute")
	assert.ErrorContains(t, err, "must be relative to the root")

	root, err := sandbox.NormalizedRoot("/tmp/agent-files//skills/")
	require.NoError(t, err)
	assert.Equal(t, "/tmp/agent-files/skills", root)
	_, err = sandbox.NormalizedRoot("relative")
	assert.ErrorContains(t, err, "must be an absolute path")
	_, err = sandbox.NormalizedRoot("/")
	assert.ErrorContains(t, err, "must not be '/'")

	assert.True(t, sandbox.PathsOverlap("/a/b", "/a"))
	assert.True(t, sandbox.PathsOverlap("/a", "/a/b"))
	assert.False(t, sandbox.PathsOverlap("/a/b", "/a/c"))
	assert.Equal(t, "/tmp/vibe-harness-files/skills", sandbox.PreviousFilesFolder("/tmp/vibe-harness-files/skills/x"))
	assert.Equal(t, "", sandbox.PreviousFilesFolder("/tmp/agent-files/skills"))
}

func TestShellQuote(t *testing.T) {
	assert.Equal(t, "''", sandbox.ShellQuote(""))
	assert.Equal(t, "plain", sandbox.ShellQuote("plain"))
	assert.Equal(t, "'a b'", sandbox.ShellQuote("a b"))

	assert.Equal(t, "python3 -I -c 'x y'", sandbox.ShellJoin("python3", "-I", "-c", "x y"))
}

func TestMaskProxyTokens(t *testing.T) {
	token := "eyJleHAiOjE3MDB9." + "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	assert.Equal(t, "before ******** after", sandbox.MaskProxyTokens("before "+token+" after"))
	assert.Equal(t, "no token here", sandbox.MaskProxyTokens("no token here"))
	// A payload that holds a second head is not a token.
	assert.Equal(t, "x", sandbox.MaskProxyTokens("x"))
}

func TestCanonicalJSON(t *testing.T) {
	encoded, err := sandbox.CanonicalJSON(map[string]any{"b": 1, "a": []any{"x", nil, true}})
	require.NoError(t, err)
	assert.Equal(t, `{"a":["x",null,true],"b":1}`, string(encoded))
}

func TestInlineFileSourceAndResolve(t *testing.T) {
	source, err := sandbox.InlineFileSource("dir/file.txt", "hello")
	require.NoError(t, err)
	resolved, err := sandbox.ResolveFileSource(context.Background(), source)
	require.NoError(t, err)
	require.Len(t, resolved.Files, 1)
	assert.Equal(t, "dir/file.txt", resolved.Files[0].Path)
	assert.Equal(t, "hello", string(resolved.Files[0].Content))

	_, err = sandbox.ResolveFileSource(context.Background(), sandbox.FileSource{Resolver: "nope"})
	assert.ErrorIs(t, err, sandbox.ErrUnknownResolver)
}

func TestRegisterFileResolverRefusesDuplicates(t *testing.T) {
	resolver := func(context.Context, json.RawMessage) (sandbox.ResolvedFiles, error) {
		return sandbox.ResolvedFiles{}, nil
	}
	require.NoError(t, sandbox.RegisterFileResolver("test-dup", resolver))
	require.NoError(t, sandbox.RegisterFileResolver("test-dup", resolver))
	other := func(context.Context, json.RawMessage) (sandbox.ResolvedFiles, error) {
		return sandbox.ResolvedFiles{}, nil
	}
	assert.ErrorContains(t, sandbox.RegisterFileResolver("test-dup", other), "already registered")
	assert.ErrorContains(t, sandbox.RegisterFileResolver(sandbox.InlineResolver, resolver), "built-in")
}

func TestFilesToTarAndWrite(t *testing.T) {
	files := []sandbox.ResolvedFile{{Path: "a.txt", Content: []byte("A")}, {Path: "sub/b.txt", Content: []byte("B"),
		Executable: true}}
	archive, err := sandbox.FilesToTar(files)
	require.NoError(t, err)
	assert.NotEmpty(t, archive)
	folder := t.TempDir()
	require.NoError(t, sandbox.WriteFilesToFolder(folder, files))
	data, err := os.ReadFile(filepath.Join(folder, "sub", "b.txt"))
	require.NoError(t, err)
	assert.Equal(t, "B", string(data))
	info, err := os.Stat(filepath.Join(folder, "sub", "b.txt"))
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o755), info.Mode().Perm())
	require.NoError(t, sandbox.RemoveTree(folder))
	_, err = os.Stat(folder)
	assert.True(t, os.IsNotExist(err))
}

func TestUploadPartsAndExtractCommand(t *testing.T) {
	data := make([]byte, sandbox.UploadPartBytes+10)
	var parts []string
	written := map[string]bool{}
	parts, err := sandbox.UploadParts(context.Background(), data, "/tmp/p", func(part string, encoded []byte) error {
		written[part] = true
		return nil
	})
	require.NoError(t, err)
	assert.Len(t, parts, 2)
	assert.True(t, written["/tmp/p.00000"] && written["/tmp/p.00001"])
	command := sandbox.ExtractFilesCommand("/tmp/p", 2, "/tmp/agent-files/skills", true, "")
	assert.Contains(t, command, "python3 -I -c")
	assert.Contains(t, command, "/tmp/agent-files/skills")
}

func TestErrorsAndRefusals(t *testing.T) {
	lost := &sandbox.LostError{Message: "gone"}
	assert.True(t, sandbox.IsLost(errors.Join(errors.New("x"), lost)))
	assert.False(t, sandbox.IsUnavailable(lost))
	assert.True(t, sandbox.IsUnavailable(&sandbox.UnavailableError{}))
	refused := &sandbox.RefusedError{Type: sandbox.RefusalQuotaExceeded}
	assert.Equal(t, "quota_exceeded", sandbox.CreateFailureReason(refused))
	assert.Equal(t, "other", sandbox.CreateFailureReason(errors.New("x")))
	failed := sandbox.NewSetupScriptFailedError("MistralSandbox", 3, "  boom  ")
	assert.Equal(t, "MistralSandbox setup script failed (exit code 3): boom", failed.Error())
	assert.True(t, sandbox.IsSetupScriptFailure(failed))
}

func TestManagedHelpers(t *testing.T) {
	assert.Equal(t, "/tmp/vibe-harness-files/skills", sandbox.ManagedFilesRoot("/tmp/vibe-harness-files/skills"))
	assert.Regexp(t, `^/tmp/agent-files/skills-[0-9a-f]{8}$`, sandbox.ManagedFilesRoot("/skills"))
	root, previous := sandbox.ManagedFilesRoots("/skills")
	assert.True(t, root != "" && previous != "")
	name := sandbox.SandboxName("prefix", sandbox.ProvisioningIdentity{Generation: 2, Attempt: 3}, "session", 64)
	assert.Contains(t, name, "-g2-a3")
	assert.True(t, sandbox.IsNamedForRootSession(name, "session"))
	assert.False(t, sandbox.IsNamedForRootSession(name, "other"))
	assert.Equal(t, 60, sandbox.MinSandboxTTLSeconds)
	deadline := 100.0
	assert.Equal(t, 70, sandbox.SandboxTTLSeconds(500, &deadline, 30))
	assert.Equal(t, 500, sandbox.SandboxTTLSeconds(500, nil, 30))
}

func TestProxyHelpers(t *testing.T) {
	integrations := []sandbox.ProxyIntegration{{Type: sandbox.ProxyIntegrationMistralAPI},
		{Type: sandbox.ProxyIntegrationGitHub}}
	command := sandbox.WithProxyEnvironment(integrations, "echo hi")
	assert.Equal(t, ". /tmp/sandbox-proxy/mistral-api.env || exit $?\necho hi", command)
	request, err := sandbox.BootstrapRequestOf(sandbox.ProxyIntegration{Type: sandbox.ProxyIntegrationGitHub,
		RepoWhitelist: []string{"a/b"}, TTLSeconds: 60})
	require.NoError(t, err)
	assert.Equal(t, "/bootstrap/github", request.Path)
	body, _ := json.Marshal(request.Body)
	assert.Contains(t, string(body), `"repo_whitelist":["a/b"]`)
	_, err = sandbox.BootstrapRequestOf(sandbox.ProxyIntegration{Type: "other"})
	assert.Error(t, err)
	limits := sandbox.WithRuntimeMemoryLimits(map[string]string{"X": "1"}, "small")
	assert.Equal(t, "--max-old-space-size=768", limits["NODE_OPTIONS"])
	assert.Equal(t, "768MiB", limits["GOMEMLIMIT"])
	assert.Equal(t, "1", limits["X"])
	kept := sandbox.WithRuntimeMemoryLimits(map[string]string{"NODE_OPTIONS": "--enable-source-maps"}, "small")
	assert.Equal(t, "--enable-source-maps --max-old-space-size=768", kept["NODE_OPTIONS"])
}

func TestProxyLifecycle(t *testing.T) {
	now := 1000
	calls := 0
	effect := sandbox.ProxyEffect{
		Setup: func(context.Context) (int, error) { calls++; return now + 1000, nil },
		Renew: func(context.Context) (int, error) { calls++; return now + 1000, nil },
	}
	lifecycle, err := sandbox.NewProxyLifecycle([]sandbox.ProxyEffect{effect}, func() int { return now },
		sandbox.IsBootstrapRefusal)
	require.NoError(t, err)
	_, err = sandbox.NewProxyLifecycle(nil, nil, nil)
	assert.Error(t, err)
	require.NoError(t, lifecycle.InitializeNewSandbox(context.Background()))
	assert.Equal(t, 1, calls)
	// Not expiring soon: no renewal.
	require.NoError(t, lifecycle.BeforeExecute(context.Background()))
	assert.Equal(t, 1, calls)
	now += 800
	require.NoError(t, lifecycle.BeforeExecute(context.Background()))
	assert.Equal(t, 2, calls)
	lifecycle.AttachExistingSandbox()
	now += 800
	require.NoError(t, lifecycle.BeforeExecute(context.Background()))
	assert.Equal(t, 3, calls)
}
