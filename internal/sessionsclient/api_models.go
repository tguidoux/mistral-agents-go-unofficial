// Package sessionsclient is the typed HTTP client for the vibe_agents sessions API (Python
// mistralai.vibe_agents.sessions_client): the wire models of api_models and api_models_v1, the client, and the
// client-side reconstruction of a Session v1 stream (rendered_session_v1).
package sessionsclient

import (
	"encoding/json"
	"time"
)

// SessionProtocol is a session's event format, chosen once at creation (Python SessionProtocol).
type SessionProtocol string

// The session protocols.
const (
	// ProtocolLegacyTaskProtocol is the protocol of a session an older platform created.
	ProtocolLegacyTaskProtocol SessionProtocol = "legacy_task_protocol"
	// ProtocolSessionV1 is the protocol this SDK reads.
	ProtocolSessionV1 SessionProtocol = "session_v1"
)

// AgentSessionStatus is a session's product status, as the server reports it. An unknown value reads as
// StatusUnknown and keeps its text in AgentSessionResponse.StatusText.
type AgentSessionStatus string

// The session statuses.
const (
	StatusStarting   AgentSessionStatus = "starting"
	StatusRunning    AgentSessionStatus = "running"
	StatusWaiting    AgentSessionStatus = "waiting"
	StatusCompleted  AgentSessionStatus = "completed"
	StatusFailed     AgentSessionStatus = "failed"
	StatusTerminated AgentSessionStatus = "terminated"
	StatusUnknown    AgentSessionStatus = "unknown"
)

// SessionToolset is a toolset as a session response reports it.
type SessionToolset struct {
	Type string  `json:"type"`
	ID   *string `json:"id,omitempty"`
	Name *string `json:"name,omitempty"`
}

// SessionAgentConfiguration is the agent configuration a session response reports.
type SessionAgentConfiguration struct {
	Toolsets               []SessionToolset `json:"toolsets"`
	AdditionalInstructions string           `json:"additional_instructions"`
	Model                  *string          `json:"model,omitempty"`
	ReasoningEffort        *string          `json:"reasoning_effort,omitempty"`
}

// Termination is how a session ended, as the control plane reports it: {"outcome": "completed" | "cancelled" |
// "failed", ...}, or an outcome this SDK does not know.
type Termination map[string]json.RawMessage

// Outcome is the termination's "outcome".
func (t Termination) Outcome() string {
	var outcome string
	_ = json.Unmarshal(t["outcome"], &outcome)
	return outcome
}

// AgentSessionResponse is a session row of the control plane (Python AgentSessionResponse).
type AgentSessionResponse struct {
	AgentSessionID     string                    `json:"agent_session_id"`
	ParentSessionID    *string                   `json:"parent_session_id"`
	RootSessionID      *string                   `json:"root_session_id"`
	AgentPath          *string                   `json:"agent_path"`
	ConfigName         *string                   `json:"config_name"`
	ApplicationID      string                    `json:"application_id"`
	ApplicationName    string                    `json:"application_name"`
	AgentID            string                    `json:"agent_id"`
	PatchedAgentID     *string                   `json:"patched_agent_id"`
	AgentName          string                    `json:"agent_name"`
	AgentConfiguration SessionAgentConfiguration `json:"agent_configuration"`
	Status             AgentSessionStatus        `json:"status"`
	Error              *string                   `json:"error"`
	GeneratedTitle     *string                   `json:"generated_title"`
	Title              *string                   `json:"title"`
	ArchivedAt         *time.Time                `json:"archived_at"`
	Principal          json.RawMessage           `json:"principal"`
	WorkflowName       string                    `json:"workflow_name"`
	DeploymentName     string                    `json:"deployment_name"`
	AppContext         map[string]any            `json:"app_context"`
	TerminalOutput     map[string]any            `json:"terminal_output"`
	Termination        Termination               `json:"termination"`
	SessionProtocol    SessionProtocol           `json:"session_protocol"`
	ContentEncrypted   bool                      `json:"content_encrypted"`
	LastEventInsertSeq int64                     `json:"last_event_insert_seq"`
	CreatedAt          time.Time                 `json:"created_at"`
	UpdatedAt          time.Time                 `json:"updated_at"`

	// statusText is the status as the server sent it, for one this SDK does not know.
	statusText string
	// titleSet says whether the row carried "title".
	titleSet bool
}

// UnmarshalJSON reads the row, keeping the status text of an unknown status and whether "title" was set.
func (r *AgentSessionResponse) UnmarshalJSON(data []byte) error {
	type plain AgentSessionResponse
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*r = AgentSessionResponse(decoded)
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	_, r.titleSet = fields["title"]
	var status string
	if json.Unmarshal(fields["status"], &status) == nil && r.Status == StatusUnknown {
		r.statusText = status
	}
	if r.SessionProtocol == "" {
		// A control plane older than the field answers without it, and every session it knows about
		// predates Session v1.
		r.SessionProtocol = ProtocolLegacyTaskProtocol
	}
	if r.Termination == nil {
		r.Termination = terminationFromStatus(*r)
	}
	return nil
}

