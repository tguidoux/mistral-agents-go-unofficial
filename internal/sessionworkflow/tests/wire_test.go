package tests

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

func TestCommandIDsMatchPython(t *testing.T) {
	session := "11111111-2222-4333-8444-555555555555"
	assert.Equal(t, "7cff968f-adb3-597e-8270-a3e187300cd4", sessionworkflow.MessageCommandID(session, "abc"))
	assert.Equal(t, "8cc68d19-379f-577b-9f21-617f6349832a", sessionworkflow.InstructionsCommandID(session, "abc"))
	assert.Equal(t, "db919501-e0c5-5f43-9587-47370003facc", sessionworkflow.SDKCommandIDNamespace)
	assert.Equal(t, "3615d58d-d2da-583c-a0c0-40a953eb1479", sessionworkflow.SDKCommandID("turn", "xyz"))
}

func TestInboundEventKey(t *testing.T) {
	assert.Equal(t, "644a14954de0d6182871568d82a6622a", sessionworkflow.InboundEventKey("in", "k"))
	assert.NotEqual(t, sessionworkflow.InboundEventKey("in", "k"), sessionworkflow.InboundEventKey("in", "j"))
}

func TestDecodeSessionWorkflowCommand(t *testing.T) {
	command, err := sessionworkflow.DecodeSessionWorkflowCommand([]byte(`{"type":"message","source":"agents_sdk",
		"message":{"role":"user","parts":[{"type":"text","text":"hi"},{"type":"image","image_url":"https://x/i.png"},
		{"type":"resource_link","uri":"skill://mistral/11111111-2222-4333-8444-555555555555","mimeType":"text/plain"}]}}`))
	require.NoError(t, err)
	message := command.(*sessionworkflow.MessageCommand)
	assert.Equal(t, "agents_sdk", message.Source)
	assert.Len(t, message.Message.Parts, 3)
	assert.Equal(t, "hi", message.Message.Parts[0].(*sessionworkflow.MessagePartText).Text)
	link := message.Message.Parts[2].(*sessionworkflow.MessagePartResourceLink)
	assert.Equal(t, "text/plain", *link.MimeType)

	encoded, err := json.Marshal(message)
	require.NoError(t, err)
	assert.Contains(t, string(encoded), `"type":"message"`)
	assert.Contains(t, string(encoded), `"type":"resource_link"`)
	assert.Contains(t, string(encoded), `"mimeType":"text/plain"`)

	_, err = sessionworkflow.DecodeSessionWorkflowCommand([]byte(`{"type":"other"}`))
	assert.ErrorContains(t, err, `unknown command type "other"`)
}

func TestMessageContextDropsRetiredSource(t *testing.T) {
	var context sessionworkflow.MessageContext
	require.NoError(t, json.Unmarshal([]byte(`{"summary":"s","source":{"type":"teleport"}}`), &context))
	assert.Nil(t, context.Source)
	require.NoError(t, json.Unmarshal([]byte(`{"summary":"s","source":{"type":"mcp_app","apps":[{"toolCallId":"t",
		"toolName":"n","appName":"a","resourceUri":"ui://x"}]}}`), &context))
	require.NotNil(t, context.Source)
	assert.Equal(t, "ui://x", context.Source.Apps[0].ResourceURI)
}

func TestCommandObservabilityDiscardsInvalidTracing(t *testing.T) {
	var metadata sessionworkflow.CommandMetadata
	require.NoError(t, json.Unmarshal([]byte(`{"observability":{"dora_tracing_enabled":true,
		"traceparent":"00-00000000000000000000000000000000-0123456789abcdef-01","tracestate":"ok"}}`), &metadata))
	require.NotNil(t, metadata.Observability)
	assert.Nil(t, metadata.Observability.Traceparent, "an all-zero trace id is dropped")
	require.NotNil(t, metadata.Observability.Tracestate)
	require.NoError(t, json.Unmarshal([]byte(`{"observability":{"dora_tracing_enabled":"not a bool"}}`), &metadata))
	assert.Nil(t, metadata.Observability, "a malformed observability is ignored")
}

