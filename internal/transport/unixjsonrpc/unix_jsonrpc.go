// Package unixjsonrpc is JSON-RPC 2.0 over a Unix socket, one request per connection (Python
// sdk/transport/unix_jsonrpc.py): the framing of `agents app-server` and of the environment socket a caller
// serves to it. The client connects, writes one request as compact JSON and "\n", reads one reply line, and
// closes the connection. Concurrent requests use concurrent connections. The server cancels a request whose
// client closes or resets its connection before the reply.
package unixjsonrpc

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// LineLimitBytes is the largest line a request or reply may span: a file's content or a batch of events.
const LineLimitBytes = 64 * 1024 * 1024

// The JSON-RPC error codes.
const (
	ParseError     = -32700
	InvalidRequest = -32600
	MethodNotFound = -32601
	InvalidParams  = -32602
	// ServerError is the generic code for a request the server could not complete.
	ServerError = -32000
)

// Handler answers one request: called with its method and params, it returns its result or an error. An
// error that is not a *Error is answered as ServerError.
type Handler func(ctx context.Context, method string, params json.RawMessage) (any, error)

// Error is a JSON-RPC error: a handler returns it to answer with it, and Call returns it when the server did.
type Error struct {
	Code    int
	Message string
	Data    any
}

func (e *Error) Error() string { return e.Message }

var requestIDs atomic.Int64

// Call sends one request to the server at path and returns its result. It returns *Error when the server
// answers with an error, a *net.OpError wrapping context.DeadlineExceeded when the context ends first, and
// an error wrapping ErrConnection when the connection fails, closes without a reply, or the reply is not a
// JSON-RPC 2.0 answer to the request.
func Call(ctx context.Context, path, method string, params any) (json.RawMessage, error) {
	encoded, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	id := requestIDs.Add(1)
	request, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": json.RawMessage(encoded)})
	if err != nil {
		return nil, err
	}
	var conn net.Conn
	dialer := net.Dialer{}
	conn, err = dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, ErrConnection)
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	if _, err := conn.Write(append(request, '\n')); err != nil {
		return nil, fmt.Errorf("%s: %w", path, ErrConnection)
	}
	line, err := readLine(conn)
	if err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return nil, fmt.Errorf("%s sent a reply to %s over %d bytes: %w", path, pyfmt.Repr(method), LineLimitBytes, ErrConnection)
		}
		return nil, err
	}
	if len(line) == 0 {
		return nil, fmt.Errorf("%s closed the connection without answering %s: %w", path, pyfmt.Repr(method), ErrConnection)
	}
	var reply map[string]json.RawMessage
	if json.Unmarshal(line, &reply) != nil {
		return nil, fmt.Errorf("%s sent a reply to %s that is not JSON: %s: %w", path, pyfmt.Repr(method), pyfmt.Repr(string(line)), ErrConnection)
	}
	var replyID float64
	if json.Unmarshal(reply["id"], &replyID) != nil || int64(replyID) != id {
		return nil, fmt.Errorf("%s sent a reply that does not answer %s: %s: %w", path, pyfmt.Repr(method), pyfmt.Repr(string(line)), ErrConnection)
	}
	_, hasResult := reply["result"]
	_, hasError := reply["error"]
	if string(reply["jsonrpc"]) != `"2.0"` || hasResult == hasError {
		return nil, fmt.Errorf("%s sent a malformed JSON-RPC reply to %s: %s: %w", path, pyfmt.Repr(method), pyfmt.Repr(string(line)), ErrConnection)
	}
	if hasError {
		var body struct {
			Code    *float64 `json:"code"`
			Message *string  `json:"message"`
			Data    any      `json:"data"`
		}
		if json.Unmarshal(reply["error"], &body) != nil || body.Code == nil || body.Message == nil {
			return nil, fmt.Errorf("%s sent a malformed error for %s: %w", path, pyfmt.Repr(method), ErrConnection)
		}
		return nil, &Error{Code: int(*body.Code), Message: *body.Message, Data: body.Data}
	}
	return reply["result"], nil
}

