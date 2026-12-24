package harness_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/mistral"
)

// collect folds a provider's stream.
func collect(t *testing.T, provider harness.CompletionProvider, request *harness.CompletionRequest) ([]harness.StreamItem, error) {
	t.Helper()
	var items []harness.StreamItem
	for item, err := range provider.Complete(context.Background(), request) {
		if err != nil {
			return items, err
		}
		items = append(items, item)
	}
	return items, nil
}

func sampleRequest() *harness.CompletionRequest {
	return &harness.CompletionRequest{
		ActionID: "a1",
		Model:    "m",
		Messages: []harness.Message{
			{Role: harness.RoleSystem, Content: harness.TextContent("Be brief.")},
			{Role: harness.RoleUser, Content: harness.TextContent("Weather?")},
			{Role: harness.RoleAssistant, ToolCalls: []harness.ModelToolCall{{ID: "c0", Name: "get", Arguments: `{"city":"Rome"}`}}},
			{Role: harness.RoleTool, ToolCallID: "c0", Name: "get", Content: harness.TextContent("Rainy")},
		},
		Tools: []harness.FunctionSpec{{Name: "get", Description: "Get weather.",
			Parameters: json.RawMessage(`{"type":"object","properties":{"city":{"type":"string"}}}`)}},
		OutputType: &harness.OutputType{Name: "answer", Schema: json.RawMessage(`{"type":"object","properties":{"x":{"type":"integer"}}}`)},
	}
}

func sse(w http.ResponseWriter, events ...string) {
	w.Header().Set("Content-Type", "text/event-stream")
	for _, event := range events {
		fmt.Fprintf(w, "data: %s\n\n", event)
	}
}

func TestMistralProvider(t *testing.T) {
	var body map[string]any
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		}
		assert.Equal(t, "/v1/chat/completions", r.URL.Path)
		assert.Equal(t, "Bearer key", r.Header.Get("Authorization"))
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		sse(w,
			`{"id":"x","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"Hel"}}]}`,
			`{"id":"x","model":"m","choices":[{"index":0,"delta":{"content":"lo"}}]}`,
			`{"id":"x","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"id":"c1","index":0,"function":{"name":"get","arguments":"{\"ci"}}]}}]}`,
			`{"id":"x","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"","arguments":"ty\":\"Paris\"}"}}]}}]}`,
			`{"id":"x","model":"m","usage":{"prompt_tokens":7,"completion_tokens":3,"total_tokens":10},"choices":[{"index":0,"delta":{"content":""},"finish_reason":"tool_calls"}]}`,
			`[DONE]`)
	}))
	defer server.Close()
	policy := mistral.DefaultRetryPolicy()
	policy.InitialBackoff = time.Millisecond
	client, err := mistral.New(mistral.WithServerURL(server.URL), mistral.WithAPIKey("key"), mistral.WithRetryPolicy(policy))
	require.NoError(t, err)

	items, err := collect(t, harness.NewMistralProvider(client), sampleRequest())
	require.NoError(t, err)
	assert.Equal(t, 2, calls, "a 429 is retried")
	assert.Equal(t, []harness.StreamItem{
		harness.ContentDelta{Content: harness.TextContent("Hel")},
		harness.ContentDelta{Content: harness.TextContent("lo")},
		harness.ToolCallStarted{CallID: "c1", Name: "get"},
		harness.ToolCallArguments{CallID: "c1", JSON: `{"ci`},
		harness.ToolCallArguments{CallID: "c1", JSON: `ty":"Paris"}`},
		harness.Finished{FinishReason: harness.FinishToolCall, Usage: &harness.Usage{InputTokens: 7, OutputTokens: 3}},
	}, items)

	messages := body["messages"].([]any)
	require.Len(t, messages, 4)
	assert.Equal(t, map[string]any{"role": "system", "content": "Be brief."}, messages[0])
	assert.Equal(t, "assistant", messages[2].(map[string]any)["role"])
	assert.Equal(t, "c0", messages[3].(map[string]any)["tool_call_id"])
	tools := body["tools"].([]any)
	assert.Equal(t, "get", tools[0].(map[string]any)["function"].(map[string]any)["name"])
	format := body["response_format"].(map[string]any)
	assert.Equal(t, "json_schema", format["type"])
	schema := format["json_schema"].(map[string]any)["schema"].(map[string]any)
	assert.Equal(t, false, schema["additionalProperties"], "the output schema is strict")
}

