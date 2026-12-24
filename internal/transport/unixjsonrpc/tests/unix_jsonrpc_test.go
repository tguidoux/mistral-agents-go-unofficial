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
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/transport/unixjsonrpc"
)

func socketPath(t *testing.T) string {
	// A short path: macOS limits a Unix socket path's length.
	dir, err := os.MkdirTemp(".", "sock")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "s")
}

func echo(ctx context.Context, method string, params json.RawMessage) (any, error) {
	if method == "fail" {
		return nil, errors.New("boom")
	}
	if method == "rpc" {
		return nil, &unixjsonrpc.Error{Code: unixjsonrpc.InvalidParams, Message: "bad params", Data: map[string]any{"x": 1}}
	}
	return map[string]any{"method": method, "params": json.RawMessage(params)}, nil
}

func TestCallRoundTripsARequest(t *testing.T) {
	path := socketPath(t)
	stop, err := unixjsonrpc.Listen(context.Background(), path, echo)
	require.NoError(t, err)
	defer stop()
	result, err := unixjsonrpc.Call(context.Background(), path, "hello", map[string]any{"a": 1})
	require.NoError(t, err)
	var reply struct {
		Method string         `json:"method"`
		Params map[string]any `json:"params"`
	}
	require.NoError(t, json.Unmarshal(result, &reply))
	assert.Equal(t, "hello", reply.Method)
	assert.Equal(t, float64(1), reply.Params["a"])
}

func TestCallReturnsTheServersError(t *testing.T) {
	path := socketPath(t)
	stop, err := unixjsonrpc.Listen(context.Background(), path, echo)
	require.NoError(t, err)
	defer stop()
	_, err = unixjsonrpc.Call(context.Background(), path, "rpc", nil)
	var rpcErr *unixjsonrpc.Error
	require.ErrorAs(t, err, &rpcErr)
	assert.Equal(t, unixjsonrpc.InvalidParams, rpcErr.Code)
	assert.Equal(t, "bad params", rpcErr.Message)
	assert.Equal(t, map[string]any{"x": float64(1)}, rpcErr.Data)
	// A handler's plain error is the generic server error.
	_, err = unixjsonrpc.Call(context.Background(), path, "fail", nil)
	require.ErrorAs(t, err, &rpcErr)
	assert.Equal(t, unixjsonrpc.ServerError, rpcErr.Code)
	assert.Contains(t, rpcErr.Message, "boom")
}

func TestCallRefusesAMalformedReply(t *testing.T) {
	path := socketPath(t)
	listener, err := net.Listen("unix", path)
	require.NoError(t, err)
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_, _ = conn.Write([]byte("{\"jsonrpc\":\"2.0\",\"id\":99,\"result\":1}\n"))
			_ = conn.Close()
		}
	}()
	_, err = unixjsonrpc.Call(context.Background(), path, "hello", nil)
	require.Error(t, err)
	assert.True(t, errors.Is(err, unixjsonrpc.ErrConnection), "%v", err)
}

func TestCallTimesOutWhenTheServerDoesNotAnswer(t *testing.T) {
	path := socketPath(t)
	listener, err := net.Listen("unix", path)
	require.NoError(t, err)
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			// Keep the connection open without answering.
			_ = conn
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	_, err = unixjsonrpc.Call(ctx, path, "hello", nil)
	require.Error(t, err)
	assert.True(t, errors.Is(err, context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded), "%v", err)
}

func TestServeAnswersInvalidRequests(t *testing.T) {
	path := socketPath(t)
	stop, err := unixjsonrpc.Listen(context.Background(), path, echo)
	require.NoError(t, err)
	defer stop()
	for _, tc := range []struct {
		name, line string
		code       int
	}{
		{"not json", "garbage\n", unixjsonrpc.ParseError},
		{"no id", "{\"jsonrpc\":\"2.0\",\"method\":\"m\"}\n", unixjsonrpc.InvalidRequest},
		{"wrong version", "{\"jsonrpc\":\"1.0\",\"id\":1,\"method\":\"m\"}\n", unixjsonrpc.InvalidRequest},
		{"no method", "{\"jsonrpc\":\"2.0\",\"id\":1}\n", unixjsonrpc.InvalidRequest},
	} {
		conn, err := net.Dial("unix", path)
		require.NoError(t, err)
		_, _ = conn.Write([]byte(tc.line))
		var reply map[string]json.RawMessage
		require.NoError(t, json.NewDecoder(conn).Decode(&reply), tc.name)
		var body struct {
			Code float64 `json:"code"`
		}
		require.NoError(t, json.Unmarshal(reply["error"], &body), tc.name)
		assert.Equal(t, float64(tc.code), body.Code, tc.name)
		_ = conn.Close()
	}
}