// StatusText is the status as the server sent it: for an unknown one, the status this SDK does not know.
func (r AgentSessionResponse) StatusText() string {
	if r.Status == StatusUnknown && r.statusText != "" {
		return r.statusText
	}
	return string(r.Status)
}

// HasEnded reports whether the row carries a termination, whatever its status.
func (r AgentSessionResponse) HasEnded() bool { return r.Termination != nil }

// terminationFromStatus reads the outcome of a row from an older control plane, which sends only the status.
func terminationFromStatus(row AgentSessionResponse) Termination {
	switch row.Status {
	case StatusCompleted:
		return Termination{"outcome": json.RawMessage(`"completed"`)}
	case StatusFailed:
		message := "Session failed"
		if row.Error != nil && *row.Error != "" {
			message = *row.Error
		}
		error_, _ := json.Marshal(map[string]any{"code": "session_failed", "message": message, "retryable": false})
		return Termination{"outcome": json.RawMessage(`"failed"`), "error": error_}
	case StatusTerminated:
		termination := Termination{"outcome": json.RawMessage(`"cancelled"`)}
		if row.Error != nil {
			reason, _ := json.Marshal(row.Error)
			termination["reason"] = reason
		}
		if cause, ok := row.TerminalOutput["cause"].(string); ok {
			encoded, _ := json.Marshal(cause)
			termination["cause"] = encoded
		}
		return termination
	}
	return nil
}

// RootsScope, DirectChildrenScope and TreeScope are the scopes of a listing, sent as query parameters.
type Scope struct {
	// Scope is "roots", "direct_children" or "tree".
	Scope string
	// ParentSessionID is the parent of a "direct_children" scope.
	ParentSessionID string
	// RootSessionID is the root of a "tree" scope.
	RootSessionID string
}

// RootsScope lists the root sessions.
func RootsScope() Scope { return Scope{Scope: "roots"} }

// DirectChildrenScope lists the direct subagents of parentID.
func DirectChildrenScope(parentID string) Scope {
	return Scope{Scope: "direct_children", ParentSessionID: parentID}
}

// TreeScope lists rootID and all its subagents.
func TreeScope(rootID string) Scope { return Scope{Scope: "tree", RootSessionID: rootID} }

// ListSessionsResult is one page of a listing.
type ListSessionsResult struct {
	Items      []AgentSessionResponse `json:"items"`
	NextCursor *string                `json:"next"`
}

// StartAgentSessionRequest is the body of a session start (Python StartAgentSessionRequest). initial_command,
// app_context and session_inputs go as null when unset, as Python sends them.
type StartAgentSessionRequest struct {
	IDempotencyKey                  string            `json:"idempotency_key"`
	AgentName                       *string           `json:"agent_name,omitempty"`
	AgentID                         *string           `json:"agent_id,omitempty"`
	Agent                           json.RawMessage   `json:"agent,omitempty"`
	InitialCommand                  json.RawMessage   `json:"initial_command"`
	AppContext                      map[string]any    `json:"app_context"`
	InitialSubscriptions            []json.RawMessage `json:"initial_subscriptions"`
	Toolsets                        []json.RawMessage `json:"toolsets"`
	SessionProtocol                 SessionProtocol   `json:"session_protocol"`
	SessionInputs                   map[string]any    `json:"session_inputs"`
	InitialTurn                     map[string]any    `json:"initial_turn,omitempty"`
	Channels                        json.RawMessage   `json:"channels,omitempty"`
	ContentEncrypted                bool              `json:"content_encrypted,omitempty"`
	EncryptedSessionInputs          json.RawMessage   `json:"encrypted_session_inputs,omitempty"`
	EncryptedAdditionalInstructions json.RawMessage   `json:"encrypted_additional_instructions,omitempty"`
}

// InitialTurnResponse is a start's initial Turn, only its ID.
type InitialTurnResponse struct {
	ID string `json:"id"`
}

// StartAgentSessionResponse is the answer of a session start.
type StartAgentSessionResponse struct {
	AgentSession AgentSessionResponse `json:"agent_session"`
	InitialTurn  *InitialTurnResponse `json:"initial_turn"`
}

// ObservedControllerEventResponse is one frame of a session's event stream.
type ObservedControllerEventResponse struct {
	Sequence string         `json:"sequence"`
	Event    map[string]any `json:"event"`
}

// SessionEventsHistoryResponse is one page of the retained event history.
type SessionEventsHistoryResponse struct {
	Events     []ObservedControllerEventResponse `json:"events"`
	NextCursor *string                           `json:"nextCursor"`
}

