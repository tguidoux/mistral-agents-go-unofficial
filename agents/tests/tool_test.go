package tests

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
)

type Address struct {
	City string `json:"city" jsonschema:"description=The city"`
}

type WeatherInput struct {
	City     string            `json:"city" jsonschema:"description=City name\\, as written locally,minLength=1"`
	Unit     string            `json:"unit,omitempty" jsonschema:"enum=celsius|fahrenheit,default=\"celsius\""`
	Days     *int              `json:"days" jsonschema:"minimum=1,maximum=14"`
	When     time.Time         `json:"when"`
	Tags     []string          `json:"tags,omitempty"`
	Labels   map[string]int    `json:"labels,omitempty"`
	Home     Address           `json:"home"`
	Previous []Address         `json:"previous,omitempty"`
	Extra    json.RawMessage   `json:"extra,omitempty"`
	Skipped  string            `json:"-"`
	Meta     map[string]string `json:"meta" jsonschema:"optional"`
}

type Forecast struct {
	Summary string  `json:"summary"`
	High    float64 `json:"high"`
}

func TestNewToolBuildsSchemas(t *testing.T) {
	tool, err := agents.NewTool("get_weather", func(_ context.Context, in WeatherInput) (Forecast, error) {
		return Forecast{Summary: "sunny in " + in.City, High: 21.5}, nil
	}, agents.ToolDescription("Get the weather."), agents.ToolHints(agents.ToolAnnotations{ReadOnlyHint: true}))
	require.NoError(t, err)

	definition := tool.Definition()
	assert.Equal(t, "client.get_weather", tool.ToolID())
	assert.Equal(t, agents.ToolAccessProgrammatic, tool.ModelAccess())
	assert.True(t, tool.ModelAccessIsDefault())
	assert.Equal(t, agents.ToolAccessDirect, agents.ResolvedModelAccess(tool, false))
	assert.JSONEq(t, `{
		"type": "object",
		"title": "WeatherInput",
		"properties": {
			"city": {"type": "string", "description": "City name, as written locally", "minLength": 1},
			"unit": {"type": "string", "enum": ["celsius", "fahrenheit"], "default": "celsius"},
			"days": {"type": "integer", "minimum": 1, "maximum": 14},
			"when": {"type": "string", "format": "date-time"},
			"tags": {"type": "array", "items": {"type": "string"}},
			"labels": {"type": "object", "additionalProperties": {"type": "integer"}},
			"home": {"$ref": "#/$defs/Address"},
			"previous": {"type": "array", "items": {"$ref": "#/$defs/Address"}},
			"extra": {},
			"meta": {"type": "object", "additionalProperties": {"type": "string"}}
		},
		"required": ["city", "when", "home"],
		"$defs": {
			"Address": {
				"type": "object",
				"title": "Address",
				"properties": {"city": {"type": "string", "description": "The city"}},
				"required": ["city"]
			}
		}
	}`, string(definition.InputSchema))
	assert.JSONEq(t, `{"type":"object","title":"Forecast","properties":{"summary":{"type":"string"},"high":{"type":"number"}},"required":["summary","high"]}`,
		string(definition.OutputSchema))
	assert.True(t, definition.Annotations.ReadOnlyHint)

	result, err := tool.Call(context.Background(), nil, json.RawMessage(`{"city":"Paris","when":"2026-01-01T00:00:00Z","home":{"city":"Lyon"}}`))
	require.NoError(t, err)
	assert.Equal(t, Forecast{Summary: "sunny in Paris", High: 21.5}, result)
}

func TestNewToolWithContextGetsTheCallContext(t *testing.T) {
	tool, err := agents.NewToolWithContext("whoami", func(_ context.Context, tc *agents.ToolCallbackContext, _ struct{}) (string, error) {
		return tc.Session().ID + "/" + tc.ToolCallID(), nil
	}, agents.ToolDescription("Who am I."))
	require.NoError(t, err)
	assert.True(t, tool.TakesContext())
	assert.JSONEq(t, `{"type":"object","properties":{}}`, string(tool.Definition().InputSchema))
	assert.NotNil(t, tool.Definition().OutputSchema)

	result, err := tool.Call(context.Background(), nil, nil)
	require.NoError(t, err)
	assert.Equal(t, "local/local", result)

	tc := agents.NewToolCallbackContext(agents.CallbackSession{ID: "s1", TurnID: "t1"}, nil, "call-1", nil)
	result, err = tool.Call(context.Background(), tc, json.RawMessage(`{}`))
	require.NoError(t, err)
	assert.Equal(t, "s1/call-1", result)
}

