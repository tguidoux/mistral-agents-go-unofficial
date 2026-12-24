package tests

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
)

func TestContentBlocksRoundTrip(t *testing.T) {
	data := `[
		{"type":"text","text":"hi","annotations":{"audience":["user"],"priority":0.5}},
		{"type":"image","uri":"https://x/y.png","mediaType":"image/png","altText":"y"},
		{"type":"resource_link","uri":"file:///a","name":"a","size":3},
		{"type":"embedded_resource","uri":"file:///b","text":"body"},
		{"type":"hologram","uri":"x","depth":3}
	]`
	var blocks agents.ContentBlocks
	require.NoError(t, json.Unmarshal([]byte(data), &blocks))
	require.Len(t, blocks, 5)
	assert.Equal(t, "hi", blocks[0].(agents.TextContentBlock).Text)
	assert.Equal(t, "y", *blocks[1].(agents.ImageContentBlock).AltText)
	unknown, ok := blocks[4].(agents.UnknownContentBlock)
	require.True(t, ok)
	assert.Equal(t, "hologram", unknown.Type)
	assert.Equal(t, "hologram", blocks[4].BlockType())

	encoded, err := json.Marshal(blocks)
	require.NoError(t, err)
	assert.JSONEq(t, data, string(encoded))
	assert.Equal(t, "hi", blocks.Text())

	_, err = agents.DecodeContentBlock([]byte(`{"type":"embedded_resource","uri":"x"}`))
	assert.EqualError(t, err, "Embedded resources require exactly one of text or blob")
}

func TestCheckUserContent(t *testing.T) {
	_, err := agents.CheckUserContent([]agents.ContentBlock{agents.TextBlock("  ")})
	assert.Equal(t, "Turn messages must contain at least one content block", sdkMessage(t, err))

	_, err = agents.CheckUserContent([]agents.ContentBlock{agents.AudioContentBlock{URI: "data:audio/wav;base64,AA=="}})
	var unsupported *agents.UnsupportedAgentFeatureError
	require.ErrorAs(t, err, &unsupported)
	assert.Equal(t, "audio content is not supported yet", unsupported.Reason)

	blocks, err := agents.CheckUserContent([]agents.ContentBlock{agents.TextContentBlock{Text: "hi",
		BlockMeta: agents.BlockMeta{Annotations: &agents.ContentAnnotations{Audience: []string{"robots"}}}}})
	require.NoError(t, err)
	assert.Nil(t, blocks[0].(agents.TextContentBlock).Annotations)

	image, err := agents.ImageFromBytes([]byte("\x89PNG\r\n\x1a\nrest"), "", "logo")
	require.NoError(t, err)
	assert.Equal(t, "image/png", *image.MediaType)
	assert.Contains(t, image.URI, "data:image/png;base64,")
}

