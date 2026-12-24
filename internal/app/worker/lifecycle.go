package worker

import (
	"encoding/json"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// This file mirrors Python mistralai.vibe_agents.sdk.app.worker.lifecycle: the product rows a Session publishes
// outside its canonical Harness history, and the projection of Harness events onto the legacy Task Protocol.

// publicFinalMessage is what a Session that ended says to the people of its channel (Python public_final_message).
func publicFinalMessage(reason string, endCause *string) string {
	if endCause != nil && *endCause == sessionworkflow.LimitLifetime {
		return "This session ended after reaching its maximum duration. Feel free to start a new one!"
	}
	if endCause != nil && *endCause == sessionworkflow.LimitIdle {
		return "This session ended after being inactive."
	}
	switch reason {
	case sessionworkflow.TerminationStopped:
		return "This session has ended. Feel free to start a new one!"
	case sessionworkflow.TerminationFailed:
		return "This session failed. Please start a new one."
	}
	return "This session completed."
}

// sessionInitializedEntry is the row a legacy-protocol Session publishes when it opens (Python
// emit_session_started's SessionInitializedStatePayload).
func sessionInitializedEntry(params sessionworkflow.SessionWorkflowStartInput) *sessionworkflow.StateHistoryEntry {
	if params.SessionProtocol != nil && *params.SessionProtocol == "session_v1" {
		return nil
	}
	var source *string
	if message, ok := params.InitialCommand.(*sessionworkflow.MessageCommand); ok {
		source = &message.Source
	} else if event, ok := params.InitialCommand.(*sessionworkflow.IntegrationEventCommand); ok {
		source = &event.Source
	}
	return sessionworkflow.NewStateHistoryEntry("", nil, sessionworkflow.StateHistoryEntryPayload{
		Type: sessionworkflow.StateSessionInitialized,
		Content: sessionworkflow.SessionInitializedStateContent{ApplicationID: params.ApplicationID,
			ApplicationName: params.ApplicationName, AgentID: params.AgentID, AgentName: params.AgentName, Source: source},
	})
}

// waitingStatusEntry is the row an idle Session publishes (Python _emit_legacy_waiting_status).
func waitingStatusEntry(reason string) *sessionworkflow.StateHistoryEntry {
	return sessionworkflow.NewStateHistoryEntry("", nil, sessionworkflow.StateHistoryEntryPayload{
		Type:    sessionworkflow.StateWorkflowStatus,
		Content: map[string]any{"status": "waiting_for_input", "reason": reason},
	})
}

// runningStatusEntry is the row a Session publishes when a Turn starts (Python project_session_event).
func runningStatusEntry() *sessionworkflow.StateHistoryEntry {
	return sessionworkflow.NewStateHistoryEntry("", nil, sessionworkflow.StateHistoryEntryPayload{
		Type: sessionworkflow.StateWorkflowStatus, Content: map[string]any{"status": "running"},
	})
}

// messageHistoryEntry is the user row of a message command (Python build_message_history_entry).
func messageHistoryEntry(command *sessionworkflow.MessageCommand, turnID string) *sessionworkflow.MessageHistoryEntry {
	annotations := sessionworkflow.AnnotationsForContext(command.Context)
	if turnID != "" {
		annotations[sessionworkflow.HarnessTurnIDAnnotation] = turnID
	}
	id := ""
	if command.CommandID != nil {
		id = *command.CommandID
	}
	return sessionworkflow.NewMessageHistoryEntry(id, annotations, sessionworkflow.MessageHistoryEntryPayload{
		Role: "user", Content: messageContentBlocks(command), Meta: map[string]any{"source": command.Source}})
}

// messageContentBlocks maps a command's parts onto Task Protocol content blocks (Python message_content).
func messageContentBlocks(command *sessionworkflow.MessageCommand) []sessionworkflow.MessageContentBlock {
	var blocks []sessionworkflow.MessageContentBlock
	for _, part := range command.Message.Parts {
		switch p := part.(type) {
		case *sessionworkflow.MessagePartText:
			blocks = append(blocks, &sessionworkflow.MessageTextContentBlock{Type: "text", Text: p.Text})
		case *sessionworkflow.MessagePartImage:
			blocks = append(blocks, &sessionworkflow.MessageImageContentBlock{Type: "image", ImageURL: p.ImageURL})
		case *sessionworkflow.MessagePartResourceLink:
			blocks = append(blocks, &sessionworkflow.MessageResourceLinkContentBlock{Type: "resource_link", URI: p.URI,
				Name: p.Name, MimeType: p.MimeType, Annotations: p.Annotations})
		case *sessionworkflow.MessagePartForm:
			encoded, _ := json.Marshal(p)
			blocks = append(blocks, &sessionworkflow.MessageTextContentBlock{Type: "text", Text: string(encoded)})
		}
	}
	return blocks
}

// commandOutcomeEntry is the legacy row of a command's outcome (Python emit_command_outcome).
func commandOutcomeEntry(commandID, outcome string, turnID *string, reason *string) *sessionworkflow.StateHistoryEntry {
	content := map[string]any{"commandId": commandID, "outcome": outcome, "turnId": turnID, "reason": reason}
	return sessionworkflow.NewStateHistoryEntry("", nil, sessionworkflow.StateHistoryEntryPayload{
		Type: sessionworkflow.HarnessCommandOutcomeState, Content: content})
}

// harnessEntryToHistory maps one Harness history entry onto the Task Protocol (Python _history_entry_to_legacy_task_protocol).
func harnessEntryToHistory(entry harness.Entry) sessionworkflow.HistoryEntry {
	annotations := map[string]any{}
	if entry.TurnID != nil {
		annotations[sessionworkflow.HarnessTurnIDAnnotation] = *entry.TurnID
	}
	switch entry.Type {
	case harness.EntryToolCall:
		annotations[sessionworkflow.HarnessToolKindAnnotation] = entry.Kind
		return sessionworkflow.NewTaskCallHistoryEntry(annotations, sessionworkflow.TaskCallHistoryEntryPayload{
			Type: "child_task", ID: entry.ToolCallID, Name: deref(entry.Name), Input: rawOrValue(entry.Arguments)})
	case harness.EntryToolResult:
		status := "completed"
		var errMessage *string
		if entry.Error != nil {
			status = "failed"
			errMessage = &entry.Error.Message
		}
		return sessionworkflow.NewTaskResultHistoryEntry(annotations, sessionworkflow.TaskResultHistoryEntryPayload{
			ID: entry.ToolCallID, Name: deref(entry.Name), State: &sessionworkflow.TaskStatePayload{ID: entry.ToolCallID,
				Output: &sessionworkflow.TaskOutputPayload{Status: status, Value: contentValue(entry.Content), Error: errMessage}}})
	default:
		role := entry.Role
		if role == "" {
			role = "user"
		}
		var channel *string
		if entry.Kind == "reasoning" {
			channel = ptr("thinking")
		}
		return sessionworkflow.NewMessageHistoryEntry(entry.ID, annotations, sessionworkflow.MessageHistoryEntryPayload{
			Role: role, Content: contentBlocks(entry.Content), Channel: channel})
	}
}

func contentBlocks(content harness.Content) []sessionworkflow.MessageContentBlock {
	var blocks []sessionworkflow.MessageContentBlock
	for _, block := range content {
		view := harness.ViewOf(block)
		switch {
		case view.Text != nil:
			blocks = append(blocks, &sessionworkflow.MessageTextContentBlock{Type: "text", Text: *view.Text})
		case view.Type == "image":
			blocks = append(blocks, &sessionworkflow.MessageImageContentBlock{Type: "image", ImageURL: view.URI})
		default:
			var raw map[string]any
			_ = json.Unmarshal(block, &raw)
			blocks = append(blocks, sessionworkflow.RawContentBlock(raw))
		}
	}
	return blocks
}

func contentValue(content harness.Content) any {
	if len(content) == 0 {
		return nil
	}
	if len(content) == 1 {
		if view := harness.ViewOf(content[0]); view.Text != nil {
			return *view.Text
		}
	}
	var values []any
	for _, block := range content {
		var value any
		_ = json.Unmarshal(block, &value)
		values = append(values, value)
	}
	return values
}

func rawOrValue(raw json.RawMessage) any {
	if len(raw) == 0 {
		return map[string]any{}
	}
	var value any
	if err := json.Unmarshal(raw, &value); err != nil {
		return map[string]any{}
	}
	return value
}

func ptr(value string) *string { return &value }

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
