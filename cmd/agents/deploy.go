package main

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/agentsclient"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app"
)

// ownDockerfileDocsURL is where bringing your own Dockerfile is documented.
const ownDockerfileDocsURL = "https://docs.mistral.ai/studio/agents/learn/where-it-runs/deploy#bring-your-own-dockerfile"

// maxListedChanges caps the list of uncommitted changes: a long one would push the deploy's output off screen.
const maxListedChanges = 10

func newDeployCommand() *cobra.Command {
	var name, dockerfile string
	var hardened triBool
	var secretBindings []string
	var yes bool
	var allowUnsupported []string
	var noDefault bool
	cmd := &cobra.Command{
		Use:   "deploy [PATH]",
		Short: "Deploy the agent with Studio (self-hosted or Mistral-managed), in your workspace.",
		Long: "Deploy the agent with Studio (self-hosted or Mistral-managed), in your workspace.\n\n" +
			"The platform builds it, unless it has no code to build.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path := "."
			if len(args) > 0 {
				path = args[0]
			}
			return runDeploy(cmd, path, deployOptions{name: name, dockerfile: dockerfile, hardened: hardened.value,
				secretBindings: secretBindings, yes: yes, allowUnsupported: allowUnsupported, noDefault: noDefault})
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "Agent name (overrides the agent's defined name).")
	cmd.Flags().StringVar(&dockerfile, "dockerfile", "", "Dockerfile to build, relative to the project (default: Dockerfile).")
	cmd.Flags().StringArrayVar(&secretBindings, "secret-binding", nil,
		"Bind a workspace secret to an environment variable on the deployed agent, as ENV_VAR=secret:workspace:NAME.")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Write a missing Dockerfile without asking.")
	cmd.Flags().StringArrayVar(&allowUnsupported, "allow-unsupported-settings", nil,
		"Let the control plane drop this setting if it does not support it, for this run only.")
	cmd.Flags().BoolVar(&noDefault, "no-default", false, "Experimental: publish a version that the agent name does not resolve to.")
	cmd.Flags().Var(&hardened, "hardened", "Harden the deployment so the agent can use connectors/MCPs on behalf of "+
		"the user who triggered the session. Default: hardened when the agent acts on behalf of the session's user.")
	cmd.Flags().Lookup("hardened").NoOptDefVal = "true"
	return cmd
}

// triBool is a boolean flag that knows whether it was set: --hardened, --hardened=true, --no-hardened, or
// neither.
type triBool struct {
	value *bool
}

func (t *triBool) String() string {
	if t.value == nil {
		return ""
	}
	if *t.value {
		return "true"
	}
	return "false"
}

func (t *triBool) Set(value string) error {
	parsed, err := strconv.ParseBool(value)
	if err != nil {
		return fmt.Errorf("invalid --hardened value %q: use --hardened or --no-hardened", value)
	}
	t.value = &parsed
	return nil
}

func (t *triBool) Type() string { return "bool" }

type deployOptions struct {
	name, dockerfile string
	hardened         *bool
	secretBindings   []string
	yes              bool
	allowUnsupported []string
	noDefault        bool
}

