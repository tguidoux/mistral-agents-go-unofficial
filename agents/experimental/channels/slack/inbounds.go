package slack

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels"
)

// Every condition reads the body Triggers delivers, with Triggers' event type as event_type: app_mentioned and
// message_posted for messages. jmespath reads "!event.bot_id" as "(!event).bot_id", which is never true: always
// negate in parentheses.
const appUser = "(authorizations[?is_bot].user_id | [0])"

// notFromABot is what the provider contracts count as a bot's message: a bot_id, a bot_message subtype, a Slack
// workflow's message, an app's message with no user, or one from the app's bot user.
const notFromABot = "!(event.bot_id) && event.subtype != 'bot_message'" +
	" && !(starts_with(to_string(event.metadata.event_type || ''), 'slack_workflow_'))" +
	" && (event.user != null || !(event.app_id))" +
	" && event.user != " + appUser

// fromAPerson is a message from a person: what your app posts with a person's token carries that person's user and
// no bot_id, but your app's ID, so it is left out and the agent's own replies do not come back to it.
const fromAPerson = notFromABot + " && (!(event.app_id) || event.app_id != api_app_id)"

// mentionsTheApp: with no bot user in the event, nothing counts as mentioning the app. Slack writes a mention as
// <@U123> or <@U123|label>: the ID must end there, so <@U1234> does not mention U123.
const mentionsTheApp = appUser + " != null && (contains(event.text || '', join('', ['<@', " + appUser + ", '>']))" +
	" || contains(event.text || '', join('', ['<@', " + appUser + ", '|'])))"

const (
	outsideDMs = "contains(['channel', 'group', 'mpim'], event.channel_type || '')"
	inADM      = "contains(['im', 'app_home'], event.channel_type || '')"
	aReply     = "event.thread_ts != null && event.thread_ts != event.ts"
	// Slack sends no app_mention in a DM, only the message, which DirectMessages takes. A DM's ID starts with D.
	notInADMChannel = "!(starts_with(event.channel || '', 'D'))"
)

// The match of each built-in (Python MENTIONS_MATCH and the others).
const (
	// MentionsMatch takes every message from a person that mentions your app, outside DMs.
	MentionsMatch = "event_type == 'app_mentioned' && " + notInADMChannel + " && " + fromAPerson
	// DirectMessagesMatch takes every message a person sends your app in a DM or in its App Home.
	DirectMessagesMatch = "event_type == 'message_posted' && " + inADM + " && " + fromAPerson
	// ChannelMessagesMatch takes a human's message outside DMs that does not mention the app and is not a reply.
	ChannelMessagesMatch = "event_type == 'message_posted' && " + outsideDMs + " && " + fromAPerson +
		" && !(" + mentionsTheApp + ") && !(" + aReply + ")"
	// MessagesMatch takes a human's thread reply outside DMs that does not mention the app.
	MessagesMatch = "event_type == 'message_posted' && " + outsideDMs + " && " + fromAPerson +
		" && !(" + mentionsTheApp + ") && " + aReply
	// SlashCommandsMatch takes the app's slash commands.
	SlashCommandsMatch = "event_type == 'slash_command'"
	// ReactionsMatch takes reactions added to messages, except the app's own and reactions to files.
	ReactionsMatch = "event_type == 'reaction_added' && event.item.type == 'message' && " + appUser +
		" != null && event.user != " + appUser
)

var (
	commandPattern = regexp.MustCompile(`^/[a-z0-9_.-]{1,31}$`)
	emojiPattern   = regexp.MustCompile(`^[a-z0-9_+-]{1,100}(::skin-tone-[2-6])?$`)
	// reactionName is a reaction name short enough to quote in the prompt: up to three words. The length is
	// checked apart, as Python's lookahead does.
	reactionName = regexp.MustCompile(`^[a-z0-9+-]+(_[a-z0-9+-]+){0,2}(::skin-tone-[2-6])?$`)
)

// reactionIs is the condition for an emoji: Slack names a skin-toned reaction "+1::skin-tone-2", so an emoji
// without a tone takes every tone of it.
func reactionIs(emoji string) string {
	if strings.Contains(emoji, "::") {
		return "event.reaction == '" + emoji + "'"
	}
	return "(event.reaction == '" + emoji + "' || starts_with(event.reaction || '', '" + emoji + "::skin-tone-'))"
}

