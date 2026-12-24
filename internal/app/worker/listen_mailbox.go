package worker

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/transport/telemetry"
)

// This file mirrors Python mistralai.vibe_agents.sdk.app.worker.listen_mailbox: the mailbox workflow of a listened
// agent. A listened agent runs where its author works, yet the controller's router routes its channel events as a
// served agent's: it starts a Session Workflow for each new key, then delivers each event with the
// deliver_inbound_event Update. The listener's worker serves this workflow instead. Each mailbox holds one
// in-process Session in the listener's process; its handlers run in the handler activity, and their prompts reach
// the in-process Session through the open and apply activities (listen_mailbox_activities.go).
//
// History keeps what a served Session keeps for its events, in the same InboundLedger and by the same rules. The
// conversation lives in the listener's process only.
//
// A mailbox ends: on a stop or a cancel of its workflow (stopped); at the idle and lifetime limits (stopped, with
// that limit as its end cause); when its in-process Session ended in the listener's process (stopped, and the event
// that found it ended is refused for now); when the event the router started it for is dropped, or its handler
// fails, before any prompt was admitted (completed). Each of these cancels the in-process Session.

// The mailbox's timings (Python _OPEN_TIMEOUT, _APPLY_TIMEOUT, _APPLY_ATTEMPTS, _OPEN_WAIT, _OWED_FOR, _CANCEL_SENT,
// _CLOSE_TIMEOUT, _END_GRACE).
const (
	MailboxOpenTimeout  = 9900 * time.Second
	mailboxHeartbeat    = 60 * time.Second
	mailboxApplyTimeout = 5 * time.Second
	mailboxApplyTries   = 3
	mailboxOpenWait     = 10 * time.Second
	mailboxOwedFor      = 15 * time.Minute
	mailboxCancelSent   = 10 * time.Millisecond
	mailboxCloseTimeout = 60 * time.Second
	mailboxEndGrace     = time.Second
)

// What the mailbox says to a console (Python _LISTENING, _NOT_SERVED, _NOT_ROUTED).
const (
	mailboxListening = "This agent runs in a local process that listens for its channel events: this session takes " +
		"those events only, and its conversation is in that process. Talk to the agent where it runs."
	mailboxNotServed = "The process listening for this agent could not open its sessions: a process with no session " +
		"opener for this agent took the open. Run one listening process per agent."
	mailboxNotRouted = "This agent runs in a local process that listens for its channel events: only those events " +
		"start its sessions."
)

// MailboxState is what a mailbox carries across Continue-As-New (Python MailboxState).
type MailboxState struct {
	HandledInboundEvents             []string         `json:"handled_inbound_events"`
	FailedInboundEvents              []string         `json:"failed_inbound_events"`
	OpenerDedupKey                   *string          `json:"opener_dedup_key"`
	OpenerDropPending                bool             `json:"opener_drop_pending"`
	InboundRedeliveriesOwedSinceUnix map[string]int64 `json:"inbound_redeliveries_owed_since_unix_ms"`
	State                            map[string]any   `json:"state"`
	StartedAtUnixMs                  int64            `json:"started_at_unix_ms"`
	LastEventUnixMs                  int64            `json:"last_event_unix_ms"`
	LastTurnID                       *string          `json:"last_turn_id"`
	TurnRanAtIdleCheck               bool             `json:"turn_ran_at_idle_check"`
	TurnUnreadAtIdleCheck            bool             `json:"turn_unread_at_idle_check"`
}

// MailboxConfig is what one agent's mailbox workflow is built with (Python build_mailbox_workflow_class's
// arguments and the settings it reads).
type MailboxConfig struct {
	// AgentName is the name the agent is registered under.
	AgentName string
	// InboundIDs are the ids of the agent's inbounds.
	InboundIDs []string
	// LifetimeLimit and IdleLimit end a mailbox; 0 for the served Session's defaults.
	LifetimeLimit time.Duration
	IdleLimit     time.Duration
	// Tracker reports each event's outcome; nil reports none.
	Tracker *telemetry.Tracker
}

// mailboxApplyRefusals is what an apply that did not admit the prompt tells AfterRefusal (Python _APPLY_REFUSALS).
var mailboxApplyRefusals = map[string]string{
	ApplyBusy:     sessionworkflow.VerdictSessionBusy,
	ApplyUnopened: sessionworkflow.VerdictSessionBusy,
	ApplyRefused:  sessionworkflow.VerdictMessageRejected,
}

// ErrMailboxEncrypted refuses a mailbox on a worker with the encryption key (Python AgentProjectError).
var ErrMailboxEncrypted = errors.New("channels.listen() serves an agent's inbound events, which encrypted Sessions do " +
	"not take: unset AGENTS_SDK_ENCRYPTION_KEY to listen.")