// ErrConnection is wrapped by every failure of the connection or of the reply's shape.
var ErrConnection = errors.New("the connection failed or the reply is not a JSON-RPC 2.0 answer")

// readLine reads one line of at most LineLimitBytes bytes.
func readLine(conn net.Conn) ([]byte, error) {
	reader := bufio.NewReaderSize(conn, 64*1024)
	line, err := reader.ReadSlice('\n')
	if errors.Is(err, bufio.ErrBufferFull) {
		return nil, bufio.ErrTooLong
	}
	if err != nil {
		if errors.Is(err, io.EOF) && len(line) == 0 {
			return nil, nil
		}
		return nil, err
	}
	return line[:len(line)-1], nil
}

// Serve answers the one request of conn with handler, cancelling it if the client leaves first.
func Serve(ctx context.Context, conn net.Conn, handler Handler) {
	defer conn.Close()
	line, err := readLine(conn)
	if err != nil || len(line) == 0 {
		// A request line over the limit, or no request: no reply, as the request could not be read whole.
		return
	}
	requestCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		// Bytes the client sends after its request are ignored; its close ends the request.
		_, _ = io.Copy(io.Discard, conn)
		cancel()
	}()
	reply := replyTo(requestCtx, line, handler)
	encoded, err := json.Marshal(reply)
	if err != nil {
		return
	}
	_, _ = conn.Write(append(encoded, '\n'))
}

// replyTo is the JSON-RPC reply to one request line.
func replyTo(ctx context.Context, line []byte, handler Handler) map[string]any {
	requestID := any(nil)
	invalid := func(code int, message string) map[string]any {
		return map[string]any{"jsonrpc": "2.0", "id": requestID, "error": map[string]any{"code": code, "message": message}}
	}
	var request map[string]json.RawMessage
	if json.Unmarshal(line, &request) != nil {
		return invalid(ParseError, "not a JSON line")
	}
	id, ok := requestIDOf(request["id"])
	if !ok {
		// A notification has no ID and gets no reply; this transport answers every request.
		return invalid(InvalidRequest, "a request must have a string or integer id")
	}
	requestID = id
	if string(request["jsonrpc"]) != `"2.0"` {
		return invalid(InvalidRequest, `a request must say "jsonrpc": "2.0"`)
	}
	var method string
	if json.Unmarshal(request["method"], &method) != nil {
		return invalid(InvalidRequest, "a request must name its method")
	}
	result, err := handler(ctx, method, request["params"])
	if err != nil {
		var rpcErr *Error
		if errors.As(err, &rpcErr) {
			body := map[string]any{"code": rpcErr.Code, "message": rpcErr.Message}
			if rpcErr.Data != nil {
				body["data"] = rpcErr.Data
			}
			return map[string]any{"jsonrpc": "2.0", "id": requestID, "error": body}
		}
		// A handler that did not turn its error into a JSON-RPC one still gets the request answered.
		return map[string]any{"jsonrpc": "2.0", "id": requestID, "error": map[string]any{
			"code": ServerError, "message": fmt.Sprintf("%T: %v", err, err)}}
	}
	return map[string]any{"jsonrpc": "2.0", "id": requestID, "result": result}
}

// requestIDOf reads a request's id: a string or an integer, never a boolean.
func requestIDOf(raw json.RawMessage) (any, bool) {
	if len(raw) == 0 {
		return nil, false
	}
	switch raw[0] {
	case '"':
		var id string
		return id, json.Unmarshal(raw, &id) == nil
	case '-', '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		var id float64
		if json.Unmarshal(raw, &id) != nil {
			return nil, false
		}
		return int64(id), true
	}
	return nil, false
}

// Listen serves handler on a Unix socket at path, one connection per request, until ctx is done. It removes
// a socket file left at path first. Call the returned function to stop and remove the socket.
func Listen(ctx context.Context, path string, handler Handler) (stop func(), err error) {
	_ = os.Remove(path)
	listener, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	serveCtx, cancel := context.WithCancel(ctx)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go Serve(serveCtx, conn, handler)
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			cancel()
			_ = listener.Close()
			_ = os.Remove(path)
		})
	}, nil
}
