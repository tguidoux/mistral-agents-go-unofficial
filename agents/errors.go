package agents

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tguidoux/mistralai-agents-go/internal/pyfmt"
)

// The SDK's errors mirror the Python exception hierarchy of vibe_agents.sdk.authoring.errors.
//
// Each Python class is a Go struct that embeds its parent class. Unwrap returns the embedded parent, so
// errors.As(err, &parent) matches a subclass like `except Parent:` does in Python, and errors.Is(err, ErrAgents)
// matches every error of the SDK like `except agents.AgentsError:`. The base classes with subclasses also have a
// sentinel (ErrSdk, ErrUnsupportedAgentFeature, ErrOutcomeUnknown, ErrObservationLost, ErrAPIStatus,
// ErrAPIConnection) for errors.Is.

// Sentinels for errors.Is, one per Python base class.
var (
	// ErrAgents matches every error the SDK returns (Python AgentsError).
	ErrAgents = errors.New("agents error")
	// ErrSdk matches a call the SDK refuses (Python SdkError) and its subclasses.
	ErrSdk = errors.New("agents: refused call")
	// ErrUnsupportedAgentFeature matches UnsupportedAgentFeatureError and LegacySessionError.
	ErrUnsupportedAgentFeature = errors.New("agents: unsupported agent feature")
	// ErrOutcomeUnknown matches OutcomeUnknownError and SessionStartupTimeoutError.
	ErrOutcomeUnknown = errors.New("agents: outcome unknown")
	// ErrObservationLost matches ObservationLost.
	ErrObservationLost = errors.New("agents: observation lost")
	// ErrAPIStatus matches APIStatusError and its subclasses.
	ErrAPIStatus = errors.New("agents: API status error")
	// ErrAPIConnection matches APIConnectionError and APITimeoutError.
	ErrAPIConnection = errors.New("agents: API connection error")
)

// AgentsError is the base of the errors the SDK returns.
type AgentsError struct {
	// Message is the error text, the Python str(error).
	Message string
	// Err is the error that caused this one, the Python __cause__, or nil.
	Err error
}

// NewAgentsError returns an AgentsError with message.
func NewAgentsError(message string) *AgentsError { return &AgentsError{Message: message} }

func (e *AgentsError) Error() string { return e.Message }

// Unwrap returns the cause.
func (e *AgentsError) Unwrap() error { return e.Err }

// Is matches ErrAgents.
func (e *AgentsError) Is(target error) bool { return target == ErrAgents }

// SdkError is a call the SDK refuses, such as one with a wrong argument value or one on a local runtime that has
// closed.
type SdkError struct{ AgentsError }

// NewSdkError returns an SdkError with message.
func NewSdkError(message string) *SdkError { return &SdkError{AgentsError{Message: message}} }

func sdkErrorf(format string, args ...any) *SdkError {
	return NewSdkError(fmt.Sprintf(format, args...))
}

func (e *SdkError) Unwrap() error        { return &e.AgentsError }
func (e *SdkError) Is(target error) bool { return target == ErrSdk }

// InvalidCursorError is an `after` cursor that is not a position of the session it reads.
type InvalidCursorError struct {
	SdkError
	// Cursor is the cursor passed, or a record's cursor for a record; nil when none was.
	Cursor *string
}

// NewInvalidCursorError returns an InvalidCursorError.
func NewInvalidCursorError(message string, cursor *string) *InvalidCursorError {
	return &InvalidCursorError{SdkError: *NewSdkError(message), Cursor: cursor}
}

func (e *InvalidCursorError) Unwrap() error { return &e.SdkError }

// UnsupportedAgentFeatureError is a feature that where the agent runs does not support.
type UnsupportedAgentFeatureError struct {
	SdkError
	// Feature is the feature that is not supported.
	Feature string
	// Reason is why it is not supported.
	Reason string
}

