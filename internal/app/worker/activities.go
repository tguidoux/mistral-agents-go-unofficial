package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"go.temporal.io/sdk/temporal"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// This file mirrors Python mistralai.vibe_agents.sdk.app.worker.activities: what runs outside the Workflow thread.
// The Go harness runs a whole Turn in one call, so one activity drives a Turn to its end and heartbeats its
// progress; the other activities deliver commands to the running Turn, publish events and call the control plane.

// activities are registered on the worker. They hold the Options' seams, never a Session's state.
type activities struct {
	options Options
	// driver is the TurnDriver, resolved once.
	driver TurnDriver
	// router runs the handlers of the agent's inbounds; nil drops every inbound event.
	router InboundRouter
	// inboundStates holds the handlers' state of each Session.
	inboundStates *inboundStates
	// outbounds receives a Session's events for its outbounds; nil for none.
	outbounds OutboundSink
	// sandboxes are the sandbox bindings of the open root Sessions, by the driver's Session id.
	sandboxesMu sync.Mutex
	sandboxes   map[string]*sandboxBinding
}

// newActivities binds the activities to the worker's options.
func newActivities(options Options) *activities {
	processRuntimeMetrics.Store(options.RuntimeMetrics)
	driver := options.TurnDriver
	if driver == nil {
		harnessDriver := NewHarnessTurnDriver()
		// The runtime metrics and the usage telemetry read each model attempt the harness makes.
		observers := []func(harness.ModelCall){options.RuntimeMetrics.ObserveModelCall}
		if usage, ok := options.Telemetry.(*UsageTelemetry); ok {
			observers = append(observers, usage.ObserveModelCall)
		}
		harnessDriver.ObserveModelCalls(modelCallObservers(observers...))
		driver = harnessDriver
	}
	return &activities{options: options, driver: driver, router: options.InboundRouter, inboundStates: newInboundStates(),
		outbounds: options.OutboundSink, sandboxes: map[string]*sandboxBinding{}}
}

// openSessionInput opens a Session.
type openSessionInput struct {
	Params sessionworkflow.SessionWorkflowStartInput
	// State is the saved state a continued run restores, or nil.
	State json.RawMessage
	// History seeds the model conversation of a revived run.
	History []harness.Entry
	// IdleSinceUnixMs is when the Session last became idle, carried across Continue-As-New; 0 for now.
	IdleSinceUnixMs int64
	// SandboxLifecycle is the sandbox durability's state a continued run carried, or nil.
	SandboxLifecycle map[string]any
}

// openSessionResult is what open_session reports.
type openSessionResult struct {
	SessionID string
	// Limits are the limits this run enforces, in the Workflow's units.
	Limits sessionLimits
	// IdleSinceUnixMs is when the Session became idle.
	IdleSinceUnixMs int64
	// LifetimeLimitMs is the lifetime limit, so a continued run keeps its first run's deadline.
	LifetimeLimitMs int64
	// Durable says the Session's sandbox has a durability, which the Workflow checkpoints when idle and carries.
	Durable bool
}

