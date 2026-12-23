package agents

// The errors of the remote transport (Python remote.py and sdk.authoring.errors): the conflicts of a transport
// bound to one session, a start that ended before it was ready, and a stream that could not be reconnected.

// RemoteSessionConflictError is a call on a transport bound to another session, or a cursor of another session
// (Python RemoteSessionConflictError).
type RemoteSessionConflictError struct{ AgentsError }

// NewRemoteSessionConflictError returns a RemoteSessionConflictError.
func NewRemoteSessionConflictError(message string) *RemoteSessionConflictError {
	return &RemoteSessionConflictError{AgentsError{Message: message}}
}

func (e *RemoteSessionConflictError) Unwrap() error { return &e.AgentsError }

// RemoteSessionStartFailedError is a session that ended before it reported itself ready, with the failure the
// control plane retained (Python RemoteSessionStartFailedError).
type RemoteSessionStartFailedError struct{ AgentsError }

// NewRemoteSessionStartFailedError returns a RemoteSessionStartFailedError.
func NewRemoteSessionStartFailedError(message string) *RemoteSessionStartFailedError {
	return &RemoteSessionStartFailedError{AgentsError{Message: message}}
}

func (e *RemoteSessionStartFailedError) Unwrap() error { return &e.AgentsError }

// RemoteStreamLostError is a session client that lost the event stream of a deployed agent's session and could
// not reconnect (Python RemoteStreamLostError). Nothing was interrupted: the session and its active turn may
// still be running. Call Session.Events again to resume after Cursor, or bind the session again.
type RemoteStreamLostError struct {
	ObservationLost
	// Reason says why reconnecting ended.
	Reason string
}

// NewRemoteStreamLostError returns a RemoteStreamLostError.
func NewRemoteStreamLostError(sessionID string, afterEventID *string, reason string) *RemoteStreamLostError {
	cursor := afterEventID
	return &RemoteStreamLostError{
		ObservationLost: *NewObservationLost(sessionID, cursor),
		Reason:          reason,
	}
}

func (e *RemoteStreamLostError) Error() string { return e.Reason }

func (e *RemoteStreamLostError) Unwrap() error { return &e.ObservationLost }

// SessionCallbackSettledError is an answer to a callback that is no longer open: its turn ended, or its session
// takes no more commands. The answer changed nothing (Python SessionCallbackSettledError).
type SessionCallbackSettledError struct{ AgentsError }

// NewSessionCallbackSettledError returns a SessionCallbackSettledError.
func NewSessionCallbackSettledError(message string) *SessionCallbackSettledError {
	return &SessionCallbackSettledError{AgentsError{Message: message}}
}

func (e *SessionCallbackSettledError) Unwrap() error { return &e.AgentsError }

// SessionCallbackRejectedError is an answer the session refused, because it does not fit the callback or is too
// large. The callback stays open (Python SessionCallbackRejectedError).
type SessionCallbackRejectedError struct{ AgentsError }

// NewSessionCallbackRejectedError returns a SessionCallbackRejectedError.
func NewSessionCallbackRejectedError(message string) *SessionCallbackRejectedError {
	return &SessionCallbackRejectedError{AgentsError{Message: message}}
}

func (e *SessionCallbackRejectedError) Unwrap() error { return &e.AgentsError }

// SessionCommandRejectedError is a compare-and-set command the session refused: a steer or an interrupt that
// named a turn which is not the active one (Python SessionCommandRejectedError).
type SessionCommandRejectedError struct{ AgentsError }

// NewSessionCommandRejectedError returns a SessionCommandRejectedError.
func NewSessionCommandRejectedError(message string) *SessionCommandRejectedError {
	return &SessionCommandRejectedError{AgentsError{Message: message}}
}

func (e *SessionCommandRejectedError) Unwrap() error { return &e.AgentsError }

// RemoteSessionTurnConflictError is a steer or interrupt that named a turn which is not the active turn
// (Python RemoteSessionTurnConflictError). In-process sessions return a TurnConflict record for the same case.
type RemoteSessionTurnConflictError struct {
	RemoteSessionConflictError
	// ExpectedTurnID is the turn the command named.
	ExpectedTurnID string
}

// NewRemoteSessionTurnConflictError returns a RemoteSessionTurnConflictError.
func NewRemoteSessionTurnConflictError(message, expectedTurnID string) *RemoteSessionTurnConflictError {
	return &RemoteSessionTurnConflictError{
		RemoteSessionConflictError: *NewRemoteSessionConflictError(message), ExpectedTurnID: expectedTurnID}
}

func (e *RemoteSessionTurnConflictError) Unwrap() error { return &e.RemoteSessionConflictError }

// NewSessionDecryptionError returns a SessionDecryptionError: a sealed value that does not open with the
// client's key.
func NewSessionDecryptionError(message string) *SessionDecryptionError {
	return &SessionDecryptionError{AgentsError{Message: message}}
}

// SourcesLeftOutError is a session that started without the tools of an MCP server or a connector while
// AGENTS_SDK_STRICT_SOURCES is on (Python SourcesLeftOutError). The check has already cancelled the session.
type SourcesLeftOutError struct{ SdkError }

// NewSourcesLeftOutError returns a SourcesLeftOutError.
func NewSourcesLeftOutError(message string) *SourcesLeftOutError {
	return &SourcesLeftOutError{SdkError: *NewSdkError(message)}
}

func (e *SourcesLeftOutError) Unwrap() error { return &e.SdkError }

// SessionTurnActiveError is a Turn start the Session refused because another Turn is running (Python
// SessionTurnActiveError, a SessionBusyError). Nothing was applied; the same idempotency key starts a Turn
// once that Turn ends.
type SessionTurnActiveError struct {
	SessionBusyError
	// ActiveTurnID is the running Turn.
	ActiveTurnID string
}

// NewSessionTurnActiveError returns a SessionTurnActiveError.
func NewSessionTurnActiveError(message, activeTurnID string) *SessionTurnActiveError {
	return &SessionTurnActiveError{SessionBusyError: *NewSessionBusyError(message, 0), ActiveTurnID: activeTurnID}
}

func (e *SessionTurnActiveError) Unwrap() error { return &e.SessionBusyError }