// NewUnsupportedAgentFeatureError returns an UnsupportedAgentFeatureError for feature.
func NewUnsupportedAgentFeatureError(feature, reason string) *UnsupportedAgentFeatureError {
	return &UnsupportedAgentFeatureError{
		SdkError: *sdkErrorf("Unsupported Agents SDK feature %s: %s", pyfmt.Repr(feature), reason),
		Feature:  feature,
		Reason:   reason,
	}
}

func (e *UnsupportedAgentFeatureError) Unwrap() error { return &e.SdkError }
func (e *UnsupportedAgentFeatureError) Is(target error) bool {
	return target == ErrUnsupportedAgentFeature
}

// LegacySessionError is a session an older version of the platform created, which this SDK cannot open.
type LegacySessionError struct {
	UnsupportedAgentFeatureError
	// SessionID is the ID of the session.
	SessionID string
}

// NewLegacySessionError returns a LegacySessionError for sessionID.
func NewLegacySessionError(sessionID string) *LegacySessionError {
	return &LegacySessionError{
		UnsupportedAgentFeatureError: UnsupportedAgentFeatureError{
			SdkError: *sdkErrorf(
				"Session %s uses the legacy task protocol. This SDK reads Session v1 sessions only. "+
					"Start a new session.", sessionID),
			Feature: "legacy task protocol",
			Reason:  "this SDK reads Session v1 Sessions only",
		},
		SessionID: sessionID,
	}
}

func (e *LegacySessionError) Unwrap() error { return &e.UnsupportedAgentFeatureError }

// SessionNotFoundError is a session ID that names no session the caller can read.
type SessionNotFoundError struct {
	AgentsError
	// SessionID is the ID the call named.
	SessionID string
}

// NewSessionNotFoundError returns a SessionNotFoundError; detail may be empty.
func NewSessionNotFoundError(sessionID, detail string) *SessionNotFoundError {
	message := fmt.Sprintf("Session %s was not found; check the ID and that your API key can read it", sessionID)
	if detail != "" {
		message = fmt.Sprintf("%s (%s)", message, detail)
	}
	return &SessionNotFoundError{AgentsError: AgentsError{Message: message}, SessionID: sessionID}
}

// NewLocalSessionNotFoundError returns the SessionNotFoundError of a local session, whose detail says why.
func NewLocalSessionNotFoundError(sessionID, detail string) *SessionNotFoundError {
	return &SessionNotFoundError{
		AgentsError: AgentsError{Message: fmt.Sprintf("Session %s was not found: %s", sessionID, detail)},
		SessionID:   sessionID,
	}
}

func (e *SessionNotFoundError) Unwrap() error { return &e.AgentsError }

// SessionBusyError is a session that cannot take the message now; nothing was applied.
type SessionBusyError struct {
	AgentsError
	// RetryAfter is how long to wait before a retry, when the server said; zero otherwise.
	RetryAfter time.Duration
}

// NewSessionBusyError returns a SessionBusyError.
func NewSessionBusyError(message string, retryAfter time.Duration) *SessionBusyError {
	return &SessionBusyError{AgentsError: AgentsError{Message: message}, RetryAfter: retryAfter}
}

func (e *SessionBusyError) Unwrap() error { return &e.AgentsError }

// SessionIdempotencyConflictError is an idempotency key reused for a different request.
type SessionIdempotencyConflictError struct {
	AgentsError
	// IdempotencyKey is the key that was reused.
	IdempotencyKey string
}

// NewSessionIdempotencyConflictError returns a SessionIdempotencyConflictError for key.
func NewSessionIdempotencyConflictError(key string) *SessionIdempotencyConflictError {
	return &SessionIdempotencyConflictError{
		AgentsError:    AgentsError{Message: fmt.Sprintf("Idempotency key %s was reused with different input", pyfmt.Repr(key))},
		IdempotencyKey: key,
	}
}

func (e *SessionIdempotencyConflictError) Unwrap() error { return &e.AgentsError }

// SessionMessageRejectedError is a request the session refused; nothing was applied.
type SessionMessageRejectedError struct {
	AgentsError
	// Code is the refusal code, such as "upload_expired", or empty.
	Code string
	// UploadID is the uploaded file the refusal concerns, or empty.
	UploadID string
}

