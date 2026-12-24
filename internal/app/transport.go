package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/transport/socket"
)

// The transport of a chat with a project's own process: the project's binary runs as an app server, and the
// CLI drives its Sessions over the socket with internal/transport/socket, behind the agents.Transport seam so
// the Session handles work as they do on any host.

// socketTransport is agents.Transport over an app server's socket.
type socketTransport struct {
	client *socket.Transport
	stop   func()
	once   sync.Once
	// cursors holds, by session, the last event ReadEvents returned: Watch long-polls for the events after it.
	cursorsMu sync.Mutex
	cursors   map[string]string
}

// Backend names the host.
func (t *socketTransport) Backend() string { return Backend }

// Open makes sessionID ready for calls.
func (t *socketTransport) Open(ctx context.Context, _ *agents.Agent, sessionID string) error {
	_, err := t.client.Call(ctx, "app_server/session/read", map[string]any{"sessionId": sessionID})
	return err
}

// StartSession starts a Session of the served agent.
func (t *socketTransport) StartSession(ctx context.Context, _ *agents.Agent, request agents.StartRequest) (string, string, error) {
	params := map[string]any{}
	if len(request.History) > 0 {
		history := make([]any, 0, len(request.History))
		for _, entry := range request.History {
			encoded, err := json.Marshal(entry)
			if err != nil {
				return "", "", err
			}
			history = append(history, json.RawMessage(encoded))
		}
		params["history"] = history
	}
	if len(request.SessionInputs) > 0 {
		params["sessionInputs"] = request.SessionInputs
	}
	if request.Agent != nil {
		params["agent"] = request.Agent
	}
	result, err := t.client.Call(ctx, socket.CreateSessionMethod, params)
	if err != nil {
		return "", "", err
	}
	sessionID := socket.CreatedSessionID(result)
	if sessionID == "" {
		return "", "", agents.NewSdkError("the app server created a session without an ID")
	}
	if len(request.Message) > 0 {
		turnID, _, err := t.SendMessage(ctx, sessionID, request.Message, nil, request.IdempotencyKey)
		return sessionID, turnID, err
	}
	return sessionID, "", nil
}

func (t *socketTransport) StartTurn(ctx context.Context, sessionID string, content agents.ContentBlocks, idempotencyKey string,
	outputSchema json.RawMessage) (string, *agents.Busy, error) {
	result, err := t.client.Call(ctx, "app_server/session/turn/start", map[string]any{"sessionId": sessionID,
		"content": content, "idempotencyKey": idempotencyKey})
	if err != nil {
		var active *agents.SessionTurnActiveError
		if errors.As(err, &active) {
			return "", &agents.Busy{SessionID: sessionID, ActiveTurnID: active.ActiveTurnID}, nil
		}
		return "", nil, err
	}
	var reply struct {
		Turn struct {
			ID string `json:"id"`
		} `json:"turn"`
	}
	if err := json.Unmarshal(result, &reply); err != nil {
		return "", nil, err
	}
	return reply.Turn.ID, nil, nil
}

func (t *socketTransport) SendMessage(ctx context.Context, sessionID string, content agents.ContentBlocks, contextText *string,
	idempotencyKey string) (string, bool, error) {
	result, err := t.client.Call(ctx, "app_server/session/message/send", map[string]any{"sessionId": sessionID,
		"content": content, "idempotencyKey": idempotencyKey})
	if err != nil {
		return "", false, err
	}
	var reply struct {
		TurnID  string `json:"turnId"`
		Started bool   `json:"started"`
	}
	if err := json.Unmarshal(result, &reply); err != nil {
		return "", false, err
	}
	return reply.TurnID, reply.Started, nil
}

func (t *socketTransport) Steer(ctx context.Context, sessionID, turnID string, content agents.ContentBlocks) (*agents.TurnConflict, error) {
	_, err := t.client.Call(ctx, "app_server/session/turn/steer", map[string]any{"sessionId": sessionID,
		"turnId": turnID, "content": content})
	return nil, err
}

