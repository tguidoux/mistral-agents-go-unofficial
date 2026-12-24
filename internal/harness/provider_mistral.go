package harness

import (
	"context"
	"encoding/json"
	"errors"
	"iter"
	"net/http"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/mistral"
)

// MistralProvider calls Mistral chat completions through internal/mistral (Python MistralCompletionProvider).
// The client retries a failed call up to 5 times on a rate limit, a server error or a network error, honouring
// Retry-After, as the Agent docstring describes for the built-in providers.
type MistralProvider struct {
	Client *mistral.Client
	// Model overrides the request's model when set.
	Model       string
	MaxTokens   *int
	Temperature *float64
	TopP        *float64
	// ReasoningEffort overrides the request's when set.
	ReasoningEffort string
	// Headers are read before each call and sent with it, over the client's own (Python the action executor's
	// completion_http_headers_provider); nil for none. A failed read fails the call without sending it.
	Headers func(ctx context.Context) (http.Header, error)
}

// NewMistralProvider returns a provider on client.
func NewMistralProvider(client *mistral.Client) *MistralProvider {
	return &MistralProvider{Client: client}
}

// Complete streams the model's answer.
func (p *MistralProvider) Complete(ctx context.Context, request *CompletionRequest) iter.Seq2[StreamItem, error] {
	return func(yield func(StreamItem, error) bool) {
		req := p.chatRequest(request)
		var opts []mistral.RequestOption
		if p.Headers != nil {
			headers, err := p.Headers(ctx)
			if err != nil {
				yield(nil, &CompletionError{Kind: FailureProvider, Retryable: true, Err: err,
					Message: "The model call was not sent: its account settings could not be read."})
				return
			}
			for name, values := range headers {
				for _, value := range values {
					opts = append(opts, mistral.WithRequestHeader(name, value))
				}
			}
		}
		started := map[int]string{}
		finish := ""
		var usage *Usage
		for chunk, err := range p.Client.Stream(ctx, req, opts...) {
			if err != nil {
				yield(nil, mistralFailure(err))
				return
			}
			if chunk.Usage != nil {
				usage = &Usage{InputTokens: int64(chunk.Usage.PromptTokens),
					OutputTokens: int64(chunk.Usage.CompletionTokens)}
			}
			for _, choice := range chunk.Choices {
				for _, item := range mistralDeltaItems(choice.Delta, started) {
					if !yield(item, nil) {
						return
					}
				}
				if choice.FinishReason != nil && *choice.FinishReason != "" {
					finish = mistralFinish(*choice.FinishReason)
				}
			}
		}
		if finish == "" {
			yield(nil, &CompletionError{Kind: FailureIncomplete, Message: "the model's stream ended without a finish reason",
				Retryable: true})
			return
		}
		yield(Finished{FinishReason: finish, Usage: usage}, nil)
	}
}

func (p *MistralProvider) chatRequest(request *CompletionRequest) mistral.ChatCompletionRequest {
	model := request.Model
	if p.Model != "" {
		model = p.Model
	}
	req := mistral.ChatCompletionRequest{Model: model, MaxTokens: p.MaxTokens, TopP: p.TopP,
		Temperature: request.Temperature}
	if p.Temperature != nil {
		req.Temperature = p.Temperature
	}
	if p.ReasoningEffort != "" {
		req.ReasoningEffort = p.ReasoningEffort
	} else if request.ReasoningEffort != nil && *request.ReasoningEffort != "off" {
		req.ReasoningEffort = *request.ReasoningEffort
	}
	for _, message := range request.Messages {
		req.Messages = append(req.Messages, mistralMessage(message))
	}
	// Python's request always names prompt_cache_key, and sends tools and metadata as null when it has none.
	req.Extra = map[string]any{"prompt_cache_key": nil}
	for _, tool := range request.Tools {
		req.Tools = append(req.Tools, mistral.FunctionTool(tool.Name, tool.Description, tool.Parameters))
	}
	if len(req.Tools) > 0 {
		parallel := true
		req.ParallelToolCalls = &parallel
	} else {
		req.Extra["tools"] = nil
	}
	if len(request.Metadata) > 0 {
		req.Metadata = map[string]any{}
		for key, value := range request.Metadata {
			req.Metadata[key] = value
		}
	} else {
		req.Extra["metadata"] = nil
	}
	req.StreamOptions = &mistral.StreamOptions{IncludeUsage: true, StreamToolCalls: true}
	if request.OutputType != nil {
		var schema any
		_ = json.Unmarshal(StrictSchema(request.OutputType.Schema), &schema)
		req.ResponseFormat = mistral.JSONSchemaFormat(request.OutputType.Name, schema, true)
	}
	return req
}