// NewSessionMessageRejectedError returns a SessionMessageRejectedError.
func NewSessionMessageRejectedError(message, code, uploadID string) *SessionMessageRejectedError {
	return &SessionMessageRejectedError{AgentsError: AgentsError{Message: message}, Code: code, UploadID: uploadID}
}

func (e *SessionMessageRejectedError) Unwrap() error { return &e.AgentsError }

// SessionInstructionsRejectedError is instructions the session refused; nothing was applied.
type SessionInstructionsRejectedError struct {
	AgentsError
	// Code is the session's refusal code, or empty.
	Code string
}

// NewSessionInstructionsRejectedError returns a SessionInstructionsRejectedError.
func NewSessionInstructionsRejectedError(message, code string) *SessionInstructionsRejectedError {
	return &SessionInstructionsRejectedError{AgentsError: AgentsError{Message: message}, Code: code}
}

func (e *SessionInstructionsRejectedError) Unwrap() error { return &e.AgentsError }

// SessionEncryptionMismatchError is a part of a request not in its session's encryption form. Experimental.
type SessionEncryptionMismatchError struct{ AgentsError }

func (e *SessionEncryptionMismatchError) Unwrap() error { return &e.AgentsError }

// Code is always "encryption_mismatch".
func (e *SessionEncryptionMismatchError) Code() string { return "encryption_mismatch" }

// SessionEncryptionRequiredError is a session that must be encrypted and is not. Experimental.
type SessionEncryptionRequiredError struct{ AgentsError }

func (e *SessionEncryptionRequiredError) Unwrap() error { return &e.AgentsError }

// Code is always "encryption_required".
func (e *SessionEncryptionRequiredError) Code() string { return "encryption_required" }

// SessionDecryptionError is a sealed value that does not open with the client's key. Experimental.
type SessionDecryptionError struct{ AgentsError }

func (e *SessionDecryptionError) Unwrap() error { return &e.AgentsError }

// SessionTerminatedError is a session that is closed or has ended and takes no more calls.
type SessionTerminatedError struct{ AgentsError }

// NewSessionTerminatedError returns a SessionTerminatedError.
func NewSessionTerminatedError(message string) *SessionTerminatedError {
	return &SessionTerminatedError{AgentsError{Message: message}}
}

func (e *SessionTerminatedError) Unwrap() error { return &e.AgentsError }

// UnsupportedSessionProcedureError is a call that where the session runs does not support; nothing was sent.
type UnsupportedSessionProcedureError struct {
	AgentsError
	// Method is the call that is not supported.
	Method string
	// Backend is an internal name for where the session runs, for logs.
	Backend string
	// Reason is why the call is not supported.
	Reason string
}

// NewUnsupportedSessionProcedureError returns an UnsupportedSessionProcedureError.
func NewUnsupportedSessionProcedureError(method, backend, reason string) *UnsupportedSessionProcedureError {
	return &UnsupportedSessionProcedureError{
		AgentsError: AgentsError{Message: fmt.Sprintf(
			"Session procedure %s is unsupported by backend %s: %s", pyfmt.Repr(method), pyfmt.Repr(backend), reason)},
		Method:  method,
		Backend: backend,
		Reason:  reason,
	}
}

func (e *UnsupportedSessionProcedureError) Unwrap() error { return &e.AgentsError }

// FileUploadError is an upload reservation or byte transfer that failed.
type FileUploadError struct {
	AgentsError
	// Code is the structured failure reason, or empty.
	Code string
	// UploadID is the failed upload's ID, or empty when the reservation failed.
	UploadID string
}

func (e *FileUploadError) Unwrap() error { return &e.AgentsError }

// MistralConnectorNotFoundError is a connector name that names no Mistral connector.
type MistralConnectorNotFoundError struct {
	AgentsError
	// ConnectorName is the name that was not found.
	ConnectorName string
	// CloseMatches are the connectors with a close name.
	CloseMatches []string
}