func runDeploy(cmd *cobra.Command, path string, options deployOptions) error {
	plan, missing, err := planDeploy(cmd, path, options)
	if missing != nil {
		return writeBuildFiles(cmd, missing, options.yes)
	}
	if err != nil {
		return err
	}
	printDeployPlan(cmd, plan)
	warnUncommittedChanges(cmd, plan)
	agentName := plan.AgentName
	cmd.Printf("Deploying %s...\n", agentName)
	if plan.Spec != nil && plan.Hardened && options.hardened == nil {
		cmd.Println("Hardening the deployment: the agent acts on behalf of the session user.")
	}
	requestedAt := time.Now().UTC()
	response, err := app.CreateDeployment(cmd.Context(), plan, nil)
	if err != nil {
		var required *app.BuildRequired
		if errors.As(err, &required) && len(plan.BuildFilesMissing) > 0 {
			cmd.PrintErrf("The platform must build %s: %s\n", agentName, strings.Join(required.Reasons, " "))
			return writeBuildFiles(cmd, &app.BuildFilesMissing{Project: plan.BuildFilesMissing[0], Names: plan.BuildFilesMissing},
				options.yes)
		}
		lines := []string{err.Error()}
		if len(plan.BuildIssues) > 0 {
			lines = append(lines, "The project cannot be built:")
			for _, issue := range plan.BuildIssues {
				lines = append(lines, "  - "+issue)
			}
		}
		return fail(lines...)
	}
	if response.ServiceID == nil {
		cmd.Printf("Created agent %s. It has no code, so nothing was built.\n", response.AgentID)
		if !app.IsLive(cmd.Context(), plan, response.AgentID, nil) {
			cmd.PrintErrf("Nothing serves it in this environment yet. Sessions of %s wait until something does.\n", agentName)
			return nil
		}
		cmd.Printf("Agent %s is live.\n", agentName)
		printDeployedVersion(cmd, response)
		return nil
	}
	// The id is the control plane's: it must not drive the terminal.
	cmd.Printf("Created agent %s (deployment: %s).\n", response.AgentID, app.TerminalSafe(*response.ServiceID))
	elapsed, err := app.WaitForDeploy(cmd.Context(), response.AgentID, plan.Settings.APIKey,
		plan.Settings.DeployControlPlaneURL, nil, plan.Settings.DeployWaitTimeoutSeconds,
		plan.Settings.DeployPollIntervalSeconds, func(progress app.DeployProgress, elapsed float64) {
			cmd.PrintErrf("\r%s · %s", progress.Label, app.FormatElapsed(elapsed))
		}, revisionOf(plan), &requestedAt)
	cmd.PrintErrf("\r")
	if err != nil {
		var startErr *app.WorkerStartError
		if errors.As(err, &startErr) {
			// The control plane names a managed deployment after its agent; the status read says so when it can.
			deploymentName := startErr.DeploymentName
			if deploymentName == "" {
				deploymentName = agentName
			}
			lines := []string{err.Error()}
			lines = append(lines, workerOutputLines(cmd, plan, deploymentName)...)
			return fail(lines...)
		}
		return fail(err.Error())
	}
	cmd.Printf("Agent %s is live after %s.\n", agentName, app.FormatElapsed(elapsed))
	printDeployedVersion(cmd, response)
	return nil
}

// planDeploy prepares the deploy, and names the build files it could write.
func planDeploy(cmd *cobra.Command, path string, options deployOptions) (*app.DeployPlan, *app.BuildFilesMissing, error) {
	plan, err := app.PlanDeploy(cmd.Context(), path, app.PlanOptions{Env: nil, Name: options.name, Dockerfile: options.dockerfile,
		SecretBindings: options.secretBindings, Hardened: options.hardened, Loader: newLoader(),
		AllowUnsupportedSettings: options.allowUnsupported, NonDefault: options.noDefault,
		OnStage: func(stage string) { showStage(stage) }})
	clearStage()
	var missing *app.BuildFilesMissing
	if errors.As(err, &missing) {
		return nil, missing, nil
	}
	if err != nil {
		var preflight *app.PreflightError
		if errors.As(err, &preflight) {
			lines := []string{"Cannot deploy:"}
			for _, issue := range preflight.Issues {
				lines = append(lines, "  - "+issue)
			}
			return nil, nil, fail(lines...)
		}
		return nil, nil, fail(err.Error())
	}
	return plan, nil, nil
}

func revisionOf(plan *app.DeployPlan) string {
	if plan.Spec == nil {
		return ""
	}
	return plan.Spec.Revision
}

// printDeployPlan shows the git configuration and the secret bindings the deploy sends.
func printDeployPlan(cmd *cobra.Command, plan *app.DeployPlan) {
	if plan.Spec != nil {
		cmd.Println("Git configuration")
		printRow(cmd, "Repository", plan.Spec.GitHubURL)
		printRow(cmd, "Revision", plan.Spec.Revision)
		workingDir := "(root)"
		if plan.Spec.WorkingDir != nil && *plan.Spec.WorkingDir != "" {
			workingDir = *plan.Spec.WorkingDir
		}
		printRow(cmd, "Working directory", workingDir)
		dockerfile := app.DefaultDockerfile
		if plan.Spec.DockerfilePath != nil {
			dockerfile = *plan.Spec.DockerfilePath
		}
		printRow(cmd, "Dockerfile", dockerfile)
		printRow(cmd, "Agents SDK", firstNonEmpty(plan.SDKVersion, "unknown"))
	}
	if len(plan.SecretBindings) > 0 {
		cmd.Println("Secret bindings")
		for _, binding := range plan.SecretBindings {
			printRow(cmd, binding.EnvVarName, binding.Reference)
		}
	}
	for _, warning := range plan.Warnings {
		cmd.PrintErrf("Warning: %s\n", warning)
	}
}

func printRow(cmd *cobra.Command, label, value string) {
	cmd.Printf("  %s  %s\n", label, value)
}

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if value != "" {
			return value
		}
	}
	return ""
}

