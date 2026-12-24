package worker

import (
	"encoding/json"
	"errors"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// SharedWorkerWorkflowName is the Workflow type of the shared worker (Python shared_worker_workflow_name).
const SharedWorkerWorkflowName = "agents_sdk_shared_worker"

// The Workflow's phases (Python _WorkflowPhase).
const (
	phaseStarting          = "starting"
	phaseAcceptingCommands = "accepting_commands"
	phaseContinuing        = "continuing"
	phaseTerminal          = "terminal"
)

// The activity names the Workflow schedules.
const (
	activityOpenSession    = "open_session"
	activityStartTurn      = "start_turn"
	activityPollTurn       = "poll_turn"
	activityDeliverCommand = "deliver_command"
	activityPublishEvents  = "publish_events"
	activityControlPlane   = "control_plane"
	activityCloseSession   = "close_session"
	activityReleaseSandbox = "release_sandbox"
	// activityCheckpointSandbox and activitySandboxLifecycle run a root Session's sandbox durability (Python
	// SandboxCoordinator.watch_idle and durability()).
	activityCheckpointSandbox = "checkpoint_sandbox"
	activitySandboxLifecycle  = "sandbox_lifecycle"
)

// sessionWorkflow is the Session Workflow (Python _UnifiedHarnessControlPlaneWorkflow): it serves one Session from
// its start input to its end, answering commands through Updates and the submit_command signal, driving its Turns
// through activities, enforcing its limits and continuing as new when its history grows.
func sessionWorkflow(ctx workflow.Context, params sessionworkflow.SessionWorkflowStartInput) (sessionworkflow.SessionWorkflowOutput, error) {
	// Before anything reads the start input: an encrypted Session's values reach it sealed (Python
	// open_start_input in _serve).
	opened, err := openWorkflowStartInput(ctx, params)
	if err != nil {
		failure := classifyFailure(startInputRefused(err))
		workflow.GetLogger(ctx).Warn("session start input refused", "session_id", params.SessionID, "reason", failure.FinalMessage)
		return failedOutput(failure, nil), nil
	}
	state := newSessionState(opened)
	serve := &sessionServe{state: state, params: opened, sealed: opened.ContentEncrypted}
	output, err := serve.run(ctx)
	if opened.ContentEncrypted {
		// Readable by the control plane: a client reads the last answer from the encrypted events.
		output.FinalMessage = nil
	}
	return output, err
}

// openWorkflowStartInput opens the start input's sealed values with the worker's key (Python open_start_input).
func openWorkflowStartInput(ctx workflow.Context, params sessionworkflow.SessionWorkflowStartInput) (
	sessionworkflow.SessionWorkflowStartInput, error) {
	key, err := WorkerContentKey(nil)
	if err != nil {
		return params, err
	}
	opened, err := OpenStartInput(params, key, genuineContinuation(ctx))
	if err != nil {
		return params, err
	}
	if key != nil && !opened.ContentEncrypted {
		// A worker with the key runs only encrypted Sessions (Python refuse_plain_activity_payloads).
		return params, startRefused("This worker runs only encrypted Sessions")
	}
	return opened, nil
}

// sessionFailure is why a Session failed (Python SessionFailure).
type sessionFailure struct {
	Code         string
	FinalMessage string
}

// sessionServe drives one Session run (Python _serve).
type sessionServe struct {
	state  *sessionState
	params sessionworkflow.SessionWorkflowStartInput
	// signal receives the submit_command signal's commands.
	signal workflow.ReceiveChannel
	// lastMessage is the text of the last completed Turn's answer.
	lastMessage string
	// turnFinished says a Turn ended in this run.
	turnFinished bool
	// idleSince is when the Session last became idle, in workflow milliseconds; 0 while a Turn runs.
	idleSince int64
	// clock tracks the Session's limits and its sandbox idle point (Python SessionLimitClock).
	clock SessionLimitClock
	// turnErr is the failure of the Turn that just ended, when it failed the Session.
	turnErr error
	// metrics are the run's agent-runtime metrics; nil when the worker records none.
	metrics *WorkflowRuntimeMetrics
	// checkpointOwed says a Turn ended since the sandbox was last checkpointed.
	checkpointOwed bool
	// sealed says the Session is encrypted: its content-carrying activities run sealed (Python
	// seal_activity_payloads).
	sealed bool
}

// run serves the Session from its start input to its end.
func (serve *sessionServe) run(ctx workflow.Context) (sessionworkflow.SessionWorkflowOutput, error) {
	state, params := serve.state, serve.params
	logger := workflow.GetLogger(ctx)
	logger.Info("session workflow started", "session_id", params.SessionID)
	serve.registerHandlers(ctx)
	serve.metrics = serve.newRunMetrics(ctx)
	termination := sessionworkflow.TerminationCompleted
	var failure *sessionFailure
	if err := serve.open(ctx); err != nil {
		failure = classifyFailure(err)
	} else if err := serve.startInitialTurn(ctx); err != nil {
		failure = classifyFailure(err)
	} else {
		switch serve.serveLoop(ctx) {
		case serveContinuation:
			serve.metricsContinuationRequested(ctx)
			return sessionworkflow.SessionWorkflowOutput{}, serve.continueAsNew(ctx)
		case serveStopped, serveForcedEnd:
			termination = sessionworkflow.TerminationStopped
		case serveFailed:
			failure = classifyFailure(serve.turnErr)
		}
	}
	state.phase = phaseTerminal
	serve.metricsRunEnded(ctx, failure)
	serve.closeSession(ctx)
	if failure != nil {
		return failedOutput(failure, nil), nil
	}
	endCause := state.endCause
	if termination != sessionworkflow.TerminationStopped {
		endCause = nil
	}
	output := sessionworkflow.SessionWorkflowOutput{TerminationReason: &termination, EndCause: endCause}
	if serve.lastMessage != "" {
		output.FinalMessage = &serve.lastMessage
	}
	public := publicFinalMessage(termination, endCause)
	output.PublicFinalMessage = &public
	logger.Info("session workflow ended", "session_id", params.SessionID, "termination", termination)
	return output, nil
}

// The serve loop's results.
const (
	serveStopped      = "stopped"
	serveContinuation = "continuation"
	serveForcedEnd    = "forced_end"
	serveFailed       = "failed"
)

// registerHandlers registers the Updates, the signal and the queries (Python's decorated handlers).
func (serve *sessionServe) registerHandlers(ctx workflow.Context) {
	state := serve.state
	workflow.SetQueryHandler(ctx, sessionworkflow.ListSessionInboundsQueryName, func() []string { return state.inboundIDs() })
	workflow.SetQueryHandler(ctx, sessionworkflow.ListSessionOutboundsQueryName,
		func() []sessionworkflow.SessionOutboundListing { return state.outboundListings() })
	workflow.SetQueryHandler(ctx, "sandbox_durability", func() any { return nil })
	serve.signal = workflow.GetSignalChannel(ctx, "submit_command")
	workflow.SetUpdateHandler(ctx, sessionworkflow.SendMessageUpdateName,
		func(ctx workflow.Context, in sessionworkflow.SendMessageInput) (sessionworkflow.SessionMessageVerdict, error) {
			state.acceptedUpdates++
			return serve.takeMessage(ctx, &in)
		})
	workflow.SetUpdateHandler(ctx, sessionworkflow.StartTurnUpdateName,
		func(ctx workflow.Context, in sessionworkflow.StartTurnInput) (sessionworkflow.SessionMessageVerdict, error) {
			state.acceptedUpdates++
			return serve.takeMessage(ctx, &in)
		})
	workflow.SetUpdateHandler(ctx, sessionworkflow.SteerTurnUpdateName,
		func(ctx workflow.Context, in sessionworkflow.SteerTurnInput) (sessionworkflow.SessionMessageVerdict, error) {
			state.acceptedUpdates++
			return serve.takeMessage(ctx, &in)
		})
	workflow.SetUpdateHandler(ctx, sessionworkflow.SubmitCallbackResultUpdateName,
		func(ctx workflow.Context, in submitCallbackResultInput) (sessionworkflow.SessionCommandVerdict, error) {
			state.acceptedUpdates++
			return serve.submitCallbackResult(ctx, in)
		})
	workflow.SetUpdateHandler(ctx, sessionworkflow.UpsertInstructionsUpdateName,
		func(ctx workflow.Context, in sessionworkflow.UpsertInstructionsInput) (sessionworkflow.SessionCommandVerdict, error) {
			state.acceptedUpdates++
			return serve.takeInstructions(ctx, &in)
		})
	workflow.SetUpdateHandler(ctx, sessionworkflow.DeleteInstructionsUpdateName,
		func(ctx workflow.Context, in sessionworkflow.DeleteInstructionsInput) (sessionworkflow.SessionCommandVerdict, error) {
			state.acceptedUpdates++
			return serve.takeInstructions(ctx, &in)
		})
	workflow.SetUpdateHandler(ctx, sessionworkflow.AddSessionInboundUpdateName,
		func(ctx workflow.Context, in sessionworkflow.ClassInbound) (sessionworkflow.AddSessionInboundResult, error) {
			state.acceptedUpdates++
			return serve.addSessionInbound(ctx, in)
		})
	workflow.SetUpdateHandler(ctx, sessionworkflow.RemoveSessionInboundUpdateName,
		func(ctx workflow.Context, in sessionworkflow.RemoveSessionInboundInput) (sessionworkflow.RemoveSessionInboundResult, error) {
			state.acceptedUpdates++
			return serve.removeSessionInbound(ctx, in)
		})
	workflow.SetUpdateHandler(ctx, sessionworkflow.AddSessionOutboundUpdateName,
		func(ctx workflow.Context, in sessionworkflow.ClassOutbound) (sessionworkflow.AddSessionOutboundResult, error) {
			state.acceptedUpdates++
			return serve.addSessionOutbound(ctx, in)
		})
	workflow.SetUpdateHandler(ctx, sessionworkflow.RemoveSessionOutboundUpdateName,
		func(ctx workflow.Context, in sessionworkflow.RemoveSessionOutboundInput) (sessionworkflow.RemoveSessionOutboundResult, error) {
			state.acceptedUpdates++
			return serve.removeSessionOutbound(ctx, in)
		})
	workflow.SetUpdateHandler(ctx, sessionworkflow.SetSessionOutboundsUpdateName,
		func(ctx workflow.Context, in sessionworkflow.SetSessionOutboundsInput) (sessionworkflow.SetSessionOutboundsResult, error) {
			state.acceptedUpdates++
			return serve.setSessionOutbounds(ctx, in)
		})
	workflow.SetUpdateHandler(ctx, sessionworkflow.DeliverInboundEventUpdateName,
		func(ctx workflow.Context, in sessionworkflow.InboundEventDelivery) (any, error) {
			state.acceptedUpdates++
			return serve.deliverInboundEvent(ctx, in)
		})
}

// open opens the Session through the driver (Python WorkflowSessionBinding.open) and reports the run's limits.
func (serve *sessionServe) open(ctx workflow.Context) error {
	state, params := serve.state, serve.params
	openCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: 10 * time.Minute,
		HeartbeatTimeout: 60 * time.Second, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 3}})
	var result openSessionResult
	var carried json.RawMessage
	if state.carried != nil {
		carried = state.carried.DriverState
	}
	// A revived run opens with the conversation the Agents API stored for it.
	history := serve.revivedHistory(ctx)
	var lifecycle map[string]any
	if state.carried != nil {
		lifecycle = state.carried.SandboxLifecycle
	}
	err := executeSealable(openCtx, serve.sealed, activityOpenSession, openSessionInput{Params: params, State: carried,
		History: history, IdleSinceUnixMs: idleSinceOf(state.carried), SandboxLifecycle: lifecycle}).Get(openCtx, &result)
	if err != nil {
		return err
	}
	state.binding = &sessionBinding{driverSessionID: result.SessionID, limits: result.Limits, durable: result.Durable}
	if state.carried != nil && state.carried.StartedAtUnixMs != 0 {
		state.binding.limits.LifetimeDeadlineUnixMs = state.carried.StartedAtUnixMs + result.Limits.LifetimeLimitMs
	}
	serve.idleSince = result.IdleSinceUnixMs
	serve.clock = SessionLimitClock{LifetimeDeadlineUnixMs: state.binding.limits.LifetimeDeadlineUnixMs,
		IdleLimitMs: result.Limits.IdleLimitMs, SandboxReleaseAfterIdleMs: result.Limits.SandboxReleaseAfterIdleMs}
	if state.carried != nil {
		serve.clock.IdleSinceUnixMs = state.carried.IdleSinceUnixMs
		serve.clock.SandboxIdleHandled = state.carried.SandboxIdleHandled
		serve.clock.FreeSinceUnixMs = state.carried.FreeSinceUnixMs
	}
	state.phase = phaseAcceptingCommands
	serve.metricsRunStarted(ctx)
	serve.publish(ctx, sessionInitializedEntry(params))
	if params.InitialCommand == nil && params.InitialTurn == nil {
		serve.publish(ctx, waitingStatusEntry("waiting_for_input"))
	}
	return nil
}