// NewMistralConnectorNotFoundError returns a MistralConnectorNotFoundError for name.
func NewMistralConnectorNotFoundError(name string, closeMatches ...string) *MistralConnectorNotFoundError {
	message := fmt.Sprintf("No Mistral connector is named %s.", pyfmt.Repr(name))
	if len(closeMatches) > 0 {
		message += fmt.Sprintf(" Did you mean %s?", pyfmt.JoinRepr(closeMatches, " or "))
	}
	return &MistralConnectorNotFoundError{
		AgentsError:   AgentsError{Message: message},
		ConnectorName: name,
		CloseMatches:  append([]string(nil), closeMatches...),
	}
}

func (e *MistralConnectorNotFoundError) Unwrap() error { return &e.AgentsError }

// SessionInUseError is a saved local session that another process has open.
type SessionInUseError struct {
	AgentsError
	// SessionID is the ID of the saved session.
	SessionID string
}

// NewSessionInUseError returns a SessionInUseError.
func NewSessionInUseError(sessionID string) *SessionInUseError {
	return &SessionInUseError{
		AgentsError: AgentsError{Message: fmt.Sprintf("Session %s is open in another process", sessionID)},
		SessionID:   sessionID,
	}
}

func (e *SessionInUseError) Unwrap() error { return &e.AgentsError }

// SessionConfigMismatchError is a saved local session continued by an agent other than the one that started it.
type SessionConfigMismatchError struct {
	AgentsError
	// SessionID is the ID of the saved session.
	SessionID string
}

// NewSessionConfigMismatchError returns a SessionConfigMismatchError.
func NewSessionConfigMismatchError(sessionID string) *SessionConfigMismatchError {
	return &SessionConfigMismatchError{
		AgentsError: AgentsError{Message: fmt.Sprintf("Session %s was saved with a different Agent configuration", sessionID)},
		SessionID:   sessionID,
	}
}

func (e *SessionConfigMismatchError) Unwrap() error { return &e.AgentsError }

// TurnNotFoundError is a turn ID that names no turn of the session.
type TurnNotFoundError struct {
	AgentsError
	// SessionID is the ID of the session.
	SessionID string
	// TurnID is the ID the handle named.
	TurnID string
}

// NewTurnNotFoundError returns a TurnNotFoundError.
func NewTurnNotFoundError(sessionID, turnID string) *TurnNotFoundError {
	return &TurnNotFoundError{
		AgentsError: AgentsError{Message: fmt.Sprintf("Session %s has no turn %s", sessionID, turnID)},
		SessionID:   sessionID,
		TurnID:      turnID,
	}
}

func (e *TurnNotFoundError) Unwrap() error { return &e.AgentsError }

// ClientToolAnswerError is a client tool answer that ran but could not be sent; Err is the send error.
type ClientToolAnswerError struct {
	AgentsError
	// CallbackID is the ID of the client tool call.
	CallbackID string
	// SessionID is the ID of the session the call is in.
	SessionID string
	// TurnID is the ID of the turn the call is in.
	TurnID string
}

// NewClientToolAnswerError returns a ClientToolAnswerError caused by cause.
func NewClientToolAnswerError(callbackID, sessionID, turnID string, cause error) *ClientToolAnswerError {
	return &ClientToolAnswerError{
		AgentsError: AgentsError{
			Message: fmt.Sprintf("The answer to client tool call %s (session %s, turn %s) could not be sent",
				callbackID, sessionID, turnID),
			Err: cause,
		},
		CallbackID: callbackID,
		SessionID:  sessionID,
		TurnID:     turnID,
	}
}

func (e *ClientToolAnswerError) Unwrap() error { return &e.AgentsError }

// RemoteAgentDeploymentNotFoundError is a deployed agent that no longer exists.
type RemoteAgentDeploymentNotFoundError struct{ AgentsError }

// NewRemoteAgentDeploymentNotFoundError returns a RemoteAgentDeploymentNotFoundError.
func NewRemoteAgentDeploymentNotFoundError(message string) *RemoteAgentDeploymentNotFoundError {
	return &RemoteAgentDeploymentNotFoundError{AgentsError{Message: message}}
}

