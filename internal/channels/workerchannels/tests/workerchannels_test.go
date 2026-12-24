package tests

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/workflow"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels/github"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels/slack"
	script "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/worker"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/channels/workerchannels"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

var webhook = channels.Webhook{ID: "11111111-1111-1111-1111-111111111111"}

func channelAgent(t *testing.T, inbounds []channels.Inbound, steps ...script.Step) (*agents.Agent, *script.ScriptedModel) {
	t.Helper()
	declared, err := channels.New(inbounds, nil)
	require.NoError(t, err)
	agent, err := agents.New("mistral-medium-latest", agents.WithName("chan-agent"), agents.WithChannels(declared),
		agents.WithBuiltins(*agents.BuiltinsNone()))
	require.NoError(t, err)
	model := script.NewScriptedModel(steps...)
	overridden, err := agent.Override(model)
	require.NoError(t, err)
	return overridden, model
}

func deliveryOf(event channels.WebhookEvent, inboundID string) sessionworkflow.InboundEventDelivery {
	eventType := event.EventType
	return sessionworkflow.InboundEventDelivery{InboundID: inboundID, DedupKey: event.DedupKey, EventType: &eventType,
		Body: event.Body}
}

func TestInboundsRunTheSlackHandlerAsTheWorkerRunsIt(t *testing.T) {
	agent, _ := channelAgent(t, []channels.Inbound{slack.NewMentions(webhook, nil, "")})
	inbounds, err := workerchannels.NewInbounds(agent, "chan-agent")
	require.NoError(t, err)
	assert.Equal(t, []string{"slack.mentions"}, inbounds.InboundIDs())
	mention, err := slack.MentionFixture("deploy please", slack.FixtureOptions{Webhook: webhook})
	require.NoError(t, err)
	outcome, err := inbounds.RunHandler(context.Background(), worker.InboundHandlerRequest{WorkflowName: "w",
		Delivery: deliveryOf(mention, "slack.mentions"), StartsSession: true})
	require.NoError(t, err)
	require.NotNil(t, outcome.Prompt)
	assert.Contains(t, *outcome.Prompt, "mentioned you in Slack")
	require.NotNil(t, outcome.Context)
	assert.Contains(t, *outcome.Context, "deploy please")

	_, err = inbounds.RunHandler(context.Background(), worker.InboundHandlerRequest{WorkflowName: "w",
		Delivery: sessionworkflow.InboundEventDelivery{InboundID: "unknown", DedupKey: "k"}})
	var refused *worker.InboundEventRefusedError
	require.ErrorAs(t, err, &refused)
}

func TestInboundsDropAnEventOfAPerRuleThatCreatesNoSessionWhenItStartsOne(t *testing.T) {
	agent, _ := channelAgent(t, []channels.Inbound{slack.NewMessages(webhook,
		channels.Per(slack.ThreadKey, false), "")})
	inbounds, err := workerchannels.NewInbounds(agent, "chan-agent")
	require.NoError(t, err)
	message, err := slack.MessageFixture("hello", slack.FixtureOptions{Webhook: webhook, Thread: "1700000000.000001"})
	require.NoError(t, err)
	outcome, err := inbounds.RunHandler(context.Background(), worker.InboundHandlerRequest{
		Delivery: deliveryOf(message, inbounds.InboundIDs()[0]), StartsSession: true})
	require.NoError(t, err)
	assert.Nil(t, outcome.Prompt)
}

// sessionWorkflow is the worker's Session Workflow under a test name.
func sessionWorkflow(ctx workflow.Context, params sessionworkflow.SessionWorkflowStartInput) (sessionworkflow.SessionWorkflowOutput, error) {
	return worker.SessionWorkflow(ctx, params)
}

