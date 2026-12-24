package worker

import (
	"encoding/json"
	"fmt"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// Driving the Session's Turns through the turn activities.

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
	err := executeSealable(steerCtx, serve.sealed, activityDeliverCommand, deliverCommandInput{SessionID: state.binding.driverSessionID,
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
	serve.metricsTurnSeen(ctx, request.TurnID)
	binding.startFuture = executeSealable(turnCtx, serve.sealed, activityStartTurn, request)
	binding.turnCommand = command
	// The poll keeps its position across Turns: the Session's events are one log, so a new Turn reads on from the
	// last one the Workflow published rather than publishing the earlier Turns' events again.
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
	binding.pollFuture = executeSealable(pollCtx, serve.sealed, activityPollTurn, pollTurnInput{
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
	for _, event := range poll.Events {
		serve.metricsToolStarted(ctx, event)
	}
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
	if err == nil {
		serve.metricsTurnFinished(ctx, result.TurnID, result.Termination)
	}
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
	serve.checkpointOwed = true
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
	if serve.sealed {
		if event.Type == harness.EventEntryAdded || event.Type == harness.EventEntryCompleted {
			serve.publishSealedEntry(ctx, event)
		}
		return
	}
	switch event.Type {
	case harness.EventEntryAdded, harness.EventEntryCompleted:
		if entry, ok := eventEntry(event); ok {
			serve.publish(ctx, harnessEntryToHistory(entry))
		}
	case harness.EventSessionUpdated:
		if status, _ := event.Fields["status"].(string); status == "running" {
			serve.publish(ctx, runningStatusEntry())
		}
	}
}

// eventEntry is an entry event's entry, as the harness emitted it or as it came back from an activity in JSON.
func eventEntry(event harness.Event) (harness.Entry, bool) {
	switch value := event.Fields["entry"].(type) {
	case harness.Entry:
		return value, true
	case json.RawMessage:
		var entry harness.Entry
		return entry, json.Unmarshal(value, &entry) == nil
	}
	return harness.Entry{}, false
}
