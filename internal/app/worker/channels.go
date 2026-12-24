package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// This file mirrors Python mistralai.vibe_agents.sdk.app.worker.inbound_handlers and session_inbound_sender: how
// an event of one of the agent's inbounds reaches the inbound's handler inside an activity, and how the prompt
// the handler sends reaches the Session.
//
// The inbounds and outbounds themselves live in the channels package (agents/experimental/channels), which this
// worker does not import: a host adapts them to the seams here. InboundRouter is that seam for inbounds. Until a
// host installs one, an event delivered to an inbound the worker holds no router for is dropped.

// InboundEvent is one event, as an inbound's handler receives it (Python InboundEvent).
type InboundEvent struct {
	// EventType is the event's type, or "" when the webhook names none.
	EventType string
	// DedupKey is the same for every delivery of one provider event.
	DedupKey string
	// Body is the provider's payload.
	Body map[string]any
}

// InboundSession is the Session an event reached, as a handler sees it (Python InboundSession). A handler sends
// the prompt of at most one Turn per event; sending a second time is refused.
type InboundSession struct {
	// StartsSession reports whether this event starts the Session for its handlers.
	StartsSession bool
	// State holds the values the Session's handlers keep between its events, by name.
	State map[string]any

	prompt  string
	context []string
	sent    bool
	refusal error
}

// SendMessage sends content to the Session as the prompt of a Turn (Python InboundSession.send_message). A
// handler calls it at most once per event; context is text the model reads just before the prompt, without it
// being the user's message.
func (s *InboundSession) SendMessage(content string, context ...string) error {
	if s.sent {
		return errors.New("a handler sends at most one prompt per event")
	}
	if len(context) > 0 {
		for _, text := range context {
			if len(text) > sessionworkflow.MessageContextMaxLength {
				return fmt.Errorf("a message context may hold at most %d characters", sessionworkflow.MessageContextMaxLength)
			}
		}
	}
	s.prompt, s.context, s.sent = content, context, true
	return nil
}

// Prompt is what the handler sent, or "" when it dropped the event.
func (s *InboundSession) Prompt() string { return s.prompt }

// Context is the context the handler sent with its prompt.
func (s *InboundSession) Context() []string { return s.context }

// InboundRouter runs the handler of one of the agent's inbounds on one event (Python the handler activity).
// Receive returns an error when the handler failed; a handler that sends no prompt drops the event. The state
// is the Session's handlers' state, which the handler may change: the caller carries what it leaves.
type InboundRouter interface {
	// HoldsInbound reports whether the agent declares the inbound id.
	HoldsInbound(id string) bool
	// Receive runs the inbound's handler on the event in session.
	Receive(ctx context.Context, inboundID string, event InboundEvent, session *InboundSession) error
}

// inboundStates holds the handlers' state of each Session the worker serves, by Session id. The Workflow owns
// the durable copy in its continuation state; this is the activity-side copy a handler reads and writes.
type inboundStates struct {
	mu     sync.Mutex
	states map[string]map[string]any
}

func newInboundStates() *inboundStates { return &inboundStates{states: map[string]map[string]any{}} }

// state returns the Session's handlers' state, or an empty one.
func (s *inboundStates) state(sessionID string) map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	if state, ok := s.states[sessionID]; ok {
		return state
	}
	state := map[string]any{}
	s.states[sessionID] = state
	return state
}

// forget drops a Session's state once it ends.
func (s *inboundStates) forget(sessionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.states, sessionID)
}

// handleInbound runs an event through the router (Python inbound_handlers.handle_inbound_event).
func (a *activities) handleInbound(ctx context.Context, in deliverCommandInput) (handleInboundResult, error) {
	event := in.Command.InboundEvent
	if a.router == nil {
		// No router: the worker holds no handler for any inbound, so the event is dropped.
		return handleInboundResult{}, nil
	}
	if !a.router.HoldsInbound(event.InboundID) {
		return handleInboundResult{}, nil
	}
	session := &InboundSession{StartsSession: in.Command.StartsSession, State: a.inboundStates.state(in.SessionID)}
	err := a.router.Receive(ctx, event.InboundID, InboundEvent{EventType: deref(event.EventType), DedupKey: event.DedupKey,
		Body: event.Body}, session)
	if err != nil {
		return handleInboundResult{Failed: true}, nil
	}
	if !session.sent || session.Prompt() == "" {
		return handleInboundResult{}, nil
	}
	prompt := harness.TextContent(session.Prompt())
	var context []harness.Content
	for _, text := range session.Context() {
		context = append(context, harness.TextContent(text))
	}
	return handleInboundResult{Prompt: []harness.Content{prompt}, Context: context}, nil
}

// OutboundSink receives a Session's events for its outbounds (Python session_outbounds): the host adapts the
// channels package's Outbound to it. nil installs none, and the Session's events reach no outbound.
type OutboundSink interface {
	// OnEvent is called with each event a Session publishes, in order, as the harness emitted it.
	OnEvent(ctx context.Context, sessionID string, event json.RawMessage) error
}