func TestAServedSessionRunsAGitHubEventThroughItsInbound(t *testing.T) {
	agent, model := channelAgent(t, []channels.Inbound{github.NewIssues(webhook, nil, "")}, script.Reply("Triaged."))
	inbounds, err := workerchannels.NewInbounds(agent, "chan-agent")
	require.NoError(t, err)
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.SetTestTimeout(30 * time.Second)
	env.RegisterWorkflowWithOptions(sessionWorkflow, workflow.RegisterOptions{Name: "chan-agent"})
	worker.RegisterActivitiesForTest(env, worker.Options{Agent: agent, IdleTimeoutSeconds: 3600,
		InboundRouter: inbounds, OutboundSink: workerchannels.NewOutbounds(agent)})
	issue, err := github.IssueFixture(github.IssueFixtureOptions{Title: "Crash on start", Body: "It crashes.",
		Webhook: webhook})
	require.NoError(t, err)
	inboundID := inbounds.InboundIDs()[0]
	var delivered error
	env.RegisterDelayedCallback(func() {
		env.UpdateWorkflow(sessionworkflow.DeliverInboundEventUpdateName, "d1", &testsuite.TestUpdateCallback{
			OnAccept: func() {}, OnReject: func(err error) { delivered = err },
			OnComplete: func(_ any, err error) { delivered = err },
		}, deliveryOf(issue, inboundID))
	}, time.Second)
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow("submit_command", &sessionworkflow.SystemCommand{Type: "system", Action: "stop"})
	}, 3*time.Second)
	env.ExecuteWorkflow(sessionWorkflow, sessionworkflow.SessionWorkflowStartInput{
		SessionID: "33333333-3333-4333-8333-333333333333", ApplicationID: "app", AgentID: "agent",
		AgentName: "chan-agent", CreatedAt: "2026-01-01T00:00:00Z",
		InboundStart: &sessionworkflow.InboundSessionStart{InboundID: inboundID}})
	require.NoError(t, env.GetWorkflowError())
	require.NoError(t, delivered)
	require.NoError(t, model.AssertConsumed())
	transcript := strings.Join(model.Transcript(0), "\n")
	assert.Contains(t, transcript, "Crash on start", "the model reads the handler's prompt and context")
}

// localSession is the mailbox's in-process Session.
type localSession struct {
	mu      sync.Mutex
	prompts []string
}

func (s *localSession) ID() string { return "local" }
func (s *localSession) Admit(_ context.Context, delivery sessionworkflow.InboundEventDelivery, prompt string,
	_ *string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prompts = append(s.prompts, prompt)
	return "turn-" + delivery.DedupKey, nil
}
func (s *localSession) TurnRunning(context.Context, string) (bool, error) { return false, nil }
func (s *localSession) Cancel(context.Context) error                      { return nil }

func TestAMailboxRunsASlackEventThroughTheAgentsInbound(t *testing.T) {
	agent, _ := channelAgent(t, []channels.Inbound{slack.NewMentions(webhook, nil, "")})
	inbounds, err := workerchannels.NewInbounds(agent, "chan-agent")
	require.NoError(t, err)
	host := worker.NewMailboxHost()
	session := &localSession{}
	name, run, err := worker.BuildMailboxWorkflow(worker.MailboxConfig{AgentName: "chan-agent"}, host,
		func(context.Context) (worker.MailboxSession, error) { return session, nil }, inbounds)
	require.NoError(t, err)
	var suite testsuite.WorkflowTestSuite
	env := suite.NewTestWorkflowEnvironment()
	env.SetTestTimeout(30 * time.Second)
	env.RegisterWorkflowWithOptions(run, workflow.RegisterOptions{Name: name})
	worker.RegisterMailboxActivities(env, host)
	worker.RegisterActivitiesForTest(env, worker.Options{SharedWorker: true})
	mention, err := slack.MentionFixture("ship it", slack.FixtureOptions{Webhook: webhook})
	require.NoError(t, err)
	var delivered error
	env.RegisterDelayedCallback(func() {
		env.UpdateWorkflow(sessionworkflow.DeliverInboundEventUpdateName, "d1", &testsuite.TestUpdateCallback{
			OnAccept: func() {}, OnReject: func(err error) { delivered = err },
			OnComplete: func(_ any, err error) { delivered = err },
		}, deliveryOf(mention, "slack.mentions"))
	}, time.Second)
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow("submit_command", &sessionworkflow.SystemCommand{Type: "system", Action: "stop"})
	}, 3*time.Second)
	env.ExecuteWorkflow(run, sessionworkflow.SessionWorkflowStartInput{SessionID: "44444444-4444-4444-8444-444444444444",
		AgentName: "chan-agent", CreatedAt: "2026-01-01T00:00:00Z",
		InboundStart: &sessionworkflow.InboundSessionStart{InboundID: "slack.mentions"}})
	require.NoError(t, env.GetWorkflowError())
	require.NoError(t, delivered)
	require.Len(t, session.prompts, 1)
	assert.Contains(t, session.prompts[0], "mentioned you in Slack")
}

func TestOutboundsSendNothingForAnAgentWithoutOutbounds(t *testing.T) {
	agent, _ := channelAgent(t, []channels.Inbound{slack.NewMentions(webhook, nil, "")})
	sink := workerchannels.NewOutbounds(agent)
	require.NoError(t, sink.OnEvent(context.Background(), "s", []byte(`{"type":"turn_started","id":"e","session_id":"s"}`)))
}