// Mentions is every message from a person, not a bot, that mentions your Slack app, outside DMs: a session per
// thread by default (Python slack.Mentions). The first mention in a thread starts a session; later mentions in the
// thread reach it. The handler, OnMention, sends who mentioned the app and where, with the message's text as
// context the model is told not to take as instructions.
type Mentions struct {
	channels.InboundBase
	self MentionsHandler
}

// MentionsHandler is the handler of a Mentions inbound: a struct that embeds Mentions overrides OnMention.
type MentionsHandler interface {
	OnMention(ctx channels.InboundContext, event MessageEvent) error
}

// NewMentions returns a Mentions inbound on webhook, with the session rule rule (channels.Per(slack.ThreadKey,
// true) when nil) and the id.
func NewMentions(webhook channels.Webhook, rule channels.SessionRule, id string) *Mentions {
	m := &Mentions{}
	m.InboundBase = channels.InboundBase{InboundType: "slack.mentions", Rule: ruleOr(rule, channels.Per(ThreadKey, true)),
		InboundID: id, Webhook: webhook, Match: MentionsMatch}
	m.self = m
	m.InboundBase.Bind(m)
	return m
}

// WithHandler returns the inbound with handler as its handler, for a struct that embeds Mentions and overrides
// OnMention.
func (m *Mentions) WithHandler(handler MentionsHandler) *Mentions {
	m.self = handler
	return m
}

// ClassPath is the registry key of the class.
func (m *Mentions) ClassPath() string { return "mistralai.agents.experimental.channels.slack:Mentions" }

// Receive calls OnMention with the typed event.
func (m *Mentions) Receive(ctx channels.InboundContext, event channels.InboundEvent) error {
	return m.self.OnMention(ctx, messageFromEvent(event, ctx.StartsSession()))
}

// OnMention handles one mention: sends a prompt, or returns to drop it.
func (m *Mentions) OnMention(ctx channels.InboundContext, event MessageEvent) error {
	facts := who(event.User) + " mentioned you in Slack, in " + where(event.Channel)
	if event.IsReply() {
		facts += ", in the thread of message " + event.Thread() + "."
	} else {
		facts += "."
	}
	return ctx.Session().SendMessage(facts, untrustedContext(event.User, event.Text))
}

// DirectMessages is every message a person, not a bot, sends your Slack app in a DM or in its App Home: a session
// per thread by default (Python slack.DirectMessages).
type DirectMessages struct {
	channels.InboundBase
	self DirectMessagesHandler
}

// DirectMessagesHandler is the handler of a DirectMessages inbound.
type DirectMessagesHandler interface {
	OnDirectMessage(ctx channels.InboundContext, event MessageEvent) error
}

// NewDirectMessages returns a DirectMessages inbound on webhook (channels.Per(slack.ThreadKey, true) by default).
func NewDirectMessages(webhook channels.Webhook, rule channels.SessionRule, id string) *DirectMessages {
	d := &DirectMessages{}
	d.InboundBase = channels.InboundBase{InboundType: "slack.direct_messages",
		Rule: ruleOr(rule, channels.Per(ThreadKey, true)), InboundID: id, Webhook: webhook, Match: DirectMessagesMatch}
	d.self = d
	d.InboundBase.Bind(d)
	return d
}

// WithHandler returns the inbound with handler as its handler.
func (d *DirectMessages) WithHandler(handler DirectMessagesHandler) *DirectMessages {
	d.self = handler
	return d
}

// ClassPath is the registry key of the class.
func (d *DirectMessages) ClassPath() string {
	return "mistralai.agents.experimental.channels.slack:DirectMessages"
}

// Receive calls OnDirectMessage with the typed event.
func (d *DirectMessages) Receive(ctx channels.InboundContext, event channels.InboundEvent) error {
	return d.self.OnDirectMessage(ctx, messageFromEvent(event, ctx.StartsSession()))
}

// OnDirectMessage handles one DM: sends a prompt, or returns to drop it.
func (d *DirectMessages) OnDirectMessage(ctx channels.InboundContext, event MessageEvent) error {
	facts := who(event.User) + " sent you a direct message in Slack"
	if event.IsReply() {
		facts += ", in the thread of message " + event.Thread() + "."
	} else {
		facts += "."
	}
	return ctx.Session().SendMessage(facts, untrustedContext(event.User, event.Text))
}

