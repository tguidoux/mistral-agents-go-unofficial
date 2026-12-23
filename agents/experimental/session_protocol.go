// Package experimental is the experimental API of the Agents SDK (Python mistralai.agents.experimental): the
// raw Session protocol client under the session handles. A minor release may change it.
package experimental

import (
	"context"
	"encoding/json"
	"iter"
	"sync"

	"github.com/tguidoux/mistralai-agents-go/agents"
)

// The raw Session protocol client (Python experimental/session_protocol.py): attach(session) gives a
// SessionClient for an agents.Session handle. Its methods send one Session protocol procedure each and
// return the protocol's own models, with the protocol's errors. Use it for what the handles do not do yet:
// answer a client tool, upload a file for a session, rename or archive a session, list its turns, read its
// history page by page.

// ApprovalResult is the answer to an approval: AnswerCallback sends it (Python ApprovalResult). Answer is
// agents.AllowApproval or agents.DenyApproval; an approval takes no other answer.
type ApprovalResult struct {
	CallbackID string
	Answer     agents.ApprovalAnswer
}

// SessionClient is the raw Session protocol client of one session. Get one with Attach. Close it when done:
// that stops its event stream and leaves the session running.
type SessionClient struct {
	sessionID   string
	transport   agents.Transport
	session     *agents.Session
	mu          sync.Mutex
	lastEventID string
	closed      bool
}

// Attach returns the raw protocol client of a session handle. It sends no request.
func Attach(session *agents.Session) *SessionClient {
	return &SessionClient{sessionID: session.ID(), transport: session.Transport(), session: session}
}

// SessionID is the session's ID.
func (c *SessionClient) SessionID() string { return c.sessionID }

// LastEventID is the ID of the last event Events yielded, or of the state ReadSession read, or "" before
// either.
func (c *SessionClient) LastEventID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastEventID
}

// Close stops the client's event stream and leaves the session running.
func (c *SessionClient) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed = true
}

// InfoResponse is what the host supports (Python InfoResponse): the server's name and version, and the
// procedures it serves by capability.
type InfoResponse struct {
	ServerInfo   ServerInfo
	Capabilities map[string][]string
}

// ServerInfo names the host and its version.
type ServerInfo struct {
	Name    string
	Version string
}

// sessionProcedures are the session procedures every transport serves.
var sessionProcedures = []string{"app_server/session/read", "app_server/session/history/list",
	"app_server/session/turns/list", "app_server/session/message/send", "app_server/session/instructions/upsert",
	"app_server/session/instructions/delete", "app_server/session/turn/start", "app_server/session/turn/steer",
	"app_server/session/turn/interrupt", "app_server/session/cancel", "app_server/session/callback/result"}

// Info asks the host what it supports.
func (c *SessionClient) Info(ctx context.Context) (InfoResponse, error) {
	if err := c.checkOpen(); err != nil {
		return InfoResponse{}, err
	}
	return InfoResponse{ServerInfo: ServerInfo{Name: c.transport.Backend(), Version: agents.Version},
		Capabilities: map[string][]string{"app_server/session": sessionProcedures}}, nil
}

// ReadSession reads the session's state: its status, active turn, open callbacks, history and turns. Without
// a page request, LastEventID moves to the state read.
func (c *SessionClient) ReadSession(ctx context.Context) (agents.SessionInfo, []agents.Entry, error) {
	if err := c.checkOpen(); err != nil {
		return agents.SessionInfo{}, nil, err
	}
	info, err := c.transport.SessionInfo(ctx, c.sessionID)
	if err != nil {
		return agents.SessionInfo{}, nil, err
	}
	entries, err := c.transport.History(ctx, c.sessionID)
	if err != nil {
		return agents.SessionInfo{}, nil, err
	}
	events, _, err := c.transport.ReadEvents(ctx, c.sessionID, "")
	if err == nil && len(events) > 0 {
		c.mu.Lock()
		c.lastEventID = events[len(events)-1].Header().ID
		c.mu.Unlock()
	}
	return info, entries, nil
}

// ListHistory lists the session's history entries, those of turnID when it is set.
func (c *SessionClient) ListHistory(ctx context.Context, turnID string) ([]agents.Entry, error) {
	entries, err := c.transport.History(ctx, c.sessionID)
	if err != nil {
		return nil, err
	}
	if turnID == "" {
		return entries, nil
	}
	var out []agents.Entry
	for _, entry := range entries {
		if entryTurnID(entry) == turnID {
			out = append(out, entry)
		}
	}
	return out, nil
}

// ListTurns lists the session's turns, oldest first.
func (c *SessionClient) ListTurns(ctx context.Context) ([]agents.TurnState, error) {
	if err := c.checkOpen(); err != nil {
		return nil, err
	}
	events, _, err := c.transport.ReadEvents(ctx, c.sessionID, "")
	if err != nil {
		return nil, err
	}
	var out []agents.TurnState
	seen := map[string]bool{}
	for _, event := range events {
		header := event.Header()
		if header.TurnID == nil || seen[*header.TurnID] {
			continue
		}
		seen[*header.TurnID] = true
		state, err := c.transport.ReadTurn(ctx, c.sessionID, *header.TurnID)
		if err != nil {
			continue
		}
		out = append(out, state)
	}
	return out, nil
}

