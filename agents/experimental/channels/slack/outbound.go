package slack

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/tguidoux/mistralai-agents-go/agents"
	"github.com/tguidoux/mistralai-agents-go/agents/experimental/channels"
)

// defaultClient bounds a call when the caller's context has no deadline, so a provider that stops answering cannot
// hang a delivery.
var defaultClient = &http.Client{Timeout: 30 * time.Second}

// The Slack outbound (Python channels.Outbound, applied to a Slack thread): posts the model's messages to a
// conversation, and a card with Allow and Deny buttons for each approval. A click on a button answers the approval.
// Its cards take clicks, so the class is interactive: anyone who can see a card can answer it, so check who
// clicked in OnAnswer, as the default does against AllowedUsers.

// SlackAPI is the Slack Web API an outbound posts with. The zero value uses api.slack.com over net/http; a test
// passes a fake.
type SlackAPI interface {
	// PostMessage posts a message to a conversation, and returns Slack's answer, with the message's ts.
	PostMessage(ctx context.Context, token, channel, threadTS, text string, blocks []any) (SlackPost, error)
	// UpdateMessage replaces the blocks of a posted message.
	UpdateMessage(ctx context.Context, token, channel, ts, text string, blocks []any) error
}

// SlackPost is what Slack answers to chat.postMessage.
type SlackPost struct {
	Channel string `json:"channel"`
	TS      string `json:"ts"`
}

// HTTPSlackAPI is the Slack Web API over net/http.
type HTTPSlackAPI struct {
	// BaseURL is the API's root; the zero value is https://slack.com/api.
	BaseURL string
	// Client is the HTTP client; the zero value uses a client with a 30-second timeout.
	Client *http.Client
}

// PostMessage calls chat.postMessage.
func (a *HTTPSlackAPI) PostMessage(ctx context.Context, token, channel, threadTS, text string,
	blocks []any) (SlackPost, error) {
	body := map[string]any{"channel": channel, "text": text}
	if threadTS != "" {
		body["thread_ts"] = threadTS
	}
	if len(blocks) > 0 {
		body["blocks"] = blocks
	}
	var post SlackPost
	if err := a.call(ctx, token, "chat.postMessage", body, &post); err != nil {
		return SlackPost{}, err
	}
	return post, nil
}

// UpdateMessage calls chat.update.
func (a *HTTPSlackAPI) UpdateMessage(ctx context.Context, token, channel, ts, text string, blocks []any) error {
	body := map[string]any{"channel": channel, "ts": ts, "text": text}
	if len(blocks) > 0 {
		body["blocks"] = blocks
	}
	return a.call(ctx, token, "chat.update", body, nil)
}

// call posts a Slack Web API method with a bearer token and reads Slack's answer.
func (a *HTTPSlackAPI) call(ctx context.Context, token, method string, body map[string]any, out any) error {
	base := a.BaseURL
	if base == "" {
		base = "https://slack.com/api"
	}
	client := a.Client
	if client == nil {
		client = defaultClient
	}
	data, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/"+method, strings.NewReader(string(data)))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Slack %s returned HTTP %d", method, resp.StatusCode)
	}
	var answered struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(payload, &answered); err != nil {
		return err
	}
	if !answered.OK {
		return fmt.Errorf("Slack %s failed: %s", method, answered.Error)
	}
	if out != nil {
		return json.Unmarshal(payload, out)
	}
	return nil
}

// Thread posts a session's messages to a Slack thread, and approval cards with buttons (Python
// channels.Outbound on a Slack thread). Declare it with channels.New(nil, []channels.Outbound{...}) once outbounds
// run; for now Agent(channels=outbounds) checks it and refuses it as unsupported.
type Thread struct {
	channels.OutboundBase
	// Channel is the conversation's ID.
	Channel string
	// ThreadTS is the thread's first message; "" posts to the conversation.
	ThreadTS string
	// Token is the bot token the outbound posts with. Name a secret, never put a credential in a field: the fields
	// are stored with the session in clear.
	Token string
	// API posts the messages; the zero value uses the Slack Web API.
	API SlackAPI
	// AllowedUsers are the user IDs whose click answers a card; empty lets anyone who sees it answer.
	AllowedUsers []string
}

// NewThread returns a Thread outbound on channel, posting with token.
func NewThread(channel, threadTS, token string, opts ...ThreadOption) *Thread {
	t := &Thread{Channel: channel, ThreadTS: threadTS, Token: token}
	t.OutboundType = "slack.thread"
	t.OutboundInteractive = &channels.Interactive{Match: "type == 'block_actions'",
		Key: "join(':', [container.channel_id, container.message_ts])"}
	for _, opt := range opts {
		opt(t)
	}
	return t
}

// ThreadOption configures a Thread outbound.
type ThreadOption func(*Thread)

// WithSlackAPI sets the Slack API the outbound posts with.
func WithSlackAPI(api SlackAPI) ThreadOption { return func(t *Thread) { t.API = api } }

// WithAllowedUsers limits whose click answers a card.
func WithAllowedUsers(users ...string) ThreadOption {
	return func(t *Thread) { t.AllowedUsers = users }
}

// ClassPath is the registry key of the class.
func (t *Thread) ClassPath() string { return "mistralai.agents.experimental.channels.slack:Thread" }

