package channels

import (
	"context"
	"sync"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels"
)

// The testing hub (Python vibe_agents.sdk.channels_testing): delivers mock events to an in-process agent's
// inbounds. An in-process agent has no Triggers and no controller, so it never receives a real event; the hub stands
// in for both. For each event, it picks the inbounds whose match selects it, and the session each one reaches, with
// the shared routing module that the controller's router imports. It keeps its own routing table and dedup. Then it
// runs the inbound's real handler and sends the prompt to an in-process session, which starts a turn or joins the
// running one.

// DeliveryOutcome is what became of one event, for one inbound (Python DeliveryOutcome).
type DeliveryOutcome string

// The delivery outcomes.
const (
	// OutcomeStarted: the handler sent a prompt, in a new session.
	OutcomeStarted DeliveryOutcome = "started"
	// OutcomeContinued: the handler sent a prompt, in the session that holds the event's key, or that holds the
	// inbound as its own.
	OutcomeContinued DeliveryOutcome = "continued"
	// OutcomeDroppedNoSession: the rule creates no session and no session holds the key.
	OutcomeDroppedNoSession DeliveryOutcome = "dropped_no_session"
	// OutcomeDroppedByHandler: the handler returned without sending a prompt, or left a state too large to save, or
	// sent a prompt too large for a session.
	OutcomeDroppedByHandler DeliveryOutcome = "dropped_by_handler"
	// OutcomeNoMatch: no inbound's webhook and match select the event, or its session key has no usable value.
	OutcomeNoMatch DeliveryOutcome = "no_match"
	// OutcomeDuplicate: the session already handled this inbound's event with this dedup key.
	OutcomeDuplicate DeliveryOutcome = "duplicate"
	// OutcomeInboundRemoved: the event matches an inbound of a session's own that the session removed.
	OutcomeInboundRemoved DeliveryOutcome = "inbound_removed"
)

// Delivery is what became of one event, for one inbound it reached (Python Delivery). Deliver returns one per
// inbound.
type Delivery struct {
	// Outcome is what became of the event.
	Outcome DeliveryOutcome
	// InboundID is the id of the inbound the event reached, or "" when it matched no inbound.
	InboundID string
	// SessionID is the session the event reached, or "" when it reached none.
	SessionID string
	// Key is the event's session key, for a per rule; "" for a session's own inbound.
	Key string
	// Prompt is the prompt the handler sent, or "" when it sent none.
	Prompt string
	// Context is the context the handler sent with the prompt, as the model reads it, or "".
	Context string
	// Merged reports whether the prompt joined a turn another event of this delivery started.
	Merged bool
}

// hubSession is a session the hub started or that was started for it, with the state its handlers share.
type hubSession struct {
	handle   *agents.Session
	state    map[string]any
	inbounds *LocalSessionInbounds
	// key is the routing key the session holds, or "" for a new_session rule.
	key string
}

// Hub delivers mock events to an in-process agent's inbounds.
type Hub struct {
	mu       sync.Mutex
	agent    *agents.Agent
	channels *channels.Channels
	sessions map[string]*hubSession
	routes   map[string]channels.RouteState
	// startedBy is called with each session the hub's agent starts, so the hub knows it.
	onStarted func(sessionID string)
}

// NewHub returns the hub of agent, which delivers events to the inbounds of declared (Python hub(agent)). Pass the
// same Channels the agent was declared with.
func NewHub(agent *agents.Agent, declared *channels.Channels) (*Hub, error) {
	if declared == nil {
		return nil, agents.NewSdkError("the agent declares no channels: pass agents.WithChannels to agents.New")
	}
	channels.FreezeRegistry()
	return &Hub{agent: agent, channels: declared.ForAgent(agent.Name()), sessions: map[string]*hubSession{},
		routes: map[string]channels.RouteState{}}, nil
}

// Agent is the agent the hub delivers to.
func (h *Hub) Agent() *agents.Agent { return h.agent }