// BuildMailboxWorkflow builds the mailbox workflow of the agent registered as config.AgentName (Python
// build_mailbox_workflow_class) and registers its opener and inbound handlers on host. It returns the workflow's
// name, which is also its task queue, and its function.
func BuildMailboxWorkflow(config MailboxConfig, host *MailboxHost, opener SessionOpener, handlers InboundHandlers) (
	string, func(workflow.Context, sessionworkflow.SessionWorkflowStartInput) (sessionworkflow.SessionWorkflowOutput, error), error) {
	if strings.TrimSpace(os.Getenv(EncryptionKeyEnv)) != "" {
		return "", nil, ErrMailboxEncrypted
	}
	name := MailboxWorkflowName(config.AgentName)
	host.Register(name, opener, handlers)
	if config.InboundIDs == nil && handlers != nil {
		config.InboundIDs = handlers.InboundIDs()
	}
	if config.LifetimeLimit <= 0 {
		config.LifetimeLimit = DefaultLifetimeLimitSeconds * time.Second
	}
	if config.IdleLimit <= 0 {
		config.IdleLimit = DefaultIdleTimeoutSeconds * time.Second
	}
	run := func(ctx workflow.Context, params sessionworkflow.SessionWorkflowStartInput) (sessionworkflow.SessionWorkflowOutput, error) {
		mailbox := &listenMailbox{config: config, registryName: name, ledger: &InboundLedger{},
			owedSince: map[string]int64{}, phase: phaseStarting}
		return mailbox.run(ctx, params)
	}
	return name, run, nil
}

// listenMailbox is one mailbox run (Python _ListenMailboxWorkflow).
type listenMailbox struct {
	config             MailboxConfig
	registryName       string
	lock               workflow.Mutex
	carried            MailboxState
	ledger             *InboundLedger
	owedSince          map[string]int64
	lifetimeDeadlineMs int64
	idleLimitMs        int64
	inboundStart       *sessionworkflow.InboundSessionStart
	params             sessionworkflow.SessionWorkflowStartInput
	sessionID          string
	mailboxID          string
	phase              string
	end                string
	endCause           string
	inFlight           []string
	dropCheck          bool
	opening            *mailboxOpening
	logger             interface {
		Info(string, ...any)
		Warn(string, ...any)
		Error(string, ...any)
	}
}

// mailboxOpening is the open of the in-process Session, which outlives the delivery that started it.
type mailboxOpening struct {
	done   bool
	err    error
	cancel workflow.CancelFunc
	future workflow.Future
}

func nowMs(ctx workflow.Context) int64 { return workflow.Now(ctx).UnixMilli() }

func (m *listenMailbox) run(ctx workflow.Context, params sessionworkflow.SessionWorkflowStartInput) (sessionworkflow.SessionWorkflowOutput, error) {
	m.logger = workflow.GetLogger(ctx)
	m.lock = workflow.NewMutex(ctx)
	m.params = params
	m.sessionID = params.SessionID
	m.mailboxID = workflow.GetInfo(ctx).WorkflowExecution.ID
	if err := m.registerHandlers(ctx); err != nil {
		return sessionworkflow.SessionWorkflowOutput{}, err
	}
	carried, err := mailboxCarriedState(ctx, params)
	if err != nil {
		return sessionworkflow.SessionWorkflowOutput{}, err
	}
	if carried == nil {
		if refusal := mailboxRefusedStart(params, m.config.InboundIDs); refusal != "" {
			m.phase = phaseTerminal
			reason, code, message := sessionworkflow.TerminationFailed, sessionworkflow.FailureStartInputInvalid, refusal
			public := publicFinalMessage(reason, nil)
			return sessionworkflow.SessionWorkflowOutput{TerminationReason: &reason, FinalMessage: &message,
				PublicFinalMessage: &public, FailureCode: &code}, nil
		}
		// The controller made the Session running when it started it; the waiting status frees its slot.
		m.emitSessionStarted(ctx)
		now := nowMs(ctx)
		m.carried.StartedAtUnixMs, m.carried.LastEventUnixMs = now, now
	} else {
		m.carried = *carried
		m.restoreLedger()
	}
	m.lifetimeDeadlineMs = m.carried.StartedAtUnixMs + m.config.LifetimeLimit.Milliseconds()
	m.idleLimitMs = m.config.IdleLimit.Milliseconds()
	m.inboundStart = params.InboundStart
	m.phase = phaseAcceptingCommands
	m.checkDroppedOpenerLater(ctx)
	cleanup := ctx
	if err := m.serve(ctx); err != nil {
		if !temporal.IsCanceledError(err) {
			return sessionworkflow.SessionWorkflowOutput{}, err
		}
		// A cancel of the workflow, as a served Session takes it: a stop.
		m.stop()
		cleanup, _ = workflow.NewDisconnectedContext(ctx)
	} else if m.end == "" {
		// Deliveries that wait for the lock are refused for now: the router delivers each to the next run.
		m.phase = phaseContinuing
		if err := workflow.Await(ctx, func() bool { return workflow.AllHandlersFinished(ctx) }); err != nil {
			m.stop()
			cleanup, _ = workflow.NewDisconnectedContext(ctx)
		}
	}
	if m.end == "" {
		// After the drain: a delivery refused as continuing meanwhile is owed.
		m.forgetExpiredOwed(ctx)
		m.carryLedger()
		return sessionworkflow.SessionWorkflowOutput{}, workflow.NewContinueAsNewError(ctx, workflow.GetInfo(ctx).WorkflowType.Name,
			mailboxContinueAsNewInput(params, m.carried))
	}
	m.phase = phaseTerminal
	if err := workflow.Await(cleanup, func() bool { return workflow.AllHandlersFinished(cleanup) }); err != nil {
		cleanup, _ = workflow.NewDisconnectedContext(ctx)
	} else if err := workflow.Sleep(cleanup, mailboxEndGrace); err != nil {
		cleanup, _ = workflow.NewDisconnectedContext(ctx)
	}
	m.close(cleanup)
	var cause *string
	if m.endCause != "" {
		cause = &m.endCause
	}
	m.logger.Info("listen_mailbox_ended", "session_id", m.sessionID, "termination_reason", m.end, "end_cause", m.endCause)
	end := m.end
	public := publicFinalMessage(end, cause)
	output := sessionworkflow.SessionWorkflowOutput{TerminationReason: &end, EndCause: cause, PublicFinalMessage: &public}
	if end == sessionworkflow.TerminationFailed {
		message, code := mailboxNotServed, sessionworkflow.FailureInternalError
		output.FinalMessage, output.FailureCode = &message, &code
	}
	return output, nil
}

