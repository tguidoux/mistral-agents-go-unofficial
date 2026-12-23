package worker

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/tguidoux/mistralai-agents-go/internal/harness"
	"github.com/tguidoux/mistralai-agents-go/internal/sessionworkflow"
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
)

// sessionWorkflow is the Session Workflow (Python _UnifiedHarnessControlPlaneWorkflow): it serves one Session from
// its start input to its end, answering commands through Updates and the submit_command signal, driving its Turns
// through activities, enforcing its limits and continuing as new when its history grows.
func sessionWorkflow(ctx workflow.Context, params sessionworkflow.SessionWorkflowStartInput) (sessionworkflow.SessionWorkflowOutput, error) {
	state := newSessionState(params)
	serve := &sessionServe{state: state, params: params}
	return serve.run(ctx)
}

// sessionState is the Workflow's deterministic state (Python _UnifiedHarnessControlPlaneWorkflow's fields).
type sessionState struct {
	phase             string
	acceptedUpdates   int
	singleTurn        bool
	child             bool
	stopRequested     bool
	endCause          *string
	stoppedAtOwnLimit bool
	// binding is the open Session; nil before it opens and after it closes.
	binding *sessionBinding
	// receipts name each message after its command id, so a retry gets the same answer (Python MessageReceiptLedger).
	receipts           map[string]*messageReceipt
	processedCallbacks []string
	callbacks          *CallbackStore
	// inbounds are the Session's own inbounds, by id, in inboundOrder.
	inbounds        map[string]sessionworkflow.StoredSessionInbound
	inboundOrder    []string
	originInboundID string
	originReleased  bool
	// handledInboundEvents and failedInboundEvents deduplicate the inbound events the Session took.
	handledInboundEvents map[string]bool
	failedInboundEvents  map[string]bool
	// outbounds are the Session's own outbounds, by id, in outboundOrder.
	outbounds           map[string]sessionworkflow.ClassOutbound
	outboundOrder       []string
	declaredOutboundIDs []string
	// turnSeen says a Turn ran in this or an earlier run.
	turnSeen bool
	// carried is the state a Continue-As-New handed this run, or nil.
	carried *continuationState
}

// messageReceipt is what the Workflow decided for one message command id (Python MessageReceiptRecord).
type messageReceipt struct {
	TurnID           string
	Steered          bool
	MessageEntryID   string
	Refused          bool
	Rejected         bool
	RejectionCode    string
	RejectionMessage string
	Committed        bool
	ContextDelivered bool
}

// continuationState is the state a Continue-As-New hands the next run (Python WorkflowContinuationState).
type continuationState struct {
	DriverState          json.RawMessage
	Receipts             map[string]*messageReceipt
	ProcessedCallbacks   []string
	Inbounds             map[string]sessionworkflow.StoredSessionInbound
	InboundOrder         []string
	OriginInboundID      string
	OriginReleased       bool
	HandledInboundEvents []string
	FailedInboundEvents  []string
	Outbounds            map[string]sessionworkflow.ClassOutbound
	OutboundOrder        []string
	DeclaredOutboundIDs  []string
	TurnSeen             bool
	StopRequested        bool
	// Limits carry the Session's clocks, so a new run does not restart them.
	StartedAtUnixMs    int64
	IdleSinceUnixMs    *int64
	SandboxIdleHandled bool
	FreeSinceUnixMs    *int64
	EndCause           *string
}

// newSessionState reads the start input into the Workflow's state.
func newSessionState(params sessionworkflow.SessionWorkflowStartInput) *sessionState {
	state := &sessionState{phase: phaseStarting, receipts: map[string]*messageReceipt{},
		callbacks: NewCallbackStore(), inbounds: map[string]sessionworkflow.StoredSessionInbound{},
		handledInboundEvents: map[string]bool{}, failedInboundEvents: map[string]bool{},
		outbounds: map[string]sessionworkflow.ClassOutbound{}}
	if params.InboundStart != nil {
		state.originInboundID = params.InboundStart.InboundID
	}
	if params.Channels != nil {
		for _, inbound := range params.Channels.Inbounds {
			state.addInbound(inbound)
		}
		for _, form := range params.Channels.Outbounds {
			state.addOutboundForm(form)
		}
	}
	state.child = params.ChildSession != nil
	state.singleTurn = isSingleTurn(params)
	if len(params.ContinuationState) > 0 {
		var carried continuationState
		if encoded, err := json.Marshal(params.ContinuationState); err == nil {
			if err := json.Unmarshal(encoded, &carried); err == nil && carried.Receipts != nil {
				state.restore(&carried)
			}
		}
	}
	return state
}

// restore takes the state a Continue-As-New carried.
func (s *sessionState) restore(carried *continuationState) {
	s.carried = carried
	s.receipts = carried.Receipts
	s.processedCallbacks = carried.ProcessedCallbacks
	s.inbounds = carried.Inbounds
	s.inboundOrder = carried.InboundOrder
	s.originInboundID = carried.OriginInboundID
	s.originReleased = carried.OriginReleased
	s.outbounds = carried.Outbounds
	s.outboundOrder = carried.OutboundOrder
	s.declaredOutboundIDs = carried.DeclaredOutboundIDs
	s.turnSeen = carried.TurnSeen
	s.stopRequested = carried.StopRequested
	s.endCause = carried.EndCause
	for _, key := range carried.HandledInboundEvents {
		s.handledInboundEvents[key] = true
	}
	for _, key := range carried.FailedInboundEvents {
		s.failedInboundEvents[key] = true
	}
}

// isSingleTurn reports whether the Session runs one Turn only (Python _single_turn).
func isSingleTurn(params sessionworkflow.SessionWorkflowStartInput) bool {
	if params.InitialTurn != nil {
		return false
	}
	if command, ok := params.InitialCommand.(*sessionworkflow.SystemCommand); ok {
		return command.Action == "resume" && command.Reason != nil && *command.Reason == "single_turn"
	}
	return false
}

// addInbound adds one of the Session's own inbounds.
func (s *sessionState) addInbound(inbound sessionworkflow.ClassInbound) {
	id, _ := inbound.Fields["id"].(string)
	if id == "" {
		return
	}
	if _, ok := s.inbounds[id]; !ok {
		s.inboundOrder = append(s.inboundOrder, id)
	}
	s.inbounds[id] = sessionworkflow.StoredSessionInbound{Inbound: inbound,
		Entry: sessionworkflow.SessionInboundInput{ID: id, Match: "true", Session: sessionworkflow.SessionScopedRuleInput{Rule: "session"}}}
}

// addOutboundForm adds one outbound worker form.
func (s *sessionState) addOutboundForm(form map[string]any) {
	id, _ := form["id"].(string)
	if id == "" {
		if fields, ok := form["fields"].(map[string]any); ok {
			id, _ = fields["id"].(string)
		}
	}
	if id == "" {
		return
	}
	if _, ok := s.outbounds[id]; !ok {
		s.outboundOrder = append(s.outboundOrder, id)
	}
	s.outbounds[id] = sessionworkflow.ClassOutbound{Kind: "class", ClassPath: fmt.Sprint(form["class_path"]), Fields: form}
}

