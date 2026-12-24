package channels

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// Limits of the inbound wire types (Python session_workflow.inbound).
const (
	// InboundIDMaxLength is the longest inbound id, in a declaration and on the wire.
	InboundIDMaxLength = 255
	// SessionInboundFormMaxBytes is the most JSON a session's own inbound form takes.
	SessionInboundFormMaxBytes = 8 * 1024
	// SessionStartInboundsMaxBytes is the most JSON the inbounds a session starts with take together.
	SessionStartInboundsMaxBytes = 64 * 1024
	// InboundRoutingKeyMaxLength is the longest routing key.
	InboundRoutingKeyMaxLength = 512
	// InboundDedupKeyMaxLength is Triggers' bound on a dedup key.
	InboundDedupKeyMaxLength = 512
)

var (
	// inboundIDPattern is what an inbound the agent declares may be named: short and plain.
	inboundIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]*$`)
	// sessionInboundIDPattern also lets a session's own inbound carry '#' in its default id.
	sessionInboundIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:#-]*$`)
)

// Webhook is a Triggers webhook: the URL your Slack app, GitHub repository or service sends its events to. It must
// be a workspace-owned webhook of the agent's workspace: a user-owned one is refused at registration.
type Webhook struct {
	// ID is the webhook's ID in Triggers.
	ID string
}

// Subscription is the events an inbound receives: those of Webhook that Match selects (Python Subscription).
type Subscription struct {
	// Webhook is the webhook the events come from.
	Webhook Webhook
	// Match is a jmespath condition on the provider's body, with Triggers' event type at its top level as
	// event_type. Triggers evaluates it, so an event that matches no inbound never reaches the agent.
	Match string
}

// InboundEvent is one event, as an inbound's handler receives it (Python InboundEvent[BodyT]). Body is the
// provider's payload: a plain Inbound gives a map, and a typed one decodes it into its own struct.
type InboundEvent struct {
	// EventType is Triggers' event type, as Match read it, or "" when the webhook names none.
	EventType string
	// DedupKey is the same for every delivery of one provider event.
	DedupKey string
	// Body is the provider's payload, with the event's type added at its top level as event_type when it has none.
	Body map[string]any
}

// InboundSession is the session an event reached, as a handler sees it (Python InboundSession).
type InboundSession interface {
	// SendMessage sends content to the session as the prompt of a turn. A handler calls it at most once per event.
	// Context is text the model reads just before the prompt, without it being the user's message; at most
	// MessageContextMaxLength characters.
	SendMessage(content string, context ...string) error
}

// MessageContextMaxLength is the longest context a handler sends with a prompt (Python MESSAGE_CONTEXT_MAX_LENGTH).
const MessageContextMaxLength = 8_000

// InboundState is the values the handlers of a session keep between its events: JSON values, by name
// (Python InboundState). One store per session, shared by all its inbounds. A value must be JSON.
type InboundState map[string]any

// InboundContext is what a handler gets with each event (Python InboundContext).
type InboundContext interface {
	// Session is the session the event reached.
	Session() InboundSession
	// StartsSession reports whether this event starts the session for its handlers.
	StartsSession() bool
	// State is the values the session's handlers keep between its events.
	State() InboundState
}

// Inbound is one source of events for an agent: where they come from, which session each reaches, and its handler
// (Python Inbound). Implement it for each event source, or embed InboundBase in a struct and set its fields.
type Inbound interface {
	// Type is the kind of event source, such as "mattermost.posts", and the default id.
	Type() string
	// Session is which session each event reaches.
	Session() SessionRule
	// ID is the inbound's id, or "" for its default.
	ID() string
	// Subscription is the events this inbound receives: a webhook and a Match condition.
	Subscription() Subscription
	// Receive handles one event, in the session it reached. Send the prompt with Session().SendMessage, at most
	// once; return without sending one to drop the event. The model only sees what the handler sends, never the raw
	// event.
	Receive(ctx InboundContext, event InboundEvent) error
	// Fields is every field of the inbound as JSON, what a session stores and a worker rebuilds it from.
	Fields() (map[string]json.RawMessage, error)
	// ForAgent returns this inbound as the agent named agentName declares it: itself when no field depends on the
	// agent.
	ForAgent(agentName string) Inbound
	// Instructions are the standing instructions, by key, that every session of an agent that declares this inbound
	// starts with.
	Instructions() map[string]string
}

