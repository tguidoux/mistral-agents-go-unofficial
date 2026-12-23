package sessionworkflow

import (
	"encoding/json"
	"fmt"
)

// This file mirrors Python mistralai.vibe_agents.session_workflow.task_protocol: the history entries a Session
// Workflow emits through WorkflowSessionEvent. Entries are kept as loosely typed JSON (Python extra="allow") so a
// newer worker's rows still replay.

// The reserved history entry types (Python RESERVED_HISTORY_ENTRY_TYPES).
const (
	MessageHistoryEntryType    = "message"
	StateHistoryEntryType      = "state"
	TaskCallHistoryEntryType   = "task_call"
	TaskResultHistoryEntryType = "task_result"
)

// ReservedHistoryEntryTypes are the types an OpenHistoryEntry may not take.
var ReservedHistoryEntryTypes = map[string]bool{
	MessageHistoryEntryType: true, StateHistoryEntryType: true, TaskCallHistoryEntryType: true,
	TaskResultHistoryEntryType: true,
}

// GenerationStatus of a history entry (Python GenerationStatus).
const (
	GenerationGenerating = "generating"
	GenerationComplete   = "complete"
)

// HistoryEntry is one history entry: *MessageHistoryEntry, *StateHistoryEntry, *TaskCallHistoryEntry,
// *TaskResultHistoryEntry or *OpenHistoryEntry (Python HistoryEntry). Every entry keeps the fields it does not
// know in Extra, so a newer worker's rows replay.
type HistoryEntry interface {
	historyEntryType() string
}

type entryBase struct {
	ID               string         `json:"id,omitempty"`
	GenerationStatus string         `json:"generationStatus,omitempty"`
	Annotations      map[string]any `json:"annotations,omitempty"`
}

// MessageHistoryEntry is a message (Python MessageHistoryEntry).
type MessageHistoryEntry struct {
	entryBase
	Payload MessageHistoryEntryPayload `json:"payload"`
}

// MessageHistoryEntryPayload is the payload of a message (Python MessageHistoryEntryPayload).
type MessageHistoryEntryPayload struct {
	Role    string                `json:"role"`
	Content []MessageContentBlock `json:"content"`
	Channel *string               `json:"channel,omitempty"`
	Meta    map[string]any        `json:"meta,omitempty"`
}

// UnmarshalJSON reads the payload's content blocks through DecodeMessageContentBlock, since a block is a
// sealed interface the default decoder cannot read.
func (p *MessageHistoryEntryPayload) UnmarshalJSON(data []byte) error {
	type plain MessageHistoryEntryPayload
	var raw struct {
		plain
		Content []json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*p = MessageHistoryEntryPayload(raw.plain)
	for _, block := range raw.Content {
		decoded, err := DecodeMessageContentBlock(block)
		if err != nil {
			return err
		}
		p.Content = append(p.Content, decoded)
	}
	return nil
}

// MessageContentBlock is one content block of a message: *MessageTextContentBlock, *MessageImageContentBlock,
// *MessageResourceLinkContentBlock, or a raw object (Python MessageContentBlock).
type MessageContentBlock interface{ contentBlock() }

// MessageTextContentBlock is text (Python MessageTextContentBlock).
type MessageTextContentBlock struct {
	Type        string         `json:"type"`
	Text        string         `json:"text"`
	Annotations map[string]any `json:"annotations,omitempty"`
}

// MessageImageContentBlock is an image (Python MessageImageContentBlock).
type MessageImageContentBlock struct {
	Type        string         `json:"type"`
	ImageURL    string         `json:"imageUrl"`
	Annotations map[string]any `json:"annotations,omitempty"`
}

// MessageResourceLinkContentBlock is a resource link (Python MessageResourceLinkContentBlock).
type MessageResourceLinkContentBlock struct {
	Type        string         `json:"type"`
	URI         string         `json:"uri"`
	Name        *string        `json:"name,omitempty"`
	MimeType    *string        `json:"mimeType,omitempty"`
	Annotations map[string]any `json:"annotations,omitempty"`
}

// RawContentBlock is a content block this build cannot read (Python's JsonObject arm of MessageContentBlock).
type RawContentBlock map[string]any

func (*MessageTextContentBlock) contentBlock()         {}
func (*MessageImageContentBlock) contentBlock()        {}
func (*MessageResourceLinkContentBlock) contentBlock() {}
func (RawContentBlock) contentBlock()                  {}

// DecodeMessageContentBlock reads a content block by its "type".
func DecodeMessageContentBlock(data []byte) (MessageContentBlock, error) {
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return nil, err
	}
	switch head.Type {
	case "text":
		var b MessageTextContentBlock
		return &b, json.Unmarshal(data, &b)
	case "image":
		var b MessageImageContentBlock
		return &b, json.Unmarshal(data, &b)
	case "resource_link":
		var b MessageResourceLinkContentBlock
		return &b, json.Unmarshal(data, &b)
	}
	var raw RawContentBlock
	return raw, json.Unmarshal(data, &raw)
}

