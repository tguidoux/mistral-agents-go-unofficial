package channels

import (
	"context"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels"
)

// The sender a host sets around one tool or hook call, so the call reaches only the session it runs in (Python
// sender_scope.py). Python keeps one context variable per kind of call; Go keeps the sender in the context itself,
// which a goroutine the call starts inherits as a copy.

// SessionInboundSender sends the inbound calls of the session a tool or hook runs in to that session, on its host
// (Python SessionInboundSender).
type SessionInboundSender interface {
	// AddInbound adds inbound to the session and returns its id, or raises a ChannelError.
	AddInbound(ctx context.Context, inbound channels.ClassInbound) (string, error)
	// ListInbounds is the ids of the session's inbounds, its origin first.
	ListInbounds(ctx context.Context) ([]string, error)
	// RemoveInbound removes one of the session's inbounds; false when it has none with that id.
	RemoveInbound(ctx context.Context, inboundID string) (bool, error)
}

// SessionOutboundSender sends the outbound calls of the session a tool or hook runs in to that session
// (Python SessionOutboundSender).
type SessionOutboundSender interface {
	// AddOutbound adds outbound to the session and returns its id, or raises a ChannelError.
	AddOutbound(ctx context.Context, outbound channels.ClassOutbound) (string, error)
	// ListOutbounds is the ids of the session's outbounds, the agent's included.
	ListOutbounds(ctx context.Context) ([]string, error)
	// RemoveOutbound removes one of the session's outbounds; false when it has none with that id.
	RemoveOutbound(ctx context.Context, outboundID string) (bool, error)
	// SetOutbounds replaces the session's outbounds, the agent's included, and returns their ids.
	SetOutbounds(ctx context.Context, outbounds []channels.ClassOutbound) ([]string, error)
}

type boundSender[Sender any] struct {
	sender    Sender
	sessionID string
}

type inboundSenderKey struct{}
type outboundSenderKey struct{}

// WithSessionInboundSender lets the tool or hook called with ctx change the inbounds of its session, sessionID,
// with sender (Python session_inbound_sender). Any other session's channels.inbounds raises not_in_session.
func WithSessionInboundSender(ctx context.Context, sender SessionInboundSender, sessionID string) context.Context {
	return context.WithValue(ctx, inboundSenderKey{}, &boundSender[SessionInboundSender]{sender: sender, sessionID: sessionID})
}

// WithSessionOutboundSender lets the tool or hook called with ctx change the outbounds of its session, sessionID,
// with sender (Python session_outbound_sender).
func WithSessionOutboundSender(ctx context.Context, sender SessionOutboundSender, sessionID string) context.Context {
	return context.WithValue(ctx, outboundSenderKey{}, &boundSender[SessionOutboundSender]{sender: sender, sessionID: sessionID})
}

// inboundSender is the sender bound for sessionID in ctx, or a not_in_session error outside a call.
func inboundSender(ctx context.Context, sessionID string) (SessionInboundSender, error) {
	if bound, ok := ctx.Value(inboundSenderKey{}).(*boundSender[SessionInboundSender]); ok && bound.sessionID == sessionID {
		return bound.sender, nil
	}
	return nil, channels.NewInboundError(channels.CodeNotInSession, "", "")
}

// outboundSender is the sender bound for sessionID in ctx, or a not_in_session error outside a call.
func outboundSender(ctx context.Context, sessionID string) (SessionOutboundSender, error) {
	if bound, ok := ctx.Value(outboundSenderKey{}).(*boundSender[SessionOutboundSender]); ok && bound.sessionID == sessionID {
		return bound.sender, nil
	}
	return nil, channels.NewOutboundError(channels.CodeNotInSession, "", "")
}

// SessionInbounds is the session's own inbounds: ctx.session.channels.inbounds (Python SessionInbounds). Each takes
// the events of one inbound for this session, until the session removes it or ends. Works in a tool or a hook of a
// root session, while the call runs; elsewhere each call raises a ChannelError with not_in_session.
type SessionInbounds struct{ sessionID string }

