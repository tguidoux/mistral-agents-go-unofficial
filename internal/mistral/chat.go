package mistral

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
)

// Message roles.
const (
	RoleSystem    = "system"
	RoleUser      = "user"
	RoleAssistant = "assistant"
	RoleTool      = "tool"
)

// Finish reasons of a completion choice.
const (
	FinishReasonStop        = "stop"
	FinishReasonLength      = "length"
	FinishReasonModelLength = "model_length"
	FinishReasonError       = "error"
	FinishReasonToolCalls   = "tool_calls"
)

// Message is one chat message (Python `SystemMessage | UserMessage | AssistantMessage | ToolMessage`).
type Message struct {
	Role    string
	Content Content
	// ToolCalls are the calls an assistant message makes.
	ToolCalls []ToolCall
	// Prefix marks an assistant message the answer must start with.
	Prefix bool
	// ToolCallID and Name identify the call a tool message answers.
	ToolCallID string
	Name       string
}

// SystemMessage returns a system message.
func SystemMessage(text string) Message { return Message{Role: RoleSystem, Content: TextContent(text)} }

// UserMessage returns a user message with text content.
func UserMessage(text string) Message { return Message{Role: RoleUser, Content: TextContent(text)} }

// UserChunksMessage returns a user message with chunk content.
func UserChunksMessage(chunks ...ContentChunk) Message {
	return Message{Role: RoleUser, Content: ChunksContent(chunks...)}
}

// AssistantMessage returns an assistant message.
func AssistantMessage(text string, toolCalls ...ToolCall) Message {
	return Message{Role: RoleAssistant, Content: TextContent(text), ToolCalls: toolCalls}
}

// ToolMessage returns the answer to one tool call.
func ToolMessage(toolCallID, name, text string) Message {
	return Message{Role: RoleTool, Content: TextContent(text), ToolCallID: toolCallID, Name: name}
}

type messageWire struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	ToolCalls  []ToolCall      `json:"tool_calls,omitempty"`
	Prefix     bool            `json:"prefix,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`
	Name       string          `json:"name,omitempty"`
}

// assistantWire is an assistant message as the Python SDK's AssistantMessage serializes it: "prefix" always,
// "content" only when the message has some.
type assistantWire struct {
	Role      string          `json:"role"`
	Content   json.RawMessage `json:"content,omitempty"`
	ToolCalls []ToolCall      `json:"tool_calls,omitempty"`
	Prefix    bool            `json:"prefix"`
}

// MarshalJSON encodes the message. An assistant message always sends "prefix" and leaves out "content" when it has
// none, as the Python SDK does.
func (m Message) MarshalJSON() ([]byte, error) {
	if m.Role == RoleAssistant {
		var content json.RawMessage
		if m.Content.IsChunks() || m.Content.Text != "" {
			encoded, err := json.Marshal(m.Content)
			if err != nil {
				return nil, err
			}
			content = encoded
		}
		return json.Marshal(assistantWire{Role: m.Role, Content: content, ToolCalls: m.ToolCalls, Prefix: m.Prefix})
	}
	content, err := json.Marshal(m.Content)
	if err != nil {
		return nil, err
	}
	return json.Marshal(messageWire{
		Role: m.Role, Content: content, ToolCalls: m.ToolCalls, Prefix: m.Prefix,
		ToolCallID: m.ToolCallID, Name: m.Name,
	})
}

// UnmarshalJSON decodes a message of any role.
func (m *Message) UnmarshalJSON(data []byte) error {
	var wire messageWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*m = Message{Role: wire.Role, ToolCalls: wire.ToolCalls, Prefix: wire.Prefix, ToolCallID: wire.ToolCallID, Name: wire.Name}
	if len(wire.Content) > 0 {
		return m.Content.UnmarshalJSON(wire.Content)
	}
	return nil
}

// ToolCall is a function call of the model. In a streamed delta, Arguments is a fragment to append.
type ToolCall struct {
	ID       string       `json:"id,omitempty"`
	Type     string       `json:"type,omitempty"`
	Function FunctionCall `json:"function"`
	// Index orders the calls of one message; streamed deltas use it to say which call they extend.
	Index *int `json:"index,omitempty"`
}

// FunctionCall names a function and its JSON-encoded arguments.
type FunctionCall struct {
	Name      string
	Arguments string
}

// MarshalJSON sends the arguments as a JSON string.
func (f FunctionCall) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	}{f.Name, f.Arguments})
}