// inboundIDs lists the Session's inbounds: its origin first, unless it removed it, then its own in added order.
func (s *sessionState) inboundIDs() []string {
	var ids []string
	if s.originInboundID != "" && !s.originReleased {
		ids = append(ids, s.originInboundID)
	}
	for _, id := range s.inboundOrder {
		if id != s.originInboundID {
			ids = append(ids, id)
		}
	}
	return ids
}

// outboundListings lists the Session's outbounds in order.
func (s *sessionState) outboundListings() []sessionworkflow.SessionOutboundListing {
	var listings []sessionworkflow.SessionOutboundListing
	for _, id := range s.outboundOrder {
		if outbound, ok := s.outbounds[id]; ok {
			listings = append(listings, sessionworkflow.SessionOutboundListing{OutboundID: id, Outbound: outbound.Fields})
		}
	}
	return listings
}

// sessionBinding is the open Session the Workflow drives (Python WorkflowSessionBinding).
type sessionBinding struct {
	// driverSessionID is the id the TurnDriver knows the Session under.
	driverSessionID string
	// turnRunning is true while a Turn is being driven.
	turnRunning bool
	// activeTurn is the id of the Turn being driven.
	activeTurn string
	// startFuture is the start_turn activity's future; it resolves to the Turn's id as the driver ran it.
	startFuture workflow.Future
	// pollFuture is the outstanding poll_turn activity's future, or nil.
	pollFuture workflow.Future
	// pollAfter is the position of the last event the Workflow read for the running Turn.
	pollAfter int64
	// turnCommand is the message command that started the running Turn, or nil.
	turnCommand *sessionworkflow.MessageCommand
	// commands are the command activities handed to the running Turn and not yet awaited.
	commands []workflow.Future
	// turnEvents are the Session events of the running Turn, read so far.
	turnEvents []harness.Event
	// limits are the limits this run enforces, as the open activity reported them.
	limits sessionLimits
}

// sessionLimits are the limits one run enforces (Python SessionLimits).
type sessionLimits struct {
	LifetimeDeadlineUnixMs    int64
	LifetimeLimitMs           int64
	IdleLimitMs               int64
	GraceSeconds              float64
	SandboxReleaseAfterIdleMs int64
	MaxHistoryUpdates         int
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
}

// run serves the Session from its start input to its end.
func (serve *sessionServe) run(ctx workflow.Context) (sessionworkflow.SessionWorkflowOutput, error) {
	state, params := serve.state, serve.params
	logger := workflow.GetLogger(ctx)
	logger.Info("session workflow started", "session_id", params.SessionID)
	serve.registerHandlers(ctx)
	termination := sessionworkflow.TerminationCompleted
	var failure *sessionFailure
	if err := serve.open(ctx); err != nil {
		failure = classifyFailure(err)
	} else if err := serve.startInitialTurn(ctx); err != nil {
		failure = classifyFailure(err)
	} else {
		switch serve.serveLoop(ctx) {
		case serveContinuation:
			return sessionworkflow.SessionWorkflowOutput{}, serve.continueAsNew(ctx)
		case serveStopped, serveForcedEnd:
			termination = sessionworkflow.TerminationStopped
		case serveFailed:
			failure = classifyFailure(serve.turnErr)
		}
	}
	state.phase = phaseTerminal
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

// submitCallbackResultInput is the input of the submit_callback_result Update: a callback answer as the Session
// API sends it (Python harness_session.CallbackResult).
type submitCallbackResultInput struct {
	CallbackID string           `json:"callback_id"`
	Output     json.RawMessage  `json:"output,omitempty"`
	Error      *string          `json:"error,omitempty"`
	Content    []map[string]any `json:"content,omitempty"`
	IsError    bool             `json:"is_error,omitempty"`
	Meta       map[string]any   `json:"meta,omitempty"`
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
	err := workflow.ExecuteActivity(openCtx, activityOpenSession, openSessionInput{Params: params, State: carried,
		History: history, IdleSinceUnixMs: idleSinceOf(state.carried)}).Get(openCtx, &result)
	if err != nil {
		return err
	}
	state.binding = &sessionBinding{driverSessionID: result.SessionID, limits: result.Limits}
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
	serve.publish(ctx, sessionInitializedEntry(params))
	if params.InitialCommand == nil && params.InitialTurn == nil {
		serve.publish(ctx, waitingStatusEntry("waiting_for_input"))
	}
	return nil
}

func idleSinceOf(carried *continuationState) int64 {
	if carried != nil && carried.IdleSinceUnixMs != nil {
		return *carried.IdleSinceUnixMs
	}
	return 0
}

// publish publishes one history entry as a session event.
func (serve *sessionServe) publish(ctx workflow.Context, entry sessionworkflow.HistoryEntry) {
	if entry == nil {
		return
	}
	event := sessionworkflow.WorkflowSessionHistoryEntryEvent{Type: sessionworkflow.EventHistoryEntry, Entry: entry}
	encoded, err := json.Marshal(event)
	if err != nil {
		return
	}
	publishCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: time.Minute,
		RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 3}})
	_ = workflow.ExecuteActivity(publishCtx, activityPublishEvents, PublishEventsRequest{SessionID: serve.params.SessionID,
		TaskType: sessionworkflow.SessionEventTaskType, Events: []json.RawMessage{encoded}}).Get(publishCtx, nil)
}

// startInitialTurn starts the Session's first Turn from the start input.
func (serve *sessionServe) startInitialTurn(ctx workflow.Context) error {
	params, state := serve.params, serve.state
	if state.carried != nil && state.carried.StopRequested {
		state.stopRequested = true
		return nil
	}
	if params.InitialTurn != nil {
		message, context, err := readUserMessage(params.InitialTurn.Message, params.InitialTurn.ContextMessages)
		if err != nil {
			return err
		}
		entryID := params.InitialTurn.TurnID
		if params.InitialTurn.MessageEntryID != nil {
			entryID = *params.InitialTurn.MessageEntryID
		}
		return serve.driveTurn(ctx, RunTurnRequest{TurnID: params.InitialTurn.TurnID, Message: message, Context: context,
			IdempotencyKey: params.InitialTurn.TurnID, MessageEntryID: entryID, Source: sessionworkflow.AgentsSDKCommandSource},
			nil)
	}
	switch command := params.InitialCommand.(type) {
	case *sessionworkflow.MessageCommand:
		return serve.deliverMessage(ctx, command, deref(command.CommandID), deref(command.ExpectedTurnID))
	case *sessionworkflow.SystemCommand:
		if command.Action == "stop" {
			state.stopRequested = true
			if command.Cause != nil {
				state.endCause = command.Cause
			}
		}
	}
	return nil
}