// CatalogTransport is a transport that renames and archives sessions: the remote one does, the local one
// refuses with UnsupportedSessionProcedureError.
type CatalogTransport interface {
	Rename(ctx context.Context, sessionID string, title *string) error
	Archive(ctx context.Context, sessionID string, archived bool) error
}

// Rename sets the session's title; nil clears it.
func (c *SessionClient) Rename(ctx context.Context, title *string) (agents.SessionInfo, error) {
	if err := c.checkOpen(); err != nil {
		return agents.SessionInfo{}, err
	}
	catalog, ok := c.transport.(CatalogTransport)
	if !ok {
		return agents.SessionInfo{}, agents.NewUnsupportedSessionProcedureError("app_server/catalog/rename",
			c.transport.Backend(), "this host cannot rename a session")
	}
	if err := catalog.Rename(ctx, c.sessionID, title); err != nil {
		return agents.SessionInfo{}, err
	}
	return c.transport.SessionInfo(ctx, c.sessionID)
}

// Archive archives or unarchives the session.
func (c *SessionClient) Archive(ctx context.Context, archived bool) (agents.SessionInfo, error) {
	if err := c.checkOpen(); err != nil {
		return agents.SessionInfo{}, err
	}
	catalog, ok := c.transport.(CatalogTransport)
	if !ok {
		return agents.SessionInfo{}, agents.NewUnsupportedSessionProcedureError("app_server/catalog/archive",
			c.transport.Backend(), "this host cannot archive a session")
	}
	if err := catalog.Archive(ctx, c.sessionID, archived); err != nil {
		return agents.SessionInfo{}, err
	}
	return c.transport.SessionInfo(ctx, c.sessionID)
}

// AnswerCallback answers an open callback that is not an approval with the protocol's CallbackResult
// (Python CallbackResult). An approval takes an ApprovalResult.
func (c *SessionClient) AnswerCallback(ctx context.Context, result CallbackResult) error {
	if err := c.checkOpen(); err != nil {
		return err
	}
	if result.Error != nil {
		return agents.NewSdkError("a CallbackResult with an error reports that the call did not run: answer " +
			"the callback with its output, or cancel the turn")
	}
	_, err := c.transport.Answer(ctx, c.sessionID, result.CallbackID, agents.ToolResult{
		StructuredContent: result.Output, Content: agents.UserText("done")})
	return err
}

// AnswerApproval answers an approval with an ApprovalResult.
func (c *SessionClient) AnswerApproval(ctx context.Context, result ApprovalResult) error {
	if _, ok := result.Answer.(agents.AllowApproval); !ok {
		if _, ok := result.Answer.(agents.DenyApproval); !ok {
			return agents.NewSdkError("ApprovalResult takes agents.AllowApproval or agents.DenyApproval as its " +
				"answer")
		}
	}
	_, err := c.transport.Answer(ctx, c.sessionID, result.CallbackID, result.Answer)
	return err
}

// CallbackResult is the protocol's answer to a callback (Python CallbackResult): the output the model sees,
// or an error that says the call did not run.
type CallbackResult struct {
	CallbackID string
	Output     json.RawMessage
	Error      *agents.ProtocolError
}

// UploadFile uploads one file for the session: a deployed session returns its resource link, a local one
// embeds it in the message.
func (c *SessionClient) UploadFile(ctx context.Context, source any, options agents.UploadOptions) (agents.EmbeddedResourceContentBlock, error) {
	if err := c.checkOpen(); err != nil {
		return agents.EmbeddedResourceContentBlock{}, err
	}
	return c.session.UploadFile(ctx, source, options)
}

// Events reads the session's event stream from the session's start, or after cursor, until the session ends
// or ctx is done.
func (c *SessionClient) Events(ctx context.Context, after string) iter.Seq2[agents.Event, error] {
	return func(yield func(agents.Event, error) bool) {
		cursor := after
		// Each pass watches on its own context, so the watch of a pass the reader left ends with it.
		var stopWatch context.CancelFunc
		defer func() {
			if stopWatch != nil {
				stopWatch()
			}
		}()
		for {
			if err := c.checkOpen(); err != nil {
				yield(nil, err)
				return
			}
			if stopWatch != nil {
				stopWatch()
			}
			watchCtx, cancel := context.WithCancel(ctx)
			stopWatch = cancel
			changed, err := c.transport.Watch(watchCtx, c.sessionID)
			if err != nil {
				yield(nil, err)
				return
			}
			events, ended, err := c.transport.ReadEvents(ctx, c.sessionID, cursor)
			if err != nil {
				yield(nil, err)
				return
			}
			for _, event := range events {
				cursor = event.Header().ID
				c.mu.Lock()
				c.lastEventID = cursor
				c.mu.Unlock()
				if !yield(event, nil) {
					return
				}
			}
			if ended && len(events) == 0 {
				return
			}
			select {
			case <-ctx.Done():
				yield(nil, ctx.Err())
				return
			case <-changed:
			}
		}
	}
}

func (c *SessionClient) checkOpen() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return agents.NewSdkError("This session client is closed: attach again")
	}
	return nil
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
	case agents.UnknownEntry:
		if e.TurnID != nil {
			return *e.TurnID
		}
	}
	return ""
}
