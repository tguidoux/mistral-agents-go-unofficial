package worker

import (
	"encoding/json"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// This file mirrors Python mistralai.vibe_agents.sdk.app.worker.revival: what a revived run of a root Session
// opens with.
//
// The Agents API starts a root Session's Workflow again under the same Session id when a message reaches a
// Session whose run is gone. The new run has no Runtime state to restore, so it reads the Session's history
// through the read_session_history procedure once, before it opens. Without an answer it opens with no history,
// and tells the user so. Only the conversation comes back: what else the earlier Runtime held, such as a
// configuration written with config/write or instructions changed with upsert_instructions, is not in the
// stored history, so the revived run opens with the agent's authored configuration and start instructions.

// HistoryNotRestored is the notice a revived Session publishes when it lost its earlier conversation (Python
// HISTORY_NOT_RESTORED).
const HistoryNotRestored = "Couldn't restore the earlier conversation. Continuing with your new message, but you may " +
	"need to repeat some context."

// revivedHistory reads the stored history of a revived Session through the control plane (Python revived_run).
// It returns nil when the Session is not revived, when it continues its own earlier run, or when the control
// plane cannot answer: the Session then opens with no history and the user is told.
func (serve *sessionServe) revivedHistory(ctx workflow.Context) []harness.Entry {
	params, state := serve.params, serve.state
	if !params.IsSessionResurrection || state.carried != nil {
		return nil
	}
	var result sessionworkflow.ReadSessionHistoryResult
	serve.callControlPlaneInto(ctx, sessionworkflow.ReadSessionHistoryProcedure,
		sessionworkflow.ReadSessionHistoryRequest{SessionID: params.SessionID}, &result)
	if len(result.Messages) == 0 {
		workflow.GetLogger(ctx).Warn("Could not read the revived Session's history", "session_id", params.SessionID)
		serve.publishHistoryNotRestored(ctx)
		return nil
	}
	workflow.GetLogger(ctx).Info("Revived Session opens with its history", "session_id", params.SessionID,
		"message_count", len(result.Messages), "dropped_entry_count", result.DroppedEntryCount)
	return historyEntries(&result)
}

// publishHistoryNotRestored tells the user the revived Session lost its earlier conversation; best effort.
func (serve *sessionServe) publishHistoryNotRestored(ctx workflow.Context) {
	serve.publish(ctx, sessionworkflow.NewStateHistoryEntry("", nil, sessionworkflow.StateHistoryEntryPayload{
		Type: sessionworkflow.StateAlert, Content: sessionworkflow.AlertStateContent{Variant: "warning",
			Level: "warning", BodyMD: HistoryNotRestored}}))
}

// historyEntries maps the stored messages of a Session's history onto the Harness entries a revived run opens
// with.
func historyEntries(result *sessionworkflow.ReadSessionHistoryResult) []harness.Entry {
	var entries []harness.Entry
	for _, raw := range result.Messages {
		encoded, err := json.Marshal(raw)
		if err != nil {
			continue
		}
		entry, err := sessionworkflow.DecodeHistoryEntry(encoded)
		if err != nil {
			continue
		}
		if mapped := historyEntryToHarness(entry); mapped != nil {
			entries = append(entries, *mapped)
		}
	}
	return entries
}

// historyEntryToHarness maps one stored Task Protocol entry onto a Harness entry, or nil for one the Harness
// cannot replay.
func historyEntryToHarness(entry sessionworkflow.HistoryEntry) *harness.Entry {
	switch typed := entry.(type) {
	case *sessionworkflow.MessageHistoryEntry:
		role := typed.Payload.Role
		if role == "" {
			role = "user"
		}
		return &harness.Entry{ID: typed.ID, Type: harness.EntryMessage, Role: role,
			Content: contentFromBlocks(typed.Payload.Content)}
	case *sessionworkflow.TaskCallHistoryEntry:
		return &harness.Entry{ID: typed.Payload.ID, Type: harness.EntryToolCall, ToolCallID: typed.Payload.ID,
			Name: ptr(typed.Payload.Name), Arguments: valueOrRaw(typed.Payload.Input)}
	case *sessionworkflow.TaskResultHistoryEntry:
		result := &harness.Entry{ID: typed.Payload.ID, Type: harness.EntryToolResult, ToolCallID: typed.Payload.ID,
			Name: ptr(typed.Payload.Name)}
		if state := typed.Payload.State; state != nil && state.Output != nil {
			result.Content = contentFromValue(state.Output.Value)
			if state.Output.Status == "failed" {
				message := "The tool call failed"
				if state.Output.Error != nil {
					message = *state.Output.Error
				}
				result.Error = &harness.ProtocolError{Code: "tool_error", Message: message}
			}
		}
		return result
	}
	return nil
}

// contentFromBlocks maps Task Protocol content blocks onto Harness content.
func contentFromBlocks(blocks []sessionworkflow.MessageContentBlock) harness.Content {
	var content harness.Content
	for _, block := range blocks {
		encoded, _ := json.Marshal(block)
		content = append(content, encoded)
	}
	return content
}

// contentFromValue maps a stored tool output value onto Harness content.
func contentFromValue(value any) harness.Content {
	if value == nil {
		return nil
	}
	if text, ok := value.(string); ok {
		return harness.TextContent(text)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil
	}
	return harness.Content{encoded}
}

func valueOrRaw(value any) json.RawMessage {
	if value == nil {
		return json.RawMessage("{}")
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return json.RawMessage("{}")
	}
	return encoded
}

// callControlPlaneInto calls one control-plane procedure and decodes its answer into out, leaving out untouched
// when the call fails or answers nothing.
func (serve *sessionServe) callControlPlaneInto(ctx workflow.Context, procedure string, request any, out any) {
	encoded, err := json.Marshal(request)
	if err != nil {
		return
	}
	callCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: time.Minute,
		RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 3}})
	var answer json.RawMessage
	if err := executeSealable(callCtx, serve.sealed, activityControlPlane, controlPlaneInput{Procedure: procedure,
		Request: encoded}).Get(callCtx, &answer); err != nil {
		return
	}
	if len(answer) == 0 || string(answer) == "null" {
		return
	}
	_ = json.Unmarshal(answer, out)
}
