package tests

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/transport/socket"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/transport/unixjsonrpc"
)

func socketPath(t *testing.T) string {
	dir, err := os.MkdirTemp(".", "sock")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "s")
}

// serve answers each procedure with the canned reply the test registered, by method.
func serve(t *testing.T, replies map[string]any) (string, func()) {
	path := socketPath(t)
	stop, err := unixjsonrpc.Listen(context.Background(), path, func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if reply, ok := replies[method]; ok {
			if err, ok := reply.(error); ok {
				return nil, err
			}
			return reply, nil
		}
		return nil, &unixjsonrpc.Error{Code: unixjsonrpc.MethodNotFound, Message: "no " + method}
	})
	require.NoError(t, err)
	return path, stop
}

func TestCallRaisesTheSessionErrorTheServerNamed(t *testing.T) {
	path, stop := serve(t, map[string]any{
		"terminated": &unixjsonrpc.Error{Code: unixjsonrpc.ServerError, Message: "The Session accepts no commands",
			Data: map[string]any{"error": "SessionTerminatedError"}},
		"active": &unixjsonrpc.Error{Code: unixjsonrpc.ServerError, Message: "A Turn is already running",
			Data: map[string]any{"error": "SessionTurnActiveError", "activeTurnId": "t-other"}},
		"unsupported": &unixjsonrpc.Error{Code: unixjsonrpc.ServerError, Message: "nope",
			Data: map[string]any{"error": "UnsupportedSessionProcedureError", "method": "app_server/session/x",
				"backend": "agents-app-server", "reason": "not served"}},
		"conflict": &unixjsonrpc.Error{Code: unixjsonrpc.ServerError, Message: "reused",
			Data: map[string]any{"error": "SessionIdempotencyConflictError", "idempotencyKey": "k1"}},
		"rejected": &unixjsonrpc.Error{Code: unixjsonrpc.ServerError, Message: "too large",
			Data: map[string]any{"error": "SessionMessageRejectedError", "code": "upload_too_large", "uploadId": "u1"}},
		"other": &unixjsonrpc.Error{Code: -1, Message: "odd one", Data: map[string]any{"error": "SomethingElse"}},
	})
	defer stop()
	transport := socket.New(path, 0)
	ctx := context.Background()

	var terminated *agents.SessionTerminatedError
	require.ErrorAs(t, firstErr(transport.Call(ctx, "terminated", nil)), &terminated)
	var active *agents.SessionTurnActiveError
	require.ErrorAs(t, firstErr(transport.Call(ctx, "active", nil)), &active)
	assert.Equal(t, "t-other", active.ActiveTurnID)
	var busy *agents.SessionBusyError
	require.ErrorAs(t, firstErr(transport.Call(ctx, "active", nil)), &busy, "a Turn active error is a busy one")
	var unsupported *agents.UnsupportedSessionProcedureError
	require.ErrorAs(t, firstErr(transport.Call(ctx, "unsupported", nil)), &unsupported)
	assert.Equal(t, "app_server/session/x", unsupported.Method)
	assert.Equal(t, "agents-app-server", unsupported.Backend)
	var conflict *agents.SessionIdempotencyConflictError
	require.ErrorAs(t, firstErr(transport.Call(ctx, "conflict", nil)), &conflict)
	assert.Equal(t, "k1", conflict.IdempotencyKey)
	var rejected *agents.SessionMessageRejectedError
	require.ErrorAs(t, firstErr(transport.Call(ctx, "rejected", nil)), &rejected)
	assert.Equal(t, "upload_too_large", rejected.Code)
	assert.Equal(t, "u1", rejected.UploadID)
	var session *socket.SessionError
	require.ErrorAs(t, firstErr(transport.Call(ctx, "other", nil)), &session)
	assert.Contains(t, session.Message, "odd one")
}

func firstErr(_ json.RawMessage, err error) error { return err }

func TestWireErrorNameNamesTheSessionAPIError(t *testing.T) {
	assert.Equal(t, "SessionTerminatedError", socket.WireErrorName(agents.NewSessionTerminatedError("x")))
	assert.Equal(t, "SessionBusyError", socket.WireErrorName(agents.NewSessionBusyError("x", 0)))
	assert.Equal(t, "", socket.WireErrorName(agents.NewSdkError("x")))
}

func TestCreatedSessionIDReadsTheIDWithoutTheWholeResult(t *testing.T) {
	assert.Equal(t, "s-1", socket.CreatedSessionID([]byte(`{"state":{"session":{"id":"s-1"},"history":{}},"lastEventId":"e"}`)))
	assert.Equal(t, "", socket.CreatedSessionID([]byte(`{"state":{}}`)))
	assert.Equal(t, "", socket.CreatedSessionID([]byte(`not json`)))
}

func TestWaitUntilServedWaitsForTheServer(t *testing.T) {
	path := socketPath(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go func() {
		time.Sleep(150 * time.Millisecond)
		stop, err := unixjsonrpc.Listen(context.Background(), path, func(ctx context.Context, method string, params json.RawMessage) (any, error) {
			return map[string]any{"serverInfo": map[string]any{"name": "local"}}, nil
		})
		if err == nil {
			<-ctx.Done()
			stop()
		}
	}()
	require.NoError(t, socket.WaitUntilServed(ctx, path))
	// A context that ends first is reported.
	early, cancelEarly := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelEarly()
	err := socket.WaitUntilServed(early, socketPath(t))
	require.Error(t, err)
	assert.True(t, errors.Is(err, context.DeadlineExceeded), "%v", err)
	_ = net.Conn(nil)
}
