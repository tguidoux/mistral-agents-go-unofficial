package agents

import (
	"encoding/json"
	"errors"
)

// ToolAnnotations are hints about what a tool does, sent to approvers with each approval of it. The model does not
// see them. On the wire they follow MCP's camelCase names.
type ToolAnnotations struct {
	ReadOnlyHint    bool `json:"readOnlyHint"`
	DestructiveHint bool `json:"destructiveHint"`
	IdempotentHint  bool `json:"idempotentHint"`
	OpenWorldHint   bool `json:"openWorldHint"`
	// Extra holds the fields an MCP server lists that this SDK does not name, such as "title".
	Extra map[string]json.RawMessage `json:"-"`
}

// DefaultToolAnnotations are MCP's defaults: not read-only, destructive, not idempotent, open-world.
func DefaultToolAnnotations() ToolAnnotations {
	return ToolAnnotations{DestructiveHint: true, OpenWorldHint: true}
}

// MarshalJSON writes the hints and the extra fields.
func (a ToolAnnotations) MarshalJSON() ([]byte, error) {
	type plain ToolAnnotations
	return marshalWithExtra(plain(a), a.Extra)
}

// UnmarshalJSON reads the hints, with MCP's defaults, and keeps the other fields in Extra.
func (a *ToolAnnotations) UnmarshalJSON(data []byte) error {
	type plain ToolAnnotations
	decoded := plain(DefaultToolAnnotations())
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	extra, err := extraFields(data, "readOnlyHint", "destructiveHint", "idempotentHint", "openWorldHint")
	if err != nil {
		return err
	}
	decoded.Extra = extra
	*a = ToolAnnotations(decoded)
	return nil
}

// ToolDefinition is what the model and approvers read about a tool. On the wire it follows MCP's Tool, with
// camelCase names and "_meta".
type ToolDefinition struct {
	Name         string          `json:"name"`
	Title        *string         `json:"title,omitempty"`
	Description  string          `json:"description"`
	InputSchema  json.RawMessage `json:"inputSchema"`
	OutputSchema json.RawMessage `json:"outputSchema,omitempty"`
	Annotations  ToolAnnotations `json:"annotations"`
	Source       *string         `json:"source,omitempty"`
	Icons        json.RawMessage `json:"icons,omitempty"`
	Meta         json.RawMessage `json:"_meta,omitempty"`
	Execution    json.RawMessage `json:"execution,omitempty"`
}

// DisplayTitle is the title for people: Title, else the annotations' "title", else "".
func (d ToolDefinition) DisplayTitle() string {
	if d.Title != nil {
		return *d.Title
	}
	var listed string
	if raw, ok := d.Annotations.Extra["title"]; ok && json.Unmarshal(raw, &listed) == nil {
		return listed
	}
	return ""
}

// noArguments is the input schema of a tool without arguments.
var noArguments = json.RawMessage(`{"type":"object","properties":{}}`)

func marshalWithExtra(value any, extra map[string]json.RawMessage) ([]byte, error) {
	body, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	if len(extra) == 0 {
		return body, nil
	}
	fields, err := rawObject(body)
	if err != nil {
		return nil, err
	}
	for key, raw := range extra {
		if _, known := fields[key]; !known {
			fields[key] = raw
		}
	}
	return json.Marshal(fields)
}

func extraFields(data []byte, known ...string) (map[string]json.RawMessage, error) {
	fields, err := rawObject(data)
	if err != nil {
		return nil, err
	}
	for _, key := range known {
		delete(fields, key)
	}
	if len(fields) == 0 {
		return nil, nil
	}
	return fields, nil
}

// ToolResult is a tool's result with content blocks: what the model reads, the structured content it gets, and
// metadata for the client.
type ToolResult struct {
	Content ContentBlocks `json:"content"`
	// StructuredContent is the result as JSON, or nil.
	StructuredContent json.RawMessage            `json:"structured_content,omitempty"`
	IsError           bool                       `json:"is_error"`
	Meta              map[string]json.RawMessage `json:"meta"`
}

// ToolResultError returns the result of a failed tool: message as text, with structured content and metadata.
func ToolResultError(message string, structuredContent any, meta map[string]json.RawMessage) (ToolResult, error) {
	result := ToolResult{Content: ContentBlocks{TextBlock(message)}, IsError: true, Meta: copyRaw(meta)}
	if structuredContent != nil {
		encoded, err := json.Marshal(structuredContent)
		if err != nil {
			return ToolResult{}, NewSdkError("ToolResult structured_content must be JSON: " + err.Error())
		}
		result.StructuredContent = encoded
	}
	return result, nil
}

// Validate refuses a block the session does not take in a tool result.
func (r ToolResult) Validate() error {
	if err := refuseUnsupportedBlocks(r.Content, false); err != nil {
		return NewSdkError(err.Error())
	}
	return nil
}

// MarshalJSON writes content and meta as a list and an object, never null.
func (r ToolResult) MarshalJSON() ([]byte, error) {
	type plain ToolResult
	if r.Content == nil {
		r.Content = ContentBlocks{}
	}
	if r.Meta == nil {
		r.Meta = map[string]json.RawMessage{}
	}
	return json.Marshal(plain(r))
}

func copyRaw(values map[string]json.RawMessage) map[string]json.RawMessage {
	out := make(map[string]json.RawMessage, len(values))
	for key, value := range values {
		out[key] = value
	}
	return out
}

// ToolError is an error a tool returns for a failure the model should read. Any other error a tool returns follows
// the agent's ToolErrors policy.
type ToolError struct {
	Message           string
	StructuredContent any
	Meta              map[string]json.RawMessage
}

// NewToolError returns a ToolError with message.
func NewToolError(message string) *ToolError { return &ToolError{Message: message} }

func (e *ToolError) Error() string { return e.Message }

// ToolResult is the result the model reads for the error.
func (e *ToolError) ToolResult() (ToolResult, error) {
	return ToolResultError(e.Message, e.StructuredContent, e.Meta)
}

// FailedToolResult is the result the model reads for an error a tool returned, under the policy toolErrors.
func FailedToolResult(err error, toolErrors ToolErrors) (ToolResult, error) {
	var toolError *ToolError
	if errors.As(err, &toolError) {
		return toolError.ToolResult()
	}
	if toolErrors == ToolErrorsShow {
		return ToolResultError(errorTypeName(err)+": "+err.Error(), nil, nil)
	}
	return ToolResultError(UnexpectedToolErrorText, nil, nil)
}

func errorTypeName(err error) string {
	name := typeName(err)
	if name == "" {
		return "error"
	}
	return name
}
