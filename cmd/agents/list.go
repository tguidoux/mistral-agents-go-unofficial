package main

import (
	"github.com/spf13/cobra"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app"
)

func newListCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "list",
		Short: "List this workspace's agents, the ones you serve and the ones you deploy, and whether they are running.",
		Long:  "List this workspace's agents, the ones you serve and the ones you deploy, and whether they are running.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			agents, err := app.ListWorkspaceAgentsFromEnv(cmd.Context(), nil, false)
			if err != nil {
				return fail(err.Error())
			}
			if len(agents) == 0 {
				cmd.Println("No agents in this workspace. Start one with `agents serve` or `agents deploy`.")
				return nil
			}
			// Plain aligned columns: the name is what every other command takes, so it is never truncated.
			width := len("NAME")
			for _, agent := range agents {
				if len(agent.AgentName) > width {
					width = len(agent.AgentName)
				}
			}
			cmd.Printf("%-*s  %-8s  %s\n", width, "NAME", "KIND", "STATUS")
			for _, agent := range agents {
				kind := "served"
				if agent.Managed {
					kind = "deployed"
				}
				// The control plane cannot tell a stopped worker from one it failed to look up, so "not running"
				// would claim more than it knows.
				status := "not observed"
				if agent.IsActive {
					status = "running"
				}
				cmd.Printf("%-*s  %-8s  %s\n", width, agent.AgentName, kind, status)
			}
			return nil
		},
	}
}