// publish publishes one history entry as a session event.
func (serve *sessionServe) publish(ctx workflow.Context, entry sessionworkflow.HistoryEntry) {
	if entry == nil || serve.sealed {
		// An encrypted Session speaks Session v1, which publishes its sealed history entries alone
		// (publishSealedEntry), never the Task Protocol's rows.
		return
	}
	event := sessionworkflow.WorkflowSessionHistoryEntryEvent{Type: sessionworkflow.EventHistoryEntry, Entry: entry}
	encoded, err := json.Marshal(event)
	if err != nil {
		return
	}
	publishCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: time.Minute,
		RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 3}})
	_ = executeSealable(publishCtx, serve.sealed, activityPublishEvents, PublishEventsRequest{SessionID: serve.params.SessionID,
		TaskType: sessionworkflow.SessionEventTaskType, Events: []json.RawMessage{encoded}}).Get(publishCtx, nil)
}

// serveLoop serves until the Session stops, a limit is reached, or the history is full (Python runtime.serve).
func (serve *sessionServe) serveLoop(ctx workflow.Context) string {
	state := serve.state
	for {
		if state.stopRequested && !state.binding.turnActive() {
			return serveStopped
		}
		// The history budget is spent once the Session is idle: an Update the Workflow just accepted may have
		// started a Turn, which runs before the Session continues as new (Python checks it at the idle wait).
		if !state.binding.turnRunning && state.acceptedUpdates >= serve.maxHistoryUpdates() {
			return serveContinuation
		}
		now := workflow.Now(ctx).UnixMilli()
		if now >= state.binding.limits.LifetimeDeadlineUnixMs {
			serve.stopAtLimit(ctx, sessionworkflow.LimitLifetime)
			continue
		}
		if state.binding.turnRunning {
			serve.clock.SessionWasBusy()
			// A Turn runs: take its start answer, poll it, and take the signals that arrive meanwhile.
			if state.binding.startFuture != nil {
				if err := serve.takeTurnStart(ctx); err != nil {
					serve.turnErr = err
					return serveFailed
				}
				continue
			}
			serve.pollTurn(ctx)
			selector := workflow.NewSelector(ctx)
			selector.AddReceive(serve.signal, func(c workflow.ReceiveChannel, more bool) {
				serve.takeSignal(ctx, c)
			})
			addFuture(selector, state.binding.pollFuture, func(f workflow.Future) {
				if err := serve.takeTurnPoll(ctx); err != nil {
					serve.turnErr = err
				}
			})
			for _, command := range state.binding.commands {
				addFuture(selector, command, func(f workflow.Future) {
					if err := f.Get(ctx, nil); err != nil {
						workflow.GetLogger(ctx).Warn("A command to the running Turn failed", "error", err.Error())
					}
				})
			}
			state.binding.commands = nil
			selector.Select(ctx)
			if serve.turnErr != nil {
				return serveFailed
			}
			continue
		}
		if serve.checkpointOwed && state.binding.durable {
			serve.checkpointOwed = false
			serve.checkpointSandbox(ctx)
		}
		event, wait := serve.clock.Next(now, true, true, "")
		switch event {
		case sessionworkflow.LimitLifetime, sessionworkflow.LimitIdle:
			serve.stopAtLimit(ctx, string(event))
			continue
		case SandboxIdle:
			serve.releaseSandbox(ctx)
			serve.clock.SandboxIdleActed()
			continue
		}
		if serve.clock.IdleSinceUnixMs != nil {
			serve.idleSince = *serve.clock.IdleSinceUnixMs
		}
		// Wait for a command or the next limit point. A command that starts a Turn runs it here, so the loop
		// sees the Turn through binding.turnRunning on its next pass.
		selector := workflow.NewSelector(ctx)
		selector.AddReceive(serve.signal, func(c workflow.ReceiveChannel, more bool) {
			serve.takeSignal(ctx, c)
		})
		selector.AddFuture(workflow.NewTimer(ctx, wait), func(f workflow.Future) {})
		selector.Select(ctx)
	}
}

