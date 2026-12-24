// Package connector mirrors mistralai.agents.pattern.connector: WebSearch.
package connector

import (
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
)

// WebSearch gives the agent web search and page fetching through Mistral's "web_search" connector (Python
// agents.pattern.connector.WebSearch, a ConnectorSlot):
//
//	agent, err := agents.New("mistral-large-4", agents.WithConnectors(webSearch))
//
// The agent finds the connector through tool discovery and calls web_search to search and open_url to read a page.
// Like every connector, it needs programmatic tool calling, which is on by default. The connector needs no sign-in
// and runs as the session user, so it cannot be combined with run_as="deployment" connectors. To run the agent
// without web access, leave it out.
func WebSearch() (*agents.Connector, error) { return agents.NewConnector("web_search") }
