package mistral_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/mistral"
)

func TestCompleteRoundTrip(t *testing.T) {
	var body map[string]any
	var header http.Header
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		header = r.Header.Clone()
		assert.Equal(t, "/v1/chat/completions", r.URL.Path)
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"c1","object":"chat.completion","model":"mistral-large-latest","created":1,
			"usage":{"prompt_tokens":3,"completion_tokens":4,"total_tokens":7},
			"choices":[{"index":0,"finish_reason":"tool_calls","message":{"role":"assistant","content":[{"type":"thinking","thinking":[{"type":"text","text":"hmm"}]},{"type":"text","text":"ok"}],
			"tool_calls":[{"id":"t1","type":"function","function":{"name":"lookup","arguments":{"q":"x"}}}]}}]}`)
	}, mistral.WithUserAgent("ua/1"), mistral.WithHeader("X-Caller", "me"))

	temperature := 0.2
	maxTokens := 64
	parallel := false
	resp, err := client.Complete(context.Background(), mistral.ChatCompletionRequest{
		Model: "mistral-large-latest",
		Messages: []mistral.Message{
			mistral.SystemMessage("be brief"),
			mistral.UserChunksMessage(&mistral.ImageURLChunk{URL: "data:image/png;base64,AA"}, &mistral.TextChunk{Text: "what?"}),
			mistral.AssistantMessage("", mistral.ToolCall{ID: "t0", Type: "function", Function: mistral.FunctionCall{Name: "f", Arguments: `{}`}}),
			mistral.ToolMessage("t0", "f", "result"),
		},
		Temperature:       &temperature,
		MaxTokens:         &maxTokens,
		Tools:             []mistral.Tool{mistral.FunctionTool("lookup", "Look up", map[string]any{"type": "object"})},
		ToolChoice:        mistral.ToolChoiceFunction("lookup"),
		ResponseFormat:    mistral.JSONSchemaFormat("answer", map[string]any{"type": "object"}, true),
		ParallelToolCalls: &parallel,
		ReasoningEffort:   "low",
		Metadata:          map[string]any{"call_source": "vibe_agents"},
		Extra:             map[string]any{"guardrails": []any{}},
	})
	require.NoError(t, err)

	assert.Equal(t, "Bearer test-key", header.Get("Authorization"))
	assert.Equal(t, "ua/1", header.Get("User-Agent"))
	assert.Equal(t, "me", header.Get("X-Caller"))
	assert.Equal(t, false, body["stream"])
	assert.Equal(t, 0.2, body["temperature"])
	assert.Equal(t, "low", body["reasoning_effort"])
	assert.Equal(t, false, body["parallel_tool_calls"])
	assert.Equal(t, []any{}, body["guardrails"])
	assert.Equal(t, map[string]any{"type": "function", "function": map[string]any{"name": "lookup"}}, body["tool_choice"])
	assert.Equal(t, "json_schema", body["response_format"].(map[string]any)["type"])
	messages := body["messages"].([]any)
	require.Len(t, messages, 4)
	assert.Equal(t, "be brief", messages[0].(map[string]any)["content"])
	user := messages[1].(map[string]any)["content"].([]any)
	assert.Equal(t, map[string]any{"type": "image_url", "image_url": "data:image/png;base64,AA"}, user[0])
	assert.Nil(t, messages[2].(map[string]any)["content"])
	assert.Equal(t, "t0", messages[3].(map[string]any)["tool_call_id"])

	require.Len(t, resp.Choices, 1)
	message := resp.Choices[0].Message
	assert.Equal(t, "ok", message.Content.String())
	think, ok := message.Content.Chunks[0].(*mistral.ThinkChunk)
	require.True(t, ok)
	assert.Equal(t, "hmm", think.Thinking[0].(*mistral.TextChunk).Text)
	require.Len(t, message.ToolCalls, 1)
	assert.Equal(t, `{"q":"x"}`, message.ToolCalls[0].Function.Arguments)
	assert.Equal(t, 7, resp.Usage.TotalTokens)
}

func TestStreamAccumulatesToolCallDeltas(t *testing.T) {
	events := []string{
		`{"id":"s1","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"Hel"},"finish_reason":null}]}`,
		`{"id":"s1","model":"m","choices":[{"index":0,"delta":{"content":"lo"},"finish_reason":null}]}`,
		`{"id":"s1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"id":"a","index":0,"function":{"name":"get","arguments":"{\"ci"}}]},"finish_reason":null}]}`,
		`{"id":"s1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"name":"","arguments":"ty\":\"Paris\"}"}}]},"finish_reason":null}]}`,
		`{"id":"s1","model":"m","choices":[{"index":0,"delta":{"tool_calls":[{"id":"b","index":1,"function":{"name":"time","arguments":"{}"}}]},"finish_reason":null}]}`,
		`{"id":"s1","model":"m","usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3},"choices":[{"index":0,"delta":{"content":""},"finish_reason":"tool_calls"}]}`,
	}
	var accept string
	var stream any
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		accept = r.Header.Get("Accept")
		var body map[string]any
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		stream = body["stream"]
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, ": keep-alive\n\n")
		for _, event := range events {
			fmt.Fprintf(w, "data: %s\n\n", event)
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
	})

	var acc mistral.ChatCompletionAccumulator
	count := 0
	for chunk, err := range client.Stream(context.Background(), mistral.ChatCompletionRequest{Model: "m", Messages: []mistral.Message{mistral.UserMessage("hi")}}) {
		require.NoError(t, err)
		acc.Add(chunk)
		count++
	}
	assert.Equal(t, len(events), count)
	assert.Equal(t, "text/event-stream", accept)
	assert.Equal(t, true, stream)

	resp := acc.Response()
	assert.Equal(t, "s1", resp.ID)
	assert.Equal(t, 3, resp.Usage.TotalTokens)
	require.Len(t, resp.Choices, 1)
	assert.Equal(t, mistral.FinishReasonToolCalls, resp.Choices[0].FinishReason)
	message := resp.Choices[0].Message
	assert.Equal(t, mistral.RoleAssistant, message.Role)
	assert.Equal(t, "Hello", message.Content.String())
	require.Len(t, message.ToolCalls, 2)
	assert.Equal(t, "a", message.ToolCalls[0].ID)
	assert.Equal(t, "get", message.ToolCalls[0].Function.Name)
	assert.Equal(t, `{"city":"Paris"}`, message.ToolCalls[0].Function.Arguments)
	assert.Equal(t, "time", message.ToolCalls[1].Function.Name)
}

