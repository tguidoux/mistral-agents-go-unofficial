package tests

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
)

// The start bodies below are compared with what Python 1.2.1 sends for the same start, recorded in
// testdata/start_session.json by testdata/start_session.py.

type repository struct {
	Name   string `json:"name"`
	Branch string `json:"branch,omitempty"`
}

func (repository) InputID() string { return "repository" }

type startOracle struct {
	Raw     string         `json:"raw"`
	Body    map[string]any `json:"body"`
	Error   string         `json:"error"`
	Message string         `json:"message"`
	Sent    int            `json:"sent"`
}

func loadStartOracle(t *testing.T) map[string]startOracle {
	data, err := os.ReadFile("testdata/start_session.json")
	require.NoError(t, err)
	var cases map[string]startOracle
	require.NoError(t, json.Unmarshal(data, &cases))
	return cases
}

func strp(s string) *string { return &s }

func TestStartSessionSendsInputsAndAgentAsPythonDoes(t *testing.T) {
	high := agents.ReasoningEffort("high")
	ttl := 600
	temperature := 0.2
	cases := map[string][]agents.RunOption{
		"inputs_and_agent": {
			agents.WithSessionInputs(map[string]agents.SessionInput{
				"repository": repository{Name: "openaws", Branch: "main"}}),
			agents.WithSessionAgent(agents.SessionAgentCustomization{
				SessionAgentSettingsPatch: agents.SessionAgentSettingsPatch{Model: strp("mistral-medium-latest"),
					ReasoningEffort: &high, Environment: &agents.SessionSandboxSettingsPatch{TTLSeconds: &ttl}},
				AdditionalInstructions: "Answer in French."}),
		},
		"agent_only": {agents.WithSessionAgent(agents.SessionAgentCustomization{
			SessionAgentSettingsPatch: agents.SessionAgentSettingsPatch{Temperature: &temperature}})},
		"inputs_only": {agents.WithSessionInputs(map[string]agents.SessionInput{
			"repository": repository{Name: "openaws", Branch: "dev"}})},
		"empty_agent": {agents.WithSessionAgent(agents.SessionAgentCustomization{})},
	}
	oracle := loadStartOracle(t)
	for name, opts := range cases {
		t.Run(name, func(t *testing.T) {
			c := newControlPlane(t)
			agent, err := agents.LoadFrom(agents.LoadFromOptions{AgentName: "deployed-agent", ServerURL: c.URL,
				APIKey: "k"})
			require.NoError(t, err)
			_, err = agent.StartSession(context.Background(), append(opts, agents.WithIdempotencyKey("k1"))...)
			require.NoError(t, err)
			require.Len(t, c.startBodies, 1)
			want := oracle[name]
			require.NotEmpty(t, want.Raw, "the oracle has case %s", name)
			var got map[string]any
			require.NoError(t, json.Unmarshal(c.startBodies[0], &got))
			assert.Equal(t, want.Body, got)
			// The agent's fields go in Python's order too: additional_instructions last, even empty.
			var wantRaw, gotRaw map[string]json.RawMessage
			require.NoError(t, json.Unmarshal([]byte(want.Raw), &wantRaw))
			require.NoError(t, json.Unmarshal(c.startBodies[0], &gotRaw))
			assert.Equal(t, string(wantRaw["agent"]), string(gotRaw["agent"]))
		})
	}
}

func TestEncryptedStartRefusesClearAgentSettingsAsPythonDoes(t *testing.T) {
	want := loadStartOracle(t)["encrypted_refuses_clear_settings"]
	c := newControlPlane(t)
	client, err := agents.NewClient(agents.ClientOptions{ServerURL: c.URL, APIKey: "k",
		ContentEncryptionKey: strings.Repeat("00", 32)})
	require.NoError(t, err)
	agent, err := agents.LoadFrom(agents.LoadFromOptions{AgentName: "deployed-agent", Client: client})
	require.NoError(t, err)
	temperature, iterations := 0.2, 3
	_, err = agent.StartSession(context.Background(), agents.WithIdempotencyKey("k1"),
		agents.WithSessionAgent(agents.SessionAgentCustomization{SessionAgentSettingsPatch: agents.SessionAgentSettingsPatch{
			Temperature: &temperature, MaxIterations: &iterations, Model: strp("m")}}))
	var sdk *agents.SdkError
	require.ErrorAs(t, err, &sdk)
	assert.Equal(t, want.Message, sdk.Message)
	assert.Equal(t, want.Sent, len(c.startBodies), "the start sends nothing")
}

func TestRemoteStartChecksInputsAndAgentBeforeSending(t *testing.T) {
	c := newControlPlane(t)
	agent, err := agents.LoadFrom(agents.LoadFromOptions{AgentName: "deployed-agent", ServerURL: c.URL, APIKey: "k"})
	require.NoError(t, err)
	ctx := context.Background()
	var sdk *agents.SdkError

	_, err = agent.StartSession(ctx, agents.WithSessionInputs(map[string]agents.SessionInput{
		"repo": repository{Name: "x"}}))
	require.ErrorAs(t, err, &sdk)
	assert.Equal(t, "Session input key 'repo' must equal its value's input_id 'repository'", sdk.Message)

	_, err = agent.StartSession(ctx, agents.WithSessionInputs(map[string]agents.SessionInput{"repository": nil}))
	require.ErrorAs(t, err, &sdk)
	assert.Equal(t, "Session input 'repository' must be an agents.SessionInput instance", sdk.Message)

	_, err = agent.StartSession(ctx, agents.WithSessionAgent(agents.SessionAgentCustomization{
		AdditionalInstructions: strings.Repeat("x", 8001)}))
	require.ErrorAs(t, err, &sdk)
	assert.Contains(t, sdk.Message, "at most 8000 characters")
	assert.Empty(t, c.startBodies)
}