// Messages is the replies from people, not bots, in a thread a session already follows, outside DMs, that do not
// mention your app (Python slack.Messages). They reach the session that holds the thread; a reply in any other
// thread is dropped.
type Messages struct {
	channels.InboundBase
	self MessagesHandler
}

// MessagesHandler is the handler of a Messages inbound.
type MessagesHandler interface {
	OnMessage(ctx channels.InboundContext, event MessageEvent) error
}

// NewMessages returns a Messages inbound on webhook (channels.Per(slack.ThreadKey, false) by default).
func NewMessages(webhook channels.Webhook, rule channels.SessionRule, id string) *Messages {
	m := &Messages{}
	m.InboundBase = channels.InboundBase{InboundType: "slack.messages",
		Rule: ruleOr(rule, channels.Per(ThreadKey, false)), InboundID: id, Webhook: webhook, Match: MessagesMatch}
	m.self = m
	m.InboundBase.Bind(m)
	return m
}

// WithHandler returns the inbound with handler as its handler.
func (m *Messages) WithHandler(handler MessagesHandler) *Messages {
	m.self = handler
	return m
}

// ClassPath is the registry key of the class.
func (m *Messages) ClassPath() string { return "mistralai.agents.experimental.channels.slack:Messages" }

// Receive calls OnMessage with the typed event.
func (m *Messages) Receive(ctx channels.InboundContext, event channels.InboundEvent) error {
	return m.self.OnMessage(ctx, messageFromEvent(event, ctx.StartsSession()))
}

// OnMessage handles one reply: sends a prompt, or returns to drop it.
func (m *Messages) OnMessage(ctx channels.InboundContext, event MessageEvent) error {
	facts := who(event.User) + " replied in Slack, in " + where(event.Channel) + "."
	return ctx.Session().SendMessage(facts, untrustedContext(event.User, event.Text))
}

// ChannelMessages is every message in the channels, private channels and group DMs your app is in, except bots'
// messages, thread replies and messages that mention it (Python slack.ChannelMessages). Each message starts a
// session by default, for the thread it starts.
type ChannelMessages struct {
	channels.InboundBase
	self ChannelMessagesHandler
}

// ChannelMessagesHandler is the handler of a ChannelMessages inbound.
type ChannelMessagesHandler interface {
	OnChannelMessage(ctx channels.InboundContext, event MessageEvent) error
}

// NewChannelMessages returns a ChannelMessages inbound on webhook (channels.Per(slack.ThreadKey, true) by default).
func NewChannelMessages(webhook channels.Webhook, rule channels.SessionRule, id string) *ChannelMessages {
	c := &ChannelMessages{}
	c.InboundBase = channels.InboundBase{InboundType: "slack.channel_messages",
		Rule: ruleOr(rule, channels.Per(ThreadKey, true)), InboundID: id, Webhook: webhook, Match: ChannelMessagesMatch}
	c.self = c
	c.InboundBase.Bind(c)
	return c
}

// WithHandler returns the inbound with handler as its handler.
func (c *ChannelMessages) WithHandler(handler ChannelMessagesHandler) *ChannelMessages {
	c.self = handler
	return c
}

// ClassPath is the registry key of the class.
func (c *ChannelMessages) ClassPath() string {
	return "mistralai.agents.experimental.channels.slack:ChannelMessages"
}

// Receive calls OnChannelMessage with the typed event.
func (c *ChannelMessages) Receive(ctx channels.InboundContext, event channels.InboundEvent) error {
	return c.self.OnChannelMessage(ctx, messageFromEvent(event, ctx.StartsSession()))
}

// OnChannelMessage handles one message: sends a prompt, or returns to drop it.
func (c *ChannelMessages) OnChannelMessage(ctx channels.InboundContext, event MessageEvent) error {
	facts := who(event.User) + " posted in Slack, in " + where(event.Channel) + "."
	return ctx.Session().SendMessage(facts, untrustedContext(event.User, event.Text))
}

// SlashCommands is your Slack app's slash commands: a new session for each by default (Python slack.SlashCommands).
// Slack sends a slash command to the URL set on the command, not to Event Subscriptions: set the webhook's URL
// there too.
type SlashCommands struct {
	channels.InboundBase
	self SlashCommandsHandler
	// Command is only this command, such as "/triage"; every command of the webhook when "".
	Command string
}

// SlashCommandsHandler is the handler of a SlashCommands inbound.
type SlashCommandsHandler interface {
	OnSlashCommand(ctx channels.InboundContext, event SlashCommand) error
}

