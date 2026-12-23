package sessionworkflow

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

// This file mirrors Python mistralai.vibe_agents.session_workflow.{update_inputs, user_message, skills, mcp_apps,
// message_context, annotations, history_replay, harness_tool_history}: the Harness-typed inputs of the message and
// instructions Updates, the skill links a message carries, the MCP app annotations, and the replay of a saved
// conversation for the model.

// SendMessageInput is the input of the send_message Update (Python SendMessageInput): start a Turn, or steer the
// running one. Without Message it carries context only and names no entry.
type SendMessageInput struct {
	Message         []map[string]any `json:"message,omitempty"`
	ContextMessages []map[string]any `json:"context_messages,omitempty"`
	Metadata        *CommandMetadata `json:"metadata,omitempty"`
	MessageEntryID  *string          `json:"message_entry_id,omitempty"`
	Source          string           `json:"source"`
	IdempotencyKey  string           `json:"idempotency_key"`
	OutputType      map[string]any   `json:"output_type,omitempty"`
}

// StartTurnInput is the input of the start_turn Update (Python StartTurnInput): start a Turn named after CommandID,
// only while none runs.
type StartTurnInput struct {
	Message         []map[string]any `json:"message"`
	ContextMessages []map[string]any `json:"context_messages,omitempty"`
	Metadata        *CommandMetadata `json:"metadata,omitempty"`
	MessageEntryID  *string          `json:"message_entry_id,omitempty"`
	Source          string           `json:"source"`
	CommandID       string           `json:"command_id"`
	OutputType      map[string]any   `json:"output_type,omitempty"`
}

// SteerTurnInput is the input of the steer_turn Update (Python SteerTurnInput): steer ExpectedTurnID, only while it
// is the active Turn.
type SteerTurnInput struct {
	Message         []map[string]any `json:"message,omitempty"`
	ContextMessages []map[string]any `json:"context_messages,omitempty"`
	Metadata        *CommandMetadata `json:"metadata,omitempty"`
	MessageEntryID  *string          `json:"message_entry_id,omitempty"`
	Source          string           `json:"source"`
	CommandID       string           `json:"command_id"`
	ExpectedTurnID  string           `json:"expected_turn_id"`
}

// MessageUpdateInput is the input of one of the three message Updates (Python MessageUpdateInput).
type MessageUpdateInput interface {
	messageUpdate()
	// ContextOnly reports whether the Update carries context messages alone.
	ContextOnly() bool
	// EntryID is the id of the user message entry the Update names, or "".
	EntryID() string
	// CommandIDFor is the id of the command the Update names.
	CommandIDFor(sessionID string) string
	// MessageBlocks returns the Update's message blocks, or nil for context only.
	MessageBlocks() []map[string]any
	// ContextMessageBlocks returns the Update's context messages.
	ContextMessageBlocks() []map[string]any
	// SourceName returns the surface that sent the Update.
	SourceName() string
	// TurnOutputType returns the format of the Turn the message starts, or nil.
	TurnOutputType() map[string]any
}

func (*SendMessageInput) messageUpdate() {}
func (*StartTurnInput) messageUpdate()   {}
func (*SteerTurnInput) messageUpdate()   {}

// ContextOnly reports whether the Update carries context messages alone.
func (in *SendMessageInput) ContextOnly() bool { return in.Message == nil }
func (in *StartTurnInput) ContextOnly() bool   { return false }
func (in *SteerTurnInput) ContextOnly() bool   { return in.Message == nil }

// EntryID is the id of the user message entry the Update names, or "".
func (in *SendMessageInput) EntryID() string { return deref(in.MessageEntryID) }
func (in *StartTurnInput) EntryID() string   { return deref(in.MessageEntryID) }
func (in *SteerTurnInput) EntryID() string   { return deref(in.MessageEntryID) }