// InboundBase holds what every Inbound built on it has: its type, its rule, its id, its webhook and its match.
// Embed it in a struct to write an inbound without implementing the whole interface.
type InboundBase struct {
	// InboundType is the kind of event source, such as "mattermost.posts", and the default id.
	InboundType string
	// Rule is which session each event reaches.
	Rule SessionRule
	// InboundID is the inbound's id, or "" for its default.
	InboundID string
	// Webhook is the Triggers webhook the events come from.
	Webhook Webhook
	// Match is the jmespath condition on the webhook's events that this inbound takes.
	Match string
	// bound is the inbound that embeds the base, set with Bind.
	bound Inbound
}

// Type implements Inbound.
func (b *InboundBase) Type() string { return b.InboundType }

// Session implements Inbound.
func (b *InboundBase) Session() SessionRule { return b.Rule }

// ID implements Inbound.
func (b *InboundBase) ID() string { return b.InboundID }

// Subscription implements Inbound: the events of Webhook that Match selects.
func (b *InboundBase) Subscription() Subscription {
	return Subscription{Webhook: b.Webhook, Match: b.Match}
}

// Receive implements Inbound by dropping every event; an inbound that embeds InboundBase overrides it.
func (b *InboundBase) Receive(InboundContext, InboundEvent) error { return nil }

// Fields implements Inbound with the base's own fields; an inbound with fields of its own overrides it.
func (b *InboundBase) Fields() (map[string]json.RawMessage, error) { return fieldsOf(b) }

// ForAgent implements Inbound: the inbound that embeds the base when it bound itself with Bind, else the base.
// An inbound whose fields depend on the agent overrides it, as the GitHub built-ins do.
func (b *InboundBase) ForAgent(string) Inbound {
	if b.bound != nil {
		return b.bound
	}
	return b
}

// Bind sets the inbound that embeds the base, which ForAgent then returns instead of the base alone. Call it in the
// constructor of an inbound that embeds InboundBase.
func (b *InboundBase) Bind(self Inbound) { b.bound = self }

// Instructions implements Inbound.
func (b *InboundBase) Instructions() map[string]string { return nil }

// fieldsOf marshals a struct into the JSON fields a session stores.
func fieldsOf(v any) (map[string]json.RawMessage, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	return fields, nil
}

// Literal returns value as a jmespath literal, to compare an event's field with in a Match (Python literal()).
// Never quote a value yourself: a value with a quote in it can rewrite the condition so that it matches every
// event of the webhook. The literal is the value as a JSON string between backticks, which matches the exact
// string whatever characters it has.
func Literal(value string) string {
	// A JSON string has no raw backtick once written as \u0060, so the literal ends where it should.
	encoded, _ := json.Marshal(value)
	return "`" + strings.ReplaceAll(string(encoded), "`", `\u0060`) + "`"
}

// InboundID is the inbound's id: ID, or its default (Type for an inbound the agent declares, and Type with a hash
// of its fields for a session's own) (Python Inbound.inbound_id).
func InboundID(inbound Inbound) (string, error) {
	if _, own := inbound.Session().(ThisSession); own {
		return SessionInboundID(inbound)
	}
	if id := inbound.ID(); id != "" {
		return id, nil
	}
	return inbound.Type(), nil
}