// Fields adds the outbound's own fields to the base's.
func (t *Thread) Fields() (map[string]json.RawMessage, error) {
	return outboundFields(&t.OutboundBase, map[string]any{"channel": t.Channel, "thread_ts": t.ThreadTS,
		"token": t.Token, "allowed_users": t.AllowedUsers})
}

// OnMessage posts the model's message to the thread.
func (t *Thread) OnMessage(ctx channels.OutboundContext, message agents.MessageEntry) error {
	if message.Role != agents.RoleAssistant {
		return nil
	}
	_, err := t.api().PostMessage(context.Background(), t.Token, t.Channel, t.ThreadTS, message.Text(), nil)
	return err
}

// OnCallbackOpened posts a card with Allow and Deny buttons for the approval, and returns it with the key a click
// on it carries.
func (t *Thread) OnCallbackOpened(ctx channels.OutboundContext, callback agents.OpenCallback) (*channels.CallbackCard, error) {
	approval, ok := callback.(agents.OpenApproval)
	if !ok {
		return nil, nil
	}
	text := fmt.Sprintf("Approval requested: %s", approval.Request.Title)
	blocks := []any{
		map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": text}},
		map[string]any{"type": "actions", "elements": []any{
			map[string]any{"type": "button", "text": map[string]any{"type": "plain_text", "text": "Allow"},
				"style": "primary", "action_id": "allow", "value": "allow"},
			map[string]any{"type": "button", "text": map[string]any{"type": "plain_text", "text": "Deny"},
				"style": "danger", "action_id": "deny", "value": "deny"},
		}},
	}
	post, err := t.api().PostMessage(context.Background(), t.Token, t.Channel, t.ThreadTS, text, blocks)
	if err != nil {
		return nil, err
	}
	return &channels.CallbackCard{Key: post.Channel + ":" + post.TS,
		State: map[string]any{"channel": post.Channel, "ts": post.TS}}, nil
}

// OnCallbackResolved updates the card once the approval is answered.
func (t *Thread) OnCallbackResolved(ctx channels.OutboundContext, callbackID, outcome string, card *channels.CallbackCard) error {
	if card == nil {
		return nil
	}
	channel, _ := card.State["channel"].(string)
	ts, _ := card.State["ts"].(string)
	text := fmt.Sprintf("Approval %s.", outcome)
	return t.api().UpdateMessage(context.Background(), t.Token, channel, ts, text,
		[]any{map[string]any{"type": "section", "text": map[string]any{"type": "mrkdwn", "text": text}}})
}

// OnAnswer turns a click on a card's button into the approval's answer, or nil to ignore the click: one from a user
// who is not allowed, or on no button.
func (t *Thread) OnAnswer(ctx channels.OutboundContext, callback agents.OpenCallback, event channels.CallbackEvent) (agents.ApprovalAnswer, error) {
	if _, ok := callback.(agents.OpenApproval); !ok {
		return nil, nil
	}
	user := clickUser(event.Body)
	if len(t.AllowedUsers) > 0 && !contains(t.AllowedUsers, user) {
		return nil, nil
	}
	switch clickValue(event.Body) {
	case "allow":
		return agents.AllowApproval{Scope: agents.ApprovalScopeOnce}, nil
	case "deny":
		return agents.DenyApproval{}, nil
	}
	return nil, nil
}

// clickUser is the user who clicked, as Slack's block_actions payload names them.
func clickUser(body map[string]any) string {
	user, _ := body["user"].(map[string]any)
	login, _ := user["id"].(string)
	return login
}

// clickValue is the value of the button that was clicked.
func clickValue(body map[string]any) string {
	actions, _ := body["actions"].([]any)
	if len(actions) == 0 {
		return ""
	}
	action, _ := actions[0].(map[string]any)
	value, _ := action["value"].(string)
	return value
}

func contains(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}

func (t *Thread) api() SlackAPI {
	if t.API != nil {
		return t.API
	}
	return &HTTPSlackAPI{}
}

// outboundFields marshals the base's fields under their Python names, then adds extra.
func outboundFields(base *channels.OutboundBase, extra map[string]any) (map[string]json.RawMessage, error) {
	fields := map[string]json.RawMessage{}
	put := func(name string, value any) error {
		encoded, err := json.Marshal(value)
		if err != nil {
			return err
		}
		fields[name] = encoded
		return nil
	}
	if base.OutboundID != "" {
		if err := put("id", base.OutboundID); err != nil {
			return nil, err
		}
	}
	for name, value := range extra {
		if err := put(name, value); err != nil {
			return nil, err
		}
	}
	return fields, nil
}

func init() {
	channels.RegisterOutbound("mistralai.agents.experimental.channels.slack:Thread", rebuildThread)
}

func rebuildThread(fields map[string]json.RawMessage) (channels.Outbound, error) {
	t := NewThread("", "", "")
	if raw, ok := fields["id"]; ok {
		if err := json.Unmarshal(raw, &t.OutboundID); err != nil {
			return nil, err
		}
	}
	for name, target := range map[string]*string{"channel": &t.Channel, "thread_ts": &t.ThreadTS, "token": &t.Token} {
		if raw, ok := fields[name]; ok {
			if err := json.Unmarshal(raw, target); err != nil {
				return nil, err
			}
		}
	}
	if raw, ok := fields["allowed_users"]; ok {
		if err := json.Unmarshal(raw, &t.AllowedUsers); err != nil {
			return nil, err
		}
	}
	return t, nil
}