// CommandIDFor is the id of the command the Update names.
func (in *SendMessageInput) CommandIDFor(sessionID string) string {
	return MessageCommandID(sessionID, in.IdempotencyKey)
}
func (in *StartTurnInput) CommandIDFor(string) string { return in.CommandID }
func (in *SteerTurnInput) CommandIDFor(string) string { return in.CommandID }

// Validate refuses an Update with neither a message nor a context message, or a context-only one naming an entry
// (Python _ContextOrMessageUpdateInput's model validator).
func validateMessageUpdate(message []map[string]any, context []map[string]any, entryID *string) error {
	if message == nil && len(context) == 0 {
		return errValue("A message needs content or a context message")
	}
	if message == nil && entryID != nil {
		return errValue("Only a message with content names an entry")
	}
	return nil
}

// Validate checks the Update's shape.
func (in *SendMessageInput) Validate() error {
	if in.IdempotencyKey == "" {
		return errValue("idempotency_key must be at least 1 character")
	}
	return validateMessageUpdate(in.Message, in.ContextMessages, in.MessageEntryID)
}

// Validate checks the Update's shape.
func (in *StartTurnInput) Validate() error {
	return validateMessageUpdate([]map[string]any{{}}, in.ContextMessages, in.MessageEntryID)
}

// Validate checks the Update's shape.
func (in *SteerTurnInput) Validate() error {
	if in.ExpectedTurnID == "" {
		return errValue("expected_turn_id must be at least 1 character")
	}
	return validateMessageUpdate(in.Message, in.ContextMessages, in.MessageEntryID)
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

// UpsertInstructionsInput is the input of the upsert_instructions Update (Python UpsertInstructionsInput).
type UpsertInstructionsInput struct {
	IdempotencyKey string          `json:"idempotency_key"`
	Key            string          `json:"key"`
	Source         string          `json:"source"`
	Content        json.RawMessage `json:"content"`
}

// DeleteInstructionsInput is the input of the delete_instructions Update (Python DeleteInstructionsInput).
type DeleteInstructionsInput struct {
	IdempotencyKey string `json:"idempotency_key"`
	Key            string `json:"key"`
	Source         string `json:"source"`
}

// InstructionsUpdateInput is the input of one of the two instructions Updates (Python InstructionsUpdateInput).
type InstructionsUpdateInput interface{ instructionsUpdate() }

func (*UpsertInstructionsInput) instructionsUpdate() {}
func (*DeleteInstructionsInput) instructionsUpdate() {}

// InstructionsUpdateName is the Workflow Update that carries the instructions change (Python instructions_update_name).
func InstructionsUpdateName(in InstructionsUpdateInput) string {
	if _, ok := in.(*DeleteInstructionsInput); ok {
		return DeleteInstructionsUpdateName
	}
	return UpsertInstructionsUpdateName
}

// MessageContextAnnotationKey is the annotation a message's context is stored under (Python
// MESSAGE_CONTEXT_ANNOTATION_KEY).
const MessageContextAnnotationKey = "vibe_agents.message_context"

// AnnotationsForContext stores a MessageContext on a message's annotations (Python annotations_for_context).
func AnnotationsForContext(context *MessageContext) map[string]any {
	if context == nil {
		return map[string]any{}
	}
	encoded, _ := json.Marshal(context)
	var value map[string]any
	_ = json.Unmarshal(encoded, &value)
	return map[string]any{MessageContextAnnotationKey: value}
}

// Skill link helpers (Python skills.py).

// The skill link constants (Python skills.py).
const (
	RegistrySkillResourceKind      = "registry_skill"
	SkillResourceURIScheme         = "skill"
	SkillResourceNamespace         = "mistral"
	SkillResourceLinkURIScheme     = "mistral-skill"
	SkillResourceLinkMimeType      = "application/vnd.mistral.skill"
	SkillResourceKindAnnotationKey = "vibe_agents.resource_kind"
	SkillIDAnnotationKey           = "vibe_agents.skill_id"
	skillURIPrefix                 = "skill://"
	canonicalSkillPrefix           = "skill://mistral/"
	legacySkillPrefix              = "mistral-skill://"
)

// RequestedSkillInput names a Registry skill requested for session startup (Python RequestedSkillInput).
type RequestedSkillInput struct {
	Type    string `json:"type"`
	ID      string `json:"id"`
	Version *int   `json:"version,omitempty"`
}

// SkillResourceURI is the canonical skill://mistral/<uuid> URI of a Registry skill (Python skill_resource_uri).
func SkillResourceURI(skillID string) string { return canonicalSkillPrefix + skillID }

// RegistrySkillResourceURI is the deprecated mistral-skill://<uuid> URI (Python registry_skill_resource_uri).
func RegistrySkillResourceURI(skillID string) string { return legacySkillPrefix + skillID }

// SkillIDFromURI returns the Registry skill a skill://mistral/<uuid> or mistral-skill://<uuid> URI names, "" for a
// URI of another scheme or namespace, and an error for a malformed one (Python skill_id_from_uri).
func SkillIDFromURI(uri string) (string, error) {
	if strings.HasPrefix(uri, skillURIPrefix) {
		authority := uri[len(skillURIPrefix):]
		if i := strings.IndexAny(authority, "/?#"); i >= 0 {
			authority = authority[:i]
		}
		if authority != SkillResourceNamespace {
			return "", nil
		}
		return skillIDOf(uri, canonicalSkillPrefix)
	}
	if strings.HasPrefix(uri, SkillResourceLinkURIScheme+":") {
		return skillIDOf(uri, legacySkillPrefix)
	}
	return "", nil
}

func skillIDOf(uri, prefix string) (string, error) {
	value := ""
	if strings.HasPrefix(uri, prefix) {
		value = uri[len(prefix):]
	}
	if !isUUID(value) || strings.ToLower(value) != value {
		return "", errValue("registry skill resource link URI must have the form skill://mistral/<uuid> or " +
			"mistral-skill://<uuid>")
	}
	return value, nil
}

// SkillIDFromLink is SkillIDFromURI for a resource link, also checking its MIME type (Python skill_id_from_link).
func SkillIDFromLink(uri string, mimeType *string) (string, error) {
	skillID, err := SkillIDFromURI(uri)
	if err != nil || skillID == "" || mimeType == nil {
		return skillID, err
	}
	if *mimeType != SkillResourceLinkMimeType {
		return "", errValue(fmt.Sprintf("registry skill resource links must use mimeType %q when provided",
			SkillResourceLinkMimeType))
	}
	return skillID, nil
}

// RequestedSkillFromResourceLink returns the Registry skill a resource link names, or nil (Python
// requested_skill_from_resource_link).
func RequestedSkillFromResourceLink(part *MessagePartResourceLink) (*RequestedSkillInput, error) {
	skillID, err := SkillIDFromLink(part.URI, part.MimeType)
	if err != nil || skillID == "" {
		return nil, err
	}
	legacy := strings.HasPrefix(part.URI, legacySkillPrefix)
	if legacy && part.Annotations == nil {
		return nil, errValue("registry skill resource links require annotations")
	}
	annotations := part.Annotations
	if legacy || (annotations != nil && (annotations[SkillResourceKindAnnotationKey] != nil ||
		annotations[SkillIDAnnotationKey] != nil)) {
		annotated, _ := annotations[SkillIDAnnotationKey].(string)
		if annotated != skillID {
			return nil, errValue("registry skill resource link URI and annotation skill id must match")
		}
	}
	return &RequestedSkillInput{Type: RegistrySkillResourceKind, ID: skillID}, nil
}

// MCP app annotations (Python mcp_apps.py).

// The annotation keys of an MCP app and its integration (Python MCP_*_ANNOTATION_KEY).
const (
	MCPAppAnnotationKey         = "mcp_app"
	MCPIntegrationAnnotationKey = "integration"
)

// McpAppToolTextContent is one text content of an MCP app tool result (Python McpAppToolTextContent).
type McpAppToolTextContent struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// McpAppToolResult is the result an MCP app tool returns (Python McpAppToolResult).
type McpAppToolResult struct {
	Content  []McpAppToolTextContent `json:"content"`
	Metadata map[string]any          `json:"metadata,omitempty"`
}

// McpAppToolMetadata is the metadata of an MCP app tool call (Python McpAppToolMetadata).
type McpAppToolMetadata struct {
	URI         string            `json:"uri"`
	ConnectorID string            `json:"connector_id"`
	ToolResult  *McpAppToolResult `json:"tool_result,omitempty"`
}

// Validate refuses a uri that is not ui:// or a blank connector id (Python McpAppToolMetadata's validators).
func (m McpAppToolMetadata) Validate() error {
	uri := strings.TrimSpace(m.URI)
	if !strings.HasPrefix(uri, "ui://") || len(uri) == len("ui://") {
		return errValue("MCP app uri must start with 'ui://'")
	}
	if strings.TrimSpace(m.ConnectorID) == "" {
		return errValue("connector_id must be non-empty")
	}
	return nil
}

// McpIntegrationMetadata is the integration an MCP app belongs to (Python McpIntegrationMetadata).
type McpIntegrationMetadata struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	DisplayName *string `json:"display_name,omitempty"`
	IconURL     *string `json:"icon_url,omitempty"`
}