// checkpointSandbox saves the idle Session's sandbox, when its durability keeps checkpoints (Python
// SandboxCoordinator.watch_idle). Best effort: a failure is the durability's to log.
func (serve *sessionServe) checkpointSandbox(ctx workflow.Context) {
	checkpointCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: 10 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
	_ = workflow.ExecuteActivity(checkpointCtx, activityCheckpointSandbox, serve.state.binding.driverSessionID).
		Get(checkpointCtx, nil)
}

// releaseSandbox frees the Session's sandbox once it has been idle long enough (Python the sandbox idle point).
func (serve *sessionServe) releaseSandbox(ctx workflow.Context) {
	state := serve.state
	releaseCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: 2 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
	_ = workflow.ExecuteActivity(releaseCtx, activityReleaseSandbox, state.binding.driverSessionID).Get(releaseCtx, nil)
	workflow.GetLogger(ctx).Info("session sandbox released after idle", "session_id", serve.params.SessionID)
}

// maxHistoryUpdates is the number of accepted Updates after which the Workflow continues as new.
func (serve *sessionServe) maxHistoryUpdates() int {
	if serve.state.binding != nil && serve.state.binding.limits.MaxHistoryUpdates > 0 {
		return serve.state.binding.limits.MaxHistoryUpdates
	}
	return DefaultMaxHistoryUpdates
}