func (e *RemoteAgentDeploymentNotFoundError) Unwrap() error { return &e.AgentsError }

// OutcomeUnknownError is a request whose outcome the SDK could not confirm in time.
type OutcomeUnknownError struct {
	AgentsError
	// IdempotencyKey is the key to retry with, or the callback ID for a callback answer; empty when none.
	IdempotencyKey string
}

// NewOutcomeUnknownError returns an OutcomeUnknownError.
func NewOutcomeUnknownError(message, idempotencyKey string) *OutcomeUnknownError {
	return &OutcomeUnknownError{AgentsError: AgentsError{Message: message}, IdempotencyKey: idempotencyKey}
}

func (e *OutcomeUnknownError) Unwrap() error        { return &e.AgentsError }
func (e *OutcomeUnknownError) Is(target error) bool { return target == ErrOutcomeUnknown }

// SessionStartupTimeoutError is a session that was created but not ready before the deadline.
type SessionStartupTimeoutError struct {
	OutcomeUnknownError
	// SessionID is the ID of the created session, to attach to again.
	SessionID string
	// Timeout is how long the SDK waited for the session to be ready.
	Timeout time.Duration
}

// NewSessionStartupTimeoutError returns a SessionStartupTimeoutError.
func NewSessionStartupTimeoutError(sessionID string, timeout time.Duration) *SessionStartupTimeoutError {
	return &SessionStartupTimeoutError{
		OutcomeUnknownError: *NewOutcomeUnknownError(fmt.Sprintf(
			"Session %s was created, but readiness was not observed within %s seconds; attach again with "+
				"agent.session(%s) instead of starting another",
			sessionID, pyfmt.FormatG(timeout.Seconds()), pyfmt.Repr(sessionID)), ""),
		SessionID: sessionID,
		Timeout:   timeout,
	}
}

func (e *SessionStartupTimeoutError) Unwrap() error { return &e.OutcomeUnknownError }

// ObservationLost is a session whose events, or its subagents' callbacks, could not be read again. The session
// keeps running.
type ObservationLost struct {
	AgentsError
	// SessionID is the ID of the session.
	SessionID string
	// Cursor is the position up to which the events were given, or nil.
	Cursor *string
}

// NewObservationLost returns an ObservationLost.
func NewObservationLost(sessionID string, cursor *string) *ObservationLost {
	return &ObservationLost{
		AgentsError: AgentsError{Message: fmt.Sprintf(
			"Lost the events of session %s, or its subagents' callbacks, after cursor %s; the session keeps running",
			sessionID, pyfmt.OptionalRepr(cursor))},
		SessionID: sessionID,
		Cursor:    cursor,
	}
}

func (e *ObservationLost) Unwrap() error        { return &e.AgentsError }
func (e *ObservationLost) Is(target error) bool { return target == ErrObservationLost }

// APIStatusError is an HTTP request Mistral answered with an error status.
type APIStatusError struct {
	AgentsError
	// StatusCode is the HTTP status of the response.
	StatusCode int
	// Header is the response's headers.
	Header http.Header
	// Body is the response's body.
	Body []byte
}

func (e *APIStatusError) Unwrap() error        { return &e.AgentsError }
func (e *APIStatusError) Is(target error) bool { return target == ErrAPIStatus }

// AuthenticationError is an API key Mistral refused: HTTP 401.
type AuthenticationError struct{ APIStatusError }

func (e *AuthenticationError) Unwrap() error { return &e.APIStatusError }

// PermissionDeniedError is an API key that may not do this: HTTP 403.
type PermissionDeniedError struct{ APIStatusError }

func (e *PermissionDeniedError) Unwrap() error { return &e.APIStatusError }

// RateLimitError is too many requests: HTTP 429. The same request may succeed later.
type RateLimitError struct{ APIStatusError }

func (e *RateLimitError) Unwrap() error { return &e.APIStatusError }

// RetryAfter is the response's Retry-After in seconds, and false when it has none or names a date.
func (e *RateLimitError) RetryAfter() (time.Duration, bool) { return retryAfter(e.Header) }

