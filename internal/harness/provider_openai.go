package harness

import (
	"context"
	"encoding/json"
	"iter"
	"net/http"
	"strings"
)

// DefaultOpenAIBaseURL is the OpenAI API root (Python _DEFAULT_OPENAI_BASE_URL).
const DefaultOpenAIBaseURL = "https://api.openai.com/v1"

// OpenAIProvider calls an OpenAI-compatible chat completions endpoint (Python OpenAICompletionProvider), with the
// standard library only.
type OpenAIProvider struct {
	APIKey  string
	BaseURL string
	// Model overrides the request's model when set.
	Model       string
	MaxTokens   *int
	Temperature *float64
	HTTPClient  *http.Client
	MaxAttempts int
}

// Complete streams the model's answer.
func (p *OpenAIProvider) Complete(ctx context.Context, request *CompletionRequest) iter.Seq2[StreamItem, error] {
	return func(yield func(StreamItem, error) bool) {
		base := strings.TrimRight(p.BaseURL, "/")
		if base == "" {
			base = DefaultOpenAIBaseURL
		}
		header := http.Header{}
		if p.APIKey != "" {
			header.Set("Authorization", "Bearer "+p.APIKey)
		}
		resp, err := httpStream{client: p.HTTPClient, maxAttempts: p.MaxAttempts}.open(ctx, base+"/chat/completions",
			header, p.payload(request))
		if err != nil {
			yield(nil, err)
			return
		}
		defer resp.Body.Close()
		calls := map[int]string{}
		finish := ""
		var usage *Usage
		stopped := false
		streamErr := sseEvents(resp.Body, func(_ string, data []byte) bool {
			if string(data) == "[DONE]" {
				return false
			}
			var chunk struct {
				Choices []struct {
					Delta struct {
						Content          *string `json:"content"`
						ReasoningContent *string `json:"reasoning_content"`
						ToolCalls        []struct {
							Index    int    `json:"index"`
							ID       string `json:"id"`
							Function struct {
								Name      string `json:"name"`
								Arguments string `json:"arguments"`
							} `json:"function"`
						} `json:"tool_calls"`
					} `json:"delta"`
					FinishReason *string `json:"finish_reason"`
				} `json:"choices"`
				Usage *struct {
					PromptTokens     int64 `json:"prompt_tokens"`
					CompletionTokens int64 `json:"completion_tokens"`
				} `json:"usage"`
			}
			if err := json.Unmarshal(data, &chunk); err != nil {
				return true
			}
			if chunk.Usage != nil {
				usage = &Usage{InputTokens: chunk.Usage.PromptTokens, OutputTokens: chunk.Usage.CompletionTokens}
			}
			for _, choice := range chunk.Choices {
				if choice.Delta.ReasoningContent != nil && *choice.Delta.ReasoningContent != "" {
					if !yield(ReasoningDelta{Text: *choice.Delta.ReasoningContent}, nil) {
						stopped = true
						return false
					}
				}
				if choice.Delta.Content != nil && *choice.Delta.Content != "" {
					if !yield(ContentDelta{Content: TextContent(*choice.Delta.Content)}, nil) {
						stopped = true
						return false
					}
				}
				for _, call := range choice.Delta.ToolCalls {
					id, ok := calls[call.Index]
					if !ok {
						id = call.ID
						if id == "" {
							id = newID()
						}
						calls[call.Index] = id
						if !yield(ToolCallStarted{CallID: id, Name: call.Function.Name}, nil) {
							stopped = true
							return false
						}
					}
					if call.Function.Arguments != "" {
						if !yield(ToolCallArguments{CallID: id, JSON: call.Function.Arguments}, nil) {
							stopped = true
							return false
						}
					}
				}
				if choice.FinishReason != nil && *choice.FinishReason != "" {
					finish = openAIFinish(*choice.FinishReason)
				}
			}
			return true
		})
		if stopped {
			return
		}
		if streamErr != nil {
			yield(nil, &CompletionError{Kind: FailureIncomplete, Message: streamErr.Error(), Retryable: true, Err: streamErr})
			return
		}
		if finish == "" {
			yield(nil, &CompletionError{Kind: FailureIncomplete, Message: "the model's stream ended without a finish reason",
				Retryable: true})
			return
		}
		yield(Finished{FinishReason: finish, Usage: usage}, nil)
	}
}

func (p *OpenAIProvider) payload(request *CompletionRequest) map[string]any {
	model := request.Model
	if p.Model != "" {
		model = p.Model
	}
	payload := map[string]any{"model": model, "stream": true, "stream_options": map[string]any{"include_usage": true}}
	var messages []map[string]any
	for _, message := range request.Messages {
		messages = append(messages, openAIMessage(message))
	}
	payload["messages"] = messages
	if len(request.Tools) > 0 {
		var tools []map[string]any
		for _, tool := range request.Tools {
			tools = append(tools, map[string]any{"type": "function", "function": map[string]any{
				"name": tool.Name, "description": tool.Description, "parameters": json.RawMessage(tool.Parameters)}})
		}
		payload["tools"] = tools
	}
	if temperature := firstNonNil(p.Temperature, request.Temperature); temperature != nil {
		payload["temperature"] = *temperature
	}
	if p.MaxTokens != nil {
		payload["max_tokens"] = *p.MaxTokens
	}
	if request.ReasoningEffort != nil && *request.ReasoningEffort != "off" && *request.ReasoningEffort != "none" {
		payload["reasoning_effort"] = *request.ReasoningEffort
	}
	if format := ResponseFormat(request.OutputType, "openai"); format != nil {
		payload["response_format"] = format
	}
	return payload
}

func openAIMessage(message Message) map[string]any {
	switch message.Role {
	case RoleAssistant:
		out := map[string]any{"role": "assistant"}
		if text := blocksText(message.Content); text != "" {
			out["content"] = text
		}
		var calls []map[string]any
		for _, call := range message.ToolCalls {
			calls = append(calls, map[string]any{"id": call.ID, "type": "function",
				"function": map[string]any{"name": call.Name, "arguments": call.Arguments}})
		}
		if len(calls) > 0 {
			out["tool_calls"] = calls
		}
		return out
	case RoleTool:
		return map[string]any{"role": "tool", "tool_call_id": message.ToolCallID, "content": blocksText(message.Content)}
	case RoleSystem:
		return map[string]any{"role": "system", "content": blocksText(message.Content)}
	}
	var parts []map[string]any
	for _, block := range message.Content {
		if url := imageURL(block); url != "" {
			parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]any{"url": url}})
			continue
		}
		parts = append(parts, map[string]any{"type": "text", "text": renderBlockText(block)})
	}
	return map[string]any{"role": "user", "content": parts}
}

func openAIFinish(reason string) string {
	switch reason {
	case "stop":
		return FinishStop
	case "tool_calls", "function_call":
		return FinishToolCall
	case "length":
		return FinishLength
	case "content_filter":
		return FinishContentFilter
	}
	return FinishOther
}

func firstNonNil[T any](values ...*T) *T {
	for _, value := range values {
		if value != nil {
			return value
		}
	}
	return nil
}

// ProviderType is "openai" (Python completion_config_type).
func (p *OpenAIProvider) ProviderType() string { return "openai" }
