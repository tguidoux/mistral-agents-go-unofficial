package harness

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
)

// The wire types below keep the JSON shapes of the session protocol (Python app_server.session and the SDK's
// records), so the agents package decodes them with DecodeEntry, DecodeEvent, DecodeOpenCallback and
// DecodeTurnState.

// ProtocolError is an error as the session protocol reports it.
type ProtocolError struct {
	Code      string          `json:"code,omitempty"`
	Message   string          `json:"message"`
	Retryable bool            `json:"retryable"`
	Details   json.RawMessage `json:"details,omitempty"`
}

// The error codes the harness reports.
const (
	CodeToolRaised         = "tool_raised"
	CodeToolFailed         = "tool_failed"
	CodeToolSkipped        = "tool_skipped"
	CodePermissionDenied   = "permission_denied"
	CodeToolDenied         = "tool_denied"
	CodeApprovalFailed     = "approval_failed"
	CodeInvalidToolCall    = "invalid_tool_call"
	CodeToolCallCancelled  = "tool_call_cancelled"
	CodeCompletionFailed   = "completion_failed"
	CodeOutputTypeMismatch = "output_type_mismatch"
	CodeHookFailed         = "hook_failed"
	CodeSubagentNotFound   = "subagent_not_found"
	CodeSubagentNotRunning = "subagent_not_running"
	CodeInternal           = "internal_error"
)

// The entry types and roles.
const (
	EntryMessage    = "message"
	EntryToolCall   = "tool_call"
	EntryToolResult = "tool_result"
	EntryCheckpoint = "checkpoint"
	RoleContext     = "context"
)

// Entry is one history entry: a message, a tool call or a tool result.
type Entry struct {
	ID     string  `json:"id"`
	TurnID *string `json:"turn_id"`
	Type   string  `json:"type"`
	// Message fields.
	Role    string  `json:"role,omitempty"`
	Content Content `json:"content,omitempty"`
	Kind    string  `json:"kind,omitempty"`
	Source  *string `json:"source,omitempty"`
	// Tool call and result fields.
	ToolCallID        string                     `json:"tool_call_id,omitempty"`
	Name              *string                    `json:"name,omitempty"`
	Arguments         json.RawMessage            `json:"arguments,omitempty"`
	StructuredContent json.RawMessage            `json:"structured_content,omitempty"`
	IsError           bool                       `json:"is_error,omitempty"`
	Meta              map[string]json.RawMessage `json:"meta,omitempty"`
	Error             *ProtocolError             `json:"error,omitempty"`
	// ProviderCallID is the id the model gave a tool call: the requests carry it, the history the harness's id.
	ProviderCallID string `json:"provider_call_id,omitempty"`
	// Discarded marks a reply the model no longer reads: one a hook asked again, or one the output token limit
	// cut. The history keeps it.
	Discarded bool `json:"discarded,omitempty"`
}

// MarshalJSON writes the entry in the shape of its type.
func (e Entry) MarshalJSON() ([]byte, error) {
	out := map[string]any{"id": e.ID, "turn_id": e.TurnID, "type": e.Type}
	content := e.Content
	if content == nil {
		content = Content{}
	}
	switch e.Type {
	case EntryMessage:
		out["role"] = e.Role
		out["content"] = content
		if e.Role == RoleContext {
			out["kind"] = e.Kind
			out["source"] = e.Source
		}
	case EntryToolCall:
		out["tool_call_id"] = e.ToolCallID
		out["name"] = stringValue(e.Name)
		out["arguments"] = rawOrNull(e.Arguments)
		if e.Kind != "" {
			out["kind"] = e.Kind
		}
	case EntryCheckpoint:
		out["checkpoint_kind"] = "compaction"
	case EntryToolResult:
		out["tool_call_id"] = e.ToolCallID
		out["name"] = e.Name
		out["content"] = content
		out["is_error"] = e.IsError
		if len(e.StructuredContent) > 0 {
			out["structured_content"] = e.StructuredContent
		}
		if len(e.Meta) > 0 {
			out["meta"] = e.Meta
		}
		if e.Error != nil {
			out["error"] = e.Error
		}
		if e.Kind != "" {
			out["kind"] = e.Kind
		}
	}
	if e.Discarded {
		out["discarded"] = true
	}
	if e.ProviderCallID != "" {
		out["provider_call_id"] = e.ProviderCallID
	}
	return json.Marshal(out)
}