func TestStreamRetriesBeforeFirstEvent(t *testing.T) {
	calls := 0
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		fmt.Fprint(w, "data: {\"id\":\"x\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"hi\"}}]}\n\ndata: [DONE]\n\n")
	})
	resp, err := mistral.CollectStream(client.Stream(context.Background(), mistral.ChatCompletionRequest{Model: "m"}))
	require.NoError(t, err)
	assert.Equal(t, 2, calls)
	assert.Equal(t, "hi", resp.Choices[0].Message.Content.String())
}

func TestStreamFirstOutputTimeout(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}, mistral.WithFirstOutputTimeout(30*time.Millisecond), mistral.WithMaxAttempts(1))

	_, err := mistral.CollectStream(client.Stream(context.Background(), mistral.ChatCompletionRequest{Model: "m"}))
	var timeoutErr *mistral.APITimeoutError
	require.ErrorAs(t, err, &timeoutErr)
	var connErr *mistral.APIConnectionError
	assert.ErrorAs(t, err, &connErr)
}

func TestStreamIdleTimeout(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "data: {\"id\":\"x\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"a\"}}]}\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}, mistral.WithStreamIdleTimeout(30*time.Millisecond))

	got := 0
	var streamErr error
	for chunk, err := range client.Stream(context.Background(), mistral.ChatCompletionRequest{Model: "m"}) {
		if err != nil {
			streamErr = err
			break
		}
		require.NotNil(t, chunk)
		got++
	}
	assert.Equal(t, 1, got)
	var timeoutErr *mistral.APITimeoutError
	require.ErrorAs(t, streamErr, &timeoutErr)
}

func TestStreamErrorEvent(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "data: {\"object\":\"error\",\"message\":\"overloaded\"}\n\n")
	})
	_, err := mistral.CollectStream(client.Stream(context.Background(), mistral.ChatCompletionRequest{Model: "m"}))
	var streamErr *mistral.StreamError
	require.ErrorAs(t, err, &streamErr)
	assert.Equal(t, "overloaded", streamErr.Message)
}

func TestStreamStopsWhenConsumerBreaks(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		for i := 0; i < 3; i++ {
			fmt.Fprint(w, "data: {\"id\":\"x\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"a\"}}]}\n\n")
		}
		_, _ = io.WriteString(w, "data: [DONE]\n\n")
	})
	count := 0
	for _, err := range client.Stream(context.Background(), mistral.ChatCompletionRequest{Model: "m"}) {
		require.NoError(t, err)
		count++
		break
	}
	assert.Equal(t, 1, count)
}
