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

// The Session's channel inbounds and outbounds.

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
	_ = executeSealable(putCtx, serve.sealed, activityControlPlane, controlPlaneInput{Procedure: procedure,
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
	err := executeSealable(handlerCtx, serve.sealed, activityDeliverCommand, deliverCommandInput{SessionID: state.binding.driverSessionID,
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
