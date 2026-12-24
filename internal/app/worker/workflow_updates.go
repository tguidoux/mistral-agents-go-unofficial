package worker

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// The Updates and the submit_command signal: commands, their verdicts and callback answers.

// submitCallbackResultInput is the input of the submit_callback_result Update: a callback answer as the Session
// API sends it (Python harness_session.CallbackResult).
type submitCallbackResultInput struct {
	CallbackID string `json:"callback_id"`
	// Encrypted is the sealed answer of an encrypted Session (Python EncryptedCallbackResult).
	Encrypted map[string]any   `json:"encrypted,omitempty"`
	Output    json.RawMessage  `json:"output,omitempty"`
	Error     *string          `json:"error,omitempty"`
	Content   []map[string]any `json:"content,omitempty"`
	IsError   bool             `json:"is_error,omitempty"`
	Meta      map[string]any   `json:"meta,omitempty"`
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
		executeSealable(interruptCtx, serve.sealed, activityDeliverCommand, deliverCommandInput{SessionID: state.binding.driverSessionID,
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
		executeSealable(answerCtx, serve.sealed, activityDeliverCommand, deliverCommandInput{SessionID: state.binding.driverSessionID,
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
	blocks, contexts, err := serve.openMessage(ctx, in.MessageBlocks(), in.ContextMessageBlocks())
	if err != nil {
		// A sealed part that does not open with this worker's key: nothing is applied.
		return refuseMessage(sessionworkflow.VerdictMessageRejected, "", ""), nil
	}
	message, context, err := readUserMessage(blocks, contexts)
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
	if in.Encrypted != nil {
		opened, err := serve.openCallbackResult(ctx, in)
		if err != nil {
			return refusedVerdict(sessionworkflow.VerdictMessageRejected, ""), nil
		}
		in = opened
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
		} else if len(change.Content) > 0 && change.Content[0] == '{' {
			// An encrypted Session's instructions: an EncryptedValue holding the JSON of the text.
			var sealed map[string]any
			_ = json.Unmarshal(change.Content, &sealed)
			opened, err := serve.openSealedText(ctx, sealed)
			if err != nil {
				return refusedVerdict(sessionworkflow.VerdictMessageRejected, ""), nil
			}
			content = opened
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
	err := executeSealable(changeCtx, serve.sealed, activityDeliverCommand, deliverCommandInput{SessionID: state.binding.driverSessionID,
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
