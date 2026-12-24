package channels

import (
	"context"
	"fmt"
	"sync"

	jmespath "github.com/jmespath/go-jmespath"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels"
)

// Route a session's events to its outbounds (Python session_outbounds.py and the worker's outbound activities):
// each outbound gets every event, through the method that fits it and then through OnEvent. The methods run on
// the host, never in workflow code, at least once per call: an outbound keys what it posts on the entry or callback
// it gets, so that a retry does not post it twice.

// OutboundSet is the outbounds a session holds, the agent's included, with the state each keeps between its calls.
// Safe for concurrent use.
type OutboundSet struct {
	mu        sync.Mutex
	sessionID string
	outbounds []channels.Outbound
	states    []channels.OutboundState
	cards     map[string]*channels.CallbackCard
	outcomes  map[string]string
	notices   []string
}

// NewOutboundSet returns the set of a session's outbounds, in the order the session holds them.
func NewOutboundSet(sessionID string, outbounds []channels.Outbound) *OutboundSet {
	set := &OutboundSet{sessionID: sessionID, outbounds: outbounds, cards: map[string]*channels.CallbackCard{}}
	for range outbounds {
		set.states = append(set.states, channels.OutboundState{})
	}
	return set
}

// Outbounds is the outbounds the session holds.
func (o *OutboundSet) Outbounds() []channels.Outbound {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]channels.Outbound{}, o.outbounds...)
}

// Notices is what the outbounds told the session's user, in order, and clears them.
func (o *OutboundSet) Notices() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	notices := o.notices
	o.notices = nil
	return notices
}

// outboundContext is the OutboundContext an outbound's methods get (Python OutboundContext).
type outboundContext struct {
	sessionID string
	state     channels.OutboundState
	notice    func(string)
}

func (c *outboundContext) SessionID() string             { return c.sessionID }
func (c *outboundContext) State() channels.OutboundState { return c.state }
func (c *outboundContext) Notice(text string)            { c.notice(text) }

// Dispatch routes one event of the session to every outbound, in order. It returns the first error an outbound's
// method returned, after every outbound got the event.
func (o *OutboundSet) Dispatch(ctx context.Context, event agents.Event) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	var firstErr error
	for i, outbound := range o.outbounds {
		if err := o.dispatchOne(ctx, i, outbound, event); err != nil && firstErr == nil {
			firstErr = fmt.Errorf("outbound %s: %w", outbound.Type(), err)
		}
	}
	return firstErr
}

// dispatchOne routes an event to one outbound through the method that fits it, then through OnEvent.
func (o *OutboundSet) dispatchOne(ctx context.Context, i int, outbound channels.Outbound, event agents.Event) error {
	context := &outboundContext{sessionID: o.sessionID, state: o.states[i], notice: func(text string) {
		o.notices = append(o.notices, text)
	}}
	switch e := event.(type) {
	case agents.EntryCompleted:
		if message, ok := e.Entry.(agents.MessageEntry); ok && message.Role == agents.RoleAssistant {
			if err := outbound.OnMessage(context, message); err != nil {
				return err
			}
		}
		if err := outbound.OnProgress(context, event); err != nil {
			return err
		}
	case agents.EntryAdded:
		if err := outbound.OnProgress(context, event); err != nil {
			return err
		}
	case agents.TextDelta:
		if outbound.StreamsLive() {
			if err := outbound.OnDelta(context, e.EntryID, e.Text); err != nil {
				return err
			}
		}
	case agents.CallbackOpened:
		card, err := outbound.OnCallbackOpened(context, e.Callback)
		if err != nil {
			return err
		}
		if card != nil {
			if err := card.Validate(); err != nil {
				return err
			}
			o.cards[e.Callback.Header().ID] = card
		}
	case agents.CallbackResolved:
		card := o.cards[e.CallbackID]
		delete(o.cards, e.CallbackID)
		if err := outbound.OnCallbackResolved(context, e.CallbackID, o.callbackOutcome(e.CallbackID), card); err != nil {
			return err
		}
	}
	return outbound.OnEvent(context, event)
}

// SetCallbackOutcome records how a callback ended, for the OnCallbackResolved call that follows its
// CallbackResolved event: "answered", "cancelled", "failed" or "expired". An outcome not recorded reads "answered".
func (o *OutboundSet) SetCallbackOutcome(callbackID, outcome string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.outcomes == nil {
		o.outcomes = map[string]string{}
	}
	o.outcomes[callbackID] = outcome
}

// callbackOutcome is how a resolved callback ended.
func (o *OutboundSet) callbackOutcome(callbackID string) string {
	if outcome, ok := o.outcomes[callbackID]; ok {
		return outcome
	}
	return "answered"
}

// Answer routes a click on a card to the outbound whose card it is, and returns the answer it gave, or nil when
// every outbound ignored the click. The callback must still be open.
func (o *OutboundSet) Answer(ctx context.Context, callback agents.OpenCallback, event channels.CallbackEvent) (agents.ApprovalAnswer, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for i, outbound := range o.outbounds {
		if outbound.Interactive() == nil {
			continue
		}
		context := &outboundContext{sessionID: o.sessionID, state: o.states[i], notice: func(string) {}}
		answer, err := outbound.OnAnswer(context, callback, event)
		if err != nil {
			return nil, err
		}
		if answer != nil {
			return answer, nil
		}
	}
	return nil, nil
}

// InteractiveKey is the key a click's card is on, as the outbound's Interactive.Key reads it from the click.
func InteractiveKey(outbound channels.Outbound, event channels.CallbackEvent) (string, error) {
	interactive := outbound.Interactive()
	if interactive == nil {
		return "", nil
	}
	value, err := jmespathSearch(interactive.Key, event.Body)
	if err != nil {
		return "", err
	}
	key, _ := value.(string)
	return key, nil
}

// InteractiveClick reports whether the event is a click on one of the outbound's cards.
func InteractiveClick(outbound channels.Outbound, event channels.CallbackEvent) bool {
	interactive := outbound.Interactive()
	if interactive == nil {
		return false
	}
	value, err := jmespathSearch(interactive.Match, event.Body)
	if err != nil {
		return false
	}
	return truthy(value)
}

// jmespathSearch evaluates expression on data.
func jmespathSearch(expression string, data any) (any, error) {
	return jmespath.Search(expression, data)
}

// truthy is Python's truth value of a jmespath result.
func truthy(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case bool:
		return v
	case string:
		return v != ""
	case float64:
		return v != 0
	case []any:
		return len(v) > 0
	case map[string]any:
		return len(v) > 0
	}
	return true
}
