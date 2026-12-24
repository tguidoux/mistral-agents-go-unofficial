package tests

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels/slack"
	script "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
	hubchannels "github.com/tguidoux/mistral-agents-go-unofficial/internal/channels"
)

func slackSignature(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte("v0:" + timestamp + ":"))
	mac.Write(body)
	return "v0=" + hex.EncodeToString(mac.Sum(nil))
}

func TestWebhookFeedsASlackMentionToTheHub(t *testing.T) {
	agent, declared, _ := hubAgent(t, []channels.Inbound{slack.NewMentions(webhook, nil, "")}, script.Reply("ok"))
	hub, err := hubchannels.NewHub(agent, declared)
	require.NoError(t, err)
	t.Cleanup(hub.Close)
	handler := &hubchannels.WebhookHandler{Hub: hub}
	body := map[string]any{"team_id": "T0000000001", "api_app_id": "A0000000001",
		"event": map[string]any{"type": "app_mention", "user": "U0000000001", "text": "<@U00000APP01> deploy",
			"channel": "C0000000001", "ts": "1700000001.000001"},
		"authorizations": []any{map[string]any{"is_bot": true, "user_id": "U00000APP01"}}}
	data, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, "/webhooks/slack", bytes.NewReader(data))
	req.Header.Set("X-Webhook-Provider", "slack")
	req.Header.Set("X-Webhook-Event-Type", "app_mentioned")
	req.Header.Set("X-Webhook-Id", webhook.ID)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	var answered struct {
		Deliveries []struct {
			Outcome string `json:"outcome"`
			Inbound string `json:"inbound_id"`
			Session string `json:"session_id"`
		} `json:"deliveries"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &answered))
	require.Len(t, answered.Deliveries, 1)
	assert.Equal(t, "started", answered.Deliveries[0].Outcome)
	assert.Equal(t, "slack.mentions", answered.Deliveries[0].Inbound)
	assert.NotEmpty(t, answered.Deliveries[0].Session)
}

func TestWebhookRefusesABadSlackSignature(t *testing.T) {
	agent, declared, _ := hubAgent(t, []channels.Inbound{slack.NewMentions(webhook, nil, "")}, script.Reply("ok"))
	hub, err := hubchannels.NewHub(agent, declared)
	require.NoError(t, err)
	t.Cleanup(hub.Close)
	handler := &hubchannels.WebhookHandler{Hub: hub,
		Verifiers: map[string]hubchannels.SignatureVerifier{"slack": hubchannels.SlackSignatureVerifier("secret")}}
	data := []byte(`{"event":{"type":"app_mention"}}`)

	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(data))
	req.Header.Set("X-Webhook-Provider", "slack")
	req.Header.Set("X-Webhook-Event-Type", "app_mentioned")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusUnauthorized, rec.Code, "no signature")

	stamp := time.Now().Unix()
	req = httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(data))
	req.Header.Set("X-Webhook-Provider", "slack")
	req.Header.Set("X-Webhook-Event-Type", "app_mentioned")
	req.Header.Set("X-Slack-Request-Timestamp", itoa(stamp))
	req.Header.Set("X-Slack-Signature", slackSignature("wrong", itoa(stamp), data))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusUnauthorized, rec.Code, "a wrong secret")

	req = httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(data))
	req.Header.Set("X-Webhook-Provider", "slack")
	req.Header.Set("X-Webhook-Event-Type", "app_mentioned")
	req.Header.Set("X-Slack-Request-Timestamp", itoa(stamp))
	req.Header.Set("X-Slack-Signature", slackSignature("secret", itoa(stamp), data))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code, "a good signature: %s", rec.Body.String())

	// A stale timestamp is refused, whatever the signature.
	stale := time.Now().Add(-10 * time.Minute).Unix()
	req = httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(data))
	req.Header.Set("X-Webhook-Provider", "slack")
	req.Header.Set("X-Webhook-Event-Type", "app_mentioned")
	req.Header.Set("X-Slack-Request-Timestamp", itoa(stale))
	req.Header.Set("X-Slack-Signature", slackSignature("secret", itoa(stale), data))
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusUnauthorized, rec.Code, "a replay")
}

func TestWebhookRefusesABadGitHubSignature(t *testing.T) {
	agent, declared, _ := hubAgent(t, []channels.Inbound{slack.NewMentions(webhook, nil, "")}, script.Reply("ok"))
	hub, err := hubchannels.NewHub(agent, declared)
	require.NoError(t, err)
	t.Cleanup(hub.Close)
	handler := &hubchannels.WebhookHandler{Hub: hub,
		Verifiers: map[string]hubchannels.SignatureVerifier{"github": hubchannels.GitHubSignatureVerifier("secret")}}
	data := []byte(`{"action":"opened"}`)
	mac := hmac.New(sha256.New, []byte("secret"))
	mac.Write(data)
	good := "sha256=" + hex.EncodeToString(mac.Sum(nil))

	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(data))
	req.Header.Set("X-Webhook-Provider", "github")
	req.Header.Set("X-GitHub-Event", "pull_request")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusUnauthorized, rec.Code, "no signature")

	req = httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(data))
	req.Header.Set("X-Webhook-Provider", "github")
	req.Header.Set("X-GitHub-Event", "pull_request")
	req.Header.Set("X-Hub-Signature-256", good)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code, "a good signature: %s", rec.Body.String())
}

func TestWebhookRefusesWhatDoesNotDecode(t *testing.T) {
	agent, declared, _ := hubAgent(t, []channels.Inbound{slack.NewMentions(webhook, nil, "")}, script.Reply("ok"))
	hub, err := hubchannels.NewHub(agent, declared)
	require.NoError(t, err)
	t.Cleanup(hub.Close)
	handler := &hubchannels.WebhookHandler{Hub: hub}
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader([]byte("not json")))
	req.Header.Set("X-Webhook-Provider", "github")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusBadRequest, rec.Code)
	req = httptest.NewRequest(http.MethodGet, "/", nil)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusMethodNotAllowed, rec.Code)
}

func itoa(n int64) string {
	data, _ := json.Marshal(n)
	return string(data)
}

func TestWebhookFailsClosedWhenTheProviderHasNoVerifier(t *testing.T) {
	agent, declared, _ := hubAgent(t, []channels.Inbound{slack.NewMentions(webhook, nil, "")}, script.Reply("ok"))
	hub, err := hubchannels.NewHub(agent, declared)
	require.NoError(t, err)
	t.Cleanup(hub.Close)
	handler := &hubchannels.WebhookHandler{Hub: hub,
		Verifiers: map[string]hubchannels.SignatureVerifier{"slack": hubchannels.SlackSignatureVerifier("secret")}}
	body, _ := json.Marshal(map[string]any{"team_id": "T0000000001", "api_app_id": "A0000000001",
		"event": map[string]any{"type": "app_mention", "user": "U0000000001", "text": "<@U00000APP01> deploy",
			"channel": "C0000000001", "ts": "1700000001.000001"},
		"authorizations": []any{map[string]any{"is_bot": true, "user_id": "U00000APP01"}}})

	for _, provider := range []string{"Slack", "SLACK", "x", ""} {
		req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
		req.Header.Set("X-Webhook-Provider", provider)
		req.Header.Set("X-Webhook-Event-Type", "app_mentioned")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		assert.Equal(t, http.StatusUnauthorized, rec.Code, "unsigned event with provider %q: %s", provider, rec.Body.String())
	}

	// A verifier registered under another case still verifies.
	stamp := time.Now().Unix()
	handler.Verifiers = map[string]hubchannels.SignatureVerifier{"Slack": hubchannels.SlackSignatureVerifier("secret")}
	req := httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(body))
	req.Header.Set("X-Webhook-Provider", "SLACK")
	req.Header.Set("X-Webhook-Event-Type", "app_mentioned")
	req.Header.Set("X-Slack-Request-Timestamp", itoa(stamp))
	req.Header.Set("X-Slack-Signature", slackSignature("secret", itoa(stamp), body))
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	assert.Equal(t, http.StatusOK, rec.Code, "a good signature: %s", rec.Body.String())
}
