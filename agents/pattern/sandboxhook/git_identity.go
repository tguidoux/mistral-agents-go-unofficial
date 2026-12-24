// Package sandboxhook mirrors mistralai.agents.pattern.sandbox_hook: GitIdentity.
package sandboxhook

import (
	"context"
	"fmt"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
)

// gitIdentityAttempts is how many times a `git config` that exits non-zero is run, in all.
const gitIdentityAttempts = 3

// GitIdentity sets the sandbox's global git user.name and user.email when it is created (Python
// agents.pattern.sandbox_hook.GitIdentity):
//
//	hook, err := patternSandboxHook.NewGitIdentity("Acme Bot", "bot@acme.com")
//	sandbox, err := agents.NewMistralSandbox(agents.MistralSandboxOptions{Hooks: []agents.SandboxHook{hook}})
//
// A `git config` that exits non-zero is run again, up to three times in all, before the sandbox fails.
// DangerousLocalSandbox refuses it: on your machine, it would overwrite your ~/.gitconfig.
type GitIdentity struct {
	name  string
	email string
}

// NewGitIdentity returns a GitIdentity, or the SdkError Python raises as ValueError for a bad name or email.
func NewGitIdentity(name, email string) (*GitIdentity, error) {
	checkedName, err := checkedGitValue("name", name)
	if err != nil {
		return nil, err
	}
	checkedEmail, err := checkedGitValue("email", email)
	if err != nil {
		return nil, err
	}
	return &GitIdentity{name: checkedName, email: checkedEmail}, nil
}

// checkedGitValue refuses an identity git cannot write between "<" and ">" on one line.
func checkedGitValue(field, value string) (string, error) {
	if strings.TrimSpace(value) == "" || strings.ContainsAny(value, "<>\n\r\x00") {
		return "", agents.NewSdkError(fmt.Sprintf("GitIdentity %s must be non-empty, on one line, and contain no '<' or '>'",
			field))
	}
	return value, nil
}

// OnCreate runs `git config --global` for the identity, again up to three times in all.
func (g *GitIdentity) OnCreate(ctx context.Context, sc *agents.SandboxCallbackContext) error {
	command := fmt.Sprintf("git config --global user.name %s && git config --global user.email %s",
		shellQuote(g.name), shellQuote(g.email))
	var result agents.SandboxExecutionResult
	for range gitIdentityAttempts {
		var err error
		result, err = sc.Sandbox().Execute(ctx, command, agents.ExecuteOptions{})
		if err != nil {
			return err
		}
		if result.ExitCode == 0 {
			return nil
		}
	}
	return agents.NewSandboxPreparationFailedError(fmt.Sprintf("git config failed with exit code %d: %s", result.ExitCode,
		firstN(strings.TrimSpace(result.Stderr), 500)), agents.GitProviderVCSGitIdentitySetupFailed)
}

// OnDestroy does nothing.
func (g *GitIdentity) OnDestroy(context.Context, *agents.SandboxCallbackContext) error { return nil }

// ChangesHostState marks the hook as one that changes the host user's own configuration.
func (g *GitIdentity) ChangesHostState() bool { return true }

// shellQuote is Python's shlex.quote for a plain word.
func shellQuote(value string) string {
	if value == "" {
		return "''"
	}
	safe := true
	for _, r := range value {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_-./,:@%^+=", r)) {
			safe = false
			break
		}
	}
	if safe {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", `'\''`) + "'"
}

func firstN(value string, n int) string {
	if len(value) <= n {
		return value
	}
	return value[:n]
}
