package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/transport/socket"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/transport/unixjsonrpc"
)

// `agents app-server` (Python app_server.py): serve a project's agent as in-process Sessions on a Unix socket,
// answering the Session API procedures as JSON-RPC 2.0 the way unixjsonrpc frames them. internal/transport/socket
// is the client of this server.

// Backend names this server in errors.
const Backend = "agents-app-server"

// DefaultEventsWaitSeconds is how long one events/read waits before it answers an empty batch.
const DefaultEventsWaitSeconds = 15.0

// MaxEventsWaitSeconds is the longest one events/read may wait.
const MaxEventsWaitSeconds = 60.0

// servedProcedures are the procedures forwarded to the local runtime, each with its handler.
var servedProcedures = map[string]procedureHandler{
	"app_server/session/read":                (*LocalSessionServer).readSession,
	"app_server/session/history/list":        (*LocalSessionServer).listHistory,
	"app_server/session/turns/list":          (*LocalSessionServer).listTurns,
	"app_server/session/message/send":        (*LocalSessionServer).sendMessage,
	"app_server/session/instructions/upsert": (*LocalSessionServer).upsertInstructions,
	"app_server/session/instructions/delete": (*LocalSessionServer).deleteInstructions,
	"app_server/session/turn/start":          (*LocalSessionServer).startTurn,
	"app_server/session/turn/steer":          (*LocalSessionServer).steerTurn,
	"app_server/session/turn/interrupt":      (*LocalSessionServer).interruptTurn,
	"app_server/session/callback/result":     (*LocalSessionServer).answerCallback,
	"app_server/session/cancel":              (*LocalSessionServer).cancelSession,
	"app_server/session/config/read":         (*LocalSessionServer).unsupportedConfig,
	"app_server/session/config/write":        (*LocalSessionServer).unsupportedConfig,
	SubagentsListMethod:                      (*LocalSessionServer).listSubagents,
	CatalogListMethod:                        (*LocalSessionServer).listCatalog,
}

// procedureRequest is one served procedure call: its method, the Session it names and its decoded params.
type procedureRequest struct {
	method    string
	sessionID string
	params    map[string]json.RawMessage
}

// field is the string param name, or "".
func (r procedureRequest) field(name string) string { return stringField(r.params, name) }

// procedureHandler answers one served procedure.
type procedureHandler func(s *LocalSessionServer, ctx context.Context, request procedureRequest) (any, error)

// AppServerReady is the line `agents app-server` prints on stdout once its socket accepts connections.
type AppServerReady struct {
	Ready      bool   `json:"ready"`
	Socket     string `json:"socket"`
	AgentName  string `json:"agentName"`
	SDKVersion string `json:"sdkVersion"`
	PID        int    `json:"pid"`
}

// LocalSessionServer answers the Session procedures of one local runtime's Sessions.
type LocalSessionServer struct {
	agent     *agents.Agent
	transport agents.Transport
	runtime   *agents.LocalRuntime
	mu        sync.Mutex
	// listingOwner binds the cursors of this server's listings to it.
	listingOwner string
}

// NewLocalSessionServer returns a server of agent's Sessions on runtime.
func NewLocalSessionServer(agent *agents.Agent, runtime *agents.LocalRuntime) *LocalSessionServer {
	if runtime == nil {
		runtime = agents.DefaultLocalRuntime()
	}
	return &LocalSessionServer{agent: agent.OnRuntime(runtime), transport: runtime.Transport(), runtime: runtime,
		listingOwner: newListingOwner()}
}

// Handle answers one request.
func (s *LocalSessionServer) Handle(ctx context.Context, method string, params json.RawMessage) (any, error) {
	result, err := s.dispatch(ctx, method, params)
	if err != nil {
		return nil, wireError(method, err)
	}
	return result, nil
}

func (s *LocalSessionServer) dispatch(ctx context.Context, method string, params json.RawMessage) (any, error) {
	switch {
	case method == socket.CreateSessionMethod:
		return s.createSession(ctx, params)
	case method == socket.EventsReadMethod:
		return s.readEvents(ctx, params)
	case method == socket.InfoMethod:
		return s.info()
	case method == "app_server/session/start":
		return nil, agents.NewUnsupportedSessionProcedureError(method, Backend,
			"the agent belongs to the served project; start a Session with "+socket.CreateSessionMethod)
	}
	handler, ok := servedProcedures[method]
	if !ok {
		return nil, &unixjsonrpc.Error{Code: unixjsonrpc.MethodNotFound, Message: fmt.Sprintf("no method %s", pyfmt.Repr(method))}
	}
	return s.forward(ctx, method, params, handler)
}