// InternalServerError is Mistral failing: HTTP 500 or above.
type InternalServerError struct{ APIStatusError }

func (e *InternalServerError) Unwrap() error { return &e.APIStatusError }

// NewAPIStatusError returns the error of an HTTP response with an error status: an AuthenticationError,
// PermissionDeniedError, RateLimitError or InternalServerError when the status has a class, else an APIStatusError.
func NewAPIStatusError(message string, statusCode int, header http.Header, body []byte) error {
	base := APIStatusError{AgentsError: AgentsError{Message: message}, StatusCode: statusCode, Header: header, Body: body}
	switch {
	case statusCode == http.StatusUnauthorized:
		return &AuthenticationError{base}
	case statusCode == http.StatusForbidden:
		return &PermissionDeniedError{base}
	case statusCode == http.StatusTooManyRequests:
		return &RateLimitError{base}
	case statusCode >= 500:
		return &InternalServerError{base}
	}
	return &base
}

func retryAfter(header http.Header) (time.Duration, bool) {
	value := header.Get("Retry-After")
	if value == "" || strings.TrimLeft(value, "0123456789") != "" {
		return 0, false
	}
	seconds, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		return 0, false
	}
	return time.Duration(seconds) * time.Second, true
}

// APIConnectionError is an HTTP request that got no answer: the connection failed, or the network dropped it.
type APIConnectionError struct{ AgentsError }

// NewAPIConnectionError returns an APIConnectionError caused by cause.
func NewAPIConnectionError(message string, cause error) *APIConnectionError {
	return &APIConnectionError{AgentsError{Message: message, Err: cause}}
}

func (e *APIConnectionError) Unwrap() error        { return &e.AgentsError }
func (e *APIConnectionError) Is(target error) bool { return target == ErrAPIConnection }

// APITimeoutError is an HTTP request that timed out.
type APITimeoutError struct{ APIConnectionError }

// NewAPITimeoutError returns an APITimeoutError caused by cause.
func NewAPITimeoutError(message string, cause error) *APITimeoutError {
	return &APITimeoutError{*NewAPIConnectionError(message, cause)}
}

func (e *APITimeoutError) Unwrap() error { return &e.APIConnectionError }

// Timeout is always true, as for a net.Error that timed out.
func (e *APITimeoutError) Timeout() bool { return true }

// GitProviderFailureCode is why a session failed on its git provider (Python GitProviderFailureCode).
type GitProviderFailureCode string

// The git provider failure codes.
const (
	GitProviderGitHubAuthorizationTimedOut  GitProviderFailureCode = "github_authorization_timed_out"
	GitProviderGitHubAppInstallationMissing GitProviderFailureCode = "github_app_installation_missing"
	GitProviderVCSGitSetupFailed            GitProviderFailureCode = "vcs_git_setup_failed"
	GitProviderVCSGitProxySetupFailed       GitProviderFailureCode = "vcs_git_proxy_setup_failed"
	GitProviderVCSCloneFailed               GitProviderFailureCode = "vcs_clone_failed"
	GitProviderVCSNotConnected              GitProviderFailureCode = "vcs_not_connected"
	GitProviderVCSReconnectRequired         GitProviderFailureCode = "vcs_reconnect_required"
	GitProviderVCSGitIdentitySetupFailed    GitProviderFailureCode = "vcs_git_identity_setup_failed"
)

// SandboxPreparationFailedError is raised from a sandbox hook to name why a deployed session fails (Python
// SandboxPreparationFailedError): a deployed session that ends on it reports Code as its failure code.
type SandboxPreparationFailedError struct {
	AgentsError
	// Code is why the session failed.
	Code GitProviderFailureCode
}

// NewSandboxPreparationFailedError returns a SandboxPreparationFailedError with message and code.
func NewSandboxPreparationFailedError(message string, code GitProviderFailureCode) *SandboxPreparationFailedError {
	return &SandboxPreparationFailedError{AgentsError: AgentsError{Message: message}, Code: code}
}

func (e *SandboxPreparationFailedError) Unwrap() error { return &e.AgentsError }