// emitSessionStarted publishes the rows of a Session that starts idle (Python lifecycle.emit_session_started).
func (m *listenMailbox) emitSessionStarted(ctx workflow.Context) {
	for _, entry := range []sessionworkflow.HistoryEntry{sessionInitializedEntry(m.params), waitingStatusEntry("waiting_for_input")} {
		if entry == nil {
			continue
		}
		if typed, ok := entry.(*sessionworkflow.StateHistoryEntry); ok && typed == nil {
			continue
		}
		encoded, err := json.Marshal(sessionworkflow.WorkflowSessionHistoryEntryEvent{Type: sessionworkflow.EventHistoryEntry, Entry: entry})
		if err != nil {
			continue
		}
		publishCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: time.Minute,
			RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 3}})
		_ = workflow.ExecuteActivity(publishCtx, activityPublishEvents, PublishEventsRequest{SessionID: m.sessionID,
			TaskType: sessionworkflow.SessionEventTaskType, Events: []json.RawMessage{encoded}}).Get(publishCtx, nil)
	}
}

// serve waits for an end or for Continue-As-New, and ends the mailbox at its idle or lifetime limit (Python _serve).
// It returns the workflow's cancel.
func (m *listenMailbox) serve(ctx workflow.Context) error {
	for m.end == "" && !continueAsNewSuggested(ctx) {
		now := nowMs(ctx)
		lifetimeLeft := m.lifetimeDeadlineMs - now
		idleLeft := m.carried.LastEventUnixMs + m.idleLimitMs - now
		if lifetimeLeft <= 0 {
			m.endAtLimit(sessionworkflow.LimitLifetime)
			return nil
		}
		busy := m.busy()
		if idleLeft <= 0 && !busy {
			lastEvent := m.carried.LastEventUnixMs
			running, err := m.turnRunning(ctx)
			if err != nil {
				return err
			}
			if m.busy() || m.carried.LastEventUnixMs != lastEvent {
				continue
			}
			if running == nil && !m.carried.TurnUnreadAtIdleCheck {
				m.carried.TurnUnreadAtIdleCheck = true
				m.carried.LastEventUnixMs = nowMs(ctx)
				continue
			}
			m.carried.TurnUnreadAtIdleCheck = false
			if running == nil {
				m.carried.TurnRanAtIdleCheck = false
			} else if *running || m.carried.TurnRanAtIdleCheck {
				m.carried.TurnRanAtIdleCheck = *running
				m.carried.LastEventUnixMs = nowMs(ctx)
				continue
			}
			m.endAtLimit(sessionworkflow.LimitIdle)
			return nil
		}
		timeout := lifetimeLeft
		if !busy {
			timeout = min(lifetimeLeft, idleLeft)
		}
		if _, err := workflow.AwaitWithTimeout(ctx, time.Duration(max(timeout, 1))*time.Millisecond, func() bool {
			return m.end != "" || continueAsNewSuggested(ctx) || busy && !m.busy()
		}); err != nil {
			return err
		}
	}
	return nil
}

func continueAsNewSuggested(ctx workflow.Context) bool {
	return workflow.GetInfo(ctx).GetContinueAsNewSuggested()
}

// busy reports whether a delivery or the open of the in-process Session is in flight (Python _busy).
func (m *listenMailbox) busy() bool {
	return len(m.inFlight) > 0 || m.opening != nil && !m.opening.done
}

// admitted reports whether the in-process Session took a prompt (Python _admitted).
func (m *listenMailbox) admitted() bool { return m.carried.LastTurnID != nil }

// turnRunning reads whether the last Turn still runs; nil when it could not be read. It errs on a cancel only.
func (m *listenMailbox) turnRunning(ctx workflow.Context) (*bool, error) {
	if m.carried.LastTurnID == nil {
		no := false
		return &no, nil
	}
	var running *bool
	err := workflow.ExecuteLocalActivity(m.localCtx(ctx, mailboxApplyTimeout, 1), MailboxTurnActivityName,
		MailboxTurnInput{MailboxID: m.mailboxID, TurnID: *m.carried.LastTurnID}).Get(ctx, &running)
	if err != nil {
		if temporal.IsCanceledError(err) {
			return nil, err
		}
		return nil, nil
	}
	return running, nil
}

func (m *listenMailbox) localCtx(ctx workflow.Context, timeout time.Duration, attempts int32) workflow.Context {
	return workflow.WithLocalActivityOptions(ctx, workflow.LocalActivityOptions{StartToCloseTimeout: timeout,
		RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: attempts}})
}