// createSession starts a Session of the served agent.
func (s *LocalSessionServer) createSession(ctx context.Context, params json.RawMessage) (any, error) {
	var request struct {
		History       []json.RawMessage                 `json:"history"`
		Agent         *agents.SessionAgentCustomization `json:"agent"`
		SessionInputs map[string]json.RawMessage        `json:"sessionInputs"`
	}
	if len(params) > 0 && string(params) != "null" {
		if err := json.Unmarshal(params, &request); err != nil {
			return nil, &unixjsonrpc.Error{Code: unixjsonrpc.InvalidParams, Message: "invalid agents/session/create params: " + err.Error()}
		}
	}
	start := agents.StartRequest{Agent: request.Agent}
	if request.Agent != nil {
		if err := request.Agent.Validate(); err != nil {
			return nil, err
		}
	}
	if len(request.SessionInputs) > 0 {
		declared, err := s.agent.DeclaredSessionInputIDs()
		if err != nil {
			return nil, err
		}
		var unknown []string
		for inputID := range request.SessionInputs {
			if !slices.Contains(declared, inputID) {
				unknown = append(unknown, inputID)
			}
		}
		if len(unknown) > 0 {
			slices.Sort(unknown)
			return nil, &unixjsonrpc.Error{Code: unixjsonrpc.InvalidParams,
				Message: "the served agent declares no Session input " + pyfmt.ListRepr(unknown)}
		}
		start.SessionInputs = request.SessionInputs
	}
	for _, raw := range request.History {
		entry, err := agents.DecodeHistoryImportEntry(raw)
		if err != nil {
			return nil, &unixjsonrpc.Error{Code: unixjsonrpc.InvalidParams, Message: "invalid agents/session/create params: " + err.Error()}
		}
		start.History = append(start.History, entry)
	}
	sessionID, _, err := s.transport.StartSession(ctx, s.agent, start)
	if err != nil {
		return nil, err
	}
	info, err := s.transport.SessionInfo(ctx, sessionID)
	if err != nil {
		_ = s.transport.Cancel(ctx, sessionID)
		return nil, err
	}
	events, _, err := s.transport.ReadEvents(ctx, sessionID, "")
	if err != nil {
		return nil, err
	}
	lastEventID := ""
	if len(events) > 0 {
		lastEventID = events[len(events)-1].Header().ID
	}
	state, err := sessionState(info, events)
	if err != nil {
		return nil, err
	}
	return map[string]any{"state": state, "lastEventId": lastEventID}, nil
}

// readEvents long-polls one batch of a Session's events.
func (s *LocalSessionServer) readEvents(ctx context.Context, params json.RawMessage) (any, error) {
	var raw map[string]json.RawMessage
	if len(params) > 0 && string(params) != "null" {
		if err := json.Unmarshal(params, &raw); err != nil {
			return nil, &unixjsonrpc.Error{Code: unixjsonrpc.InvalidParams, Message: "invalid app_server/session/events/read params: " + err.Error()}
		}
	}
	wait := DefaultEventsWaitSeconds
	if value, ok := raw["waitSeconds"]; ok {
		if err := json.Unmarshal(value, &wait); err != nil || wait < 0 {
			return nil, &unixjsonrpc.Error{Code: unixjsonrpc.InvalidParams, Message: fmt.Sprintf("waitSeconds must be >= 0, got %s", string(value))}
		}
	}
	var request struct {
		SessionID    string  `json:"sessionId"`
		AfterEventID *string `json:"afterEventId"`
	}
	encoded, _ := json.Marshal(raw)
	if err := json.Unmarshal(encoded, &request); err != nil {
		return nil, &unixjsonrpc.Error{Code: unixjsonrpc.InvalidParams, Message: "invalid app_server/session/events/read params: " + err.Error()}
	}
	after := ""
	if request.AfterEventID != nil {
		after = *request.AfterEventID
	}
	deadline := time.Now().Add(time.Duration(min(wait, MaxEventsWaitSeconds) * float64(time.Second)))
	for {
		events, ended, err := s.transport.ReadEvents(ctx, request.SessionID, after)
		if err != nil {
			return nil, err
		}
		if len(events) > 0 || ended || time.Now().After(deadline) {
			batch := make([]any, 0, len(events))
			for _, event := range events {
				batch = append(batch, event)
			}
			return map[string]any{"batch": map[string]any{"events": batch}, "streamEnded": ended}, nil
		}
		changed, err := s.transport.Watch(ctx, request.SessionID)
		if err != nil {
			return nil, err
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return map[string]any{"batch": map[string]any{"events": []any{}}, "streamEnded": ended}, nil
		}
		timer := time.NewTimer(remaining)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-changed:
			timer.Stop()
		case <-timer.C:
		}
	}
}