// OpenSession opens the Session (Python WorkflowSessionBinding.open): it compiles the agent, restores a carried
// state and reports the run's limits.
func (a *activities) OpenSession(ctx context.Context, in openSessionInput) (openSessionResult, error) {
	config, sessionInputs, err := a.compile(ctx, in.Params)
	if err != nil {
		// A refused start input already carries its failure code as the error's type: wrap nothing else.
		var app *temporal.ApplicationError
		if errors.As(err, &app) {
			return openSessionResult{}, err
		}
		return openSessionResult{}, nonRetryable(err)
	}
	if config, err = a.withCompletionIdentity(ctx, config, in.Params); err != nil {
		return openSessionResult{}, nonRetryable(err)
	}
	sandboxes, err := a.bindSessionSandbox(in.Params, config, in.SandboxLifecycle)
	if err != nil {
		return openSessionResult{}, nonRetryable(err)
	}
	open := OpenRequest{SessionID: in.Params.SessionID, Config: config, State: in.State, History: in.History,
		SessionInputs: sessionInputs, CallbackTimeout: time.Duration(a.options.CallbackTimeoutSeconds * float64(time.Second))}
	result, err := a.driver.Open(ctx, open)
	if err != nil {
		return openSessionResult{}, err
	}
	if sandboxes != nil {
		a.sandboxesMu.Lock()
		a.sandboxes[result.SessionID] = sandboxes
		a.sandboxesMu.Unlock()
	}
	limits := sessionLimits{LifetimeLimitMs: int64(a.options.lifetimeLimit() / time.Millisecond),
		IdleLimitMs: int64(a.options.idleLimit() / time.Millisecond), GraceSeconds: a.options.limitGrace().Seconds(),
		SandboxReleaseAfterIdleMs: int64(time.Duration(a.options.SandboxReleaseAfterIdleSeconds*float64(time.Second)) / time.Millisecond),
		MaxHistoryUpdates:         a.options.maxHistoryUpdates()}
	limits.LifetimeDeadlineUnixMs = time.Now().UnixMilli() + limits.LifetimeLimitMs
	idleSince := in.IdleSinceUnixMs
	if idleSince == 0 {
		idleSince = time.Now().UnixMilli()
	}
	if a.options.Telemetry != nil {
		// The telemetry knows the Session under the id the driver runs it with, which is the one its model
		// calls and Turns name.
		a.options.Telemetry.SessionOpened(ctx, SessionTelemetry{SessionID: result.SessionID,
			PublicSessionID: in.Params.SessionID,
			ApplicationID:   in.Params.ApplicationID, AgentID: in.Params.AgentID, AgentName: in.Params.AgentName,
			CorrelationID: deref(in.Params.CorrelationID), Principal: in.Params.Principal})
	}
	return openSessionResult{SessionID: result.SessionID, Limits: limits, IdleSinceUnixMs: idleSince,
		LifetimeLimitMs: limits.LifetimeLimitMs, Durable: sandboxes != nil && sandboxes.durability != nil}, nil
}

// compile compiles the agent the Session runs: the worker's own, or the one a shared worker's start input names
// through the CompileSharedAgent seam.
// It returns the Session's inputs too, which only the worker's own agent declares.
func (a *activities) compile(ctx context.Context,
	params sessionworkflow.SessionWorkflowStartInput) (*harness.AgentConfig, map[string]json.RawMessage, error) {
	if a.options.Agent != nil {
		// The start input is read against the worker's own agent: a customization it cannot take refuses the
		// Session, with the refusal's code on the error the Workflow reads.
		input, err := ReadStartInput(params, a.options.Agent, a.controlPlane() != nil)
		if err != nil {
			return nil, nil, startInputRefused(err)
		}
		return input.Config, input.SessionInputs, nil
	}
	if a.options.CompileSharedAgent == nil {
		return nil, nil, &OptionsError{Message: "A shared worker needs CompileSharedAgent to build the agent its start input names"}
	}
	if params.SharedWorkerAgent == nil {
		return nil, nil, &OptionsError{Message: "The start input names no agent settings for the shared worker to run"}
	}
	config, err := a.options.CompileSharedAgent(ctx, params.SharedWorkerAgent)
	return config, nil, err
}

// StartTurn starts one Turn and returns its id (Python the Runtime's turn driver): the Turn runs on in the
// driver, and the Workflow polls it with PollTurn.
func (a *activities) StartTurn(ctx context.Context, request RunTurnRequest) (string, error) {
	request = a.sandboxCommandReceived(request)
	turnID, err := a.driver.StartTurn(ctx, request)
	if err != nil {
		return "", err
	}
	if a.options.Telemetry != nil {
		a.options.Telemetry.TurnStarted(ctx, TurnTelemetry{SessionID: request.SessionID, TurnID: turnID})
	}
	return turnID, nil
}