// close cancels the in-process Session (Python _close).
func (m *listenMailbox) close(ctx workflow.Context) {
	if opening := m.opening; opening != nil && !opening.done {
		opening.cancel()
		_ = workflow.Await(ctx, func() bool { return opening.done })
		_ = workflow.Sleep(ctx, mailboxCancelSent)
	}
	err := workflow.ExecuteLocalActivity(m.localCtx(ctx, mailboxCloseTimeout, 1), MailboxCloseActivityName,
		MailboxCloseInput{MailboxID: m.mailboxID}).Get(ctx, nil)
	if err != nil {
		m.logger.Error("listen_local_session_close_failed", "session_id", m.sessionID, "error_message", err.Error())
	}
}

// registerHandlers registers the mailbox's Updates and its signal.
func (m *listenMailbox) registerHandlers(ctx workflow.Context) error {
	register := func(name string, handler any, validator any) error {
		return workflow.SetUpdateHandlerWithOptions(ctx, name, handler, workflow.UpdateHandlerOptions{Validator: validator})
	}
	if err := register(sessionworkflow.DeliverInboundEventUpdateName, m.deliverInboundEvent, m.validateInboundEvent); err != nil {
		return err
	}
	if err := register("submit_command_for_verdict", m.submitCommandForVerdict, nil); err != nil {
		return err
	}
	if err := register("admit_command", func(workflow.Context, json.RawMessage) (any, error) {
		// A Session's message to another: the mailbox's conversation is the listener's, so it takes none.
		return nil, commandUpdateRefused(sessionworkflow.VerdictSessionNotAcceptingCommands)
	}, nil); err != nil {
		return err
	}
	refuseMessage := func(workflow.Context, json.RawMessage) (sessionworkflow.SessionMessageVerdict, error) {
		return mailboxRefuseMessage(), nil
	}
	for _, name := range []string{sessionworkflow.SendMessageUpdateName, sessionworkflow.StartTurnUpdateName,
		sessionworkflow.SteerTurnUpdateName} {
		if err := register(name, refuseMessage, nil); err != nil {
			return err
		}
	}
	if err := register(sessionworkflow.SubmitCallbackResultUpdateName, func(workflow.Context, json.RawMessage) (sessionworkflow.SessionCommandVerdict, error) {
		reason := sessionworkflow.VerdictCallbackUnknown
		return sessionworkflow.SessionCommandVerdict{Accepted: false, Reason: &reason}, nil
	}, nil); err != nil {
		return err
	}
	refuseInstructions := func(workflow.Context, json.RawMessage) (sessionworkflow.SessionCommandVerdict, error) {
		reason, message := sessionworkflow.VerdictInstructionsRejected, mailboxListening
		return sessionworkflow.SessionCommandVerdict{Accepted: false, Reason: &reason, Message: &message}, nil
	}
	for _, name := range []string{sessionworkflow.UpsertInstructionsUpdateName, sessionworkflow.DeleteInstructionsUpdateName} {
		if err := register(name, refuseInstructions, nil); err != nil {
			return err
		}
	}
	signal := workflow.GetSignalChannel(ctx, "submit_command")
	workflow.Go(ctx, func(ctx workflow.Context) {
		for {
			var raw json.RawMessage
			if !signal.Receive(ctx, &raw) {
				return
			}
			command, err := sessionworkflow.DecodeSessionWorkflowCommand(raw)
			if system, ok := command.(*sessionworkflow.SystemCommand); err == nil && ok && system.Action == "stop" {
				m.stop()
				continue
			}
			var head struct {
				Type string `json:"type"`
			}
			_ = json.Unmarshal(raw, &head)
			m.logger.Info("listen_mailbox_command_ignored", "session_id", m.sessionID, "command_type", head.Type)
		}
	})
	return nil
}

func mailboxRefuseMessage() sessionworkflow.SessionMessageVerdict {
	reason, message := sessionworkflow.VerdictMessageRejected, mailboxListening
	return sessionworkflow.SessionMessageVerdict{Accepted: false, Reason: &reason, Message: &message}
}

// submitCommandForVerdict takes a stop, which ends the mailbox, and refuses anything else (Python
// submit_command_for_verdict).
func (m *listenMailbox) submitCommandForVerdict(_ workflow.Context, raw json.RawMessage) (sessionworkflow.SessionCommandVerdict, error) {
	command, err := sessionworkflow.DecodeSessionWorkflowCommand(raw)
	if err != nil {
		return sessionworkflow.SessionCommandVerdict{}, err
	}
	if system, ok := command.(*sessionworkflow.SystemCommand); ok {
		if system.Action != "stop" {
			reason := sessionworkflow.VerdictStaleTurn
			return sessionworkflow.SessionCommandVerdict{Accepted: false, Reason: &reason}, nil
		}
		if m.end != "" && m.end != sessionworkflow.TerminationStopped {
			reason := sessionworkflow.VerdictSessionNotAcceptingCommands
			return sessionworkflow.SessionCommandVerdict{Accepted: false, Reason: &reason}, nil
		}
		m.stop()
		return sessionworkflow.SessionCommandVerdict{Accepted: true}, nil
	}
	reason, message := sessionworkflow.VerdictMessageRejected, mailboxListening
	return sessionworkflow.SessionCommandVerdict{Accepted: false, Reason: &reason, Message: &message}, nil
}

