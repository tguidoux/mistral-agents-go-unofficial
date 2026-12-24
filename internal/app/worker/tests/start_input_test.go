package tests

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/worker"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

func TestReadStartInputAppliesTheSessionsCustomization(t *testing.T) {
	agent, _ := scriptedAgent(t)
	model := "other-model"
	effort := "high"
	instructions := "Be brief."
	maxIterations := 7
	input, err := worker.ReadStartInput(startInput(agent, "hi"), agent, false)
	require.NoError(t, err)
	assert.Equal(t, "test-model", input.Config.Model)
	assert.False(t, input.SessionV1)

	params := startInput(agent, "hi")
	params.Agent = &sessionworkflow.SessionAgentCustomization{Model: &model, ReasoningEffort: &effort,
		Instructions: &instructions, MaxIterations: &maxIterations}
	input, err = worker.ReadStartInput(params, agent, false)
	require.NoError(t, err)
	assert.Equal(t, "other-model", input.Config.Model, "the Session's model override reaches the harness")
	assert.Equal(t, "Be brief.", input.Config.Instructions)
	assert.Equal(t, 7, input.Config.MaxIterations)
	require.NotNil(t, input.Config.ReasoningEffort)
	assert.Equal(t, "high", *input.Config.ReasoningEffort)
}

func TestReadStartInputRefusesSealedValuesOnAnUnencryptedSession(t *testing.T) {
	agent, _ := scriptedAgent(t)
	params := startInput(agent, "hi")
	params.EncryptedAdditionalInstructions = map[string]any{"ciphertext": "sealed"}
	_, err := worker.ReadStartInput(params, agent, false)
	var refusal *worker.StartInputRefusal
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, sessionworkflow.FailureStartInputInvalid, refusal.Code)
	assert.NotContains(t, refusal.Message, "sealed", "the reason never quotes the input")
}

func TestReadStartInputRefusesSubagentsOnALegacyProtocolSession(t *testing.T) {
	agent, _ := scriptedAgent(t)
	params := startInput(agent, "hi")
	params.SubagentPolicy = &sessionworkflow.SubagentPolicy{ConcurrentChildTurnLimit: 2, MaxDepth: 1}
	_, err := worker.ReadStartInput(params, agent, true)
	var refusal *worker.StartInputRefusal
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, sessionworkflow.FailureStartInputInvalid, refusal.Code)
	assert.Contains(t, refusal.Message, "Session v1")
}

func TestReadStartInputRefusesAChildSessionWithoutAControlPlane(t *testing.T) {
	agent, _ := scriptedAgent(t)
	params := startInput(agent, "hi")
	params.ChildSession = map[string]any{"session_id": "child"}
	params.SubagentPolicy = &sessionworkflow.SubagentPolicy{ConcurrentChildTurnLimit: 2, MaxDepth: 1}
	_, err := worker.ReadStartInput(params, agent, false)
	var refusal *worker.StartInputRefusal
	require.ErrorAs(t, err, &refusal)
	assert.Contains(t, refusal.Message, "control-plane")
}

func TestReadStartInputRunsNoSubagentsWithoutAControlPlane(t *testing.T) {
	agent, _ := scriptedAgent(t)
	params := startInput(agent, "hi")
	params.SubagentPolicy = &sessionworkflow.SubagentPolicy{ConcurrentChildTurnLimit: 2, MaxDepth: 1}
	input, err := worker.ReadStartInput(params, agent, false)
	require.NoError(t, err)
	assert.Nil(t, input.SubagentPolicy, "without a control plane the Session runs no subagents")
}

func TestSessionWorkflowFailsWithTheRefusalCodeOfARefusedStartInput(t *testing.T) {
	agent, _ := scriptedAgent(t)
	env := newEnv(t, worker.Options{Agent: agent, IdleTimeoutSeconds: 3600})
	params := startInput(agent, "hi")
	params.EncryptedAdditionalInstructions = map[string]any{"ciphertext": "sealed"}
	var output sessionworkflow.SessionWorkflowOutput
	env.ExecuteWorkflow(testSessionWorkflow, params)
	require.NoError(t, env.GetWorkflowError(), "a refused start input is a failed Session, not a crashed Workflow")
	require.NoError(t, env.GetWorkflowResult(&output))
	require.NotNil(t, output.FailureCode)
	assert.Equal(t, sessionworkflow.FailureStartInputInvalid, *output.FailureCode)
	assert.Equal(t, sessionworkflow.TerminationFailed, *output.TerminationReason)
}

func TestSessionWorkflowRunsTheSessionsModelOverride(t *testing.T) {
	agent, model := scriptedAgent(t)
	modelName := "other-model"
	env := newEnv(t, worker.Options{Agent: agent, IdleTimeoutSeconds: 3600})
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow("submit_command", &sessionworkflow.SystemCommand{Type: "system", Action: "stop"})
	}, time.Second)
	params := startInput(agent, "hi")
	params.Agent = &sessionworkflow.SessionAgentCustomization{Model: &modelName}
	env.ExecuteWorkflow(testSessionWorkflow, params)
	require.NoError(t, env.GetWorkflowError())
	require.NoError(t, model.AssertConsumed())
}

type repositoryInput struct {
	Name string `json:"name"`
}

func (repositoryInput) InputID() string { return "repository" }

func TestReadStartInputAddsTheAdditionalInstructionsAndBindsTheInputs(t *testing.T) {
	tool, err := agents.NewTool("read_repo", func(ctx context.Context, _ struct{}) (string, error) { return "", nil },
		agents.ToolDescription("Read."), agents.ToolDepends(agents.Depends[repositoryInput]()))
	require.NoError(t, err)
	base, err := agents.New("test-model", agents.WithInstructions("You are a test."), agents.WithTools(tool),
		agents.WithBuiltins(*agents.BuiltinsNone()))
	require.NoError(t, err)

	// A Session that leaves out an input the agent declares can never run (Python SessionInputsUnresolvedError).
	_, err = worker.ReadStartInput(startInput(base, "hi"), base, false)
	var refusal *worker.StartInputRefusal
	require.ErrorAs(t, err, &refusal)
	assert.Equal(t, sessionworkflow.FailureSessionInputsUnresolved, refusal.Code)
	assert.Equal(t, "Missing required session inputs: tool 'read_repo' requires 'repository'", refusal.Message)

	params := startInput(base, "hi")
	params.SessionInputs = map[string]any{"repository": map[string]any{"name": "openaws"}}
	params.Agent = &sessionworkflow.SessionAgentCustomization{AdditionalInstructions: "Answer in French."}
	input, err := worker.ReadStartInput(params, base, false)
	require.NoError(t, err)
	assert.Equal(t, "You are a test.\n\nAnswer in French.", input.Config.Instructions)
	assert.JSONEq(t, `{"name":"openaws"}`, string(input.SessionInputs["repository"]))
}