func TestMistralProviderError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"message":"bad"}`)
	}))
	defer server.Close()
	client, err := mistral.New(mistral.WithServerURL(server.URL), mistral.WithAPIKey("key"))
	require.NoError(t, err)
	_, err = collect(t, harness.NewMistralProvider(client), sampleRequest())
	completion := harness.AsCompletionError(err)
	assert.Equal(t, harness.FailureProvider, completion.Kind)
	assert.Equal(t, http.StatusBadRequest, completion.StatusCode)
	assert.False(t, completion.Retryable)
}

func TestOpenAIProvider(t *testing.T) {
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v1/chat/completions", r.URL.Path)
		assert.Equal(t, "Bearer sk", r.Header.Get("Authorization"))
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		sse(w,
			`{"choices":[{"index":0,"delta":{"content":"Hi"}}]}`,
			`{"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"t1","function":{"name":"get","arguments":"{}"}}]}}]}`,
			`{"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}`,
			`{"choices":[],"usage":{"prompt_tokens":4,"completion_tokens":2}}`,
			`[DONE]`)
	}))
	defer server.Close()
	provider := &harness.OpenAIProvider{APIKey: "sk", BaseURL: server.URL + "/v1"}
	items, err := collect(t, provider, sampleRequest())
	require.NoError(t, err)
	assert.Equal(t, []harness.StreamItem{
		harness.ContentDelta{Content: harness.TextContent("Hi")},
		harness.ToolCallStarted{CallID: "t1", Name: "get"},
		harness.ToolCallArguments{CallID: "t1", JSON: "{}"},
		harness.Finished{FinishReason: harness.FinishToolCall, Usage: &harness.Usage{InputTokens: 4, OutputTokens: 2}},
	}, items)
	assert.Equal(t, true, body["stream"])
	format := body["response_format"].(map[string]any)
	assert.Equal(t, "answer", format["json_schema"].(map[string]any)["name"])
}

func TestAnthropicProvider(t *testing.T) {
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v1/messages", r.URL.Path)
		assert.Equal(t, "ak", r.Header.Get("x-api-key"))
		assert.Equal(t, harness.AnthropicAPIVersion, r.Header.Get("anthropic-version"))
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		sse(w,
			`{"type":"message_start","message":{"usage":{"input_tokens":5,"cache_read_input_tokens":1}}}`,
			`{"type":"content_block_start","index":0,"content_block":{"type":"text"}}`,
			`{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"Let me check."}}`,
			`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","id":"tu1","name":"get"}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"city\":"}}`,
			`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"\"Oslo\"}"}}`,
			`{"type":"message_delta","delta":{"stop_reason":"tool_use"},"usage":{"output_tokens":9}}`,
			`{"type":"message_stop"}`)
	}))
	defer server.Close()
	provider := &harness.AnthropicProvider{APIKey: "ak", BaseURL: server.URL}
	items, err := collect(t, provider, sampleRequest())
	require.NoError(t, err)
	assert.Equal(t, []harness.StreamItem{
		harness.ContentDelta{Content: harness.TextContent("Let me check.")},
		harness.ToolCallStarted{CallID: "tu1", Name: "get"},
		harness.ToolCallArguments{CallID: "tu1", JSON: `{"city":`},
		harness.ToolCallArguments{CallID: "tu1", JSON: `"Oslo"}`},
		harness.Finished{FinishReason: harness.FinishToolCall,
			Usage: &harness.Usage{InputTokens: 6, OutputTokens: 9, CacheReadTokens: 1}},
	}, items)
	assert.Equal(t, float64(harness.AnthropicMaxTokens), body["max_tokens"])
	assert.Equal(t, "Be brief.", body["system"].([]any)[0].(map[string]any)["text"])
	messages := body["messages"].([]any)
	require.Len(t, messages, 3)
	toolResult := messages[2].(map[string]any)["content"].([]any)[0].(map[string]any)
	assert.Equal(t, "tool_result", toolResult["type"])
	assert.Contains(t, body, "output_config")
}

func TestHTTPProviderRetriesThenFails(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	_, err := collect(t, &harness.OpenAIProvider{BaseURL: server.URL, MaxAttempts: 3}, sampleRequest())
	completion := harness.AsCompletionError(err)
	assert.Equal(t, 3, calls)
	assert.Equal(t, http.StatusServiceUnavailable, completion.StatusCode)
	assert.True(t, completion.Retryable)
}