// validateInboundEvent is the Update's validator: a refused event stays out of history (Python
// _validate_inbound_event).
func (m *listenMailbox) validateInboundEvent(_ workflow.Context, delivery sessionworkflow.InboundEventDelivery) error {
	if delivery.InboundID == "" {
		return inboundNotDeclared()
	}
	if delivery.DedupKey != "" {
		if err := refuseHandledEvent(m.ledger.Known(sessionworkflow.InboundEventKey(delivery.InboundID, delivery.DedupKey))); err != nil {
			return err
		}
	}
	if !slices.Contains(m.config.InboundIDs, delivery.InboundID) {
		return inboundNotDeclared()
	}
	if m.phase == phaseContinuing {
		return commandUpdateRefused(sessionworkflow.VerdictSessionContinuing)
	}
	if m.phase == phaseTerminal || m.end != "" {
		return commandUpdateRefused(sessionworkflow.VerdictSessionNotAcceptingCommands)
	}
	return nil
}

// deliverInboundEvent runs the handler of one of the agent's inbounds on one event, then sends its prompt to the
// in-process Session (Python deliver_inbound_event).
func (m *listenMailbox) deliverInboundEvent(ctx workflow.Context, delivery sessionworkflow.InboundEventDelivery) (any, error) {
	if err := workflow.Await(ctx, func() bool { return m.phase != phaseStarting }); err != nil {
		return nil, err
	}
	key := sessionworkflow.InboundEventKey(delivery.InboundID, delivery.DedupKey)
	m.inFlight = append(m.inFlight, key)
	refusedForNow := false
	err := m.deliver(ctx, delivery, key)
	var app *temporal.ApplicationError
	if errors.As(err, &app) {
		refusedForNow = app.Message() == sessionworkflow.VerdictSessionBusy
		if app.Type() == sessionworkflow.CommandUpdateRefusedErrorType {
			// As a served Session: every refusal of an event not handled is owed a redelivery.
			m.owe(ctx, key)
		}
	}
	m.inFlight = removeFirst(m.inFlight, key)
	if !refusedForNow {
		// A delivery refused for now did nothing: a Session that never opens still ends at the idle limit.
		m.carried.LastEventUnixMs = nowMs(ctx)
		m.carried.TurnRanAtIdleCheck = false
		m.carried.TurnUnreadAtIdleCheck = false
	}
	m.checkDroppedOpenerLater(ctx)
	return nil, err
}

func (m *listenMailbox) deliver(ctx workflow.Context, delivery sessionworkflow.InboundEventDelivery, key string) error {
	if err := m.lock.Lock(ctx); err != nil {
		return err
	}
	defer m.lock.Unlock()
	if known := m.ledger.Known(key); known != KnownNew {
		// Accepted while an earlier delivery of the event ran, which answered for it: answer as it did.
		m.logger.Info("inbound_event_duplicate", "inbound_id", delivery.InboundID, "dedup_key", delivery.DedupKey)
		if known == KnownFailed {
			return inboundHandlerFailed()
		}
		return nil
	}
	// Before the refusal: a delivery refused for now is still the opening event when the router delivers it again.
	opener := m.ledger.TakeOpener(m.inboundStart, delivery)
	if err := m.refuseUnlessAccepting(); err != nil {
		return err
	}
	unopened := m.ledger.Unopened(opener, m.admitted())
	if unopened {
		m.logger.Info("inbound_event_in_unopened_session", "session_id", m.sessionID, "inbound_id", delivery.InboundID,
			"dedup_key", delivery.DedupKey)
		if m.carried.State != nil {
			m.carried.State = map[string]any{}
		}
	}
	var outcome InboundHandlerOutcome
	err := workflow.ExecuteLocalActivity(m.localCtx(ctx, InboundHandlerTimeout, InboundHandlerAttempts),
		InboundHandlerActivityName, InboundHandlerRequest{WorkflowName: m.registryName, Delivery: delivery,
			State: m.carried.State, StartsSession: opener || unopened}).Get(ctx, &outcome)
	if err != nil {
		if temporal.IsCanceledError(err) {
			return err
		}
		m.logger.Error("inbound_handler_failed", "session_id", m.sessionID, "workflow_name", m.registryName,
			"inbound_id", delivery.InboundID, "dedup_key", delivery.DedupKey, "error_message", err.Error())
		m.report(ctx, delivery, opener, InboundHandlerFailureResult(err), "")
		m.ledger.Fail(key, opener)
		return inboundHandlerFailed()
	}
	// A stop or Continue-As-New may have come while the handler ran: the router delivers the event again.
	if err := m.refuseUnlessAccepting(); err != nil {
		return err
	}
	detail := InboundTooLarge(outcome)
	step := AfterHandler(outcome.Prompt, detail != "")
	if step.Drop != "" {
		if step.KeepsState() && outcome.State != nil {
			m.carried.State = outcome.State
		}
		m.dropped(ctx, delivery, key, opener, detail, step.Drop)
		return nil
	}
	applied, err := m.apply(ctx, delivery, *step.Offer, outcome.Context)
	if err != nil {
		return err
	}
	if applied.Result == ApplyEnded {
		if m.end == "" {
			m.logger.Warn("listen_local_session_ended", "session_id", m.sessionID)
			m.stop()
		}
		return commandUpdateRefused(sessionworkflow.VerdictSessionNotAcceptingCommands)
	}
	if applied.Result != ApplyAdmitted {
		// The state stays as it was, as a served Session gives it back for a refused prompt.
		refused := AfterRefusal(mailboxApplyRefusals[applied.Result])
		if refused.Drop != "" {
			m.dropped(ctx, delivery, key, opener, deref(applied.Detail), refused.Drop)
			return nil
		}
		return commandUpdateRefused(refused.Redeliver)
	}
	if outcome.State != nil {
		m.carried.State = outcome.State
	}
	m.ledger.Record(key)
	m.carried.LastTurnID = applied.TurnID
	m.report(ctx, delivery, opener, telemetry.InboundHandled, deref(applied.TurnID))
	m.logger.Info("listen_prompt_admitted", "session_id", m.sessionID, "inbound_id", delivery.InboundID,
		"dedup_key", delivery.DedupKey, "turn_id", deref(applied.TurnID))
	return nil
}

