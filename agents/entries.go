package agents

import (
	"encoding/json"
)

// Entries mirror vibe_agents.sdk.client.entries: the history of a session. On the wire an entry carries its "type":
// "message" (with "role", a ContextMessage for "context"), "tool_call" and "tool_result"; another type decodes into
// UnknownEntry.

// Entry is one entry of a session's history: MessageEntry, ContextMessage, ToolCallEntry, ToolResultEntry, or
// UnknownEntry for a type this SDK version does not know.
type Entry interface {
	// EntryID is the ID of the entry.
	EntryID() string
	entry()
}

// MessageRole is the author of a message: "user", "assistant", "system" or "context".
type MessageRole string

// The message roles.
const (
	RoleUser      MessageRole = "user"
	RoleAssistant MessageRole = "assistant"
	RoleSystem    MessageRole = "system"
	RoleContext   MessageRole = "context"
)

// MessageEntry is a message of the session.
type MessageEntry struct {
	ID      string        `json:"id"`
	TurnID  *string       `json:"turn_id"`
	Role    MessageRole   `json:"role"`
	Content ContentBlocks `json:"content"`
}

// Text joins the text of the message's text blocks.
func (m MessageEntry) Text() string { return m.Content.Text() }

// ContextMessage is context given to the model: input that is not the user's message ("input") or what a
// capability source added ("capability_source").
type ContextMessage struct {
	MessageEntry
	Kind   string  `json:"kind"`
	Source *string `json:"source"`
}

// ToolCallEntry is a tool call of the model.
type ToolCallEntry struct {
	ID         string          `json:"id"`
	TurnID     *string         `json:"turn_id"`
	ToolCallID string          `json:"tool_call_id"`
	Name       string          `json:"name"`
	Arguments  json.RawMessage `json:"arguments"`
}

// ToolResultEntry is the result of a tool call.
type ToolResultEntry struct {
	ID                string                     `json:"id"`
	TurnID            *string                    `json:"turn_id"`
	ToolCallID        string                     `json:"tool_call_id"`
	Name              *string                    `json:"name"`
	Content           ContentBlocks              `json:"content"`
	StructuredContent json.RawMessage            `json:"structured_content,omitempty"`
	IsError           bool                       `json:"is_error"`
	Meta              map[string]json.RawMessage `json:"meta,omitempty"`
}

// UnknownEntry is an entry whose type this SDK version does not know.
type UnknownEntry struct {
	ID     string
	TurnID *string
	Type   string
	Raw    map[string]json.RawMessage
}

func (m MessageEntry) EntryID() string    { return m.ID }
func (t ToolCallEntry) EntryID() string   { return t.ID }
func (t ToolResultEntry) EntryID() string { return t.ID }
func (u UnknownEntry) EntryID() string    { return u.ID }

func (MessageEntry) entry()    {}
func (ContextMessage) entry()  {}
func (ToolCallEntry) entry()   {}
func (ToolResultEntry) entry() {}
func (UnknownEntry) entry()    {}

// MarshalJSON writes the entry with its "type".
func (m MessageEntry) MarshalJSON() ([]byte, error) {
	type plain MessageEntry
	if m.Content == nil {
		m.Content = ContentBlocks{}
	}
	return marshalTagged("type", "message", plain(m))
}

// MarshalJSON writes the entry with its "type" and role "context".
func (c ContextMessage) MarshalJSON() ([]byte, error) {
	c.Role = RoleContext
	if c.Content == nil {
		c.Content = ContentBlocks{}
	}
	return marshalTagged("type", "message", struct {
		ID      string        `json:"id"`
		TurnID  *string       `json:"turn_id"`
		Role    MessageRole   `json:"role"`
		Content ContentBlocks `json:"content"`
		Kind    string        `json:"kind"`
		Source  *string       `json:"source"`
	}{c.ID, c.TurnID, c.Role, c.Content, c.Kind, c.Source})
}

// MarshalJSON writes the entry with its "type".
func (t ToolCallEntry) MarshalJSON() ([]byte, error) {
	type plain ToolCallEntry
	return marshalTagged("type", "tool_call", plain(t))
}

// MarshalJSON writes the entry with its "type".
func (t ToolResultEntry) MarshalJSON() ([]byte, error) {
	type plain ToolResultEntry
	if t.Content == nil {
		t.Content = ContentBlocks{}
	}
	return marshalTagged("type", "tool_result", plain(t))
}

// MarshalJSON writes back the object the entry was read from.
func (u UnknownEntry) MarshalJSON() ([]byte, error) { return marshalUnknown("type", u.Type, u.Raw) }

// DecodeEntry reads an entry by its "type".
func DecodeEntry(data []byte) (Entry, error) {
	tag, _, err := readTag(data, "type")
	if err != nil {
		return nil, err
	}
	switch tag {
	case "message":
		message, err := decodeAs[MessageEntry](data)
		if err != nil {
			return nil, err
		}
		if message.Role != RoleContext {
			return *message, nil
		}
		context, err := decodeAs[struct {
			Kind   string  `json:"kind"`
			Source *string `json:"source"`
		}](data)
		if err != nil {
			return nil, err
		}
		if context.Kind != "input" && context.Kind != "capability_source" {
			// Python: a context message of another kind (a child agent's result) is an UnknownEntry.
			break
		}
		return ContextMessage{MessageEntry: *message, Kind: context.Kind, Source: context.Source}, nil
	case "tool_call":
		call, err := decodeAs[ToolCallEntry](data)
		if err != nil {
			return nil, err
		}
		return *call, nil
	case "tool_result":
		result, err := decodeAs[ToolResultEntry](data)
		if err != nil {
			return nil, err
		}
		return *result, nil
	}
	head, err := decodeAs[struct {
		ID     string  `json:"id"`
		TurnID *string `json:"turn_id"`
	}](data)
	if err != nil {
		return nil, err
	}
	raw, err := rawObject(data)
	if err != nil {
		return nil, err
	}
	delete(raw, "type")
	return UnknownEntry{ID: head.ID, TurnID: head.TurnID, Type: tag, Raw: raw}, nil
}