// deliverMessage delivers one message command: it starts a Turn or steers the running one.
func (serve *sessionServe) deliverMessage(ctx workflow.Context, command *sessionworkflow.MessageCommand, commandID,
	expectedTurnID string) error {
	state := serve.state
	if state.binding == nil {
		return errSessionNotAccepting
	}
	message, context, err := readUserMessage(messageBlocks(command), nil)
	if err != nil {
		return err
	}
	if expectedTurnID != "" {
		return serve.steer(ctx, command, commandID, expectedTurnID, message, context)
	}
	if state.binding.turnRunning {
		// A start while a Turn runs joins it, as the local runtime's send_message does.
		return serve.steer(ctx, command, commandID, state.binding.activeTurn, message, context)
	}
	if state.stopRequested {
		return errSessionNotAccepting
	}
	return serve.driveTurn(ctx, RunTurnRequest{Message: message, Context: context, IdempotencyKey: commandID,
		Source: command.Source, OutputType: outputTypeOf(command.OutputType)}, command)
}

// deliverMessageWithContext delivers a message command with context messages the handler sent beside its prompt.
func (serve *sessionServe) deliverMessageWithContext(ctx workflow.Context, command *sessionworkflow.MessageCommand, commandID string,
	context []harness.Content) error {
	state := serve.state
	if state.binding == nil {
		return errSessionNotAccepting
	}
	message, _, err := readUserMessage(messageBlocks(command), nil)
	if err != nil {
		return err
	}
	if state.binding.turnRunning {
		return serve.steer(ctx, command, commandID, state.binding.activeTurn, message, context)
	}
	if state.stopRequested {
		return errSessionNotAccepting
	}
	return serve.driveTurn(ctx, RunTurnRequest{Message: message, Context: context, IdempotencyKey: commandID,
		Source: command.Source}, command)
}

// outputTypeOf reads a command's output type, or nil.
func outputTypeOf(raw map[string]any) *harness.OutputType {
	if raw == nil {
		return nil
	}
	encoded, _ := json.Marshal(raw)
	var output harness.OutputType
	if err := json.Unmarshal(encoded, &output); err != nil {
		return nil
	}
	return &output
}

// errSessionNotAccepting is the refusal of a Session that takes no new Turn.
var errSessionNotAccepting = fmt.Errorf("%w: session_not_accepting_commands", ErrWorker)

// messageBlocks maps a command's parts onto untyped blocks.
func messageBlocks(command *sessionworkflow.MessageCommand) []map[string]any {
	var blocks []map[string]any
	for _, part := range command.Message.Parts {
		encoded, _ := sessionworkflow.MarshalMessagePart(part)
		var block map[string]any
		_ = json.Unmarshal(encoded, &block)
		blocks = append(blocks, block)
	}
	return blocks
}

// staleTurnError is the refusal of a command naming a Turn that is not the active one.
type staleTurnError struct{ ActiveTurnID string }

func (e *staleTurnError) Error() string { return sessionworkflow.VerdictStaleTurn }

// steer hands a message to the running Turn through an activity, then publishes its row.
func (serve *sessionServe) steer(ctx workflow.Context, command *sessionworkflow.MessageCommand, commandID, turnID string,
	message harness.Content, context []harness.Content) error {
	state := serve.state
	if !state.binding.turnRunning || state.binding.activeTurn != turnID {
		return &staleTurnError{ActiveTurnID: state.binding.activeTurnID()}
	}
	steerCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: time.Minute,
		RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
	var ok bool
	err := workflow.ExecuteActivity(steerCtx, activityDeliverCommand, deliverCommandInput{SessionID: state.binding.driverSessionID,
		TurnID: turnID, Command: TurnCommand{Kind: "steer", Steer: message, SteerContext: context}}).Get(steerCtx, &ok)
	if err != nil {
		return err
	}
	if !ok {
		return &staleTurnError{ActiveTurnID: state.binding.activeTurnID()}
	}
	serve.publish(ctx, messageHistoryEntry(command, turnID))
	return nil
}

func (b *sessionBinding) activeTurnID() string {
	if b == nil {
		return ""
	}
	return b.activeTurn
}

// turnActive reports whether a Turn is being driven.
func (b *sessionBinding) turnActive() bool { return b != nil && b.turnRunning }