// SubmitAgentMessageRequest is the body of a message submit on /commands.
type SubmitAgentMessageRequest struct {
	Type           string          `json:"type"`
	CommandID      string          `json:"command_id"`
	Source         string          `json:"source"`
	Message        json.RawMessage `json:"message"`
	Metadata       json.RawMessage `json:"metadata,omitempty"`
	ExpectedTurnID *string         `json:"expected_turn_id,omitempty"`
	OutputType     map[string]any  `json:"output_type,omitempty"`
}

// InterruptAgentSessionRequest is the body of an interrupt on /commands.
type InterruptAgentSessionRequest struct {
	Type           string `json:"type"`
	CommandID      string `json:"command_id"`
	Source         string `json:"source"`
	Reason         string `json:"reason"`
	ExpectedTurnID string `json:"expected_turn_id"`
}

// CancelAgentSessionRequest is the body of a cancel on /commands.
type CancelAgentSessionRequest struct {
	Type      string `json:"type"`
	CommandID string `json:"command_id"`
	Source    string `json:"source"`
	Reason    string `json:"reason"`
}

// SubmitAgentMessageResponse is the receipt of a command.
type SubmitAgentMessageResponse struct {
	AgentSessionID string `json:"agent_session_id"`
	CommandID      string `json:"command_id"`
}

// SubmitCallbackResultRequest is the body of a callback answer on /commands.
type SubmitCallbackResultRequest struct {
	Result json.RawMessage `json:"result"`
}

// SubmitCallbackResultResponse is the receipt of a callback answer.
type SubmitCallbackResultResponse struct {
	AgentSessionID string `json:"agent_session_id"`
	CallbackID     string `json:"callback_id"`
}

// RequestUploadRequest reserves an upload.
type RequestUploadRequest struct {
	Name           string `json:"name"`
	MimeType       string `json:"mime_type"`
	SizeBytes      int64  `json:"size_bytes"`
	IDempotencyKey string `json:"idempotency_key"`
}

// RequestUploadResponse is the upload reservation and its draft expiry.
type RequestUploadResponse struct {
	UploadID  string    `json:"upload_id"`
	ExpiresAt time.Time `json:"expires_at"`
}

// UploadScanStatus is the content scan of an upload.
type UploadScanStatus string

// The upload scan statuses.
const (
	ScanPending       UploadScanStatus = "pending"
	ScanCleared       UploadScanStatus = "cleared"
	ScanFlagged       UploadScanStatus = "flagged"
	ScanError         UploadScanStatus = "error"
	ScanNotApplicable UploadScanStatus = "not_applicable"
	ScanUnknown       UploadScanStatus = "unknown"
)

// UploadContentResponse is the confirmed upload and its resource link.
type UploadContentResponse struct {
	UploadID     string           `json:"upload_id"`
	ScanStatus   UploadScanStatus `json:"scan_status"`
	ResourceLink json.RawMessage  `json:"resource_link"`
}

// ReadUploadResponse is the metadata of an upload attached to a session tree.
type ReadUploadResponse struct {
	UploadID  string `json:"upload_id"`
	Name      string `json:"name"`
	MimeType  string `json:"mime_type"`
	SizeBytes int64  `json:"size_bytes"`
}

// OwnedUploadStatus says whether a message may link the caller's own upload.
type OwnedUploadStatus string

// The owned upload statuses.
const (
	UploadAwaitingContent OwnedUploadStatus = "awaiting_content"
	UploadAttachable      OwnedUploadStatus = "attachable"
	UploadRejected        OwnedUploadStatus = "rejected"
	UploadUnknown         OwnedUploadStatus = "unknown"
)

// OwnedUploadResponse is the caller's own upload, before or after a message attached it.
type OwnedUploadResponse struct {
	UploadID  string            `json:"upload_id"`
	Name      string            `json:"name"`
	MimeType  string            `json:"mime_type"`
	SizeBytes int64             `json:"size_bytes"`
	Status    OwnedUploadStatus `json:"status"`
}

// RenameSessionRequest is the body of a rename.
type RenameSessionRequest struct {
	Title *string `json:"title"`
}

// ArchiveSessionRequest is the body of an archive.
type ArchiveSessionRequest struct {
	Archived bool `json:"archived"`
}

// MustUnderstandPaths are the start fields a control plane must apply: it refuses the start when it does not know
// one of them (Python MustUnderstand() on agent_id, channels and content_encrypted).
func (r StartAgentSessionRequest) MustUnderstandPaths() []string {
	return []string{"agent_id", "channels.*", "content_encrypted"}
}

// HasTitle reports whether the row carried a "title" of its own, as opposed to a generated one.
func (r AgentSessionResponse) HasTitle() bool { return r.titleSet }