func (t *socketTransport) Interrupt(ctx context.Context, sessionID, turnID string) (*agents.TurnConflict, error) {
	_, err := t.client.Call(ctx, "app_server/session/turn/interrupt", map[string]any{"sessionId": sessionID,
		"turnId": turnID})
	return nil, err
}

func (t *socketTransport) Cancel(ctx context.Context, sessionID string) error {
	_, err := t.client.Call(ctx, socket.CancelMethod, map[string]any{"sessionId": sessionID})
	return err
}

func (t *socketTransport) Answer(ctx context.Context, sessionID, callbackID string, answer any) (agents.AnswerOutcome, error) {
	result, err := t.client.Call(ctx, "app_server/session/callback/result", map[string]any{"sessionId": sessionID,
		"callbackId": callbackID, "output": answer})
	if err != nil {
		return nil, err
	}
	var outcome struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(result, &outcome) != nil {
		return agents.Answered{SessionID: sessionID, CallbackID: callbackID}, nil
	}
	switch outcome.Type {
	case "already_settled":
		return agents.AlreadySettled{SessionID: sessionID, CallbackID: callbackID}, nil
	case "not_found":
		return agents.NotFound{SessionID: sessionID, CallbackID: callbackID}, nil
	}
	return agents.Answered{SessionID: sessionID, CallbackID: callbackID}, nil
}

func (t *socketTransport) Callback(ctx context.Context, sessionID, callbackID string) (agents.OpenCallback, bool, error) {
	events, _, err := t.ReadEvents(ctx, sessionID, "")
	if err != nil {
		return nil, false, err
	}
	for _, event := range events {
		if opened, ok := event.(agents.CallbackOpened); ok && opened.Callback.Header().ID == callbackID {
			return opened.Callback, true, nil
		}
	}
	return nil, false, nil
}

func (t *socketTransport) UpsertInstructions(ctx context.Context, sessionID, key, content, idempotencyKey string) error {
	_, err := t.client.Call(ctx, "app_server/session/instructions/upsert", map[string]any{"sessionId": sessionID,
		"key": key, "content": content, "idempotencyKey": idempotencyKey})
	return err
}

func (t *socketTransport) DeleteInstructions(ctx context.Context, sessionID, key, idempotencyKey string) error {
	_, err := t.client.Call(ctx, "app_server/session/instructions/delete", map[string]any{"sessionId": sessionID,
		"key": key, "idempotencyKey": idempotencyKey})
	return err
}

func (t *socketTransport) ReadTurn(ctx context.Context, sessionID, turnID string) (agents.TurnState, error) {
	result, err := t.client.Call(ctx, "app_server/session/turns/list", map[string]any{"sessionId": sessionID})
	if err != nil {
		return nil, err
	}
	var page struct {
		Page struct {
			Items []json.RawMessage `json:"items"`
		} `json:"page"`
	}
	if err := json.Unmarshal(result, &page); err != nil {
		return nil, err
	}
	for _, raw := range page.Page.Items {
		state, err := agents.DecodeTurnState(raw)
		if err != nil {
			continue
		}
		if state.Record().TurnID == turnID {
			return state, nil
		}
	}
	return nil, agents.NewTurnNotFoundError(sessionID, turnID)
}

func (t *socketTransport) LastTurn(ctx context.Context, sessionID string) (string, error) {
	result, err := t.client.Call(ctx, "app_server/session/read", map[string]any{"sessionId": sessionID})
	if err != nil {
		return "", err
	}
	var read struct {
		State struct {
			Turns map[string]json.RawMessage `json:"turns"`
		} `json:"state"`
	}
	if err := json.Unmarshal(result, &read); err != nil {
		return "", err
	}
	last := ""
	for id := range read.State.Turns {
		if last == "" || id > last {
			last = id
		}
	}
	return last, nil
}

