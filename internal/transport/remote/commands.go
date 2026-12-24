package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/retry"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionsclient"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/vibehttp"
)

// retryKind classifies a refused command.
type retryKind int

const (
	retryNone retryKind = iota
	// retryBusy applied nothing.
	retryBusy
	// retryUnknown may have applied the command.
	retryUnknown
	// retryStop ends the retries without an error: the caller recorded the answer itself.
	retryStop
)

// retryWithinBudget runs one idempotent command, retrying until it answers or the outcome budget is spent.
// Every attempt carries the same idempotency key, so the session replays a command it already took instead of
// applying it twice. classify names an HTTP error busy or unknown, or returns a typed refusal to raise. A
// Retry-After delays the next attempt. With retryLost, a lost connection is an unknown outcome and the budget
// bounds each attempt too; without it, both reach the caller as they are.
//
// It returns SessionBusyError only while every attempt was busy, which committed nothing, and the error
// outcomeUnknown returns otherwise. The delay doubles up to retryMaxSeconds, or waits out a longer Retry-After,
// as Python vibe_agents.sdk.transport.remote._retry_within_budget.
func retryWithinBudget(ctx context.Context, attempt func(context.Context) error, classify func(error) (retryKind, error),
	outcomeUnknown func() error, retryLost bool, busyWait time.Duration, deadline time.Time) error {
	delay := retryInitialSeconds
	var unknownErr error
	var busyCause error
	for {
		serverDelay := time.Duration(0)
		err := func() error {
			if !retryLost {
				return attempt(ctx)
			}
			attemptCtx, cancel := context.WithDeadline(ctx, deadline)
			defer cancel()
			return attempt(attemptCtx)
		}()
		if err == nil {
			return nil
		}
		var apiErr *vibehttp.APIResponseError
		if errors.As(err, &apiErr) {
			kind, refusal := classify(err)
			if refusal != nil {
				return refusal
			}
			if kind == retryStop {
				return nil
			}
			if kind == retryNone {
				return publicError(err)
			}
			serverDelay = time.Duration(apiErr.RetryAfter() * float64(time.Second))
			if kind == retryBusy {
				busyCause = err
			} else {
				unknownErr = err
			}
		} else if retryLost {
			unknownErr = err
		} else {
			return publicError(err)
		}
		remaining := time.Until(deadline)
		pause := time.Duration(min(max(delay, serverDelay.Seconds()), remaining.Seconds()) * float64(time.Second))
		// After an unknown outcome, that attempt may still commit, so the loop keeps the full budget.
		if busyCause != nil && unknownErr == nil && remaining-pause <= busyWait {
			return sessionBusy(busyCause)
		}
		if remaining-pause <= 0 {
			return outcomeUnknown()
		}
		if err := retry.Sleep(ctx, pause); err != nil {
			return err
		}
		delay = min(delay*2, retryMaxSeconds)
	}
}

// retryThrottledStart resends a session start the control plane throttled, once its Retry-After has passed.
func retryThrottledStart(ctx context.Context, attempt func() (*sessionsclient.StartAgentSessionResponse, error),
	deadline time.Time) (*sessionsclient.StartAgentSessionResponse, error) {
	for {
		started, err := attempt()
		if err == nil {
			return started, nil
		}
		var apiErr *vibehttp.APIResponseError
		if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusTooManyRequests || apiErr.RetryAfter() == 0 {
			return nil, err
		}
		delay := time.Duration(apiErr.RetryAfter() * float64(time.Second))
		if time.Now().Add(delay).After(deadline) {
			return nil, err
		}
		if err := retry.Sleep(ctx, delay); err != nil {
			return nil, err
		}
	}
}

// retryBusyWithinBudget retries a compare-and-set command only while the session answers a busy 429.
func retryBusyWithinBudget(ctx context.Context, attempt func(context.Context) error, commandID string, deadline time.Time) error {
	return retryWithinBudget(ctx, attempt, func(err error) (retryKind, error) {
		if isRetryableBusy(err) {
			return retryBusy, nil
		}
		return retryNone, nil
	}, func() error {
		return unconfirmed(fmt.Sprintf("command %s", commandID), commandID)
	}, false, 0, deadline)
}

// sessionBusy is the SessionBusyError of a busy answer.
func sessionBusy(err error) error {
	var apiErr *vibehttp.APIResponseError
	errors.As(err, &apiErr)
	message := "The Session is busy"
	if apiErr != nil {
		if detail := vibehttp.DetailMessage(apiErr.Detail); detail != "" {
			message = detail
		}
	}
	return agents.NewSessionBusyError(message, retryAfterOf(err))
}

