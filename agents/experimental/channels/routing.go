package channels

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"

	jmespath "github.com/jmespath/go-jmespath"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// Where an inbound event goes: which of an agent's inbounds it reaches, and which session it reaches there
// (Python vibe_agents.channel_routing). It is written for two callers: the control plane's router in production,
// and the testing hub in-process, so that a test cannot pass on a rule the control plane would route differently.
// Every function here is pure and reads only wire types and the event, never authoring code.

// Event kinds that reach only a trigger whose filters name them, per webhook provider (Triggers'
// _OPT_IN_EVENT_TYPES). Triggers checks that the kind appears anywhere in the filters' text.
var optInEventTypes = map[string]map[string]bool{"slack": {"slash_command": true, "view_submission": true}}

// Event kinds a provider posts as a form, not JSON, per webhook provider (Triggers' _FORM_EVENT_TYPES).
var formEventTypes = map[string]map[string]bool{
	"slack": {"slash_command": true, "view_submission": true, "block_actions": true},
}

// DecodeBody is the object a Match and a key read from an event's raw bytes, as Triggers builds it before it
// evaluates filters: the decoded body, with event_type at its top level unless it has one. It returns false when
// they decode to no object (a form that is not UTF-8, or JSON that does not parse or is not an object), so no
// trigger fires on it (Python decode_body).
func DecodeBody(raw []byte, provider string, eventType string) (map[string]any, bool) {
	var decoded map[string]any
	var ok bool
	if isFormKind(provider, eventType) {
		decoded, ok = decodeForm(raw)
	} else {
		decoded, ok = decodeJSON(raw)
	}
	if !ok {
		return nil, false
	}
	return FilterableBody(decoded, eventType), true
}

func isOptInKind(provider, eventType string) bool {
	return optInEventTypes[provider][eventType]
}

func isFormKind(provider, eventType string) bool {
	return formEventTypes[provider][eventType]
}

// decodeForm decodes the kinds Slack posts as a form: a slash command is its flat fields, and an interaction the
// JSON object in its payload field. A repeated field keeps its last value, as in Triggers.
func decodeForm(raw []byte) (map[string]any, bool) {
	fields, err := url.ParseQuery(string(raw))
	if err != nil {
		return nil, false
	}
	if payload, ok := fields["payload"]; ok && len(payload) > 0 {
		return decodeJSON([]byte(payload[len(payload)-1]))
	}
	decoded := map[string]any{}
	for name, values := range fields {
		decoded[name] = values[len(values)-1]
	}
	return decoded, true
}

func decodeJSON(raw []byte) (map[string]any, bool) {
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, false
	}
	return decoded, true
}

// FilterableBody is the object a Match and a key read: the body, with event_type at its top level unless it has
// one already, as Triggers' build_filterable_event_data builds it. The caller's body is left unchanged
// (Python filterable_body).
func FilterableBody(body map[string]any, eventType string) map[string]any {
	data := make(map[string]any, len(body)+1)
	for key, value := range body {
		data[key] = value
	}
	if eventType != "" {
		if _, has := data["event_type"]; !has {
			data["event_type"] = eventType
		}
	}
	return data
}

// isOptedIn reports whether a trigger filtered by match may receive an event of this kind at all: Slack's slash
// commands and view submissions reach only a trigger whose filters name them, as text.
func isOptedIn(match, provider, eventType string) bool {
	if eventType == "" || !isOptInKind(provider, eventType) {
		return true
	}
	return strings.Contains(match, eventType)
}