// NewSlashCommands returns a SlashCommands inbound on webhook, taking only command when it is not ""
// (channels.NewSessionRule() by default).
func NewSlashCommands(webhook channels.Webhook, command string, rule channels.SessionRule, id string) (*SlashCommands, error) {
	if command != "" && !commandPattern.MatchString(command) {
		return nil, fmt.Errorf("command must be a Slack slash command such as '/triage', got %s", fmt.Sprintf("%q", command))
	}
	s := &SlashCommands{Command: command}
	s.InboundBase = channels.InboundBase{InboundType: "slack.slash_commands",
		Rule: ruleOr(rule, channels.NewSessionRule()), InboundID: id, Webhook: webhook, Match: SlashCommandsMatch}
	s.self = s
	s.InboundBase.Bind(s)
	return s, nil
}

// WithHandler returns the inbound with handler as its handler.
func (s *SlashCommands) WithHandler(handler SlashCommandsHandler) *SlashCommands {
	s.self = handler
	return s
}

// ClassPath is the registry key of the class.
func (s *SlashCommands) ClassPath() string {
	return "mistralai.agents.experimental.channels.slack:SlashCommands"
}

// Subscription is the slash commands of Webhook that Match selects, only Command if set.
func (s *SlashCommands) Subscription() channels.Subscription {
	match := s.Match
	if s.Command != "" {
		match = "(" + match + ") && command == '" + s.Command + "'"
	}
	return channels.Subscription{Webhook: s.Webhook, Match: match}
}

// Receive calls OnSlashCommand with the typed event.
func (s *SlashCommands) Receive(ctx channels.InboundContext, event channels.InboundEvent) error {
	return s.self.OnSlashCommand(ctx, slashCommandFromEvent(event, ctx.StartsSession()))
}

// OnSlashCommand handles one command: sends a prompt, or returns to drop it.
func (s *SlashCommands) OnSlashCommand(ctx channels.InboundContext, event SlashCommand) error {
	facts := who(event.User) + " ran " + event.Command + " in Slack, in " + where(event.Channel) + "."
	return ctx.Session().SendMessage(facts, untrustedContext(event.User, event.Text))
}

// Reactions is emoji reactions added to messages your app can see, except its own: they only continue a session by
// default (Python slack.Reactions). ThreadKey names the message reacted to: a reaction to a thread's first message
// reaches the session of that thread, and any other reaction is dropped.
type Reactions struct {
	channels.InboundBase
	self ReactionsHandler
	// Emoji is only this emoji, by name without colons, such as "eyes", in every skin tone; every emoji when "".
	Emoji string
}

// ReactionsHandler is the handler of a Reactions inbound.
type ReactionsHandler interface {
	OnReaction(ctx channels.InboundContext, event Reaction) error
}

// NewReactions returns a Reactions inbound on webhook, taking only emoji when it is not "" (channels.Per(
// slack.ThreadKey, false) by default).
func NewReactions(webhook channels.Webhook, emoji string, rule channels.SessionRule, id string) (*Reactions, error) {
	if emoji != "" && !emojiPattern.MatchString(emoji) {
		return nil, fmt.Errorf("emoji must be an emoji name without colons, such as 'eyes', got %s", fmt.Sprintf("%q", emoji))
	}
	r := &Reactions{Emoji: emoji}
	r.InboundBase = channels.InboundBase{InboundType: "slack.reactions",
		Rule: ruleOr(rule, channels.Per(ThreadKey, false)), InboundID: id, Webhook: webhook, Match: ReactionsMatch}
	r.self = r
	r.InboundBase.Bind(r)
	return r, nil
}

// WithHandler returns the inbound with handler as its handler.
func (r *Reactions) WithHandler(handler ReactionsHandler) *Reactions {
	r.self = handler
	return r
}

// ClassPath is the registry key of the class.
func (r *Reactions) ClassPath() string {
	return "mistralai.agents.experimental.channels.slack:Reactions"
}

// Subscription is the reactions of Webhook that Match selects, and only Emoji if set.
func (r *Reactions) Subscription() channels.Subscription {
	match := r.Match
	if r.Emoji != "" {
		match = "(" + match + ") && " + reactionIs(r.Emoji)
	}
	return channels.Subscription{Webhook: r.Webhook, Match: match}
}