// driveTurn starts one Turn through an activity and returns at once: the serve loop polls the Turn until it
// ends and finalizes it (Python the Runtime's turn driver). A Turn already running is refused.
func (serve *sessionServe) driveTurn(ctx workflow.Context, request RunTurnRequest, command *sessionworkflow.MessageCommand) error {
	state := serve.state
	binding := state.binding
	if binding.turnRunning {
		return &turnActiveError{ActiveTurnID: binding.activeTurn}
	}
	if request.TurnID == "" {
		// The Workflow names the Turn after the command that started it, as Python does, so a steer or a stop can
		// name it while it runs. A command that names no id gets a deterministic one.
		request.TurnID = request.IdempotencyKey
		if request.TurnID == "" {
			request.TurnID = serve.newID(ctx)
		}
		if request.IdempotencyKey == "" {
			request.IdempotencyKey = request.TurnID
		}
	}
	request.SessionID = binding.driverSessionID
	turnCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{
		StartToCloseTimeout: 10 * time.Minute, RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
	binding.turnRunning = true
	binding.activeTurn = request.TurnID
	binding.startFuture = workflow.ExecuteActivity(turnCtx, activityStartTurn, request)
	binding.turnCommand = command
	binding.pollAfter = 0
	binding.turnEvents = nil
	serve.idleSince = 0
	return nil
}

// pollTurn schedules one reading of the running Turn, waiting up to a second of wall time for it to change.
func (serve *sessionServe) pollTurn(ctx workflow.Context) {
	binding := serve.state.binding
	if binding.pollFuture != nil || binding.startFuture != nil {
		return
	}
	pollCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: 2 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
	binding.pollFuture = workflow.ExecuteActivity(pollCtx, activityPollTurn, pollTurnInput{
		SessionID: binding.driverSessionID, TurnID: binding.activeTurn, After: binding.pollAfter, WaitMilliseconds: 1000})
}

// takeTurnStart reads the start_turn activity's answer: the Turn's id as the driver ran it.
func (serve *sessionServe) takeTurnStart(ctx workflow.Context) error {
	binding := serve.state.binding
	var turnID string
	err := binding.startFuture.Get(ctx, &turnID)
	binding.startFuture = nil
	if err != nil {
		binding.turnRunning = false
		binding.activeTurn = ""
		return err
	}
	binding.activeTurn = turnID
	return nil
}

// takeTurnPoll reads one poll's answer: its events are published, and an ended Turn is finalized.
func (serve *sessionServe) takeTurnPoll(ctx workflow.Context) error {
	state := serve.state
	binding := state.binding
	var poll TurnPoll
	err := binding.pollFuture.Get(ctx, &poll)
	binding.pollFuture = nil
	if err != nil {
		binding.turnRunning = false
		binding.activeTurn = ""
		return err
	}
	binding.pollAfter = poll.LastEventSeq
	binding.turnEvents = append(binding.turnEvents, poll.Events...)
	if !poll.Ended {
		return nil
	}
	return serve.finishTurn(ctx, TurnResult{TurnID: poll.TurnID, Termination: poll.Termination, FinalMessage: poll.FinalMessage,
		Events: binding.turnEvents}, nil)
}

// newID mints an id deterministically, so a replay draws the same one (Python workflow.uuid4()).
func (serve *sessionServe) newID(ctx workflow.Context) string {
	var id string
	_ = workflow.SideEffect(ctx, func(ctx workflow.Context) any {
		return sessionworkflow.SDKCommandID("turn", fmt.Sprint(workflow.Now(ctx).UnixNano(), len(serve.state.receipts)))
	}).Get(&id)
	return id
}

// turnActiveError is the refusal of a Start while a Turn runs.
type turnActiveError struct{ ActiveTurnID string }

func (e *turnActiveError) Error() string { return sessionworkflow.VerdictTurnActive }

// finishTurn finalizes a Turn whose activity ended: it records its answer, publishes its rows and fails a
// single-turn Session whose only Turn failed.
func (serve *sessionServe) finishTurn(ctx workflow.Context, result TurnResult, err error) error {
	state := serve.state
	binding := state.binding
	binding.turnRunning = false
	binding.activeTurn = ""
	binding.startFuture, binding.pollFuture = nil, nil
	binding.turnEvents = nil
	command := binding.turnCommand
	binding.turnCommand = nil
	if err != nil {
		return err
	}
	state.turnSeen = true
	serve.turnFinished = true
	serve.lastMessage = result.FinalMessage
	if command != nil {
		serve.publish(ctx, messageHistoryEntry(command, result.TurnID))
	}
	for _, event := range result.Events {
		serve.publishHarnessEvent(ctx, event)
	}
	if result.Termination != nil && result.Termination.Outcome == harness.OutcomeFailed && state.singleTurn {
		return &turnFailedError{Termination: result.Termination}
	}
	serve.publish(ctx, waitingStatusEntry(waitingReason(result.Termination)))
	return nil
}

// waitingReason is the reason an idle Session waits (Python _waiting_status_for_termination).
func waitingReason(termination *harness.Termination) string {
	if termination == nil {
		return "waiting_for_input"
	}
	switch termination.Outcome {
	case harness.OutcomeCancelled:
		return "turn_interrupted"
	case harness.OutcomeFailed:
		return "waiting_for_input"
	}
	if termination.StopReason != nil && *termination.StopReason != "" {
		return *termination.StopReason
	}
	return "waiting_for_input"
}

// turnFailedError fails a single-turn Session whose only Turn failed.
type turnFailedError struct{ Termination *harness.Termination }

func (e *turnFailedError) Error() string { return "The turn failed." }

// publishHarnessEvent projects one Harness event onto the Task Protocol and publishes it.
func (serve *sessionServe) publishHarnessEvent(ctx workflow.Context, event harness.Event) {
	switch event.Type {
	case harness.EventEntryAdded, harness.EventEntryCompleted:
		if entry, ok := event.Fields["entry"].(harness.Entry); ok {
			serve.publish(ctx, harnessEntryToHistory(entry))
		}
	case harness.EventSessionUpdated:
		if status, _ := event.Fields["status"].(string); status == "running" {
			serve.publish(ctx, runningStatusEntry())
		}
	}
}

// submitCommand handles the submit_command signal (Python _submit / _handle_command).
func (serve *sessionServe) submitCommand(ctx workflow.Context, command sessionworkflow.SessionWorkflowCommand) {
	state := serve.state
	if state.phase == phaseTerminal || state.binding == nil {
		return
	}
	switch typed := command.(type) {
	case *sessionworkflow.SystemCommand:
		switch typed.Action {
		case "stop":
			state.stopRequested = true
			if typed.Cause != nil {
				state.endCause = typed.Cause
			}
			serve.interruptTurn(ctx, targetTurn(state, typed.ExpectedTurnID))
		case "interrupt":
			serve.interruptTurn(ctx, targetTurn(state, typed.ExpectedTurnID))
		}
	case *sessionworkflow.MessageCommand:
		commandID := deref(typed.CommandID)
		if commandID == "" {
			commandID = sessionworkflow.SDKCommandID("message", fmt.Sprint(workflow.Now(ctx).UnixNano()))
		}
		_ = serve.deliverMessage(ctx, typed, commandID, deref(typed.ExpectedTurnID))
	case *sessionworkflow.CallbackResultCommand:
		serve.submitCallback(ctx, typed)
	}
}

// takeSignal reads one submit_command signal and handles its command. The signal's payload is read as raw JSON
// and decoded by its discriminator, since the command is a sealed interface.
func (serve *sessionServe) takeSignal(ctx workflow.Context, c workflow.ReceiveChannel) {
	var raw json.RawMessage
	if !c.Receive(ctx, &raw) {
		return
	}
	command, err := sessionworkflow.DecodeSessionWorkflowCommand(raw)
	if err != nil {
		workflow.GetLogger(ctx).Warn("Ignored a command the worker cannot read", "error", err.Error())
		return
	}
	serve.submitCommand(ctx, command)
}

// targetTurn is the Turn a stop or interrupt ends: the one it names, else the active one.
func targetTurn(state *sessionState, expected *string) string {
	if expected != nil {
		return *expected
	}
	return state.binding.activeTurnID()
}

// interruptTurn interrupts the running Turn through an activity.
func (serve *sessionServe) interruptTurn(ctx workflow.Context, turnID string) {
	state := serve.state
	if !state.binding.turnRunning || turnID == "" || state.binding.activeTurn != turnID {
		return
	}
	interruptCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: time.Minute,
		RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
	// Not awaited: the command reaches the running Turn, whose end the serve loop awaits.
	state.binding.commands = append(state.binding.commands,
		workflow.ExecuteActivity(interruptCtx, activityDeliverCommand, deliverCommandInput{SessionID: state.binding.driverSessionID,
			TurnID: turnID, Command: TurnCommand{Kind: "interrupt"}}))
}

// submitCallback answers one callback from a signal command.
func (serve *sessionServe) submitCallback(ctx workflow.Context, command *sessionworkflow.CallbackResultCommand) {
	state := serve.state
	if state.binding == nil {
		return
	}
	answer := callbackAnswerFromCommand(command)
	if _, rejection := state.callbacks.Submit(command.CallbackID, answer); rejection != nil {
		workflow.GetLogger(ctx).Warn("Refused a callback result; the callback stays open", "callback_id",
			command.CallbackID, "reason", rejection.Reason)
		return
	}
	state.processedCallbacks = append(state.processedCallbacks, command.CallbackID)
	serve.answerCallback(ctx, command.CallbackID, answer)
}

// answerCallback hands an answer to the running Turn through an activity.
func (serve *sessionServe) answerCallback(ctx workflow.Context, callbackID string, answer harness.CallbackAnswer) {
	state := serve.state
	answerCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: time.Minute,
		RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
	// Not awaited: the answer reaches the running Turn, whose end the serve loop awaits.
	state.binding.commands = append(state.binding.commands,
		workflow.ExecuteActivity(answerCtx, activityDeliverCommand, deliverCommandInput{SessionID: state.binding.driverSessionID,
			Command: TurnCommand{Kind: "answer", CallbackID: callbackID, Answer: answer}}))
}

// takeMessage decides one message Update (Python _take_message / _decide_message).
func (serve *sessionServe) takeMessage(ctx workflow.Context, in sessionworkflow.MessageUpdateInput) (sessionworkflow.SessionMessageVerdict, error) {
	state := serve.state
	if err := validateUpdate(in); err != nil {
		return refuseMessage(sessionworkflow.VerdictMessageRejected, "", err.Error()), nil
	}
	commandID := in.CommandIDFor(serve.params.SessionID)
	// A retry replays by id alone, whatever its content (ADR 0049).
	if receipt, ok := state.receipts[commandID]; ok {
		return receipt.verdict(in), nil
	}
	if state.binding == nil || state.phase == phaseStarting {
		return refuseMessage(sessionworkflow.VerdictSessionNotAcceptingCommands, "", ""), nil
	}
	if state.phase == phaseContinuing {
		return refuseMessage(sessionworkflow.VerdictSessionContinuing, "", ""), nil
	}
	if state.singleTurn && !in.ContextOnly() {
		return refuseMessage(sessionworkflow.VerdictSessionNotAcceptingCommands, "", ""), nil
	}
	if state.stopRequested && !in.ContextOnly() {
		return refuseMessage(sessionworkflow.VerdictSessionNotAcceptingCommands, "", ""), nil
	}
	if steer, isSteer := in.(*sessionworkflow.SteerTurnInput); isSteer {
		if !state.binding.turnRunning || state.binding.activeTurn != steer.ExpectedTurnID {
			return refuseMessage(sessionworkflow.VerdictStaleTurn, state.binding.activeTurnID(), ""), nil
		}
	}
	if _, isStart := in.(*sessionworkflow.StartTurnInput); isStart && state.binding.turnRunning {
		return refuseMessage(sessionworkflow.VerdictTurnActive, state.binding.activeTurnID(), ""), nil
	}
	message, context, err := readUserMessage(in.MessageBlocks(), in.ContextMessageBlocks())
	if err != nil {
		state.receipts[commandID] = &messageReceipt{Rejected: true}
		return refuseMessage(sessionworkflow.VerdictMessageRejected, "", ""), nil
	}
	entryID := in.EntryID()
	if entryID == "" {
		entryID = commandID
	}
	var deliverErr error
	if steer, ok := in.(*sessionworkflow.SteerTurnInput); ok {
		command := &sessionworkflow.MessageCommand{Type: "message", Source: steer.Source, CommandID: &steer.CommandID,
			Message: sessionworkflow.MessageInput{Role: "user", Parts: partsOf(message)}}
		deliverErr = serve.steer(ctx, command, commandID, steer.ExpectedTurnID, message, context)
	} else {
		command := &sessionworkflow.MessageCommand{Type: "message", Source: in.SourceName(), CommandID: &commandID,
			Message: sessionworkflow.MessageInput{Role: "user", Parts: partsOf(message)}}
		request := RunTurnRequest{Message: message, Context: context, IdempotencyKey: commandID, MessageEntryID: entryID,
			Source: in.SourceName(), OutputType: outputTypeOf(in.TurnOutputType())}
		if start, ok := in.(*sessionworkflow.StartTurnInput); ok {
			request.TurnID = start.CommandID
		}
		deliverErr = serve.driveTurn(ctx, request, command)
	}
	if deliverErr != nil {
		var stale *staleTurnError
		if errors.As(deliverErr, &stale) {
			return refuseMessage(sessionworkflow.VerdictStaleTurn, stale.ActiveTurnID, ""), nil
		}
		return refuseMessage(sessionworkflow.VerdictMessageRejected, "", deliverErr.Error()), nil
	}
	turnID := commandID
	steered := false
	if steer, ok := in.(*sessionworkflow.SteerTurnInput); ok {
		turnID, steered = steer.ExpectedTurnID, true
	}
	receipt := &messageReceipt{TurnID: turnID, Steered: steered, MessageEntryID: entryID}
	if in.ContextOnly() {
		receipt.ContextDelivered = true
		receipt.MessageEntryID = ""
	}
	state.receipts[commandID] = receipt
	return receipt.verdict(in), nil
}

// validateUpdate checks an Update's shape.
func validateUpdate(in sessionworkflow.MessageUpdateInput) error {
	switch typed := in.(type) {
	case *sessionworkflow.SendMessageInput:
		return typed.Validate()
	case *sessionworkflow.StartTurnInput:
		return typed.Validate()
	case *sessionworkflow.SteerTurnInput:
		return typed.Validate()
	}
	return fmt.Errorf("unknown message update %T", in)
}

// partsOf maps harness content onto message parts.
func partsOf(content harness.Content) []sessionworkflow.MessagePart {
	var parts []sessionworkflow.MessagePart
	for _, block := range content {
		view := harness.ViewOf(block)
		switch {
		case view.Text != nil:
			parts = append(parts, &sessionworkflow.MessagePartText{Text: *view.Text})
		case view.Type == "image":
			parts = append(parts, &sessionworkflow.MessagePartImage{ImageURL: view.URI})
		default:
			parts = append(parts, &sessionworkflow.MessagePartResourceLink{URI: view.URI, Name: ptr(view.Name)})
		}
	}
	return parts
}

// verdict is the verdict of a receipt's message (Python _accept_message / _refuse_message).
func (r *messageReceipt) verdict(in sessionworkflow.MessageUpdateInput) sessionworkflow.SessionMessageVerdict {
	switch {
	case r.Refused:
		return refuseMessage(sessionworkflow.VerdictSessionNotAcceptingCommands, "", "")
	case r.Rejected:
		return refuseMessage(sessionworkflow.VerdictMessageRejected, "", r.RejectionMessage)
	case r.ContextDelivered:
		if in.ContextOnly() {
			return sessionworkflow.SessionMessageVerdict{Accepted: true}
		}
		return refuseMessage(sessionworkflow.VerdictMessageRejected, "", "")
	}
	verdict := sessionworkflow.SessionMessageVerdict{Accepted: true, TurnID: &r.TurnID, Steered: &r.Steered}
	if !in.ContextOnly() {
		verdict.MessageEntryID = &r.MessageEntryID
	}
	return verdict
}

// refuseMessage is a refused message verdict.
func refuseMessage(reason, activeTurnID, message string) sessionworkflow.SessionMessageVerdict {
	verdict := sessionworkflow.SessionMessageVerdict{Reason: &reason}
	if activeTurnID != "" {
		verdict.ActiveTurnID = &activeTurnID
	}
	if message != "" {
		verdict.Message = &message
	}
	return verdict
}

// submitCallbackResult answers one callback named by its public id (Python submit_callback_result).
func (serve *sessionServe) submitCallbackResult(ctx workflow.Context, in submitCallbackResultInput) (sessionworkflow.SessionCommandVerdict, error) {
	state := serve.state
	for _, id := range state.processedCallbacks {
		if id == in.CallbackID {
			return acceptedVerdict(sessionworkflow.VerdictAlreadyObserved), nil
		}
	}
	if state.binding == nil || state.phase == phaseTerminal {
		return refusedVerdict(sessionworkflow.VerdictSessionNotAcceptingCommands, ""), nil
	}
	answer := harness.CallbackAnswer{}
	if in.Error != nil {
		answer.Result = &harness.ToolOutcome{IsError: true, Content: harness.TextContent(*in.Error),
			Error: &harness.ProtocolError{Code: "callback_failed", Message: *in.Error}}
	} else if len(in.Content) > 0 {
		var content harness.Content
		for _, block := range in.Content {
			encoded, _ := json.Marshal(block)
			content = append(content, encoded)
		}
		answer.Result = &harness.ToolOutcome{Content: content, IsError: in.IsError}
	} else {
		value := in.Output
		if len(value) == 0 {
			value = []byte("{}")
		}
		answer.Result = &harness.ToolOutcome{Content: harness.Content{value}, IsError: in.IsError}
	}
	submission, rejection := state.callbacks.Submit(in.CallbackID, answer)
	switch submission {
	case CallbackAccepted:
		state.processedCallbacks = append(state.processedCallbacks, in.CallbackID)
		serve.answerCallback(ctx, in.CallbackID, answer)
		return acceptedVerdict(""), nil
	case CallbackSettled:
		return refusedVerdict(sessionworkflow.VerdictCallbackSettled, ""), nil
	case CallbackUnknown:
		return refusedVerdict(sessionworkflow.VerdictCallbackUnknown, ""), nil
	}
	return refusedVerdict(sessionworkflow.VerdictCallbackRejected, rejection.Reason), nil
}

func acceptedVerdict(reason string) sessionworkflow.SessionCommandVerdict {
	verdict := sessionworkflow.SessionCommandVerdict{Accepted: true}
	if reason != "" {
		verdict.Reason = &reason
	}
	return verdict
}

func refusedVerdict(reason, message string) sessionworkflow.SessionCommandVerdict {
	verdict := sessionworkflow.SessionCommandVerdict{Reason: &reason}
	if message != "" {
		verdict.Message = &message
	}
	return verdict
}

// takeInstructions applies an instructions change (Python _take_instructions / admit_instructions).
func (serve *sessionServe) takeInstructions(ctx workflow.Context, in sessionworkflow.InstructionsUpdateInput) (sessionworkflow.SessionCommandVerdict, error) {
	state := serve.state
	if state.binding == nil || state.phase == phaseTerminal {
		return refusedVerdict(sessionworkflow.VerdictSessionNotAcceptingCommands, ""), nil
	}
	if state.child {
		return refusedVerdict(sessionworkflow.VerdictChildSessionCommandRefused, ""), nil
	}
	if state.phase == phaseContinuing {
		return refusedVerdict(sessionworkflow.VerdictSessionContinuing, ""), nil
	}
	var key, content, idempotencyKey string
	upsert := false
	switch change := in.(type) {
	case *sessionworkflow.UpsertInstructionsInput:
		key, idempotencyKey, upsert = change.Key, change.IdempotencyKey, true
		content = string(change.Content)
		if len(change.Content) > 0 && change.Content[0] == '"' {
			_ = json.Unmarshal(change.Content, &content)
		}
	case *sessionworkflow.DeleteInstructionsInput:
		key, idempotencyKey = change.Key, change.IdempotencyKey
	}
	commandID := sessionworkflow.InstructionsCommandID(serve.params.SessionID, idempotencyKey)
	if _, ok := state.receipts[commandID]; ok {
		return acceptedVerdict(sessionworkflow.VerdictAlreadyObserved), nil
	}
	changeCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: time.Minute,
		RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 1}})
	var applied bool
	err := workflow.ExecuteActivity(changeCtx, activityDeliverCommand, deliverCommandInput{SessionID: state.binding.driverSessionID,
		Command: TurnCommand{Kind: "instructions", Upsert: upsert, Key: key, Content: content, IdempotencyKey: idempotencyKey}}).
		Get(changeCtx, &applied)
	if err != nil {
		return refusedVerdict(sessionworkflow.VerdictInstructionsRejected, err.Error()), nil
	}
	if !applied {
		return refusedVerdict(sessionworkflow.VerdictInstructionsRejected, "The instructions change was refused"), nil
	}
	state.receipts[commandID] = &messageReceipt{}
	return acceptedVerdict(""), nil
}

