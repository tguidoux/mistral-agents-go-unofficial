package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/agentsclient"
)

// The agents a workspace has, for `agents list` (Python catalog.py).

// catalogPageSize is the most agents one page lists.
const catalogPageSize = 200

// CatalogError is a failure to list the workspace's agents.
type CatalogError struct{ Message string }

func (e *CatalogError) Error() string { return e.Message }

// ListWorkspaceAgentsFromEnv lists this workspace's agents with the environment's control plane and API key.
func ListWorkspaceAgentsFromEnv(ctx context.Context, env Env, includeShutdown bool) ([]agentsclient.AgentResponse, error) {
	settings, err := LoadControlPlaneSettings(env)
	if err != nil {
		return nil, &CatalogError{Message: err.Error()}
	}
	return ListWorkspaceAgents(ctx, settings.APIKey, settings.DeployControlPlaneURL, nil, includeShutdown)
}

// ListWorkspaceAgents lists every page of the workspace's own agents, in name order. Built-ins and other kinds
// are left out.
func ListWorkspaceAgents(ctx context.Context, apiKey, serverURL string, httpClient *http.Client,
	includeShutdown bool) ([]agentsclient.AgentResponse, error) {
	client, err := agentsclient.New(serverURL, apiKey, httpClient)
	if err != nil {
		return nil, &CatalogError{Message: err.Error()}
	}
	defer client.Close()
	var out []agentsclient.AgentResponse
	cursor := ""
	for {
		page, err := client.ListAgents(ctx, catalogPageSize, cursor, includeShutdown)
		if err != nil {
			return nil, &CatalogError{Message: catalogFailure("list agents", err)}
		}
		for _, agent := range page.Items {
			if agent.Source == "workspace" {
				out = append(out, agent)
			}
		}
		if page.NextCursor == nil {
			return out, nil
		}
		cursor = *page.NextCursor
	}
}

// catalogFailure words a failed Agents API call as the Python CLI does.
func catalogFailure(verb string, err error) string {
	var apiErr *agentsclient.APIError
	if asAPIError(err, &apiErr) {
		detail := strings.TrimSpace(TerminalSafe(string(apiErr.Body)))
		message := fmt.Sprintf("Failed to %s (HTTP %d)", verb, apiErr.StatusCode)
		if detail != "" {
			return message + ": " + detail
		}
		return message
	}
	return fmt.Sprintf("Failed to %s: %s", verb, TerminalSafe(err.Error()))
}

func asAPIError(err error, target **agentsclient.APIError) bool {
	return errors.As(err, target)
}