// McpAppAnnotations builds the annotations of an MCP app tool call (Python mcp_app_annotations).
func McpAppAnnotations(uri, connectorID string, toolResult *McpAppToolResult) map[string]any {
	encoded, _ := json.Marshal(McpAppToolMetadata{URI: uri, ConnectorID: connectorID, ToolResult: toolResult})
	var value map[string]any
	_ = json.Unmarshal(encoded, &value)
	return map[string]any{MCPAppAnnotationKey: value}
}

// McpIntegrationAnnotations builds the annotations of an MCP integration (Python mcp_integration_annotations).
func McpIntegrationAnnotations(metadata *McpIntegrationMetadata) map[string]any {
	if metadata == nil {
		return map[string]any{}
	}
	encoded, _ := json.Marshal(metadata)
	var value map[string]any
	_ = json.Unmarshal(encoded, &value)
	return map[string]any{MCPIntegrationAnnotationKey: value}
}

// McpAppMetadataFromAnnotations reads the MCP app metadata of a tool call's annotations, or nil (Python
// mcp_app_metadata_from_annotations).
func McpAppMetadataFromAnnotations(annotations map[string]any) (*McpAppToolMetadata, error) {
	if annotations == nil {
		return nil, nil
	}
	raw, ok := annotations[MCPAppAnnotationKey]
	if !ok || raw == nil {
		return nil, nil
	}
	encoded, _ := json.Marshal(raw)
	var metadata McpAppToolMetadata
	if err := json.Unmarshal(encoded, &metadata); err != nil {
		return nil, err
	}
	return &metadata, nil
}

