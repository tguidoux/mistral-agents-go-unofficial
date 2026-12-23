// Package socket is the Session API transport for an agent another process serves with `agents app-server`
// (Python sdk/transport/socket.py): JSON-RPC 2.0 over the app server's session socket, one request per
// connection, raising again on the client the Session API errors the server reports by name.
package socket

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/tguidoux/mistralai-agents-go/agents"
	"github.com/tguidoux/mistralai-agents-go/internal/transport/unixjsonrpc"
)

// The procedures of the app server.
const (
	// CreateSessionMethod starts a Session of the served agent.
	CreateSessionMethod = "agents/session/create"
	// EventsReadMethod reads one batch of a Session's events.
	EventsReadMethod = "app_server/session/events/read"
	// InfoMethod is the procedure a server answers once it serves.
	InfoMethod = "app_server/info"
	// CancelMethod ends a Session.
	CancelMethod = "app_server/session/cancel"

	// eventsWaitSeconds is how long one events/read waits on the server before answering an empty batch.
	eventsWaitSeconds = 15.0
	// eventsReplyGraceSeconds is the margin past that wait before the client gives up on the reply.
	eventsReplyGraceSeconds = 15.0
)

// DefaultRequestTimeoutSeconds is how long a procedure may take to answer, so a hung server fails the call
// instead of holding it.
const DefaultRequestTimeoutSeconds = 300.0

// Transport drives the Sessions of an agent served on a Unix socket by `agents app-server`.
type Transport struct {
	path    string
	timeout time.Duration
	// timeoutSet is false for a transport that waits without bound.
	timeoutSet bool
}

// New returns a transport to the app server listening on path. requestTimeout bounds each procedure; 0 waits
// without bound.
func New(path string, requestTimeout time.Duration) *Transport {
	return &Transport{path: path, timeout: requestTimeout, timeoutSet: requestTimeout > 0}
}

// Path is the session socket the app server listens on.
func (t *Transport) Path() string { return t.path }

// Call sends one raw procedure and returns its result, raising the Session API error the server names.
func (t *Transport) Call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	return t.call(ctx, method, params, 0)
}

func (t *Transport) call(ctx context.Context, method string, params any, timeout time.Duration) (json.RawMessage, error) {
	if timeout <= 0 && t.timeoutSet {
		timeout = t.timeout
	}
	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}
	result, err := unixjsonrpc.Call(ctx, t.path, method, params)
	if err == nil {
		return result, nil
	}
	var rpcErr *unixjsonrpc.Error
	if errors.As(err, &rpcErr) {
		return nil, sessionError(method, rpcErr)
	}
	return nil, err
}

// SessionError is a procedure the served agent failed for a reason with no Session API error of its own.
type SessionError struct{ agents.AgentsError }

func (e *SessionError) Unwrap() error { return &e.AgentsError }

// wireErrorNames are the Session API errors a served procedure reports by name, raised again on the client
// side (Python WIRE_ERRORS).
var wireErrorNames = map[string]bool{
	"SessionTurnConflictError": true, "SessionTerminatedError": true, "SessionTurnActiveError": true,
	"SessionBusyError": true, "SessionCallbackSettledError": true, "SessionCallbackRejectedError": true,
	"SessionMessageRejectedError": true, "SessionConfigRejectedError": true, "SessionInstructionsRejectedError": true,
	"SessionEncryptionMismatchError": true,
}

// WireErrorName is the name an SDK error is reported by on the socket: the Session API error it is, or "".
func WireErrorName(err error) string {
	switch err.(type) {
	case *agents.RemoteSessionTurnConflictError, *agents.SessionTerminatedError, *agents.SessionBusyError,
		*agents.SessionCallbackSettledError, *agents.SessionCallbackRejectedError, *agents.SessionMessageRejectedError,
		*agents.SessionInstructionsRejectedError, *agents.SessionEncryptionMismatchError:
		return wireNameOf(err)
	}
	return ""
}