// pollTurnInput is one reading of a running Turn.
type pollTurnInput struct {
	SessionID string
	TurnID    string
	// After is the position of the last event the Workflow read.
	After int64
	// WaitMilliseconds is how long the poll waits for the Turn to change when it still runs; 0 reads at once.
	WaitMilliseconds int
}

// PollTurn reports a Turn's state and the Session events since After (Python the Runtime's turn driver).
func (a *activities) PollTurn(ctx context.Context, in pollTurnInput) (TurnPoll, error) {
	poll, err := a.driver.PollTurn(ctx, in.SessionID, in.TurnID, in.After, time.Duration(in.WaitMilliseconds)*time.Millisecond)
	if err == nil && poll.Ended && a.options.Telemetry != nil {
		a.options.Telemetry.TurnFinished(ctx, TurnTelemetry{SessionID: in.SessionID, TurnID: in.TurnID,
			AgentName: a.options.AgentName()}, TurnResult{TurnID: in.TurnID, Termination: poll.Termination,
			FinalMessage: poll.FinalMessage, Events: poll.Events})
	}
	return poll, err
}

// deliverCommandInput hands one command to the running Session.
type deliverCommandInput struct {
	SessionID string
	// TurnID is the Turn a steer or interrupt names.
	TurnID  string
	Command TurnCommand
}

// DeliverCommand delivers a command to the running Turn (Python the Runtime's command delivery).
func (a *activities) DeliverCommand(ctx context.Context, in deliverCommandInput) (any, error) {
	switch in.Command.Kind {
	case "steer":
		if durability := a.durabilityOf(in.SessionID); durability != nil {
			durability.Activity()
		}
		ok, _, err := a.driver.Steer(ctx, in.SessionID, in.TurnID, in.Command.Steer, in.Command.SteerContext)
		if err != nil {
			return nil, err
		}
		return ok, nil
	case "interrupt":
		_, _, err := a.driver.Interrupt(ctx, in.SessionID, in.TurnID)
		return err == nil, err
	case "answer":
		outcome, err := a.driver.Answer(ctx, in.SessionID, in.Command.CallbackID, in.Command.Answer)
		return outcome, err
	case "instructions":
		var err error
		if in.Command.Upsert {
			err = a.driver.UpsertInstructions(ctx, in.SessionID, in.Command.Key, in.Command.Content, in.Command.IdempotencyKey)
		} else {
			err = a.driver.DeleteInstructions(ctx, in.SessionID, in.Command.Key, in.Command.IdempotencyKey)
		}
		return err == nil, err
	case "inbound_event":
		return a.handleInbound(ctx, in)
	}
	return nil, fmt.Errorf("%w: unknown command %q", ErrWorker, in.Command.Kind)
}

// PublishEvents publishes one batch of a Session's events (Python emit_workflow_task_lifecycle).
func (a *activities) PublishEvents(ctx context.Context, request PublishEventsRequest) error {
	if a.outbounds != nil {
		for _, event := range request.Events {
			if err := a.outbounds.OnEvent(ctx, request.SessionID, event); err != nil {
				a.logger().Warn("An outbound refused a Session event", "error", err.Error())
			}
		}
	}
	if a.options.EventPublisher == nil {
		return nil
	}
	if key, err := WorkerContentKey(a.options.getenv); err != nil {
		return err
	} else if key != nil {
		// The event encoder seals each EncryptedValue with the worker's key on its way to the Agents API, as the
		// payload codec does on its way to Temporal (Python the worker's event_payload_encoder).
		sealed := make([]json.RawMessage, len(request.Events))
		for i, event := range request.Events {
			data, _, err := transformFields(event, key.SealField)
			if err != nil {
				return err
			}
			sealed[i] = data
		}
		request.Events = sealed
	}
	return a.options.EventPublisher.PublishEvents(ctx, request)
}