// addSessionInbound adds one inbound to the Session's own (Python add_session_inbound).
func (serve *sessionServe) addSessionInbound(ctx workflow.Context, in sessionworkflow.ClassInbound) (sessionworkflow.AddSessionInboundResult, error) {
	state := serve.state
	if state.phase == phaseContinuing {
		return sessionworkflow.AddSessionInboundResult{}, temporal.NewApplicationErrorWithOptions(
			sessionworkflow.VerdictSessionContinuing, sessionworkflow.CommandUpdateRefusedErrorType, temporal.ApplicationErrorOptions{NonRetryable: true})
	}
	if refusal := state.inboundsRefusal(); refusal != nil {
		return sessionworkflow.AddSessionInboundResult{Refusal: refusal}, nil
	}
	id, _ := in.Fields["id"].(string)
	if id == "" {
		return sessionworkflow.AddSessionInboundResult{Refusal: &sessionworkflow.ChannelRefusal{
			Code: sessionworkflow.RefusalUnknownClass, Message: "The inbound names no id"}}, nil
	}
	if id == state.originInboundID {
		return sessionworkflow.AddSessionInboundResult{Refusal: &sessionworkflow.ChannelRefusal{
			Code: sessionworkflow.RefusalDeclaredID, Message: "The inbound id is the agent's declared one"}}, nil
	}
	state.addInbound(in)
	serve.putInbounds(ctx)
	return sessionworkflow.AddSessionInboundResult{InboundID: &id}, nil
}