// A Retry-After past the cap is not waited out: the failure returns at once (as internal/mistral does).
func TestHTTPProviderDoesNotWaitOutALongRetryAfter(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Retry-After", "3600")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()
	start := time.Now()
	_, err := collect(t, &harness.AnthropicProvider{BaseURL: server.URL, MaxAttempts: 3}, sampleRequest())
	completion := harness.AsCompletionError(err)
	require.NotNil(t, completion)
	assert.Equal(t, http.StatusTooManyRequests, completion.StatusCode)
	assert.Equal(t, 1, calls)
	assert.Less(t, time.Since(start), 5*time.Second)
}

// TestMistralProviderRequestBody checks the body field by field against what the Python harness sends.
func TestMistralProviderRequestBody(t *testing.T) {
	var bodies []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		bodies = append(bodies, body)
		sse(w, `{"id":"x","model":"m","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`, `[DONE]`)
	}))
	defer server.Close()
	client, err := mistral.New(mistral.WithServerURL(server.URL), mistral.WithAPIKey("key"))
	require.NoError(t, err)
	provider := harness.NewMistralProvider(client)

	request := sampleRequest()
	request.Messages = append(request.Messages,
		harness.Message{Role: harness.RoleUser, Content: harness.Content{harness.TextBlock("a"), harness.TextBlock("b")}},
		harness.Message{Role: harness.RoleAssistant, Content: harness.TextContent("done")})
	request.Metadata = map[string]string{"session_id": "s1", "call_type": "main_call"}
	_, err = collect(t, provider, request)
	require.NoError(t, err)
	_, err = collect(t, provider, &harness.CompletionRequest{Model: "m",
		Messages: []harness.Message{{Role: harness.RoleUser, Content: harness.TextContent("hi")}}})
	require.NoError(t, err)

	require.Len(t, bodies, 2)
	body := bodies[0]
	assert.Equal(t, map[string]any{"session_id": "s1", "call_type": "main_call"}, body["metadata"])
	assert.Equal(t, true, body["parallel_tool_calls"])
	assert.Contains(t, body, "prompt_cache_key")
	assert.Nil(t, body["prompt_cache_key"])
	assert.Equal(t, map[string]any{"include_usage": true, "stream_tool_calls": true}, body["stream_options"])
	assert.Equal(t, "answer", body["response_format"].(map[string]any)["json_schema"].(map[string]any)["name"])
	messages := body["messages"].([]any)
	assert.Equal(t, map[string]any{"role": "user", "content": "Weather?"}, messages[1])
	assert.Equal(t, map[string]any{"role": "assistant", "prefix": false, "tool_calls": []any{map[string]any{
		"id": "c0", "type": "function", "index": float64(0),
		"function": map[string]any{"name": "get", "arguments": `{"city":"Rome"}`}}}}, messages[2])
	assert.Equal(t, map[string]any{"role": "tool", "tool_call_id": "c0", "content": "Rainy"}, messages[3])
	assert.Equal(t, map[string]any{"role": "user", "content": "a\nb"}, messages[4])
	assert.Equal(t, map[string]any{"role": "assistant", "prefix": false, "content": "done"}, messages[5])

	bare := bodies[1]
	assert.Contains(t, bare, "tools")
	assert.Nil(t, bare["tools"], "no tools sends tools: null")
	assert.NotContains(t, bare, "parallel_tool_calls")
	assert.Contains(t, bare, "metadata")
	assert.Nil(t, bare["metadata"], "no metadata sends metadata: null")
}

func TestMistralProviderReadsItsHeadersBeforeEachCall(t *testing.T) {
	var got []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = append(got, r.Header.Get("x-tier"))
		sse(w, `{"id":"x","model":"m","choices":[{"index":0,"delta":{"content":"ok"},"finish_reason":"stop"}]}`, `[DONE]`)
	}))
	defer server.Close()
	client, err := mistral.New(mistral.WithServerURL(server.URL), mistral.WithAPIKey("key"))
	require.NoError(t, err)
	reads := 0
	provider := &harness.MistralProvider{Client: client, Headers: func(context.Context) (http.Header, error) {
		reads++
		if reads == 3 {
			return nil, fmt.Errorf("albe down")
		}
		return http.Header{"X-Tier": {fmt.Sprint(reads)}}, nil
	}}
	for range 2 {
		_, err := collect(t, provider, sampleRequest())
		require.NoError(t, err)
	}
	assert.Equal(t, []string{"1", "2"}, got)

	_, err = collect(t, provider, sampleRequest())
	var failed *harness.CompletionError
	require.ErrorAs(t, err, &failed)
	assert.Equal(t, harness.FailureProvider, failed.Kind)
	assert.True(t, failed.Retryable)
	assert.Equal(t, "The model call was not sent: its account settings could not be read.", failed.Message)
	assert.Len(t, got, 2, "a failed read sends nothing")
}