// logger is the activities' logger.
func (a *activities) logger() *slog.Logger {
	if a.options.Logger != nil {
		return a.options.Logger
	}
	return slog.Default()
}

// controlPlaneInput is one control-plane call. The request travels as JSON: Temporal's converter would otherwise
// lose its type, and each procedure decodes its own.
type controlPlaneInput struct {
	Procedure string
	Request   json.RawMessage
}

// ControlPlane calls one procedure of the Session control plane on the Workflow's behalf.
func (a *activities) ControlPlane(ctx context.Context, in controlPlaneInput) (any, error) {
	plane := a.controlPlane()
	if plane == nil {
		return nil, &ControlPlaneError{Code: "no_control_plane", Message: "The worker has no Session control plane"}
	}
	var result any
	var err error
	switch in.Procedure {
	case sessionworkflow.PutSessionInboundsProcedure:
		var request sessionworkflow.PutSessionInboundsRequest
		err = json.Unmarshal(in.Request, &request)
		if err == nil {
			result, err = plane.PutSessionInbounds(ctx, request)
		}
	case sessionworkflow.PutSessionOutboundsProcedure:
		var request sessionworkflow.PutSessionOutboundsRequest
		err = json.Unmarshal(in.Request, &request)
		if err == nil {
			result, err = plane.PutSessionOutbounds(ctx, request)
		}
	case sessionworkflow.PutCallbackRouteProcedure:
		var request sessionworkflow.PutCallbackRouteRequest
		err = json.Unmarshal(in.Request, &request)
		if err == nil {
			result, err = plane.PutCallbackRoute(ctx, request)
		}
	case sessionworkflow.CloseCallbackRouteProcedure:
		var request sessionworkflow.CloseCallbackRouteRequest
		err = json.Unmarshal(in.Request, &request)
		if err == nil {
			result, err = plane.CloseCallbackRoute(ctx, request)
		}
	case sessionworkflow.VerifyChildSessionProcedure:
		var request sessionworkflow.VerifyChildSessionRequest
		err = json.Unmarshal(in.Request, &request)
		if err == nil {
			result, err = plane.VerifyChildSession(ctx, request)
		}
	case sessionworkflow.ReadSessionHistoryProcedure:
		var request sessionworkflow.ReadSessionHistoryRequest
		err = json.Unmarshal(in.Request, &request)
		if err == nil {
			result, err = plane.ReadSessionHistory(ctx, request)
		}
	case sessionworkflow.WakeSessionEventsProcedure:
		var request sessionworkflow.WakeSessionEventsRequest
		err = json.Unmarshal(in.Request, &request)
		if err == nil {
			err = plane.WakeSessionEvents(ctx, request)
		}
	case sessionworkflow.WakeSessionEventsAtRunEndProcedure:
		var request sessionworkflow.WakeSessionEventsAtRunEndRequest
		err = json.Unmarshal(in.Request, &request)
		if err == nil {
			err = plane.WakeSessionEventsAtRunEnd(ctx, request)
		}
	case sessionworkflow.ReadUserOrgTierProcedure:
		var request sessionworkflow.ReadUserOrgTierRequest
		err = json.Unmarshal(in.Request, &request)
		if err == nil {
			result, err = plane.ReadUserOrgTier(ctx, request)
		}
	default:
		return nil, nonRetryable(fmt.Errorf("%w: unknown control-plane procedure %q", ErrWorker, in.Procedure))
	}
	if err != nil {
		return nil, err
	}
	return result, nil
}

// controlPlane returns the control plane, building the HTTP one on first use.
func (a *activities) controlPlane() ControlPlane {
	if a.options.ControlPlane != nil {
		return a.options.ControlPlane
	}
	if a.options.AgentsAPIURL == "" {
		return nil
	}
	plane, err := NewHTTPControlPlane(a.options.AgentsAPIURL+"/session-control-plane", a.options.APIKey, nil)
	if err != nil {
		return nil
	}
	return plane
}

