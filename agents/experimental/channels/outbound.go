package channels

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// Limits of the outbound wire types (Python session_workflow.session_outbounds).
const (
	// OutboundIDMaxLength is the longest outbound id.
	OutboundIDMaxLength = InboundIDMaxLength
	// SessionOutboundFormMaxBytes is the most JSON a session's own outbound form takes.
	SessionOutboundFormMaxBytes = 8 * 1024
	// CallbackRouteKeyMaxLength is the longest key a callback card records.
	CallbackRouteKeyMaxLength = InboundRoutingKeyMaxLength
	// CallbackCardStateMaxBytes is the most JSON a callback card's state takes.
	CallbackCardStateMaxBytes = 4 * 1024
)

var (
	outboundIDPattern  = sessionInboundIDPattern
	callbackKeyPattern = regexp.MustCompile(`^[^\x00]+$`)
)

// Interactive is how clicks on an outbound's cards reach the session that posted them: which events of its webhook
// are clicks on its cards, and which card each one is on (Python Interactive). Set it only on a class whose cards
// take clicks: without it, a card only shows the approval, and no click reaches OnAnswer. A class that sets it
// declares the webhook its clicks come from as a Webhook field.
type Interactive struct {
	// Match is a jmespath condition on the provider's interactive payload: the clicks the outbound's cards take.
	Match string
	// Key is a jmespath expression on the same payload that gives the card's key: the key the outbound records for
	// the card when it posts it.
	Key string
}

// CallbackEvent is a click on one of the outbound's cards, as OnAnswer receives it (Python CallbackEvent).
type CallbackEvent struct {
	// EventType is the provider's event type for the click, or "" when the webhook names none.
	EventType string
	// DedupKey is the same for every delivery of one click.
	DedupKey string
	// Body is the provider's interactive payload, with the event's type added at its top level as event_type. Who
	// clicked is only here, as the provider sends it.
	Body map[string]any
}

// CallbackCard is the card an outbound posted for a callback, with buttons: what OnCallbackOpened returns, and
// what OnCallbackResolved gets back (Python CallbackCard). The session keeps it until the callback ends, also after
// it removes the outbound.
type CallbackCard struct {
	// Key is the value the class's Interactive.Key reads from a click on the card, so that the click reaches this
	// session, such as Slack's channel ID and message timestamp.
	Key string
	// State is what the outbound needs to update the card later, such as where it posted it: at most 4 KiB of JSON.
	// Kept in the session's run, in clear: never a credential.
	State map[string]any
}

// Validate checks a card's key and the size of its state.
func (c CallbackCard) Validate() error {
	if c.Key == "" || len(c.Key) > CallbackRouteKeyMaxLength || !callbackKeyPattern.MatchString(c.Key) {
		return fmt.Errorf("a card's key is 1 to %d characters without NUL, not %s", CallbackRouteKeyMaxLength, pyfmt.Repr(c.Key))
	}
	size := len(canonicalJSON(c.State))
	if size > CallbackCardStateMaxBytes {
		return fmt.Errorf("A card's state takes at most %d KiB of JSON, not %d bytes", CallbackCardStateMaxBytes/1024, size)
	}
	return nil
}

// OutboundState is the values one outbound keeps between its calls in a session, such as the id of the message it
// posts to: JSON values, by name (Python OutboundState). Saved with the session, and dropped when the session
// removes the outbound.
type OutboundState map[string]any

// OutboundContext is what an outbound's methods get with each call (Python OutboundContext).
type OutboundContext interface {
	// SessionID is the ID of the session whose events these are.
	SessionID() string
	// State is the values this outbound keeps between its calls in the session.
	State() OutboundState
	// Notice tells the session's user something about this outbound, such as a post that failed: it reaches the
	// session as a notice, not as a prompt.
	Notice(text string)
}