// stopAtLimit stops the Session because it reached cause (Python stop_at_limit).
func (serve *sessionServe) stopAtLimit(ctx workflow.Context, cause string) {
	state := serve.state
	state.endCause = &cause
	state.stoppedAtOwnLimit = true
	state.stopRequested = true
	if state.binding.turnActive() {
		serve.interruptTurn(ctx, state.binding.activeTurn)
	}
}

// closeSession closes the Session through the driver.
func (serve *sessionServe) closeSession(ctx workflow.Context) {
	state := serve.state
	if state.binding == nil {
		return
	}
	closeCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: 2 * time.Minute})
	_ = executeSealable(closeCtx, serve.sealed, activityCloseSession, closeSessionInput{SessionID: state.binding.driverSessionID}).Get(closeCtx, nil)
	state.binding = nil
}

// classifyFailure turns an error into the Session's failure (Python classify_session_failure).
func classifyFailure(err error) *sessionFailure {
	var turn *turnFailedError
	if errors.As(err, &turn) {
		return &sessionFailure{Code: sessionworkflow.FailureTurnFailed, FinalMessage: "The turn failed."}
	}
	var active *turnActiveError
	if errors.As(err, &active) {
		return &sessionFailure{Code: sessionworkflow.FailureStartInputInvalid, FinalMessage: err.Error()}
	}
	var stale *staleTurnError
	if errors.As(err, &stale) {
		return &sessionFailure{Code: sessionworkflow.FailureStartInputInvalid, FinalMessage: err.Error()}
	}
	var options *OptionsError
	if errors.As(err, &options) {
		return &sessionFailure{Code: sessionworkflow.FailureStartInputInvalid, FinalMessage: err.Error()}
	}
	// A refused start input travels from the activity as an application error typed with its failure code.
	var app *temporal.ApplicationError
	if errors.As(err, &app) && workflowFailureCodes[app.Type()] {
		return &sessionFailure{Code: app.Type(), FinalMessage: app.Message()}
	}
	return &sessionFailure{Code: sessionworkflow.FailureInternalError, FinalMessage: err.Error()}
}

