package worker

import (
	"encoding/json"
	"errors"
	"time"

	"go.temporal.io/sdk/temporal"
	"go.temporal.io/sdk/workflow"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// Opening what a client sealed for an encrypted Session, in Workflow code (Python open_user_message,
// open_callback_result and open_sealed_text in the Update handlers). The key is the worker's: opening with it is
// deterministic, and a replay opens the same bytes the first run did. A plain Session leaves sealed parts sealed,
// which the Turn then refuses.

// openMessage opens the sealed blocks of a message and its context messages.
func (serve *sessionServe) openMessage(_ workflow.Context, message, contexts []map[string]any) (
	[]map[string]any, []map[string]any, error) {
	key, err := WorkerContentKey(nil)
	if err != nil {
		return nil, nil, err
	}
	opened, err := OpenUserMessage(sessionworkflow.WorkflowUserMessage{Message: message, ContextMessages: contexts}, key,
		serve.sealed)
	if err != nil {
		return nil, nil, err
	}
	return opened.Message, opened.ContextMessages, nil
}

// openCallbackResult opens a sealed callback answer.
func (serve *sessionServe) openCallbackResult(_ workflow.Context, in submitCallbackResultInput) (submitCallbackResultInput, error) {
	key, err := WorkerContentKey(nil)
	if err != nil {
		return in, err
	}
	opened, err := OpenCallbackResult(map[string]any{"callback_id": in.CallbackID, "encrypted": in.Encrypted}, key,
		serve.sealed)
	if err != nil {
		return in, err
	}
	encoded, err := json.Marshal(opened)
	if err != nil {
		return in, err
	}
	var answer submitCallbackResultInput
	if err := json.Unmarshal(encoded, &answer); err != nil {
		return in, err
	}
	if answer.Encrypted != nil {
		return in, errors.New("A sealed answer holds another sealed answer")
	}
	return answer, nil
}

// openSealedText opens sealed instructions.
func (serve *sessionServe) openSealedText(_ workflow.Context, sealed map[string]any) (string, error) {
	key, err := WorkerContentKey(nil)
	if err != nil {
		return "", err
	}
	return OpenSealedText("", sealed, key, serve.sealed)
}

// publishSealedEntry publishes one Harness entry of an encrypted Session as Python's
// EncryptedSessionV1HarnessEventPublisher does: a Session v1 task state whose entry is sealed (seal_v1_entry), its
// type, role, tool call id and name readable, everything else in the EncryptedValue the codec encrypts. A user
// message a command sent is not published (Python _is_command_user_message).
func (serve *sessionServe) publishSealedEntry(ctx workflow.Context, event harness.Event) {
	entry, ok := eventEntry(event)
	if !ok || entry.Type == harness.EntryMessage && entry.Role == "user" {
		return
	}
	status := "generating"
	if event.Type == harness.EventEntryCompleted {
		status = "complete"
	}
	now := workflow.Now(ctx).UnixMilli()
	sealed, err := SealedV1Entry(entry, status, now)
	if err != nil {
		return
	}
	state, err := json.Marshal(map[string]any{"session_id": serve.params.SessionID, "root_session_id": serve.rootSessionID(),
		"entry": sealed})
	if err != nil {
		return
	}
	publishCtx := workflow.WithActivityOptions(ctx, workflow.ActivityOptions{StartToCloseTimeout: time.Minute,
		RetryPolicy: &temporal.RetryPolicy{MaximumAttempts: 3}})
	_ = executeSealable(publishCtx, serve.sealed, activityPublishEvents, PublishEventsRequest{SessionID: serve.params.SessionID,
		TaskType: sessionworkflow.SessionV1EventTaskType, Events: []json.RawMessage{state}}).Get(publishCtx, nil)
}

// rootSessionID is the Session tree's root: the Session itself for a root Session.
func (serve *sessionServe) rootSessionID() string {
	if root, ok := serve.params.ChildSession["root_session_id"].(string); ok && root != "" {
		return root
	}
	return serve.params.SessionID
}

// SealedV1Entry is a Harness entry as Python's seal_v1_entry writes its Session v1 form: the readable metadata, and
// the whole entry wrapped for the codec, which seals it with the worker's key.
func SealedV1Entry(entry harness.Entry, generationStatus string, nowUnixMs int64) (map[string]any, error) {
	plain := map[string]any{"id": entry.ID, "turn_id": entry.TurnID, "generation_status": generationStatus,
		"created_at": nowUnixMs, "updated_at": nowUnixMs, "annotations": map[string]any{}}
	sealed := map[string]any{"id": entry.ID, "turn_id": entry.TurnID, "generation_status": generationStatus,
		"created_at": nowUnixMs, "updated_at": nowUnixMs, "type": "encrypted"}
	if entry.TurnID == nil {
		delete(plain, "turn_id")
		delete(sealed, "turn_id")
	}
	content := []any{}
	for _, block := range entry.Content {
		var value any
		if json.Unmarshal(block, &value) == nil {
			content = append(content, value)
		}
	}
	switch {
	case entry.Type == harness.EntryMessage && entry.Kind == "reasoning":
		plain["type"], sealed["entry_type"] = "reasoning", "reasoning"
		plain["summary"], plain["text"] = []any{}, entry.Content.Text()
	case entry.Type == harness.EntryMessage:
		plain["type"], plain["role"], plain["content"] = "message", entry.Role, content
		sealed["entry_type"], sealed["role"] = "message", entry.Role
	case entry.Type == harness.EntryToolCall:
		var arguments any
		_ = json.Unmarshal(entry.Arguments, &arguments)
		kind := entry.Kind
		if kind == "" {
			kind = "function"
		}
		plain["type"], plain["tool_call_id"], plain["tool_kind"], plain["name"] = "tool_call", entry.ToolCallID, kind, deref(entry.Name)
		plain["arguments"] = arguments
		sealed["entry_type"], sealed["tool_call_id"], sealed["name"] = "tool_call", entry.ToolCallID, deref(entry.Name)
	case entry.Type == harness.EntryToolResult:
		plain["type"], plain["tool_call_id"], plain["content"] = "tool_result", entry.ToolCallID, content
		plain["result"] = contentValue(entry.Content)
		if entry.Name != nil {
			plain["name"], sealed["name"] = *entry.Name, *entry.Name
		}
		if entry.Error != nil {
			plain["error"] = entry.Error
		}
		sealed["entry_type"], sealed["tool_call_id"] = "tool_result", entry.ToolCallID
	case entry.Type == harness.EntryCheckpoint:
		plain["type"], plain["checkpoint_kind"] = "checkpoint", "compaction"
		sealed["entry_type"] = "checkpoint"
	default:
		return nil, errors.New("this entry has no Session v1 form")
	}
	value, err := SealForCodec(plain)
	if err != nil {
		return nil, err
	}
	sealed["encrypted"] = value
	return sealed, nil
}
