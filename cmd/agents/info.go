package main

import (
	"github.com/spf13/cobra"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app"
)

func newInfoCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "info [PATH]",
		Short: "Show the agent's configuration, then any problem found in it.",
		Long:  "Show the agent's configuration, then any problem found in it.",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path := "."
			if len(args) > 0 {
				path = args[0]
			}
			loaded, err := newLoader().Load(cmd.Context(), path)
			if err != nil {
				return fail(err.Error())
			}
			// The project's agent is described; its binary is not run again.
			loaded.Close()
			var issues []string
			issues = append(issues, app.SandboxDependencyIssues(loaded, nil)...)
			issues = append(issues, app.WorkerSandboxIssues(loaded)...)
			// Warnings, not errors: a deployed worker reads these variables from its own secret bindings.
			var warnings []string
			for _, issue := range app.MCPCredentialIssues(loaded, nil) {
				warnings = append(warnings, issue+" Until then, `agents serve` refuses to start here.")
			}
			cmd.Println(app.RenderInfo(loaded, issues, warnings))
			if len(issues) > 0 {
				return exit(1, nil)
			}
			return nil
		},
	}
	return cmd
}
