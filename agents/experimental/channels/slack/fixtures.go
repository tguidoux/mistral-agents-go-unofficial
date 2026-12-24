package slack

import (
	"fmt"
	"net/url"
	"strings"
	"sync"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels"
)

// Mock Slack events, as Triggers delivers them (Python slack.fixtures): for tests that deliver events to an
// in-process agent. Each function builds one event your Slack app would send, in the body Slack sends and Triggers
// delivers, with the event type and the dedup key Triggers gives it. Every call makes a new message timestamp and
// event ID, so two calls are two events.

// The constants of the mock events.
const (
	// FixtureTeam is the workspace of the mock events, unless a call names another.
	FixtureTeam = "T0000000001"
	// FixtureApp is your Slack app's ID in the mock events.
	FixtureApp = "A0000000001"
	// FixtureAppUser is your Slack app's bot user, which a mention mentions.
	FixtureAppUser = "U00000APP01"
	// FixtureUser is the person who writes, reacts or runs the command, unless a call names another.
	FixtureUser = "U0000000001"
	// FixtureChannel is the channel of the mock events, unless a call names another.
	FixtureChannel = "C0000000001"
	// FixtureDMChannel is the DM between FixtureUser and your app.
	FixtureDMChannel = "D0000000001"

	fixtureBaseTime = 1_700_000_000
)

var (
	fixtureSequence int
	fixtureMu       sync.Mutex
)

func nextSequence() int {
	fixtureMu.Lock()
	defer fixtureMu.Unlock()
	fixtureSequence++
	return fixtureSequence
}

func fixtureTs(n int) string { return fmt.Sprintf("%d.%06d", fixtureBaseTime+n, n) }

// FixtureOptions set the fields of a mock Slack event that its builder names. A zero field takes the fixture's
// own value.
type FixtureOptions struct {
	// Thread is the timestamp of the thread's first message, for a reply; "" when it starts one.
	Thread string
	// Channel is the conversation's ID.
	Channel string
	// ChannelType is "channel", "group" or "mpim"; the builders default it per event kind.
	ChannelType string
	// User is the author's user ID.
	User string
	// Ts is the message's timestamp; a new one by default.
	Ts string
	// Team is the workspace's ID.
	Team string
	// App is your Slack app's ID.
	App string
	// AppUser is your app's bot user ID, which Slack lists in authorizations.
	AppUser string
	// NoAppUser leaves the app's bot user out of the event's authorizations.
	NoAppUser bool
	// BotID is a bot's ID, for a message a bot posted.
	BotID string
	// MessageUser is the user ID of the author of the message a reaction is on.
	MessageUser string
	// Webhook is the webhook it came from; zero for any.
	Webhook channels.Webhook
	// DedupKey is the provider event's dedup key; a new one by default.
	DedupKey string
	// Fields are set on the Slack event (body["event"]), over the ones above; not "type".
	Fields map[string]any
}

func (o FixtureOptions) webhookID() string {
	if o.Webhook.ID == "" {
		return ""
	}
	return o.Webhook.ID
}

func (o FixtureOptions) team() string {
	if o.Team == "" {
		return FixtureTeam
	}
	return o.Team
}

func (o FixtureOptions) app() string {
	if o.App == "" {
		return FixtureApp
	}
	return o.App
}

// messageEvent is the event object of a Slack message.
func messageEvent(kind, text string, opts FixtureOptions, n int) map[string]any {
	channel, user, ts := opts.Channel, opts.User, opts.Ts
	if channel == "" {
		channel = FixtureChannel
	}
	if user == "" {
		user = FixtureUser
	}
	if ts == "" {
		ts = fixtureTs(n)
	}
	event := map[string]any{"type": kind, "user": user, "text": text, "ts": ts, "team": opts.team(),
		"channel": channel, "event_ts": ts}
	if kind == "message" {
		event["client_msg_id"] = "fixture-" + strings.ReplaceAll(ts, ".", "-")
	}
	if opts.ChannelType != "" {
		event["channel_type"] = opts.ChannelType
	}
	if opts.Thread != "" {
		event["thread_ts"] = opts.Thread
	}
	if opts.BotID != "" {
		event["bot_id"] = opts.BotID
	}
	for name, value := range opts.Fields {
		if name == "type" {
			continue
		}
		event[name] = value
	}
	return event
}

// callback wraps a Slack event in the Events API callback Triggers delivers.
func callback(kind string, event map[string]any, n int, opts FixtureOptions, appUser string) (channels.WebhookEvent, error) {
	team := opts.team()
	eventID := fmt.Sprintf("Ev%010d", n)
	authorizations := []any{}
	if appUser != "" {
		authorizations = []any{map[string]any{"enterprise_id": nil, "team_id": team, "user_id": appUser,
			"is_bot": true, "is_enterprise_install": false}}
	}
	body := map[string]any{
		"token": "fixture-verification-token", "team_id": team, "api_app_id": opts.app(), "event": event,
		"type": "event_callback", "event_id": eventID, "event_time": fixtureBaseTime + n,
		"authorizations": authorizations, "is_ext_shared_channel": false,
	}
	// As Mistral's webhook ingest keys a Slack event: by the app and Slack's event ID.
	dedupKey := opts.DedupKey
	if dedupKey == "" {
		dedupKey = fmt.Sprintf("slack:app:%s:event:%s", opts.app(), eventID)
	}
	return channels.WebhookEvent{WebhookID: opts.webhookID(), Provider: "slack", EventType: kind,
		DedupKey: dedupKey, Body: channels.FilterableBody(body, kind)}, nil
}

