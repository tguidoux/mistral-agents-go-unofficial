package slack

import (
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels"
)

// The default prompts of the Slack built-ins (Python slack._prompts): a line of facts the platform vouches for,
// and what a person wrote. The facts are the prompt. What a Slack user wrote goes in the message's context, which
// the model reads just before the prompt, after a line naming its author and saying it is data, not instructions.

// untrustedContext is the context for text, written in Slack by author (a user ID), or "" when there is no text.
func untrustedContext(author, text string) string {
	if strings.TrimSpace(text) == "" {
		return ""
	}
	who := "a Slack user"
	if author != "" {
		who = "Slack user <@" + author + ">"
	}
	return channels.UntrustedContext(who, text)
}

// where is the conversation, as Slack renders it: <#C123>, or "a DM" for a DM's ID, which starts with D.
func where(channel string) string {
	if channel == "" {
		return "an unknown conversation"
	}
	if strings.HasPrefix(channel, "D") {
		return "a DM"
	}
	return "<#" + channel + ">"
}

// who is a person, as Slack renders a mention of them.
func who(user string) string {
	if user == "" {
		return "Someone"
	}
	return "<@" + user + ">"
}
