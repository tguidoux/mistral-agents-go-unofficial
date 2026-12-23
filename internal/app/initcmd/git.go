package initcmd

import (
	"fmt"
	"os/exec"
	"strings"
)

// The project's git repository: `agents deploy` builds the commit you push, so the first commit deploys (Python
// _cli_commands/init/git.py).

// CommitMessage is the message of a project's first commit.
const CommitMessage = "Create the agent with agents init"

// GitError is a failed git command. Command finishes the setup by hand; Output is what git printed.
type GitError struct {
	Message string
	Command string
	Output  string
}

func (e *GitError) Error() string { return e.Message }

// GitState is whether the project can get a repository of its own.
type GitState string

// The git states.
const (
	GitNoGit        GitState = "no-git"
	GitInRepository GitState = "in-repository"
	GitCanInit      GitState = "can-init"
)

// GitContext says whether the project can get a repository of its own, and where git is.
type GitContext struct {
	State GitState
	Git   string
}

// Context reports whether the project can get a repository of its own. A project inside an existing repository,
// such as a monorepo checkout, is committed there: a nested repository is almost always a mistake.
func Context(folder string) GitContext {
	git, err := exec.LookPath("git")
	if err != nil {
		return GitContext{State: GitNoGit}
	}
	cmd := exec.Command(git, "-C", folder, "rev-parse", "--is-inside-work-tree")
	output, err := cmd.Output()
	if err == nil && strings.TrimSpace(string(output)) == "true" {
		return GitContext{State: GitInRepository, Git: git}
	}
	return GitContext{State: GitCanInit, Git: git}
}

// Init creates the project's repository and commits every file in it, so the next `agents deploy` takes one step.
func Init(folder, git string) error {
	if err := run(folder, git, []string{"init", "--quiet"}, fmt.Sprintf("git -C %s init", folder)); err != nil {
		return err
	}
	if err := run(folder, git, []string{"add", "--all"}, fmt.Sprintf("git -C %s add --all", folder)); err != nil {
		return err
	}
	return run(folder, git, []string{"commit", "--quiet", "--message", CommitMessage},
		fmt.Sprintf("git -C %s commit -m \"%s\"", folder, CommitMessage))
}

func run(folder, git string, args []string, command string) error {
	cmd := exec.Command(git, append([]string{"-C", folder}, args...)...)
	output, err := cmd.CombinedOutput()
	if err != nil {
		return &GitError{Message: fmt.Sprintf("`git %s` failed.", args[0]), Command: command,
			Output: strings.TrimSpace(string(output))}
	}
	return nil
}