// removeSessionInbound removes one of the Session's own inbounds, or its origin (Python remove_session_inbound).
func (serve *sessionServe) removeSessionInbound(ctx workflow.Context, in sessionworkflow.RemoveSessionInboundInput) (sessionworkflow.RemoveSessionInboundResult, error) {
	state := serve.state
	if state.phase == phaseContinuing {
		return sessionworkflow.RemoveSessionInboundResult{}, temporal.NewApplicationErrorWithOptions(
			sessionworkflow.VerdictSessionContinuing, sessionworkflow.CommandUpdateRefusedErrorType, temporal.ApplicationErrorOptions{NonRetryable: true})
	}
	if refusal := state.inboundsRefusal(); refusal != nil {
		return sessionworkflow.RemoveSessionInboundResult{Refusal: refusal}, nil
	}
	if in.InboundID == state.originInboundID {
		state.originReleased = true
		serve.putInbounds(ctx)
		removed := true
		return sessionworkflow.RemoveSessionInboundResult{Removed: &removed}, nil
	}
	_, ok := state.inbounds[in.InboundID]
	if ok {
		delete(state.inbounds, in.InboundID)
		state.inboundOrder = removeString(state.inboundOrder, in.InboundID)
		serve.putInbounds(ctx)
	}
	return sessionworkflow.RemoveSessionInboundResult{Removed: &ok}, nil
}