// apply sends the prompt to the in-process Session, opening it first when this process holds none (Python
// _apply). It errs with the mailbox's own refusal, or a cancel.
func (m *listenMailbox) apply(ctx workflow.Context, delivery sessionworkflow.InboundEventDelivery, prompt string,
	context *string) (MailboxApplyResult, error) {
	request := MailboxApplyInput{MailboxID: m.mailboxID, Delivery: delivery, Prompt: prompt, Context: context}
	opening := m.opening
	if opening == nil || opening.done {
		// While the Session opens, the apply would wait for the open on the Session's lock: skipped.
		var applied MailboxApplyResult
		if err := workflow.ExecuteLocalActivity(m.localCtx(ctx, mailboxApplyTimeout, mailboxApplyTries),
			MailboxApplyActivityName, request).Get(ctx, &applied); err != nil {
			return m.notApplied(delivery, err, "apply")
		}
		if applied.Result != ApplyUnopened {
			return applied, nil
		}
		// A stop, a limit or Continue-As-New may have come while the apply ran.
		if err := m.refuseUnlessAccepting(); err != nil {
			return MailboxApplyResult{}, err
		}
		opening = m.open(ctx)
	}
	ok, err := workflow.AwaitWithTimeout(ctx, mailboxOpenWait, func() bool { return opening.done || m.end != "" })
	if err != nil {
		return MailboxApplyResult{}, err
	}
	if !ok {
		m.logger.Info("listen_local_session_opening", "session_id", m.sessionID, "dedup_key", delivery.DedupKey)
		return MailboxApplyResult{Result: ApplyBusy}, nil
	}
	if !opening.done {
		return MailboxApplyResult{Result: ApplyEnded}, nil
	}
	if opening.err != nil {
		return m.notApplied(delivery, opening.err, "open")
	}
	// A stop, a limit or Continue-As-New may have come while the Session opened.
	if err := m.refuseUnlessAccepting(); err != nil {
		return MailboxApplyResult{}, err
	}
	var applied MailboxApplyResult
	if err := workflow.ExecuteLocalActivity(m.localCtx(ctx, mailboxApplyTimeout, mailboxApplyTries),
		MailboxApplyActivityName, request).Get(ctx, &applied); err != nil {
		return m.notApplied(delivery, err, "apply")
	}
	return applied, nil
}

