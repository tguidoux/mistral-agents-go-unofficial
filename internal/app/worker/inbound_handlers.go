package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.temporal.io/sdk/temporal"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// This file mirrors Python mistralai.vibe_agents.sdk.app.worker.inbound_handlers: the agent's inbound handlers run
// on its worker, one activity per event, never in Workflow code. The inbounds themselves are the channels package's
// (agents/experimental/channels); a host adapts them to InboundHandlers (internal/channels/workerchannels).

// The handler activity's names and limits (Python INBOUND_HANDLER_ACTIVITY_NAME, INBOUND_HANDLER_TIMEOUT,
// INBOUND_HANDLER_ATTEMPTS).
const (
	InboundHandlerActivityName = "agents_sdk_run_inbound_handler"
	InboundHandlerTimeout      = 20 * time.Second
	InboundHandlerAttempts     = 3
)

// InboundHandlerRequest is the input of the handler activity (Python InboundHandlerInput).
type InboundHandlerRequest struct {
	WorkflowName  string                               `json:"workflow_name"`
	Delivery      sessionworkflow.InboundEventDelivery `json:"delivery"`
	State         map[string]any                       `json:"state"`
	StartsSession bool                                 `json:"starts_session"`
}

// InboundHandlerOutcome is what a handler did with one event (Python InboundOutcome): the prompt it sent, or nil
// when it dropped the event, the context it sent with it, and the state it left, or nil when it left it unchanged.
type InboundHandlerOutcome struct {
	Prompt  *string        `json:"prompt"`
	Context *string        `json:"context"`
	State   map[string]any `json:"state"`
}

// InboundHandlers runs the handlers of an agent's inbounds (Python the inbound registry and
// run_inbound_handler_activity). RunHandler returns an *InboundEventRefusedError for a failure no retry fixes, such
// as a handler that broke the handler contract; any other error is retried.
type InboundHandlers interface {
	// InboundIDs are the ids of the agent's inbounds.
	InboundIDs() []string
	// RunHandler runs the handler of the inbound the event is for.
	RunHandler(ctx context.Context, request InboundHandlerRequest) (InboundHandlerOutcome, error)
}

// InboundEventRefusedError is a failure of a handler no retry fixes (Python the INBOUND_EVENT_REFUSED
// ApplicationError).
type InboundEventRefusedError struct{ Message string }

func (e *InboundEventRefusedError) Error() string { return e.Message }

// runInboundHandler runs a handler as the activity does: a refusal is not retried.
func runInboundHandler(ctx context.Context, handlers InboundHandlers, request InboundHandlerRequest) (InboundHandlerOutcome, error) {
	if handlers == nil {
		return InboundHandlerOutcome{}, temporal.NewApplicationErrorWithOptions(
			fmt.Sprintf("This worker has no inbound '%s' for '%s'", request.Delivery.InboundID, request.WorkflowName),
			sessionworkflow.InboundEventRefusedErrorType, temporal.ApplicationErrorOptions{NonRetryable: true})
	}
	outcome, err := handlers.RunHandler(ctx, request)
	var refused *InboundEventRefusedError
	if errors.As(err, &refused) {
		return InboundHandlerOutcome{}, temporal.NewApplicationErrorWithOptions(refused.Message,
			sessionworkflow.InboundEventRefusedErrorType, temporal.ApplicationErrorOptions{NonRetryable: true})
	}
	return outcome, err
}

// inboundHandlerFailed is the failure of a deliver_inbound_event Update whose handler failed (Python
// inbound_handler_failed).
func inboundHandlerFailed() error {
	return temporal.NewApplicationErrorWithOptions(sessionworkflow.InboundHandlerFailed,
		sessionworkflow.InboundHandlerFailedErrorType, temporal.ApplicationErrorOptions{NonRetryable: true})
}

// inboundNotDeclared is the refusal of an event for an inbound the agent does not declare (Python
// inbound_not_declared).
func inboundNotDeclared() error {
	return temporal.NewApplicationErrorWithOptions(sessionworkflow.InboundNotDeclared,
		sessionworkflow.InboundEventRefusedErrorType, temporal.ApplicationErrorOptions{NonRetryable: true})
}

// refuseHandledEvent refuses an event the Workflow already handled (Python refuse_handled_event).
func refuseHandledEvent(known string) error {
	switch known {
	case KnownFailed:
		return inboundHandlerFailed()
	case KnownHandled:
		return temporal.NewApplicationErrorWithOptions(sessionworkflow.InboundEventAlreadyHandled,
			sessionworkflow.InboundEventRefusedErrorType, temporal.ApplicationErrorOptions{NonRetryable: true})
	}
	return nil
}

// commandUpdateRefused is the refusal of an Update for reason (Python command_update_refused).
func commandUpdateRefused(reason string) error {
	return temporal.NewApplicationErrorWithOptions(reason, sessionworkflow.CommandUpdateRefusedErrorType,
		temporal.ApplicationErrorOptions{NonRetryable: true})
}

// InboundHandlerFailureResult is what a handler that failed did to its event, read along the failure's causes
// (Python inbound_handler_failure_result): "event_refused", "timeout" or "handler_error".
func InboundHandlerFailureResult(err error) string {
	for cause := err; cause != nil; cause = errors.Unwrap(cause) {
		var app *temporal.ApplicationError
		if errors.As(cause, &app) && app.Type() == sessionworkflow.InboundEventRefusedErrorType {
			return "event_refused"
		}
		var timeout *temporal.TimeoutError
		if errors.As(cause, &timeout) {
			return "timeout"
		}
	}
	return "handler_error"
}

// The limits of what a Session saves and takes (Python MAX_VALUE_BYTES and DEFAULT_SESSION_INTAKE_LIMITS).
const (
	maxValueBytes      = 64 * 1024
	pendingIntakeBytes = 1024 * 1024
)

// InboundTooLarge is why a Session cannot save the state the handler left or take its prompt, or "" when it can
// (Python channels_local.too_large).
func InboundTooLarge(outcome InboundHandlerOutcome) string {
	if outcome.State != nil {
		if size := pythonJSONSize(outcome.State); size > maxValueBytes {
			return fmt.Sprintf("the handler left a ctx.state of %d bytes, over the %d bytes a session saves: a "+
				"served agent drops the event", size, maxValueBytes)
		}
	}
	if outcome.Prompt == nil {
		return ""
	}
	size := pythonJSONSize(*outcome.Prompt)
	if outcome.Context != nil {
		size += pythonJSONSize(*outcome.Context)
	}
	if size <= pendingIntakeBytes {
		return ""
	}
	return fmt.Sprintf("the handler sent a prompt of %d bytes, over the %d bytes a session takes in one message: a "+
		"served agent drops the event", size, pendingIntakeBytes)
}

// pythonJSONSize is the UTF-8 size of json.dumps(value, separators=(",", ":"), ensure_ascii=False) (Python
// stateful._json_size).
func pythonJSONSize(value any) int {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return 0
	}
	encoded := strings.TrimSuffix(buffer.String(), "\n")
	// Go escapes U+2028 and U+2029, which Python writes as they are.
	encoded = strings.ReplaceAll(strings.ReplaceAll(encoded, `\u2028`, "\u2028"), `\u2029`, "\u2029")
	return len(encoded)
}