// inboundsRefusal says why this Session refuses inbounds of its own, or nil when it takes them.
func (s *sessionState) inboundsRefusal() *sessionworkflow.ChannelRefusal {
	if s.child {
		return &sessionworkflow.ChannelRefusal{Code: sessionworkflow.RefusalChildSession, Message: "A subagent's Session holds no inbound"}
	}
	return nil
}

// callControlPlane calls one control-plane procedure on the Workflow's behalf.
func (serve *sessionServe) callControlPlane(ctx workflow.Context, procedure string, request any) {
	encoded, err := json.Marshal(request)
	if err != nil {
		return
	}
	putCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: time.Minute,
		RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 3}})
	_ = workflow.ExecuteActivity(putCtx, activityControlPlane, controlPlaneInput{Procedure: procedure,
		Request: encoded}).Get(putCtx, nil)
}

// putInbounds sends the Session's whole set of inbounds to the controller.
func (serve *sessionServe) putInbounds(ctx workflow.Context) {
	state := serve.state
	request := sessionworkflow.PutSessionInboundsRequest{SessionID: serve.params.SessionID, ChainID: workflow.GetInfo(ctx).FirstRunID,
		Version: len(state.inboundOrder) + 1, OriginReleased: state.originReleased}
	for _, id := range state.inboundOrder {
		entry := state.inbounds[id].Entry
		request.Inbounds = append(request.Inbounds, sessionworkflow.SessionInboundPutEntry{SessionInboundInput: entry,
			Form: state.inbounds[id].Inbound.Fields})
	}
	serve.callControlPlane(ctx, sessionworkflow.PutSessionInboundsProcedure, request)
}

// addSessionOutbound adds one outbound to the Session's own (Python add_session_outbound).
func (serve *sessionServe) addSessionOutbound(ctx workflow.Context, in sessionworkflow.ClassOutbound) (sessionworkflow.AddSessionOutboundResult, error) {
	state := serve.state
	if state.phase == phaseContinuing {
		return sessionworkflow.AddSessionOutboundResult{}, temporal.NewApplicationErrorWithOptions(
			sessionworkflow.VerdictSessionContinuing, sessionworkflow.CommandUpdateRefusedErrorType, temporal.ApplicationErrorOptions{NonRetryable: true})
	}
	id, _ := in.Fields["id"].(string)
	if id == "" {
		return sessionworkflow.AddSessionOutboundResult{Refusal: &sessionworkflow.ChannelRefusal{
			Code: sessionworkflow.RefusalUnknownClass, Message: "The outbound names no id"}}, nil
	}
	if len(state.outboundOrder) >= sessionworkflow.SessionOutboundsMax {
		return sessionworkflow.AddSessionOutboundResult{Refusal: &sessionworkflow.ChannelRefusal{
			Code: sessionworkflow.RefusalTooManyOutbounds, Message: "The Session holds as many outbounds as it may"}}, nil
	}
	state.addOutboundForm(in.Fields)
	serve.putOutbounds(ctx)
	return sessionworkflow.AddSessionOutboundResult{OutboundID: &id}, nil
}

// removeSessionOutbound removes one of the Session's outbounds (Python remove_session_outbound).
func (serve *sessionServe) removeSessionOutbound(ctx workflow.Context, in sessionworkflow.RemoveSessionOutboundInput) (sessionworkflow.RemoveSessionOutboundResult, error) {
	state := serve.state
	if state.phase == phaseContinuing {
		return sessionworkflow.RemoveSessionOutboundResult{}, temporal.NewApplicationErrorWithOptions(
			sessionworkflow.VerdictSessionContinuing, sessionworkflow.CommandUpdateRefusedErrorType, temporal.ApplicationErrorOptions{NonRetryable: true})
	}
	_, ok := state.outbounds[in.OutboundID]
	if ok {
		delete(state.outbounds, in.OutboundID)
		state.outboundOrder = removeString(state.outboundOrder, in.OutboundID)
		serve.putOutbounds(ctx)
	}
	return sessionworkflow.RemoveSessionOutboundResult{Removed: &ok}, nil
}

// setSessionOutbounds replaces the Session's outbounds (Python set_session_outbounds).
func (serve *sessionServe) setSessionOutbounds(ctx workflow.Context, in sessionworkflow.SetSessionOutboundsInput) (sessionworkflow.SetSessionOutboundsResult, error) {
	state := serve.state
	if state.phase == phaseContinuing {
		return sessionworkflow.SetSessionOutboundsResult{}, temporal.NewApplicationErrorWithOptions(
			sessionworkflow.VerdictSessionContinuing, sessionworkflow.CommandUpdateRefusedErrorType, temporal.ApplicationErrorOptions{NonRetryable: true})
	}
	if len(in.Outbounds) > sessionworkflow.SessionOutboundsMax {
		return sessionworkflow.SetSessionOutboundsResult{Refusal: &sessionworkflow.ChannelRefusal{
			Code: sessionworkflow.RefusalTooManyOutbounds, Message: "The Session holds as many outbounds as it may"}}, nil
	}
	state.outbounds = map[string]sessionworkflow.ClassOutbound{}
	state.outboundOrder = nil
	var ids []string
	for _, outbound := range in.Outbounds {
		id, _ := outbound.Fields["id"].(string)
		state.addOutboundForm(outbound.Fields)
		ids = append(ids, id)
	}
	serve.putOutbounds(ctx)
	return sessionworkflow.SetSessionOutboundsResult{OutboundIDs: ids}, nil
}

// putOutbounds sends the Session's outbounds and origin to the controller.
func (serve *sessionServe) putOutbounds(ctx workflow.Context) {
	state := serve.state
	request := sessionworkflow.PutSessionOutboundsRequest{SessionID: serve.params.SessionID, ChainID: workflow.GetInfo(ctx).FirstRunID,
		Version: len(state.outboundOrder) + 1, DeclaredOutboundIDs: state.declaredOutboundIDs}
	for _, id := range state.outboundOrder {
		request.Outbounds = append(request.Outbounds, state.outbounds[id])
	}
	serve.callControlPlane(ctx, sessionworkflow.PutSessionOutboundsProcedure, request)
}

