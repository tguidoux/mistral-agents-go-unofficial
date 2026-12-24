package worker

import (
	"encoding/json"
	"time"

	"go.temporal.io/sdk/workflow"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// Continue-as-new: the state one run carries to the next.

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
	// SandboxLifecycle is the sandbox durability's state (Python sandbox_lifecycle).
	SandboxLifecycle map[string]any `json:",omitempty"`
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

func idleSinceOf(carried *continuationState) int64 {
	if carried != nil && carried.IdleSinceUnixMs != nil {
		return *carried.IdleSinceUnixMs
	}
	return 0
}

// continueAsNew hands the Session to a new run (Python _continue_as_new_input).
func (serve *sessionServe) continueAsNew(ctx workflow.Context) error {
	state := serve.state
	state.phase = phaseContinuing
	closeCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: 2 * time.Minute})
	var lifecycle map[string]any
	if state.binding.durable {
		_ = executeSealable(closeCtx, serve.sealed, activitySandboxLifecycle, state.binding.driverSessionID).Get(closeCtx, &lifecycle)
	}
	var driverState json.RawMessage
	_ = executeSealable(closeCtx, serve.sealed, activityCloseSession, closeSessionInput{SessionID: state.binding.driverSessionID,
		Keep: true}).Get(closeCtx, &driverState)
	carried := continuationState{DriverState: driverState, Receipts: state.receipts, ProcessedCallbacks: state.processedCallbacks,
		Inbounds: state.inbounds, InboundOrder: state.inboundOrder, OriginInboundID: state.originInboundID,
		OriginReleased: state.originReleased, Outbounds: state.outbounds, OutboundOrder: state.outboundOrder,
		DeclaredOutboundIDs: state.declaredOutboundIDs, TurnSeen: state.turnSeen, StopRequested: state.stopRequested,
		EndCause: state.endCause, StartedAtUnixMs: state.binding.limits.LifetimeDeadlineUnixMs - state.binding.limits.LifetimeLimitMs,
		IdleSinceUnixMs: serve.clock.IdleSinceUnixMs, SandboxIdleHandled: serve.clock.SandboxIdleHandled,
		FreeSinceUnixMs: serve.clock.FreeSinceUnixMs, SandboxLifecycle: lifecycle}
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
	params, err := continueAsNewInput(serve.params, encoded)
	if err != nil {
		return err
	}
	workflow.GetLogger(ctx).Info("session continues as new", "session_id", params.SessionID, "bytes", len(encoded))
	return workflow.NewContinueAsNewError(ctx, sessionWorkflow, params)
}

// continueAsNewInput is the next run's start input, carrying encoded (Python _continue_as_new_input): an encrypted
// Session's content is wrapped for the codec, and the next run opens it with OpenStartInput.
func continueAsNewInput(params sessionworkflow.SessionWorkflowStartInput, encoded []byte) (
	sessionworkflow.SessionWorkflowStartInput, error) {
	params.ContinuationState = map[string]any{}
	if err := json.Unmarshal(encoded, &params.ContinuationState); err != nil {
		return params, err
	}
	params.InitialCommand = &sessionworkflow.SystemCommand{Type: "system", Action: "resume", Reason: ptr("continue_as_new")}
	params.InitialTurn = nil
	params.Channels = nil
	if !params.ContentEncrypted {
		return params, nil
	}
	return SealedContinueAsNewInput(params)
}
