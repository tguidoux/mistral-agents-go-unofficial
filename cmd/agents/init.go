package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"
	"github.com/tguidoux/mistralai-agents-go/internal/app"
	"github.com/tguidoux/mistralai-agents-go/internal/app/initcmd"
)

func newInitCommand() *cobra.Command {
	var name, yes, noGit bool
	var nameOption string
	cmd := &cobra.Command{
		Use:   "init [NAME]",
		Short: "Create a new agent project that `agents deploy` deploys in one step.",
		Long:  "Create a new agent project that `agents deploy` deploys in one step.",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			agentName := nameOption
			if len(args) > 0 {
				if agentName != "" && agentName != args[0] {
					return fail(fmt.Sprintf("Two names were given, %s and %s. Pass one.", pyRepr(args[0]), pyRepr(agentName)))
				}
				agentName = args[0]
			}
			if agentName == "" {
				if !canPrompt() {
					return fail("No agent name was given. Run `agents init NAME`.")
				}
				agentName = prompt("Agent name", "")
			}
			return runInit(agentName, yes, noGit)
		},
	}
	cmd.Flags().StringVar(&nameOption, "name", "", "Agent name, as the NAME argument.")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Commit the project in a new git repository.")
	cmd.Flags().BoolVar(&noGit, "no-git", false, "Do not create a git repository.")
	_ = name
	return cmd
}

// runInit is the `agents init` operation: check, write, lock, then commit.
func runInit(agentName string, yes, noGit bool) error {
	folder := agentName
	if err := initcmd.CheckName(agentName); err != nil {
		return fail(err.Error())
	}
	if err := initcmd.CheckFolder(folder); err != nil {
		return fail(err.Error())
	}
	sdkVersion := initcmd.SDKVersion()
	install := app.OtherInstallAPIRoot(nil)
	created := !isDir(folder)
	written, err := initcmd.Write(folder, agentName, sdkVersion, initcmd.DefaultModel)
	if err != nil {
		return fail("Could not write the project: " + err.Error())
	}
	done(fmt.Sprintf("Created %s/", folder))
	fmt.Printf("  %s\n", strings.Join(written, ", "))
	// A project without its dependencies could not be built, and a folder left behind would stop the next
	// init, so both are removed on failure.
	if err := tidyProject(folder); err != nil {
		initcmd.Discard(folder, created)
		return fail("Could not resolve the project's dependencies: "+err.Error(),
			"`agents init` removed what it wrote: fix the cause, then run it again.")
	}
	done("Resolved the dependencies in go.sum")
	key := ""
	if yes {
		if err := initcmd.WriteEnv(folder, "", apiURL(install)); err != nil {
			return fail(fmt.Sprintf("Could not write %s: %v.", filepath.Join(folder, initcmd.EnvFile), err))
		}
	} else {
		key = askAPIKey(install)
		if err := initcmd.WriteEnv(folder, key, apiURL(install)); err != nil {
			return fail(fmt.Sprintf("Could not write %s: %v.", filepath.Join(folder, initcmd.EnvFile), err))
		}
	}
	if key != "" {
		done(fmt.Sprintf("Wrote %s to %s", initcmd.EnvVariable, initcmd.EnvFile))
	}
	repository, err := initGit(folder, yes, noGit)
	if err != nil {
		return err
	}
	printNextSteps(folder, repository, key != "", install)
	return nil
}

// tidyProject resolves the project's dependencies, as `go mod tidy` does.
func tidyProject(folder string) error {
	return runGo(folder, "mod", "tidy")
}

func apiURL(install string) string {
	if install == "" {
		return ""
	}
	return install
}

// askAPIKey asks for the API key, or returns "" when there is no terminal or the user skips. The key is typed
// hidden, never passed as an option or printed, so it stays out of the shell history.
func askAPIKey(install string) string {
	if !canPrompt() {
		return ""
	}
	if install != "" {
		fmt.Printf("The agent calls %s with an API key of that install. `agents init` can write it to %s.\n",
			hostOf(install), initcmd.EnvFile)
		if choose("[p]aste a key you have, or [s]kip", []string{"p", "s"}, "p") == "s" {
			return ""
		}
		return pasteAPIKey()
	}
	fmt.Printf("The agent calls Mistral's API with an API key from Studio. `agents init` can write it to %s.\n",
		initcmd.EnvFile)
	switch choose("[o]pen Studio to create a key, [p]aste a key you have, or [s]kip", []string{"o", "p", "s"}, "o") {
	case "s":
		return ""
	case "o":
		if !initcmd.OpenStudio() {
			fmt.Printf("Open %s to create a key.\n", initcmd.StudioAPIKeysURL)
		}
	}
	return pasteAPIKey()
}

