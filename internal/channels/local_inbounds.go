package channels

import (
	"context"
	"fmt"
	"sync"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels"
)

// The inbounds a session holds in this process (Python transport.local_session_inbounds and the worker's
// inbound_ledger): the session's own inbounds, by id, and the events each session already handled.

// storedInbound is a session's own inbound, as the session holds it (Python StoredSessionInbound).
type storedInbound struct {
	form    channels.ClassInbound
	inbound channels.Inbound
}

// LocalSessionInbounds is the set of a session's own inbounds, in this process. It is the SessionInboundSender a
// host binds around a tool or hook call, and what the hub reads to route an event to the session that holds its
// inbound. Safe for concurrent use.
type LocalSessionInbounds struct {
	mu           sync.Mutex
	agent        string
	origin       string
	own          map[string]storedInbound
	order        []string
	handled      map[string]bool
	handledOrder []string
}

// NewLocalSessionInbounds returns the set of sessionID's own inbounds, built as the agent named agentName holds
// them.
func NewLocalSessionInbounds(agentName string) *LocalSessionInbounds {
	return &LocalSessionInbounds{agent: agentName, own: map[string]storedInbound{}, handled: map[string]bool{}}
}

// SetOrigin records the declared inbound that started the session, when one did.
func (l *LocalSessionInbounds) SetOrigin(inboundID string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.origin = inboundID
}

// Origin is the declared inbound that started the session, or "".
func (l *LocalSessionInbounds) Origin() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.origin
}

// Add adds the inbound form describes to the session and returns its id. Adding an id the session has again, with
// the same class and fields, does nothing and returns the id.
func (l *LocalSessionInbounds) Add(ctx context.Context, form channels.ClassInbound) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	id, err := l.add(form)
	return id, err
}

// add is Add with the lock held.
func (l *LocalSessionInbounds) add(form channels.ClassInbound) (string, error) {
	inbound, err := channels.Rebuild(form, l.agent)
	if err != nil {
		return "", err
	}
	id, err := channels.InboundID(inbound)
	if err != nil {
		return "", err
	}
	if previous, ok := l.own[id]; ok && sameForm(previous.form, form) {
		return id, nil
	}
	if _, ok := l.own[id]; ok {
		return "", channels.NewInboundError(channels.CodeIDConflict, fmt.Sprintf("The session has another inbound "+
			"with this ID: remove it first, or give this one another id."), id)
	}
	if l.origin == id {
		return "", channels.NewInboundError(channels.CodeDeclaredID, "", id)
	}
	l.own[id] = storedInbound{form: form, inbound: inbound}
	l.order = append(l.order, id)
	return id, nil
}

// List is the ids of the session's inbounds: its origin first, then its own, in the order they were added.
func (l *LocalSessionInbounds) List(ctx context.Context) ([]string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.list(), nil
}

func (l *LocalSessionInbounds) list() []string {
	ids := make([]string, 0, len(l.order)+1)
	if l.origin != "" {
		ids = append(ids, l.origin)
	}
	return append(ids, l.order...)
}

// Remove removes the inbound with id, its origin included. It returns false when the session has none.
func (l *LocalSessionInbounds) Remove(ctx context.Context, inboundID string) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.origin == inboundID {
		l.origin = ""
		return true, nil
	}
	if _, ok := l.own[inboundID]; !ok {
		return false, nil
	}
	delete(l.own, inboundID)
	for i, id := range l.order {
		if id == inboundID {
			l.order = append(l.order[:i], l.order[i+1:]...)
			break
		}
	}
	return true, nil
}

// Holds is the inbound with id, when the session holds it as its own.
func (l *LocalSessionInbounds) Holds(inboundID string) (channels.Inbound, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	stored, ok := l.own[inboundID]
	if !ok {
		return nil, false
	}
	return stored.inbound, true
}

// Own is the session's own inbounds, in the order they were added.
func (l *LocalSessionInbounds) Own() []channels.Inbound {
	l.mu.Lock()
	defer l.mu.Unlock()
	own := make([]channels.Inbound, 0, len(l.order))
	for _, id := range l.order {
		own = append(own, l.own[id].inbound)
	}
	return own
}

// sameForm reports whether two worker forms describe the same inbound.
func sameForm(a, b channels.ClassInbound) bool {
	return a.ClassPath == b.ClassPath && canonical(map[string]any{"a": a.Fields}) == canonical(map[string]any{"b": b.Fields})
}

// maxCarriedEventKeys is how many handled events a session remembers (Python MAX_CARRIED_INBOUND_EVENT_KEYS).
const maxCarriedEventKeys = 1000

// MarkHandled records that the session handled the event (inboundID, dedupKey).
func (l *LocalSessionInbounds) MarkHandled(inboundID, dedupKey string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	key := InboundEventKey(inboundID, dedupKey)
	if l.handled[key] {
		return
	}
	l.handled[key] = true
	l.handledOrder = append(l.handledOrder, key)
	if len(l.handledOrder) > maxCarriedEventKeys {
		delete(l.handled, l.handledOrder[0])
		l.handledOrder = l.handledOrder[1:]
	}
}

// Handled reports whether the session already handled the event (inboundID, dedupKey).
func (l *LocalSessionInbounds) Handled(inboundID, dedupKey string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.handled[InboundEventKey(inboundID, dedupKey)]
}
