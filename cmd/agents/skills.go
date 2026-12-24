package main

import (
	"fmt"
	"path/filepath"

	"github.com/spf13/cobra"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/skills"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

func newSkillsCommand() *cobra.Command {
	root := &cobra.Command{
		Use:   "skills",
		Short: "Install the skills the SDK ships for your coding agent.",
		Long:  "Install the skills the SDK ships for your coding agent.",
	}
	root.AddCommand(newSkillsAddCommand())
	return root
}

func newSkillsAddCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "add NAME",
		Short: "Install a skill the SDK ships into .agents/skills in the current folder, for your coding agent.",
		Long: "Install a skill the SDK ships into .agents/skills in the current folder, for your coding agent.\n\n" +
			"Run it at the root of your project.\n\n" +
			"A second run replaces the installed files with the ones of the installed SDK.",
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := args[0]
			if _, ok := skills.Skills[name]; !ok {
				return fail(fmt.Sprintf("The SDK ships no skill named %s.", pyfmt.Repr(name)),
					"Choose one of: "+joinNames(skills.Names())+".")
			}
			folder, outcome, err := skills.Install(name)
			if err != nil {
				return fail(fmt.Sprintf("Could not write the skill to %s: %v.", skills.SkillsDir, err))
			}
			entry := filepath.Join(folder, "SKILL.md")
			var message string
			switch outcome {
			case skills.Added:
				message = "Added " + entry
			case skills.Updated:
				message = "Updated " + entry
			default:
				message = entry + " is up to date"
			}
			done(message)
			return nil
		},
	}
}

func joinNames(names []string) string {
	out := ""
	for i, name := range names {
		if i > 0 {
			out += ", "
		}
		out += name
	}
	return out
}
