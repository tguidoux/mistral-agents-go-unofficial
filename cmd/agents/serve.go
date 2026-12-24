package main

import (
	"errors"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app"
	worker "github.com/tguidoux/mistral-agents-go-unofficial/internal/app/workerrunner"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// noDefaultHelp is shared by `agents serve` and `agents deploy`, so their public option cannot drift apart.
const noDefaultHelp = "Experimental: publish a version that the agent name does not resolve to. The name keeps its " +
	"current default version; this version is reached only by the agent_id the command prints, by callers who may " +
	"update the workspace's agents. It runs on its own, and stays open until `agents shutdown --agent-id`."

func newServeCommand() *cobra.Command {
	var name string
	var sendConfig bool
	var allowUnsupported []string
	var noDefault bool
	cmd := &cobra.Command{
		Use:   "serve [PATH]",
		Short: "Run the agent on your machine, register it in your workspace, and print a link to trigger it.",
		Long:  "Run the agent on your machine, register it in your workspace, and print a link to trigger it.",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path := "."
			if len(args) > 0 {
				path = args[0]
			}
			return runServe(cmd, path, name, sendConfig, allowUnsupported, noDefault)
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "Agent name (overrides the agent's defined name).")
	cmd.Flags().BoolVar(&sendConfig, "send-config", lookupEnvBool("AGENTS_SDK_SERVE_SEND_CONFIG", true),
		"Send the agent's configuration to Mistral, as `agents deploy` does.")
	cmd.Flags().StringArrayVar(&allowUnsupported, "allow-unsupported-settings", nil,
		"Let the control plane drop this setting if it does not support it, for this run only.")
	cmd.Flags().BoolVar(&noDefault, "no-default", false, noDefaultHelp)
	return cmd
}

func lookupEnvBool(name string, fallback bool) bool {
	switch os.Getenv(name) {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	}
	return fallback
}

func runServe(cmd *cobra.Command, path, name string, sendConfig bool, allowUnsupported []string, noDefault bool) error {
	loaded, err := loadWorkerApp(cmd, path, "agents serve")
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	agent, err := projectAgent(loaded)
	if err != nil {
		return fail("Cannot serve agent: " + err.Error())
	}
	// The first Ctrl+C or SIGTERM stops the worker, which lets running tool calls finish within its grace time.
	err = worker.Serve(ctx, agent, worker.ServeOptions{Name: name, SendConfig: sendConfig,
		AllowUnsupportedSettings: allowUnsupported, NonDefault: noDefault}, func(ready worker.Ready) {
		printServeBanner(cmd, ready)
	})
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		if errors.Is(err, worker.ErrNotAvailable) {
			return fail("Cannot serve agent: the Temporal worker is not available in this build. Run the agent's " +
				"Sessions locally with `agents app-server`, or `agents chat`.")
		}
		return fail("Cannot serve agent: " + err.Error())
	}
	return nil
}

// loadWorkerApp checks the worker environment, then loads the project's agent.
func loadWorkerApp(cmd *cobra.Command, path, command string) (*app.AgentApp, error) {
	loaded, err := app.LoadWorkerApp(cmd.Context(), nil, path, newLoader())
	if err != nil {
		var preflight *app.PreflightError
		if errors.As(err, &preflight) {
			lines := []string{fmt.Sprintf("Cannot start `%s`:", command)}
			for _, issue := range preflight.Issues {
				lines = append(lines, "  - "+issue)
			}
			return nil, fail(lines...)
		}
		return nil, fail(err.Error())
	}
	// The worker serves the agent the project describes; its binary is not run again.
	loaded.Close()
	return loaded, nil
}

// projectAgent is the agent a loaded project serves: a handle on the project's own app server.
func projectAgent(loaded *app.AgentApp) (*agents.Agent, error) {
	agent, err := agents.New(loaded.Description.Model, agents.WithName(loaded.Name))
	if err != nil {
		return nil, err
	}
	return agent, nil
}

// printServeBanner tells the user the agent is serving and how to reach it.
func printServeBanner(cmd *cobra.Command, ready worker.Ready) {
	if !ready.IsDefault {
		cmd.Printf("\n✓ Agent %s, version %s, is serving on %s\n", ready.AgentName, ready.AgentID, ready.DeploymentName)
		printTryThisVersion(cmd, ready.AgentName, ready.AgentID, ready.DebugURL)
		cmd.Println("Press Ctrl+C to stop.")
		cmd.Println()
		return
	}
	cmd.Printf("\n✓ Agent %s is serving on %s\n\n", ready.AgentName, ready.DeploymentName)
	printTryTheAgent(cmd, stringPointer(ready.ChatURL))
	printInboundTriggers(cmd, ready.Triggers, ready.DeclaredInboundIDs)
	if ready.DebugURL != "" {
		cmd.Printf("  Debug:  %s\n", ready.DebugURL)
		cmd.Println()
	}
	cmd.Println("Press Ctrl+C to stop.")
	cmd.Println()
}

func stringPointer(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

// printInboundTriggers lists the trigger of each inbound, and warns about one that has none.
func printInboundTriggers(cmd *cobra.Command, triggers []worker.Trigger, declaredIDs []string) {
	listed := map[string]bool{}
	for _, trigger := range triggers {
		listed[trigger.InboundID] = true
	}
	for _, inboundID := range declaredIDs {
		if !listed[inboundID] {
			cmd.PrintErrf("Warning: the control plane registered no trigger for inbound %s, so it gets no event.\n",
				pyfmt.Repr(inboundID))
		}
	}
	if len(triggers) == 0 {
		return
	}
	cmd.Println("  Inbounds:")
	for _, trigger := range triggers {
		if trigger.TriggerID == nil {
			cmd.PrintErrf("Warning: inbound %s has no trigger, so it gets no event. The control plane keeps trying to "+
				"create it; if it never does, serve or deploy again with a user API key.\n", pyfmt.Repr(trigger.InboundID))
			cmd.Printf("  • %s: no trigger\n", trigger.InboundID)
		} else {
			cmd.Printf("  • %s: trigger %s\n", trigger.InboundID, *trigger.TriggerID)
		}
		if trigger.WebhookURL != nil {
			cmd.Printf("    Send the webhook's events to %s\n", *trigger.WebhookURL)
		}
	}
	cmd.Println()
}
