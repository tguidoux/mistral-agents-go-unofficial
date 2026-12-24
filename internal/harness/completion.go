package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"strings"
)

// Completion types mirror mistralai.vibe.harness.runtime.completion.models: what the loop asks a provider and the
// stream items a provider yields.

// The completion purposes.
const (
	PurposeAgent      = "agent"
	PurposeCompaction = "compaction"
)

// The finish reasons a provider reports.
const (
	FinishStop          = "stop"
	FinishToolCall      = "tool_call"
	FinishLength        = "length"
	FinishContentFilter = "content_filter"
	FinishOther         = "other"
)

// The message roles of a completion request.
const (
	RoleSystem    = "system"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

// ModelToolCall is a tool call of an assistant message: the model-visible name and the raw JSON arguments.
type ModelToolCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
	// ProviderID is the id the model gave the call, which the provider sends back; ID is then the harness's own
	// (Python keeps the provider's id in the call's _meta).
	ProviderID string `json:"-"`
}

// Message is one message of a completion request (Python CompletionMessage).
type Message struct {
	Role string `json:"role"`
	// Content is the content of a system, user, tool or assistant message.
	Content Content `json:"content,omitempty"`
	// Reasoning is an assistant message's reasoning text.
	Reasoning string `json:"reasoning,omitempty"`
	// ToolCalls are an assistant message's tool calls.
	ToolCalls []ModelToolCall `json:"tool_calls,omitempty"`
	// ToolCallID is the call a tool message answers.
	ToolCallID string `json:"tool_call_id,omitempty"`
	// Name is the tool name of a tool message.
	Name string `json:"name,omitempty"`
}

// FunctionSpec is a tool the model may call (Python CompletionToolDefinition).
type FunctionSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

// OutputType is the format a turn's final answer takes: a name and a JSON Schema of an object.
type OutputType struct {
	Name   string          `json:"name"`
	Schema json.RawMessage `json:"json_schema"`
}

// CompletionRequest is one model call (Python CompletionRequest).
type CompletionRequest struct {
	ActionID      string
	TurnID        string
	Purpose       string
	Iteration     int
	MaxIterations int
	Messages      []Message
	Tools         []FunctionSpec
	// OutputType is the format the answer takes, or nil.
	OutputType *OutputType
	// Model is the model the agent declares; a provider may call its own.
	Model string
	// ReasoningEffort and Temperature are nil for the model's defaults.
	ReasoningEffort *string
	Temperature     *float64
	// Metadata is the call's attribution (session_id, parent_session_id, call_type), or nil when telemetry is off.
	Metadata map[string]string
}

// The call types of a request's metadata (Python completion_call_type).
const (
	CallTypeMain      = "main_call"
	CallTypeSecondary = "secondary_call"
)

// callType is "main_call" for a turn's first agent call and "secondary_call" for any other.
func callType(purpose string, iteration int) string {
	if purpose == PurposeAgent && iteration == 0 {
		return CallTypeMain
	}
	return CallTypeSecondary
}

// StreamItem is one item a provider streams: ContentDelta, ReasoningDelta, ToolCallStarted, ToolCallArguments or
// Finished.
type StreamItem interface{ streamItem() }

// ContentDelta is assistant content the model wrote (Python ModelAssistantContentDelta).
type ContentDelta struct{ Content Content }

// ReasoningDelta is reasoning text the model wrote.
type ReasoningDelta struct{ Text string }

// ToolCallStarted is a tool call the model started (Python ModelToolCallStartedDelta).
type ToolCallStarted struct{ CallID, Name string }

// ToolCallArguments is a fragment of a tool call's JSON arguments (Python ModelToolCallArgumentsDelta).
type ToolCallArguments struct{ CallID, JSON string }

// Finished ends the stream (Python ModelCompletionFinished).
type Finished struct {
	FinishReason string
	Usage        *Usage
}

func (ContentDelta) streamItem()      {}
func (ReasoningDelta) streamItem()    {}
func (ToolCallStarted) streamItem()   {}
func (ToolCallArguments) streamItem() {}
func (Finished) streamItem()          {}

// Usage is the tokens of one model call.
type Usage struct {
	InputTokens      int64 `json:"input_tokens"`
	OutputTokens     int64 `json:"output_tokens"`
	CacheReadTokens  int64 `json:"cache_read_tokens"`
	CacheWriteTokens int64 `json:"cache_write_tokens"`
	ReasoningTokens  int64 `json:"reasoning_tokens"`
}

// CompletionProvider answers model calls (Python CompletionProvider): Complete streams the answer to request. An
// error ends the stream; a *CompletionError says whether a retry may help.
type CompletionProvider interface {
	Complete(ctx context.Context, request *CompletionRequest) iter.Seq2[StreamItem, error]
}

// ProviderTyped is a provider that names its completion config type: "mistral", "openai", "anthropic", ... (Python
// completion_config_type), which labels its model attempts.
type ProviderTyped interface {
	ProviderType() string
}

// ProviderTypeOf is the completion config type of provider, or "" when it names none.
func ProviderTypeOf(provider CompletionProvider) string {
	if typed, ok := provider.(ProviderTyped); ok {
		return typed.ProviderType()
	}
	return ""
}

// HistoryModeOff is the completion history mode of every model call this harness makes: it keeps no completion
// history store, so it sends the whole conversation (Python CompletionHistoryMode.OFF, the mode without a source).
const HistoryModeOff = "off"

