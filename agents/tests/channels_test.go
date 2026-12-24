package tests

import (
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels/github"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels/slack"
	script "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
)

var channelsWebhook = channels.Webhook{ID: "11111111-1111-1111-1111-111111111111"}

func TestAgentChannelsInboundsAreDeclared(t *testing.T) {
	declared, err := channels.New([]channels.Inbound{slack.NewMentions(channelsWebhook, nil, "")}, nil)
	require.NoError(t, err)
	agent, err := agents.New("mistral-medium-latest", agents.WithChannels(declared))
	require.NoError(t, err)
	assert.NotNil(t, agent.Channels())
	inputs, err := agent.Channels().InboundInputs()
	require.NoError(t, err)
	require.Len(t, inputs, 1)
	assert.Equal(t, "slack.mentions", inputs[0].ID)
}

func TestAgentChannelsRefusedDeclarations(t *testing.T) {
	own, err := slack.NewReactions(channelsWebhook, "eyes", channels.ThisSessionRule(), "")
	require.NoError(t, err)
	cases := map[string]func() *channels.Channels{
		"a session's own rule": func() *channels.Channels {
			c, _ := channels.New([]channels.Inbound{own}, nil)
			return c
		},
		"two inbounds with one id": func() *channels.Channels {
			c, _ := channels.New([]channels.Inbound{slack.NewMentions(channelsWebhook, nil, "same"),
				slack.NewMessages(channelsWebhook, nil, "same")}, nil)
			return c
		},
	}
	for name, build := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := agents.New("mistral-medium-latest", agents.WithChannels(build()))
			require.Error(t, err)
			var sdk *agents.SdkError
			if errors.As(err, &sdk) {
				assert.True(t, errors.Is(err, agents.ErrSdk))
			} else {
				var inbound *channels.InboundError
				assert.True(t, errors.As(err, &inbound), "%v", err)
			}
		})
	}
}

// thread is an outbound built on OutboundBase.
type thread struct {
	channels.OutboundBase
	Channel string
}

func (t *thread) ClassPath() string { return "example:thread" }

func TestAgentChannelsOutboundsAreUnsupported(t *testing.T) {
	out := &thread{Channel: "C1"}
	out.OutboundType = "example.thread"
	declared, err := channels.New(nil, []channels.Outbound{out})
	require.NoError(t, err)
	_, err = agents.New("mistral-medium-latest", agents.WithChannels(declared))
	require.Error(t, err)
	var unsupported *agents.OutboundUnsupportedError
	require.True(t, errors.As(err, &unsupported), "%v", err)
	assert.Equal(t, "unsupported", unsupported.Code)
	assert.Contains(t, err.Error(), "Outbounds are not supported yet")
	assert.True(t, errors.Is(err, agents.ErrAgents))
	var tool *agents.ToolError
	assert.True(t, errors.As(err, &tool))

	// Too many outbounds, or two with one id, are refused before that.
	many := make([]channels.Outbound, 0, channels.SessionOutboundsMax+1)
	for i := 0; i <= channels.SessionOutboundsMax; i++ {
		o := &thread{Channel: string(rune('a' + i))}
		o.OutboundType = "example.thread"
		many = append(many, o)
	}
	_, err = channels.New(nil, many)
	var outboundErr *channels.OutboundError
	require.ErrorAs(t, err, &outboundErr)
	assert.Equal(t, channels.CodeTooManyOutbounds, outboundErr.Code)

	// A session cannot start with outbounds of its own either.
	_, err = agents.SessionChannelsOf(declared)
	require.ErrorAs(t, err, &unsupported)
}

func TestAgentChannelsRefuseUserIdentity(t *testing.T) {
	declared, err := channels.New([]channels.Inbound{slack.NewMentions(channelsWebhook, nil, "")}, nil)
	require.NoError(t, err)
	// A connector with run_as='auto' borrows the session user's identity.
	auto, err := agents.NewConnector("github")
	require.NoError(t, err)
	_, err = agents.New("mistral-medium-latest", agents.WithChannels(declared), agents.WithConnectors(auto))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "declares inbounds, but it acts as the session's user through connectors with "+
		"run_as='auto'")
	assert.Contains(t, err.Error(), "run_as='deployment'")
	// With run_as='deployment', the inbounds are accepted.
	deployment, err := agents.NewConnector("github", agents.ConnectorAs(agents.ConnectorRunAsDeployment))
	require.NoError(t, err)
	_, err = agents.New("mistral-medium-latest", agents.WithChannels(declared), agents.WithConnectors(deployment))
	require.NoError(t, err)
	// File uploads borrow it too.
	_, err = agents.New("mistral-medium-latest", agents.WithChannels(declared), agents.WithFileUploads(true))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Agent(file_uploads=True)")
}

// cards is an interactive outbound: anyone who sees its cards can click them.
type cards struct {
	channels.OutboundBase
}

func (c *cards) ClassPath() string { return "example:cards" }

func TestAgentChannelsRefuseInteractiveOutboundsForUserIdentity(t *testing.T) {
	out := &cards{}
	out.OutboundType = "example.cards"
	out.OutboundInteractive = &channels.Interactive{Match: "type == 'block_actions'", Key: "container.message_ts"}
	declared, err := channels.New(nil, []channels.Outbound{out})
	require.NoError(t, err)
	auto, err := agents.NewConnector("github")
	require.NoError(t, err)
	_, err = agents.New("mistral-medium-latest", agents.WithChannels(declared), agents.WithConnectors(auto))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "declares the interactive outbound(s) 'example.cards#")
	assert.Contains(t, err.Error(), "anyone who sees their cards could approve a tool")
}

func TestAgentChannelsMergeTheInboundInstructions(t *testing.T) {
	declared, err := channels.New([]channels.Inbound{github.NewIssues(channelsWebhook, nil, "")}, nil)
	require.NoError(t, err)
	agent, err := agents.New("mistral-medium-latest", agents.WithChannels(declared),
		agents.WithKeyedInstruction("mistral.channels.github.mark", "the agent's own wins"))
	require.NoError(t, err)
	values, order := agent.KeyedInstructions()
	assert.Equal(t, "the agent's own wins", values["mistral.channels.github.mark"])
	assert.Equal(t, []string{"mistral.channels.github.mark"}, order)
	// Without a key of its own, the inbound's instruction reaches the model.
	plain, err := agents.New("mistral-medium-latest", agents.WithChannels(declared))
	require.NoError(t, err)
	overridden, model := scripted(t, plain, script.Reply("ok"))
	_, err = overridden.Run(ctx, agents.UserText("hi"))
	require.NoError(t, err)
	transcript := model.Transcript(0)
	joined := strings.Join(transcript, "\n")
	assert.Contains(t, joined, github.MarkerInstruction(plain.Name()))
}