// info is the server's own description: the procedures it dispatches, by namespace.
func (s *LocalSessionServer) info() (any, error) {
	namespaces := map[string][]string{}
	for method := range servedProcedures {
		namespace := namespaceOf(method)
		namespaces[namespace] = append(namespaces[namespace], method)
	}
	for _, method := range []string{socket.EventsReadMethod, socket.CreateSessionMethod} {
		namespace := namespaceOf(method)
		namespaces[namespace] = append(namespaces[namespace], method)
	}
	capabilities := map[string]any{}
	for namespace, methods := range namespaces {
		slices.Sort(methods)
		capabilities[namespace] = map[string]any{"version": 1, "procedures": methods}
	}
	return map[string]any{"serverInfo": map[string]any{"name": "local", "version": agents.Version},
		"capabilities": capabilities}, nil
}

func namespaceOf(method string) string {
	for i := 0; i < len(method); i++ {
		if method[i] == '/' {
			if j := strings.IndexByte(method[i+1:], '/'); j >= 0 {
				return method[:i+1+j]
			}
		}
	}
	return method
}

// forward decodes a served procedure's params and runs its handler on the local runtime.
func (s *LocalSessionServer) forward(ctx context.Context, method string, params json.RawMessage,
	handler procedureHandler) (any, error) {
	var decoded map[string]json.RawMessage
	if len(params) > 0 && string(params) != "null" {
		if err := json.Unmarshal(params, &decoded); err != nil {
			return nil, &unixjsonrpc.Error{Code: unixjsonrpc.InvalidParams, Message: "invalid " + method + " params: " + err.Error()}
		}
	}
	return handler(s, ctx, procedureRequest{method: method, sessionID: stringField(decoded, "sessionId"), params: decoded})
}

// readSession returns the Session's state and its last event id.
func (s *LocalSessionServer) readSession(ctx context.Context, request procedureRequest) (any, error) {
	info, err := s.transport.SessionInfo(ctx, request.sessionID)
	if err != nil {
		return nil, err
	}
	entries, err := s.transport.History(ctx, request.sessionID)
	if err != nil {
		return nil, err
	}
	events, _, err := s.transport.ReadEvents(ctx, request.sessionID, "")
	if err != nil {
		return nil, err
	}
	state, err := sessionState(info, events, entries...)
	if err != nil {
		return nil, err
	}
	lastEventID := ""
	if len(events) > 0 {
		lastEventID = events[len(events)-1].Header().ID
	}
	return map[string]any{"state": state, "lastEventId": lastEventID}, nil
}

// listHistory lists the Session's history entries, of one Turn when turnId is set.
func (s *LocalSessionServer) listHistory(ctx context.Context, request procedureRequest) (any, error) {
	entries, err := s.transport.History(ctx, request.sessionID)
	if err != nil {
		return nil, err
	}
	turnID := request.field("turnId")
	items := make([]any, 0, len(entries))
	for _, entry := range entries {
		if turnID != "" && entryTurnID(entry) != turnID {
			continue
		}
		items = append(items, entry)
	}
	return map[string]any{"page": map[string]any{"items": items}}, nil
}