// History replay (Python history_replay.py).

const (
	askUserQuestionTool = "ask_user_question"
	callbackResultName  = "callback_result"
	toolCallIDLength    = 9
)

// ModelConversation reshapes stored history into the conversation the model saw, in that order (Python
// model_conversation): only messages, model tool calls and the results that answer them.
func ModelConversation(entries []HistoryEntry) []HistoryEntry {
	conversation := conversationWithAnsweredQuestions(entries)
	ordered := steersAfterTheirToolRound(conversation)
	return dropUnpairedToolEntries(ordered)
}

func conversationWithAnsweredQuestions(entries []HistoryEntry) []HistoryEntry {
	conversation := make([]HistoryEntry, 0, len(entries))
	asked := map[string]TaskCallHistoryEntryPayload{}
	for _, entry := range entries {
		switch e := entry.(type) {
		case *MessageHistoryEntry:
			conversation = append(conversation, e)
		case *TaskCallHistoryEntry:
			if e.Payload.Type == "child_task" {
				conversation = append(conversation, e)
			} else if e.Payload.Type == "callback" && e.Payload.Name == askUserQuestionTool {
				asked[e.Payload.ID] = e.Payload
			}
		case *TaskResultHistoryEntry:
			if e.Payload.Name != callbackResultName {
				conversation = append(conversation, e)
				continue
			}
			question, ok := asked[e.Payload.ID]
			if !ok {
				continue
			}
			delete(asked, e.Payload.ID)
			conversation = append(conversation, questionToolRound(question, e)...)
		}
	}
	return conversation
}

