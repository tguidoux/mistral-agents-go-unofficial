package agents

import (
	"context"
	"encoding/json"
)

// Transport is where sessions run: the seam between the handles (Session, Turn) and a host. The local transport
// runs them in this process (Python transport.local); the remote transport, for deployed agents, implements the
// same procedures over the Agents API (Python transport.remote, internal/transport/remote).
//
// Every method takes the context of the call. A handle calls Open once before its first other call on a session,
// so that a host may reopen a saved session with the agent that runs it.
type Transport interface {
	// Backend names the host in errors and logs, such as "local".
	Backend() string
	// Open makes sessionID ready for calls with agent: a saved session reopens. It returns SessionNotFoundError
	// for an unknown session.
	Open(ctx context.Context, agent *Agent, sessionID string) error
	// StartSession starts a session of agent, and its first turn when request names a message.
	StartSession(ctx context.Context, agent *Agent, request StartRequest) (sessionID, turnID string, err error)
	// StartTurn starts a turn, or returns Busy when one is active.
	StartTurn(ctx context.Context, sessionID string, content ContentBlocks, idempotencyKey string,
		outputSchema json.RawMessage) (turnID string, busy *Busy, err error)
	// SendMessage starts a turn, or adds content to the running one: started says which.
	SendMessage(ctx context.Context, sessionID string, content ContentBlocks, contextText *string,
		idempotencyKey string) (turnID string, started bool, err error)
	Steer(ctx context.Context, sessionID, turnID string, content ContentBlocks) (*TurnConflict, error)
	Interrupt(ctx context.Context, sessionID, turnID string) (*TurnConflict, error)
	Cancel(ctx context.Context, sessionID string) error
	// Answer answers a callback with an ApprovalAnswer, a SignInAnswer or a client tool's ToolResult.
	Answer(ctx context.Context, sessionID, callbackID string, answer any) (AnswerOutcome, error)
	// Callback returns an open callback of the session tree, or false.
	Callback(ctx context.Context, sessionID, callbackID string) (OpenCallback, bool, error)
	UpsertInstructions(ctx context.Context, sessionID, key, content, idempotencyKey string) error
	DeleteInstructions(ctx context.Context, sessionID, key, idempotencyKey string) error
	// ReadTurn reads a turn's state now.
	ReadTurn(ctx context.Context, sessionID, turnID string) (TurnState, error)
	// LastTurn is the ID of the session's newest turn, or "".
	LastTurn(ctx context.Context, sessionID string) (string, error)
	// ReadEvents returns the session's events after the cursor after ("" for the start), and whether the session
	// has ended.
	ReadEvents(ctx context.Context, sessionID, after string) ([]Event, bool, error)
	// Watch returns a channel closed at the session tree's next change. Get it before a read, then wait on it.
	Watch(ctx context.Context, sessionID string) (<-chan struct{}, error)
	Subagents(ctx context.Context, sessionID string) ([]SessionInfo, error)
	SessionInfo(ctx context.Context, sessionID string) (SessionInfo, error)
	ListSessions(ctx context.Context, params ListSessionsParams) ([]SessionInfo, error)
	// History is the session's history entries.
	History(ctx context.Context, sessionID string) ([]Entry, error)
}

// StartRequest is what StartSession sends.
type StartRequest struct {
	IdempotencyKey string
	History        []HistoryImportEntry
	// Message starts a first turn when it is not empty.
	Message      ContentBlocks
	OutputSchema json.RawMessage
	// SessionInputs are the session's inputs as JSON by ID. A local start has already checked them against the
	// agent; a deployed agent's worker checks them.
	SessionInputs map[string]json.RawMessage
	// Agent is what the session changes of the agent, already validated.
	Agent *SessionAgentCustomization
	// inputValues are the caller's inputs before serialization, which a local start checks against the types
	// the agent declares.
	inputValues *sessionInputValues
}

type sessionInputValues struct {
	keys   []string
	values map[string]SessionInput
}

// SessionScope selects the sessions of a listing: "roots", "children" or "tree".
type SessionScope string

// The listing scopes.
const (
	ScopeRoots    SessionScope = "roots"
	ScopeChildren SessionScope = "children"
	ScopeTree     SessionScope = "tree"
)

// ListSessionsParams select the sessions of ListSessions.
type ListSessionsParams struct {
	// Scope defaults to "roots".
	Scope SessionScope
	// Root is the root session of scope "tree".
	Root string
	// Parent is the session whose subagents scope "children" lists.
	Parent string
	// Status keeps only the sessions in that status.
	Status SessionStatus
	// Limit stops after that many sessions; 0 lists them all.
	Limit int
}
