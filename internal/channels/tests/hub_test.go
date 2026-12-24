package tests

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels/slack"
	script "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
	hubchannels "github.com/tguidoux/mistral-agents-go-unofficial/internal/channels"
)

var webhook = channels.Webhook{ID: "11111111-1111-1111-1111-111111111111"}

// hubAgent is an agent with Slack inbounds on its own runtime, answering with steps.
func hubAgent(t *testing.T, inbounds []channels.Inbound, steps ...script.Step) (*agents.Agent, *channels.Channels, *script.ScriptedModel) {
	t.Helper()
	declared, err := channels.New(inbounds, nil)
	require.NoError(t, err)
	agent, err := agents.New("mistral-medium-latest", agents.WithChannels(declared))
	require.NoError(t, err)
	model := script.NewScriptedModel(steps...)
	overridden, err := agent.Override(model)
	require.NoError(t, err)
	runtime, err := agents.NewLocalRuntime(agents.LocalRuntimeOptions{})
	require.NoError(t, err)
	t.Cleanup(runtime.Close)
	return overridden.OnRuntime(runtime), declared, model
}

func TestHubMentionStartsASessionAndAReplyContinuesIt(t *testing.T) {
	ctx := context.Background()
	agent, declared, model := hubAgent(t, []channels.Inbound{
		slack.NewMentions(webhook, nil, ""), slack.NewMessages(webhook, nil, "")},
		script.Reply("On it."), script.Reply("Staging too."))
	hub, err := hubchannels.NewHub(agent, declared)
	require.NoError(t, err)
	t.Cleanup(hub.Close)

	mention, err := slack.MentionFixture("deploy please", slack.FixtureOptions{Webhook: webhook})
	require.NoError(t, err)
	deliveries, err := hub.Deliver(ctx, mention)
	require.NoError(t, err)
	require.Len(t, deliveries, 1)
	assert.Equal(t, hubchannels.OutcomeStarted, deliveries[0].Outcome)
	assert.Equal(t, "slack.mentions", deliveries[0].InboundID)
	assert.NotEmpty(t, deliveries[0].SessionID)
	assert.Regexp(t, `^slack:team:T0000000001:channel:C0000000001:thread:\d+\.\d+$`, deliveries[0].Key)
	assert.Contains(t, deliveries[0].Prompt, "mentioned you in Slack")
	assert.Contains(t, deliveries[0].Context, "deploy please")

	// The prompt ran a turn: the model read the facts as the user's message and the text as context.
	session := hub.Session(deliveries[0].SessionID)
	require.NotNil(t, session)
	turnID, err := session.Transport().LastTurn(ctx, session.ID())
	require.NoError(t, err)
	state, err := session.Turn(turnID).Result(ctx)
	require.NoError(t, err)
	assert.Equal(t, "On it.", *state.Record().Text)
	// Python folds the context into the user message as a <Context> block before the prompt.
	transcript := model.Transcript(0)
	require.Len(t, transcript, 2)
	assert.Contains(t, transcript[1], "<Context>\n\nWritten by Slack user")
	assert.Contains(t, transcript[1], "deploy please\n\n</Context>\n<@U0000000001> mentioned you in Slack, in <#C0000000001>")

	// A reply in the thread reaches the session the mention started.
	ts := mention.Body["event"].(map[string]any)["ts"].(string)
	reply, err := slack.MessageFixture("and staging", slack.FixtureOptions{Thread: ts, Webhook: webhook})
	require.NoError(t, err)
	deliveries, err = hub.Deliver(ctx, reply)
	require.NoError(t, err)
	require.Len(t, deliveries, 1)
	assert.Equal(t, hubchannels.OutcomeContinued, deliveries[0].Outcome)
	assert.Equal(t, "slack.messages", deliveries[0].InboundID)
	assert.Equal(t, deliveries[0].SessionID, session.ID())
	turnID, err = session.Transport().LastTurn(ctx, session.ID())
	require.NoError(t, err)
	state, err = session.Turn(turnID).Result(ctx)
	require.NoError(t, err)
	assert.Equal(t, "Staging too.", *state.Record().Text)
	require.NoError(t, model.AssertConsumed())
}

func TestHubDroppedFirstEventEndsTheSession(t *testing.T) {
	ctx := context.Background()
	// Messages only continues a session: a reply with no session to hold its thread is dropped.
	agent, declared, _ := hubAgent(t, []channels.Inbound{slack.NewMessages(webhook, nil, "")})
	hub, err := hubchannels.NewHub(agent, declared)
	require.NoError(t, err)
	t.Cleanup(hub.Close)
	reply, err := slack.MessageFixture("and staging", slack.FixtureOptions{Thread: "1.000001", Webhook: webhook})
	require.NoError(t, err)
	deliveries, err := hub.Deliver(ctx, reply)
	require.NoError(t, err)
	require.Len(t, deliveries, 1)
	assert.Equal(t, hubchannels.OutcomeDroppedNoSession, deliveries[0].Outcome)
	assert.Empty(t, deliveries[0].SessionID)
}

