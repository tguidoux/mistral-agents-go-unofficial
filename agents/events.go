package agents

import (
	"encoding/json"
	"fmt"
)

// Events mirror vibe_agents.sdk.client.events: what a session's event stream gives. On the wire an event carries its
// "type"; another type decodes into UnknownEvent.

// EventHeader holds the fields every event has.
type EventHeader struct {
	// ID is the event's position in the session's events.
	ID        string  `json:"id"`
	SessionID string  `json:"session_id"`
	TurnID    *string `json:"turn_id"`
}

// Event is one event of a session: TurnStarted, TurnEnded, CallbackOpened, CallbackResolved, Notice, EntryAdded,
// EntryCompleted, TextDelta, ToolCallArgumentsDelta, TurnUpdated, SessionUpdated, or UnknownEvent.
type Event interface {
	// Header returns the fields every event has.
	Header() EventHeader
	// EventType is the event's wire "type".
	EventType() string
	event()
}

// TurnStarted is a turn that started.
type TurnStarted struct{ EventHeader }

// TurnEnded is a turn that ended; State is Completed, Interrupted, Failed or UnknownOutcome.
type TurnEnded struct {
	EventHeader
	State TurnState `json:"state"`
}

// CallbackOpened is a callback that waits for an answer.
type CallbackOpened struct {
	EventHeader
	Callback OpenCallback `json:"callback"`
}

// CallbackResolved is a callback that was answered or settled.
type CallbackResolved struct {
	EventHeader
	CallbackID string `json:"callback_id"`
}

// NoticeLevel is "info", "warning" or "error".
type NoticeLevel string

// The notice levels.
const (
	NoticeInfo    NoticeLevel = "info"
	NoticeWarning NoticeLevel = "warning"
	NoticeError   NoticeLevel = "error"
)

// Notice is a message for the user that the model never sees.
type Notice struct {
	EventHeader
	Message string          `json:"message"`
	Level   NoticeLevel     `json:"level"`
	Source  *string         `json:"source"`
	Details json.RawMessage `json:"details,omitempty"`
}

// EntryAdded is an entry added to the history; a streamed entry is completed later.
type EntryAdded struct {
	EventHeader
	Entry Entry `json:"entry"`
}

// EntryCompleted is an entry that is complete.
type EntryCompleted struct {
	EventHeader
	Entry Entry `json:"entry"`
}

// TextDelta is text the model appended to an assistant message.
type TextDelta struct {
	EventHeader
	EntryID string `json:"entry_id"`
	Text    string `json:"text"`
}

// ToolCallArgumentsDelta is a fragment of the arguments of a tool call the model writes.
type ToolCallArgumentsDelta struct {
	EventHeader
	EntryID string `json:"entry_id"`
	JSON    string `json:"json"`
}

// TurnStatus is "running", "blocked" or "terminated".
type TurnStatus string

// The turn statuses.
const (
	TurnStatusRunning    TurnStatus = "running"
	TurnStatusBlocked    TurnStatus = "blocked"
	TurnStatusTerminated TurnStatus = "terminated"
)

// TurnUpdated is a turn whose status changed.
type TurnUpdated struct {
	EventHeader
	Status TurnStatus `json:"status"`
}

// SessionUpdated is a session whose status, title or archive state changed.
type SessionUpdated struct {
	EventHeader
	Status   SessionStatus `json:"status"`
	Title    *string       `json:"title"`
	Archived bool          `json:"archived"`
}

// UnknownEvent is an event whose type this SDK version does not know.
type UnknownEvent struct {
	EventHeader
	Type string
	Raw  map[string]json.RawMessage
}

// The event types.
const (
	eventTurnStarted            = "turn_started"
	eventTurnEnded              = "turn_ended"
	eventCallbackOpened         = "callback_opened"
	eventCallbackResolved       = "callback_resolved"
	eventNotice                 = "notice"
	eventEntryAdded             = "entry_added"
	eventEntryCompleted         = "entry_completed"
	eventTextDelta              = "text_delta"
	eventToolCallArgumentsDelta = "tool_call_arguments_delta"
	eventTurnUpdated            = "turn_updated"
	eventSessionUpdated         = "session_updated"
)

func (h EventHeader) Header() EventHeader { return h }

func (TurnStarted) EventType() string            { return eventTurnStarted }
func (TurnEnded) EventType() string              { return eventTurnEnded }
func (CallbackOpened) EventType() string         { return eventCallbackOpened }
func (CallbackResolved) EventType() string       { return eventCallbackResolved }
func (Notice) EventType() string                 { return eventNotice }
func (EntryAdded) EventType() string             { return eventEntryAdded }
func (EntryCompleted) EventType() string         { return eventEntryCompleted }
func (TextDelta) EventType() string              { return eventTextDelta }
func (ToolCallArgumentsDelta) EventType() string { return eventToolCallArgumentsDelta }
func (TurnUpdated) EventType() string            { return eventTurnUpdated }
func (SessionUpdated) EventType() string         { return eventSessionUpdated }
func (e UnknownEvent) EventType() string         { return e.Type }