// UnmarshalJSON reads an entry back.
func (e *Entry) UnmarshalJSON(data []byte) error {
	type plain Entry
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*e = Entry(decoded)
	return nil
}

func (e Entry) clone() Entry {
	e.Content = e.Content.Clone()
	e.Arguments = slices.Clone(e.Arguments)
	e.StructuredContent = slices.Clone(e.StructuredContent)
	e.Meta = maps.Clone(e.Meta)
	return e
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func rawOrNull(value json.RawMessage) json.RawMessage {
	if len(value) == 0 {
		return json.RawMessage("null")
	}
	return value
}

// The event types.
const (
	EventTurnStarted            = "turn_started"
	EventTurnEnded              = "turn_ended"
	EventCallbackOpened         = "callback_opened"
	EventCallbackResolved       = "callback_resolved"
	EventNotice                 = "notice"
	EventEntryAdded             = "entry_added"
	EventEntryCompleted         = "entry_completed"
	EventTextDelta              = "text_delta"
	EventToolCallArgumentsDelta = "tool_call_arguments_delta"
	EventTurnUpdated            = "turn_updated"
	EventSessionUpdated         = "session_updated"
)

// Event is one event of a session: its position, its type and its fields.
type Event struct {
	Seq       int64
	ID        string
	SessionID string
	TurnID    *string
	Type      string
	Fields    map[string]any
	// droppedBefore is set on a tool call's arguments delta once its entry completes (Python drops the transient
	// events of a completed entry from the log it keeps): only a read from this position on, which followed the
	// turn from its start, still gets it.
	droppedBefore int64
}

// MarshalJSON writes the event with its header and fields.
func (e Event) MarshalJSON() ([]byte, error) {
	out := make(map[string]any, len(e.Fields)+4)
	maps.Copy(out, e.Fields)
	out["id"] = e.ID
	out["session_id"] = e.SessionID
	out["turn_id"] = e.TurnID
	out["type"] = e.Type
	return json.Marshal(out)
}

// UnmarshalJSON reads an event a journal saved.
func (e *Event) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	*e = Event{Fields: map[string]any{}}
	for key, value := range fields {
		var err error
		switch key {
		case "id":
			err = json.Unmarshal(value, &e.ID)
		case "session_id":
			err = json.Unmarshal(value, &e.SessionID)
		case "turn_id":
			err = json.Unmarshal(value, &e.TurnID)
		case "type":
			err = json.Unmarshal(value, &e.Type)
		default:
			e.Fields[key] = value
		}
		if err != nil {
			return err
		}
	}
	e.Seq = EventSeq(e.ID)
	return nil
}

// EventID is the ID of the seq-th event of a session (Python local:<session id>:<number>).
func EventID(sessionID string, seq int64) string {
	return "local:" + sessionID + ":" + strconv.FormatInt(seq, 10)
}

// EventSeq is the number of a local event ID, or -1.
func EventSeq(id string) int64 {
	for i := len(id) - 1; i >= 0; i-- {
		if id[i] == ':' {
			n, err := strconv.ParseInt(id[i+1:], 10, 64)
			if err != nil {
				return -1
			}
			return n
		}
	}
	return -1
}

// The callback kinds.
const (
	CallbackApproval   = "approval"
	CallbackSignIn     = "sign_in"
	CallbackClientTool = "client_tool"
)

// ApprovalTool is the tool an approval asks about.
type ApprovalTool struct {
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Kind         string          `json:"kind"`
	Description  *string         `json:"description,omitempty"`
	InputSchema  json.RawMessage `json:"input_schema,omitempty"`
	OutputSchema json.RawMessage `json:"output_schema,omitempty"`
	Annotations  json.RawMessage `json:"annotations,omitempty"`
}

// ApprovalRequest is what an approval asks.
type ApprovalRequest struct {
	Tool  ApprovalTool    `json:"tool"`
	Hook  *string         `json:"hook,omitempty"`
	Title string          `json:"title"`
	Input json.RawMessage `json:"input,omitempty"`
}

