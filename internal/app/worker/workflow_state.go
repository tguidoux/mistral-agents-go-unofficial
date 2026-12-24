package worker

import (
	"encoding/json"

	"go.temporal.io/sdk/workflow"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// The Session Workflow's deterministic state and the open Session it drives.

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

// sessionBinding is the open Session the Workflow drives (Python WorkflowSessionBinding).
type sessionBinding struct {
	// driverSessionID is the id the TurnDriver knows the Session under.
	driverSessionID string
	// durable says the Session's sandbox has a durability.
	durable bool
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

func (b *sessionBinding) activeTurnID() string {
	if b == nil {
		return ""
	}
	return b.activeTurn
}

// turnActive reports whether a Turn is being driven.
func (b *sessionBinding) turnActive() bool { return b != nil && b.turnRunning }
