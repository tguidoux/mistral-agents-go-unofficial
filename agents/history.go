package agents

import (
	"encoding/json"
	"fmt"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// ProtocolError is an error the session reported, such as the error of a failed turn or tool call.
type ProtocolError struct {
	Message   string          `json:"message"`
	Code      *string         `json:"code,omitempty"`
	Retryable bool            `json:"retryable"`
	Details   json.RawMessage `json:"details,omitempty"`
}

// Error returns the message, with its code when there is one.
func (e ProtocolError) Error() string {
	if e.Code != nil && *e.Code != "" {
		return fmt.Sprintf("%s: %s", *e.Code, e.Message)
	}
	return e.Message
}

// TokenUsage is the tokens a model call, a turn or a session used.
type TokenUsage struct {
	InputTokens       int64 `json:"input_tokens"`
	OutputTokens      int64 `json:"output_tokens"`
	TotalTokens       int64 `json:"total_tokens"`
	CachedInputTokens int64 `json:"cached_input_tokens"`
	CacheWriteTokens  int64 `json:"cache_write_tokens"`
	ReasoningTokens   int64 `json:"reasoning_tokens"`
}

// Validate checks the counts as the Harness does.
func (u TokenUsage) Validate() error {
	for _, count := range []int64{u.InputTokens, u.OutputTokens, u.TotalTokens, u.CachedInputTokens,
		u.CacheWriteTokens, u.ReasoningTokens} {
		if count < 0 {
			return NewSdkError("token counts must be greater than or equal to 0")
		}
	}
	if u.TotalTokens != u.InputTokens+u.OutputTokens {
		return NewSdkError("total_tokens must equal input_tokens + output_tokens")
	}
	if u.CachedInputTokens > u.InputTokens {
		return NewSdkError("cached_input_tokens must not exceed input_tokens")
	}
	return nil
}

// HistoryImportEntry is one entry of a conversation a session starts from: HistoryImportMessage,
// HistoryImportReasoning, HistoryImportToolCall, HistoryImportToolResult or HistoryImportSnapshot.
type HistoryImportEntry interface {
	historyImportType() string
}

// HistoryImportMessage is a message of an imported conversation.
type HistoryImportMessage struct {
	// Role is "system", "user" or "assistant".
	Role    string        `json:"role"`
	Content ContentBlocks `json:"content"`
}

// HistoryImportReasoning is the model's reasoning in an imported conversation.
type HistoryImportReasoning struct {
	Text string `json:"text"`
}

// HistoryImportToolCall is a tool call of an imported conversation.
type HistoryImportToolCall struct {
	ToolCallID string `json:"toolCallId"`
	// ToolKind is "builtin", "local", "mcp", "client", "plugin" or "connector"; empty is "local".
	ToolKind  string          `json:"toolKind,omitempty"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// HistoryImportToolResult is a tool result of an imported conversation: a result or an error, not both.
type HistoryImportToolResult struct {
	ToolCallID  string                     `json:"toolCallId"`
	Name        *string                    `json:"name,omitempty"`
	Result      json.RawMessage            `json:"result,omitempty"`
	Error       *ProtocolError             `json:"error,omitempty"`
	Annotations map[string]json.RawMessage `json:"annotations,omitempty"`
}

// HistoryImportSnapshot is a task's snapshot in an imported conversation.
type HistoryImportSnapshot struct {
	TaskName     string          `json:"taskName"`
	SnapshotType string          `json:"snapshotType"`
	Value        json.RawMessage `json:"value,omitempty"`
}

func (HistoryImportMessage) historyImportType() string    { return "message" }
func (HistoryImportReasoning) historyImportType() string  { return "reasoning" }
func (HistoryImportToolCall) historyImportType() string   { return "tool_call" }
func (HistoryImportToolResult) historyImportType() string { return "tool_result" }
func (HistoryImportSnapshot) historyImportType() string   { return "snapshot" }

// MarshalJSON writes the entry with its "type".
func (h HistoryImportMessage) MarshalJSON() ([]byte, error) {
	type plain HistoryImportMessage
	if h.Content == nil {
		h.Content = ContentBlocks{}
	}
	return marshalTagged("type", h.historyImportType(), plain(h))
}

// MarshalJSON writes the entry with its "type".
func (h HistoryImportReasoning) MarshalJSON() ([]byte, error) {
	type plain HistoryImportReasoning
	return marshalTagged("type", h.historyImportType(), plain(h))
}

// MarshalJSON writes the entry with its "type".
func (h HistoryImportToolCall) MarshalJSON() ([]byte, error) {
	type plain HistoryImportToolCall
	return marshalTagged("type", h.historyImportType(), plain(h))
}

// MarshalJSON writes the entry with its "type".
func (h HistoryImportToolResult) MarshalJSON() ([]byte, error) {
	type plain HistoryImportToolResult
	return marshalTagged("type", h.historyImportType(), plain(h))
}

// MarshalJSON writes the entry with its "type".
func (h HistoryImportSnapshot) MarshalJSON() ([]byte, error) {
	type plain HistoryImportSnapshot
	return marshalTagged("type", h.historyImportType(), plain(h))
}

// Validate checks the entry as the session protocol does.
func (h HistoryImportToolResult) Validate() error {
	if h.Error != nil && len(h.Result) > 0 && string(h.Result) != "null" {
		return NewSdkError("Imported tool results cannot contain both result and error")
	}
	return nil
}

// Validate checks that the message's blocks are ones a session takes.
func (h HistoryImportMessage) Validate() error {
	switch h.Role {
	case "system", "user", "assistant":
	default:
		return sdkErrorf("history message role must be 'system', 'user' or 'assistant', not %s", pyfmt.Repr(h.Role))
	}
	if err := refuseUnsupportedBlocks(h.Content, true); err != nil {
		return NewSdkError(err.Error())
	}
	return nil
}

// DecodeHistoryImportEntry reads one imported entry. The union is closed: an unknown type is an error.
func DecodeHistoryImportEntry(data []byte) (HistoryImportEntry, error) {
	tag, _, err := readTag(data, "type")
	if err != nil {
		return nil, err
	}
	switch tag {
	case "message":
		entry, err := decodeAs[HistoryImportMessage](data)
		if err != nil {
			return nil, err
		}
		return *entry, entry.Validate()
	case "reasoning":
		entry, err := decodeAs[HistoryImportReasoning](data)
		if err != nil {
			return nil, err
		}
		return *entry, nil
	case "tool_call":
		entry, err := decodeAs[HistoryImportToolCall](data)
		if err != nil {
			return nil, err
		}
		return *entry, nil
	case "tool_result":
		entry, err := decodeAs[HistoryImportToolResult](data)
		if err != nil {
			return nil, err
		}
		return *entry, entry.Validate()
	case "snapshot":
		entry, err := decodeAs[HistoryImportSnapshot](data)
		if err != nil {
			return nil, err
		}
		return *entry, nil
	}
	return nil, sdkErrorf("history entry type %s is not one of 'message', 'reasoning', 'tool_call', "+
		"'tool_result' or 'snapshot'", pyfmt.Repr(tag))
}