// open starts the open activity of the in-process Session, which runs on while deliveries stop waiting for it.
func (m *listenMailbox) open(ctx workflow.Context) *mailboxOpening {
	openCtx, cancel := workflow.WithCancel(ctx)
	openCtx = workflow.WithActivityOptions(openCtx, workflow.ActivityOptions{StartToCloseTimeout: MailboxOpenTimeout,
		HeartbeatTimeout: mailboxHeartbeat, WaitForCancellation: true, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
	opening := &mailboxOpening{cancel: cancel}
	opening.future = workflow.ExecuteActivity(openCtx, MailboxOpenActivityName, MailboxOpenInput{WorkflowName: m.registryName,
		MailboxID: m.mailboxID, SessionID: m.sessionID, Lost: m.admitted()})
	m.opening = opening
	workflow.Go(ctx, func(ctx workflow.Context) {
		opening.err = opening.future.Get(ctx, nil)
		if opening.err == nil {
			// The open counts as activity: the router's next delivery finds the Session open.
			m.carried.LastEventUnixMs = nowMs(ctx)
		} else if !temporal.IsCanceledError(opening.err) {
			m.logger.Warn("listen_local_session_open_failed", "session_id", m.sessionID, "error_message", opening.err.Error())
		}
		opening.done = true
	})
	return opening
}

// notApplied reads why an apply or an open failed (Python _not_applied).
func (m *listenMailbox) notApplied(delivery sessionworkflow.InboundEventDelivery, err error, stage string) (MailboxApplyResult, error) {
	if temporal.IsCanceledError(err) {
		return MailboxApplyResult{}, err
	}
	m.logger.Error("listen_prompt_not_applied", "session_id", m.sessionID, "workflow_name", m.registryName,
		"inbound_id", delivery.InboundID, "dedup_key", delivery.DedupKey, "stage", stage, "error_message", err.Error())
	var app *temporal.ApplicationError
	if errors.As(err, &app) && app.Type() == mailboxNotServedErrorType {
		// No later delivery opens a Session either: the mailbox fails.
		if m.end == "" {
			m.end = sessionworkflow.TerminationFailed
		}
		return MailboxApplyResult{Result: ApplyEnded}, nil
	}
	return MailboxApplyResult{Result: ApplyBusy}, nil
}

func (m *listenMailbox) stop() {
	if m.end == "" {
		m.logger.Info("listen_mailbox_stop_requested", "session_id", m.sessionID)
		m.end = sessionworkflow.TerminationStopped
	}
}

func (m *listenMailbox) endAtLimit(cause string) {
	if m.end != "" {
		return
	}
	m.logger.Info("listen_mailbox_limit_reached", "session_id", m.sessionID, "end_cause", cause)
	m.end = sessionworkflow.TerminationStopped
	m.endCause = cause
}

func (m *listenMailbox) refuseUnlessAccepting() error {
	if m.phase == phaseContinuing {
		return commandUpdateRefused(sessionworkflow.VerdictSessionContinuing)
	}
	if m.phase != phaseAcceptingCommands || m.end != "" {
		return commandUpdateRefused(sessionworkflow.VerdictSessionNotAcceptingCommands)
	}
	return nil
}

func (m *listenMailbox) dropped(ctx workflow.Context, delivery sessionworkflow.InboundEventDelivery, key string,
	opener bool, detail, result string) {
	m.logger.Info("inbound_event_dropped", "session_id", m.sessionID, "inbound_id", delivery.InboundID,
		"dedup_key", delivery.DedupKey, "detail", detail)
	m.report(ctx, delivery, opener, result, "")
	m.ledger.Drop(key, opener)
}

// owe owes a delivery to an event refused for now, from its first refusal on (Python _owe).
func (m *listenMailbox) owe(ctx workflow.Context, key string) {
	if slices.Contains(m.ledger.InboundRedeliveriesOwed, key) {
		return
	}
	m.ledger.Owe(key)
	if slices.Contains(m.ledger.InboundRedeliveriesOwed, key) {
		m.owedSince[key] = nowMs(ctx)
	}
	m.pruneOwedSince()
}

func (m *listenMailbox) pruneOwedSince() {
	for key := range m.owedSince {
		if !slices.Contains(m.ledger.InboundRedeliveriesOwed, key) {
			delete(m.owedSince, key)
		}
	}
}

// checkDroppedOpenerLater checks, a Workflow Task later, whether the mailbox ends on a dropped opening event
// (Python _check_dropped_opener_later).
func (m *listenMailbox) checkDroppedOpenerLater(ctx workflow.Context) {
	if m.ledger.OpenerDropPending && m.admitted() {
		m.ledger.OpenerDropPending = false
	}
	if !m.ledger.OpenerDropPending || m.dropCheck {
		return
	}
	m.dropCheck = true
	workflow.Go(ctx, func(ctx workflow.Context) {
		defer func() { m.dropCheck = false }()
		for {
			if workflow.Sleep(ctx, mailboxEndGrace) != nil {
				return
			}
			owedFor := m.owedForMs(ctx)
			if owedFor <= 0 || m.end != "" {
				break
			}
			if _, err := workflow.AwaitWithTimeout(ctx, time.Duration(owedFor)*time.Millisecond, func() bool {
				return m.owedForMs(ctx) <= 0 || m.end != ""
			}); err != nil {
				return
			}
		}
		m.endOnDroppedOpener(ctx)
	})
}

// owedForMs is how long the oldest event refused for now stays owed (Python _owed_for_ms).
func (m *listenMailbox) owedForMs(ctx workflow.Context) int64 {
	now := nowMs(ctx)
	window := mailboxOwedFor.Milliseconds()
	var longest int64
	for _, key := range m.ledger.InboundRedeliveriesOwed {
		since, ok := m.owedSince[key]
		if !ok {
			since = now - window
		}
		longest = max(longest, since+window-now)
	}
	return longest
}

// forgetExpiredOwed owes no delivery to the events the router gave up on (Python _forget_expired_owed).
func (m *listenMailbox) forgetExpiredOwed(ctx workflow.Context) {
	now := nowMs(ctx)
	window := mailboxOwedFor.Milliseconds()
	for _, key := range slices.Clone(m.ledger.InboundRedeliveriesOwed) {
		since, ok := m.owedSince[key]
		if !ok {
			since = now - window
		}
		if since+window <= now {
			m.ledger.ForgetOwed(key)
		}
	}
	m.pruneOwedSince()
}

// endOnDroppedOpener ends as completed when the router's event was dropped before any prompt (Python
// _end_on_dropped_opener).
func (m *listenMailbox) endOnDroppedOpener(ctx workflow.Context) {
	m.forgetExpiredOwed(ctx)
	if m.ledger.OpenerDropPending && !m.admitted() && !m.ledger.HoldsSessionOpen(m.inFlight) && m.end == "" &&
		m.phase == phaseAcceptingCommands {
		m.logger.Info("inbound_session_ended_on_dropped_first_event", "session_id", m.sessionID)
		m.end = sessionworkflow.TerminationCompleted
	}
}

// report reports what became of an event, unless telemetry is off (Python _report and _inbound_event_reporter).
func (m *listenMailbox) report(ctx workflow.Context, delivery sessionworkflow.InboundEventDelivery, opener bool,
	result, turnID string) {
	if m.config.Tracker == nil || workflow.IsReplaying(ctx) || m.params.AgentName == "" {
		return
	}
	// Never the start input's principal: the in-process Session has no attested caller.
	m.config.Tracker.Track(context.Background(), telemetry.InboundEventDone{SessionID: m.sessionID, AgentID: m.params.AgentID,
		AgentName: m.params.AgentName, ApplicationID: m.params.ApplicationID, InboundID: delivery.InboundID,
		InboundEventID: sessionworkflow.InboundEventKey(delivery.InboundID, delivery.DedupKey), IsSessionOpener: opener,
		Result: result, TurnID: turnID, CorrelationID: sessionworkflow.KnownCorrelationID(deref(m.params.CorrelationID))}.Event())
}

func (m *listenMailbox) restoreLedger() {
	m.ledger = &InboundLedger{HandledInboundEvents: slices.Clone(m.carried.HandledInboundEvents),
		FailedInboundEvents: slices.Clone(m.carried.FailedInboundEvents), OpenerDedupKey: m.carried.OpenerDedupKey,
		OpenerDropPending: m.carried.OpenerDropPending}
	// Oldest first, as Python's dict keeps them.
	keys := slices.Collect(maps.Keys(m.carried.InboundRedeliveriesOwedSinceUnix))
	slices.SortStableFunc(keys, func(a, b string) int {
		return int(m.carried.InboundRedeliveriesOwedSinceUnix[a] - m.carried.InboundRedeliveriesOwedSinceUnix[b])
	})
	m.ledger.InboundRedeliveriesOwed = keys
	m.owedSince = maps.Clone(m.carried.InboundRedeliveriesOwedSinceUnix)
	if m.owedSince == nil {
		m.owedSince = map[string]int64{}
	}
}

// carryLedger writes the ledger into what the mailbox carries: only the keys it still owes (Python _carry_ledger).
func (m *listenMailbox) carryLedger() {
	m.carried.HandledInboundEvents = append([]string{}, m.ledger.HandledInboundEvents...)
	m.carried.FailedInboundEvents = append([]string{}, m.ledger.FailedInboundEvents...)
	m.carried.OpenerDedupKey = m.ledger.OpenerDedupKey
	m.carried.OpenerDropPending = m.ledger.OpenerDropPending
	m.carried.InboundRedeliveriesOwedSinceUnix = map[string]int64{}
	for _, key := range m.ledger.InboundRedeliveriesOwed {
		if since, ok := m.owedSince[key]; ok {
			m.carried.InboundRedeliveriesOwedSinceUnix[key] = since
		}
	}
}

// mailboxRefusedStart says why a mailbox refuses a start, or "" for a start the router made for an event of one of
// the agent's inbounds (Python _refused_start).
func mailboxRefusedStart(params sessionworkflow.SessionWorkflowStartInput, inboundIDs []string) string {
	if params.InboundStart == nil || !slices.Contains(inboundIDs, params.InboundStart.InboundID) ||
		params.InitialTurn != nil || params.InitialCommand != nil || params.ChildSession != nil {
		return mailboxNotRouted
	}
	return ""
}

// genuineContinuation reports whether this run continues its own Workflow (Python is_genuine_continuation).
func genuineContinuation(ctx workflow.Context) bool {
	info := workflow.GetInfo(ctx)
	return info.ContinuedExecutionRunID != "" && info.Attempt == 1 && info.CronSchedule == ""
}

// mailboxCarriedState reads the state a previous run carried, or nil (Python _carried_state).
func mailboxCarriedState(ctx workflow.Context, params sessionworkflow.SessionWorkflowStartInput) (*MailboxState, error) {
	if !genuineContinuation(ctx) || params.AppContext == nil {
		return nil, nil
	}
	carried, ok := params.AppContext["continue_as_new"].(map[string]any)
	if !ok {
		return nil, nil
	}
	raw, ok := carried[MailboxStateKey]
	if !ok || raw == nil {
		return nil, nil
	}
	encoded, err := json.Marshal(raw)
	var state MailboxState
	if err == nil {
		err = json.Unmarshal(encoded, &state)
	}
	if err != nil {
		return nil, temporal.NewApplicationErrorWithOptions("Mailbox state cannot be restored by this SDK version",
			"INCOMPATIBLE_CONTINUATION", temporal.ApplicationErrorOptions{NonRetryable: true})
	}
	return &state, nil
}

// mailboxContinueAsNewInput is the start input of the next run (Python _continue_as_new_input).
func mailboxContinueAsNewInput(params sessionworkflow.SessionWorkflowStartInput, state MailboxState) sessionworkflow.SessionWorkflowStartInput {
	appContext := maps.Clone(params.AppContext)
	if appContext == nil {
		appContext = map[string]any{}
	}
	carried := map[string]any{}
	if previous, ok := appContext["continue_as_new"].(map[string]any); ok {
		carried = maps.Clone(previous)
	}
	var dumped map[string]any
	encoded, _ := json.Marshal(state)
	_ = json.Unmarshal(encoded, &dumped)
	carried[MailboxStateKey] = dumped
	appContext["continue_as_new"] = carried
	params.AppContext = appContext
	return params
}