// workflowFailureCodes are the failure codes a refused start input ends a Session with.
var workflowFailureCodes = map[string]bool{
	sessionworkflow.FailureStartInputInvalid:        true,
	sessionworkflow.FailureModelOverrideUnsupported: true,
	sessionworkflow.FailureEnvironmentUnsupported:   true,
	sessionworkflow.FailureChildSessionUnverified:   true,
}

// failedOutput is the output of a failed Session (Python _failed_output).
func failedOutput(failure *sessionFailure, startRefusal *sessionworkflow.ChannelRefusal) sessionworkflow.SessionWorkflowOutput {
	reason := sessionworkflow.TerminationFailed
	public := publicFinalMessage(sessionworkflow.TerminationFailed, nil)
	return sessionworkflow.SessionWorkflowOutput{FinalMessage: &failure.FinalMessage, PublicFinalMessage: &public,
		FailureCode: &failure.Code, TerminationReason: &reason, StartRefusal: startRefusal}
}

// firstContent flattens context messages into one message's content.
func firstContent(messages []harness.Content) harness.Content {
	var content harness.Content
	for _, message := range messages {
		content = append(content, message...)
	}
	return content
}

func removeString(values []string, value string) []string {
	var out []string
	for _, v := range values {
		if v != value {
			out = append(out, v)
		}
	}
	return out
}

func optionalInt64(value int64) *int64 {
	if value == 0 {
		return nil
	}
	return &value
}
