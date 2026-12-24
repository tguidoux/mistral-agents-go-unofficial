package tests

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	patternSandboxHook "github.com/tguidoux/mistral-agents-go-unofficial/agents/pattern/sandboxhook"
)

// fakeSandbox records the commands it runs and answers as told.
type fakeSandbox struct {
	commands []string
	results  []agents.SandboxExecutionResult
	err      error
}

func (f *fakeSandbox) Workspace() string  { return "/work" }
func (f *fakeSandbox) IsExecutable() bool { return true }
func (f *fakeSandbox) Execute(_ context.Context, command string, _ agents.ExecuteOptions) (agents.SandboxExecutionResult, error) {
	f.commands = append(f.commands, command)
	if f.err != nil {
		return agents.SandboxExecutionResult{}, f.err
	}
	if len(f.results) == 0 {
		return agents.SandboxExecutionResult{}, nil
	}
	result := f.results[0]
	f.results = f.results[1:]
	return result, nil
}
func (f *fakeSandbox) ReadFile(context.Context, string, int) ([]byte, error) { return nil, nil }
func (f *fakeSandbox) WriteFile(context.Context, string, []byte) (string, error) {
	return "", nil
}

func TestGitIdentitySetsIdentity(t *testing.T) {
	hook, err := patternSandboxHook.NewGitIdentity("Acme Bot", "bot@acme.com")
	require.NoError(t, err)
	sandbox := &fakeSandbox{results: []agents.SandboxExecutionResult{{ExitCode: 0}}}
	ctx := agents.NewSandboxCallbackContext(sandbox, nil)
	require.NoError(t, hook.OnCreate(context.Background(), ctx))
	assert.Equal(t, []string{"git config --global user.name 'Acme Bot' && git config --global user.email bot@acme.com"},
		sandbox.commands)
	assert.NoError(t, hook.OnDestroy(context.Background(), ctx))
}

func TestGitIdentityRetriesThenFails(t *testing.T) {
	hook, err := patternSandboxHook.NewGitIdentity("Bot", "bot@acme.com")
	require.NoError(t, err)
	sandbox := &fakeSandbox{results: []agents.SandboxExecutionResult{
		{ExitCode: 1, Stderr: "busy\n"}, {ExitCode: 1, Stderr: "busy\n"}, {ExitCode: 2, Stderr: strings.Repeat("x", 600)}}}
	err = hook.OnCreate(context.Background(), agents.NewSandboxCallbackContext(sandbox, nil))
	var failed *agents.SandboxPreparationFailedError
	require.True(t, errors.As(err, &failed), "%v", err)
	assert.Equal(t, agents.GitProviderVCSGitIdentitySetupFailed, failed.Code)
	assert.Contains(t, err.Error(), "git config failed with exit code 2: ")
	assert.Len(t, sandbox.commands, 3)
	assert.Len(t, failed.Error(), len("git config failed with exit code 2: ")+500)

	// A transient failure is run again and succeeds.
	sandbox = &fakeSandbox{results: []agents.SandboxExecutionResult{{ExitCode: 1}, {ExitCode: 0}}}
	require.NoError(t, hook.OnCreate(context.Background(), agents.NewSandboxCallbackContext(sandbox, nil)))
	assert.Len(t, sandbox.commands, 2)
}

func TestGitIdentityRefusesBadValues(t *testing.T) {
	for _, pair := range [][2]string{{"", "bot@acme.com"}, {"  ", "bot@acme.com"}, {"Bot", ""}, {"Bo<t>", "x"},
		{"Bo\nt", "x"}, {"Bot", "a\x00b"}} {
		_, err := patternSandboxHook.NewGitIdentity(pair[0], pair[1])
		var sdkErr *agents.SdkError
		require.True(t, errors.As(err, &sdkErr), "%q: %v", pair, err)
		assert.Contains(t, err.Error(), "GitIdentity ")
	}
}

func TestGitIdentityChangesHostState(t *testing.T) {
	hook, err := patternSandboxHook.NewGitIdentity("Bot", "bot@acme.com")
	require.NoError(t, err)
	_, err = agents.NewDangerousLocalSandbox(agents.DangerousLocalSandboxOptions{
		Hooks: []agents.SandboxHook{hook}})
	require.Error(t, err, "DangerousLocalSandbox refuses a hook that changes the host's state")
	assert.Contains(t, err.Error(), "GitIdentity")
}
