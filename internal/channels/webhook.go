package channels

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels"
)

// The webhook endpoint of agents serve: receives what a provider posts, decodes it as Triggers does
// (channels.DecodeBody), and feeds it to the agent's inbounds through the hub.
//
// The Python SDK ships no webhook endpoint and verifies no signature: Mistral's Triggers ingest sits in front of a
// served agent and does both. A self-hosted agents serve has no Triggers, so the handler takes an optional
// SignatureVerifier per provider: without any, it accepts every request that decodes, as the SDK's own surface does;
// with one or more, it fails closed on a provider that has none.

// WebhookHandler is the net/http handler that receives the webhooks of a hub's agent.
type WebhookHandler struct {
	// Hub delivers each event to the agent's inbounds.
	Hub *Hub
	// Verifiers verify a provider's signature, by provider name (case-insensitive). Without any, no request is
	// verified; with one or more, a request whose provider has none is refused.
	Verifiers map[string]SignatureVerifier
	// Providers map a request to its webhook provider and event type from the request; the zero value reads
	// Triggers' own headers.
	Providers ProviderResolver
	// MaxBytes is the most a body may take; the zero value is 1 MiB.
	MaxBytes int64
}

// SignatureVerifier verifies that a provider really sent a request. It returns an error when the signature does
// not match.
type SignatureVerifier func(r *http.Request, body []byte) error

// ProviderResolver names a request's webhook provider and Triggers' event type.
type ProviderResolver func(r *http.Request) (provider, eventType string)

// TriggersHeaders reads the provider and event type from the headers Triggers forwards: X-Webhook-Provider and
// X-Webhook-Event-Type, with the provider's own header as a fallback (GitHub's X-GitHub-Event).
func TriggersHeaders(r *http.Request) (string, string) {
	provider := r.Header.Get("X-Webhook-Provider")
	eventType := r.Header.Get("X-Webhook-Event-Type")
	if eventType == "" {
		eventType = r.Header.Get("X-GitHub-Event")
	}
	return provider, eventType
}

// ServeHTTP receives one webhook event and feeds it to the agent's inbounds.
func (h *WebhookHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	max := h.MaxBytes
	if max == 0 {
		max = 1 << 20
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, max+1))
	if err != nil {
		http.Error(w, "cannot read the body", http.StatusBadRequest)
		return
	}
	if int64(len(body)) > max {
		http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
		return
	}
	provider, eventType := h.provider(r)
	provider = strings.ToLower(provider)
	// The provider comes from the request itself: once any verifier is set, a provider without one is refused,
	// or a sender would skip the check by naming another provider.
	if verify := h.verifier(provider); verify != nil {
		if err := verify(r, body); err != nil {
			http.Error(w, "invalid signature", http.StatusUnauthorized)
			return
		}
	} else if len(h.Verifiers) > 0 {
		http.Error(w, "unknown or unsigned provider", http.StatusUnauthorized)
		return
	}
	decoded, ok := channels.DecodeBody(body, provider, eventType)
	if !ok {
		http.Error(w, "cannot decode the body", http.StatusBadRequest)
		return
	}
	event := channels.WebhookEvent{Provider: provider, EventType: eventType, Body: decoded,
		WebhookID: r.Header.Get("X-Webhook-Id")}
	if event.DedupKey == "" {
		event.DedupKey = r.Header.Get("X-Webhook-Dedup-Key")
	}
	if event.DedupKey == "" {
		event.DedupKey = webhookDedupKey(provider, r, body)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	deliveries, err := h.Hub.Deliver(ctx, event)
	if err != nil {
		// As a served agent: the event counts as handled, and the failure is reported.
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, `{"deliveries":%s}`, deliveriesJSON(deliveries))
}

// verifier returns the verifier of provider, whatever the case of its key in Verifiers.
func (h *WebhookHandler) verifier(provider string) SignatureVerifier {
	for name, verify := range h.Verifiers {
		if strings.EqualFold(name, provider) && verify != nil {
			return verify
		}
	}
	return nil
}

func (h *WebhookHandler) provider(r *http.Request) (string, string) {
	if h.Providers != nil {
		return h.Providers(r)
	}
	return TriggersHeaders(r)
}

// deliveriesJSON is the deliveries as a compact JSON array.
func deliveriesJSON(deliveries []Delivery) string {
	out := "["
	for i, d := range deliveries {
		if i > 0 {
			out += ","
		}
		out += fmt.Sprintf(`{"outcome":%q,"inbound_id":%q,"session_id":%q,"key":%q}`, d.Outcome, d.InboundID,
			d.SessionID, d.Key)
	}
	return out + "]"
}

// webhookDedupKey is the dedup key of an event the headers name none for: the provider's own event id, or a digest
// of the body.
func webhookDedupKey(provider string, r *http.Request, body []byte) string {
	switch provider {
	case "github":
		if id := r.Header.Get("X-GitHub-Delivery"); id != "" {
			return "github:delivery:" + id
		}
	case "slack":
		if id := r.Header.Get("X-Slack-Event-Id"); id != "" {
			return "slack:event:" + id
		}
	}
	sum := sha256.Sum256(body)
	return "webhook:" + hex.EncodeToString(sum[:16])
}

// SlackSignatureVerifier verifies Slack's request signature: X-Slack-Signature is the hex HMAC-SHA256 of
// "v0:<timestamp>:<body>" under the app's signing secret, and the timestamp is within five minutes to refuse a
// replay.
func SlackSignatureVerifier(signingSecret string) SignatureVerifier {
	return func(r *http.Request, body []byte) error {
		timestamp := r.Header.Get("X-Slack-Request-Timestamp")
		signature := r.Header.Get("X-Slack-Signature")
		if timestamp == "" || signature == "" {
			return errors.New("no Slack signature")
		}
		seconds, err := strconv.ParseInt(timestamp, 10, 64)
		if err != nil || time.Since(time.Unix(seconds, 0)).Abs() > 5*time.Minute {
			return errors.New("stale Slack request")
		}
		mac := hmac.New(sha256.New, []byte(signingSecret))
		mac.Write([]byte("v0:" + timestamp + ":"))
		mac.Write(body)
		expected := "v0=" + hex.EncodeToString(mac.Sum(nil))
		if !hmac.Equal([]byte(expected), []byte(signature)) {
			return errors.New("Slack signature mismatch")
		}
		return nil
	}
}

// GitHubSignatureVerifier verifies GitHub's X-Hub-Signature-256: the hex HMAC-SHA256 of the body under the
// webhook's secret, compared in constant time.
func GitHubSignatureVerifier(secret string) SignatureVerifier {
	return func(r *http.Request, body []byte) error {
		signature := r.Header.Get("X-Hub-Signature-256")
		if signature == "" {
			return errors.New("no GitHub signature")
		}
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(body)
		expected := "sha256=" + hex.EncodeToString(mac.Sum(nil))
		if !hmac.Equal([]byte(expected), []byte(signature)) {
			return errors.New("GitHub signature mismatch")
		}
		return nil
	}
}

// VerifierFor is the signature verifier of a provider, or nil when the provider signs nothing.
func VerifierFor(provider string, secret string) SignatureVerifier {
	switch strings.ToLower(provider) {
	case "slack":
		return SlackSignatureVerifier(secret)
	case "github":
		return GitHubSignatureVerifier(secret)
	}
	return nil
}