// UnmarshalJSON accepts arguments as a JSON string or as an object, which is re-encoded as a string.
func (f *FunctionCall) UnmarshalJSON(data []byte) error {
	var wire struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	*f = FunctionCall{Name: wire.Name}
	args := bytes.TrimSpace(wire.Arguments)
	switch {
	case len(args) == 0 || bytes.Equal(args, []byte("null")):
	case args[0] == '"':
		return json.Unmarshal(args, &f.Arguments)
	default:
		var compact bytes.Buffer
		if err := json.Compact(&compact, args); err != nil {
			return err
		}
		f.Arguments = compact.String()
	}
	return nil
}

// Tool is a tool the model may call. Type is "function" for [Function] tools; other built-in tool types
// (image_generation, document_library, connector) set Type and their fields in Extra.
type Tool struct {
	Type     string
	Function *Function
	Extra    map[string]any
}

// FunctionTool returns a function tool.
func FunctionTool(name, description string, parameters any) Tool {
	return Tool{Type: "function", Function: &Function{Name: name, Description: description, Parameters: parameters}}
}

// Function describes a function tool. Parameters is its JSON schema.
type Function struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Parameters  any    `json:"parameters"`
	Strict      *bool  `json:"strict,omitempty"`
}

// MarshalJSON encodes the tool and its extra fields.
func (t Tool) MarshalJSON() ([]byte, error) {
	fields := map[string]any{}
	for key, value := range t.Extra {
		fields[key] = value
	}
	toolType := t.Type
	if toolType == "" {
		toolType = "function"
	}
	fields["type"] = toolType
	if t.Function != nil {
		function := *t.Function
		if function.Parameters == nil {
			function.Parameters = map[string]any{"type": "object", "properties": map[string]any{}}
		}
		fields["function"] = function
	}
	return json.Marshal(fields)
}

// UnmarshalJSON decodes the tool, keeping unknown fields in Extra.
func (t *Tool) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	*t = Tool{}
	if raw, ok := fields["type"]; ok {
		if err := json.Unmarshal(raw, &t.Type); err != nil {
			return err
		}
		delete(fields, "type")
	}
	if raw, ok := fields["function"]; ok {
		t.Function = &Function{}
		if err := json.Unmarshal(raw, t.Function); err != nil {
			return err
		}
		delete(fields, "function")
	}
	for key, raw := range fields {
		if t.Extra == nil {
			t.Extra = map[string]any{}
		}
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		t.Extra[key] = value
	}
	return nil
}

// Tool choice modes.
const (
	ToolChoiceAuto     = "auto"
	ToolChoiceNone     = "none"
	ToolChoiceAny      = "any"
	ToolChoiceRequired = "required"
)

// ToolChoice is a mode ("auto", "none", "any", "required") or, with FunctionName set, one function the model must
// call.
type ToolChoice struct {
	Mode         string
	FunctionName string
}

// ToolChoiceMode returns a mode tool choice.
func ToolChoiceMode(mode string) *ToolChoice { return &ToolChoice{Mode: mode} }

// ToolChoiceFunction forces the model to call the named function.
func ToolChoiceFunction(name string) *ToolChoice { return &ToolChoice{FunctionName: name} }

// MarshalJSON encodes a mode string or a named tool choice object.
func (t ToolChoice) MarshalJSON() ([]byte, error) {
	if t.FunctionName != "" {
		return json.Marshal(map[string]any{"type": "function", "function": map[string]string{"name": t.FunctionName}})
	}
	return json.Marshal(t.Mode)
}

// UnmarshalJSON decodes a mode string or a named tool choice object.
func (t *ToolChoice) UnmarshalJSON(data []byte) error {
	*t = ToolChoice{}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		return json.Unmarshal(trimmed, &t.Mode)
	}
	var named struct {
		Function struct {
			Name string `json:"name"`
		} `json:"function"`
	}
	if err := json.Unmarshal(trimmed, &named); err != nil {
		return err
	}
	t.FunctionName = named.Function.Name
	return nil
}

// Response format types.
const (
	ResponseFormatText       = "text"
	ResponseFormatJSONObject = "json_object"
	ResponseFormatJSONSchema = "json_schema"
)

// ResponseFormat constrains the output format.
type ResponseFormat struct {
	Type       string      `json:"type"`
	JSONSchema *JSONSchema `json:"json_schema,omitempty"`
}

// JSONSchema is the schema of a json_schema response format (Python `JSONSchema.schema_definition`, sent as
// `schema`).
type JSONSchema struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Schema      any    `json:"schema"`
	Strict      bool   `json:"strict,omitempty"`
}

