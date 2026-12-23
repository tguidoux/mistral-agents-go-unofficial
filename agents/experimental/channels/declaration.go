package channels

import (
	"encoding/json"
	"fmt"

	"github.com/tguidoux/mistralai-agents-go/agents"
)

// Channels is where events come from, inbounds, and where a session's events go, outbounds (Python Channels). Pass
// it to agents.New with agents.WithChannels, with inbounds whose rule is Per or NewSession. Every session of the
// agent starts with its outbounds, at most 10 with distinct ids. For now agents.New checks the outbounds, then
// refuses them as unsupported: this SDK does not send a session's events to them yet.
type Channels struct {
	// Inbounds are the agent's inbounds, with distinct ids. An event that several of them match reaches each of
	// them, in a session of its own rule.
	Inbounds []Inbound
	// Outbounds are the outbounds every session starts with, at most 10, with distinct ids.
	Outbounds []Outbound
}

// New returns the channels of inbounds and outbounds (Python Channels(inbounds=..., outbounds=...)). It calls each
// inbound's Subscription now, so a broken one fails where the inbounds are written, and checks the outbounds.
func New(inbounds []Inbound, outbounds []Outbound) (*Channels, error) {
	c := &Channels{Inbounds: inbounds, Outbounds: outbounds}
	for _, inbound := range inbounds {
		if inbound == nil {
			return nil, agents.NewSdkError("Agent channels= inbounds must not hold nil")
		}
		if err := checkInbound(inbound); err != nil {
			return nil, agents.NewSdkError(err.Error())
		}
	}
	if len(outbounds) > 0 {
		if err := CheckOutboundList(outbounds); err != nil {
			return nil, err
		}
		for _, outbound := range outbounds {
			if outbound == nil {
				return nil, agents.NewSdkError("Agent channels= outbounds must not hold nil")
			}
			if err := checkOutbound(outbound); err != nil {
				return nil, agents.NewSdkError(err.Error())
			}
		}
	}
	return c, nil
}

// ForAgent is these channels as the agent named agentName declares them: each inbound as Inbound.ForAgent returns
// it (Python Channels._for_agent).
func (c *Channels) ForAgent(agentName string) *Channels {
	if c == nil {
		return nil
	}
	bound := make([]Inbound, len(c.Inbounds))
	changed := false
	for i, inbound := range c.Inbounds {
		bound[i] = inbound.ForAgent(agentName)
		if bound[i] != inbound {
			changed = true
		}
	}
	if !changed {
		return c
	}
	return &Channels{Inbounds: bound, Outbounds: c.Outbounds}
}

// Instructions are the standing instructions of every inbound, by key (Python Channels._instructions).
func (c *Channels) Instructions() map[string]string {
	instructions := map[string]string{}
	for _, inbound := range c.Inbounds {
		for key, content := range inbound.Instructions() {
			instructions[key] = content
		}
	}
	return instructions
}

// InboundInput is the registration entry of one inbound (Python agents_client.api_models.InboundInput).
type InboundInput struct {
	ID        string          `json:"id"`
	WebhookID string          `json:"webhook_id"`
	Match     string          `json:"match"`
	Session   json.RawMessage `json:"session"`
}

// ToInput is the declaration the registration sends, or nil when there is no inbound (Python Channels._to_input).
// It raises an SdkError when an inbound's rule is ThisSession, which an agent cannot declare.
func (c *Channels) ToInput() ([]InboundInput, error) {
	if len(c.Inbounds) == 0 {
		return nil, nil
	}
	inputs := make([]InboundInput, 0, len(c.Inbounds))
	for _, inbound := range c.Inbounds {
		if _, own := inbound.Session().(ThisSession); own {
			return nil, agents.NewSdkError(fmt.Sprintf("Agent channels= takes inbounds that start or continue "+
				"sessions, with channels.Per(...) or channels.NewSessionRule(), but %T has "+
				"channels.ThisSessionRule(): a session adds such an inbound with ctx.session.channels.inbounds.add(...)",
				inbound))
		}
		id, err := InboundID(inbound)
		if err != nil {
			return nil, err
		}
		session, err := ruleInput(inbound.Session())
		if err != nil {
			return nil, err
		}
		inputs = append(inputs, InboundInput{ID: id, WebhookID: inbound.Subscription().Webhook.ID,
			Match: inbound.Subscription().Match, Session: session})
	}
	return inputs, nil
}

// ruleInput is the rule as the registration sends it.
func ruleInput(rule SessionRule) (json.RawMessage, error) {
	switch r := rule.(type) {
	case PerSession:
		return json.Marshal(map[string]any{"rule": "per", "key": r.Key.Expression, "create": r.Create})
	case NewSession:
		return json.Marshal(map[string]any{"rule": "new_session"})
	case ThisSession:
		return json.Marshal(map[string]any{"rule": "session"})
	}
	return nil, agents.NewSdkError(fmt.Sprintf("unknown session rule %T", rule))
}

// ToSessionForms is the inbounds a session starts with, as the start request carries them: each a session's own
// inbound, of a class in the registry, with ids distinct within the list (Python Channels._to_session_forms).
func (c *Channels) ToSessionForms() ([]ClassInbound, error) {
	forms := make([]ClassInbound, 0, len(c.Inbounds))
	seen := map[string]bool{}
	size := 0
	for _, inbound := range c.Inbounds {
		form, err := WorkerForm(inbound)
		if err != nil {
			return nil, err
		}
		id, err := InboundID(inbound)
		if err != nil {
			return nil, err
		}
		if seen[id] {
			return nil, NewInboundError(CodeIDConflict, fmt.Sprintf("Two of the session's inbounds have the id %s: "+
				"give each its own id.", pyRepr(id)), id)
		}
		seen[id] = true
		dumped, err := json.Marshal(form)
		if err != nil {
			return nil, err
		}
		size += len(dumped)
		forms = append(forms, form)
	}
	if size > SessionStartInboundsMaxBytes {
		return nil, NewInboundError(CodeTooLarge, fmt.Sprintf("The session's inbounds are over %d KiB of JSON "+
			"together: start it with fewer, or add the others from a tool.", SessionStartInboundsMaxBytes/1024), "")
	}
	return forms, nil
}

// ToSessionOutboundForms is the outbounds as a session stores them: at most SessionOutboundsMax with distinct ids,
// each of a class in the registry (Python Channels._to_session_outbound_forms).
func (c *Channels) ToSessionOutboundForms() ([]ClassOutbound, error) {
	if err := CheckOutboundList(c.Outbounds); err != nil {
		return nil, err
	}
	forms := make([]ClassOutbound, 0, len(c.Outbounds))
	for _, outbound := range c.Outbounds {
		form, err := OutboundWorkerForm(outbound)
		if err != nil {
			return nil, err
		}
		forms = append(forms, form)
	}
	return forms, nil
}