// closeSessionInput closes a Session.
type closeSessionInput struct {
	SessionID string
	// Keep says the Session's state is carried to a new run, so the driver saves it.
	Keep bool
}

// CloseSession closes the Session and releases its resources (Python _close_workflow_binding).
func (a *activities) CloseSession(ctx context.Context, in closeSessionInput) (json.RawMessage, error) {
	var state json.RawMessage
	if in.Keep {
		saved, err := a.driver.State(ctx, in.SessionID)
		if err != nil {
			return nil, err
		}
		state = saved
	}
	if err := a.driver.Close(ctx, in.SessionID); err != nil {
		return nil, err
	}
	a.sandboxesMu.Lock()
	delete(a.sandboxes, in.SessionID)
	a.sandboxesMu.Unlock()
	a.inboundStates.forget(in.SessionID)
	if a.options.Telemetry != nil {
		a.options.Telemetry.SessionEnded(ctx, SessionTelemetry{SessionID: in.SessionID}, sessionworkflow.SessionWorkflowOutput{})
	}
	return state, nil
}

// ReleaseSandbox frees the Session's sandbox while the Session stays open (Python the sandbox idle point): a
// durability that pauses the sandbox keeps it instead (SandboxCoordinator.release_sandbox).
func (a *activities) ReleaseSandbox(ctx context.Context, sessionID string) error {
	if durability := a.durabilityOf(sessionID); durability != nil {
		kept, err := durability.BeforeRelease(ctx, func() bool { return true })
		if err != nil || kept {
			return err
		}
	}
	return a.driver.ReleaseSandbox(ctx, sessionID)
}

// CheckpointSandbox saves the idle Session's sandbox (Python SandboxCoordinator.watch_idle).
func (a *activities) CheckpointSandbox(ctx context.Context, sessionID string) error {
	if durability := a.durabilityOf(sessionID); durability != nil {
		return durability.Checkpoint(ctx, func() bool { return true })
	}
	return nil
}

// SandboxLifecycle is the sandbox durability's state the Session carries across Continue-As-New, or nil.
func (a *activities) SandboxLifecycle(_ context.Context, sessionID string) (map[string]any, error) {
	if durability := a.durabilityOf(sessionID); durability != nil {
		return durability.Continuation(), nil
	}
	return nil, nil
}

func (a *activities) durabilityOf(sessionID string) SandboxDurability {
	a.sandboxesMu.Lock()
	defer a.sandboxesMu.Unlock()
	if binding := a.sandboxes[sessionID]; binding != nil {
		return binding.durability
	}
	return nil
}

// sandboxCommandReceived counts a Turn's start as sandbox activity and hands the model the notice the durability
// owes the user (Python SandboxCoordinator.command_received and context_messages).
func (a *activities) sandboxCommandReceived(request RunTurnRequest) RunTurnRequest {
	durability := a.durabilityOf(request.SessionID)
	if durability == nil {
		return request
	}
	durability.Activity()
	if notice := durability.Notice(); notice != "" {
		request.Context = append(slices.Clone(request.Context), harness.TextContent(notice))
		durability.NoticeDelivered(notice)
	}
	return request
}

// startInputRefused wraps a refused start input as the error the Workflow reads: its type is the refusal's
// failure code, so the Workflow fails the Session with it.
func startInputRefused(err error) error {
	var refusal *StartInputRefusal
	if errors.As(err, &refusal) {
		return temporal.NewApplicationErrorWithOptions(refusal.Message, refusal.Code,
			temporal.ApplicationErrorOptions{NonRetryable: true})
	}
	return nonRetryable(err)
}

// nonRetryable marks an error no retry can fix.
func nonRetryable(err error) error {
	return temporal.NewApplicationError(err.Error(), "agents_sdk_non_retryable")
}
