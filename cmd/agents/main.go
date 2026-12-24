// Command agents runs agents defined in Go: the CLI of the Mistral Agents SDK for Go (Python
// mistralai.agents._cli_app). Each command calls one operation of internal/app, then turns its result into
// terminal output and its errors into an exit code.
package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	_ "github.com/tguidoux/mistral-agents-go-unofficial/agents/remote"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/initcmd"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/skills"
	_ "github.com/tguidoux/mistral-agents-go-unofficial/internal/app/workerbridge"
	"golang.org/x/term"
)

// sessionsDocsURL is where the Session API is documented.
const sessionsDocsURL = "https://docs.mistral.ai/studio/agents/learn/sessions"

func main() {
	if err := newRoot().Execute(); err != nil {
		reportError(err)
		os.Exit(exitCode(err))
	}
}

// reportError prints an error no command printed: cobra's own (an unknown flag or command, a missing argument),
// which SilenceErrors keeps cobra from printing. A command's fail has printed its message already.
func reportError(err error) {
	var exitErr *exitError
	if asExit(err, &exitErr) && exitErr.err == nil {
		return
	}
	fmt.Fprintln(os.Stderr, red("Error: "+err.Error()))
	fmt.Fprintln(os.Stderr, "Run 'agents --help' for usage.")
}

// exitError carries the exit code of a failed command.
type exitError struct {
	code int
	err  error
}

func (e *exitError) Error() string {
	if e.err == nil {
		return fmt.Sprintf("exit status %d", e.code)
	}
	return e.err.Error()
}
func (e *exitError) Unwrap() error { return e.err }

func exit(code int, err error) error { return &exitError{code: code, err: err} }

func exitCode(err error) int {
	var exitErr *exitError
	if asExit(err, &exitErr) {
		return exitErr.code
	}
	return 1
}

func asExit(err error, target **exitError) bool {
	e, ok := err.(*exitError)
	if ok {
		*target = e
		return true
	}
	return false
}

// fail prints lines to stderr: the first line with text in red, the ones after it in the default color, and
// returns the exit code 1 (Python _shared.fail).
func fail(lines ...string) error {
	errorShown := false
	for _, line := range lines {
		isError := !errorShown && line != ""
		if isError {
			fmt.Fprintln(os.Stderr, red(line))
		} else {
			fmt.Fprintln(os.Stderr, line)
		}
		errorShown = errorShown || isError
	}
	return exit(1, nil)
}

func red(text string) string {
	if !isTerminal(os.Stderr) {
		return text
	}
	return "\x1b[31m" + text + "\x1b[0m"
}

func isTerminal(file *os.File) bool {
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// canPrompt reports whether the command may ask the user something.
func canPrompt() bool { return isTerminal(os.Stdin) }

func newRoot() *cobra.Command {
	root := &cobra.Command{
		Use:     "agents",
		Short:   "Run agents defined in Go.",
		Long:    "Run agents defined in Go.",
		Version: agents.ModuleVersion,
		// A command that fails prints its own message: cobra's would repeat it.
		SilenceUsage:  true,
		SilenceErrors: true,
		PersistentPreRunE: func(cmd *cobra.Command, args []string) error {
			if cmd.Flags().Changed("env-file") {
				paths, _ := cmd.Flags().GetStringSlice("env-file")
				if err := initcmd.LoadDotEnv(paths); err != nil {
					return fail("Could not read the env file: " + err.Error())
				}
			}
			return nil
		},
	}
	root.SetOut(os.Stdout)
	root.SetErr(os.Stderr)
	// Persistent, so it goes before any command: agents --env-file .env chat.
	root.PersistentFlags().StringSliceP("env-file", "", nil, "Read KEY=VALUE lines of these files into the environment first.")
	root.AddCommand(
		newInitCommand(),
		newInfoCommand(),
		newServeCommand(),
		newAppServerCommand(),
		newShutdownCommand(),
		newDeployCommand(),
		newListCommand(),
		newLogsCommand(),
		newChatCommand(),
		newSkillsCommand(),
		newRunWorkerCommand(),
		newRunSharedWorkerCommand(),
	)
	return root
}

// newLoader is the project loader the commands share.
func newLoader() *app.Loader { return &app.Loader{} }

// prompt asks a question and returns the trimmed answer, or the default.
// stdinEnded reports whether nothing more can be read: a closed or piped stdin, as in a script or CI.
var stdinEnded bool

func prompt(question, defaultAnswer string) string {
	if defaultAnswer != "" {
		fmt.Printf("%s [%s] ", question, defaultAnswer)
	} else {
		fmt.Printf("%s ", question)
	}
	var answer string
	if _, err := fmt.Scanln(&answer); err != nil {
		// Nothing to read (EOF, a closed stdin): take the default rather than ask again, so a command run
		// without a terminal ends instead of looping on an answer that cannot come.
		stdinEnded = true
		return defaultAnswer
	}
	return strings.TrimSpace(answer)
}

// promptSecret asks for a secret without echoing it when stdin is a terminal; otherwise it reads a line as prompt
// does, with the same end-of-input behaviour.
func promptSecret(question string) string {
	fd := int(os.Stdin.Fd())
	if !term.IsTerminal(fd) {
		return prompt(question, "")
	}
	fmt.Printf("%s ", question)
	answer, err := term.ReadPassword(fd)
	fmt.Println()
	if err != nil {
		stdinEnded = true
		return ""
	}
	return strings.TrimSpace(string(answer))
}

// confirm asks a yes/no question.
func confirm(question string, defaultYes bool) bool {
	defaultAnswer := "n"
	if defaultYes {
		defaultAnswer = "y"
	}
	answer := strings.ToLower(prompt(question+" [y/n]", defaultAnswer))
	return answer == "y" || answer == "yes"
}

// done prints a step that succeeded.
func done(message string) { fmt.Printf("✓ %s\n", message) }

// note prints a step to pay attention to.
func note(message string) { fmt.Printf("! %s\n", message) }

var _ = skills.SkillsDir