// Outbound is one place a session's events go, and how they are shown there (Python Outbound). Implement it for
// each destination, or embed OutboundBase in a struct and override the methods it shows. Every method does nothing
// by default. Its fields are stored with the session, in clear: name a connector or a secret, never put a
// credential in one.
type Outbound interface {
	// Type is the kind of destination, such as "slack.thread", and the start of the default id.
	Type() string
	// ID is the outbound's id, or "" for its default.
	ID() string
	// Interactive is how a click finds its card, or nil for a class whose cards take no clicks.
	Interactive() *Interactive
	// StreamsLive reports whether OnDelta gets the model's text while it is written.
	StreamsLive() bool
	// StreamInterval is seconds between two OnDelta calls of one message, when StreamsLive is true.
	StreamInterval() float64
	// OnMessage is called for a message of the model, once it is complete.
	OnMessage(ctx OutboundContext, message agents.MessageEntry) error
	// OnDelta is called with more text of a message the model is writing, when StreamsLive is true.
	OnDelta(ctx OutboundContext, entryID, text string) error
	// OnStreamAbandoned is called when a message OnDelta started will never complete.
	OnStreamAbandoned(ctx OutboundContext, entryID string) error
	// OnProgress is called for a step of the turn: a tool call, a tool's result, or the model's reasoning.
	OnProgress(ctx OutboundContext, event agents.Event) error
	// OnCallbackOpened is called when the turn waits on an approval: post its card and return it, so that a click
	// on it reaches this session. Return nil for no card, or one without buttons.
	OnCallbackOpened(ctx OutboundContext, callback agents.OpenCallback) (*CallbackCard, error)
	// OnCallbackResolved is called when a callback OnCallbackOpened got ended: update its card. Outcome is
	// "answered", "cancelled", "failed" or "expired".
	OnCallbackResolved(ctx OutboundContext, callbackID, outcome string, card *CallbackCard) error
	// OnEvent is called for every event of the session, also those a more specific method got, after it.
	OnEvent(ctx OutboundContext, event agents.Event) error
	// OnAnswer turns a click on one of this outbound's cards into the callback's answer, or nil to ignore the click.
	OnAnswer(ctx OutboundContext, callback agents.OpenCallback, event CallbackEvent) (agents.ApprovalAnswer, error)
	// Fields is every field of the outbound as JSON, what a session stores and a worker rebuilds it from.
	Fields() (map[string]json.RawMessage, error)
}

// OutboundBase holds what every Outbound built on it has. Embed it in a struct and override the methods it shows.
type OutboundBase struct {
	// OutboundType is the kind of destination, such as "slack.thread", and the start of the default id.
	OutboundType string
	// OutboundID is the outbound's id, or "" for its default.
	OutboundID string
	// OutboundInteractive is how a click finds the outbound's cards, or nil when they take no clicks.
	OutboundInteractive *Interactive
	// OutboundStreamsLive is whether OnDelta gets the model's text while it is written.
	OutboundStreamsLive bool
	// OutboundStreamInterval is seconds between two OnDelta calls of one message; 0 is the default of one second.
	OutboundStreamInterval float64
}

// Type implements Outbound.
func (b *OutboundBase) Type() string { return b.OutboundType }

// ID implements Outbound.
func (b *OutboundBase) ID() string { return b.OutboundID }

// Interactive implements Outbound.
func (b *OutboundBase) Interactive() *Interactive { return b.OutboundInteractive }

// StreamsLive implements Outbound.
func (b *OutboundBase) StreamsLive() bool { return b.OutboundStreamsLive }

// StreamInterval implements Outbound.
func (b *OutboundBase) StreamInterval() float64 {
	if b.OutboundStreamInterval <= 0 {
		return 1.0
	}
	return b.OutboundStreamInterval
}

// OnMessage implements Outbound by doing nothing.
func (b *OutboundBase) OnMessage(OutboundContext, agents.MessageEntry) error { return nil }

// OnDelta implements Outbound by doing nothing.
func (b *OutboundBase) OnDelta(OutboundContext, string, string) error { return nil }

// OnStreamAbandoned implements Outbound by doing nothing.
func (b *OutboundBase) OnStreamAbandoned(OutboundContext, string) error { return nil }

// OnProgress implements Outbound by doing nothing.
func (b *OutboundBase) OnProgress(OutboundContext, agents.Event) error { return nil }