// SignInRequest is one source a sign-in asks to connect.
type SignInRequest struct {
	Source string `json:"source"`
	ID     string `json:"id"`
	Name   string `json:"name"`
	Mode   string `json:"mode,omitempty"`
}

// ClientToolCall is a client tool call a callback waits on.
type ClientToolCall struct {
	Name      string                     `json:"name"`
	Arguments map[string]json.RawMessage `json:"arguments"`
}

// Callback is an open callback: an approval, a sign-in or a client tool call.
type Callback struct {
	ID        string           `json:"id"`
	SessionID string           `json:"session_id"`
	TurnID    string           `json:"turn_id"`
	Kind      string           `json:"kind"`
	Title     *string          `json:"title"`
	Request   *ApprovalRequest `json:"request,omitempty"`
	Requests  []SignInRequest  `json:"requests,omitempty"`
	Call      *ClientToolCall  `json:"call,omitempty"`
	// Seq is the position of the callback's CallbackOpened event.
	Seq int64 `json:"-"`
}

// CallbackAnswer answers a callback: Decision "allow" or "deny" (approval, with Scope and Reason), Connected and
// Denied (sign-in), or Result (client tool).
type CallbackAnswer struct {
	Decision  string
	Scope     string
	Reason    *string
	Connected []string
	Denied    []string
	Result    *ToolOutcome
}

// The answer outcomes.
const (
	AnswerAnswered       = "answered"
	AnswerAlreadySettled = "already_settled"
	AnswerNotFound       = "not_found"
)

// TurnStatus is "running" or "terminated".
const (
	TurnRunning    = "running"
	TurnBlocked    = "blocked"
	TurnTerminated = "terminated"
)

// The session statuses.
const (
	SessionRunning    = "running"
	SessionWaiting    = "waiting"
	SessionTerminated = "terminated"
)

// Termination is how a turn or a session ended (Python CompletedTermination, CancelledTermination,
// FailedTermination).
type Termination struct {
	Outcome    string         `json:"outcome"`
	StopReason *string        `json:"stop_reason,omitempty"`
	Cause      *string        `json:"cause,omitempty"`
	Error      *ProtocolError `json:"error,omitempty"`
	// Output is the content of a completed or cancelled turn's answer, or a hook's reason.
	Output Content `json:"output,omitempty"`
	// InvalidOutput is the error of an answer that does not validate against the output type.
	InvalidOutput *string `json:"invalid_output,omitempty"`
}

// The termination outcomes.
const (
	OutcomeCompleted = "completed"
	OutcomeCancelled = "cancelled"
	OutcomeFailed    = "failed"
)

// The stop reasons.
const (
	StopIterationLimit      = "iteration_limit"
	StopSkipped             = "skipped"
	StopRejected            = "rejected"
	StopOutputLimit         = "output_limit"
	StopRepeatedToolFailure = "repeated_tool_failure"
)

// The interrupt causes.
const (
	CauseInterrupted = "interrupted"
	CauseCancelled   = "cancelled"
)

// SessionInfo describes a session.
type SessionInfo struct {
	ID          string       `json:"id"`
	ParentID    *string      `json:"parent_id"`
	RootID      string       `json:"root_id"`
	Title       *string      `json:"title"`
	Status      string       `json:"status"`
	CreatedAt   string       `json:"created_at"`
	UpdatedAt   string       `json:"updated_at"`
	ArchivedAt  *string      `json:"archived_at"`
	Termination *Termination `json:"termination"`
	// AgentPath, Name and ConfigName describe a subagent's session: its path in the tree, its name and the
	// subagent configuration it runs (empty for a root or a generic child).
	AgentPath  string `json:"agent_path,omitempty"`
	Name       string `json:"name,omitempty"`
	ConfigName string `json:"config_name,omitempty"`
}

// wireCallID is the id of the entry's tool call in the model's requests.
func (e Entry) wireCallID() string {
	if e.ProviderCallID != "" {
		return e.ProviderCallID
	}
	return e.ToolCallID
}