func TestTurnStatesRoundTrip(t *testing.T) {
	cases := map[string]string{
		"running":   `{"type":"running","session_id":"s","turn_id":"t","cursor":"c","text":null}`,
		"completed": `{"type":"completed","session_id":"s","turn_id":"t","cursor":"c","text":"done","output":{"items":["a"]},"stop_reason":"iteration_limit","tool_calls":[{"name":"client.x","arguments":{"a":1}}]}`,
		"failed":    `{"type":"failed","session_id":"s","turn_id":"t","cursor":"c","text":null,"error":{"message":"boom","code":"oops","retryable":false}}`,
		"unknown":   `{"type":"paused","session_id":"s","turn_id":"t","cursor":"c","text":null,"until":"later"}`,
		"blocked": `{"type":"blocked","session_id":"s","turn_id":"t","cursor":"c","text":null,"callbacks":[
			{"id":"a","session_id":"s","turn_id":"t","kind":"approval","title":"Refund?","request":{"tool":{"id":"client.refund","name":"refund","kind":"client","annotations":{"readOnlyHint":false,"destructiveHint":true,"idempotentHint":false,"openWorldHint":true}},"title":"Refund","input":{"amount":3}}},
			{"id":"b","session_id":"s","turn_id":"t","kind":"sign_in","title":null,"requests":[{"source":"connector","id":"gmail","name":"Gmail","mode":"connect"}]},
			{"id":"c","session_id":"s","turn_id":"t","kind":"client_tool","title":null,"call":{"name":"client.lookup","arguments":{"id":"1"}}},
			{"id":"d","session_id":"s","turn_id":"t","kind":"user_input","title":null,"question":"?"}
		]}`,
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			state, err := agents.DecodeTurnState([]byte(data))
			require.NoError(t, err)
			assert.Equal(t, "s", state.Record().SessionID)
			encoded, err := json.Marshal(state)
			require.NoError(t, err)
			assert.JSONEq(t, data, string(encoded))
		})
	}

	state, _ := agents.DecodeTurnState([]byte(cases["completed"]))
	completed := state.(agents.Completed)
	type Answer struct {
		Items []string `json:"items"`
	}
	answer, err := agents.CompletedOutput[Answer](completed)
	require.NoError(t, err)
	assert.Equal(t, []string{"a"}, answer.Items)
	assert.Equal(t, agents.StopIterationLimit, *completed.StopReason)

	blocked, _ := agents.DecodeTurnState([]byte(cases["blocked"]))
	callbacks := blocked.(agents.Blocked).Callbacks
	require.Len(t, callbacks, 4)
	assert.IsType(t, agents.OpenApproval{}, callbacks[0])
	assert.IsType(t, agents.OpenSignIn{}, callbacks[1])
	assert.IsType(t, agents.OpenClientToolCall{}, callbacks[2])
	assert.Equal(t, "user_input", callbacks[3].(agents.UnknownOpenCallback).Kind)

	unknown, _ := agents.DecodeTurnState([]byte(cases["unknown"]))
	assert.Equal(t, "paused", unknown.(agents.UnknownOutcome).Outcome)
}

func TestEventsRoundTrip(t *testing.T) {
	cases := []string{
		`{"type":"turn_started","id":"1","session_id":"s","turn_id":"t"}`,
		`{"type":"turn_ended","id":"2","session_id":"s","turn_id":"t","state":{"type":"interrupted","session_id":"s","turn_id":"t","cursor":"2","text":null,"cause":"user"}}`,
		`{"type":"callback_resolved","id":"3","session_id":"s","turn_id":"t","callback_id":"cb"}`,
		`{"type":"notice","id":"4","session_id":"s","turn_id":null,"message":"hello","level":"info","source":null}`,
		`{"type":"entry_added","id":"5","session_id":"s","turn_id":"t","entry":{"type":"message","id":"e","turn_id":"t","role":"assistant","content":[{"type":"text","text":"hi"}]}}`,
		`{"type":"entry_completed","id":"6","session_id":"s","turn_id":"t","entry":{"type":"message","id":"e","turn_id":null,"role":"context","content":[],"kind":"input","source":null}}`,
		`{"type":"entry_added","id":"7","session_id":"s","turn_id":"t","entry":{"type":"tool_result","id":"r","turn_id":"t","tool_call_id":"c","name":null,"content":[],"is_error":true}}`,
		`{"type":"entry_added","id":"8","session_id":"s","turn_id":"t","entry":{"type":"plan","id":"p","turn_id":"t","steps":[]}}`,
		`{"type":"text_delta","id":"9","session_id":"s","turn_id":"t","entry_id":"e","text":"h"}`,
		`{"type":"tool_call_arguments_delta","id":"10","session_id":"s","turn_id":"t","entry_id":"e","json":"{"}`,
		`{"type":"turn_updated","id":"11","session_id":"s","turn_id":"t","status":"blocked"}`,
		`{"type":"session_updated","id":"12","session_id":"s","turn_id":null,"status":"waiting","title":"T","archived":false}`,
		`{"type":"artifact_created","id":"13","session_id":"s","turn_id":null,"name":"a.txt"}`,
	}
	for _, data := range cases {
		event, err := agents.DecodeEvent([]byte(data))
		require.NoError(t, err, data)
		encoded, err := json.Marshal(event)
		require.NoError(t, err)
		assert.JSONEq(t, data, string(encoded))
	}

	event, _ := agents.DecodeEvent([]byte(cases[5]))
	context := event.(agents.EntryCompleted).Entry.(agents.ContextMessage)
	assert.Equal(t, "input", context.Kind)
	event, _ = agents.DecodeEvent([]byte(cases[7]))
	assert.Equal(t, "plan", event.(agents.EntryAdded).Entry.(agents.UnknownEntry).Type)
	event, _ = agents.DecodeEvent([]byte(cases[12]))
	assert.Equal(t, "artifact_created", event.EventType())
	assert.IsType(t, agents.UnknownEvent{}, event)
}

