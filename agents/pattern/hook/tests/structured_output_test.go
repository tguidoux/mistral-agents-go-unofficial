package tests

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	patternHook "github.com/tguidoux/mistral-agents-go-unofficial/agents/pattern/hook"
	script "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
)

type City struct {
	Name    string `json:"name"`
	Country string `json:"country"`
}

func run(t *testing.T, hook *patternHook.StructuredOutputHook[City], steps ...script.Step) (agents.TurnState,
	*script.ScriptedModel) {
	t.Helper()
	agent, err := agents.New("mistral-medium-latest", agents.WithHooks(hook.Hook), agents.WithMaxIterations(4))
	require.NoError(t, err)
	model := script.NewScriptedModel(steps...)
	overridden, err := agent.Override(model)
	require.NoError(t, err)
	runtime, err := agents.NewLocalRuntime(agents.LocalRuntimeOptions{})
	require.NoError(t, err)
	t.Cleanup(runtime.Close)
	state, err := overridden.OnRuntime(runtime).Run(context.Background(), agents.UserText("Capital of France?"))
	require.NoError(t, err)
	return state, model
}

func TestStructuredOutputHookAddsSchemaToPrompt(t *testing.T) {
	hook, err := patternHook.NewStructuredOutputHook[City](nil)
	require.NoError(t, err)
	state, model := run(t, hook, script.Reply(`{"name":"Paris","country":"France"}`))
	done, ok := state.(agents.Completed)
	require.True(t, ok, "%T", state)
	var answer string
	require.NoError(t, json.Unmarshal(done.Output, &answer))
	assert.JSONEq(t, `{"name":"Paris","country":"France"}`, answer)
	transcript := model.Transcript(0)
	require.Len(t, transcript, 2)
	assert.Contains(t, transcript[1], "Return the final answer as one JSON object that matches the JSON Schema below.")
	assert.Contains(t, transcript[1], `"name"`)
	assert.Contains(t, transcript[1], `"country"`)
}

func TestStructuredOutputHookRetriesThenAccepts(t *testing.T) {
	hook, err := patternHook.NewStructuredOutputHook[City](nil)
	require.NoError(t, err)
	state, model := run(t, hook, script.Reply("not json"), script.Reply(`{"name":"Paris"}`),
		script.Reply(`{"name":"Paris","country":"France"}`))
	done, ok := state.(agents.Completed)
	require.True(t, ok, "%T", state)
	// Without an output_type, the final answer is the reply's text, as a JSON string.
	var answer string
	require.NoError(t, json.Unmarshal(done.Output, &answer))
	assert.JSONEq(t, `{"name":"Paris","country":"France"}`, answer)
	require.NoError(t, model.AssertConsumed())
	// The retried reply leaves the model's view (Python): the feedback quotes it.
	feedback := model.Transcript(1)
	require.Len(t, feedback, 3)
	assert.Contains(t, feedback[2], "Your previous answer is not valid JSON. Return only a corrected JSON object.")
	assert.Contains(t, feedback[2], "Previous answer:\nnot json")
	feedback = model.Transcript(2)
	assert.Contains(t, feedback[len(feedback)-1], "Your previous answer does not match the required JSON Schema.")
}

func TestStructuredOutputHookGivesUpAfterMaxRetries(t *testing.T) {
	hook, err := patternHook.NewStructuredOutputHook[City](nil)
	require.NoError(t, err)
	state, model := run(t, hook, script.Reply("a"), script.Reply("b"), script.Reply("c"))
	done, ok := state.(agents.Completed)
	require.True(t, ok, "%T", state)
	// The third answer is accepted unchecked: the hook ran out of retries (two).
	var answer string
	require.NoError(t, json.Unmarshal(done.Output, &answer))
	assert.Equal(t, "c", answer)
	assert.Equal(t, 3, model.Used())
}

func TestStructuredOutputHookRejectsOnLimit(t *testing.T) {
	hook, err := patternHook.NewStructuredOutputHook[City](&patternHook.StructuredOutputHookOptions{
		MaxRetries: agents.Int(0), OnLimit: patternHook.OnLimitReject})
	require.NoError(t, err)
	state, _ := run(t, hook, script.Reply("garbage"))
	failed, ok := state.(agents.Failed)
	require.True(t, ok, "%T", state)
	assert.Contains(t, failed.Error.Message, "The final answer is not valid JSON. Output model: City.")
	assert.Contains(t, failed.Error.Message, "Last answer:\ngarbage")
}

func TestStructuredOutputHookDisabledAndNoSchemaInPrompt(t *testing.T) {
	hook, err := patternHook.NewStructuredOutputHook[City](&patternHook.StructuredOutputHookOptions{
		Enabled: agents.Bool(false)})
	require.NoError(t, err)
	state, model := run(t, hook, script.Reply("anything"))
	assert.IsType(t, agents.Completed{}, state)
	assert.NotContains(t, model.Transcript(0)[1], "JSON Schema")

	hook, err = patternHook.NewStructuredOutputHook[City](&patternHook.StructuredOutputHookOptions{
		SchemaInPrompt: agents.Bool(false)})
	require.NoError(t, err)
	state, model = run(t, hook, script.Reply("anything"), script.Reply(`{"name":"x","country":"y"}`))
	assert.IsType(t, agents.Completed{}, state)
	assert.NotContains(t, model.Transcript(0)[1], "JSON Schema")
	correction := model.Transcript(1)
	assert.Contains(t, correction[len(correction)-1], "JSON Schema", "corrections still include it: %q", correction)
}

func TestStructuredOutputHookRefusesBadOptions(t *testing.T) {
	_, err := patternHook.NewStructuredOutputHook[City](&patternHook.StructuredOutputHookOptions{MaxRetries: agents.Int(-1)})
	var sdkErr *agents.SdkError
	require.True(t, errors.As(err, &sdkErr), "%v", err)
	assert.Contains(t, err.Error(), "max_retries")
	_, err = patternHook.NewStructuredOutputHook[City](&patternHook.StructuredOutputHookOptions{OnLimit: "nope"})
	require.True(t, errors.As(err, &sdkErr), "%v", err)
	assert.Contains(t, err.Error(), "on_limit")
}

func TestStructuredOutputHookAcceptsExtraFields(t *testing.T) {
	// As Pydantic's model_validate_json, a field the output type does not declare is ignored.
	hook, err := patternHook.NewStructuredOutputHook[City](nil)
	require.NoError(t, err)
	state, model := run(t, hook, script.Reply(`{"name":"Paris","country":"France","extra":1}`))
	done, ok := state.(agents.Completed)
	require.True(t, ok, "%T", state)
	var answer string
	require.NoError(t, json.Unmarshal(done.Output, &answer))
	assert.JSONEq(t, `{"name":"Paris","country":"France","extra":1}`, answer, "the answer is kept as given")
	require.NoError(t, model.AssertConsumed())
}