// mistralMessage is one message as the Python SDK sends it: the content of a user, tool or system message whose
// blocks are all text is one string, the texts joined by newlines; an assistant's tool calls all carry index 0.
func mistralMessage(message Message) mistral.Message {
	switch message.Role {
	case RoleAssistant:
		out := mistral.Message{Role: mistral.RoleAssistant, Content: mistral.TextContent(blocksJoined(message.Content))}
		for _, call := range message.ToolCalls {
			index := 0
			out.ToolCalls = append(out.ToolCalls, mistral.ToolCall{ID: call.ID, Type: "function", Index: &index,
				Function: mistral.FunctionCall{Name: call.Name, Arguments: call.Arguments}})
		}
		return out
	case RoleTool:
		return mistral.Message{Role: mistral.RoleTool, Content: mistralContent(message.Content),
			ToolCallID: message.ToolCallID}
	case RoleSystem:
		return mistral.Message{Role: mistral.RoleSystem, Content: mistralContent(message.Content)}
	}
	return mistral.Message{Role: mistral.RoleUser, Content: mistralContent(message.Content)}
}

// mistralContent is the content of a user, tool or system message: one string when every block renders as text,
// else chunks.
func mistralContent(content Content) mistral.Content {
	var chunks []mistral.ContentChunk
	allText := true
	for _, block := range content {
		if url := imageURL(block); url != "" {
			chunks = append(chunks, &mistral.ImageURLChunk{URL: url})
			allText = false
			continue
		}
		chunks = append(chunks, &mistral.TextChunk{Text: renderBlockText(block)})
	}
	if allText {
		return mistral.TextContent(blocksJoined(content))
	}
	return mistral.ChunksContent(chunks...)
}

// blocksJoined is the text of the blocks, joined by newlines.
func blocksJoined(content Content) string {
	texts := make([]string, 0, len(content))
	for _, block := range content {
		texts = append(texts, renderBlockText(block))
	}
	return strings.Join(texts, "\n")
}

func blocksText(content Content) string {
	text := ""
	for _, block := range content {
		text += renderBlockText(block)
	}
	return text
}

func mistralDeltaItems(delta mistral.DeltaMessage, started map[int]string) []StreamItem {
	var items []StreamItem
	if delta.Content.IsChunks() {
		for _, chunk := range delta.Content.Chunks {
			switch c := chunk.(type) {
			case *mistral.TextChunk:
				if c.Text != "" {
					items = append(items, ContentDelta{Content: TextContent(c.Text)})
				}
			case *mistral.ThinkChunk:
				for _, part := range c.Thinking {
					if text, ok := part.(*mistral.TextChunk); ok && text.Text != "" {
						items = append(items, ReasoningDelta{Text: text.Text})
					}
				}
			}
		}
	} else if delta.Content.Text != "" {
		items = append(items, ContentDelta{Content: TextContent(delta.Content.Text)})
	}
	for i, call := range delta.ToolCalls {
		index := i
		if call.Index != nil {
			index = *call.Index
		}
		id, ok := started[index]
		if !ok {
			id = call.ID
			if id == "" {
				id = newID()
			}
			started[index] = id
			items = append(items, ToolCallStarted{CallID: id, Name: call.Function.Name})
		}
		if call.Function.Arguments != "" {
			items = append(items, ToolCallArguments{CallID: id, JSON: call.Function.Arguments})
		}
	}
	return items
}

func mistralFinish(reason string) string {
	switch reason {
	case mistral.FinishReasonStop:
		return FinishStop
	case mistral.FinishReasonToolCalls:
		return FinishToolCall
	case mistral.FinishReasonLength, mistral.FinishReasonModelLength:
		return FinishLength
	}
	return FinishOther
}

func mistralFailure(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var status *mistral.APIStatusError
	if errors.As(err, &status) {
		kind := FailureProvider
		if status.StatusCode == http.StatusBadRequest && containsAny(string(status.Body), "context", "too long", "too many tokens") {
			kind = FailureContextOverflow
		}
		return &CompletionError{Kind: kind, Message: err.Error(), StatusCode: status.StatusCode, Err: err,
			Retryable: mistral.DefaultRetryStatus(status.StatusCode)}
	}
	var timeout *mistral.APITimeoutError
	if errors.As(err, &timeout) {
		return &CompletionError{Kind: FailureTimeout, Message: err.Error(), Retryable: true, Err: err}
	}
	return &CompletionError{Kind: FailureProvider, Message: err.Error(), Retryable: true, Err: err}
}

// ProviderType is "mistral" (Python completion_config_type).
func (p *MistralProvider) ProviderType() string { return "mistral" }
