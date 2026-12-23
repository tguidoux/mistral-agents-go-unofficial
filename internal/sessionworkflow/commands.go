package sessionworkflow

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
)

// This file mirrors Python mistralai.vibe_agents.session_workflow.commands: the command types sent into a
// running session workflow, their verdicts, and the names of its Updates and queries.

// AgentsSDKCommandSource identifies commands sent by the Agents SDK (Python AGENTS_SDK_COMMAND_SOURCE).
const AgentsSDKCommandSource = "agents_sdk"

// CanonicalMessageSources is the canonical set of MessageCommand sources (Python CANONICAL_MESSAGE_SOURCES).
var CanonicalMessageSources = []string{
	"vibe_code_web", "vibe_code_cli", "slack", "slack_connector", "github", "linear", "notion", "cloud_test",
	"vibe_bot", AgentsSDKCommandSource,
}

// RequireCanonicalSource refuses a source outside CanonicalMessageSources (Python require_canonical_source).
func RequireCanonicalSource(source string) (string, error) {
	if !slices.Contains(CanonicalMessageSources, source) {
		return "", fmt.Errorf("source must be one of %s", strings.Join(sortedCopy(CanonicalMessageSources), ", "))
	}
	return source, nil
}

func sortedCopy(values []string) []string {
	out := slices.Clone(values)
	slices.Sort(out)
	return out
}

// MessageContextMaxLength is the longest summary of a MessageContext (Python MESSAGE_CONTEXT_MAX_LENGTH).
const MessageContextMaxLength = 8000

// MessagePart is one part of a message: *MessagePartText, *MessagePartImage, *MessagePartResourceLink or
// *MessagePartForm (Python MessagePart).
type MessagePart interface{ messagePart() }

// MessagePartText is a text part (Python MessagePartText).
type MessagePartText struct {
	Text string `json:"text"`
}

// MessagePartImage is an image given by an http(s) URL or a base64 data:image URI (Python MessagePartImage).
type MessagePartImage struct {
	ImageURL string `json:"image_url"`
}

// MessagePartResourceLink is a link to a resource (Python MessagePartResourceLink).
type MessagePartResourceLink struct {
	URI         string         `json:"uri"`
	Name        *string        `json:"name,omitempty"`
	MimeType    *string        `json:"mimeType,omitempty"`
	Annotations map[string]any `json:"annotations,omitempty"`
}

// MessagePartForm is a form (Python MessagePartForm).
type MessagePartForm struct {
	FormID string         `json:"form_id"`
	Values map[string]any `json:"values,omitempty"`
}

func (*MessagePartText) messagePart()         {}
func (*MessagePartImage) messagePart()        {}
func (*MessagePartResourceLink) messagePart() {}
func (*MessagePartForm) messagePart()         {}

// messagePartEnvelope decodes a MessagePart by its "type" discriminator.
type messagePartEnvelope struct {
	Type  string          `json:"type"`
	Value json.RawMessage `json:"-"`
}

// DecodeMessagePart reads one message part from its wire form.
func DecodeMessagePart(data []byte) (MessagePart, error) {
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return nil, err
	}
	switch head.Type {
	case "text":
		var p MessagePartText
		return &p, json.Unmarshal(data, &p)
	case "image":
		var p MessagePartImage
		return &p, json.Unmarshal(data, &p)
	case "resource_link":
		var p MessagePartResourceLink
		return &p, json.Unmarshal(data, &p)
	case "form":
		var p MessagePartForm
		return &p, json.Unmarshal(data, &p)
	}
	return nil, fmt.Errorf("unknown message part type %q", head.Type)
}

// MarshalMessagePart writes a message part with its discriminator.
func MarshalMessagePart(part MessagePart) ([]byte, error) {
	switch p := part.(type) {
	case *MessagePartText:
		return json.Marshal(struct {
			Type string `json:"type"`
			*MessagePartText
		}{"text", p})
	case *MessagePartImage:
		return json.Marshal(struct {
			Type string `json:"type"`
			*MessagePartImage
		}{"image", p})
	case *MessagePartResourceLink:
		return json.Marshal(struct {
			Type string `json:"type"`
			*MessagePartResourceLink
		}{"resource_link", p})
	case *MessagePartForm:
		return json.Marshal(struct {
			Type string `json:"type"`
			*MessagePartForm
		}{"form", p})
	}
	return nil, fmt.Errorf("unknown message part %T", part)
}