func pasteAPIKey() string {
	for {
		key, err := initcmd.CheckedAPIKey(promptSecret("API key"))
		if err == nil {
			return key
		}
		if stdinEnded {
			// Nothing more to read: skip the key rather than loop on an answer that cannot come.
			return ""
		}
		fmt.Fprintln(os.Stderr, err.Error())
	}
}

func choose(question string, choices []string, defaultChoice string) string {
	for {
		answer := strings.ToLower(prompt(question, defaultChoice))
		for _, choice := range choices {
			if answer == choice {
				return answer
			}
		}
		if stdinEnded {
			return defaultChoice
		}
		fmt.Fprintf(os.Stderr, "Answer one of %s.\n", strings.Join(choices, ", "))
	}
}

// initGit commits the project in a new repository if the user agrees, and says which repository it is in:
// its own new one, an enclosing one such as a monorepo, or none yet.
func initGit(folder string, yes, noGit bool) (string, error) {
	context := initcmd.Context(folder)
	if noGit {
		if context.State == initcmd.GitInRepository {
			return "enclosing", nil
		}
		return "none", nil
	}
	switch context.State {
	case initcmd.GitInRepository:
		note(fmt.Sprintf("%s is inside a git repository: commit it there.", folder))
		return "enclosing", nil
	case initcmd.GitNoGit:
		note("git is not installed, so no repository was created.")
		return "none", nil
	}
	if !yes {
		if !canPrompt() {
			return "none", nil
		}
		fmt.Println("`agents deploy` builds the commit you push to GitHub, so the project must be a git repository.")
		if !confirm("Create a git repository and commit the project?", true) {
			return "none", nil
		}
	}
	if err := initcmd.Init(folder, context.Git); err != nil {
		lines := []string{err.Error()}
		if gitErr, ok := err.(*initcmd.GitError); ok {
			if gitErr.Output != "" {
				lines = append(lines, gitErr.Output)
			}
			lines = append(lines, "Finish with:", "  "+gitErr.Command)
		}
		return "", fail(lines...)
	}
	done("Created a git repository and committed the project")
	return "own", nil
}

// printNextSteps prints one block of commands, from one `cd`.
func printNextSteps(folder, repository string, hasAPIKey bool, install string) {
	lines := []string{fmt.Sprintf("cd %s", folder)}
	if !hasAPIKey {
		source := "console.mistral.ai/api-keys"
		if install != "" {
			source = "an API key of " + hostOf(install)
		}
		lines = append(lines, fmt.Sprintf("# Set %s in %s: %s", initcmd.EnvVariable, initcmd.EnvFile, source))
	}
	lines = append(lines, "", "# Try the agent", "agents --env-file .env chat", "", "# Deploy it")
	if repository == "enclosing" {
		lines = append(lines, `git add . && git commit -m "Add the agent"`, "git push")
	} else {
		if repository == "none" {
			lines = append(lines, "git init", "git add --all", fmt.Sprintf("git commit -m \"%s\"", initcmd.CommitMessage))
		}
		lines = append(lines, "git remote add origin <repository-url>", "git push -u origin HEAD")
	}
	lines = append(lines, "agents --env-file .env deploy")
	fmt.Println()
	fmt.Println("Next steps")
	for _, line := range lines {
		fmt.Println("  " + line)
	}
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func hostOf(url string) string {
	withoutScheme := url
	if i := strings.Index(url, "://"); i >= 0 {
		withoutScheme = url[i+3:]
	}
	if i := strings.IndexAny(withoutScheme, "/:"); i >= 0 {
		return withoutScheme[:i]
	}
	return withoutScheme
}

func pyRepr(s string) string {
	quote := byte('\'')
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		quote = '"'
	}
	var b strings.Builder
	b.WriteByte(quote)
	for _, r := range s {
		switch r {
		case '\\':
			b.WriteString(`\\`)
		case rune(quote):
			b.WriteByte('\\')
			b.WriteRune(r)
		case '\n':
			b.WriteString(`\n`)
		case '\r':
			b.WriteString(`\r`)
		case '\t':
			b.WriteString(`\t`)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte(quote)
	return b.String()
}