func retryAfterOf(err error) time.Duration {
	var apiErr *vibehttp.APIResponseError
	if errors.As(err, &apiErr) {
		return time.Duration(apiErr.RetryAfter() * float64(time.Second))
	}
	return 0
}

// unconfirmed is the OutcomeUnknownError of a command the control plane did not confirm in time.
func unconfirmed(what, idempotencyKey string) error {
	return agents.NewOutcomeUnknownError(fmt.Sprintf("The Agents API did not confirm %s within %g seconds",
		what, OutcomeTimeoutSeconds), idempotencyKey)
}

// isRetryableBusy reports whether a 429 applied nothing and should clear shortly.
func isRetryableBusy(err error) bool {
	var apiErr *vibehttp.APIResponseError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusTooManyRequests {
		return false
	}
	if apiErr.Code() == "" {
		return true
	}
	return retryableBusyCodes[apiErr.Code()]
}

// isQuotaLimit reports whether a 429 is the session quota's, which reaches the caller as a RateLimitError.
func isQuotaLimit(err error) bool {
	var apiErr *vibehttp.APIResponseError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusTooManyRequests {
		return false
	}
	return quotaLimitCodes[apiErr.Code()]
}

// isIdempotencyConflict reports whether the control plane refused a reused idempotency key.
func isIdempotencyConflict(err error) bool {
	var apiErr *vibehttp.APIResponseError
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusConflict && apiErr.Code() == "idempotency_conflict"
}

// routeMissing reports whether the error says this control plane has no route for the request.
func routeMissing(err error) bool {
	status, detail := statusAndDetail(err)
	if status == 0 {
		return false
	}
	if status == http.StatusMethodNotAllowed {
		return true
	}
	return status == http.StatusNotFound && detail == "Not Found"
}

// statusAndDetail is the HTTP status and the detail of an error answer, from the client's error or from the
// SDK's APIStatusError it became; 0 and nil when neither.
func statusAndDetail(err error) (int, any) {
	var apiErr *vibehttp.APIResponseError
	if errors.As(err, &apiErr) {
		return apiErr.StatusCode, apiErr.Detail
	}
	var status *agents.APIStatusError
	if errors.As(err, &status) {
		return status.StatusCode, vibehttp.ResponseDetail(status.Body)
	}
	return 0, nil
}

// detailMessage is the human message of an error's detail, which is a string or a coded object.
func detailMessage(err error, fallback string) string {
	var apiErr *vibehttp.APIResponseError
	if !errors.As(err, &apiErr) {
		return fallback
	}
	if detail := vibehttp.DetailMessage(apiErr.Detail); detail != "" {
		return detail
	}
	return fallback
}

// refusalDetail is the detail of the control plane's own 422 refusal of a command's content, or "".
func refusalDetail(err error) string {
	var apiErr *vibehttp.APIResponseError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnprocessableEntity {
		return ""
	}
	if text, ok := apiErr.Detail.(string); ok {
		return text
	}
	return ""
}

// sendMessageOutcomeUnknown reports whether an answer may hide a commit.
func sendMessageOutcomeUnknown(err error) bool {
	if uploadAdmissionRefusal(err) != nil {
		return false
	}
	var apiErr *vibehttp.APIResponseError
	if !errors.As(err, &apiErr) {
		return false
	}
	if sendMessageUnknownOutcomeStatuses[apiErr.StatusCode] {
		return true
	}
	// A gateway answers 502 when the control plane died mid-request, which may hide a commit. The control
	// plane's own 502 carries a detail and repeats for the same request.
	return apiErr.StatusCode == http.StatusBadGateway && apiErr.Detail == nil
}

// encryptionRefusal types content refused for its encryption.
func encryptionRefusal(err error) error {
	var apiErr *vibehttp.APIResponseError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnprocessableEntity {
		return nil
	}
	switch apiErr.Code() {
	case "encryption_mismatch":
		return &agents.SessionEncryptionMismatchError{AgentsError: agents.AgentsError{Message: detailMessage(err,
			"The request is not in the encryption form of its Session")}}
	case "encryption_required":
		return &agents.SessionEncryptionRequiredError{AgentsError: agents.AgentsError{Message: detailMessage(err,
			"The Agents API takes content only in encrypted sessions")}}
	}
	return nil
}

// uploadAdmissionRefusal types an upload refusal at message admission, which applied nothing.
func uploadAdmissionRefusal(err error) error {
	var apiErr *vibehttp.APIResponseError
	if !errors.As(err, &apiErr) || apiErr.Code() == "" {
		return nil
	}
	if apiErr.StatusCode == http.StatusServiceUnavailable && apiErr.Code() == "upload_storage_unavailable" {
		return sessionBusy(err)
	}
	if apiErr.StatusCode != http.StatusUnprocessableEntity {
		return nil
	}
	return agents.NewSessionMessageRejectedError(detailMessage(err, "The Session rejected the message"),
		apiErr.Code(), "")
}

