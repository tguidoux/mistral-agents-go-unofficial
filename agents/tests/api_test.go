package tests

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistralai-agents-go/agents"
	script "github.com/tguidoux/mistralai-agents-go/agents/testing"
)

func loadedHandle(t *testing.T) *agents.Agent {
	t.Helper()
	handle, err := agents.LoadFrom(agents.LoadFromOptions{AgentName: "support", ServerURL: "https://example.invalid",
		APIKey: "k"})
	require.NoError(t, err)
	return handle
}

func TestWithOnDeploymentHandleKeepsTheDeployment(t *testing.T) {
	handle := loadedHandle(t)
	copied, err := handle.With(agents.WithDescription("d"))
	require.NoError(t, err)
	assert.Equal(t, "support", copied.Name())
	require.NotNil(t, copied.Remote())
	assert.Same(t, handle.Remote(), copied.Remote())

	other, err := handle.WithModel("mistral-small-latest")
	require.NoError(t, err)
	assert.Equal(t, "support", other.Name())
	assert.Same(t, handle.Remote(), other.Remote())
}

func TestOverrideOnDeploymentHandleIsRefused(t *testing.T) {
	_, err := loadedHandle(t).Override(script.NewScriptedModel(script.Reply("hi")))
	assert.Equal(t, "Agent.override works only on a local Agent, not on a deployment handle", sdkMessage(t, err))
}

func TestGettersReturnCopies(t *testing.T) {
	on := true
	agent, err := agents.New("m", agents.WithMaxIterations(3), agents.WithTemperature(0.5),
		agents.WithInstructions("be brief"), agents.WithBuiltins(agents.Builtins{Skills: &on}),
		agents.WithPermissionPolicy(agents.PermissionPolicy{Default: agents.PermissionAllow,
			Rules: []agents.PermissionRule{{Tools: []string{"a.*"}, Decision: agents.PermissionDeny}}}),
		agents.WithSubagentPolicy(agents.DefaultSubagentPolicy()),
		agents.WithBashTimeout(agents.BashTimeout{DefaultSeconds: 10, MaxSeconds: 20}))
	require.NoError(t, err)

	*agent.MaxIterations() = -1
	*agent.Temperature() = 9
	*agent.Instructions() = "changed"
	*agent.Builtins().Skills = false
	agent.PermissionPolicy().Rules[0].Tools[0] = "b.*"
	agent.PermissionPolicy().Rules = nil
	agent.SubagentPolicy().MaxDepth = 99
	agent.BashTimeout().MaxSeconds = 1

	assert.Equal(t, 3, *agent.MaxIterations())
	assert.InDelta(t, 0.5, *agent.Temperature(), 0)
	assert.Equal(t, "be brief", *agent.Instructions())
	assert.True(t, *agent.Builtins().Skills)
	require.Len(t, agent.PermissionPolicy().Rules, 1)
	assert.Equal(t, "a.*", agent.PermissionPolicy().Rules[0].Tools[0])
	assert.Equal(t, 2, agent.SubagentPolicy().MaxDepth)
	assert.Equal(t, int64(20), agent.BashTimeout().MaxSeconds)
}

func TestSubagentPolicyZeroFieldsTakeTheDefaults(t *testing.T) {
	agent, err := agents.New("m", agents.WithSubagentPolicy(agents.SubagentPolicy{MaxDepth: 3}))
	require.NoError(t, err)
	policy := agent.SubagentPolicy()
	assert.Equal(t, 10, policy.ConcurrentChildTurnLimit)
	assert.Equal(t, 3, policy.MaxDepth)
	assert.Equal(t, agents.IdleStartsDirectChildren, policy.IdleMessageStarts)

	_, err = agents.New("m", agents.WithSubagentPolicy(agents.SubagentPolicy{MaxDepth: -1}))
	assert.Contains(t, sdkMessage(t, err), "max_depth")
}

func TestWithOutputOfSurfacesSchemaErrors(t *testing.T) {
	agent, model := scripted(t, newAgent(t), script.Reply("{}"))
	_, err := agent.Run(context.Background(), agents.UserText("hi"), agents.WithOutputOf[chan int]())
	assert.Contains(t, sdkMessage(t, err), "output_type must be a Pydantic model class")
	assert.Equal(t, 0, model.Used())

	_, err = agent.Run(context.Background(), agents.UserText("hi"), agents.WithOutputOf[[]string]())
	assert.Contains(t, sdkMessage(t, err), "output_type must be a Pydantic model class, not []string")
	assert.Equal(t, 0, model.Used())

	session, err := agent.StartSession(context.Background())
	require.NoError(t, err)
	_, _, err = session.StartTurn(context.Background(), agents.UserText("hi"), agents.WithOutputOf[[]string]())
	assert.Contains(t, sdkMessage(t, err), "output_type must be a Pydantic model class")
}

func TestRunAsRefusesANonObjectType(t *testing.T) {
	agent, model := scripted(t, newAgent(t), script.Reply(`["a"]`))
	_, _, err := agents.RunAs[[]string](context.Background(), agent, agents.UserText("hi"))
	assert.Contains(t, sdkMessage(t, err), "output_type must be a Pydantic model class, not []string")
	assert.Equal(t, 0, model.Used())
}

func TestSubagentGettersReturnCopies(t *testing.T) {
	off, four := false, 4
	sub, err := agents.NewSubagent("helper", "helps", "be helpful", agents.SubagentOptions{MaxIterations: &four,
		Builtins: &agents.Builtins{Skills: &off}})
	require.NoError(t, err)
	four = 0
	*sub.MaxIterations() = 0
	*sub.Builtins().Skills = true
	assert.Equal(t, 4, *sub.MaxIterations())
	assert.False(t, *sub.Builtins().Skills)
}

// memoryJournal is a journal a user writes: it names only package agents.
type memoryJournal struct {
	saved map[string][]byte
	id    string
}

func (j memoryJournal) Load() ([]byte, error) { return j.saved[j.id], nil }
func (j memoryJournal) Save(state []byte) error {
	j.saved[j.id] = append([]byte(nil), state...)
	return nil
}

func TestLocalRuntimeTakesAUserJournal(t *testing.T) {
	saved := map[string][]byte{}
	journals := agents.JournalFactory(func(sessionID string) (agents.Journal, error) {
		return memoryJournal{saved: saved, id: sessionID}, nil
	})
	model := script.NewScriptedModel(script.Reply("First."), script.Reply("Second."))
	base, err := newAgent(t).Override(model)
	require.NoError(t, err)

	first, err := agents.NewLocalRuntime(agents.LocalRuntimeOptions{Journals: journals})
	require.NoError(t, err)
	state, err := base.OnRuntime(first).Run(context.Background(), agents.UserText("Hi"))
	require.NoError(t, err)
	first.Close()
	sessionID := state.Record().SessionID
	assert.NotEmpty(t, saved[sessionID])

	second := newRuntime(t, agents.LocalRuntimeOptions{Journals: journals})
	session, err := base.OnRuntime(second).GetSession(context.Background(), sessionID)
	require.NoError(t, err)
	next, _, err := session.Run(context.Background(), agents.UserText("Again"))
	require.NoError(t, err)
	assert.Equal(t, "Second.", text(completed(t, next)))
}

func TestReplyWithUsageTakesAPublicUsage(t *testing.T) {
	agent, _ := scripted(t, newAgent(t), script.ReplyWithUsage("Hi.", script.Usage{InputTokens: 12, OutputTokens: 3}))
	state, err := agent.Run(context.Background(), agents.UserText("Hi"))
	require.NoError(t, err)
	assert.Equal(t, "Hi.", text(completed(t, state)))
}
