// Package slack ports the built-in Slack inbounds, for your own Slack app (Python
// mistralai.agents.experimental.channels.slack): Mentions, DirectMessages, Messages, ChannelMessages,
// SlashCommands and Reactions, their typed events, the session keys and the fixtures for tests.
//
// Point your app's Event Subscriptions and slash commands at a Triggers webhook, and declare the inbounds on it:
// slack.NewMentions(channels.Webhook{ID: "..."}). Each built-in turns its event into a typed one and calls its
// handler. Override the handler in a struct that embeds the built-in to filter events or change the prompt.
//
// Each human message reaches one built-in: Mentions takes the messages that mention your app, DirectMessages the
// DMs, ChannelMessages the other messages that start a thread or stand alone, and Messages the other thread
// replies. Reply with your app's bot token: a reply posted with a person's token comes back as that person's
// message. Anyone who can reach your app sends it events: check Event.User in the handler to limit who can prompt
// the agent.
package slack

import (
	"regexp"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels"
)

// SlackEvent is what every Slack event a built-in receives has (Python SlackEvent). Slack names people and
// conversations by ID only: <@U123> in a prompt shows as the person in Slack.
type SlackEvent struct {
	// DedupKey is the same for every delivery of this Slack event.
	DedupKey string
	// EventType is Triggers' kind for the event: app_mentioned, message_posted, slash_command or reaction_added.
	EventType string
	// Team is the Slack workspace's ID.
	Team string
	// AppUser is the user ID of your Slack app's bot, when Slack names it in the event.
	AppUser string
	// StartsSession is whether this event starts the session for its handlers.
	StartsSession bool
	// Raw is the provider body, as Triggers delivered it.
	Raw map[string]any
}

// MessageEvent is a Slack message a built-in receives: a mention, a DM, a channel message or a thread reply
// (Python _MessageEvent, and Mention, DirectMessage, Message and ChannelMessage).
type MessageEvent struct {
	SlackEvent
	// Channel is the conversation's ID.
	Channel string
	// ChannelType is "channel", "group" (a private channel), "mpim" (a group DM) or "im" (a DM); "" on a mention.
	ChannelType string
	// User is the author's user ID, or "".
	User string
	// Text is the message's text, in Slack's markup, with the mention of your app removed.
	Text string
	// Ts is the message's timestamp, its ID in the conversation.
	Ts string
	// ThreadTs is the timestamp of the thread's first message, for a message in a thread; "" for a message that
	// starts none.
	ThreadTs string
}

// Thread is the thread's first message: ThreadTs, or this message's Ts when it starts no thread.
func (e MessageEvent) Thread() string {
	if e.ThreadTs != "" {
		return e.ThreadTs
	}
	return e.Ts
}

// IsReply reports whether the message replies in a thread rather than starting one.
func (e MessageEvent) IsReply() bool { return e.ThreadTs != "" && e.ThreadTs != e.Ts }

// SlashCommand is someone running one of your app's slash commands (Python SlashCommand).
type SlashCommand struct {
	SlackEvent
	// Command is the command, such as "/triage".
	Command string
	// Text is what followed the command.
	Text string
	// Channel is the ID of the conversation it was run in, or "".
	Channel string
	// ChannelName is the conversation's name, as Slack sent it.
	ChannelName string
	// User is the user ID of the person who ran it, or "".
	User string
	// UserName is their Slack username.
	UserName string
}

// Reaction is someone adding an emoji reaction to a message (Python Reaction).
type Reaction struct {
	SlackEvent
	// Reaction is the emoji's name, without colons, such as "eyes".
	Reaction string
	// User is the user ID of the person who reacted, or "".
	User string
	// Channel is the ID of the conversation of the message, or "".
	Channel string
	// MessageTs is the timestamp of the message the reaction is on, or "".
	MessageTs string
	// MessageUser is the user ID of the message's author, or "".
	MessageUser string
}

// messageFromEvent is the typed event for a delivered Slack message event (Python _MessageEvent.from_event).
func messageFromEvent(event channels.InboundEvent, startsSession bool) MessageEvent {
	body := event.Body
	message := mapping(body["event"])
	appUser := appUserOf(body)
	return MessageEvent{
		SlackEvent: SlackEvent{DedupKey: event.DedupKey, EventType: event.EventType, Team: team(body),
			AppUser: appUser, StartsSession: startsSession, Raw: body},
		Channel:     strOr(message["channel"], ""),
		ChannelType: strOr(message["channel_type"], ""),
		User:        strOr(message["user"], ""),
		Text:        stripMention(strOr(message["text"], ""), appUser),
		Ts:          strOr(message["ts"], ""),
		ThreadTs:    strOr(message["thread_ts"], ""),
	}
}

// slashCommandFromEvent is the typed event for a delivered slash command (Python SlashCommand.from_event).
func slashCommandFromEvent(event channels.InboundEvent, startsSession bool) SlashCommand {
	body := event.Body
	return SlashCommand{
		SlackEvent: SlackEvent{DedupKey: event.DedupKey, EventType: event.EventType, Team: team(body),
			StartsSession: startsSession, Raw: body},
		Command:     strOr(body["command"], ""),
		Text:        strOr(body["text"], ""),
		Channel:     strOr(body["channel_id"], ""),
		ChannelName: strOr(body["channel_name"], ""),
		User:        strOr(body["user_id"], ""),
		UserName:    strOr(body["user_name"], ""),
	}
}

// reactionFromEvent is the typed event for a delivered reaction (Python Reaction.from_event).
func reactionFromEvent(event channels.InboundEvent, startsSession bool) Reaction {
	body := event.Body
	reaction := mapping(body["event"])
	item := mapping(reaction["item"])
	return Reaction{
		SlackEvent: SlackEvent{DedupKey: event.DedupKey, EventType: event.EventType, Team: team(body),
			AppUser: appUserOf(body), StartsSession: startsSession, Raw: body},
		Reaction:    strOr(reaction["reaction"], ""),
		User:        strOr(reaction["user"], ""),
		Channel:     strOr(item["channel"], ""),
		MessageTs:   strOr(item["ts"], ""),
		MessageUser: strOr(reaction["item_user"], ""),
	}
}

// stripMention is text without the mentions of appUser, the app's bot, and the spaces around them.
func stripMention(text, appUser string) string {
	if appUser == "" {
		return strings.TrimSpace(text)
	}
	pattern := regexp.MustCompile(`<@` + regexp.QuoteMeta(appUser) + `(?:\|[^>]*)?>`)
	return strings.TrimSpace(pattern.ReplaceAllString(text, ""))
}

func mapping(value any) map[string]any {
	m, _ := value.(map[string]any)
	return m
}

func strOr(value any, fallback string) string {
	if s, ok := value.(string); ok && s != "" {
		return s
	}
	return fallback
}

// team is the workspace, read as the keys read it: team_id, or team.id in the payloads that nest it.
func team(body map[string]any) string {
	if id := strOr(body["team_id"], ""); id != "" {
		return id
	}
	return strOr(mapping(body["team"])["id"], "")
}

// appUser is the user ID of the app's bot: Slack lists the installations the event is visible to, and may leave
// the bot's out.
func appUserOf(body map[string]any) string {
	authorizations, _ := body["authorizations"].([]any)
	for _, authorization := range authorizations {
		entry := mapping(authorization)
		if entry["is_bot"] == true {
			return strOr(entry["user_id"], "")
		}
	}
	return ""
}