// messageRejection types the control plane's own refusal of a rejected or too large message.
func messageRejection(err error) error {
	if refusal := encryptionRefusal(err); refusal != nil {
		return refusal
	}
	if refusal := uploadAdmissionRefusal(err); refusal != nil {
		return refusal
	}
	if detail := refusalDetail(err); detail != "" || isStringDetail(err) {
		message := detail
		if message == "" {
			message = "The Session rejected the message"
		}
		return agents.NewSessionMessageRejectedError(message, "", "")
	}
	return nil
}

// isStringDetail reports whether the error's detail is a string (possibly empty).
func isStringDetail(err error) bool {
	var apiErr *vibehttp.APIResponseError
	if !errors.As(err, &apiErr) {
		return false
	}
	_, ok := apiErr.Detail.(string)
	return ok && apiErr.StatusCode == http.StatusUnprocessableEntity
}

// sendMessageRefusal is the typed session error for a send_message refusal.
func sendMessageRefusal(err error, idempotencyKey string) error {
	var apiErr *vibehttp.APIResponseError
	if !errors.As(err, &apiErr) {
		return nil
	}
	if isQuotaLimit(err) {
		return nil
	}
	switch apiErr.StatusCode {
	case http.StatusTooManyRequests:
		// Applied nothing, but the code says waiting does not clear it.
		return sessionBusy(err)
	case http.StatusGone:
		return agents.NewSessionTerminatedError(detailMessage(err, "The Session accepts no commands"))
	case http.StatusNotImplemented:
		return agents.NewUnsupportedSessionProcedureError("app_server/session/message/send", "vibe_agents",
			detailMessage(err, "the Session cannot serve send_message"))
	case http.StatusNotFound:
		if apiErr.Detail == "Not Found" {
			return agents.NewUnsupportedSessionProcedureError("app_server/session/message/send", "vibe_agents",
				"the control plane predates send_message; upgrade it")
		}
	}
	if rejection := messageRejection(err); rejection != nil {
		return rejection
	}
	if isIdempotencyConflict(err) {
		return agents.NewSessionIdempotencyConflictError(idempotencyKey)
	}
	return nil
}

// instructionsRefusal is the typed session error for an instructions change the control plane refused.
func instructionsRefusal(err error, method, idempotencyKey string) error {
	var apiErr *vibehttp.APIResponseError
	if !errors.As(err, &apiErr) {
		return nil
	}
	switch apiErr.StatusCode {
	case http.StatusTooManyRequests:
		return sessionBusy(err)
	case http.StatusUnprocessableEntity:
		if apiErr.Code() == "instructions_unsupported" {
			return agents.NewUnsupportedSessionProcedureError(method, "vibe_agents",
				detailMessage(err, "the agent's Agents SDK predates instructions"))
		}
		if apiErr.Code() == "instructions_rejected" {
			return agents.NewSessionInstructionsRejectedError(detailMessage(err,
				"The Session refused the instructions"), apiErr.Code())
		}
		if detail, ok := apiErr.Detail.(string); ok {
			if detail == "" {
				detail = "The Session refused the instructions"
			}
			return agents.NewSessionInstructionsRejectedError(detail, "")
		}
	case http.StatusNotImplemented:
		return agents.NewUnsupportedSessionProcedureError(method, "vibe_agents",
			detailMessage(err, "the Session cannot serve instructions"))
	case http.StatusNotFound:
		if apiErr.Detail == "Not Found" {
			return agents.NewUnsupportedSessionProcedureError(method, "vibe_agents",
				"the control plane predates instructions; upgrade it")
		}
	}
	if isIdempotencyConflict(err) {
		return agents.NewSessionIdempotencyConflictError(idempotencyKey)
	}
	return nil
}

// turnStartRefusal is the typed session error for a Turn start the control plane refused.
func turnStartRefusal(err error, idempotencyKey string) error {
	if isQuotaLimit(err) {
		return nil
	}
	var apiErr *vibehttp.APIResponseError
	if !errors.As(err, &apiErr) {
		return nil
	}
	if apiErr.StatusCode == http.StatusTooManyRequests && !isRetryableBusy(err) {
		return sessionBusy(err)
	}
	if isIdempotencyConflict(err) {
		return agents.NewSessionIdempotencyConflictError(idempotencyKey)
	}
	if apiErr.StatusCode == http.StatusConflict && apiErr.Code() == "turn_active" {
		active, _ := apiErr.Detail.(map[string]any)["active_turn_id"].(string)
		if active == "" {
			return agents.NewSessionMessageRejectedError(fmt.Sprintf(
				"The Session refused the start with idempotency key %s while a Turn ran, and still refuses that "+
					"key with no Turn running; start the Turn again with a new key", pyfmt.Repr(idempotencyKey)), "", "")
		}
		return &turnActiveError{activeTurnID: active, message: detailMessage(err, "A Turn is already running")}
	}
	return messageRejection(err)
}