func TestTerminationsAndSessionInfo(t *testing.T) {
	data := `{"id":"s","parent_id":null,"root_id":"s","title":null,"status":"terminated","created_at":"2026-01-01T00:00:00Z","updated_at":"2026-01-01T00:00:01Z","archived_at":null,"termination":{"outcome":"expired","after":"1h"}}`
	var info agents.SessionInfo
	require.NoError(t, json.Unmarshal([]byte(data), &info))
	unknown, ok := info.Termination.(agents.UnknownTermination)
	require.True(t, ok)
	assert.Equal(t, "expired", unknown.Outcome)
	encoded, err := json.Marshal(info)
	require.NoError(t, err)
	assert.JSONEq(t, data, string(encoded))

	termination, err := agents.DecodeTermination([]byte(`{"outcome":"failed","error":{"message":"x","retryable":true}}`))
	require.NoError(t, err)
	assert.True(t, termination.(agents.FailedTermination).Error.Retryable)
}

func TestApprovalAndSignInAnswers(t *testing.T) {
	encoded, err := json.Marshal(agents.AllowApproval{})
	require.NoError(t, err)
	assert.JSONEq(t, `{"decision":"allow","scope":"once"}`, string(encoded))
	answer, err := agents.DecodeApprovalAnswer([]byte(`{"decision":"deny","reason":"no"}`))
	require.NoError(t, err)
	assert.Equal(t, "no", *answer.(agents.DenyApproval).Reason)
	blank := " "
	assert.Equal(t, "A deny reason must not be blank; leave it out to deny without one.",
		sdkMessage(t, agents.DenyApproval{Reason: &blank}.Validate()))

	_, err = agents.NewSignInAnswer([]string{"gmail"}, []string{"gmail"})
	assert.Equal(t, "A sign-in answer has each source in one list at most, not ['gmail'] in both", sdkMessage(t, err))
	signIn, err := agents.NewSignInAnswer([]string{"gmail"}, nil)
	require.NoError(t, err)
	err = signIn.CheckAnswers("cb", []agents.SignInRequest{{ID: "gmail"}, {ID: "slack"}})
	assert.Equal(t, "Sign-in cb asks for ['gmail', 'slack']: the answer leaves out ['slack']; name each source in "+
		"connected or denied", sdkMessage(t, err))
}

func TestHistoryImportEntries(t *testing.T) {
	entries := []agents.HistoryImportEntry{
		agents.HistoryImportMessage{Role: "user", Content: agents.UserText("hi")},
		agents.HistoryImportToolCall{ToolCallID: "c", Name: "client.x", Arguments: json.RawMessage(`{}`)},
	}
	encoded, err := json.Marshal(entries)
	require.NoError(t, err)
	assert.JSONEq(t, `[{"type":"message","role":"user","content":[{"type":"text","text":"hi"}]},
		{"type":"tool_call","toolCallId":"c","name":"client.x","arguments":{}}]`, string(encoded))

	_, err = agents.DecodeHistoryImportEntry([]byte(`{"type":"tool_result","toolCallId":"c","result":1,"error":{"message":"x","retryable":false}}`))
	assert.Equal(t, "Imported tool results cannot contain both result and error", sdkMessage(t, err))
}

