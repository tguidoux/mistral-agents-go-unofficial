package tests

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	agentstesting "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
	"github.com/tguidoux/mistral-agents-go-unofficial/examples/internal/outcome"
)

type weatherIn struct {
	City string `json:"city" jsonschema:"description=The city to look up."`
}

type person struct {
	Name string `json:"name"`
	Age  int    `json:"age" jsonschema:"minimum=0"`
}

// TestReadmeHelloWorld runs the README's hello world with a scripted model.
func TestReadmeHelloWorld(t *testing.T) {
	agent, err := agents.New("mistral-large-4")
	require.NoError(t, err)
	model := agentstesting.NewScriptedModel(agentstesting.Reply("Hello!"))
	agent, err = agent.Override(model)
	require.NoError(t, err)

	state, err := agent.Run(context.Background(), agents.UserText("Say hello"))
	require.NoError(t, err)
	require.NotNil(t, state.Record().Text)
	assert.Equal(t, "Hello!", *state.Record().Text)
	require.NoError(t, model.AssertConsumed())
}

// TestReadmeToolRoundTrip runs the README's tool example: the model calls the tool, reads its result, answers.
func TestReadmeToolRoundTrip(t *testing.T) {
	weather, err := agents.NewTool("get_weather", func(ctx context.Context, in weatherIn) (string, error) {
		return "Sunny in " + in.City, nil
	}, agents.ToolDescription("Get the weather of a city."))
	require.NoError(t, err)
	agent, err := agents.New("mistral-large-4", agents.WithTools(weather))
	require.NoError(t, err)
	// With programmatic tool calling on (the default), the model reaches a tool from run_typescript.
	model := agentstesting.NewScriptedModel(
		agentstesting.RunTypescript("async function main() {\n  return await tools.client.get_weather({\"city\": \"Paris\"});\n}"),
		agentstesting.Reply("It is sunny in Paris."),
	)
	agent, err = agent.Override(model)
	require.NoError(t, err)

	state, err := agent.Run(context.Background(), agents.UserText("What's the weather in Paris?"))
	require.NoError(t, err)
	require.NotNil(t, state.Record().Text)
	assert.Equal(t, "It is sunny in Paris.", *state.Record().Text)
	require.NoError(t, model.AssertConsumed())
}

// TestReadmeStructuredOutput decodes the answer into a struct.
func TestReadmeStructuredOutput(t *testing.T) {
	agent, err := agents.New("mistral-large-4")
	require.NoError(t, err)
	model := agentstesting.NewScriptedModel(agentstesting.Reply(`{"name": "Ada Lovelace", "age": 36}`))
	agent, err = agent.Override(model)
	require.NoError(t, err)

	who, _, err := agents.RunAs[person](context.Background(), agent, agents.UserText("Ada Lovelace, in a struct."))
	require.NoError(t, err)
	assert.Equal(t, person{Name: "Ada Lovelace", Age: 36}, who)
	require.NoError(t, model.AssertConsumed())
}

// TestOutcomeExplainsAFailedTurn checks the examples print why a turn did not answer, not only its type.
func TestOutcomeExplainsAFailedTurn(t *testing.T) {
	code := "model_error"
	err := outcome.Check(agents.Failed{
		TurnRecord: agents.TurnRecord{TurnID: "t1"},
		Error:      agents.ProtocolError{Message: "the provider refused the request", Code: &code},
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the provider refused the request")
	assert.Contains(t, err.Error(), "model_error")

	assert.ErrorContains(t, outcome.Check(agents.Interrupted{Cause: "user"}), "interrupted: user")
	stop := agents.StopIterationLimit
	assert.ErrorContains(t, outcome.Check(agents.Completed{StopReason: &stop}), "iteration_limit")
	assert.NoError(t, outcome.Check(agents.Completed{}))
}