func TestValidateImageURL(t *testing.T) {
	_, err := sessionworkflow.ValidateImageURL("data:text/plain;base64,aGk=")
	assert.ErrorContains(t, err, "image data URIs must have the form")
	_, err = sessionworkflow.ValidateImageURL("data:image/png;base64,%%%")
	assert.ErrorContains(t, err, "malformed base64")
	_, err = sessionworkflow.ValidateImageURL("ftp://x/i.png")
	assert.Error(t, err)
	value, err := sessionworkflow.ValidateImageURL("https://x/i.png")
	assert.NoError(t, err)
	assert.Equal(t, "https://x/i.png", value)
}

func TestParseFailureCodeMapsLegacyValues(t *testing.T) {
	code, err := sessionworkflow.ParseSessionWorkflowFailureCode("github_clone_failed")
	require.NoError(t, err)
	assert.Equal(t, sessionworkflow.FailureVCSCloneFailed, code)
	_, err = sessionworkflow.ParseSessionWorkflowFailureCode("nope")
	assert.Error(t, err)
	var output sessionworkflow.SessionWorkflowOutput
	require.NoError(t, json.Unmarshal([]byte(`{"failure_code":"github_diff_apply_failed"}`), &output))
	require.NotNil(t, output.FailureCode)
	assert.Equal(t, sessionworkflow.FailureSandboxSetupFailed, *output.FailureCode)
}

func TestSkillLinks(t *testing.T) {
	id := "11111111-2222-4333-8444-555555555555"
	assert.Equal(t, "skill://mistral/"+id, sessionworkflow.SkillResourceURI(id))
	got, err := sessionworkflow.SkillIDFromURI("skill://mistral/" + id)
	require.NoError(t, err)
	assert.Equal(t, id, got)
	got, err = sessionworkflow.SkillIDFromURI("mistral-skill://" + id)
	require.NoError(t, err)
	assert.Equal(t, id, got)
	got, err = sessionworkflow.SkillIDFromURI("skill://other/" + id)
	require.NoError(t, err)
	assert.Empty(t, got)
	_, err = sessionworkflow.SkillIDFromURI("skill://mistral/not-a-uuid")
	assert.Error(t, err)

	mime := "text/plain"
	_, err = sessionworkflow.SkillIDFromLink("skill://mistral/"+id, &mime)
	assert.ErrorContains(t, err, "must use mimeType")

	legacy := &sessionworkflow.MessagePartResourceLink{URI: "mistral-skill://" + id}
	_, err = sessionworkflow.RequestedSkillFromResourceLink(legacy)
	assert.ErrorContains(t, err, "require annotations")
	legacy.Annotations = map[string]any{sessionworkflow.SkillIDAnnotationKey: id}
	requested, err := sessionworkflow.RequestedSkillFromResourceLink(legacy)
	require.NoError(t, err)
	assert.Equal(t, id, requested.ID)
}