// StateHistoryEntry is a state row (Python StateHistoryEntry).
type StateHistoryEntry struct {
	entryBase
	Payload StateHistoryEntryPayload `json:"payload"`
}

// StateHistoryEntryPayload is the payload of a state row: a known kind, or any other type (Python
// AnyStateHistoryEntryPayload).
type StateHistoryEntryPayload struct {
	Type    string `json:"type"`
	Content any    `json:"content"`
}

// TaskCallHistoryEntry is a tool call (Python TaskCallHistoryEntry).
type TaskCallHistoryEntry struct {
	entryBase
	Payload TaskCallHistoryEntryPayload `json:"payload"`
}

// TaskCallHistoryEntryPayload is the payload of a tool call (Python AnyTaskCallHistoryEntryPayload): a model
// call ("child_task"), a callback call ("callback") or a callback handler call ("callback_handler").
type TaskCallHistoryEntryPayload struct {
	Type         string   `json:"type"`
	ID           string   `json:"id"`
	Name         string   `json:"name"`
	Input        any      `json:"input"`
	ToolCallID   *string  `json:"tool_call_id,omitempty"`
	ToolID       *string  `json:"tool_id,omitempty"`
	CallbackID   string   `json:"callback_id,omitempty"`
	ChildTaskID  string   `json:"child_task_id,omitempty"`
	CallbackPath []string `json:"callback_path,omitempty"`
}

// TaskResultHistoryEntry is a tool result (Python TaskResultHistoryEntry).
type TaskResultHistoryEntry struct {
	entryBase
	Payload TaskResultHistoryEntryPayload `json:"payload"`
}

// TaskResultHistoryEntryPayload is the payload of a tool result (Python TaskResultHistoryEntryPayload).
type TaskResultHistoryEntryPayload struct {
	ID    string            `json:"id"`
	Name  string            `json:"name"`
	State *TaskStatePayload `json:"state"`
}

// TaskOutputPayload is the output of a task (Python TaskOutputPayload).
type TaskOutputPayload struct {
	Status string  `json:"status"`
	Value  any     `json:"value"`
	Error  *string `json:"error,omitempty"`
}

// TaskStatePayload is the state of a task (Python TaskStatePayload).
type TaskStatePayload struct {
	ID      string             `json:"id"`
	Input   any                `json:"input"`
	Output  *TaskOutputPayload `json:"output"`
	History []HistoryEntry     `json:"history,omitempty"`
}

// OpenHistoryEntry is an entry of a type this build does not know (Python OpenHistoryEntry).
type OpenHistoryEntry struct {
	entryBase
	Type    string `json:"type,omitempty"`
	Payload any    `json:"payload"`
}

func (*MessageHistoryEntry) historyEntryType() string    { return MessageHistoryEntryType }
func (*StateHistoryEntry) historyEntryType() string      { return StateHistoryEntryType }
func (*TaskCallHistoryEntry) historyEntryType() string   { return TaskCallHistoryEntryType }
func (*TaskResultHistoryEntry) historyEntryType() string { return TaskResultHistoryEntryType }
func (*OpenHistoryEntry) historyEntryType() string       { return "" }