func (t *socketTransport) ReadEvents(ctx context.Context, sessionID, after string) ([]agents.Event, bool, error) {
	params := map[string]any{"sessionId": sessionID, "waitSeconds": 0}
	if after != "" {
		params["afterEventId"] = after
	}
	result, err := t.client.Call(ctx, socket.EventsReadMethod, params)
	if err != nil {
		return nil, false, err
	}
	var read struct {
		Batch struct {
			Events []json.RawMessage `json:"events"`
		} `json:"batch"`
		StreamEnded bool `json:"streamEnded"`
	}
	if err := json.Unmarshal(result, &read); err != nil {
		return nil, false, err
	}
	events := make([]agents.Event, 0, len(read.Batch.Events))
	for _, raw := range read.Batch.Events {
		event, err := agents.DecodeEvent(raw)
		if err != nil {
			return nil, false, err
		}
		events = append(events, event)
	}
	if len(events) > 0 {
		t.cursorsMu.Lock()
		if t.cursors == nil {
			t.cursors = map[string]string{}
		}
		t.cursors[sessionID] = events[len(events)-1].Header().ID
		t.cursorsMu.Unlock()
	}
	return events, read.StreamEnded, nil
}

// Watch returns a channel closed at the session's next change: the app server long-polls the events after the
// last one ReadEvents returned, so the channel closes once a newer event exists, or after the poll's wait.
func (t *socketTransport) Watch(ctx context.Context, sessionID string) (<-chan struct{}, error) {
	params := map[string]any{"sessionId": sessionID, "waitSeconds": DefaultEventsWaitSeconds}
	t.cursorsMu.Lock()
	if after := t.cursors[sessionID]; after != "" {
		params["afterEventId"] = after
	}
	t.cursorsMu.Unlock()
	changed := make(chan struct{})
	go func() {
		defer close(changed)
		_, _ = t.client.Call(ctx, socket.EventsReadMethod, params)
	}()
	return changed, nil
}

// Subagents lists the session's direct subagents, newest first, reading app_server/subagents/list page by page
// (Python Session.subagents).
func (t *socketTransport) Subagents(ctx context.Context, sessionID string) ([]agents.SessionInfo, error) {
	var out []agents.SessionInfo
	var cursor *string
	for {
		result, err := t.client.Call(ctx, SubagentsListMethod, map[string]any{"parentSessionId": sessionID,
			"page": map[string]any{"cursor": cursor, "limit": defaultListPageLimit}})
		if err != nil {
			return nil, err
		}
		var page wirePage[wireSubagentSession]
		if err := json.Unmarshal(result, &page); err != nil {
			return nil, fmt.Errorf("%s: %w", SubagentsListMethod, err)
		}
		for _, item := range page.Items {
			info, err := fromWireSession(item.Session)
			if err != nil {
				return nil, err
			}
			out = append(out, info)
		}
		if page.NextCursor == nil {
			return out, nil
		}
		cursor = page.NextCursor
	}
}

func (t *socketTransport) SessionInfo(ctx context.Context, sessionID string) (agents.SessionInfo, error) {
	result, err := t.client.Call(ctx, "app_server/session/read", map[string]any{"sessionId": sessionID})
	if err != nil {
		return agents.SessionInfo{}, err
	}
	var read struct {
		State struct {
			Session json.RawMessage `json:"session"`
		} `json:"state"`
	}
	if err := json.Unmarshal(result, &read); err != nil {
		return agents.SessionInfo{}, err
	}
	var info agents.SessionInfo
	if err := json.Unmarshal(read.State.Session, &info); err != nil {
		return agents.SessionInfo{}, err
	}
	return info, nil
}

