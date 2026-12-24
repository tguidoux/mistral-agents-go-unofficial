package remote

import (
	"context"
	"errors"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/vibehttp"
)

// The retry budgets of the transport (Python remote.py, module level).
const (
	// OutcomeTimeoutSeconds bounds send_message retries of an unknown outcome or a busy Session.
	OutcomeTimeoutSeconds = 30.0
	// StreamReconnectBudgetSeconds is how long the event reader keeps reconnecting a dropped stream.
	StreamReconnectBudgetSeconds = 60.0
	// DefaultStartupTimeoutSeconds is how long a session start waits for the session to be ready.
	DefaultStartupTimeoutSeconds = 120.0

	retryInitialSeconds    = 0.05
	retryMaxSeconds        = 0.5
	streamReconnectInitial = 500 * time.Millisecond
	streamReconnectMax     = 5 * time.Second
	startPollMinSeconds    = 0.25
	startPollMaxSeconds    = 1.0
)

// retryableBusyCodes are the detail codes of a 429 that applied nothing and clears on its own.
var retryableBusyCodes = map[string]bool{"session_busy": true, "intake_overloaded": true, "session_continuing": true}

// quotaLimitCodes are the detail codes of the session quota's 429, raised as a RateLimitError and not retried.
var quotaLimitCodes = map[string]bool{"user_concurrent_limit": true}

// sendMessageUnknownOutcomeStatuses are the statuses that may hide a commit.
var sendMessageUnknownOutcomeStatuses = map[int]bool{500: true, 503: true, 504: true}

// publicError maps an HTTP error of the control plane to the SDK's error of the same meaning (Python
// as_agents_error): an error status becomes an APIStatusError of its status class, a timeout an APITimeoutError,
// and another transport error an APIConnectionError.
func publicError(err error) error {
	if err == nil {
		return nil
	}
	var apiErr *vibehttp.APIResponseError
	if errors.As(err, &apiErr) {
		return agents.NewAPIStatusError(apiErr.Error(), apiErr.StatusCode, apiErr.Header, apiErr.Body)
	}
	var timeout *vibehttp.TimeoutError
	if errors.As(err, &timeout) {
		return agents.NewAPITimeoutError(err.Error(), err)
	}
	var transport *vibehttp.TransportError
	if errors.As(err, &transport) {
		return agents.NewAPIConnectionError(err.Error(), err)
	}
	// The SDK's own errors and the caller's context pass as they are; anything else, such as an answer that
	// does not read, is wrapped so errors.Is(err, agents.ErrAgents) holds (Python as_agents_error).
	if errors.Is(err, agents.ErrAgents) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return &agents.AgentsError{Message: err.Error(), Err: err}
}
