package sessionworkflow

import "encoding/json"

// This file mirrors Python mistralai.vibe_agents.session_workflow.events: the durable session events a runtime
// emits as Workflow tasks, and the task types they are emitted under.

// The task types the session events are emitted under (Python *_TASK_TYPE).
const (
	SessionEventTaskType               = "vibe_agents.session_event"
	SessionV1EventTaskType             = "vibe_agents.session_event.v1"
	SessionV1TurnEventTaskType         = "vibe_agents.session_event.v1.turn"
	SessionV1StatusEventTaskType       = "vibe_agents.session_event.v1.session.status"
	SessionV1CallbackEventTaskType     = "vibe_agents.session_event.v1.callback"
	SessionV1CommandAckTaskType        = "vibe_agents.session_event.v1.command_ack"
	SessionV1PromptSuggestionTaskType  = "vibe_agents.session_event.v1.prompt_suggestion"
	SessionV1ArtifactTaskType          = "vibe_agents.session_event.v1.artifact"
	SessionV1ToolCallArgumentsTaskType = "vibe_agents.session_event.v1.tool_call_arguments"
	SessionSubscriptionUpdateTaskType  = "vibe_agents.session_subscription_update"
)

// The types of a WorkflowSessionEvent (Python WorkflowSessionEventType).
const (
	EventHistoryEntry         = "history_entry"
	EventSessionStatusChanged = "session_status_changed"
	EventSubtaskStarted       = "subtask_started"
	EventSubtaskResult        = "subtask_result"
)

// The statuses of a WorkflowSessionStatusChangedEvent (Python WorkflowSessionStatus).
const (
	SessionStatusRunning = "running"
	SessionStatusWaiting = "waiting"
)

// WorkflowSessionHistoryEntryEvent wraps one history entry (Python WorkflowSessionHistoryEntryEvent).
type WorkflowSessionHistoryEntryEvent struct {
	Type  string       `json:"type"`
	Entry HistoryEntry `json:"entry"`
}

// MarshalJSON writes the entry through MarshalHistoryEntry.
func (e WorkflowSessionHistoryEntryEvent) MarshalJSON() ([]byte, error) {
	entry, err := MarshalHistoryEntry(e.Entry)
	if err != nil {
		return nil, err
	}
	return json.Marshal(struct {
		Type  string          `json:"type"`
		Entry json.RawMessage `json:"entry"`
	}{e.Type, entry})
}

// UnmarshalJSON reads the entry through DecodeHistoryEntry.
func (e *WorkflowSessionHistoryEntryEvent) UnmarshalJSON(data []byte) error {
	var raw struct {
		Type  string          `json:"type"`
		Entry json.RawMessage `json:"entry"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	entry, err := DecodeHistoryEntry(raw.Entry)
	if err != nil {
		return err
	}
	e.Type, e.Entry = raw.Type, entry
	return nil
}

// WorkflowSessionStatusChangedEvent says the Session runs or waits (Python WorkflowSessionStatusChangedEvent).
type WorkflowSessionStatusChangedEvent struct {
	Type   string  `json:"type"`
	Status string  `json:"status"`
	Reason *string `json:"reason,omitempty"`
}

// WorkflowSessionSubtaskStartedEvent says a subtask started (Python WorkflowSessionSubtaskStartedEvent).
type WorkflowSessionSubtaskStartedEvent struct {
	Type      string                 `json:"type"`
	EntryPath string                 `json:"entryPath"`
	Shell     TaskResultHistoryEntry `json:"shell"`
}

// WorkflowSessionSubtaskResultEvent says a subtask ended (Python WorkflowSessionSubtaskResultEvent).
type WorkflowSessionSubtaskResultEvent struct {
	Type             string            `json:"type"`
	EntryPath        string            `json:"entryPath"`
	Output           TaskOutputPayload `json:"output"`
	GenerationStatus string            `json:"generationStatus,omitempty"`
}

// WorkflowSessionV1CommandAckTaskState is the acknowledgement of a command (Python
// WorkflowSessionV1CommandAckTaskState).
type WorkflowSessionV1CommandAckTaskState struct {
	SessionID       string  `json:"session_id"`
	CommandID       string  `json:"command_id"`
	CommandType     string  `json:"command_type"`
	Source          *string `json:"source,omitempty"`
	RejectionReason *string `json:"rejection_reason,omitempty"`
}

// Validate refuses an acknowledgement whose rejection does not fit its command type, as Python does.
func (a WorkflowSessionV1CommandAckTaskState) Validate() error {
	rejected := a.RejectionReason != nil
	if (a.CommandType == "message") != rejected {
		return errValue("Only rejected messages use a skill-loading command acknowledgement")
	}
	return nil
}