func TestSettingsRoundTripWithUnknownKinds(t *testing.T) {
	data := `{
		"model": "mistral-medium-latest",
		"permission_mode": "auto",
		"environment": {"kind": "mistral", "network": {"mode": "all", "hosts": []}, "header_bindings": [
			{"kind": "git_provider", "provider": "github", "host": "github.com", "resources": "all"},
			{"kind": "quantum_tunnel", "x": 1}
		]},
		"connectors": [{"connector_name": "gmail"}, {"kind": "all_connectors", "exclude": ["slack"]}, {"kind": "smoke_signal"}],
		"skills": [{"kind": "registry_skill", "id": "0e9e4d3b-77c8-4a3d-9a5e-1e1b3f0c6b11"}, {"kind": "telepathy"}]
	}`
	var settings agents.AgentSettings
	require.NoError(t, json.Unmarshal([]byte(data), &settings))
	require.NoError(t, settings.Validate())
	mistral := settings.Environment.(*agents.MistralSandboxSettings)
	assert.True(t, mistral.HeaderBindings[0].(*agents.SessionGitProviderIntegration).AllResources)
	assert.Equal(t, "quantum_tunnel", mistral.HeaderBindings[1].BindingKind())
	assert.True(t, settings.Connectors[0].(*agents.ConnectorSettings).AutoAuth)
	assert.Equal(t, "smoke_signal", settings.Connectors[2].ConnectorKind())
	assert.Equal(t, "telepathy", settings.Skills[1].SkillKind())

	encoded, err := json.Marshal(settings)
	require.NoError(t, err)
	var again agents.AgentSettings
	require.NoError(t, json.Unmarshal(encoded, &again))
	reencoded, err := json.Marshal(again)
	require.NoError(t, err)
	assert.JSONEq(t, string(encoded), string(reencoded))

	var unknownEnv agents.AgentSettings
	require.NoError(t, json.Unmarshal([]byte(`{"environment":{"kind":"firecracker","vcpus":2}}`), &unknownEnv))
	assert.Equal(t, "firecracker", unknownEnv.Environment.SandboxKind())
	encoded, err = json.Marshal(unknownEnv)
	require.NoError(t, err)
	assert.JSONEq(t, `{"environment":{"kind":"firecracker","vcpus":2}}`, string(encoded))
}

func TestSettingsValidation(t *testing.T) {
	policy := agents.PermissionPolicy{Default: agents.PermissionAllow}
	ask := agents.PermissionModeAsk
	err := agents.AgentSettings{PermissionMode: &ask, PermissionPolicy: &policy}.Validate()
	assert.Equal(t, "A custom permission policy cannot be combined with permission_mode='ask' or 'deny'",
		sdkMessage(t, err))

	err = agents.AgentSettings{Connectors: agents.ConnectorEntries{&agents.AllConnectorsSettings{AutoAuth: true},
		&agents.AllConnectorsSettings{AutoAuth: true}}}.Validate()
	assert.Equal(t, "connectors holds more than one all_connectors entry", sdkMessage(t, err))

	err = agents.AgentSettings{Skills: agents.SkillEntries{&agents.AllRegistrySkillsSettings{},
		&agents.AllRegistrySkillsSettings{}}}.Validate()
	assert.Equal(t, "skills holds more than one all_registry_skills entry", sdkMessage(t, err))

	var patch agents.AgentSettingsPatch
	err = json.Unmarshal([]byte(`{"model":null,"temperature":null}`), &patch)
	assert.Equal(t, "a patch cannot set null: leave out model, temperature to keep the agent's value",
		sdkMessage(t, err))

	kind := "none"
	ttl := 600
	err = agents.SessionSandboxSettingsPatch{Kind: &kind, TTLSeconds: &ttl}.Validate()
	assert.Equal(t, "a 'none' sandbox has no ttl_seconds", sdkMessage(t, err))

	block := false
	deployment := agents.ConnectorSettings{ConnectorName: "gmail", RunAs: agents.ConnectorRunAsDeployment, AutoAuth: true}
	err = agents.SessionAgentCustomization{SessionAgentSettingsPatch: agents.SessionAgentSettingsPatch{
		Environment: &agents.SessionSandboxSettingsPatch{BlockPrivateIPs: &block},
		Connectors:  agents.ConnectorEntries{&deployment},
	}}.Validate()
	assert.Equal(t, "environment.block_private_ips cannot be turned off by a Session; connector 'gmail' cannot run "+
		"as the deployment in a Session", sdkMessage(t, err))
	assert.Equal(t, "base\n\nmore", agents.SessionAgentCustomization{AdditionalInstructions: "more"}.ApplyInstructions("base"))
}