// matchesFilter is Triggers' matches_filter: the expression's result as a truth value, so 0 does not match. An
// expression that fails on this event with a jmespath error does not match either.
func matchesFilter(match string, data map[string]any) bool {
	value, err := jmespath.Search(match, data)
	if err != nil {
		return false
	}
	return truthy(value)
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

// InboundFires reports whether the trigger of an inbound with this match fires on an event, as Triggers decides it
// (Python inbound_fires). Provider is the webhook's provider, as Triggers names it. A body that is not a JSON
// object fires no trigger.
func InboundFires(match string, provider, eventType string, body map[string]any) bool {
	if body == nil {
		return false
	}
	return isOptedIn(match, provider, eventType) && matchesFilter(match, FilterableBody(body, eventType))
}

// InboundRef is the wire form of a declared inbound a routing decision reads: its webhook, its match and its rule.
type InboundRef struct {
	ID        string
	WebhookID string
	Match     string
	Rule      SessionRule
}

// MatchingInbounds is the inbounds an event from webhookID reaches, in declaration order: each one whose trigger
// fires gets its own delivery (Python matching_inbounds).
func MatchingInbounds(inbounds []InboundRef, webhookID, provider, eventType string, body map[string]any) []InboundRef {
	var matched []InboundRef
	for _, inbound := range inbounds {
		if inbound.WebhookID == webhookID && InboundFires(inbound.Match, provider, eventType, body) {
			matched = append(matched, inbound)
		}
	}
	return matched
}

// InvalidRoutingKey is the error that the event gives the rule's key no value a session can be named by, so it
// reaches no session (Python InvalidRoutingKey).
type InvalidRoutingKey struct {
	Detail string
}

func (e *InvalidRoutingKey) Error() string { return e.Detail }

// RoutingKey is the value of a per rule's key for one event: a string, or a number in its JSON form (Python
// routing_key). A null, empty, boolean, non-finite or structured value, one longer than a routing key may be, one
// with a NUL character, an expression that fails on this event, or a body that is not a JSON object gives an
// *InvalidRoutingKey.
func RoutingKey(expression, eventType string, body map[string]any) (string, error) {
	if body == nil {
		return "", &InvalidRoutingKey{Detail: fmt.Sprintf("the routing key %s has no JSON object to read on this event",
			pyfmt.Repr(expression))}
	}
	value, err := jmespath.Search(expression, FilterableBody(body, eventType))
	if err != nil {
		return "", &InvalidRoutingKey{Detail: fmt.Sprintf("the routing key %s does not evaluate on this event: %v",
			pyfmt.Repr(expression), err)}
	}
	var key string
	switch v := value.(type) {
	case string:
		key = v
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return "", &InvalidRoutingKey{Detail: fmt.Sprintf("the routing key %s gives no finite number for this event",
				pyfmt.Repr(expression))}
		}
		key = numberJSON(v)
	default:
		return "", &InvalidRoutingKey{Detail: fmt.Sprintf("the routing key %s gives no string or number for this event",
			pyfmt.Repr(expression))}
	}
	if key == "" {
		return "", &InvalidRoutingKey{Detail: fmt.Sprintf("the routing key %s is empty for this event", pyfmt.Repr(expression))}
	}
	if len(key) > InboundRoutingKeyMaxLength {
		return "", &InvalidRoutingKey{Detail: fmt.Sprintf("the routing key %s is longer than %d characters for this event",
			pyfmt.Repr(expression), InboundRoutingKeyMaxLength)}
	}
	if strings.ContainsRune(key, 0) {
		return "", &InvalidRoutingKey{Detail: fmt.Sprintf("the routing key %s contains a NUL character for this event",
			pyfmt.Repr(expression))}
	}
	return key, nil
}

// numberJSON is a number in its JSON form, as Python's json.dumps writes it: an integer without a fraction.
func numberJSON(v float64) string {
	if v == math.Trunc(v) && math.Abs(v) < 1e15 {
		return strconv.FormatInt(int64(v), 10)
	}
	return strconv.FormatFloat(v, 'g', -1, 64)
}

// RouteState is what the routing table holds for an event's key (Python RouteState).
type RouteState string

// The route states.
const (
	// RouteAbsent: no session holds the key.
	RouteAbsent RouteState = "absent"
	// RouteHeld: a session holds the key and has not ended, or its start is in flight.
	RouteHeld RouteState = "held"
	// RouteEnded: the key's session has ended.
	RouteEnded RouteState = "ended"
)

// RouteDecision is what the router does with one event, for one inbound (Python RouteDecision).
type RouteDecision string

// The route decisions.
const (
	// RouteOpen starts a session for the event and, for a per rule, records it as the key's.
	RouteOpen RouteDecision = "open"
	// RouteContinue delivers the event to the session that holds its key.
	RouteContinue RouteDecision = "continue"
	// RouteReplace starts the key's next session: the key's session has ended.
	RouteReplace RouteDecision = "replace"
	// RouteDrop: the rule creates no session and no live session holds the key.
	RouteDrop RouteDecision = "drop"
)

// Decide is open, continue, replace or drop, for a per rule and the state of the event's key (Python decide).
func Decide(rule PerSession, state RouteState) RouteDecision {
	switch state {
	case RouteAbsent:
		if rule.Create {
			return RouteOpen
		}
		return RouteDrop
	case RouteHeld:
		// Held includes a start in flight, so a reply that beats its mention's start still reaches it.
		return RouteContinue
	case RouteEnded:
		if rule.Create {
			return RouteReplace
		}
		return RouteDrop
	}
	return RouteDrop
}

// Route is where one event goes, for one inbound (Python Route).
type Route struct {
	Decision RouteDecision
	// Key is the event's routing key, or "" for a new_session rule.
	Key string
}

// RouteOf is the decision for one event that reached an inbound with this rule: a new_session rule always opens, a
// per rule goes by RoutingKey and Decide. stateOf reads the routing table for a key; it is not called for a
// new_session rule, or for an event with no valid key (Python route).
func RouteOf(rule SessionRule, eventType string, body map[string]any, stateOf func(string) RouteState) (Route, error) {
	if _, isNew := rule.(NewSession); isNew {
		return Route{Decision: RouteOpen}, nil
	}
	per, ok := rule.(PerSession)
	if !ok {
		return Route{}, &InvalidRoutingKey{Detail: "the inbound's session rule is not one a router routes by"}
	}
	key, err := RoutingKey(per.Key.Expression, eventType, body)
	if err != nil {
		return Route{}, err
	}
	return Route{Decision: Decide(per, stateOf(key)), Key: key}, nil
}