// DecodeHistoryEntry reads a history entry by its "type" (Python HistoryEntryAdapter).
func DecodeHistoryEntry(data []byte) (HistoryEntry, error) {
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return nil, err
	}
	switch head.Type {
	case MessageHistoryEntryType:
		var e MessageHistoryEntry
		return &e, json.Unmarshal(data, &e)
	case StateHistoryEntryType:
		var e StateHistoryEntry
		return &e, json.Unmarshal(data, &e)
	case TaskCallHistoryEntryType:
		var e TaskCallHistoryEntry
		return &e, json.Unmarshal(data, &e)
	case TaskResultHistoryEntryType:
		var e TaskResultHistoryEntry
		return &e, json.Unmarshal(data, &e)
	default:
		var e OpenHistoryEntry
		return &e, json.Unmarshal(data, &e)
	}
}

// MarshalHistoryEntry writes an entry with its "type".
func MarshalHistoryEntry(entry HistoryEntry) ([]byte, error) {
	var typed any
	switch e := entry.(type) {
	case *MessageHistoryEntry:
		typed = struct {
			Type string `json:"type"`
			*MessageHistoryEntry
		}{MessageHistoryEntryType, e}
	case *StateHistoryEntry:
		typed = struct {
			Type string `json:"type"`
			*StateHistoryEntry
		}{StateHistoryEntryType, e}
	case *TaskCallHistoryEntry:
		typed = struct {
			Type string `json:"type"`
			*TaskCallHistoryEntry
		}{TaskCallHistoryEntryType, e}
	case *TaskResultHistoryEntry:
		typed = struct {
			Type string `json:"type"`
			*TaskResultHistoryEntry
		}{TaskResultHistoryEntryType, e}
	case *OpenHistoryEntry:
		typed = e
	default:
		return nil, fmt.Errorf("unknown history entry %T", entry)
	}
	return json.Marshal(typed)
}

// The known state payload types (Python KnownStateHistoryEntryPayload).
const (
	StateWorkflowStatus       = "workflow_status"
	StateProgress             = "progress"
	StateQuotaStatus          = "quota_status"
	StateCallbackResolved     = "callback_resolved"
	StateAlert                = "alert"
	StateOAuth                = "oauth"
	StateSessionURL           = "session_url"
	StateSubscriptionUpdate   = "subscription_update"
	StateSessionInitialized   = "x-vibe-agent-session-initialized"
	StateToolsetStateSnapshot = "toolset_state_snapshot"
	StateCallbackRequested    = "callback_requested"
)

// WorkflowStatusStateContent is the content of a workflow_status row (Python WorkflowStatusStateContent).
type WorkflowStatusStateContent struct {
	Status      string                 `json:"status"`
	Termination *FailedTurnTermination `json:"termination,omitempty"`
}

// FailedTurnTermination says the Turn that just ended failed (Python FailedTurnTermination).
type FailedTurnTermination struct {
	Outcome string           `json:"outcome"`
	Error   TurnFailureError `json:"error"`
}

// TurnFailureError is why a Turn failed (Python TurnFailureError).
type TurnFailureError struct {
	Code      string `json:"code"`
	Message   string `json:"message"`
	Retryable bool   `json:"retryable"`
}

// ProgressStateContent is the content of a progress row (Python ProgressStateContent).
type ProgressStateContent struct {
	Status  string  `json:"status"`
	Title   string  `json:"title"`
	Content string  `json:"content"`
	Code    *string `json:"code,omitempty"`
}

// AlertStateContent is the content of an alert row (Python AlertStateContent).
type AlertStateContent struct {
	Variant string `json:"variant"`
	Title   string `json:"title"`
	BodyMD  string `json:"bodyMd"`
	Level   string `json:"level"`
	Details any    `json:"details,omitempty"`
}

// SessionInitializedStateContent is the content of the session-initialized row (Python
// SessionInitializedStateContent).
type SessionInitializedStateContent struct {
	ApplicationID   string  `json:"applicationId"`
	ApplicationName string  `json:"applicationName"`
	AgentID         string  `json:"agentId"`
	AgentName       string  `json:"agentName"`
	Source          *string `json:"source,omitempty"`
}