// MessageInput is the message of a MessageCommand (Python MessageInput).
type MessageInput struct {
	Role  string        `json:"role"`
	Parts []MessagePart `json:"parts"`
}

// UnmarshalJSON reads the parts by their discriminator.
func (m *MessageInput) UnmarshalJSON(data []byte) error {
	var raw struct {
		Role  string            `json:"role"`
		Parts []json.RawMessage `json:"parts"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	m.Role = raw.Role
	m.Parts = nil
	for _, part := range raw.Parts {
		decoded, err := DecodeMessagePart(part)
		if err != nil {
			return err
		}
		m.Parts = append(m.Parts, decoded)
	}
	return nil
}

// MarshalJSON writes the parts with their discriminator.
func (m MessageInput) MarshalJSON() ([]byte, error) {
	parts := make([]json.RawMessage, 0, len(m.Parts))
	for _, part := range m.Parts {
		encoded, err := MarshalMessagePart(part)
		if err != nil {
			return nil, err
		}
		parts = append(parts, encoded)
	}
	return json.Marshal(struct {
		Role  string            `json:"role"`
		Parts []json.RawMessage `json:"parts"`
	}{m.Role, parts})
}

// McpAppMessageContextEntry is one MCP app a message's context names (Python McpAppMessageContextEntry).
type McpAppMessageContextEntry struct {
	ToolCallID    string  `json:"toolCallId"`
	ToolName      string  `json:"toolName"`
	AppName       string  `json:"appName"`
	ResourceURI   string  `json:"resourceUri"`
	IntegrationID *string `json:"integrationId,omitempty"`
}

// McpAppMessageContextSource is the mcp_app source of a MessageContext (Python McpAppMessageContextSource).
type McpAppMessageContextSource struct {
	Type string                      `json:"type"`
	Apps []McpAppMessageContextEntry `json:"apps"`
}

// MessageContext is the prior context a message carries (Python MessageContext).
type MessageContext struct {
	Summary string                      `json:"summary"`
	Source  *McpAppMessageContextSource `json:"source,omitempty"`
}

// UnmarshalJSON drops the retired "teleport" source, as Python does.
func (m *MessageContext) UnmarshalJSON(data []byte) error {
	type plain MessageContext
	var raw struct {
		plain
		Source json.RawMessage `json:"source"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*m = MessageContext(raw.plain)
	if len(raw.Source) == 0 || string(raw.Source) == "null" {
		return nil
	}
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(raw.Source, &head); err != nil {
		return err
	}
	if head.Type == "teleport" {
		return nil
	}
	var source McpAppMessageContextSource
	if err := json.Unmarshal(raw.Source, &source); err != nil {
		return err
	}
	m.Source = &source
	return nil
}

var traceparentPattern = regexp.MustCompile(`^00-([0-9a-f]{32})-([0-9a-f]{16})-([0-9a-f]{2})$`)

// CommandObservability is the tracing a command carries (Python CommandObservability).
type CommandObservability struct {
	DoraTracingEnabled bool    `json:"dora_tracing_enabled"`
	ConversationID     *string `json:"conversation_id,omitempty"`
	Traceparent        *string `json:"traceparent,omitempty"`
	Tracestate         *string `json:"tracestate,omitempty"`
}

// UnmarshalJSON discards an invalid traceparent and tracestate, as Python does.
func (o *CommandObservability) UnmarshalJSON(data []byte) error {
	type plain CommandObservability
	var raw struct {
		plain
		Traceparent any `json:"traceparent"`
		Tracestate  any `json:"tracestate"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*o = CommandObservability(raw.plain)
	if parent, ok := raw.Traceparent.(string); ok {
		if match := traceparentPattern.FindStringSubmatch(parent); match != nil && match[1] != strings.Repeat("0", 32) &&
			match[2] != strings.Repeat("0", 16) {
			o.Traceparent = &parent
		}
	}
	if state, ok := raw.Tracestate.(string); ok && state != "" && len(state) <= 512 && isASCII(state) {
		o.Tracestate = &state
	}
	return nil
}

func isASCII(value string) bool {
	for i := 0; i < len(value); i++ {
		if value[i] < 0x20 || value[i] > 0x7e {
			return false
		}
	}
	return true
}

// CommandMetadata is the metadata of a command (Python CommandMetadata).
type CommandMetadata struct {
	IdempotencyKey *string               `json:"idempotency_key,omitempty"`
	CorrelationID  *string               `json:"correlation_id,omitempty"`
	Observability  *CommandObservability `json:"observability,omitempty"`
}

// UnmarshalJSON ignores a malformed observability, as Python does.
func (m *CommandMetadata) UnmarshalJSON(data []byte) error {
	type plain CommandMetadata
	var raw struct {
		plain
		Observability json.RawMessage `json:"observability"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*m = CommandMetadata(raw.plain)
	if len(raw.Observability) == 0 || string(raw.Observability) == "null" {
		return nil
	}
	var observability CommandObservability
	if err := json.Unmarshal(raw.Observability, &observability); err != nil {
		return nil
	}
	m.Observability = &observability
	return nil
}

// MessageCommand starts or steers a Turn with one message (Python MessageCommand).
type MessageCommand struct {
	Type           string           `json:"type"`
	CommandID      *string          `json:"command_id,omitempty"`
	Source         string           `json:"source"`
	Message        MessageInput     `json:"message"`
	Metadata       *CommandMetadata `json:"metadata,omitempty"`
	Context        *MessageContext  `json:"context,omitempty"`
	ExpectedTurnID *string          `json:"expected_turn_id,omitempty"`
	OutputType     map[string]any   `json:"output_type,omitempty"`
}

// CallbackResultAnswer is an answer to an ask_user_question callback (Python CallbackResultAnswer).
type CallbackResultAnswer struct {
	Question string   `json:"question"`
	Answer   *string  `json:"answer,omitempty"`
	Selected []string `json:"selected,omitempty"`
}

// CallbackResultTaskOutput is the output of a callback answer (Python CallbackResultTaskOutput).
type CallbackResultTaskOutput struct {
	Status  string           `json:"status"`
	Value   any              `json:"value"`
	Error   *string          `json:"error,omitempty"`
	Content []map[string]any `json:"content,omitempty"`
	IsError bool             `json:"is_error,omitempty"`
	Meta    map[string]any   `json:"meta,omitempty"`
}

// CallbackResultTaskState is the task state of a callback answer (Python CallbackResultTaskState).
type CallbackResultTaskState struct {
	ID      string                   `json:"id"`
	Input   any                      `json:"input"`
	Output  CallbackResultTaskOutput `json:"output"`
	History []any                    `json:"history"`
}

// CallbackResultEventPayload is the payload of a callback answer (Python CallbackResultEventPayload).
type CallbackResultEventPayload struct {
	TaskID string                  `json:"task_id"`
	Result CallbackResultTaskState `json:"result"`
}

// CallbackResultPayload is the result of a callback answer (Python CallbackResultPayload).
type CallbackResultPayload struct {
	Type    string                     `json:"type"`
	Payload CallbackResultEventPayload `json:"payload"`
}

// CompletedCallbackResult builds the payload of a completed callback answer (Python CallbackResultPayload.completed).
func CompletedCallbackResult(taskID string, value, input any) CallbackResultPayload {
	if value == nil {
		value = map[string]any{}
	}
	if input == nil {
		input = map[string]any{}
	}
	return CallbackResultPayload{Type: "task_result", Payload: CallbackResultEventPayload{TaskID: taskID,
		Result: CallbackResultTaskState{ID: taskID, Input: input, Output: CallbackResultTaskOutput{Status: "completed", Value: value}}}}
}

// CallbackResultCommand answers one callback (Python CallbackResultCommand).
type CallbackResultCommand struct {
	Type       string                `json:"type"`
	CommandID  *string               `json:"command_id,omitempty"`
	CallbackID string                `json:"callback_id"`
	Result     CallbackResultPayload `json:"result"`
}

// IntegrationEventPayload is the event an IntegrationEventCommand carries (Python IntegrationEventPayload).
type IntegrationEventPayload struct {
	IntegrationID   *string        `json:"integration_id,omitempty"`
	ExternalEventID string         `json:"external_event_id"`
	RoutingKeys     []string       `json:"routing_keys"`
	Body            map[string]any `json:"body"`
}

// IntegrationEventCommand delivers one integration event (Python IntegrationEventCommand).
type IntegrationEventCommand struct {
	Type      string                  `json:"type"`
	CommandID *string                 `json:"command_id,omitempty"`
	Source    string                  `json:"source"`
	Event     IntegrationEventPayload `json:"event"`
}

// SystemCommand resumes, retries, stops or interrupts the Session (Python SystemCommand).
type SystemCommand struct {
	Type           string  `json:"type"`
	CommandID      *string `json:"command_id,omitempty"`
	Action         string  `json:"action"`
	Reason         *string `json:"reason,omitempty"`
	ExpectedTurnID *string `json:"expected_turn_id,omitempty"`
	Cause          *string `json:"cause,omitempty"`
}

// SessionWorkflowCommand is one command sent to a Session Workflow: *MessageCommand, *CallbackResultCommand,
// *IntegrationEventCommand or *SystemCommand (Python SessionWorkflowCommand).
type SessionWorkflowCommand interface{ commandType() string }

func (*MessageCommand) commandType() string          { return "message" }
func (*IntegrationEventCommand) commandType() string { return "integration_event" }
func (*CallbackResultCommand) commandType() string   { return "callback_result" }
func (*SystemCommand) commandType() string           { return "system" }

// DecodeSessionWorkflowCommand reads a command by its "type" discriminator.
func DecodeSessionWorkflowCommand(data []byte) (SessionWorkflowCommand, error) {
	var head struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &head); err != nil {
		return nil, err
	}
	switch head.Type {
	case "message":
		var c MessageCommand
		return &c, json.Unmarshal(data, &c)
	case "integration_event":
		var c IntegrationEventCommand
		return &c, json.Unmarshal(data, &c)
	case "callback_result":
		var c CallbackResultCommand
		return &c, json.Unmarshal(data, &c)
	case "system":
		var c SystemCommand
		return &c, json.Unmarshal(data, &c)
	}
	return nil, fmt.Errorf("unknown command type %q", head.Type)
}

// The reasons a Session answers a command the way it does (Python SessionCommandVerdictReason).
const (
	VerdictStaleTurn                   = "stale_turn"
	VerdictTurnActive                  = "turn_active"
	VerdictAlreadyObserved             = "already_observed"
	VerdictSessionContinuing           = "session_continuing"
	VerdictMessageCarriedOver          = "message_carried_over"
	VerdictSessionNotAcceptingCommands = "session_not_accepting_commands"
	VerdictIntakeOverloaded            = "intake_overloaded"
	VerdictMessageTooLarge             = "message_too_large"
	VerdictWorkflowRuntimeDisabled     = "workflow_runtime_disabled"
	VerdictUnreadableVerdict           = "unreadable_verdict"
	VerdictIdempotencyConflict         = "idempotency_conflict"
	VerdictSessionBusy                 = "session_busy"
	VerdictMessageRejected             = "message_rejected"
	VerdictReceiptUnpublished          = "receipt_unpublished"
	VerdictCallbackSettled             = "callback_settled"
	VerdictCallbackUnknown             = "callback_unknown"
	VerdictCallbackRejected            = "callback_rejected"
	VerdictInstructionsRejected        = "instructions_rejected"
	VerdictChildSessionCommandRefused  = "child_session_command_refused"
)

// The ApplicationError types of the Session's answers (Python *_ERROR_TYPE).
const (
	InboundEventRefusedErrorType  = "INBOUND_EVENT_REFUSED"
	InboundHandlerFailedErrorType = "INBOUND_HANDLER_FAILED"
	CommandUpdateRefusedErrorType = "COMMAND_UPDATE_REFUSED"
)

// The messages of the deliver_inbound_event refusals (Python INBOUND_NOT_DECLARED / INBOUND_EVENT_ALREADY_HANDLED /
// INBOUND_HANDLER_FAILED).
const (
	InboundNotDeclared         = "inbound_not_declared"
	InboundEventAlreadyHandled = "inbound_event_already_handled"
	InboundHandlerFailed       = "inbound_handler_failed"
)

// The names of the Session Workflow's Updates and queries (Python *_UPDATE_NAME / *_QUERY_NAME).
const (
	SendMessageUpdateName           = "send_message"
	StartTurnUpdateName             = "start_turn"
	SteerTurnUpdateName             = "steer_turn"
	UpsertInstructionsUpdateName    = "upsert_instructions"
	DeleteInstructionsUpdateName    = "delete_instructions"
	SubmitCallbackResultUpdateName  = "submit_callback_result"
	DeliverInboundEventUpdateName   = "deliver_inbound_event"
	AddSessionInboundUpdateName     = "add_session_inbound"
	RemoveSessionInboundUpdateName  = "remove_session_inbound"
	ListSessionInboundsQueryName    = "list_session_inbounds"
	AddSessionOutboundUpdateName    = "add_session_outbound"
	RemoveSessionOutboundUpdateName = "remove_session_outbound"
	SetSessionOutboundsUpdateName   = "set_session_outbounds"
	ListSessionOutboundsQueryName   = "list_session_outbounds"
	DeliverCallbackEventUpdateName  = "deliver_callback_event"
	// SendMessageBusyWaitSeconds is how long send_message holds a message while the Session is busy before
	// answering busy (Python SEND_MESSAGE_BUSY_WAIT_SECONDS).
	SendMessageBusyWaitSeconds = 10.0
)

// SessionCommandVerdict says whether the Session accepted one compare-and-set command, Start, callback answer or
// instructions change (Python SessionCommandVerdict).
type SessionCommandVerdict struct {
	Accepted     bool    `json:"accepted"`
	Reason       *string `json:"reason,omitempty"`
	ActiveTurnID *string `json:"active_turn_id,omitempty"`
	Message      *string `json:"message,omitempty"`
}

// SessionMessageVerdict says whether the Session accepted one message, and which Turn it joined (Python
// SessionMessageVerdict).
type SessionMessageVerdict struct {
	Accepted       bool    `json:"accepted"`
	MessageEntryID *string `json:"message_entry_id,omitempty"`
	TurnID         *string `json:"turn_id,omitempty"`
	Reason         *string `json:"reason,omitempty"`
	Steered        *bool   `json:"steered,omitempty"`
	ActiveTurnID   *string `json:"active_turn_id,omitempty"`
	Code           *string `json:"code,omitempty"`
	Message        *string `json:"message,omitempty"`
}

// AgentConfiguration is what a Session's start request set for its agent (Python AgentConfiguration).
type AgentConfiguration struct {
	Toolsets               []ToolsetInput `json:"toolsets"`
	Agent                  map[string]any `json:"agent,omitempty"`
	AdditionalInstructions string         `json:"additional_instructions,omitempty"`
	Model                  *string        `json:"model,omitempty"`
	ReasoningEffort        *string        `json:"reasoning_effort,omitempty"`
	Environment            map[string]any `json:"environment,omitempty"`
}

// ValidateImageURL accepts an http(s) URL or a base64 data:image/* URI and refuses anything else (Python
// validate_image_url).
func ValidateImageURL(value string) (string, error) {
	if strings.HasPrefix(value, "data:") {
		return value, validateImageDataURI(value)
	}
	trimmed := strings.TrimSpace(value)
	if trimmed != value {
		return "", errors.New("HTTP image URLs must not require escaping")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return "", errors.New("HTTP image URLs must not require escaping")
	}
	return trimmed, nil
}

var (
	imageMediaTypePattern = regexp.MustCompile(`^image/[!#$%&'*+\-.^_` + "`" + `|~0-9A-Za-z]+` +
		`(?:;[!#$%&'*+\-.^_` + "`" + `|~0-9A-Za-z]+=(?:[!#$%&'*+\-.^_` + "`" + `|~0-9A-Za-z]+|"(?:[^"\\\r\n]|\\.)*"))*$`)
	base64Marker = ";base64,"
)

func validateImageDataURI(value string) error {
	prefix, body, found := strings.Cut(value, base64Marker)
	mediaType := strings.TrimPrefix(prefix, "data:")
	if !found || !imageMediaTypePattern.MatchString(mediaType) {
		return errors.New("image data URIs must have the form data:image/<type>;base64,<data>")
	}
	if body == "" {
		return errors.New("image data URI has an empty base64 body")
	}
	if _, err := base64.StdEncoding.DecodeString(body); err != nil {
		return errors.New("image data URI has a malformed base64 body")
	}
	return nil
}
