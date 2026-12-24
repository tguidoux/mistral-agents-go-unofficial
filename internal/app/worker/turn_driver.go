package worker

import (
	"context"
	"encoding/json"

	"fmt"
	"sync"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/agentsinternal"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// This file is the seam between the Workflow and the agent loop. Python's Harness Runtime drives a Turn from
// Workflow code through one activity per model call, tool call or hook; the Go harness (internal/harness) runs a
// whole Turn in one call, so the worker drives a Turn in one activity and hands the Turn's commands to it through
// a TurnDriver.

// TurnStatus is what a running Turn reports to the Workflow on each heartbeat.
type TurnStatus struct {
	// TurnID is the Turn's id.
	TurnID string
	// Active is true while the Turn runs.
	Active bool
	// Blocked is true while the Turn waits for a callback answer.
	Blocked bool
	// OpenCallbacks are the callbacks the Turn waits on.
	OpenCallbacks []harness.Callback
	// Events are the Session events since the last heartbeat, as the harness emitted them.
	Events []harness.Event
	// LastEventSeq is the position of the last event reported.
	LastEventSeq int64
}

// TurnPoll is one reading of a running or ended Turn.
type TurnPoll struct {
	// TurnID is the Turn's id.
	TurnID string
	// Ended is true once the Turn ended.
	Ended bool
	// Termination is the Turn's termination once it ended.
	Termination *harness.Termination
	// FinalMessage is the text of a completed Turn's answer.
	FinalMessage string
	// Blocked is true while the Turn waits for a callback answer.
	Blocked bool
	// OpenCallbacks are the callbacks the Turn waits on.
	OpenCallbacks []harness.Callback
	// Events are the Session events since after, as the harness emitted them.
	Events []harness.Event
	// LastEventSeq is the position of the last event reported.
	LastEventSeq int64
}

// TurnResult is the outcome of a driven Turn.
type TurnResult struct {
	TurnID      string
	Termination *harness.Termination
	// FinalMessage is the text of a completed Turn's answer.
	FinalMessage string
	// Events are the Session events of the whole Turn, from its start to its end.
	Events []harness.Event
}

// TurnCommand is one command the Workflow hands a running Turn.
type TurnCommand struct {
	// Kind is "steer", "interrupt" or "answer".
	Kind string
	// Steer is the message a steer adds to the running Turn.
	Steer harness.Content
	// SteerContext are the context messages a steer adds.
	SteerContext []harness.Content
	// CallbackID and Answer answer an open callback.
	CallbackID string
	Answer     harness.CallbackAnswer
	// Upsert, Key, Content and IdempotencyKey change the Session's instructions.
	Upsert         bool
	Key            string
	Content        string
	IdempotencyKey string
	// InboundEvent is the event an inbound handler runs on.
	InboundEvent sessionworkflow.InboundEventDelivery
	// StartsSession says the inbound event starts the Session for its handlers.
	StartsSession bool
}

// TurnDriver drives the Turns of one Session on behalf of the Workflow. Every method runs inside an activity.
type TurnDriver interface {
	// Open prepares the Session: it compiles the agent, restores a saved state and returns the Session's id.
	Open(ctx context.Context, open OpenRequest) (OpenResult, error)
	// StartTurn starts one Turn and returns at once: the Workflow then polls it with PollTurn and hands it
	// commands with Steer, Interrupt and Answer while it runs.
	StartTurn(ctx context.Context, request RunTurnRequest) (string, error)
	// PollTurn reports the Turn's state and the Session events since after, waiting up to wait for the Turn to
	// change when it still runs.
	PollTurn(ctx context.Context, sessionID, turnID string, after int64, wait time.Duration) (TurnPoll, error)
	// Steer adds a message to the running Turn turnID, or reports why it did not.
	Steer(ctx context.Context, sessionID, turnID string, message harness.Content, context []harness.Content) (bool, string, error)
	// Interrupt interrupts the running Turn turnID, or reports the active Turn's id.
	Interrupt(ctx context.Context, sessionID, turnID string) (bool, string, error)
	// Answer answers an open callback.
	Answer(ctx context.Context, sessionID, callbackID string, answer harness.CallbackAnswer) (string, error)
	// UpsertInstructions sets the instructions held under key.
	UpsertInstructions(ctx context.Context, sessionID, key, content, idempotencyKey string) error
	// DeleteInstructions removes the instructions held under key.
	DeleteInstructions(ctx context.Context, sessionID, key, idempotencyKey string) error
	// Cancel ends the Session and its subagents.
	Cancel(ctx context.Context, sessionID string) error
	// State is the Session's saved state, carried across Continue-As-New.
	State(ctx context.Context, sessionID string) (json.RawMessage, error)
	// ReleaseSandbox frees the Session's sandbox while the Session stays open, or does nothing when it holds none.
	ReleaseSandbox(ctx context.Context, sessionID string) error
	// Close releases the Session's resources.
	Close(ctx context.Context, sessionID string) error
}

// OpenRequest opens a Session.
type OpenRequest struct {
	// SessionID is the Workflow's Session id.
	SessionID string
	// Config is the agent configuration the Session runs.
	Config *harness.AgentConfig
	// State is the saved state a continued run restores, or nil.
	State json.RawMessage
	// History seeds the model conversation of a revived run.
	History []harness.Entry
	// CallbackTimeout bounds an open callback; zero for the harness default.
	CallbackTimeout time.Duration
	// ProgramTimeout bounds each run_typescript program; zero for the harness default.
	ProgramTimeout time.Duration
	// SessionInputs are what the Session's tools and hooks read, by input ID.
	SessionInputs map[string]json.RawMessage
}

// OpenResult is what Open returns.
type OpenResult struct {
	// SessionID is the id the driver runs the Session under (the Workflow's, unless the driver says otherwise).
	SessionID string
	// Restored says whether a saved state was restored.
	Restored bool
}

// RunTurnRequest drives one Turn.
type RunTurnRequest struct {
	SessionID string
	// TurnID names the Turn. The driver runs the Turn under this id when it can, so the Workflow can name it
	// while it runs; "" lets the driver name it.
	TurnID string
	// Message is the user message; nil for a Turn that starts with context only.
	Message harness.Content
	// Context are the context messages the model reads with the message.
	Context []harness.Content
	// OutputType is the format the Turn's answer takes, or nil.
	OutputType *harness.OutputType
	// IdempotencyKey names the command that started the Turn.
	IdempotencyKey string
	// MessageEntryID is the id of the user message entry, or "".
	MessageEntryID string
	// Source is the surface that sent the message.
	Source string
}

// CompileAgent compiles an authored agent into the configuration the harness runs (Python assemble). It is the
// additive seam the worker uses to run an agents.Agent in its activities.
func CompileAgent(agent *agents.Agent) (*harness.AgentConfig, error) {
	return agentsinternal.CompileHarness(agent)
}

// HarnessTurnDriver drives Turns with the in-process harness runtime (Python's local host, used by the worker
// when no other driver is given). One runtime serves every Session of the worker.
type HarnessTurnDriver struct {
	mu       sync.Mutex
	runtime  *harness.Runtime
	sessions map[string]*drivenSession
	// observeModelCall sees each model attempt of every Session the driver runs; nil observes none.
	observeModelCall func(harness.ModelCall)
	// now and newID make times and ids deterministic in tests.
	now   func() time.Time
	newID func() string
}

// drivenSession is one Session the driver serves.
type drivenSession struct {
	config   *harness.AgentConfig
	commands chan TurnCommand
	// cancel interrupts the running Turn's activity loop when the Workflow cancels it.
	cancel context.CancelCauseFunc
}

// NewHarnessTurnDriver returns a driver on a fresh runtime.
func NewHarnessTurnDriver() *HarnessTurnDriver {
	return &HarnessTurnDriver{sessions: map[string]*drivenSession{}}
}

// ObserveModelCalls makes the driver report each model attempt to observe, for a host that reports a Session's
// token usage. It must be called before the first Session opens.
func (d *HarnessTurnDriver) ObserveModelCalls(observe func(harness.ModelCall)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.observeModelCall = observe
}

// SetClock makes the driver's times and ids deterministic; for tests.
func (d *HarnessTurnDriver) SetClock(now func() time.Time, newID func() string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.now, d.newID = now, newID
}

func (d *HarnessTurnDriver) rt() *harness.Runtime {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.runtime == nil {
		d.runtime = harness.NewRuntime(harness.RuntimeOptions{Now: d.now, NewID: d.newID,
			ObserveModelCall: d.observeModelCall})
	}
	return d.runtime
}

// Open starts the Session in the runtime.
func (d *HarnessTurnDriver) Open(ctx context.Context, open OpenRequest) (OpenResult, error) {
	rt := d.rt()
	restored := false
	var sessionID string
	var err error
	if carried, ok := decodeDriverState(open.State); ok {
		// A continued run reopens the Session the earlier run drove, under the same id, with the conversation
		// the earlier run saved when it closed.
		sessionID, err = rt.ReopenSession(carried.SessionID, open.Config, carried.History, open.SessionInputs)
		restored = err == nil
	} else {
		sessionID, _, err = rt.StartSession(harness.StartParams{Config: open.Config, History: open.History,
			SessionInputs: open.SessionInputs})
	}
	if err != nil {
		return OpenResult{}, err
	}
	d.mu.Lock()
	d.sessions[sessionID] = &drivenSession{config: open.Config, commands: make(chan TurnCommand, 64)}
	d.mu.Unlock()
	return OpenResult{SessionID: sessionID, Restored: restored}, nil
}

// driverState is what the in-process driver carries across Continue-As-New: the Session's id and its saved
// conversation. The runtime is this worker's memory, so a run on another worker, or after a restart, reopens the
// Session from the conversation alone.
type driverState struct {
	SessionID string          `json:"session_id"`
	History   []harness.Entry `json:"history,omitempty"`
}

// decodeDriverState reads a carried state; ok is false for a first run.
func decodeDriverState(raw json.RawMessage) (driverState, bool) {
	if len(raw) == 0 {
		return driverState{}, false
	}
	var state driverState
	if err := json.Unmarshal(raw, &state); err != nil || state.SessionID == "" {
		return driverState{}, false
	}
	return state, true
}

// StartTurn starts the Turn and returns its id at once; the Turn runs on in the runtime's own goroutine.
func (d *HarnessTurnDriver) StartTurn(ctx context.Context, request RunTurnRequest) (string, error) {
	rt := d.rt()
	d.mu.Lock()
	session := d.sessions[request.SessionID]
	d.mu.Unlock()
	if session == nil {
		return "", &harness.Error{Code: harness.ErrSessionNotFound, SessionID: request.SessionID,
			Message: fmt.Sprintf("Session %s was not found", request.SessionID)}
	}
	if request.TurnID != "" {
		return rt.StartTurnNamed(request.SessionID, session.config, request.TurnID, request.Message, request.Context,
			request.IdempotencyKey, request.OutputType)
	}
	turnID, _, err := rt.SendMessage(request.SessionID, session.config, request.Message, request.Context, request.IdempotencyKey)
	return turnID, err
}

// PollTurn reads the Turn now, waiting up to wait for it to change while it runs.
func (d *HarnessTurnDriver) PollTurn(ctx context.Context, sessionID, turnID string, after int64,
	wait time.Duration) (TurnPoll, error) {
	rt := d.rt()
	deadline := time.Now().Add(wait)
	for {
		read, err := rt.ReadTurn(sessionID, turnID, nil)
		if err != nil {
			return TurnPoll{}, err
		}
		events, _, changed, err := rt.Events(sessionID, after, nil)
		if err != nil {
			return TurnPoll{}, err
		}
		poll := TurnPoll{TurnID: turnID, LastEventSeq: lastSeq(events, after), Events: events,
			Blocked: read.Status == harness.TurnBlocked, OpenCallbacks: read.Callbacks}
		if read.Status == harness.TurnTerminated {
			poll.Ended = true
			poll.Termination = read.Termination
			poll.FinalMessage = finalText(read.Termination)
			return poll, nil
		}
		if len(events) > 0 || !time.Now().Before(deadline) {
			return poll, nil
		}
		timer := time.NewTimer(time.Until(deadline))
		select {
		case <-changed:
			timer.Stop()
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return TurnPoll{}, ctx.Err()
		}
	}
}

// apply hands one command to the running Turn.
func (d *HarnessTurnDriver) apply(ctx context.Context, rt *harness.Runtime, sessionID, turnID string, command TurnCommand) error {
	switch command.Kind {
	case "steer":
		_, _, err := rt.Steer(sessionID, turnID, command.Steer)
		return err
	case "interrupt":
		_, _, err := rt.Interrupt(sessionID, turnID)
		return err
	case "answer":
		_, err := rt.Answer(sessionID, command.CallbackID, command.Answer)
		return err
	}
	return fmt.Errorf("%w: unknown turn command %q", ErrWorker, command.Kind)
}

func lastSeq(events []harness.Event, after int64) int64 {
	for _, event := range events {
		if event.Seq > after {
			after = event.Seq
		}
	}
	return after
}

func finalText(termination *harness.Termination) string {
	if termination == nil || termination.Output == nil {
		return ""
	}
	var text string
	for _, block := range termination.Output {
		if view := harness.ViewOf(block); view.Text != nil {
			text += *view.Text
		}
	}
	return text
}

// Steer adds a message to the running Turn.
func (d *HarnessTurnDriver) Steer(ctx context.Context, sessionID, turnID string, message harness.Content,
	context []harness.Content) (bool, string, error) {
	ok, active, err := d.rt().Steer(sessionID, turnID, message)
	return ok, active, err
}

// Interrupt interrupts the running Turn.
func (d *HarnessTurnDriver) Interrupt(ctx context.Context, sessionID, turnID string) (bool, string, error) {
	return d.rt().Interrupt(sessionID, turnID)
}

// Answer answers an open callback.
func (d *HarnessTurnDriver) Answer(ctx context.Context, sessionID, callbackID string, answer harness.CallbackAnswer) (string, error) {
	return d.rt().Answer(sessionID, callbackID, answer)
}

// UpsertInstructions sets the instructions held under key.
func (d *HarnessTurnDriver) UpsertInstructions(ctx context.Context, sessionID, key, content, idempotencyKey string) error {
	return d.rt().UpsertInstructions(sessionID, d.config(sessionID), key, content, idempotencyKey)
}

// DeleteInstructions removes the instructions held under key.
func (d *HarnessTurnDriver) DeleteInstructions(ctx context.Context, sessionID, key, idempotencyKey string) error {
	return d.rt().DeleteInstructions(sessionID, d.config(sessionID), key, idempotencyKey)
}

func (d *HarnessTurnDriver) config(sessionID string) *harness.AgentConfig {
	d.mu.Lock()
	defer d.mu.Unlock()
	if session := d.sessions[sessionID]; session != nil {
		return session.config
	}
	return nil
}

// Cancel ends the Session and its subagents.
func (d *HarnessTurnDriver) Cancel(ctx context.Context, sessionID string) error {
	err := d.rt().Cancel(sessionID)
	d.mu.Lock()
	delete(d.sessions, sessionID)
	d.mu.Unlock()
	return err
}

// State is the Session's saved state: its id and its conversation, which a continued run reopens.
func (d *HarnessTurnDriver) State(ctx context.Context, sessionID string) (json.RawMessage, error) {
	history, err := d.rt().History(sessionID)
	if err != nil {
		return nil, err
	}
	return json.Marshal(driverState{SessionID: sessionID, History: history})
}

// ReleaseSandbox frees the Session's sandbox. The in-process harness releases a Session's sandbox when the
// Session ends and provisions it again on a tool's next call, so the release here is the same call.
func (d *HarnessTurnDriver) ReleaseSandbox(ctx context.Context, sessionID string) error {
	return d.rt().ReleaseSandbox(sessionID)
}

// Close releases the Session (Python binding.close()): it ends the Session, which stops its sandbox, and the
// runtime forgets it. A Continue-As-New close carries the Session's state, which the next run reopens.
func (d *HarnessTurnDriver) Close(ctx context.Context, sessionID string) error {
	d.mu.Lock()
	delete(d.sessions, sessionID)
	d.mu.Unlock()
	rt := d.rt()
	if err := rt.Cancel(sessionID); err != nil {
		if procedure := harness.AsError(err); procedure == nil || procedure.Code != harness.ErrSessionNotFound {
			return err
		}
	}
	return rt.Forget(sessionID)
}

// CompileHarness compiles an authored agent into the configuration the harness runs. It is the additive seam the
// worker needs; agents.assemble does the work.
func CompileHarness(agent *agents.Agent) (*harness.AgentConfig, error) {
	return agentsinternal.CompileHarness(agent)
}

var _ TurnDriver = (*HarnessTurnDriver)(nil)