// OnCallbackOpened implements Outbound by posting no card.
func (b *OutboundBase) OnCallbackOpened(OutboundContext, agents.OpenCallback) (*CallbackCard, error) {
	return nil, nil
}

// OnCallbackResolved implements Outbound by doing nothing.
func (b *OutboundBase) OnCallbackResolved(OutboundContext, string, string, *CallbackCard) error {
	return nil
}

// OnEvent implements Outbound by doing nothing.
func (b *OutboundBase) OnEvent(OutboundContext, agents.Event) error { return nil }

// OnAnswer implements Outbound by ignoring the click.
func (b *OutboundBase) OnAnswer(OutboundContext, agents.OpenCallback, CallbackEvent) (agents.ApprovalAnswer, error) {
	return nil, nil
}

// Fields implements Outbound with the base's own fields; an outbound with fields of its own overrides it.
func (b *OutboundBase) Fields() (map[string]json.RawMessage, error) { return fieldsOf(b) }

// SessionOutboundID is the id of an outbound: ID, or Type, '#' and 8 hex characters of a hash of its other fields
// (Python session_outbound_id).
func SessionOutboundID(outbound Outbound) (string, error) {
	if id := outbound.ID(); id != "" {
		return id, nil
	}
	fields, err := outbound.Fields()
	if err != nil {
		return "", err
	}
	hashed := map[string]any{}
	for name, value := range fields {
		if name == "id" {
			continue
		}
		var decoded any
		if err := json.Unmarshal(value, &decoded); err != nil {
			return "", err
		}
		hashed[name] = decoded
	}
	return hashedID(outbound.Type(), hashed, OutboundIDMaxLength), nil
}

// checkOutbound validates an outbound's declaration: its type, its id, its interactive and its stream interval.
func checkOutbound(outbound Outbound) error {
	kind := outbound.Type()
	if kind == "" || len(kind) > OutboundIDMaxLength || !inboundIDPattern.MatchString(kind) {
		return fmt.Errorf("outbound type must be a string of letters, digits and '_.:-', starting with a letter or "+
			"a digit, at most %d characters, such as 'slack.thread'; got %s", OutboundIDMaxLength, pyfmt.Repr(kind))
	}
	if id := outbound.ID(); id != "" && (len(id) > OutboundIDMaxLength || !outboundIDPattern.MatchString(id)) {
		return fmt.Errorf("outbound id %s must be a string of letters, digits, '_.:#-', at most %d characters",
			pyfmt.Repr(id), OutboundIDMaxLength)
	}
	if interactive := outbound.Interactive(); interactive != nil {
		if err := checkExpression(interactive.Match); err != nil {
			return err
		}
		if err := checkExpression(interactive.Key); err != nil {
			return err
		}
	}
	interval := outbound.StreamInterval()
	if math.IsNaN(interval) || math.IsInf(interval, 0) || interval <= 0 {
		return fmt.Errorf("outbound %s stream_interval must be a positive number of seconds, not %v", kind, interval)
	}
	return nil
}

// CheckOutboundList refuses outbounds that one session cannot hold together: more than SessionOutboundsMax, or two
// with one id (Python check_outbound_list).
func CheckOutboundList(outbounds []Outbound) error {
	if len(outbounds) > SessionOutboundsMax {
		return NewOutboundError(CodeTooManyOutbounds, fmt.Sprintf("A session holds at most %d outbounds, not %d.",
			SessionOutboundsMax, len(outbounds)), "")
	}
	seen := map[string]bool{}
	for _, outbound := range outbounds {
		id, err := SessionOutboundID(outbound)
		if err != nil {
			return err
		}
		if seen[id] {
			return NewOutboundError(CodeIDConflict, fmt.Sprintf("Two of the outbounds have the id %s: give each its "+
				"own id.", pyfmt.Repr(id)), id)
		}
		seen[id] = true
	}
	return nil
}

// canonicalJSON is the compact JSON of value, with its object keys sorted as Go's encoding/json does.
func canonicalJSON(value any) []byte {
	data, _ := json.Marshal(value)
	return data
}