// turnActiveError is a start the Session refused because a Turn runs; the caller turns it into a Busy record.
type turnActiveError struct {
	activeTurnID string
	message      string
}

func (e *turnActiveError) Error() string { return e.message }

// turnConflict types the 409 of a steer or interrupt route: the expected Turn is not the active Turn.
func turnConflict(err error) error {
	var apiErr *vibehttp.APIResponseError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusConflict {
		return nil
	}
	return &turnConflictError{message: detailMessage(err, "The expected Turn is not the active Turn")}
}

// turnConflictError is a steer or interrupt that named a Turn which is not the active one; the caller turns it
// into a TurnConflict record.
type turnConflictError struct {
	message string
}

func (e *turnConflictError) Error() string { return e.message }

// turnSteerRefusal types a steer refusal.
func turnSteerRefusal(err error, idempotencyKey string) error {
	if isIdempotencyConflict(err) {
		return agents.NewSessionIdempotencyConflictError(idempotencyKey)
	}
	if conflict := turnConflict(err); conflict != nil {
		return conflict
	}
	return messageRejection(err)
}

// commandRefusal is the typed error for a command the control plane refused outright.
func commandRefusal(err error, method string) error {
	if refusal := encryptionRefusal(err); refusal != nil {
		return refusal
	}
	var apiErr *vibehttp.APIResponseError
	if !errors.As(err, &apiErr) {
		return nil
	}
	if apiErr.StatusCode == http.StatusForbidden && apiErr.Code() == "child_session_command_refused" {
		return agents.NewUnsupportedSessionProcedureError(method, "vibe_agents",
			"a subagent's session takes no client command: message or steer its parent")
	}
	if apiErr.StatusCode == http.StatusGone && isCommandProcedure(method) {
		return agents.NewSessionTerminatedError(detailMessage(err, "The Session accepts no commands"))
	}
	return nil
}

// callbackRefusal is the error for an answer the control plane refused (Python _callback_refusal): settled for
// a callback no longer open, rejected for an answer the Session refused.
func callbackRefusal(err error, callbackID string) error {
	var apiErr *vibehttp.APIResponseError
	if !errors.As(err, &apiErr) {
		return nil
	}
	if apiErr.StatusCode == http.StatusGone ||
		(apiErr.StatusCode == http.StatusNotFound && !routeMissing(err)) {
		return agents.NewSessionCallbackSettledError(fmt.Sprintf("Callback %s is no longer open: %s", callbackID,
			detailMessage(err, "its Session ended")))
	}
	if detail := refusalDetail(err); detail != "" || isStringDetail(err) {
		message := detail
		if message == "" {
			message = "it does not fit the callback"
		}
		return agents.NewSessionCallbackRejectedError(fmt.Sprintf("The Session refused the answer to callback %s: %s",
			callbackID, message))
	}
	return nil
}

// isCommandProcedure reports whether method is a command on a session.
func isCommandProcedure(method string) bool {
	switch method {
	case "app_server/session/message/send", "app_server/session/instructions/upsert",
		"app_server/session/instructions/delete", "app_server/session/turn/start", "app_server/session/turn/steer",
		"app_server/session/turn/interrupt", "app_server/session/cancel", "app_server/session/callback/result":
		return true
	}
	return false
}

// refusesInitialTurnField reports whether a 422 refuses the initial_turn field itself.
func refusesInitialTurnField(err error) bool {
	var apiErr *vibehttp.APIResponseError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnprocessableEntity {
		return false
	}
	items, ok := apiErr.Detail.([]any)
	if !ok {
		return false
	}
	for _, item := range items {
		object, ok := item.(map[string]any)
		if !ok || object["type"] != "extra_forbidden" {
			continue
		}
		loc, _ := object["loc"].([]any)
		if len(loc) == 3 && loc[0] == "body" && loc[1] == "initial_turn" {
			return true
		}
	}
	return false
}

// encodeJSON encodes value as compact JSON.
func encodeJSON(value any) string {
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

// isUUID reports whether s reads as a UUID.
func isUUID(s string) bool {
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return false
	}
	for i, r := range s {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			continue
		}
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
			return false
		}
	}
	return true
}
