package agents

import (
	"context"
	"encoding/json"
	"slices"

	agentstesting "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// The runtime entry points of Agent (Python Agent.run, start_session, session, override).

// Override returns a copy of this agent that sends its model calls to model, in tests (Python
// Agent.override(model=...)). This agent is unchanged. A deployment handle (LoadFrom) refuses it with SdkError.
func (a *Agent) Override(model *agentstesting.ScriptedModel) (*Agent, error) {
	if model == nil {
		return nil, NewSdkError("Agent.override takes a testing.ScriptedModel")
	}
	if a.remote != nil {
		return nil, NewSdkError("Agent.override works only on a local Agent, not on a deployment handle")
	}
	copied := *a
	copied.override = model
	return &copied, nil
}

// OnRuntime returns a copy of this agent whose local sessions run on runtime instead of DefaultLocalRuntime.
func (a *Agent) OnRuntime(runtime *LocalRuntime) *Agent {
	copied := *a
	copied.runtime = runtime
	return &copied
}

// transport is where the agent's sessions run: its deployment's, when the agent was loaded from one, else
// its runtime's, the option's, or the default one.
func (a *Agent) transport(config *runConfig) Transport {
	if a.remote != nil {
		// A handle binds a new transport to each session; the error of an unregistered backend surfaces at
		// the call, as the local runtime's would.
		transport, err := a.remoteTransport()
		if err != nil {
			return failingTransport{err: err}
		}
		return transport
	}
	runtime := a.runtime
	if config != nil && config.runtime != nil {
		runtime = config.runtime
	}
	if runtime == nil {
		runtime = DefaultLocalRuntime()
	}
	return runtime.Transport()
}

func (a *Agent) outputSchemaFor(config *runConfig) json.RawMessage {
	if len(config.outputSchema) > 0 {
		return config.outputSchema
	}
	return a.outputSchema
}

// Run starts a session, runs one turn in it with content, and returns the turn's record: Completed, Blocked,
// Interrupted, Failed, Running or UnknownOutcome. The record is a value, never an error; its SessionID and TurnID
// reach the session and the turn again, as in agent.Session(state.Record().SessionID).
//
// A callback with no handler for it, or whose handler returns KeepCallbackOpen, makes Run return Blocked. An
// approval or sign-in handler that fails makes Run return its error; the callback stays open and the turn keeps
// running. With WithIdempotencyKey, a second run with the same key returns the same turn's record.
func (a *Agent) Run(ctx context.Context, content []ContentBlock, opts ...RunOption) (TurnState, error) {
	config := newRunConfig(opts)
	if config.err != nil {
		return nil, config.err
	}
	message, err := checkedMessage(content)
	if err != nil {
		return nil, err
	}
	key, err := checkIdempotencyKey(config.idempotencyKey)
	if err != nil {
		return nil, err
	}
	if err := a.checkAnswers(config); err != nil {
		return nil, err
	}
	transport := a.transport(config)
	sessionID, turnID, err := transport.StartSession(ctx, a, StartRequest{IdempotencyKey: key, Message: message,
		OutputSchema: config.outputSchema})
	if err != nil {
		return nil, err
	}
	session := &Session{id: sessionID, agent: a, transport: transport, config: config, opened: true}
	if turnID == "" {
		last, err := transport.LastTurn(ctx, sessionID)
		if err != nil {
			return nil, err
		}
		turnID = last
	}
	turn := &Turn{session: session, id: turnID}
	return turn.wait(ctx, config)
}

// RunAs runs agent as Run does and decodes a Completed turn's output as T. The turn's answer matches T's JSON
// Schema, instead of the agent's output type. It returns the record too, for a turn that did not complete.
func RunAs[T any](ctx context.Context, agent *Agent, content []ContentBlock, opts ...RunOption) (T, TurnState, error) {
	var zero T
	encoded, err := outputSchemaOf[T]()
	if err != nil {
		return zero, nil, err
	}
	state, err := agent.Run(ctx, content, append(slices.Clone(opts), WithOutput(encoded))...)
	if err != nil {
		return zero, state, err
	}
	completed, ok := state.(Completed)
	if !ok {
		return zero, state, sdkErrorf("turn %s did not complete: %T", state.Record().TurnID, state)
	}
	value, err := CompletedOutput[T](completed)
	return value, state, err
}

// StartSession starts a session and returns its handle. A second call with the same WithIdempotencyKey returns the
// same session. The handle keeps the handlers of opts for its waits.
func (a *Agent) StartSession(ctx context.Context, opts ...RunOption) (*Session, error) {
	config := newRunConfig(opts)
	key, err := checkIdempotencyKey(config.idempotencyKey)
	if err != nil {
		return nil, err
	}
	if err := a.checkAnswers(config); err != nil {
		return nil, err
	}
	// The session's own inbounds as the start carries them, checked before anything is created.
	if _, err := SessionChannelsOf(config.sessionChannels); err != nil {
		return nil, err
	}
	request := StartRequest{IdempotencyKey: key, History: config.history}
	if config.sessionAgent != nil {
		// Checked before anything starts, for a local and a deployed agent alike (Python model_validate).
		if err := config.sessionAgent.Validate(); err != nil {
			return nil, err
		}
		request.Agent = config.sessionAgent
	}
	if len(config.sessionInputs) > 0 {
		if a.remote != nil {
			// A deployed agent's declared types are unknown here: its worker checks them.
			serialized, err := serializeSessionInputs(config.sessionInputKeys, config.sessionInputs, nil)
			if err != nil {
				return nil, err
			}
			request.SessionInputs = serialized
		} else {
			// A local start checks them against the agent's declarations, after its own checks, as Python does.
			request.inputValues = &sessionInputValues{keys: config.sessionInputKeys, values: config.sessionInputs}
		}
	}
	transport := a.transport(config)
	sessionID, _, err := transport.StartSession(ctx, a, request)
	if err != nil {
		return nil, err
	}
	sessionConfig := &runConfig{onApproval: config.onApproval, onSignIn: config.onSignIn,
		onClientTool: config.onClientTool}
	return &Session{id: sessionID, agent: a, transport: transport, config: sessionConfig, opened: true}, nil
}

// Session returns the handle of one of this agent's sessions by its ID. It sends nothing: the first call through
// the handle returns SessionNotFoundError for an unknown ID. With a LocalRuntime that has a journal, a session an
// earlier process saved reopens at the handle's first call.
func (a *Agent) Session(sessionID string, opts ...RunOption) (*Session, error) {
	config := newRunConfig(opts)
	if err := a.checkAnswers(config); err != nil {
		return nil, err
	}
	sessionConfig := &runConfig{onApproval: config.onApproval, onSignIn: config.onSignIn,
		onClientTool: config.onClientTool}
	return &Session{id: sessionID, agent: a, transport: a.transport(config), config: sessionConfig}, nil
}

// GetSession is Session, then a read that checks the session exists.
func (a *Agent) GetSession(ctx context.Context, sessionID string, opts ...RunOption) (*Session, error) {
	session, err := a.Session(sessionID, opts...)
	if err != nil {
		return nil, err
	}
	if err := session.open(ctx); err != nil {
		return nil, err
	}
	return session, nil
}

// checkAnswers refuses an answer to a client tool that is not a tool of the agent, its hooks or its subagents.
func (a *Agent) checkAnswers(config *runConfig) error {
	if config.onClientTool == nil {
		return nil
	}
	known := map[string]bool{}
	var collect func(tools []Tool)
	collect = func(tools []Tool) {
		for _, tool := range tools {
			known[tool.ToolID()] = true
		}
	}
	collect(a.tools)
	for _, hook := range append(a.Guardrails(), a.hooks...) {
		collect(hook.Tools)
	}
	var visit func(subs []*Subagent)
	visit = func(subs []*Subagent) {
		for _, sub := range subs {
			collect(sub.tools)
			visit(sub.subagents)
		}
	}
	visit(a.subagents)
	for _, id := range config.onClientTool.ToolIDs() {
		if !known[id] {
			return sdkErrorf("ClientToolAnswers answers %s, which is not a tool of this agent, of its guardrails "+
				"and hooks, or of its subagents", pyfmt.Repr(id))
		}
	}
	return nil
}

// ResultAs waits for turn as Turn.Result does and decodes a Completed turn's output as T. It returns the record
// too, for a turn that did not complete.
func ResultAs[T any](ctx context.Context, turn *Turn, opts ...RunOption) (T, TurnState, error) {
	var zero T
	state, err := turn.Result(ctx, opts...)
	if err != nil {
		return zero, state, err
	}
	completed, ok := state.(Completed)
	if !ok {
		return zero, state, sdkErrorf("turn %s did not complete: %T", state.Record().TurnID, state)
	}
	value, err := CompletedOutput[T](completed)
	return value, state, err
}

// failingTransport is the transport of an agent whose deployment cannot be reached: every call returns the
// error, as a local runtime's closed one does.
type failingTransport struct{ err error }

func (f failingTransport) fail() error { return f.err }

func (f failingTransport) Backend() string                            { return "vibe_agents" }
func (f failingTransport) Open(context.Context, *Agent, string) error { return f.err }
func (f failingTransport) StartSession(context.Context, *Agent, StartRequest) (string, string, error) {
	return "", "", f.err
}
func (f failingTransport) StartTurn(context.Context, string, ContentBlocks, string, json.RawMessage) (string, *Busy, error) {
	return "", nil, f.err
}
func (f failingTransport) SendMessage(context.Context, string, ContentBlocks, *string, string) (string, bool, error) {
	return "", false, f.err
}
func (f failingTransport) Steer(context.Context, string, string, ContentBlocks) (*TurnConflict, error) {
	return nil, f.err
}
func (f failingTransport) Interrupt(context.Context, string, string) (*TurnConflict, error) {
	return nil, f.err
}
func (f failingTransport) Cancel(context.Context, string) error { return f.err }
func (f failingTransport) Answer(context.Context, string, string, any) (AnswerOutcome, error) {
	return nil, f.err
}
func (f failingTransport) Callback(context.Context, string, string) (OpenCallback, bool, error) {
	return nil, false, f.err
}
func (f failingTransport) UpsertInstructions(context.Context, string, string, string, string) error {
	return f.err
}
func (f failingTransport) DeleteInstructions(context.Context, string, string, string) error {
	return f.err
}
func (f failingTransport) ReadTurn(context.Context, string, string) (TurnState, error) {
	return nil, f.err
}
func (f failingTransport) LastTurn(context.Context, string) (string, error) { return "", f.err }
func (f failingTransport) ReadEvents(context.Context, string, string) ([]Event, bool, error) {
	return nil, false, f.err
}
func (f failingTransport) Watch(context.Context, string) (<-chan struct{}, error) { return nil, f.err }
func (f failingTransport) Subagents(context.Context, string) ([]SessionInfo, error) {
	return nil, f.err
}
func (f failingTransport) SessionInfo(context.Context, string) (SessionInfo, error) {
	return SessionInfo{}, f.err
}
func (f failingTransport) ListSessions(context.Context, ListSessionsParams) ([]SessionInfo, error) {
	return nil, f.err
}
func (f failingTransport) History(context.Context, string) ([]Entry, error) { return nil, f.err }