// listTurns lists the state of each Turn the Session's events name.
func (s *LocalSessionServer) listTurns(ctx context.Context, request procedureRequest) (any, error) {
	events, _, err := s.transport.ReadEvents(ctx, request.sessionID, "")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	turns := make([]any, 0)
	for _, event := range events {
		header := event.Header()
		if header.TurnID == nil || seen[*header.TurnID] {
			continue
		}
		seen[*header.TurnID] = true
		state, err := s.transport.ReadTurn(ctx, request.sessionID, *header.TurnID)
		if err != nil {
			continue
		}
		turns = append(turns, state)
	}
	return map[string]any{"page": map[string]any{"items": turns}}, nil
}

// sendMessage sends a message, starting a Turn or queueing it.
func (s *LocalSessionServer) sendMessage(ctx context.Context, request procedureRequest) (any, error) {
	content, err := contentOf(request.params)
	if err != nil {
		return nil, err
	}
	turnID, started, err := s.transport.SendMessage(ctx, request.sessionID, content, nil, request.field("idempotencyKey"))
	if err != nil {
		return nil, err
	}
	return map[string]any{"turnId": turnID, "started": started}, nil
}

// upsertInstructions sets the instructions under a key.
func (s *LocalSessionServer) upsertInstructions(ctx context.Context, request procedureRequest) (any, error) {
	key := request.field("key")
	content := request.field("content")
	if err := s.transport.UpsertInstructions(ctx, request.sessionID, key, content, request.field("idempotencyKey")); err != nil {
		return nil, err
	}
	return map[string]any{"key": key}, nil
}

// deleteInstructions removes the instructions under a key.
func (s *LocalSessionServer) deleteInstructions(ctx context.Context, request procedureRequest) (any, error) {
	key := request.field("key")
	if err := s.transport.DeleteInstructions(ctx, request.sessionID, key, request.field("idempotencyKey")); err != nil {
		return nil, err
	}
	return map[string]any{"key": key}, nil
}

// startTurn starts a Turn, refused while one runs.
func (s *LocalSessionServer) startTurn(ctx context.Context, request procedureRequest) (any, error) {
	content, err := contentOf(request.params)
	if err != nil {
		return nil, err
	}
	turnID, busy, err := s.transport.StartTurn(ctx, request.sessionID, content, request.field("idempotencyKey"), nil)
	if busy != nil {
		return nil, agents.NewSessionTurnActiveError("A Turn is already running", busy.ActiveTurnID)
	}
	if err != nil {
		return nil, err
	}
	return map[string]any{"turn": map[string]any{"id": turnID}}, nil
}

// steerTurn adds content to the running Turn.
func (s *LocalSessionServer) steerTurn(ctx context.Context, request procedureRequest) (any, error) {
	content, err := contentOf(request.params)
	if err != nil {
		return nil, err
	}
	if _, err := s.transport.Steer(ctx, request.sessionID, request.field("turnId"), content); err != nil {
		return nil, err
	}
	return map[string]any{}, nil
}

// interruptTurn interrupts a Turn.
func (s *LocalSessionServer) interruptTurn(ctx context.Context, request procedureRequest) (any, error) {
	if _, err := s.transport.Interrupt(ctx, request.sessionID, request.field("turnId")); err != nil {
		return nil, err
	}
	return map[string]any{}, nil
}

// answerCallback answers a pending callback.
func (s *LocalSessionServer) answerCallback(ctx context.Context, request procedureRequest) (any, error) {
	callbackID := request.field("callbackId")
	answer, err := answerOf(request.params)
	if err != nil {
		return nil, err
	}
	outcome, err := s.transport.Answer(ctx, request.sessionID, callbackID, answer)
	if err != nil {
		return nil, err
	}
	return outcome, nil
}

// cancelSession cancels the Session.
func (s *LocalSessionServer) cancelSession(ctx context.Context, request procedureRequest) (any, error) {
	if err := s.transport.Cancel(ctx, request.sessionID); err != nil {
		return nil, err
	}
	return map[string]any{}, nil
}

// unsupportedConfig refuses the config procedures: this server keeps no session config.
func (s *LocalSessionServer) unsupportedConfig(ctx context.Context, request procedureRequest) (any, error) {
	return nil, agents.NewUnsupportedSessionProcedureError(request.method, Backend, "this server keeps no session config")
}

