package main

import (
	"github.com/spf13/cobra"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app"
)

func newShutdownCommand() *cobra.Command {
	var agentID string
	var yes bool
	cmd := &cobra.Command{
		Use:   "shutdown [NAME]",
		Short: "Shut an agent down permanently: the version its name resolves to, or one version with --agent-id.",
		Long: "Shut an agent down permanently: the version its name resolves to, or one version with --agent-id.\n\n" +
			"It never reads the agent from the project: `agents serve --name` and `agents deploy --name` can rename it.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			var name string
			if len(args) > 0 {
				name = args[0]
			}
			if (name == "") == (agentID == "") {
				return fail("Name the agent to shut down, or pass --agent-id, but not both.")
			}
			label := name
			if name == "" {
				label = "agent version " + agentID
			}
			if !yes {
				cmd.Println("Shutting down " + label + " cannot be undone.")
				if !canPrompt() {
					return fail("No terminal to confirm in. Pass --yes to shut down without asking.")
				}
				if !confirm("Shut down "+label+"?", false) {
					return fail("Aborted.")
				}
			}
			result, err := app.Shutdown(cmd.Context(), nil, name, agentID)
			if err != nil {
				return fail(err.Error())
			}
			if result.IsDefault {
				cmd.Printf("Agent %s is shut down. Sessions can no longer reach it.\n", result.AgentName)
			} else {
				cmd.Printf("Version %s of agent %s is shut down. The name %s still resolves to its default.\n",
					agentID, result.AgentName, result.AgentName)
			}
			switch {
			case result.Managed:
				cmd.Printf("  Its deployment %s was deleted.\n", result.DeploymentName)
				cmd.Println("  Deploy again to bring the agent back, under a new agent id.")
			case result.SharedWorker:
				cmd.Println("  It had no deployment of its own: nothing else was deleted.")
				cmd.Println("  Deploy again to bring the agent back, under a new agent id.")
			default:
				// Be explicit: the operator will otherwise assume their process was stopped for them.
				cmd.Printf("  The process that serves it (%s) is not stopped and may still be running.\n", result.DeploymentName)
				cmd.Println("  If it is, stop that process yourself. Running `agents serve` again registers the name again.")
			}
			return nil
		},
	}
	cmd.Flags().StringVar(&agentID, "agent-id", "", "Shut down this agent version instead, default or not.")
	cmd.Flags().BoolVarP(&yes, "yes", "y", false, "Skip the confirmation prompt.")
	return cmd
}
