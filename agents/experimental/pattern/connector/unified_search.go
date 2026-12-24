// Package connector mirrors mistralai.agents.experimental.pattern.connector: UnifiedSearch.
package connector

import (
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
)

// UnifiedSearch gives the agent Mistral's unified search through the "unified_search" connector (Python
// agents.experimental.pattern.connector.UnifiedSearch, a ConnectorSlot). Experimental: a minor release may change
// or remove it.
//
//	agent, err := agents.New("mistral-large-4", agents.WithConnectors(
//		agents.NewAllConnectors(), webSearch, unifiedSearch))
//
// Its search tool searches the session's connectors in one call and ranks their results together. Each call names
// the connectors that are ready in the session, with their tools, and unified search searches only those: add
// WebSearch() for it to search the web too. Of those, it searches the kinds of connectors it supports, such as
// Notion or Gmail, and skips the others. It calls a connector's tool only when the tool needs no approval, so the
// agent's hooks and approvals see one search call, not the reads behind it. The connector needs no sign-in and
// runs as the session user, so it cannot be combined with run_as="deployment" connectors.
func UnifiedSearch() (*agents.Connector, error) { return agents.NewConnector("unified_search") }