// ListSessions lists the served sessions of a scope, newest first, reading app_server/catalog/list page by page and
// keeping those in params.Status, up to params.Limit (Python listing._catalog_params and _iterate).
func (t *socketTransport) ListSessions(ctx context.Context, params agents.ListSessionsParams) ([]agents.SessionInfo, error) {
	scope := map[string]any{"type": "roots"}
	switch params.Scope {
	case agents.ScopeChildren:
		scope = map[string]any{"type": "direct_children", "parentSessionId": params.Parent}
	case agents.ScopeTree:
		scope = map[string]any{"type": "tree", "rootSessionId": params.Root}
	}
	// Without a status filter, a page larger than the limit reads sessions that are never given.
	pageSize := sessionListingPageSize
	if params.Limit > 0 && params.Status == "" {
		pageSize = min(params.Limit, sessionListingPageSize)
	}
	var out []agents.SessionInfo
	var cursor *string
	for {
		result, err := t.client.Call(ctx, CatalogListMethod, map[string]any{"scope": scope, "includeArchived": false,
			"page": map[string]any{"cursor": cursor, "limit": pageSize}})
		if err != nil {
			return nil, err
		}
		var page wirePage[wireSession]
		if err := json.Unmarshal(result, &page); err != nil {
			return nil, fmt.Errorf("%s: %w", CatalogListMethod, err)
		}
		for _, item := range page.Items {
			info, err := fromWireSession(item)
			if err != nil {
				return nil, err
			}
			if params.Status != "" && info.Status != params.Status {
				continue
			}
			out = append(out, info)
			if params.Limit > 0 && len(out) >= params.Limit {
				return out, nil
			}
		}
		if page.NextCursor == nil {
			return out, nil
		}
		cursor = page.NextCursor
	}
}

// sessionListingPageSize is the page size of a catalog listing (Python listing._PAGE_SIZE).
const sessionListingPageSize = 200

func (t *socketTransport) History(ctx context.Context, sessionID string) ([]agents.Entry, error) {
	result, err := t.client.Call(ctx, "app_server/session/history/list", map[string]any{"sessionId": sessionID})
	if err != nil {
		return nil, err
	}
	var page struct {
		Page struct {
			Items []json.RawMessage `json:"items"`
		} `json:"page"`
	}
	if err := json.Unmarshal(result, &page); err != nil {
		return nil, err
	}
	entries := make([]agents.Entry, 0, len(page.Page.Items))
	for _, raw := range page.Page.Items {
		entry, err := agents.DecodeEntry(raw)
		if err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// Close stops the project's app server.
func (t *socketTransport) Close() {
	t.once.Do(func() {
		if t.stop != nil {
			t.stop()
		}
	})
}

// StartProjectServer runs the project's binary as an app server and returns its socket's path and a stop function.
func StartProjectServer(ctx context.Context, app *AgentApp) (string, func(), error) {
	dir, err := os.MkdirTemp("", "agents-chat-")
	if err != nil {
		return "", nil, err
	}
	socketPath := dir + "/agent-sessions.sock"
	cmd := exec.CommandContext(ctx, app.Binary)
	cmd.Dir = app.Root
	cmd.Env = append(os.Environ(), agents.ServeModeEnv+"="+agents.ServeModeAppServer,
		agents.SessionSocketEnv+"="+socketPath)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(dir)
		return "", nil, err
	}
	stop := func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		_ = os.RemoveAll(dir)
	}
	waitCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if err := socket.WaitUntilServed(waitCtx, socketPath); err != nil {
		stop()
		return "", nil, fmt.Errorf("the project's agent did not start: %w", err)
	}
	return socketPath, stop, nil
}

// newSocketTransport returns the transport of the app server at socketPath.
func newSocketTransport(socketPath string, stop func()) *socketTransport {
	return &socketTransport{client: socket.New(socketPath, 0), stop: stop}
}

// NewSocketTransportForTest returns the transport of the app server at socketPath, for tests.
func NewSocketTransportForTest(socketPath string) agents.Transport {
	return newSocketTransport(socketPath, nil)
}