func wireNameOf(err error) string {
	switch err.(type) {
	case *agents.RemoteSessionTurnConflictError:
		return "SessionTurnConflictError"
	case *agents.SessionTerminatedError:
		return "SessionTerminatedError"
	case *agents.SessionBusyError:
		return "SessionBusyError"
	case *agents.SessionCallbackSettledError:
		return "SessionCallbackSettledError"
	case *agents.SessionCallbackRejectedError:
		return "SessionCallbackRejectedError"
	case *agents.SessionMessageRejectedError:
		return "SessionMessageRejectedError"
	case *agents.SessionInstructionsRejectedError:
		return "SessionInstructionsRejectedError"
	case *agents.SessionEncryptionMismatchError:
		return "SessionEncryptionMismatchError"
	}
	return ""
}

// sessionError is the Session API error a served procedure reported by name (Python _session_error).
func sessionError(method string, rpcErr *unixjsonrpc.Error) error {
	data, _ := rpcErr.Data.(map[string]any)
	name, _ := data["error"].(string)
	switch {
	case name == "UnsupportedSessionProcedureError":
		reportedMethod, _ := data["method"].(string)
		if reportedMethod == "" {
			reportedMethod = method
		}
		backend, _ := data["backend"].(string)
		if backend == "" {
			backend = "agents-app-server"
		}
		reason, _ := data["reason"].(string)
		if reason == "" {
			reason = rpcErr.Message
		}
		return agents.NewUnsupportedSessionProcedureError(reportedMethod, backend, reason)
	case name == "SessionIdempotencyConflictError":
		if key, ok := data["idempotencyKey"].(string); ok {
			return agents.NewSessionIdempotencyConflictError(key)
		}
	case name == "SessionTurnActiveError":
		if active, ok := data["activeTurnId"].(string); ok {
			return agents.NewSessionTurnActiveError(rpcErr.Message, active)
		}
	case name == "SessionMessageRejectedError":
		code, _ := data["code"].(string)
		uploadID, _ := data["uploadId"].(string)
		return agents.NewSessionMessageRejectedError(rpcErr.Message, code, uploadID)
	case name == "SessionInstructionsRejectedError":
		message, _ := data["message"].(string)
		if message == "" {
			message = rpcErr.Message
		}
		code, _ := data["code"].(string)
		return agents.NewSessionInstructionsRejectedError(message, code)
	case wireErrorNames[name] && name != "SessionTurnActiveError":
		return wireError(name, rpcErr.Message)
	}
	return &SessionError{agents.AgentsError{Message: fmt.Sprintf("%s failed: %s (%d)", method, rpcErr.Message, rpcErr.Code)}}
}

func wireError(name, message string) error {
	switch name {
	case "SessionTurnConflictError":
		return agents.NewRemoteSessionTurnConflictError(message, "")
	case "SessionTerminatedError":
		return agents.NewSessionTerminatedError(message)
	case "SessionBusyError":
		return agents.NewSessionBusyError(message, 0)
	case "SessionCallbackSettledError":
		return agents.NewSessionCallbackSettledError(message)
	case "SessionCallbackRejectedError":
		return agents.NewSessionCallbackRejectedError(message)
	case "SessionEncryptionMismatchError":
		return &agents.SessionEncryptionMismatchError{AgentsError: agents.AgentsError{Message: message}}
	}
	return nil
}

// CreatedSessionID is the Session ID in an agents/session/create result, read without parsing the whole of it.
func CreatedSessionID(created json.RawMessage) string {
	var result struct {
		State struct {
			Session struct {
				ID string `json:"id"`
			} `json:"session"`
		} `json:"state"`
	}
	if json.Unmarshal(created, &result) != nil {
		return ""
	}
	return result.State.Session.ID
}

// WaitUntilServed waits until the server at path answers app_server/info, or the context ends.
func WaitUntilServed(ctx context.Context, path string) error {
	for {
		_, err := unixjsonrpc.Call(ctx, path, InfoMethod, map[string]any{})
		if err == nil {
			return nil
		}
		var rpcErr *unixjsonrpc.Error
		if errors.As(err, &rpcErr) {
			// The server answered: it serves, and knows no info procedure.
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := sleep(ctx, 50*time.Millisecond); err != nil {
			return err
		}
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