// The completion failure kinds (Python CompletionFailureKind).
const (
	FailureProvider              = "provider"
	FailureIncomplete            = "incomplete"
	FailureTimeout               = "timeout"
	FailureContextOverflow       = "context_overflow"
	FailureOutputTypeUnsupported = "output_type_unsupported"
	FailureCredentialUnavailable = "credential_unavailable"
)

// CompletionError is a model call that failed (Python CompletionError with its CompletionFailure).
type CompletionError struct {
	Kind       string
	Message    string
	Retryable  bool
	StatusCode int
	Err        error
}

func (e *CompletionError) Error() string { return e.Message }

// Unwrap returns the cause.
func (e *CompletionError) Unwrap() error { return e.Err }

// AsCompletionError returns err as a *CompletionError, wrapping another error as a provider failure.
func AsCompletionError(err error) *CompletionError {
	var completion *CompletionError
	if errors.As(err, &completion) {
		return completion
	}
	return &CompletionError{Kind: FailureProvider, Message: err.Error(), Err: err}
}

// Reply is a model call's whole answer, as the loop folds the stream.
type Reply struct {
	Content      Content
	Reasoning    string
	ToolCalls    []ModelToolCall
	FinishReason string
	Usage        *Usage
}

// Text joins the text of the reply's content.
func (r *Reply) Text() string { return r.Content.Text() }

// replyBuilder folds stream items into a Reply.
type replyBuilder struct {
	reply   Reply
	text    strings.Builder
	order   []string
	calls   map[string]*ModelToolCall
	content Content
}

func (b *replyBuilder) add(item StreamItem) {
	switch v := item.(type) {
	case ContentDelta:
		for _, block := range v.Content {
			view := ViewOf(block)
			if view.Type == "text" && view.Text != nil {
				b.text.WriteString(*view.Text)
				continue
			}
			b.flushText()
			b.content = append(b.content, block)
		}
	case ReasoningDelta:
		b.reply.Reasoning += v.Text
	case ToolCallStarted:
		if b.calls == nil {
			b.calls = map[string]*ModelToolCall{}
		}
		if _, ok := b.calls[v.CallID]; !ok {
			b.order = append(b.order, v.CallID)
			b.calls[v.CallID] = &ModelToolCall{ID: v.CallID, Name: v.Name}
		}
	case ToolCallArguments:
		if call, ok := b.calls[v.CallID]; ok {
			call.Arguments += v.JSON
		}
	case Finished:
		b.reply.FinishReason = v.FinishReason
		b.reply.Usage = v.Usage
	}
}

func (b *replyBuilder) flushText() {
	if b.text.Len() > 0 {
		b.content = append(b.content, TextBlock(b.text.String()))
		b.text.Reset()
	}
}

func (b *replyBuilder) build() Reply {
	b.flushText()
	reply := b.reply
	reply.Content = b.content
	for _, id := range b.order {
		reply.ToolCalls = append(reply.ToolCalls, *b.calls[id])
	}
	if reply.FinishReason == "" {
		if len(reply.ToolCalls) > 0 {
			reply.FinishReason = FinishToolCall
		} else {
			reply.FinishReason = FinishStop
		}
	}
	return reply
}

// usage is what the provider reported of the call so far, or nil.
func (b *replyBuilder) usage() *Usage { return b.reply.Usage }

// ResponseFormat is the response_format of a provider for an output type (Python build_response_format_payload).
func ResponseFormat(output *OutputType, provider string) map[string]any {
	if output == nil {
		return nil
	}
	var schema any
	_ = json.Unmarshal(StrictSchema(output.Schema), &schema)
	switch provider {
	case "anthropic":
		return map[string]any{"type": "json_schema", "schema": schema}
	default:
		return map[string]any{"type": "json_schema", "json_schema": map[string]any{"name": output.Name,
			"schema": schema, "strict": true}}
	}
}

// Rendered joins the text of each block as a provider without native support for it reads it.
func (c Content) Rendered() string {
	var b strings.Builder
	for _, block := range c {
		b.WriteString(renderBlockText(block))
	}
	return b.String()
}

// renderBlockText is how a provider without native support for a block reads it.
func renderBlockText(block json.RawMessage) string {
	view := ViewOf(block)
	switch view.Type {
	case "text":
		if view.Text != nil {
			return *view.Text
		}
	case "resource_link":
		name := view.Name
		if name == "" {
			name = view.URI
		}
		return fmt.Sprintf("[resource: %s (%s)]", name, view.URI)
	case "embedded_resource":
		if view.Text != nil {
			return fmt.Sprintf("<file uri=%q media_type=%q>\n%s\n</file>", view.URI, view.MediaType, *view.Text)
		}
		return fmt.Sprintf("[file: %s (%s)]", view.URI, view.MediaType)
	case "image":
		return "[Image]"
	case "audio":
		return "[Audio]"
	}
	return ""
}

// imageURL is the URL of an image block, or of an embedded image resource, or "".
func imageURL(block json.RawMessage) string {
	view := ViewOf(block)
	switch view.Type {
	case "image":
		return view.URI
	case "embedded_resource":
		if view.Blob != nil && strings.HasPrefix(view.MediaType, "image/") {
			return "data:" + view.MediaType + ";base64," + *view.Blob
		}
	}
	return ""
}
