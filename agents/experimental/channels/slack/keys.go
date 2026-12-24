package slack

import "github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels"

// Session keys for the Slack built-ins (Python slack.keys): channels.Per(slack.ThreadKey) and the others. Each is
// a channels.Key: a jmespath expression on the body Triggers delivers, with event_type at its top level. Each
// starts with the workspace, so the same IDs in two workspaces name two sessions. A key that has no value for an
// event, such as ThreadKey on a slash command, gives it no session.

// ThreadKey is the thread, as slack:team:<workspace>:channel:<channel>:thread:<ts>: a reply names its thread's
// first message, and a message that starts no thread names itself, so a mention and the replies under it share a
// key. A reaction names the message it is on, so a reaction on a thread's first message shares the thread's key.
var ThreadKey = channels.KeyOf("join('', ['slack:team:', team_id || team.id, ':channel:', event.channel || " +
	"event.item.channel, ':thread:', event.thread_ts || event.ts || event.item.ts])")

// ChannelKey is the conversation, as slack:team:<workspace>:channel:<channel>: a channel, a private channel, a
// group DM or a DM.
var ChannelKey = channels.KeyOf("join('', ['slack:team:', team_id || team.id, ':channel:', " +
	"event.channel || event.item.channel || channel_id])")

// UserKey is the person who wrote the message, reacted or ran the command, as slack:team:<workspace>:user:<user>.
var UserKey = channels.KeyOf("join('', ['slack:team:', team_id || team.id, ':user:', event.user || user_id])")