func stringField(request map[string]json.RawMessage, name string) string {
	var value string
	if raw, ok := request[name]; ok {
		_ = json.Unmarshal(raw, &value)
	}
	return value
}

// contentOf reads a request's message content.
func contentOf(request map[string]json.RawMessage) (agents.ContentBlocks, error) {
	raw, ok := request["content"]
	if !ok {
		raw, ok = request["message"]
	}
	if !ok {
		return nil, &unixjsonrpc.Error{Code: unixjsonrpc.InvalidParams, Message: "the message has no content"}
	}
	var blocks []json.RawMessage
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil, &unixjsonrpc.Error{Code: unixjsonrpc.InvalidParams, Message: "invalid content: " + err.Error()}
	}
	content := make(agents.ContentBlocks, 0, len(blocks))
	for _, block := range blocks {
		decoded, err := agents.DecodeContentBlock(block)
		if err != nil {
			return nil, &unixjsonrpc.Error{Code: unixjsonrpc.InvalidParams, Message: "invalid content: " + err.Error()}
		}
		content = append(content, decoded)
	}
	return content, nil
}

// answerOf reads a callback answer: an approval decision, a sign-in answer or a client tool's result.
func answerOf(request map[string]json.RawMessage) (any, error) {
	if raw, ok := request["output"]; ok {
		var output map[string]json.RawMessage
		if err := json.Unmarshal(raw, &output); err == nil {
			if _, has := output["decision"]; has {
				answer, err := agents.DecodeApprovalAnswer(raw)
				if err != nil {
					return nil, &unixjsonrpc.Error{Code: unixjsonrpc.InvalidParams, Message: err.Error()}
				}
				return answer, nil
			}
			if _, has := output["connected"]; has {
				var signIn agents.SignInAnswer
				if err := json.Unmarshal(raw, &signIn); err == nil {
					return signIn, nil
				}
			}
		}
		return agents.ToolResult{StructuredContent: raw, Content: agents.UserText("done")}, nil
	}
	if raw, ok := request["error"]; ok {
		var problem agents.ProtocolError
		if err := json.Unmarshal(raw, &problem); err == nil {
			return agents.ToolResult{IsError: true, Content: agents.ContentBlocks{agents.TextBlock(problem.Message)}}, nil
		}
	}
	return nil, &unixjsonrpc.Error{Code: unixjsonrpc.InvalidParams, Message: "a callback result needs an output or an error"}
}

// sessionState is the SessionState of a session on the wire: its info under "session", its history and its
// turns.
func sessionState(info agents.SessionInfo, events []agents.Event, history ...agents.Entry) (map[string]any, error) {
	encoded, err := json.Marshal(info)
	if err != nil {
		return nil, err
	}
	var session map[string]any
	if err := json.Unmarshal(encoded, &session); err != nil {
		return nil, err
	}
	turns := map[string]any{}
	for _, event := range events {
		if ended, ok := event.(agents.TurnEnded); ok && ended.TurnID != nil {
			turns[*ended.TurnID] = ended.State
		}
	}
	items := make([]any, 0, len(history))
	for _, entry := range history {
		items = append(items, entry)
	}
	return map[string]any{"session": session, "turns": turns,
		"history": map[string]any{"items": items}}, nil
}

func entryTurnID(entry agents.Entry) string {
	switch e := entry.(type) {
	case agents.MessageEntry:
		if e.TurnID != nil {
			return *e.TurnID
		}
	case agents.ToolCallEntry:
		if e.TurnID != nil {
			return *e.TurnID
		}
	case agents.ToolResultEntry:
		if e.TurnID != nil {
			return *e.TurnID
		}
	}
	return ""
}