func (TurnStarted) event()            {}
func (TurnEnded) event()              {}
func (CallbackOpened) event()         {}
func (CallbackResolved) event()       {}
func (Notice) event()                 {}
func (EntryAdded) event()             {}
func (EntryCompleted) event()         {}
func (TextDelta) event()              {}
func (ToolCallArgumentsDelta) event() {}
func (TurnUpdated) event()            {}
func (SessionUpdated) event()         {}
func (UnknownEvent) event()           {}

// MarshalJSON writes the event with its "type".
func (e TurnStarted) MarshalJSON() ([]byte, error) {
	return marshalTagged("type", eventTurnStarted, e.EventHeader)
}

// MarshalJSON writes the event with its "type".
func (e TurnEnded) MarshalJSON() ([]byte, error) {
	type plain TurnEnded
	return marshalTagged("type", eventTurnEnded, plain(e))
}

// MarshalJSON writes the event with its "type".
func (e CallbackOpened) MarshalJSON() ([]byte, error) {
	type plain CallbackOpened
	return marshalTagged("type", eventCallbackOpened, plain(e))
}

// MarshalJSON writes the event with its "type".
func (e CallbackResolved) MarshalJSON() ([]byte, error) {
	type plain CallbackResolved
	return marshalTagged("type", eventCallbackResolved, plain(e))
}

// MarshalJSON writes the event with its "type".
func (e Notice) MarshalJSON() ([]byte, error) {
	type plain Notice
	return marshalTagged("type", eventNotice, plain(e))
}

// MarshalJSON writes the event with its "type".
func (e EntryAdded) MarshalJSON() ([]byte, error) {
	type plain EntryAdded
	return marshalTagged("type", eventEntryAdded, plain(e))
}

// MarshalJSON writes the event with its "type".
func (e EntryCompleted) MarshalJSON() ([]byte, error) {
	type plain EntryCompleted
	return marshalTagged("type", eventEntryCompleted, plain(e))
}

// MarshalJSON writes the event with its "type".
func (e TextDelta) MarshalJSON() ([]byte, error) {
	type plain TextDelta
	return marshalTagged("type", eventTextDelta, plain(e))
}

// MarshalJSON writes the event with its "type".
func (e ToolCallArgumentsDelta) MarshalJSON() ([]byte, error) {
	type plain ToolCallArgumentsDelta
	return marshalTagged("type", eventToolCallArgumentsDelta, plain(e))
}

// MarshalJSON writes the event with its "type".
func (e TurnUpdated) MarshalJSON() ([]byte, error) {
	type plain TurnUpdated
	return marshalTagged("type", eventTurnUpdated, plain(e))
}

// MarshalJSON writes the event with its "type".
func (e SessionUpdated) MarshalJSON() ([]byte, error) {
	type plain SessionUpdated
	return marshalTagged("type", eventSessionUpdated, plain(e))
}

// MarshalJSON writes back the object the event was read from.
func (e UnknownEvent) MarshalJSON() ([]byte, error) { return marshalUnknown("type", e.Type, e.Raw) }

// DecodeEvent reads an event by its "type".
func DecodeEvent(data []byte) (Event, error) {
	tag, _, err := readTag(data, "type")
	if err != nil {
		return nil, err
	}
	header, err := decodeAs[EventHeader](data)
	if err != nil {
		return nil, err
	}
	fields, err := rawObject(data)
	if err != nil {
		return nil, err
	}
	switch tag {
	case eventTurnStarted:
		return TurnStarted{EventHeader: *header}, nil
	case eventTurnEnded:
		state, err := DecodeTurnState(fields["state"])
		if err != nil {
			return nil, fmt.Errorf("turn_ended state: %w", err)
		}
		return TurnEnded{EventHeader: *header, State: state}, nil
	case eventCallbackOpened:
		callback, err := DecodeOpenCallback(fields["callback"])
		if err != nil {
			return nil, fmt.Errorf("callback_opened callback: %w", err)
		}
		return CallbackOpened{EventHeader: *header, Callback: callback}, nil
	case eventEntryAdded, eventEntryCompleted:
		entry, err := DecodeEntry(fields["entry"])
		if err != nil {
			return nil, fmt.Errorf("%s entry: %w", tag, err)
		}
		if tag == eventEntryAdded {
			return EntryAdded{EventHeader: *header, Entry: entry}, nil
		}
		return EntryCompleted{EventHeader: *header, Entry: entry}, nil
	case eventCallbackResolved:
		return decodeEvent[CallbackResolved](data)
	case eventNotice:
		return decodeEvent[Notice](data)
	case eventTextDelta:
		return decodeEvent[TextDelta](data)
	case eventToolCallArgumentsDelta:
		return decodeEvent[ToolCallArgumentsDelta](data)
	case eventTurnUpdated:
		return decodeEvent[TurnUpdated](data)
	case eventSessionUpdated:
		return decodeEvent[SessionUpdated](data)
	}
	delete(fields, "type")
	return UnknownEvent{EventHeader: *header, Type: tag, Raw: fields}, nil
}

func decodeEvent[T Event](data []byte) (Event, error) {
	value, err := decodeAs[T](data)
	if err != nil {
		return nil, err
	}
	return *value, nil
}
