package tests

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	experimentalConnector "github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/pattern/connector"
	patternConnector "github.com/tguidoux/mistral-agents-go-unofficial/agents/pattern/connector"
)

func TestWebSearchConnector(t *testing.T) {
	connector, err := patternConnector.WebSearch()
	require.NoError(t, err)
	assert.Equal(t, "web_search", connector.ConnectorName)
	assert.Equal(t, agents.ConnectorRunAsAuto, connector.RunAs)
	assert.True(t, connector.AutoAuth)
	agent, err := agents.New("mistral-large-4", agents.WithConnectors(connector))
	require.NoError(t, err)
	assert.Len(t, agent.Connectors(), 1)
}

func TestUnifiedSearchConnector(t *testing.T) {
	unified, err := experimentalConnector.UnifiedSearch()
	require.NoError(t, err)
	web, err := patternConnector.WebSearch()
	require.NoError(t, err)
	all, err := agents.NewAllConnectors()
	require.NoError(t, err)
	agent, err := agents.New("mistral-large-4", agents.WithConnectors(all, web, unified))
	require.NoError(t, err)
	// The named slots; all_connectors() is a selection, not a slot.
	assert.Len(t, agent.Connectors(), 2)
}