// SessionInboundID is the id of a session's own inbound: ID, or Type, '#' and 8 hex characters of a hash of the
// other fields (Python session_inbound_id). The class path is not hashed, so moving the class keeps the id.
func SessionInboundID(inbound Inbound) (string, error) {
	if id := inbound.ID(); id != "" {
		return id, nil
	}
	fields, err := hashedFields(inbound)
	if err != nil {
		return "", err
	}
	return hashedID(inbound.Type(), fields, InboundIDMaxLength), nil
}

// hashedFields are the fields a default id hashes: all but the id and the top-level ones left at their default
// (Python hashed_fields), so adding a top-level field with a default keeps the ids. A field at its default is one
// whose JSON is its type's zero value: null, "", false, 0, an empty list or an empty object.
func hashedFields(inbound Inbound) (map[string]any, error) {
	fields, err := inbound.Fields()
	if err != nil {
		return nil, err
	}
	hashed := map[string]any{}
	for name, value := range fields {
		if name == "id" || isZeroJSON(value) {
			continue
		}
		var decoded any
		if err := json.Unmarshal(value, &decoded); err != nil {
			return nil, err
		}
		hashed[name] = decoded
	}
	return hashed, nil
}

// isZeroJSON reports whether a field's JSON is its type's zero value.
func isZeroJSON(value json.RawMessage) bool {
	text := strings.TrimSpace(string(value))
	switch text {
	case "", "null", `""`, "false", "0", "[]", "{}":
		return true
	}
	return false
}

// hashedID is kind, '#' and 8 hex characters of a SHA-256 of the kind and fields, as canonical JSON, the kind cut
// so that the id is at most maxLength characters (Python hashed_id).
func hashedID(kind string, fields map[string]any, maxLength int) string {
	canonical, _ := json.Marshal([]any{kind, fields})
	digest := sha256Hex(canonical)[:8]
	if cut := maxLength - 9; len(kind) > cut {
		kind = kind[:cut]
	}
	return kind + "#" + digest
}

// sha256Hex is the hex SHA-256 of data.
func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// checkInbound validates an inbound's declaration: its type, its rule, its id and its subscription's match.
func checkInbound(inbound Inbound) error {
	kind := inbound.Type()
	if kind == "" || len(kind) > InboundIDMaxLength || !inboundIDPattern.MatchString(kind) {
		return fmt.Errorf("inbound type must be a string of letters, digits and '_.:-', starting with a letter or "+
			"a digit, at most %d characters, such as 'mattermost.posts'; got %s", InboundIDMaxLength, pyfmt.Repr(kind))
	}
	if inbound.Session() == nil {
		return fmt.Errorf("inbound %s sets no session rule", pyfmt.Repr(kind))
	}
	if id := inbound.ID(); id != "" {
		_, own := inbound.Session().(ThisSession)
		if own {
			if len(id) > InboundIDMaxLength || !sessionInboundIDPattern.MatchString(id) {
				return fmt.Errorf("an inbound the agent declares takes an id of letters, digits and '_.:-', not %s: "+
					"'#' is only for a session's own inbound, with channels.ThisSessionRule()", pyfmt.Repr(id))
			}
		} else if len(id) > InboundIDMaxLength || !inboundIDPattern.MatchString(id) {
			return fmt.Errorf("an inbound the agent declares takes an id of letters, digits and '_.:-', not %s: "+
				"'#' is only for a session's own inbound, with channels.ThisSessionRule()", pyfmt.Repr(id))
		}
	}
	return checkExpression(inbound.Subscription().Match)
}

// ClassInbound is what a session stores of an inbound, and the worker rebuilds it from: its class path and fields
// (Python ClassInbound).
type ClassInbound struct {
	ClassPath string                     `json:"class_path"`
	Fields    map[string]json.RawMessage `json:"fields"`
}

// ClassOutbound is what a session stores of an outbound (Python ClassOutbound).
type ClassOutbound struct {
	ClassPath string                     `json:"class_path"`
	Fields    map[string]json.RawMessage `json:"fields"`
}
