package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app"
)

func newAppServerCommand() *cobra.Command {
	var sessionSocket, environmentSocket string
	cmd := &cobra.Command{
		Use:   "app-server [PATH]",
		Short: "Experimental: serve the agent's Sessions to another local process, with no worker or control plane.",
		Long: "Experimental: serve the agent's Sessions to another local process, with no worker or control plane.\n\n" +
			"The Sessions are served as JSON-RPC 2.0 on the session socket.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path := "."
			if len(args) > 0 {
				path = args[0]
			}
			// No spinner: stdout carries the one ready line a parent process reads.
			loaded, err := newLoader().Load(cmd.Context(), path)
			if err != nil {
				return fail(err.Error())
			}
			// The project's agent is described; its binary is not run again.
			loaded.Close()
			agent, err := projectAgent(loaded)
			if err != nil {
				return fail("Cannot serve agent: " + err.Error())
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return app.ServeApp(ctx, agent, sessionSocket, environmentSocket, func(ready app.AppServerReady) {
				encoded, _ := json.Marshal(ready)
				fmt.Println(string(encoded))
			})
		},
	}
	cmd.Flags().StringVar(&sessionSocket, "session-socket", "agent-sessions.sock",
		"Unix socket to serve the agent's Sessions on, as JSON-RPC.")
	cmd.Flags().StringVar(&environmentSocket, "environment-socket", "",
		"Unix socket of an environment you serve; the agent's commands and file reads run there.")
	return cmd
}
