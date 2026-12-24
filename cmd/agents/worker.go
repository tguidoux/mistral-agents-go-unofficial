package main

import (
	"errors"

	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	worker "github.com/tguidoux/mistral-agents-go-unofficial/internal/app/workerrunner"
)

// newRunWorkerCommand is hidden from `agents --help`: the command is the CMD of an `agents deploy` image, not
// something to run by hand. Run an agent with `agents serve` or `agents deploy`.
func newRunWorkerCommand() *cobra.Command {
	return &cobra.Command{
		Use:    "run-worker [PATH]",
		Short:  "Run the agent's worker only, without registering it. Use this as the Dockerfile CMD for `agents deploy`.",
		Hidden: true,
		Args:   cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			path := "."
			if len(args) > 0 {
				path = args[0]
			}
			loaded, err := loadWorkerApp(cmd, path, "agents run-worker")
			if err != nil {
				return err
			}
			agent, err := projectAgent(loaded)
			if err != nil {
				return fail("Cannot run the worker: " + err.Error())
			}
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			if err := worker.RunWorker(ctx, agent); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				if errors.Is(err, worker.ErrNotAvailable) {
					return fail("Cannot run the worker: the Temporal worker is not available in this build.")
				}
				return fail("Cannot run the worker: " + err.Error())
			}
			return nil
		},
	}
}

// newRunSharedWorkerCommand is run by the platform; an author never does, so it stays out of the help.
func newRunSharedWorkerCommand() *cobra.Command {
	return &cobra.Command{
		Use:    "run-shared-worker",
		Short:  "Run the platform's shared worker, which serves the agents the control plane runs without building them.",
		Hidden: true,
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			if err := worker.RunSharedWorker(ctx); err != nil {
				if ctx.Err() != nil {
					return nil
				}
				if errors.Is(err, worker.ErrNotAvailable) {
					return fail("Cannot run the shared worker: the Temporal worker is not available in this build.")
				}
				return fail("Cannot run the shared worker: " + err.Error())
			}
			return nil
		},
	}
}
