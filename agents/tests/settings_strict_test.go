package tests

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
)

func TestSettingsRefuseUnknownFields(t *testing.T) {
	cases := map[string]string{
		"top level":           `{"model":"m","modle":"typo"}`,
		"environment":         `{"environment":{"kind":"mistral","imagee":"x"}}`,
		"none environment":    `{"environment":{"kind":"none","image":"x"}}`,
		"header binding":      `{"environment":{"kind":"mistral","header_bindings":[{"kind":"mistral_api","run_as":"auto","ttl_seconds":60,"x":1}]}}`,
		"git provider":        `{"environment":{"kind":"mistral","header_bindings":[{"kind":"git_provider","provider":"github","host":"github.com","resources":"all","x":1}]}}`,
		"connector":           `{"connectors":[{"kind":"connector","connector_name":"gmail","x":1}]}`,
		"all connectors":      `{"connectors":[{"kind":"all_connectors","x":1}]}`,
		"skill":               `{"skills":[{"kind":"local_skill_bundle","directory":"skills/a","x":1}]}`,
		"mcp":                 `{"mcps":{"a":{"url":"https://x","x":1}}}`,
		"builtins":            `{"builtins":{"skill":true}}`,
		"programmatic config": `{"builtins":{"programmatic_tool_calling":{"sleep":true,"x":1}}}`,
		"permission policy":   `{"permission_policy":{"default":"allow","rules":[],"x":1}}`,
	}
	for name, data := range cases {
		t.Run(name, func(t *testing.T) {
			var settings agents.AgentSettings
			err := json.Unmarshal([]byte(data), &settings)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "Extra inputs are not permitted")
		})
	}
}

func TestBashTimeoutIgnoresExtraFieldsAsPythonDoes(t *testing.T) {
	var settings agents.AgentSettings
	require.NoError(t, json.Unmarshal([]byte(`{"bash_timeout":{"default_seconds":1,"max_seconds":2,"x":1}}`),
		&settings))
	assert.Equal(t, int64(2), settings.BashTimeout.MaxSeconds)
}

func TestSettingsKeepUnknownKinds(t *testing.T) {
	data := `{"environment":{"kind":"firecracker","vcpus":2},"connectors":[{"kind":"mcp_gateway","x":1}],` +
		`"skills":[{"kind":"skill_pack","y":2}]}`
	var settings agents.AgentSettings
	require.NoError(t, json.Unmarshal([]byte(data), &settings))
	encoded, err := json.Marshal(settings)
	require.NoError(t, err)
	assert.JSONEq(t, data, string(encoded))
}

func TestPatchesRefuseUnknownFields(t *testing.T) {
	var patch agents.AgentSettingsPatch
	err := json.Unmarshal([]byte(`{"model":"m","x":1}`), &patch)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "x: Extra inputs are not permitted")
	err = json.Unmarshal([]byte(`{"environment":{"kind":"mistral","x":1}}`), &patch)
	require.Error(t, err)
	require.NoError(t, json.Unmarshal([]byte(`{"environment":{"kind":"firecracker","x":1}}`), &patch))

	var session agents.SessionAgentSettingsPatch
	err = json.Unmarshal([]byte(`{"provider":"openai"}`), &session)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "provider: Extra inputs are not permitted")
}

func TestSessionRefusedSettings(t *testing.T) {
	data := `{"provider":"openai","permission_mode":"ask","permission_policy":{"default":"allow"},` +
		`"tool_errors":"show","mcps":{},"environment":{"image":"x","privileged":true,` +
		`"header_bindings":[{"kind":"header_binding"},{"kind":"mistral_api"}]}}`
	assert.Equal(t, []string{
		"permission_mode is set by the agent's code, not by a Session",
		"permission_policy is set by the agent's code, not by a Session",
		"provider is set by the agent's code, not by a Session",
		"tool_errors is set by the agent's code, not by a Session",
		"mcps cannot be changed by a Session yet",
		"environment.image is set by the agent's code, not by a Session",
		"environment.privileged is set by the agent's code, not by a Session",
		"environment.header_bindings: a header_binding binds a secret, which only the agent's code does",
	}, agents.SessionRefusedSettings([]byte(data)))
	assert.Empty(t, agents.SessionRefusedSettings([]byte(`{"environment":{"kind":"firecracker","image":"x"}}`)))
	assert.Empty(t, agents.SessionRefusedSettings([]byte(`{"model":"m"}`)))
}

func TestSessionAgentCustomizationDecoding(t *testing.T) {
	var customization agents.SessionAgentCustomization
	err := json.Unmarshal([]byte(`{"model":"m","provider":"openai","tool_errors":"show"}`), &customization)
	assert.Equal(t, "provider is set by the agent's code, not by a Session; tool_errors is set by the agent's "+
		"code, not by a Session", sdkMessage(t, err))

	require.NoError(t, json.Unmarshal([]byte(`{"model":"m","additional_instructions":"more"}`), &customization))
	assert.Equal(t, "m", *customization.Model)
	assert.Equal(t, "more", customization.AdditionalInstructions)

	err = json.Unmarshal([]byte(`{"model":"m","x":1}`), &customization)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "x: Extra inputs are not permitted")
}

func TestKeyedInstructionsKeepTheDocumentOrder(t *testing.T) {
	data := `{"model":"m","keyed_instructions":{"zeta":"first","alpha":"second","mid":"third"}}`
	var settings agents.AgentSettings
	require.NoError(t, json.Unmarshal([]byte(data), &settings))
	assert.Equal(t, agents.KeyedInstructions{{Key: "zeta", Content: "first"}, {Key: "alpha", Content: "second"},
		{Key: "mid", Content: "third"}}, settings.KeyedInstructions)
	encoded, err := json.Marshal(settings)
	require.NoError(t, err)
	assert.Equal(t, data, string(encoded))

	agent, err := agents.NewFromSettings(settings)
	require.NoError(t, err)
	_, order := agent.KeyedInstructions()
	assert.Equal(t, []string{"zeta", "alpha", "mid"}, order)

	deploy := agents.DeployConfigurationOf(agent)
	encoded, err = json.Marshal(deploy.HarnessConfig.KeyedInstructions)
	require.NoError(t, err)
	assert.Equal(t, `{"zeta":"first","alpha":"second","mid":"third"}`, string(encoded))
}

func TestKeyedInstructionsDuplicateKeyKeepsItsFirstPlace(t *testing.T) {
	var keyed agents.KeyedInstructions
	require.NoError(t, json.Unmarshal([]byte(`{"b":"1","a":"2","b":"3"}`), &keyed))
	assert.Equal(t, agents.KeyedInstructions{{Key: "b", Content: "3"}, {Key: "a", Content: "2"}}, keyed)
	require.Error(t, json.Unmarshal([]byte(`["a"]`), &keyed))
}

func TestWithKeyedInstructionsKeepsTheGivenOrder(t *testing.T) {
	agent, err := agents.New("m", agents.WithKeyedInstructions(agents.KeyedInstructions{{Key: "b", Content: "x"},
		{Key: "a", Content: "y"}}))
	require.NoError(t, err)
	_, order := agent.KeyedInstructions()
	assert.Equal(t, []string{"b", "a"}, order)
}
