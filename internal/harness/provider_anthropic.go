package harness

import (
	"context"
	"encoding/json"
	"iter"
	"net/http"
	"strings"
)

// The Anthropic API constants (Python _DEFAULT_ANTHROPIC_BASE_URL, _ANTHROPIC_API_VERSION, REQUIRED_MAX_TOKENS_FALLBACK).
const (
	DefaultAnthropicBaseURL = "https://api.anthropic.com"
	AnthropicAPIVersion     = "2023-06-01"
	AnthropicMaxTokens      = 32768
)

// AnthropicProvider calls the Anthropic Messages API (Python AnthropicCompletionProvider), with the standard library
// only. Anthropic takes no temperature from the agent: the SDK refuses one before a run.
type AnthropicProvider struct {
	APIKey  string
	BaseURL string
	// Model overrides the request's model when set.
	Model       string
	MaxTokens   int
	HTTPClient  *http.Client
	MaxAttempts int
}

// Complete streams the model's answer.
func (p *AnthropicProvider) Complete(ctx context.Context, request *CompletionRequest) iter.Seq2[StreamItem, error] {
	return func(yield func(StreamItem, error) bool) {
		base := strings.TrimRight(p.BaseURL, "/")
		if base == "" {
			base = DefaultAnthropicBaseURL
		}
		header := http.Header{}
		header.Set("x-api-key", p.APIKey)
		header.Set("anthropic-version", AnthropicAPIVersion)
		resp, err := httpStream{client: p.HTTPClient, maxAttempts: p.MaxAttempts}.open(ctx, base+"/v1/messages",
			header, p.payload(request))
		if err != nil {
			yield(nil, err)
			return
		}
		defer resp.Body.Close()
		blocks := map[int]string{}
		finish := ""
		usage := &Usage{}
		stopped := false
		var streamFailure *CompletionError
		streamErr := sseEvents(resp.Body, func(_ string, data []byte) bool {
			var event struct {
				Type         string `json:"type"`
				Index        int    `json:"index"`
				ContentBlock struct {
					Type string `json:"type"`
					ID   string `json:"id"`
					Name string `json:"name"`
				} `json:"content_block"`
				Delta struct {
					Type        string `json:"type"`
					Text        string `json:"text"`
					Thinking    string `json:"thinking"`
					PartialJSON string `json:"partial_json"`
					StopReason  string `json:"stop_reason"`
				} `json:"delta"`
				Message struct {
					Usage struct {
						InputTokens              int64 `json:"input_tokens"`
						CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
						CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
					} `json:"usage"`
				} `json:"message"`
				Usage struct {
					OutputTokens int64 `json:"output_tokens"`
				} `json:"usage"`
				Error struct {
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal(data, &event); err != nil {
				return true
			}
			var item StreamItem
			switch event.Type {
			case "message_start":
				u := event.Message.Usage
				usage.InputTokens = u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens
				usage.CacheReadTokens = u.CacheReadInputTokens
				usage.CacheWriteTokens = u.CacheCreationInputTokens
			case "content_block_start":
				if event.ContentBlock.Type == "tool_use" {
					blocks[event.Index] = event.ContentBlock.ID
					item = ToolCallStarted{CallID: event.ContentBlock.ID, Name: event.ContentBlock.Name}
				}
			case "content_block_delta":
				switch event.Delta.Type {
				case "text_delta":
					if event.Delta.Text != "" {
						item = ContentDelta{Content: TextContent(event.Delta.Text)}
					}
				case "thinking_delta":
					if event.Delta.Thinking != "" {
						item = ReasoningDelta{Text: event.Delta.Thinking}
					}
				case "input_json_delta":
					if id, ok := blocks[event.Index]; ok && event.Delta.PartialJSON != "" {
						item = ToolCallArguments{CallID: id, JSON: event.Delta.PartialJSON}
					}
				}
			case "message_delta":
				if event.Delta.StopReason != "" {
					finish = anthropicFinish(event.Delta.StopReason)
				}
				usage.OutputTokens = event.Usage.OutputTokens
			case "error":
				streamFailure = &CompletionError{Kind: FailureProvider, Message: event.Error.Message, Retryable: true}
				return false
			}
			if item != nil && !yield(item, nil) {
				stopped = true
				return false
			}
			return true
		})
		switch {
		case stopped:
			return
		case streamFailure != nil:
			yield(nil, streamFailure)
			return
		case streamErr != nil:
			yield(nil, &CompletionError{Kind: FailureIncomplete, Message: streamErr.Error(), Retryable: true, Err: streamErr})
			return
		case finish == "":
			yield(nil, &CompletionError{Kind: FailureIncomplete, Message: "the model's stream ended without a stop reason",
				Retryable: true})
			return
		}
		yield(Finished{FinishReason: finish, Usage: usage}, nil)
	}
}

func (p *AnthropicProvider) payload(request *CompletionRequest) map[string]any {
	model := request.Model
	if p.Model != "" {
		model = p.Model
	}
	maxTokens := p.MaxTokens
	if maxTokens <= 0 {
		maxTokens = AnthropicMaxTokens
	}
	payload := map[string]any{"model": model, "stream": true, "max_tokens": maxTokens}
	var system []map[string]any
	var messages []map[string]any
	for _, message := range request.Messages {
		switch message.Role {
		case RoleSystem:
			system = append(system, map[string]any{"type": "text", "text": blocksText(message.Content)})
		case RoleAssistant:
			var content []map[string]any
			if text := blocksText(message.Content); text != "" {
				content = append(content, map[string]any{"type": "text", "text": text})
			}
			for _, call := range message.ToolCalls {
				var input any = map[string]any{}
				_ = json.Unmarshal([]byte(call.Arguments), &input)
				content = append(content, map[string]any{"type": "tool_use", "id": call.ID, "name": call.Name,
					"input": input})
			}
			if len(content) == 0 {
				content = []map[string]any{{"type": "text", "text": "(empty)"}}
			}
			messages = append(messages, map[string]any{"role": "assistant", "content": content})
		case RoleTool:
			result := map[string]any{"type": "tool_result", "tool_use_id": message.ToolCallID,
				"content": blocksText(message.Content)}
			messages = appendAnthropicUser(messages, result)
		default:
			for _, block := range message.Content {
				if url := imageURL(block); strings.HasPrefix(url, "data:") {
					mediaType, data, _ := strings.Cut(strings.TrimPrefix(url, "data:"), ";base64,")
					messages = appendAnthropicUser(messages, map[string]any{"type": "image",
						"source": map[string]any{"type": "base64", "media_type": mediaType, "data": data}})
					continue
				} else if url != "" {
					messages = appendAnthropicUser(messages, map[string]any{"type": "image",
						"source": map[string]any{"type": "url", "url": url}})
					continue
				}
				messages = appendAnthropicUser(messages, map[string]any{"type": "text", "text": renderBlockText(block)})
			}
		}
	}
	if len(system) > 0 {
		payload["system"] = system
	}
	payload["messages"] = messages
	if len(request.Tools) > 0 {
		var tools []map[string]any
		for _, tool := range request.Tools {
			tools = append(tools, map[string]any{"name": tool.Name, "description": tool.Description,
				"input_schema": json.RawMessage(tool.Parameters)})
		}
		payload["tools"] = tools
	}
	if format := ResponseFormat(request.OutputType, "anthropic"); format != nil {
		payload["output_config"] = map[string]any{"format": format}
	}
	return payload
}

// appendAnthropicUser adds a block to the last user message, or starts one: Anthropic alternates roles.
func appendAnthropicUser(messages []map[string]any, block map[string]any) []map[string]any {
	if n := len(messages); n > 0 && messages[n-1]["role"] == "user" {
		content := messages[n-1]["content"].([]map[string]any)
		messages[n-1]["content"] = append(content, block)
		return messages
	}
	return append(messages, map[string]any{"role": "user", "content": []map[string]any{block}})
}

func anthropicFinish(reason string) string {
	switch reason {
	case "end_turn", "stop_sequence":
		return FinishStop
	case "tool_use":
		return FinishToolCall
	case "max_tokens":
		return FinishLength
	case "refusal":
		return FinishContentFilter
	}
	return FinishOther
}

// ProviderType is "anthropic" (Python completion_config_type).
func (p *AnthropicProvider) ProviderType() string { return "anthropic" }