// deliverInboundEvent delivers one event to one of the agent's inbounds (Python deliver_inbound_event).
func (serve *sessionServe) deliverInboundEvent(ctx workflow.Context, in sessionworkflow.InboundEventDelivery) (any, error) {
	state := serve.state
	if err := in.Validate(); err != nil {
		return nil, temporal.NewApplicationErrorWithOptions(err.Error(), sessionworkflow.InboundEventRefusedErrorType, temporal.ApplicationErrorOptions{NonRetryable: true})
	}
	if !state.holdsInbound(in.InboundID) {
		return nil, temporal.NewApplicationErrorWithOptions(sessionworkflow.InboundNotDeclared, sessionworkflow.InboundEventRefusedErrorType, temporal.ApplicationErrorOptions{NonRetryable: true})
	}
	key := sessionworkflow.InboundEventKey(in.InboundID, in.DedupKey)
	if state.handledInboundEvents[key] {
		return nil, temporal.NewApplicationErrorWithOptions(sessionworkflow.InboundEventAlreadyHandled, sessionworkflow.InboundEventRefusedErrorType, temporal.ApplicationErrorOptions{NonRetryable: true})
	}
	if state.failedInboundEvents[key] {
		return nil, temporal.NewApplicationErrorWithOptions(sessionworkflow.InboundHandlerFailed, sessionworkflow.InboundHandlerFailedErrorType, temporal.ApplicationErrorOptions{NonRetryable: true})
	}
	if state.phase == phaseContinuing {
		return nil, temporal.NewApplicationErrorWithOptions(sessionworkflow.VerdictSessionContinuing, sessionworkflow.CommandUpdateRefusedErrorType, temporal.ApplicationErrorOptions{NonRetryable: true})
	}
	// The handler runs in an activity; its prompt is the message the event becomes.
	handlerCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: 2 * time.Minute,
		RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 3}})
	var handled handleInboundResult
	err := workflow.ExecuteActivity(handlerCtx, activityDeliverCommand, deliverCommandInput{SessionID: state.binding.driverSessionID,
		Command: TurnCommand{Kind: "inbound_event", InboundEvent: in}}).Get(handlerCtx, &handled)
	if err != nil || handled.Failed {
		state.failedInboundEvents[key] = true
		return nil, temporal.NewApplicationErrorWithOptions(sessionworkflow.InboundHandlerFailed, sessionworkflow.InboundHandlerFailedErrorType, temporal.ApplicationErrorOptions{NonRetryable: true})
	}
	state.handledInboundEvents[key] = true
	if handled.Prompt != nil {
		command := &sessionworkflow.MessageCommand{Type: "message", Source: sessionworkflow.AgentsSDKCommandSource,
			Message: sessionworkflow.MessageInput{Role: "user", Parts: partsOf(firstContent(handled.Prompt))}}
		if err := serve.deliverMessageWithContext(ctx, command, "inbound:"+key, handled.Context); err != nil {
			return nil, temporal.NewApplicationErrorWithOptions(sessionworkflow.VerdictSessionBusy, sessionworkflow.CommandUpdateRefusedErrorType, temporal.ApplicationErrorOptions{NonRetryable: true})
		}
	}
	return nil, nil
}

// handleInboundResult is what the inbound handler activity reports.
type handleInboundResult struct {
	// Prompt is the message the handler's event becomes, or nil when it drops the event.
	Prompt []harness.Content
	// Context is the context the handler sent with its prompt.
	Context []harness.Content
	// Failed says the handler failed or refused the event.
	Failed bool
}

// holdsInbound reports whether the Session holds the inbound: its origin, or one of its own.
func (s *sessionState) holdsInbound(id string) bool {
	if id == s.originInboundID && !s.originReleased {
		return true
	}
	_, ok := s.inbounds[id]
	return ok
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
			selector.AddFuture(state.binding.pollFuture, func(f workflow.Future) {
				if err := serve.takeTurnPoll(ctx); err != nil {
					serve.turnErr = err
				}
			})
			for _, command := range state.binding.commands {
				selector.AddFuture(command, func(f workflow.Future) {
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

// continueAsNew hands the Session to a new run (Python _continue_as_new_input).
func (serve *sessionServe) continueAsNew(ctx workflow.Context) error {
	state := serve.state
	state.phase = phaseContinuing
	closeCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: 2 * time.Minute})
	var driverState json.RawMessage
	_ = workflow.ExecuteActivity(closeCtx, activityCloseSession, closeSessionInput{SessionID: state.binding.driverSessionID,
		Keep: true}).Get(closeCtx, &driverState)
	carried := continuationState{DriverState: driverState, Receipts: state.receipts, ProcessedCallbacks: state.processedCallbacks,
		Inbounds: state.inbounds, InboundOrder: state.inboundOrder, OriginInboundID: state.originInboundID,
		OriginReleased: state.originReleased, Outbounds: state.outbounds, OutboundOrder: state.outboundOrder,
		DeclaredOutboundIDs: state.declaredOutboundIDs, TurnSeen: state.turnSeen, StopRequested: state.stopRequested,
		EndCause: state.endCause, StartedAtUnixMs: state.binding.limits.LifetimeDeadlineUnixMs - state.binding.limits.LifetimeLimitMs,
		IdleSinceUnixMs: serve.clock.IdleSinceUnixMs, SandboxIdleHandled: serve.clock.SandboxIdleHandled,
		FreeSinceUnixMs: serve.clock.FreeSinceUnixMs}
	for key := range state.handledInboundEvents {
		carried.HandledInboundEvents = append(carried.HandledInboundEvents, key)
	}
	for key := range state.failedInboundEvents {
		carried.FailedInboundEvents = append(carried.FailedInboundEvents, key)
	}
	encoded, err := json.Marshal(carried)
	if err != nil {
		return err
	}
	if len(encoded) > ContinuationPayloadLimitBytes {
		return &OptionsError{Message: "The Session's continuation state is too large to carry to its next run"}
	}
	params := serve.params
	params.ContinuationState = map[string]any{}
	if err := json.Unmarshal(encoded, &params.ContinuationState); err != nil {
		return err
	}
	params.InitialCommand = &sessionworkflow.SystemCommand{Type: "system", Action: "resume", Reason: ptr("continue_as_new")}
	params.InitialTurn = nil
	params.Channels = nil
	workflow.GetLogger(ctx).Info("session continues as new", "session_id", params.SessionID, "bytes", len(encoded))
	return workflow.NewContinueAsNewError(ctx, sessionWorkflow, params)
}

// closeSession closes the Session through the driver.
func (serve *sessionServe) closeSession(ctx workflow.Context) {
	state := serve.state
	if state.binding == nil {
		return
	}
	closeCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: 2 * time.Minute})
	_ = workflow.ExecuteActivity(closeCtx, activityCloseSession, closeSessionInput{SessionID: state.binding.driverSessionID}).Get(closeCtx, nil)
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