// appUserOf is the app's bot user the options name, or the fixture's own unless left out.
func fixtureAppUser(opts FixtureOptions) string {
	if opts.NoAppUser {
		return ""
	}
	if opts.AppUser != "" {
		return opts.AppUser
	}
	return FixtureAppUser
}

// MentionFixture is a message that mentions your app, for Mentions: "<@app_user> text" (Python slack.fixtures.mention).
func MentionFixture(text string, opts FixtureOptions) (channels.WebhookEvent, error) {
	n := nextSequence()
	appUser := fixtureAppUser(opts)
	event := messageEvent("app_mention", "<@"+appUser+"> "+text, opts, n)
	return callback("app_mentioned", event, n, opts, appUser)
}

// DirectMessageFixture is a message in a DM with your app, for DirectMessages (Python slack.fixtures.direct_message).
func DirectMessageFixture(text string, opts FixtureOptions) (channels.WebhookEvent, error) {
	n := nextSequence()
	if opts.Channel == "" {
		opts.Channel = FixtureDMChannel
	}
	opts.ChannelType = "im"
	event := messageEvent("message", text, opts, n)
	return callback("message_posted", event, n, opts, fixtureAppUser(opts))
}

// ChannelMessageFixture is a message in a channel, for ChannelMessages, or, with a Thread, Messages
// (Python slack.fixtures.channel_message).
func ChannelMessageFixture(text string, opts FixtureOptions) (channels.WebhookEvent, error) {
	n := nextSequence()
	if opts.ChannelType == "" {
		opts.ChannelType = "channel"
	}
	event := messageEvent("message", text, opts, n)
	return callback("message_posted", event, n, opts, fixtureAppUser(opts))
}

// MessageFixture is a reply in a channel's thread, for Messages: ChannelMessage with a Thread
// (Python slack.fixtures.message).
func MessageFixture(text string, opts FixtureOptions) (channels.WebhookEvent, error) {
	if opts.Thread == "" {
		return channels.WebhookEvent{}, fmt.Errorf("a reply names its thread: set FixtureOptions.Thread")
	}
	return ChannelMessageFixture(text, opts)
}

// SlashCommandFixture is a slash command of your app, for SlashCommands: the form Slack posts, decoded as Triggers
// decodes it, so every field is a string (Python slack.fixtures.slash_command).
func SlashCommandFixture(command, text string, opts FixtureOptions) (channels.WebhookEvent, error) {
	n := nextSequence()
	channel, channelName := opts.Channel, "general"
	if channel == "" {
		channel = FixtureChannel
	}
	user, userName := opts.User, "someone"
	if user == "" {
		user = FixtureUser
	}
	team := opts.team()
	triggerID := fmt.Sprintf("%d.%d.fixture", fixtureBaseTime+n, n)
	form := url.Values{}
	set := func(name, value string) { form.Set(name, value) }
	set("token", "fixture-verification-token")
	set("team_id", team)
	set("team_domain", "fixture")
	set("channel_id", channel)
	set("channel_name", channelName)
	set("user_id", user)
	set("user_name", userName)
	set("command", command)
	set("text", text)
	set("api_app_id", opts.app())
	set("is_enterprise_install", "false")
	set("response_url", fmt.Sprintf("https://hooks.slack.com/commands/%s/%d/fixture", team, n))
	set("trigger_id", triggerID)
	for name, value := range opts.Fields {
		if name == "api_app_id" || name == "trigger_id" || name == "payload" {
			return channels.WebhookEvent{}, fmt.Errorf("fields= cannot set %q", name)
		}
		set(name, fmt.Sprint(value))
	}
	body, ok := channels.DecodeBody([]byte(form.Encode()), "slack", "slash_command")
	if !ok {
		return channels.WebhookEvent{}, fmt.Errorf("a slash command's form did not decode")
	}
	return channels.WebhookEvent{WebhookID: opts.webhookID(), Provider: "slack", EventType: "slash_command",
		// A slash command has no event ID: Mistral's webhook ingest keys it by its trigger ID.
		DedupKey: fmt.Sprintf("slack:app:%s:event:slash_command:%s", opts.app(), triggerID), Body: body}, nil
}

// ReactionFixture is an emoji reaction added to a message, for Reactions (Python slack.fixtures.reaction).
func ReactionFixture(emoji, messageTs string, opts FixtureOptions) (channels.WebhookEvent, error) {
	n := nextSequence()
	channel, user := opts.Channel, opts.User
	if channel == "" {
		channel = FixtureChannel
	}
	if user == "" {
		user = FixtureUser
	}
	event := map[string]any{
		"type": "reaction_added", "user": user, "reaction": emoji,
		"item":     map[string]any{"type": "message", "channel": channel, "ts": messageTs},
		"event_ts": fixtureTs(n),
	}
	if opts.MessageUser != "" {
		event["item_user"] = opts.MessageUser
	}
	for name, value := range opts.Fields {
		if name == "type" {
			return channels.WebhookEvent{}, fmt.Errorf("fields= cannot set %q: it decides the event type", name)
		}
		event[name] = value
	}
	return callback("reaction_added", event, n, opts, fixtureAppUser(opts))
}