func TestHubDuplicateAndNoMatch(t *testing.T) {
	ctx := context.Background()
	agent, declared, _ := hubAgent(t, []channels.Inbound{slack.NewMentions(webhook, nil, "")}, script.Reply("ok"))
	hub, err := hubchannels.NewHub(agent, declared)
	require.NoError(t, err)
	t.Cleanup(hub.Close)
	mention, err := slack.MentionFixture("hi", slack.FixtureOptions{Webhook: webhook, DedupKey: "same"})
	require.NoError(t, err)
	deliveries, err := hub.Deliver(ctx, mention)
	require.NoError(t, err)
	require.Len(t, deliveries, 1)
	assert.Equal(t, hubchannels.OutcomeStarted, deliveries[0].Outcome)
	// The same event delivered twice is a duplicate.
	deliveries, err = hub.Deliver(ctx, mention)
	require.NoError(t, err)
	require.Len(t, deliveries, 1)
	assert.Equal(t, hubchannels.OutcomeDuplicate, deliveries[0].Outcome)
	// An event of another webhook reaches nothing.
	other, err := slack.MentionFixture("hi", slack.FixtureOptions{Webhook: channels.Webhook{ID: "other"}})
	require.NoError(t, err)
	deliveries, err = hub.Deliver(ctx, other)
	require.NoError(t, err)
	require.Len(t, deliveries, 1)
	assert.Equal(t, hubchannels.OutcomeNoMatch, deliveries[0].Outcome)
}

// dropper is a Mentions whose handler drops every event.
type dropper struct{ *slack.Mentions }

func (dropper) OnMention(channels.InboundContext, slack.MessageEvent) error { return nil }

func TestHubHandlerDropEndsTheSessionItStarted(t *testing.T) {
	ctx := context.Background()
	base := slack.NewMentions(webhook, nil, "")
	dropping := base.WithHandler(dropper{base})
	agent, declared, _ := hubAgent(t, []channels.Inbound{dropping})
	hub, err := hubchannels.NewHub(agent, declared)
	require.NoError(t, err)
	t.Cleanup(hub.Close)
	mention, err := slack.MentionFixture("hi", slack.FixtureOptions{Webhook: webhook})
	require.NoError(t, err)
	deliveries, err := hub.Deliver(ctx, mention)
	require.NoError(t, err)
	require.Len(t, deliveries, 1)
	assert.Equal(t, hubchannels.OutcomeDroppedByHandler, deliveries[0].Outcome)
	assert.Empty(t, deliveries[0].SessionID, "the session the router started for a dropped event ends at once")
}

// failing is a Mentions whose handler raises.
type failing struct{ *slack.Mentions }

func (failing) OnMention(channels.InboundContext, slack.MessageEvent) error {
	return errors.New("boom")
}

func TestHubHandlerErrorIsRaisedAndRetried(t *testing.T) {
	ctx := context.Background()
	base := slack.NewMentions(webhook, nil, "")
	agent, declared, _ := hubAgent(t, []channels.Inbound{base.WithHandler(failing{base})})
	hub, err := hubchannels.NewHub(agent, declared)
	require.NoError(t, err)
	t.Cleanup(hub.Close)
	mention, err := slack.MentionFixture("hi", slack.FixtureOptions{Webhook: webhook})
	require.NoError(t, err)
	deliveries, err := hub.Deliver(ctx, mention)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "boom")
	assert.Contains(t, err.Error(), "3 attempts")
	require.Len(t, deliveries, 1)
	assert.Equal(t, hubchannels.OutcomeDroppedByHandler, deliveries[0].Outcome)
}

func TestHubSessionOwnInboundGetsEventsInThatSessionOnly(t *testing.T) {
	ctx := context.Background()
	// An agent with no declared inbound, whose session starts holding one of its own.
	agent, _, _ := hubAgent(t, nil, script.Reply("ok"))
	own, err := slack.NewReactions(webhook, "eyes", channels.ThisSessionRule(), "")
	require.NoError(t, err)
	start, err := channels.New([]channels.Inbound{own}, nil)
	require.NoError(t, err)
	hub, err := hubchannels.NewHub(agent, channels.NewEmpty())
	require.NoError(t, err)
	t.Cleanup(hub.Close)
	session, err := hub.StartSession(ctx, start)
	require.NoError(t, err)
	inbounds := hub.Inbounds(session.ID())
	require.Len(t, inbounds, 1)
	assert.Regexp(t, `^slack\.reactions#[0-9a-f]{8}$`, inbounds[0])

	reaction, err := slack.ReactionFixture("eyes", "1.0", slack.FixtureOptions{Webhook: webhook})
	require.NoError(t, err)
	deliveries, err := hub.Deliver(ctx, reaction)
	require.NoError(t, err)
	require.Len(t, deliveries, 1)
	assert.Equal(t, hubchannels.OutcomeContinued, deliveries[0].Outcome)
	assert.Equal(t, session.ID(), deliveries[0].SessionID)
	assert.Empty(t, deliveries[0].Key, "a session's own inbound is not routed by a key")
}

func TestApplyPutsTheStateBackWhenTheSessionRefuses(t *testing.T) {
	// A handler that changed the state, then a session that refuses the prompt: the state is the one it had.
	agent, _, _ := hubAgent(t, nil, script.Reply("ok"))
	runtime, err := agents.NewLocalRuntime(agents.LocalRuntimeOptions{})
	require.NoError(t, err)
	session, err := agent.OnRuntime(runtime).StartSession(context.Background())
	require.NoError(t, err)
	runtime.Close()
	outcome := hubchannels.InboundOutcome{Prompt: "hello", State: map[string]any{"n": 1.0}}
	before := map[string]any{}
	_, state, err := hubchannels.Apply(context.Background(), session, "in", "dedup", outcome, before)
	require.Error(t, err)
	assert.Equal(t, before, state, "the state is put back so the next delivery starts from it")
}