func TestModelConversationReplaysAnsweredQuestionsAndSteers(t *testing.T) {
	question := &sessionworkflow.TaskCallHistoryEntry{Payload: sessionworkflow.TaskCallHistoryEntryPayload{
		Type: "callback", ID: "11111111-2222-4333-8444-555555555555", Name: "ask_user_question", Input: map[string]any{"q": 1}}}
	answer := &sessionworkflow.TaskResultHistoryEntry{Payload: sessionworkflow.TaskResultHistoryEntryPayload{
		ID: "11111111-2222-4333-8444-555555555555", Name: "callback_result",
		State: &sessionworkflow.TaskStatePayload{ID: "11111111-2222-4333-8444-555555555555"}}}
	call := &sessionworkflow.TaskCallHistoryEntry{Payload: sessionworkflow.TaskCallHistoryEntryPayload{
		Type: "child_task", ID: "call-1", Name: "bash"}}
	result := &sessionworkflow.TaskResultHistoryEntry{Payload: sessionworkflow.TaskResultHistoryEntryPayload{
		ID: "call-1", Name: "bash"}}
	user := func(text string) *sessionworkflow.MessageHistoryEntry {
		return &sessionworkflow.MessageHistoryEntry{Payload: sessionworkflow.MessageHistoryEntryPayload{Role: "user",
			Content: []sessionworkflow.MessageContentBlock{&sessionworkflow.MessageTextContentBlock{Type: "text", Text: text}}}}
	}
	assistant := &sessionworkflow.MessageHistoryEntry{Payload: sessionworkflow.MessageHistoryEntryPayload{Role: "assistant"}}

	entries := []sessionworkflow.HistoryEntry{user("first"), question, answer, call, user("steer"), result, assistant}
	conversation := sessionworkflow.ModelConversation(entries)
	// The answered question replays as a tool round; the steer moves after its tool round's result.
	require.Len(t, conversation, 7)
	assert.IsType(t, &sessionworkflow.MessageHistoryEntry{}, conversation[0])
	assert.Equal(t, "111111112", conversation[1].(*sessionworkflow.TaskCallHistoryEntry).Payload.ID)
	assert.Equal(t, "ask_user_question", conversation[2].(*sessionworkflow.TaskResultHistoryEntry).Payload.Name)
	assert.Equal(t, "call-1", conversation[3].(*sessionworkflow.TaskCallHistoryEntry).Payload.ID)
	assert.Equal(t, "call-1", conversation[4].(*sessionworkflow.TaskResultHistoryEntry).Payload.ID)
	assert.Equal(t, "steer", conversation[5].(*sessionworkflow.MessageHistoryEntry).Payload.Content[0].(*sessionworkflow.MessageTextContentBlock).Text)
	assert.Same(t, assistant, conversation[6])

	// An unpaired call and its result are dropped.
	orphan := &sessionworkflow.TaskResultHistoryEntry{Payload: sessionworkflow.TaskResultHistoryEntryPayload{
		ID: "gone", Name: "bash"}}
	assert.Len(t, sessionworkflow.ModelConversation([]sessionworkflow.HistoryEntry{user("a"), orphan}), 1)
}

func TestHistoryEntryRoundTrip(t *testing.T) {
	entry := &sessionworkflow.StateHistoryEntry{Payload: sessionworkflow.StateHistoryEntryPayload{
		Type: sessionworkflow.StateWorkflowStatus, Content: map[string]any{"status": "running"}}}
	encoded, err := sessionworkflow.MarshalHistoryEntry(entry)
	require.NoError(t, err)
	assert.JSONEq(t, `{"type":"state","payload":{"type":"workflow_status","content":{"status":"running"}}}`, string(encoded))
	decoded, err := sessionworkflow.DecodeHistoryEntry(encoded)
	require.NoError(t, err)
	assert.Equal(t, entry, decoded)

	unknown, err := sessionworkflow.DecodeHistoryEntry([]byte(`{"type":"x-new","payload":{"a":1},"extra":true}`))
	require.NoError(t, err)
	assert.Equal(t, "x-new", unknown.(*sessionworkflow.OpenHistoryEntry).Type)
}

func TestSessionOutboundsError(t *testing.T) {
	assert.Equal(t, "", sessionworkflow.SessionOutboundsError(0, nil))
	assert.NotEmpty(t, sessionworkflow.SessionOutboundsError(1, nil))
	assert.NotEmpty(t, sessionworkflow.SessionOutboundsError(11, nil))
	assert.Equal(t, "", sessionworkflow.SessionOutboundsError(5, []string{"a"}))
}

func TestProviderNames(t *testing.T) {
	provider, err := sessionworkflow.ProviderNameForConnectorName(" GitHub_App ")
	require.NoError(t, err)
	assert.Equal(t, "github", provider)
	_, err = sessionworkflow.RequireProviderName("nope")
	assert.ErrorContains(t, err, "valid providers")
	_, err = sessionworkflow.NormalizeProviderName(3)
	assert.Error(t, err)
}