func TestToolValidation(t *testing.T) {
	noop := func(context.Context, struct{}) (string, error) { return "", nil }
	cases := map[string]struct {
		name    string
		opts    []agents.ToolOption
		message string
	}{
		"name": {"1st", []agents.ToolOption{agents.ToolDescription("d")},
			"Tool name '1st' must be an identifier: letters, digits, _ and $, not starting with a digit, as in " +
				"name='get_weather'"},
		"core namespace": {"t", []agents.ToolOption{agents.ToolDescription("d"), agents.ToolNamespace("builtin")},
			"Tool 't': namespace 'builtin' holds the Harness's built-in tools; choose another"},
		"sdk namespace": {"t", []agents.ToolOption{agents.ToolDescription("d"), agents.ToolNamespace("connector_x")},
			"Tool 't': namespace 'connector_x' holds the SDK's connector and guardrail tools; choose another"},
		"bad namespace": {"t", []agents.ToolOption{agents.ToolDescription("d"), agents.ToolNamespace("my-ns")},
			"Tool 't': namespace 'my-ns' must be an identifier: letters, digits, _ and $, not starting with a digit, " +
				"as in namespace='billing'"},
		"description": {"t", nil, "Tool 't' needs a description: pass agents.ToolDescription(...)"},
		"access": {"t", []agents.ToolOption{agents.ToolDescription("d"), agents.ToolAccess("sometimes")},
			"Tool 't' model_access must be 'direct', 'programmatic' or 'both', not 'sometimes'"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := agents.NewTool(tc.name, noop, tc.opts...)
			assert.Equal(t, tc.message, sdkMessage(t, err))
		})
	}

	_, err := agents.NewTool("t", func(context.Context, string) (string, error) { return "", nil },
		agents.ToolDescription("d"))
	assert.Contains(t, sdkMessage(t, err), "input type string must be a struct")

	type private struct {
		Secret string `json:"_secret"`
	}
	_, err = agents.NewTool("t", func(context.Context, private) (string, error) { return "", nil },
		agents.ToolDescription("d"))
	assert.Equal(t, "Tool 't' parameter '_secret' starts with an underscore, which a tool argument cannot",
		sdkMessage(t, err))
}

func TestToolErrorsAndResults(t *testing.T) {
	toolError := agents.NewToolError("not found")
	result, err := agents.FailedToolResult(toolError, agents.ToolErrorsHide)
	require.NoError(t, err)
	assert.True(t, result.IsError)
	assert.Equal(t, "not found", result.Content.Text())

	result, err = agents.FailedToolResult(errors.New("boom"), agents.ToolErrorsHide)
	require.NoError(t, err)
	assert.Equal(t, agents.UnexpectedToolErrorText, result.Content.Text())

	result, err = agents.FailedToolResult(&agents.SdkError{AgentsError: agents.AgentsError{Message: "bad"}},
		agents.ToolErrorsShow)
	require.NoError(t, err)
	assert.Equal(t, "SdkError: bad", result.Content.Text())

	encoded, err := json.Marshal(agents.ToolResult{})
	require.NoError(t, err)
	assert.JSONEq(t, `{"content":[],"is_error":false,"meta":{}}`, string(encoded))

	tc := agents.NewClientToolAnswerContext(agents.CallbackSession{ID: "s"}, "c")
	err = tc.UpdateResult(context.Background(), agents.ToolResult{})
	assert.EqualError(t, err, "A client tool's answer has no running call whose result it could update: return the answer.")
}

type Lookup struct {
	OrderID string `json:"order_id"`
}

type Order struct {
	Status string `json:"status"`
}

func TestClientToolAndAnswers(t *testing.T) {
	lookup, err := agents.NewClientTool[Lookup, Order]("lookup_order", agents.ToolDescription("Look up an order."))
	require.NoError(t, err)
	assert.Equal(t, "client.lookup_order", lookup.ToolID())
	assert.NotNil(t, lookup.Definition().OutputSchema)

	callback := agents.OpenClientToolCall{
		CallbackHeader: agents.CallbackHeader{ID: "cb", Kind: agents.CallbackKindClientTool},
		Call: agents.ClientToolCall{Name: "client.lookup_order",
			Arguments: map[string]json.RawMessage{"order_id": json.RawMessage(`"42"`)}},
	}
	assert.True(t, lookup.Called(callback))
	in, err := lookup.Arguments(callback.Call)
	require.NoError(t, err)
	assert.Equal(t, "42", in.OrderID)

	answer := lookup.Answer(func(_ context.Context, _ *agents.ToolCallbackContext, in Lookup) (Order, error) {
		return Order{Status: "shipped " + in.OrderID}, nil
	})
	answers, err := agents.NewClientToolAnswers(nil, answer)
	require.NoError(t, err)
	found, ok := answers.Answer("client.lookup_order")
	require.True(t, ok)
	result, err := found.Call(context.Background(), nil, json.RawMessage(`{"order_id":"7"}`))
	require.NoError(t, err)
	assert.Equal(t, Order{Status: "shipped 7"}, result)

	_, err = agents.NewClientToolAnswers(nil, answer, answer)
	assert.Equal(t, "ClientToolAnswers answers 'client.lookup_order' twice", sdkMessage(t, err))

	agent, err := agents.New("m", agents.WithTools(lookup))
	require.NoError(t, err)
	assert.Len(t, agent.Tools(), 1)
}

type Repository struct {
	Name string `json:"name"`
}

func (Repository) InputID() string { return "repository" }

func TestSessionInputs(t *testing.T) {
	tool, err := agents.NewTool("repo", func(ctx context.Context, _ struct{}) (string, error) {
		repo, err := agents.SessionInputValue[Repository](ctx, "Tool repo")
		return repo.Name, err
	}, agents.ToolDescription("Repo."), agents.ToolDepends(agents.Depends[Repository]()))
	require.NoError(t, err)
	assert.Equal(t, []string{"repository"}, tool.RequiredInputIDs())

	_, err = tool.Call(context.Background(), nil, nil)
	assert.Equal(t, "Tool repo declares Session input 'repository' that was not delivered", sdkMessage(t, err))

	ctx := agents.ContextWithSessionInputs(context.Background(), map[string]json.RawMessage{"repository": json.RawMessage(`{"name":"openaws"}`)})
	result, err := tool.Call(ctx, nil, nil)
	require.NoError(t, err)
	assert.Equal(t, "openaws", result)

	_, err = agents.NewClientTool[Lookup, Order]("c", agents.ToolDescription("d"), agents.ToolDepends(agents.Depends[Repository]()))
	assert.Contains(t, sdkMessage(t, err), "it is answered through a callback, not within the session")
}