// wireError turns a procedure's error into the JSON-RPC error the server answers.
func wireError(method string, err error) error {
	var rpcErr *unixjsonrpc.Error
	if errors.As(err, &rpcErr) {
		return err
	}
	var unsupported *agents.UnsupportedSessionProcedureError
	if errors.As(err, &unsupported) {
		return &unixjsonrpc.Error{Code: unixjsonrpc.ServerError, Message: unsupported.Message,
			Data: map[string]any{"error": "UnsupportedSessionProcedureError", "method": unsupported.Method,
				"backend": unsupported.Backend, "reason": unsupported.Reason}}
	}
	var conflict *agents.SessionIdempotencyConflictError
	if errors.As(err, &conflict) {
		return &unixjsonrpc.Error{Code: unixjsonrpc.ServerError, Message: conflict.Message,
			Data: map[string]any{"error": "SessionIdempotencyConflictError", "idempotencyKey": conflict.IdempotencyKey}}
	}
	var active *agents.SessionTurnActiveError
	if errors.As(err, &active) {
		return &unixjsonrpc.Error{Code: unixjsonrpc.ServerError, Message: active.Message,
			Data: map[string]any{"error": "SessionTurnActiveError", "activeTurnId": active.ActiveTurnID}}
	}
	var rejected *agents.SessionMessageRejectedError
	if errors.As(err, &rejected) {
		data := map[string]any{"error": "SessionMessageRejectedError"}
		if rejected.Code != "" {
			data["code"] = rejected.Code
		}
		if rejected.UploadID != "" {
			data["uploadId"] = rejected.UploadID
		}
		return &unixjsonrpc.Error{Code: unixjsonrpc.ServerError, Message: rejected.Message, Data: data}
	}
	var instructions *agents.SessionInstructionsRejectedError
	if errors.As(err, &instructions) {
		data := map[string]any{"error": "SessionInstructionsRejectedError", "message": instructions.Message}
		if instructions.Code != "" {
			data["code"] = instructions.Code
		}
		return &unixjsonrpc.Error{Code: unixjsonrpc.ServerError, Message: instructions.Message, Data: data}
	}
	if name := socket.WireErrorName(err); name != "" {
		return &unixjsonrpc.Error{Code: unixjsonrpc.ServerError, Message: err.Error(),
			Data: map[string]any{"error": name}}
	}
	return &unixjsonrpc.Error{Code: unixjsonrpc.ServerError, Message: fmt.Sprintf("%T: %v", err, err),
		Data: map[string]any{"error": "SessionProcedureError"}}
}

// ServeApp serves agent's Sessions on socketPath until ctx is done. A stale socket at that path is replaced;
// anything else that holds it is refused. onReady is called once the socket accepts connections.
func ServeApp(ctx context.Context, agent *agents.Agent, socketPath, environmentSocket string,
	onReady func(AppServerReady)) error {
	// The server's own runtime, as Python's serve binds a new local runtime: its catalog lists only the Sessions it
	// serves, and they end when it stops.
	runtime, err := agents.NewLocalRuntime(agents.LocalRuntimeOptions{})
	if err != nil {
		return err
	}
	defer runtime.Close()
	server := NewLocalSessionServer(agent, runtime)
	if err := removeStaleSocket(socketPath); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(socketPath), 0o700); err != nil {
		return fmt.Errorf("cannot create the folder of %s: %w", socketPath, err)
	}
	listener, err := listenPrivate(socketPath)
	if err != nil {
		return fmt.Errorf("another server may be listening on %s; choose another --session-socket path: %w", socketPath, err)
	}
	if err := os.Chmod(socketPath, 0o600); err != nil {
		_ = listener.Close()
		return fmt.Errorf("cannot restrict %s to its owner: %w", socketPath, err)
	}
	identity, _ := socketIdentity(socketPath)
	serveCtx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				unixjsonrpc.Serve(serveCtx, conn, server.Handle)
			}()
		}
	}()
	if onReady != nil {
		onReady(AppServerReady{Ready: true, Socket: socketPath, AgentName: agent.Name(), SDKVersion: agents.Version, PID: os.Getpid()})
	}
	<-serveCtx.Done()
	cancel()
	_ = listener.Close()
	if current, ok := socketIdentity(socketPath); ok && current == identity {
		_ = os.Remove(socketPath)
	}
	wg.Wait()
	return nil
}

// removeStaleSocket removes a socket a previous server left at path; it refuses to replace anything else.
func removeStaleSocket(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return nil
	}
	if info.Mode()&os.ModeSocket == 0 {
		return fmt.Errorf("%s exists and is not a Unix socket; choose another --session-socket path", path)
	}
	probe, err := net.DialTimeout("unix", path, 200*time.Millisecond)
	if err == nil {
		_ = probe.Close()
		return fmt.Errorf("another server is listening on %s; choose another --session-socket path", path)
	}
	return os.Remove(path)
}
