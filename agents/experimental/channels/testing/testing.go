// Package testing delivers mock events to an in-process agent's inbounds (Python
// mistralai.agents.experimental.channels.testing): the hub and the deliveries it returns.
//
// An in-process agent has no Triggers and no controller, so it never receives a real event. The hub stands in for
// both: for each event, it picks the inbounds whose match selects it, and the session each one reaches, then runs
// the inbound's real handler and sends the prompt to an in-process session.
//
// Experimental: a minor release may change this package.
package testing

import (
	"context"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels"
	hub "github.com/tguidoux/mistral-agents-go-unofficial/internal/channels"
)

// Delivery is what became of one event, for one inbound it reached (Python channels.testing.Delivery).
type Delivery = hub.Delivery

// DeliveryOutcome is what became of one event, for one inbound: started, continued, dropped_no_session,
// dropped_by_handler, no_match, duplicate or inbound_removed.
type DeliveryOutcome = hub.DeliveryOutcome

// The delivery outcomes.
const (
	Started          = hub.OutcomeStarted
	Continued        = hub.OutcomeContinued
	DroppedNoSession = hub.OutcomeDroppedNoSession
	DroppedByHandler = hub.OutcomeDroppedByHandler
	NoMatch          = hub.OutcomeNoMatch
	Duplicate        = hub.OutcomeDuplicate
	InboundRemoved   = hub.OutcomeInboundRemoved
)

// Hub delivers mock events to an in-process agent's inbounds (Python channels.testing.Hub).
type Hub = hub.Hub

// NewHub returns the hub of agent, which delivers events to the inbounds of declared (Python hub(agent)). Pass the
// same Channels the agent was declared with.
func NewHub(agent *agents.Agent, declared *channels.Channels) (*Hub, error) {
	return hub.NewHub(agent, declared)
}

// Deliver delivers event to the agent's inbounds and returns what became of it, one Delivery per inbound it reached
// (Python Hub.deliver).
func Deliver(ctx context.Context, hub *Hub, event channels.WebhookEvent) ([]Delivery, error) {
	return hub.Deliver(ctx, event)
}