// CallbackResolvedStateContent is the content of a callback_resolved row (Python CallbackResolvedStateContent).
type CallbackResolvedStateContent struct {
	CallbackID string  `json:"callbackId"`
	Output     any     `json:"output"`
	Error      *string `json:"error,omitempty"`
}

// SubscriptionUpdateStateContent is the content of a subscription_update row (Python
// SubscriptionUpdateStateContent).
type SubscriptionUpdateStateContent struct {
	Action        string                     `json:"action"`
	Subscriptions []SubscriptionStateContent `json:"subscriptions"`
}

// SubscriptionStateContent is one subscription (Python SubscriptionStateContent).
type SubscriptionStateContent struct {
	Provider   string `json:"provider"`
	RoutingKey string `json:"routingKey"`
}

// WorkflowWaitingForInputPayload is the waiting_for_input status event (Python WorkflowWaitingForInputPayload).
type WorkflowWaitingForInputPayload struct {
	Status      string  `json:"status"`
	CallbackID  string  `json:"callbackId"`
	Label       *string `json:"label,omitempty"`
	InputSchema any     `json:"inputSchema"`
}

// WorkflowCompletedPayload is the completed status event (Python WorkflowCompletedPayload).
type WorkflowCompletedPayload struct {
	Status string `json:"status"`
	Result any    `json:"result"`
}

// WorkflowFailedPayload is the failed status event (Python WorkflowFailedPayload).
type WorkflowFailedPayload struct {
	Status string  `json:"status"`
	Error  *string `json:"error,omitempty"`
}

// NewMessageHistoryEntry builds a message entry with its id, generation status and annotations.
func NewMessageHistoryEntry(id string, annotations map[string]any, payload MessageHistoryEntryPayload) *MessageHistoryEntry {
	return &MessageHistoryEntry{entryBase: entryBase{ID: id, GenerationStatus: GenerationComplete, Annotations: annotations},
		Payload: payload}
}

// NewStateHistoryEntry builds a state entry with its id, generation status and annotations.
func NewStateHistoryEntry(id string, annotations map[string]any, payload StateHistoryEntryPayload) *StateHistoryEntry {
	return &StateHistoryEntry{entryBase: entryBase{ID: id, GenerationStatus: GenerationComplete, Annotations: annotations},
		Payload: payload}
}

// NewTaskCallHistoryEntry builds a tool call entry.
func NewTaskCallHistoryEntry(annotations map[string]any, payload TaskCallHistoryEntryPayload) *TaskCallHistoryEntry {
	return &TaskCallHistoryEntry{entryBase: entryBase{GenerationStatus: GenerationComplete, Annotations: annotations},
		Payload: payload}
}

// NewTaskResultHistoryEntry builds a tool result entry.
func NewTaskResultHistoryEntry(annotations map[string]any, payload TaskResultHistoryEntryPayload) *TaskResultHistoryEntry {
	return &TaskResultHistoryEntry{entryBase: entryBase{GenerationStatus: GenerationComplete, Annotations: annotations},
		Payload: payload}
}

// EntryAnnotations returns an entry's annotations, or nil.
func EntryAnnotations(entry HistoryEntry) map[string]any {
	switch e := entry.(type) {
	case *MessageHistoryEntry:
		return e.Annotations
	case *StateHistoryEntry:
		return e.Annotations
	case *TaskCallHistoryEntry:
		return e.Annotations
	case *TaskResultHistoryEntry:
		return e.Annotations
	case *OpenHistoryEntry:
		return e.Annotations
	}
	return nil
}

// EntryID returns an entry's id, or "".
func EntryID(entry HistoryEntry) string {
	switch e := entry.(type) {
	case *MessageHistoryEntry:
		return e.ID
	case *StateHistoryEntry:
		return e.ID
	case *TaskCallHistoryEntry:
		return e.ID
	case *TaskResultHistoryEntry:
		return e.ID
	case *OpenHistoryEntry:
		return e.ID
	}
	return ""
}