// warnUncommittedChanges warns that the deploy builds the pushed commit, not the working copy. The deploy goes
// on: the user may mean to deploy the pushed commit.
func warnUncommittedChanges(cmd *cobra.Command, plan *app.DeployPlan) {
	if plan.Spec == nil || len(plan.UncommittedChanges) == 0 {
		return
	}
	cmd.PrintErrf("Warning: `agents deploy` builds your pushed commit %s, not your working copy. These changes in the "+
		"project are not in it:\n", plan.Spec.Revision)
	for _, change := range plan.UncommittedChanges[:min(len(plan.UncommittedChanges), maxListedChanges)] {
		cmd.PrintErrf("  %s\n", app.TerminalSafe(change))
	}
	if len(plan.UncommittedChanges) > maxListedChanges {
		cmd.PrintErrf("  ... and %d more\n", len(plan.UncommittedChanges)-maxListedChanges)
	}
	cmd.PrintErrln("To deploy them, commit and push them, then run `agents deploy` again.")
}

// workerOutputLines reads the deployment's logs: the status only says the worker is unhealthy; its own output
// says why.
func workerOutputLines(cmd *cobra.Command, plan *app.DeployPlan, deploymentName string) []string {
	output := app.WorkerOutput(cmd.Context(), plan, deploymentName)
	if output == nil {
		return []string{"", "Could not read the deployment's logs. Read them with:",
			"  " + app.WorkerLogsCommand(plan, deploymentName)}
	}
	if len(output) == 0 {
		return nil
	}
	lines := []string{"", "Last output from the deployment:"}
	for _, line := range output {
		lines = append(lines, "  "+line)
	}
	return lines
}

// writeBuildFiles writes the missing build files once the user agreed, and stops: the user reviews, commits and
// pushes them, then deploys again.
func writeBuildFiles(cmd *cobra.Command, missing *app.BuildFilesMissing, yes bool) error {
	files := strings.Join(missing.Names, " and ")
	if !yes {
		if !canPrompt() {
			return fail(missing.Error(), fmt.Sprintf("Run `agents deploy` in a terminal to have %s written, or pass --yes.", files),
				"To write your own Dockerfile, see "+ownDockerfileDocsURL)
		}
		if !confirm(fmt.Sprintf("%s Write %s?", missing.Error(), files), true) {
			return fail("Add a Dockerfile before you deploy. To write your own, see " + ownDockerfileDocsURL)
		}
	}
	written, err := app.WriteBuildFiles(missing.Project, app.DefaultDockerfile)
	if err != nil {
		return fail("Could not write the build files: " + err.Error())
	}
	cmd.Printf("Wrote %s in %s.\n", strings.Join(written, " and "), missing.Project)
	cmd.Println("Commit and push them with go.mod and go.sum, then run `agents deploy` again.")
	return exit(1, nil)
}

// printDeployedVersion tells the user how to reach the deployed agent.
func printDeployedVersion(cmd *cobra.Command, response *agentsclient.ManagedAgentResponse) {
	if response.IsDefault {
		printTryTheAgent(cmd, response.ChatURL)
		return
	}
	printTryThisVersion(cmd, response.AgentName, response.AgentID, "")
	cmd.Println()
}

func printTryTheAgent(cmd *cobra.Command, chatURL *string) {
	// The control plane sends the chat link of its environment; without one, only the Session API remains.
	cmd.Println("  Try the agent:")
	if chatURL != nil {
		cmd.Printf("  • in Vibe Code Web:          %s\n", *chatURL)
	}
	cmd.Printf("  • programmatically, using the Session API: %s\n", sessionsDocsURL)
	cmd.Println()
}

func printTryThisVersion(cmd *cobra.Command, agentName, agentID string, debugURL string) {
	// The name keeps resolving to its default, so the chat link would open another version: only the ID reaches it.
	cmd.Printf("  The name %s still resolves to its default version.\n", agentName)
	cmd.Println()
	cmd.Println("  Try this version:")
	cmd.Printf("  • agents.LoadFrom(agents.LoadFromOptions{AgentID: %q})\n", agentID)
	cmd.Printf("  • the Session API, with agent_id=%s: %s\n", agentID, sessionsDocsURL)
	cmd.Println()
	if debugURL != "" {
		cmd.Printf("  Debug:  %s\n", debugURL)
		cmd.Println()
	}
	cmd.Printf("  Stop it for good with: agents shutdown --agent-id %s\n", agentID)
}

// showStage shows the stage the deploy is at: on one line it rewrites on a terminal, one line each otherwise.
func showStage(stage string) {
	if isTerminal(os.Stderr) {
		fmt.Fprintf(os.Stderr, "\r\x1b[2K%s", stage)
		return
	}
	fmt.Fprintf(os.Stderr, "%s\n", stage)
}

// clearStage removes the stage line on a terminal, so the next message starts on a clean line.
func clearStage() {
	if isTerminal(os.Stderr) {
		fmt.Fprint(os.Stderr, "\r\x1b[2K")
	}
}