// JSONSchemaFormat returns a json_schema response format.
func JSONSchemaFormat(name string, schema any, strict bool) *ResponseFormat {
	return &ResponseFormat{Type: ResponseFormatJSONSchema, JSONSchema: &JSONSchema{Name: name, Schema: schema, Strict: strict}}
}

// Prediction is the expected completion of a predicted-outputs request.
type Prediction struct {
	Type    string `json:"type"`
	Content string `json:"content"`
}

// ChatCompletionRequest is the body of POST /v1/chat/completions. Extra carries fields this type does not name;
// they are merged into the body.
type ChatCompletionRequest struct {
	Model             string          `json:"model"`
	Messages          []Message       `json:"messages"`
	Temperature       *float64        `json:"temperature,omitempty"`
	TopP              *float64        `json:"top_p,omitempty"`
	MaxTokens         *int            `json:"max_tokens,omitempty"`
	MinTokens         *int            `json:"min_tokens,omitempty"`
	Stream            bool            `json:"stream"`
	Stop              []string        `json:"stop,omitempty"`
	RandomSeed        *int            `json:"random_seed,omitempty"`
	ResponseFormat    *ResponseFormat `json:"response_format,omitempty"`
	Tools             []Tool          `json:"tools,omitempty"`
	ToolChoice        *ToolChoice     `json:"tool_choice,omitempty"`
	PresencePenalty   *float64        `json:"presence_penalty,omitempty"`
	FrequencyPenalty  *float64        `json:"frequency_penalty,omitempty"`
	N                 *int            `json:"n,omitempty"`
	Prediction        *Prediction     `json:"prediction,omitempty"`
	ParallelToolCalls *bool           `json:"parallel_tool_calls,omitempty"`
	// PromptMode is "reasoning" or empty.
	PromptMode string `json:"prompt_mode,omitempty"`
	// ReasoningEffort is "none", "minimal", "low", "medium", "high", "xhigh" or "max", or empty for no field.
	ReasoningEffort string         `json:"reasoning_effort,omitempty"`
	SafePrompt      bool           `json:"safe_prompt,omitempty"`
	Metadata        map[string]any `json:"metadata,omitempty"`
	// StreamOptions tunes a streamed answer.
	StreamOptions *StreamOptions `json:"stream_options,omitempty"`
	Extra         map[string]any `json:"-"`
}

// StreamOptions tunes a streamed answer: the usage in the last chunk, and tool calls streamed as they are written.
type StreamOptions struct {
	IncludeUsage    bool `json:"include_usage"`
	StreamToolCalls bool `json:"stream_tool_calls"`
}

// MarshalJSON encodes the request and merges Extra into it.
func (r ChatCompletionRequest) MarshalJSON() ([]byte, error) {
	type plain ChatCompletionRequest
	encoded, err := json.Marshal(plain(r))
	if err != nil || len(r.Extra) == 0 {
		return encoded, err
	}
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(encoded, &fields); err != nil {
		return nil, err
	}
	for key, value := range r.Extra {
		raw, err := json.Marshal(value)
		if err != nil {
			return nil, fmt.Errorf("mistral: encode extra field %q: %w", key, err)
		}
		fields[key] = raw
	}
	return json.Marshal(fields)
}

// UsageInfo counts the tokens of a completion.
type UsageInfo struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
	// PromptAudioSeconds is set for audio input.
	PromptAudioSeconds *int `json:"prompt_audio_seconds,omitempty"`
}

// ChatCompletionChoice is one choice of a completion.
type ChatCompletionChoice struct {
	Index        int     `json:"index"`
	Message      Message `json:"message"`
	FinishReason string  `json:"finish_reason"`
}

// ChatCompletionResponse is the answer of a non-streaming completion.
type ChatCompletionResponse struct {
	ID      string                 `json:"id"`
	Object  string                 `json:"object"`
	Model   string                 `json:"model"`
	Created int64                  `json:"created"`
	Usage   UsageInfo              `json:"usage"`
	Choices []ChatCompletionChoice `json:"choices"`
}

// Complete sends a non-streaming chat completion (Python `client.chat.complete_async`).
func (c *Client) Complete(ctx context.Context, req ChatCompletionRequest, opts ...RequestOption) (*ChatCompletionResponse, error) {
	req.Stream = false
	var resp ChatCompletionResponse
	if err := c.Do(ctx, http.MethodPost, "/v1/chat/completions", req, &resp, opts...); err != nil {
		return nil, err
	}
	return &resp, nil
}
