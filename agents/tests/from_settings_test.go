package tests

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/agentsinternal"
)

func TestNewFromSettingsBuildsTheAgentTheSettingsDescribe(t *testing.T) {
	var settings agents.AgentSettings
	require.NoError(t, json.Unmarshal([]byte(`{
		"model": "mistral-large-4",
		"instructions": "Be brief",
		"keyed_instructions": {"repo": "Repository: acme/web."},
		"max_iterations": 7,
		"temperature": 0.2,
		"permission_mode": "ask",
		"tool_errors": "show",
		"environment": {"kind": "mistral", "region": "eu-west-1", "access": "files"},
		"connectors": [{"kind": "connector", "connector_name": "github", "run_as": "auto"}],
		"mcps": {"docs": {"url": "https://mcp.example.com/mcp"}},
		"skills": [{"kind": "registry_skill", "id": "3f2504e0-4f89-41d3-9a0c-0305e82c3301", "version": 2}]
	}`), &settings))

	agent, err := agents.NewFromSettings(settings)
	require.NoError(t, err)

	assert.Equal(t, "mistral-large-4", agent.Model())
	require.NotNil(t, agent.Instructions())
	assert.Equal(t, "Be brief", *agent.Instructions())
	require.NotNil(t, agent.MaxIterations())
	assert.Equal(t, 7, *agent.MaxIterations())
	require.NotNil(t, agent.Temperature())
	assert.Equal(t, 0.2, *agent.Temperature())
	assert.Equal(t, agents.PermissionModeAsk, agent.PermissionMode())
	assert.Equal(t, agents.ToolErrorsShow, agent.ToolErrors())
	assert.IsType(t, &agents.MistralSandbox{}, agent.Environment())
	assert.Len(t, agent.Connectors(), 1)
	assert.Len(t, agent.MCPs(), 1)
	assert.Len(t, agent.Skills(), 1)
	_, err = agentsinternal.CompileHarness(agent)
	require.NoError(t, err)
}

func TestNewFromSettingsRefusesWhatItCannotRun(t *testing.T) {
	var settings agents.AgentSettings
	require.NoError(t, json.Unmarshal([]byte(`{"model": "mistral-large-4", "environment": {"kind": "local_docker"}}`), &settings))
	_, err := agents.NewFromSettings(settings)
	require.Error(t, err)
	assert.ErrorIs(t, err, agents.ErrSdk)

	_, err = agents.NewFromSettings(agents.AgentSettings{})
	require.Error(t, err)
	assert.ErrorIs(t, err, agents.ErrSdk)
}