// Session is the hub's handle of the session sessionID, or nil when the hub knows no such session.
func (h *Hub) Session(sessionID string) *agents.Session {
	h.mu.Lock()
	defer h.mu.Unlock()
	if s, ok := h.sessions[sessionID]; ok {
		return s.handle
	}
	return nil
}

// Inbounds is the ids of the inbounds the session sessionID holds, or nil when the hub knows no such session.
func (h *Hub) Inbounds(sessionID string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	s, ok := h.sessions[sessionID]
	if !ok {
		return nil
	}
	return s.inbounds.list()
}

// StartSession starts a session of the hub's agent holding the inbounds of declared, as if a tool had added each
// (Python hub.agent.start_session(channels=...)). The hub then knows the session, and routes the events of its own
// inbounds to it.
func (h *Hub) StartSession(ctx context.Context, declared *channels.Channels) (*agents.Session, error) {
	start, err := agents.SessionChannelsOf(declared)
	if err != nil {
		return nil, err
	}
	handle, err := h.agent.StartSession(ctx, agents.WithSessionChannels(declared))
	if err != nil {
		return nil, err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	session := &hubSession{handle: handle, state: map[string]any{}, inbounds: NewLocalSessionInbounds(h.agent.Name())}
	for _, form := range start.Forms {
		if _, err := session.inbounds.add(channels.ClassInbound(form)); err != nil {
			return nil, err
		}
	}
	h.sessions[handle.ID()] = session
	return handle, nil
}

// Started is called with each session the hub's agent starts, so the hub knows it and keeps its own inbounds past
// the session's end. The agent's OnLocalSessionStarted hook calls it.
func (h *Hub) Started(sessionID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.sessions[sessionID]; !ok {
		handle, err := h.agent.Session(sessionID)
		if err != nil {
			return
		}
		h.sessions[sessionID] = &hubSession{handle: handle, state: map[string]any{},
			inbounds: NewLocalSessionInbounds(h.agent.Name())}
	}
}

// Deliver delivers event to the agent's inbounds and returns what became of it, one Delivery per inbound it reached
// (Python Hub.deliver). It raises the handler's error when a handler failed on every attempt, as a served agent
// fails the delivery.
func (h *Hub) Deliver(ctx context.Context, event channels.WebhookEvent) ([]Delivery, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var deliveries []Delivery
	var firstErr error
	for _, inbound := range h.channels.Inbounds {
		wire := h.wireOf(inbound)
		if !channels.InboundFires(wire.Match, event.Provider, event.EventType, event.Body) ||
			(event.WebhookID != "" && wire.WebhookID != event.WebhookID) {
			continue
		}
		delivery, err := h.deliverTo(ctx, inbound, wire, event)
		if err != nil && firstErr == nil {
			firstErr = err
		}
		deliveries = append(deliveries, delivery)
	}
	// A session's own inbounds get the event after the agent's declared ones, each in the session that holds them.
	for _, session := range h.orderedSessions() {
		for _, own := range session.inbounds.Own() {
			s := own.Subscription()
			if !channels.InboundFires(s.Match, event.Provider, event.EventType, event.Body) ||
				(event.WebhookID != "" && s.Webhook.ID != event.WebhookID) {
				continue
			}
			delivery, err := h.deliverOwn(ctx, session, own, event)
			if err != nil && firstErr == nil {
				firstErr = err
			}
			deliveries = append(deliveries, delivery)
		}
	}
	if len(deliveries) == 0 {
		return []Delivery{{Outcome: OutcomeNoMatch}}, firstErr
	}
	return deliveries, firstErr
}

// wireOf is the inbound as the router reads it.
func (h *Hub) wireOf(inbound channels.Inbound) channels.InboundRef {
	id, _ := channels.InboundID(inbound)
	s := inbound.Subscription()
	return channels.InboundRef{ID: id, WebhookID: s.Webhook.ID, Match: s.Match, Rule: inbound.Session()}
}

// orderedSessions is the hub's sessions in the order it learned of them.
func (h *Hub) orderedSessions() []*hubSession {
	ordered := make([]*hubSession, 0, len(h.sessions))
	for _, s := range h.sessions {
		ordered = append(ordered, s)
	}
	return ordered
}

// deliverTo routes the event for one declared inbound and delivers it.
func (h *Hub) deliverTo(ctx context.Context, inbound channels.Inbound, wire channels.InboundRef,
	event channels.WebhookEvent) (Delivery, error) {
	id, _ := channels.InboundID(inbound)
	route, err := channels.RouteOf(wire.Rule, event.EventType, event.Body, h.stateOf)
	if err != nil {
		return Delivery{Outcome: OutcomeNoMatch, InboundID: id}, nil
	}
	switch route.Decision {
	case channels.RouteDrop:
		return Delivery{Outcome: OutcomeDroppedNoSession, InboundID: id, Key: route.Key}, nil
	case channels.RouteOpen, channels.RouteReplace:
		return h.start(ctx, inbound, id, event, route.Key)
	default:
		session := h.sessionHolding(route.Key)
		if session == nil {
			return Delivery{Outcome: OutcomeDroppedNoSession, InboundID: id, Key: route.Key}, nil
		}
		return h.continueIn(ctx, session, inbound, id, event, route.Key)
	}
}

// deliverOwn delivers the event to a session's own inbound, in that session only.
func (h *Hub) deliverOwn(ctx context.Context, session *hubSession, own channels.Inbound,
	event channels.WebhookEvent) (Delivery, error) {
	id, _ := channels.InboundID(own)
	if session.inbounds.Handled(id, event.DedupKey) {
		return Delivery{Outcome: OutcomeDuplicate, InboundID: id, SessionID: session.handle.ID()}, nil
	}
	outcome, err := RunHandler(ctx, own, channels.InboundEvent{EventType: event.EventType, DedupKey: event.DedupKey,
		Body: event.Body}, session.state, false)
	if err != nil {
		return Delivery{Outcome: OutcomeDroppedByHandler, InboundID: id, SessionID: session.handle.ID()}, err
	}
	applied, state, err := Apply(ctx, session.handle, id, event.DedupKey, outcome, session.state)
	session.state = state
	session.inbounds.MarkHandled(id, event.DedupKey)
	delivery := h.deliveryOf(applied, id, session.handle.ID(), "", outcome)
	if delivery.Outcome == OutcomeStarted {
		// A session's own inbound only continues its session: it never starts one.
		delivery.Outcome = OutcomeContinued
	}
	return delivery, err
}

// start opens a session for the event and delivers it there.
func (h *Hub) start(ctx context.Context, inbound channels.Inbound, id string, event channels.WebhookEvent,
	key string) (Delivery, error) {
	session, err := h.openSession(ctx, key)
	if err != nil {
		return Delivery{Outcome: OutcomeDroppedNoSession, InboundID: id, Key: key}, err
	}
	if session.inbounds.Handled(id, event.DedupKey) {
		return Delivery{Outcome: OutcomeDuplicate, InboundID: id, SessionID: session.handle.ID(), Key: key}, nil
	}
	outcome, err := RunHandler(ctx, inbound, channels.InboundEvent{EventType: event.EventType,
		DedupKey: event.DedupKey, Body: event.Body}, session.state, true)
	if err != nil {
		h.endSession(session, key)
		return Delivery{Outcome: OutcomeDroppedByHandler, InboundID: id, Key: key}, err
	}
	if outcome.Prompt == "" || TooLarge(outcome) != "" {
		// A session started for an event whose handler dropped it ends at once.
		h.endSession(session, key)
		return Delivery{Outcome: OutcomeDroppedByHandler, InboundID: id, Key: key, Prompt: outcome.Prompt,
			Context: outcome.Context}, nil
	}
	applied, state, err := Apply(ctx, session.handle, id, event.DedupKey, outcome, session.state)
	session.state = state
	if err != nil {
		h.endSession(session, key)
		return Delivery{Outcome: OutcomeDroppedByHandler, InboundID: id, Key: key}, err
	}
	if applied.Turn == nil {
		h.endSession(session, key)
		return Delivery{Outcome: OutcomeDroppedByHandler, InboundID: id, Key: key, Prompt: outcome.Prompt,
			Context: outcome.Context}, nil
	}
	session.inbounds.SetOrigin(id)
	session.inbounds.MarkHandled(id, event.DedupKey)
	h.routes[key] = channels.RouteHeld
	delivery := h.deliveryOf(applied, id, session.handle.ID(), key, outcome)
	if delivery.Outcome == OutcomeContinued {
		delivery.Outcome = OutcomeStarted
	}
	return delivery, nil
}

// continueIn delivers the event to the session that holds its key.
func (h *Hub) continueIn(ctx context.Context, session *hubSession, inbound channels.Inbound, id string,
	event channels.WebhookEvent, key string) (Delivery, error) {
	if session.inbounds.Handled(id, event.DedupKey) {
		return Delivery{Outcome: OutcomeDuplicate, InboundID: id, SessionID: session.handle.ID(), Key: key}, nil
	}
	outcome, err := RunHandler(ctx, inbound, channels.InboundEvent{EventType: event.EventType,
		DedupKey: event.DedupKey, Body: event.Body}, session.state, false)
	if err != nil {
		return Delivery{Outcome: OutcomeDroppedByHandler, InboundID: id, SessionID: session.handle.ID(),
			Key: key}, err
	}
	applied, state, err := Apply(ctx, session.handle, id, event.DedupKey, outcome, session.state)
	session.state = state
	session.inbounds.MarkHandled(id, event.DedupKey)
	return h.deliveryOf(applied, id, session.handle.ID(), key, outcome), err
}

// deliveryOf is the Delivery of an applied outcome.
func (h *Hub) deliveryOf(applied Applied, inboundID, sessionID, key string, outcome InboundOutcome) Delivery {
	delivery := Delivery{InboundID: inboundID, SessionID: sessionID, Key: key, Prompt: outcome.Prompt,
		Context: outcome.Context}
	switch {
	case applied.Turn != nil && key != "" && h.routes[key] == channels.RouteHeld && applied.Turn.Started() != nil && !*applied.Turn.Started():
		delivery.Outcome = OutcomeContinued
		delivery.Merged = true
	case applied.Turn != nil && key != "" && h.routes[key] == channels.RouteHeld:
		delivery.Outcome = OutcomeContinued
	case applied.Turn != nil:
		delivery.Outcome = OutcomeStarted
	default:
		delivery.Outcome = OutcomeDroppedByHandler
	}
	return delivery
}

// openSession starts a session for the event, or reuses the one that holds key.
func (h *Hub) openSession(ctx context.Context, key string) (*hubSession, error) {
	if session := h.sessionHolding(key); session != nil {
		return session, nil
	}
	handle, err := h.agent.StartSession(ctx)
	if err != nil {
		return nil, err
	}
	session := &hubSession{handle: handle, state: map[string]any{}, inbounds: NewLocalSessionInbounds(h.agent.Name()),
		key: key}
	h.sessions[handle.ID()] = session
	if key != "" {
		h.routes[key] = channels.RouteHeld
	}
	return session, nil
}

// endSession ends the session that held key, so the key's next event finds the key ended.
func (h *Hub) endSession(session *hubSession, key string) {
	_ = session.handle.Cancel(context.Background())
	if key != "" {
		h.routes[key] = channels.RouteEnded
	}
}

// sessionHolding is the live session that holds key, or nil.
func (h *Hub) sessionHolding(key string) *hubSession {
	if h.routes[key] != channels.RouteHeld {
		return nil
	}
	for _, session := range h.sessions {
		if session.key == key {
			return session
		}
	}
	return nil
}

// stateOf reads the routing table for a key.
func (h *Hub) stateOf(key string) channels.RouteState {
	if state, ok := h.routes[key]; ok {
		return state
	}
	return channels.RouteAbsent
}

// Close cancels the sessions the hub started.
func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, session := range h.sessions {
		_ = session.handle.Cancel(context.Background())
	}
}
