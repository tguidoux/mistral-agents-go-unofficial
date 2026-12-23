package channels

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
)

// Mock events for tests (Python fixtures.py): one webhook event, as the control plane reads it from Triggers'
// delivery, before any inbound matched it. The fixtures build it: WebhookFixture for a custom inbound, and the
// Slack and GitHub fixtures for theirs. A test then delivers it to the agent's inbounds in-process with the
// testing hub.

// FixtureProviderCustom is the provider and event type Triggers gives a custom webhook with no event type pattern.
const FixtureProviderCustom = "custom"

// WebhookEvent is one webhook event, as the control plane reads it from Triggers' delivery (Python WebhookEvent).
type WebhookEvent struct {
	// WebhookID is the webhook the event arrived on, or "" for any webhook: the event then reaches every inbound
	// whose Match selects it, whichever webhook it subscribes to.
	WebhookID string
	// Provider is the webhook's provider, as Triggers names it: "slack", "github" or "custom".
	Provider string
	// EventType is Triggers' event type, which Match reads as event_type.
	EventType string
	// DedupKey is the provider event's dedup key: two deliveries with the same key are one event delivered twice.
	DedupKey string
	// Body is the provider's payload as the handler, Match and the session key get it: with event_type added at its
	// top level when it has none, as Triggers does.
	Body map[string]any
}

// WebhookFixture is a mock event for a custom inbound: any payload, on the webhook the inbound subscribes to
// (Python fixtures.webhook()). Pass webhook as a Webhook or a webhook ID string, or nil for any webhook. A nil
// dedupKey gets a new one on each call: pass the same key twice to deliver one event twice.
func WebhookFixture(body map[string]any, webhook any, opts ...FixtureOption) (WebhookEvent, error) {
	event := WebhookEvent{Provider: FixtureProviderCustom, EventType: FixtureProviderCustom, Body: body}
	switch w := webhook.(type) {
	case nil:
	case Webhook:
		event.WebhookID = w.ID
	case string:
		event.WebhookID = w
	default:
		return WebhookEvent{}, fmt.Errorf("webhook must be a channels.Webhook, a webhook ID or nil, not %T", webhook)
	}
	for _, opt := range opts {
		opt(&event)
	}
	if event.DedupKey == "" {
		event.DedupKey = "test:" + randomHex()
	}
	if event.Provider == "" {
		event.Provider = FixtureProviderCustom
	}
	if event.EventType == "" {
		event.EventType = FixtureProviderCustom
	}
	// The same object the hub's match and key read, so the handler sees what they saw.
	event.Body = FilterableBody(body, event.EventType)
	return event, nil
}

// FixtureOption sets a field of a fixture event.
type FixtureOption func(*WebhookEvent)

// WithProvider sets the webhook's provider, as Triggers names it.
func WithProvider(provider string) FixtureOption {
	return func(e *WebhookEvent) { e.Provider = provider }
}

// WithEventType sets Triggers' event type for the event.
func WithEventType(eventType string) FixtureOption {
	return func(e *WebhookEvent) { e.EventType = eventType }
}

// WithDedupKey sets the provider event's dedup key.
func WithDedupKey(key string) FixtureOption {
	return func(e *WebhookEvent) { e.DedupKey = key }
}

// randomHex is a new random identifier, for a fixture's default dedup key.
func randomHex() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "0000000000000000"
	}
	return hex.EncodeToString(buf)
}