func questionToolRound(question TaskCallHistoryEntryPayload, answer *TaskResultHistoryEntry) []HistoryEntry {
	// Python takes the UUID's hex (no dashes): Mistral accepts only 9-character alphanumeric tool call ids.
	toolCallID := strings.ReplaceAll(question.ID, "-", "")
	if len(toolCallID) > toolCallIDLength {
		toolCallID = toolCallID[:toolCallIDLength]
	}
	state := answer.Payload.State
	if state != nil {
		copied := *state
		copied.ID = toolCallID
		state = &copied
	}
	return []HistoryEntry{
		&TaskCallHistoryEntry{Payload: TaskCallHistoryEntryPayload{Type: "child_task", ID: toolCallID,
			Name: question.Name, Input: question.Input}},
		&TaskResultHistoryEntry{Payload: TaskResultHistoryEntryPayload{ID: toolCallID, Name: question.Name, State: state}},
	}
}

func steersAfterTheirToolRound(entries []HistoryEntry) []HistoryEntry {
	var ordered, held []HistoryEntry
	var openCalls []string
	for _, entry := range entries {
		switch e := entry.(type) {
		case *TaskCallHistoryEntry:
			if len(held) > 0 {
				ordered = append(ordered, held...)
				held = nil
				openCalls = nil
			}
			openCalls = append(openCalls, e.Payload.ID)
			ordered = append(ordered, e)
		case *TaskResultHistoryEntry:
			ordered = append(ordered, e)
			if i := indexOf(openCalls, e.Payload.ID); i >= 0 {
				openCalls = append(openCalls[:i], openCalls[i+1:]...)
			}
			if len(held) > 0 && len(openCalls) == 0 {
				ordered = append(ordered, held...)
				held = nil
			}
		default:
			if isUserMessage(entry) && len(openCalls) > 0 {
				held = append(held, entry)
				continue
			}
			ordered = append(ordered, held...)
			held = nil
			openCalls = nil
			ordered = append(ordered, entry)
		}
	}
	return append(ordered, held...)
}

func dropUnpairedToolEntries(entries []HistoryEntry) []HistoryEntry {
	openCalls := map[string][]int{}
	paired := map[int]bool{}
	for position, entry := range entries {
		switch e := entry.(type) {
		case *TaskCallHistoryEntry:
			openCalls[e.Payload.ID] = append(openCalls[e.Payload.ID], position)
		case *TaskResultHistoryEntry:
			waiting := openCalls[e.Payload.ID]
			if len(waiting) > 0 {
				paired[waiting[len(waiting)-1]] = true
				paired[position] = true
				openCalls[e.Payload.ID] = waiting[:len(waiting)-1]
			}
		}
	}
	out := make([]HistoryEntry, 0, len(entries))
	for position, entry := range entries {
		if _, isMessage := entry.(*MessageHistoryEntry); isMessage || paired[position] {
			out = append(out, entry)
		}
	}
	return out
}

func isUserMessage(entry HistoryEntry) bool {
	message, ok := entry.(*MessageHistoryEntry)
	return ok && message.Payload.Role == "user"
}

func indexOf(values []string, value string) int {
	for i, v := range values {
		if v == value {
			return i
		}
	}
	return -1
}

// Harness tool history (Python harness_tool_history.py).

// The tool names the saved history and the model use (Python harness_tool_history.py).
const (
	HarnessEditToolName               = "file_system.edit"
	SavedHarnessSearchReplaceToolName = "file_system.search_replace"
	PublicEditToolName                = "search_replace"
	ModelEditToolName                 = "edit"
)