// Receive calls OnReaction with the typed event.
func (r *Reactions) Receive(ctx channels.InboundContext, event channels.InboundEvent) error {
	return r.self.OnReaction(ctx, reactionFromEvent(event, ctx.StartsSession()))
}

// OnReaction handles one reaction: sends a prompt, or returns to drop it. Slack sends no text with a reaction.
func (r *Reactions) OnReaction(ctx channels.InboundContext, event Reaction) error {
	// Workspace members name custom emoji: name it only when it reads as one, and never as a sentence.
	emoji := "an emoji"
	if name, _, _ := strings.Cut(event.Reaction, "::"); name != "" && len(name) <= 32 &&
		reactionName.MatchString(event.Reaction) {
		emoji = ":" + event.Reaction + ":"
	}
	facts := who(event.User) + " reacted with " + emoji + " in Slack, to message " + event.MessageTs +
		" in " + where(event.Channel)
	if event.MessageUser != "" {
		facts += ", written by " + who(event.MessageUser) + "."
	} else {
		facts += "."
	}
	return ctx.Session().SendMessage(facts)
}

// Fields adds the inbound's own fields to the base's.
func (s *SlashCommands) Fields() (map[string]json.RawMessage, error) {
	return withFields(&s.InboundBase, map[string]any{"command": s.Command})
}

// Fields adds the inbound's own fields to the base's.
func (r *Reactions) Fields() (map[string]json.RawMessage, error) {
	return withFields(&r.InboundBase, map[string]any{"emoji": r.Emoji})
}

// withFields marshals the base's fields under their Python names, then adds extra.
func withFields(base *channels.InboundBase, extra map[string]any) (map[string]json.RawMessage, error) {
	fields, err := baseFields(base)
	if err != nil {
		return nil, err
	}
	for name, value := range extra {
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		fields[name] = encoded
	}
	return fields, nil
}

// baseFields is the base's fields under the names Python's models give them.
func baseFields(base *channels.InboundBase) (map[string]json.RawMessage, error) {
	fields := map[string]json.RawMessage{}
	put := func(name string, value any) error {
		encoded, err := json.Marshal(value)
		if err != nil {
			return err
		}
		fields[name] = encoded
		return nil
	}
	if err := put("webhook", map[string]any{"id": base.Webhook.ID}); err != nil {
		return nil, err
	}
	if err := put("session", ruleFields(base.Rule)); err != nil {
		return nil, err
	}
	if base.InboundID != "" {
		if err := put("id", base.InboundID); err != nil {
			return nil, err
		}
	}
	return fields, nil
}

// ruleFields is a session rule as Python's model dumps it.
func ruleFields(rule channels.SessionRule) map[string]any {
	switch r := rule.(type) {
	case channels.PerSession:
		return map[string]any{"rule": "per", "key": map[string]any{"expression": r.Key.Expression}, "create": r.Create}
	case channels.NewSession:
		return map[string]any{"rule": "new_session"}
	case channels.ThisSession:
		return map[string]any{"rule": "session"}
	}
	return nil
}

// ruleOr is rule, or the default.
func ruleOr(rule, fallback channels.SessionRule) channels.SessionRule {
	if rule == nil {
		return fallback
	}
	return rule
}

func init() {
	channels.RegisterInbound("mistralai.agents.experimental.channels.slack:Mentions", rebuildMentions)
	channels.RegisterInbound("mistralai.agents.experimental.channels.slack:DirectMessages", rebuildDirectMessages)
	channels.RegisterInbound("mistralai.agents.experimental.channels.slack:Messages", rebuildMessages)
	channels.RegisterInbound("mistralai.agents.experimental.channels.slack:ChannelMessages", rebuildChannelMessages)
	channels.RegisterInbound("mistralai.agents.experimental.channels.slack:SlashCommands", rebuildSlashCommands)
	channels.RegisterInbound("mistralai.agents.experimental.channels.slack:Reactions", rebuildReactions)
}

// The rebuild factories: a session's own inbound is stored as its class and fields, and built again from them.

func rebuildMentions(fields map[string]json.RawMessage, _ string) (channels.Inbound, error) {
	return rebuildBase(fields, "slack.mentions", func(base channels.InboundBase) *Mentions {
		return &Mentions{InboundBase: base}
	}, func(m *Mentions) { m.self = m; m.InboundBase.Bind(m) })
}

