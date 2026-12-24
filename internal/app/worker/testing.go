package worker

import (
	"context"

	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/workflow"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// Testing seams: the Workflow and the activities under names a test can register on a Temporal test environment.

// SessionWorkflow is the Session Workflow, for a test that registers it under its own name.
func SessionWorkflow(ctx workflow.Context, params sessionworkflow.SessionWorkflowStartInput) (sessionworkflow.SessionWorkflowOutput, error) {
	return sessionWorkflow(ctx, params)
}

// NewActivitiesForTest binds the activities to options for a test environment.
func NewActivitiesForTest(options Options) *activities { return newActivities(options) }

// RegisterActivitiesForTest registers the activities on a test environment under their wire names.
func RegisterActivitiesForTest(env ActivityRegistrar, options Options) {
	RegisterActivities(env, newActivities(options))
}

// PublicFinalMessage is what a Session that ended says to the people of its channel (Python public_final_message).
func PublicFinalMessage(reason string, endCause *string) string {
	return publicFinalMessage(reason, endCause)
}

// RunWithClientForTest serves on temporalClient, as Run does after it dials.
func RunWithClientForTest(ctx context.Context, temporalClient client.Client, opts Options) error {
	return runWithClient(ctx, temporalClient, opts)
}

// ContinueAsNewInputForTest is the next run's start input the Session Workflow builds when it continues as new.
func ContinueAsNewInputForTest(params sessionworkflow.SessionWorkflowStartInput, carried []byte) (
	sessionworkflow.SessionWorkflowStartInput, error) {
	return continueAsNewInput(params, carried)
}

// WithCompletionIdentityForTest makes the worker read its settings from getenv and the customer's completion
// headers through reader.
func WithCompletionIdentityForTest(options Options, getenv func(string) string, reader *CompletionHeadersReader) Options {
	options.getenv, options.completionHeaders = getenv, reader
	return options
}

// RegisterActivitiesWithEnvForTest registers the activities with options reading their settings from getenv.
func RegisterActivitiesWithEnvForTest(env ActivityRegistrar, options Options, getenv func(string) string) {
	options.getenv = getenv
	RegisterActivities(env, newActivities(options))
}

// SealFailureForTest is the failure a sealed activity raises for err (Python _sealed_failure).
func SealFailureForTest(err error) error { return sealFailure(err) }

// OpenFailureForTest is the activity failure the Workflow reads, with its sealed failure opened (Python
// _opened_failure).
func OpenFailureForTest(err error) error { return openedFailure(err) }

// ScheduledArgumentBytesForTest is the size the arguments take once sealed (Python scheduled_argument_bytes).
func ScheduledArgumentBytesForTest(sealed bool, args ...any) int {
	return scheduledArgumentBytes(sealed, args...)
}