var publicToolNameByHarnessName = map[string]string{
	"file_system.bash":                "bash",
	"file_system.read_file":           "read_file",
	HarnessEditToolName:               PublicEditToolName,
	SavedHarnessSearchReplaceToolName: PublicEditToolName,
	"file_system.write_file":          "write_file",
}

var modelToolNameBySavedName = map[string]string{
	PublicEditToolName:                ModelEditToolName,
	SavedHarnessSearchReplaceToolName: ModelEditToolName,
	"skill.read":                      "skill",
}

// PublicToolName maps a Harness tool name to the name the saved history shows (Python public_tool_name).
func PublicToolName(harnessName string) string {
	if name, ok := publicToolNameByHarnessName[harnessName]; ok {
		return name
	}
	return harnessName
}

// PublicToolInput gives the Harness edit call the legacy search_replace input shape (Python public_tool_input).
func PublicToolInput(harnessName string, arguments any) any {
	if harnessName != HarnessEditToolName {
		return arguments
	}
	args, ok := arguments.(map[string]any)
	if !ok {
		return arguments
	}
	return map[string]any{
		"file_path": args["file_path"],
		"content":   []any{map[string]any{"old_str": args["old_string"], "new_str": args["new_string"]}},
	}
}

// ModelToolName maps a saved tool name to the name the model calls (Python model_tool_name).
func ModelToolName(savedName string) string {
	if name, ok := modelToolNameBySavedName[savedName]; ok {
		return name
	}
	if i := strings.LastIndex(savedName, "."); i >= 0 {
		return savedName[i+1:]
	}
	return savedName
}

var providerToolNameCharacters = regexp.MustCompile(`[^A-Za-z0-9_-]`)

// ProviderToolName is the tool name as a provider accepts it (Python harness_history._model_tool_name).
func ProviderToolName(savedName string) string {
	name := providerToolNameCharacters.ReplaceAllString(ModelToolName(savedName), "_")
	if name == "" {
		return "tool"
	}
	return name
}

// ProviderToolCallID is the tool call id as a provider accepts it: 9 alphanumeric characters, else a stable digest
// (Python harness_history._provider_tool_call_id).
func ProviderToolCallID(savedID string) string {
	if len(savedID) == toolCallIDLength && isAlphanumeric(savedID) {
		return savedID
	}
	sum := sha256Sum(savedID)
	return sum[:toolCallIDLength]
}

func isAlphanumeric(value string) bool {
	for i := 0; i < len(value); i++ {
		c := value[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) {
			return false
		}
	}
	return true
}

// MessageBlocks returns the Update's message blocks, or nil for context only.
func (in *SendMessageInput) MessageBlocks() []map[string]any { return in.Message }
func (in *StartTurnInput) MessageBlocks() []map[string]any   { return in.Message }
func (in *SteerTurnInput) MessageBlocks() []map[string]any   { return in.Message }

// ContextMessageBlocks returns the Update's context messages.
func (in *SendMessageInput) ContextMessageBlocks() []map[string]any { return in.ContextMessages }
func (in *StartTurnInput) ContextMessageBlocks() []map[string]any   { return in.ContextMessages }
func (in *SteerTurnInput) ContextMessageBlocks() []map[string]any   { return in.ContextMessages }

// SourceName returns the surface that sent the Update.
func (in *SendMessageInput) SourceName() string { return in.Source }
func (in *StartTurnInput) SourceName() string   { return in.Source }
func (in *SteerTurnInput) SourceName() string   { return in.Source }

// TurnOutputType returns the format of the Turn the message starts, or nil.
func (in *SendMessageInput) TurnOutputType() map[string]any { return in.OutputType }
func (in *StartTurnInput) TurnOutputType() map[string]any   { return in.OutputType }
func (in *SteerTurnInput) TurnOutputType() map[string]any   { return nil }
