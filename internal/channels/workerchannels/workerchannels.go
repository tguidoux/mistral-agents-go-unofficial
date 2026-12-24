// Package workerchannels adapts an agent's channels (agents/experimental/channels) to the worker's seams
// (internal/app/worker): worker.InboundRouter and worker.InboundHandlers run the handlers of the agent's inbounds on
// the events its Sessions and mailboxes receive (Python sdk.app.worker.inbound_handlers), and worker.OutboundSink
// routes a Session's events to its outbounds (Python session_outbounds).
//
// Python 1.2.1 sends a Session's events to no outbound: Agent() refuses declared outbounds as unsupported, and its
// worker never dispatches to one. The sink here therefore dispatches only to the outbounds the agent declares, which
// agents.New refuses today, so it receives events and sends nothing, exactly as Python does.
package workerchannels

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/worker"
	internalchannels "github.com/tguidoux/mistral-agents-go-unofficial/internal/channels"
)

// Inbounds runs the handlers of one agent's inbounds (Python the inbound registry of one Workflow).
type Inbounds struct {
	inbounds map[string]channels.Inbound
	ids      []string
}

// NewInbounds keeps the inbounds of agent, as the agent registered as agentName declares them (Python
// register_inbounds with Channels._for_agent). An agent with no channels holds no inbound.
func NewInbounds(agent *agents.Agent, agentName string) (*Inbounds, error) {
	held := &Inbounds{inbounds: map[string]channels.Inbound{}}
	if agent == nil || agent.Channels() == nil {
		return held, nil
	}
	declared, ok := agent.Channels().(*channels.Channels)
	if !ok {
		return nil, fmt.Errorf("the agent's channels are a %T, not an experimental channels.Channels", agent.Channels())
	}
	for _, inbound := range declared.ForAgent(agentName).Inbounds {
		id, err := channels.InboundID(inbound)
		if err != nil {
			return nil, err
		}
		held.inbounds[id] = inbound
		held.ids = append(held.ids, id)
	}
	slices.Sort(held.ids)
	return held, nil
}

// InboundIDs are the ids of the agent's inbounds, sorted (Python declared_inbound_ids_activity).
func (i *Inbounds) InboundIDs() []string { return slices.Clone(i.ids) }

// HoldsInbound reports whether the agent declares the inbound id.
func (i *Inbounds) HoldsInbound(id string) bool {
	_, ok := i.inbounds[id]
	return ok
}

// run runs the inbound's handler on one event (Python run_inbound_handler_activity). It returns an
// *worker.InboundEventRefusedError for a failure no retry fixes.
func (i *Inbounds) run(ctx context.Context, inboundID string, event channels.InboundEvent, state map[string]any,
	startsSession bool) (internalchannels.InboundOutcome, bool, error) {
	inbound, ok := i.inbounds[inboundID]
	if !ok {
		return internalchannels.InboundOutcome{}, false, &worker.InboundEventRefusedError{Message: fmt.Sprintf(
			"This worker has no inbound '%s'", inboundID)}
	}
	if per, ok := inbound.Session().(channels.PerSession); ok && startsSession && !per.Create {
		// The router starts a Session only for a rule that creates one: this event reached a Session whose opening
		// event was dropped. Drop it, as the router does when no Session holds the key.
		return internalchannels.InboundOutcome{}, false, nil
	}
	outcome, err := internalchannels.RunInboundHandlerOnEvent(ctx, inbound, event, state, startsSession)
	var refused *internalchannels.InboundHandlerError
	if errors.As(err, &refused) {
		return internalchannels.InboundOutcome{}, false, &worker.InboundEventRefusedError{Message: fmt.Sprintf(
			"Inbound '%s' refused the event: %s", inboundID, refused.Message)}
	}
	if err != nil {
		return internalchannels.InboundOutcome{}, false, err
	}
	return outcome, true, nil
}

// RunHandler runs a mailbox's handler (worker.InboundHandlers).
func (i *Inbounds) RunHandler(ctx context.Context, request worker.InboundHandlerRequest) (worker.InboundHandlerOutcome, error) {
	event := channels.InboundEvent{DedupKey: request.Delivery.DedupKey, Body: request.Delivery.Body}
	if request.Delivery.EventType != nil {
		event.EventType = *request.Delivery.EventType
	}
	outcome, _, err := i.run(ctx, request.Delivery.InboundID, event, request.State, request.StartsSession)
	if err != nil {
		return worker.InboundHandlerOutcome{}, err
	}
	var result worker.InboundHandlerOutcome
	if outcome.Prompt != "" {
		result.Prompt = &outcome.Prompt
	}
	if outcome.Context != "" {
		result.Context = &outcome.Context
	}
	result.State = outcome.State
	return result, nil
}

// Receive runs a served Session's handler (worker.InboundRouter): the prompt it sent reaches session, and the
// state it left replaces session.State.
func (i *Inbounds) Receive(ctx context.Context, inboundID string, event worker.InboundEvent, session *worker.InboundSession) error {
	outcome, _, err := i.run(ctx, inboundID, channels.InboundEvent{EventType: event.EventType, DedupKey: event.DedupKey,
		Body: event.Body}, session.State, session.StartsSession)
	if err != nil {
		return err
	}
	if outcome.State != nil {
		clear(session.State)
		maps.Copy(session.State, outcome.State)
	}
	if outcome.Prompt == "" {
		return nil
	}
	if outcome.Context != "" {
		return session.SendMessage(outcome.Prompt, outcome.Context)
	}
	return session.SendMessage(outcome.Prompt)
}

// Outbounds routes each Session's events to the outbounds the agent declares (worker.OutboundSink). Each Session gets
// its own set, so each outbound keeps its state per Session.
type Outbounds struct {
	mu       sync.Mutex
	declared []channels.Outbound
	sessions map[string]*internalchannels.OutboundSet
}

// NewOutbounds keeps the outbounds agent declares; none for an agent without channels.
func NewOutbounds(agent *agents.Agent) *Outbounds {
	outbounds := &Outbounds{sessions: map[string]*internalchannels.OutboundSet{}}
	if agent == nil {
		return outbounds
	}
	if declared, ok := agent.Channels().(*channels.Channels); ok && declared != nil {
		outbounds.declared = declared.Outbounds
	}
	return outbounds
}

// OnEvent routes one Session event to the Session's outbounds. An event the SDK cannot read reaches none.
func (o *Outbounds) OnEvent(ctx context.Context, sessionID string, raw json.RawMessage) error {
	if len(o.declared) == 0 {
		return nil
	}
	event, err := agents.DecodeEvent(raw)
	if err != nil {
		return nil
	}
	o.mu.Lock()
	set := o.sessions[sessionID]
	if set == nil {
		set = internalchannels.NewOutboundSet(sessionID, o.declared)
		o.sessions[sessionID] = set
	}
	o.mu.Unlock()
	return set.Dispatch(ctx, event)
}

// Forget drops a Session's outbound state once it ends.
func (o *Outbounds) Forget(sessionID string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.sessions, sessionID)
}

var (
	_ worker.InboundRouter   = (*Inbounds)(nil)
	_ worker.InboundHandlers = (*Inbounds)(nil)
	_ worker.OutboundSink    = (*Outbounds)(nil)
)