// SessionOutbounds is the session's outbounds, the agent's included: ctx.session.channels.outbounds (Python
// SessionOutbounds). Each gets every batch of the session's events until the session removes it or ends. A session
// holds at most channels.SessionOutboundsMax.
type SessionOutbounds struct{ sessionID string }

// SessionChannels is the session's channels: ctx.session.channels (Python SessionChannels).
type SessionChannels struct {
	// Inbounds is the session's own inbounds.
	Inbounds SessionInbounds
	// Outbounds is the session's outbounds, the agent's included.
	Outbounds SessionOutbounds
}

// SessionChannelsOf is ctx.session.channels of the session sessionID (Python session_channels).
func SessionChannelsOf(sessionID string) SessionChannels {
	return SessionChannels{Inbounds: SessionInbounds{sessionID: sessionID}, Outbounds: SessionOutbounds{sessionID: sessionID}}
}

// Add adds inbound to the session, and returns its id once its events are routed to the session. The inbound's rule
// must be ThisSession, and its class registered. Adding an id the session has again, with the same class and fields,
// does nothing and returns the id, so a retried tool call is harmless.
func (s SessionInbounds) Add(ctx context.Context, inbound channels.Inbound) (string, error) {
	sender, err := inboundSender(ctx, s.sessionID)
	if err != nil {
		return "", err
	}
	form, err := channels.WorkerForm(inbound)
	if err != nil {
		return "", err
	}
	return sender.AddInbound(ctx, form)
}

// List is the ids of the session's inbounds: its origin first, if any, then its own, in the order they were added.
func (s SessionInbounds) List(ctx context.Context) ([]string, error) {
	sender, err := inboundSender(ctx, s.sessionID)
	if err != nil {
		return nil, err
	}
	return sender.ListInbounds(ctx)
}

// Remove removes one of the session's inbounds, its origin included: its events no longer reach the session. It
// returns false when the session has no inbound with that id.
func (s SessionInbounds) Remove(ctx context.Context, inboundID string) (bool, error) {
	sender, err := inboundSender(ctx, s.sessionID)
	if err != nil {
		return false, err
	}
	return sender.RemoveInbound(ctx, inboundID)
}

// Add adds outbound to the session, and returns its id.
func (s SessionOutbounds) Add(ctx context.Context, outbound channels.Outbound) (string, error) {
	sender, err := outboundSender(ctx, s.sessionID)
	if err != nil {
		return "", err
	}
	form, err := channels.OutboundWorkerForm(outbound)
	if err != nil {
		return "", err
	}
	return sender.AddOutbound(ctx, form)
}

// List is the ids of the session's outbounds, the agent's included, in the order the session holds them.
func (s SessionOutbounds) List(ctx context.Context) ([]string, error) {
	sender, err := outboundSender(ctx, s.sessionID)
	if err != nil {
		return nil, err
	}
	return sender.ListOutbounds(ctx)
}

// Remove removes one of the session's outbounds, one the agent declares included: it gets no more events. It
// returns false when the session has no outbound with that id.
func (s SessionOutbounds) Remove(ctx context.Context, outboundID string) (bool, error) {
	sender, err := outboundSender(ctx, s.sessionID)
	if err != nil {
		return false, err
	}
	return sender.RemoveOutbound(ctx, outboundID)
}

// Set replaces the session's outbounds, the agent's included, with outbounds: empty for none. It returns their ids,
// in order.
func (s SessionOutbounds) Set(ctx context.Context, outbounds []channels.Outbound) ([]string, error) {
	sender, err := outboundSender(ctx, s.sessionID)
	if err != nil {
		return nil, err
	}
	forms := make([]channels.ClassOutbound, 0, len(outbounds))
	for _, outbound := range outbounds {
		form, err := channels.OutboundWorkerForm(outbound)
		if err != nil {
			return nil, err
		}
		forms = append(forms, form)
	}
	if err := channels.CheckOutboundList(outbounds); err != nil {
		return nil, err
	}
	return sender.SetOutbounds(ctx, forms)
}
