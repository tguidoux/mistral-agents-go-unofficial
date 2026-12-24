package worker

import (
	"slices"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// This file mirrors Python mistralai.vibe_agents.sdk.app.worker.inbound_ledger: the rules of inbound event
// deliveries, kept alike wherever an agent's inbound handlers run (the Session Workflow and the listen mailbox).
//
//  1. An event is handled at most once: a later delivery of it answers as the first did (Known).
//  2. An event counts as handled once its prompt was taken, once it was dropped, or once its handler failed.
//     Recording it handled forgets an older failure of it and a delivery owed to it (Record, Drop, Fail).
//  3. The opening event is the one the router started the Session for, kept by its dedup key from its first
//     delivery on, before any refusal (TakeOpener). Once it is dropped, the Session may end on it.
//  4. Once the opening event was dropped and the Session has no work, the next event is handled as the first
//     event of a new Session (Unopened).
//  5. What a handler's outcome leads to (AfterHandler).
//  6. What the Session's answer to that prompt leads to (AfterRefusal).
//  7. An event refused for now and not handled is owed a delivery (Owe, ForgetOwed).
//  8. A Session whose opening event was dropped ends only once no other delivery is in flight and none is owed
//     (HoldsSessionOpen).

// MaxCarriedInboundEventKeys is how many event keys a ledger keeps, handled, failed and owed each, oldest dropped
// first (Python MAX_CARRIED_INBOUND_EVENT_KEYS). A variable, so a test may lower it.
var MaxCarriedInboundEventKeys = 1000

// The answers of Known (Python KnownEvent).
const (
	KnownNew     = "new"
	KnownHandled = "handled"
	KnownFailed  = "failed"
)

// The results of a dropped event, as a Session reports it (Python DropResult).
const (
	DropStateTooLarge = "state_too_large"
	DropDropped       = "dropped"
	DropPromptRefused = "prompt_refused"
)

// inboundPromptRedelivered are the refusals of a handler's prompt after which the router delivers the event
// again: none says anything of the event (Python _INBOUND_PROMPT_REDELIVERED).
var inboundPromptRedelivered = map[string]bool{
	sessionworkflow.VerdictSessionContinuing:           true,
	sessionworkflow.VerdictSessionNotAcceptingCommands: true,
	sessionworkflow.VerdictIntakeOverloaded:            true,
	sessionworkflow.VerdictSessionBusy:                 true,
	sessionworkflow.VerdictReceiptUnpublished:          true,
}

// InboundStep is what a handler's outcome, or the Session's refusal of its prompt, leads to: exactly one of its
// fields is set (Python OfferPrompt | DropEvent | Redeliver).
type InboundStep struct {
	// Offer is the prompt to offer the Session (Python OfferPrompt).
	Offer *string
	// Drop is why the event is dropped, counted as handled (Python DropEvent.result).
	Drop string
	// Redeliver is the refusal to fail the delivery with, so the router delivers the event again (Python
	// Redeliver.reason).
	Redeliver string
}

// KeepsState reports whether a dropped event keeps the state the handler left, rather than the state it had
// before the event: only for an event dropped for its handler sending no prompt (Python DropEvent.keeps_state).
func (s InboundStep) KeepsState() bool { return s.Drop == DropDropped }

// AfterHandler is what a handler's outcome leads to (Python after_handler). tooLarge says the Session cannot save
// the state the handler left, or take its prompt; prompt is nil when the handler sent none.
func AfterHandler(prompt *string, tooLarge bool) InboundStep {
	if tooLarge {
		return InboundStep{Drop: DropStateTooLarge}
	}
	if prompt == nil {
		return InboundStep{Drop: DropDropped}
	}
	return InboundStep{Offer: prompt}
}

// AfterRefusal is what the Session's refusal of a handler's prompt leads to (Python after_refusal): delivered
// again for a refusal that says nothing of the event, dropped for any other.
func AfterRefusal(reason string) InboundStep {
	if !inboundPromptRedelivered[reason] {
		return InboundStep{Drop: DropPromptRefused}
	}
	return InboundStep{Redeliver: reason}
}

// InboundLedger is what one Session knows of the inbound events delivered to it (Python InboundLedger). Its JSON
// field names are those a Session carries across Continue-As-New.
type InboundLedger struct {
	// HandledInboundEvents are the keys of the events the Session handled, oldest first.
	HandledInboundEvents []string `json:"handled_inbound_events"`
	// FailedInboundEvents are those of them whose handler failed.
	FailedInboundEvents []string `json:"failed_inbound_events"`
	// OpenerDedupKey is, for a router that names the opening event by its inbound alone, the dedup key of the
	// event taken as it.
	OpenerDedupKey *string `json:"opener_dedup_key"`
	// OpenerDropPending says the opening event was dropped, and the Session is to end on it once nothing else runs.
	OpenerDropPending bool `json:"opener_drop_pending"`
	// InboundRedeliveriesOwed are the keys of the events refused for now, which the router delivers again.
	InboundRedeliveriesOwed []string `json:"inbound_redeliveries_owed"`
}

// Known reports whether the event was handled, and whether its handler failed (Python known).
func (l *InboundLedger) Known(key string) string {
	if !slices.Contains(l.HandledInboundEvents, key) {
		return KnownNew
	}
	if slices.Contains(l.FailedInboundEvents, key) {
		return KnownFailed
	}
	return KnownHandled
}

// TakeOpener reports whether the event is the one the router started the Session for, which it keeps (Python
// take_opener). Never call it from an Update validator, which must change nothing.
func (l *InboundLedger) TakeOpener(start *sessionworkflow.InboundSessionStart, delivery sessionworkflow.InboundEventDelivery) bool {
	if start == nil || delivery.InboundID != start.InboundID {
		return false
	}
	if start.DedupKey != nil {
		return delivery.DedupKey == *start.DedupKey
	}
	if l.OpenerDedupKey != nil {
		return delivery.DedupKey == *l.OpenerDedupKey
	}
	key := delivery.DedupKey
	l.OpenerDedupKey = &key
	return true
}

// Unopened reports whether an event is to be handled as the first event of a new Session (Python unopened).
func (l *InboundLedger) Unopened(opener, hasWork bool) bool {
	return !opener && l.OpenerDropPending && !hasWork
}

// Record counts the event as handled (Python record).
func (l *InboundLedger) Record(key string) {
	l.HandledInboundEvents = remember(l.HandledInboundEvents, key)
	l.FailedInboundEvents = removeFirst(l.FailedInboundEvents, key)
	l.InboundRedeliveriesOwed = removeFirst(l.InboundRedeliveriesOwed, key)
}

// Drop counts a dropped event as handled; a dropped opening event leaves the Session to end on it (Python drop).
func (l *InboundLedger) Drop(key string, opener bool) {
	l.Record(key)
	if opener {
		l.OpenerDropPending = true
	}
}

// Fail counts an event whose handler failed as dropped and failed (Python fail).
func (l *InboundLedger) Fail(key string, opener bool) {
	l.Drop(key, opener)
	l.FailedInboundEvents = remember(l.FailedInboundEvents, key)
}

// Owe owes a delivery to an event refused for now, unless it was handled meanwhile (Python owe).
func (l *InboundLedger) Owe(key string) {
	if !slices.Contains(l.HandledInboundEvents, key) && !slices.Contains(l.InboundRedeliveriesOwed, key) {
		l.InboundRedeliveriesOwed = remember(l.InboundRedeliveriesOwed, key)
	}
}

// ForgetOwed owes no delivery to an event whose inbound is gone (Python forget_owed).
func (l *InboundLedger) ForgetOwed(key string) {
	l.InboundRedeliveriesOwed = removeFirst(l.InboundRedeliveriesOwed, key)
}

// HoldsSessionOpen reports whether a Session whose opening event was dropped waits before it ends (Python
// holds_session_open).
func (l *InboundLedger) HoldsSessionOpen(inFlight []string) bool {
	for _, key := range inFlight {
		if !slices.Contains(l.HandledInboundEvents, key) {
			return true
		}
	}
	return len(l.InboundRedeliveriesOwed) > 0
}

// remember appends key and keeps the newest MaxCarriedInboundEventKeys (Python _remember).
func remember(keys []string, key string) []string {
	keys = append(keys, key)
	if over := len(keys) - MaxCarriedInboundEventKeys; over > 0 {
		keys = append([]string(nil), keys[over:]...)
	}
	return keys
}

// removeFirst removes the first key equal to key (Python list.remove).
func removeFirst(keys []string, key string) []string {
	if i := slices.Index(keys, key); i >= 0 {
		return slices.Delete(keys, i, i+1)
	}
	return keys
}