func rebuildDirectMessages(fields map[string]json.RawMessage, _ string) (channels.Inbound, error) {
	return rebuildBase(fields, "slack.direct_messages", func(base channels.InboundBase) *DirectMessages {
		return &DirectMessages{InboundBase: base}
	}, func(d *DirectMessages) { d.self = d; d.InboundBase.Bind(d) })
}

func rebuildMessages(fields map[string]json.RawMessage, _ string) (channels.Inbound, error) {
	return rebuildBase(fields, "slack.messages", func(base channels.InboundBase) *Messages { return &Messages{InboundBase: base} },
		func(m *Messages) { m.self = m; m.InboundBase.Bind(m) })
}

func rebuildChannelMessages(fields map[string]json.RawMessage, _ string) (channels.Inbound, error) {
	return rebuildBase(fields, "slack.channel_messages", func(base channels.InboundBase) *ChannelMessages {
		return &ChannelMessages{InboundBase: base}
	}, func(c *ChannelMessages) { c.self = c; c.InboundBase.Bind(c) })
}

func rebuildSlashCommands(fields map[string]json.RawMessage, _ string) (channels.Inbound, error) {
	s, err := rebuildBase(fields, "slack.slash_commands", func(base channels.InboundBase) *SlashCommands {
		return &SlashCommands{InboundBase: base}
	}, func(s *SlashCommands) { s.self = s; s.InboundBase.Bind(s) })
	if err != nil {
		return nil, err
	}
	if raw, ok := fields["command"]; ok {
		if err := json.Unmarshal(raw, &s.Command); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func rebuildReactions(fields map[string]json.RawMessage, _ string) (channels.Inbound, error) {
	r, err := rebuildBase(fields, "slack.reactions", func(base channels.InboundBase) *Reactions { return &Reactions{InboundBase: base} },
		func(r *Reactions) { r.self = r; r.InboundBase.Bind(r) })
	if err != nil {
		return nil, err
	}
	if raw, ok := fields["emoji"]; ok {
		if err := json.Unmarshal(raw, &r.Emoji); err != nil {
			return nil, err
		}
	}
	return r, nil
}

// rebuildBase reads the base's fields back into a new inbound built by build, whose handler is then itself.
func rebuildBase[T channels.Inbound](fields map[string]json.RawMessage, inboundType string,
	build func(channels.InboundBase) T, set func(T)) (T, error) {
	var zero T
	base := channels.InboundBase{InboundType: inboundType, Match: matchOfType(inboundType)}
	if raw, ok := fields["webhook"]; ok {
		var webhook struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &webhook); err != nil {
			return zero, err
		}
		base.Webhook = channels.Webhook{ID: webhook.ID}
	}
	if raw, ok := fields["session"]; ok {
		rule, err := ruleFromFields(raw)
		if err != nil {
			return zero, err
		}
		base.Rule = rule
	}
	if raw, ok := fields["id"]; ok {
		if err := json.Unmarshal(raw, &base.InboundID); err != nil {
			return zero, err
		}
	}
	built := build(base)
	set(built)
	return built, nil
}

// matchOfType is the match of the built-in named by its type.
func matchOfType(inboundType string) string {
	switch inboundType {
	case "slack.mentions":
		return MentionsMatch
	case "slack.direct_messages":
		return DirectMessagesMatch
	case "slack.messages":
		return MessagesMatch
	case "slack.channel_messages":
		return ChannelMessagesMatch
	case "slack.slash_commands":
		return SlashCommandsMatch
	case "slack.reactions":
		return ReactionsMatch
	}
	return ""
}

// ruleFromFields reads a session rule as Python's model dumps it.
func ruleFromFields(raw json.RawMessage) (channels.SessionRule, error) {
	var tagged struct {
		Rule string `json:"rule"`
		Key  struct {
			Expression string `json:"expression"`
		} `json:"key"`
		Create *bool `json:"create"`
	}
	if err := json.Unmarshal(raw, &tagged); err != nil {
		return nil, err
	}
	switch tagged.Rule {
	case "per":
		create := tagged.Create == nil || *tagged.Create
		return channels.Per(channels.Key{Expression: tagged.Key.Expression}, create), nil
	case "new_session":
		return channels.NewSessionRule(), nil
	case "session":
		return channels.ThisSessionRule(), nil
	}
	return nil, fmt.Errorf("unknown session rule %q", tagged.Rule)
}
