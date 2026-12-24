package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/agentsclient"
)

// `agents shutdown` (Python shutdown.py): shut an agent down permanently, by name or by the ID of one version.

// ShutdownError is a failure to shut an agent down.
type ShutdownError struct{ Message string }

func (e *ShutdownError) Error() string { return e.Message }

// ShutdownResult is what was shut down, so the caller can describe the consequence accurately.
type ShutdownResult struct {
	AgentName      string
	DeploymentName string
	// Managed separates the two outcomes: a deployed agent loses the deployment the control plane built for it,
	// while a self-hosted worker only loses its binding and keeps running until its operator stops it.
	Managed bool
	// SharedWorker is true for an agent the platform's shared worker serves.
	SharedWorker bool
	// IsDefault is false when a version the agent name does not resolve to was shut down.
	IsDefault bool
}

// Shutdown shuts an agent down with the environment's control plane and API key. Not reversible. By name, it
// shuts down the version the name resolves to; by agentID, that version, default or not.
func Shutdown(ctx context.Context, env Env, agentName, agentID string) (*ShutdownResult, error) {
	settings, err := LoadDeploySettings(env)
	if err != nil {
		return nil, &ShutdownError{Message: err.Error()}
	}
	return ShutdownAgent(ctx, agentName, agentID, settings.APIKey, settings.DeployControlPlaneURL, nil)
}

// ShutdownAgent resolves the agent by name or by ID, then shuts it down. Both calls share one client so the
// lookup and the shutdown cannot disagree about which host they reached.
func ShutdownAgent(ctx context.Context, agentName, agentID, apiKey, serverURL string,
	httpClient *http.Client) (*ShutdownResult, error) {
	client, err := agentsclient.New(serverURL, apiKey, httpClient)
	if err != nil {
		return nil, &ShutdownError{Message: err.Error()}
	}
	defer client.Close()
	var agent *agentsclient.AgentDetailResponse
	switch {
	case agentName != "" && agentID == "":
		agent, err = lookUp(ctx, func(ctx context.Context) (*agentsclient.AgentDetailResponse, error) {
			return client.GetAgentByName(ctx, agentName)
		}, agentName, fmt.Sprintf("No agent named %s in this workspace.", agentName))
	case agentID != "" && agentName == "":
		agent, err = lookUp(ctx, func(ctx context.Context) (*agentsclient.AgentDetailResponse, error) {
			return client.GetAgent(ctx, agentID)
		}, "version "+agentID, fmt.Sprintf("No open agent version %s in this workspace.", agentID))
	default:
		return nil, &ShutdownError{Message: "Name the agent, or give the ID of one of its versions, but not both."}
	}
	if err != nil {
		return nil, err
	}
	if agent.Source == "builtin" {
		return nil, &ShutdownError{Message: fmt.Sprintf("Agent %s is a built-in agent and cannot be shut down.", agent.AgentName)}
	}
	if err := client.ShutdownAgent(ctx, agent.AgentID); err != nil {
		var apiErr *agentsclient.APIError
		if errors.As(err, &apiErr) {
			// A 404 here means something shut the agent down between the lookup and this call.
			if apiErr.StatusCode == http.StatusNotFound {
				return nil, &ShutdownError{Message: fmt.Sprintf("Agent %s was already shut down.", agent.AgentName)}
			}
			return nil, &ShutdownError{Message: statusMessage("shut down agent "+agent.AgentName, apiErr)}
		}
		return nil, &ShutdownError{Message: fmt.Sprintf("Failed to shut down agent %s: %s", agent.AgentName, TerminalSafe(err.Error()))}
	}
	return &ShutdownResult{AgentName: agent.AgentName, DeploymentName: agent.DeploymentName, Managed: agent.Managed,
		SharedWorker: agent.SharedWorker, IsDefault: agent.IsDefault}, nil
}

// lookUp reads an agent, or a ShutdownError: notFound for a 404, else one that names label.
func lookUp(ctx context.Context, read func(ctx context.Context) (*agentsclient.AgentDetailResponse, error), label,
	notFound string) (*agentsclient.AgentDetailResponse, error) {
	agent, err := read(ctx)
	if err == nil {
		return agent, nil
	}
	var apiErr *agentsclient.APIError
	if errors.As(err, &apiErr) {
		if apiErr.StatusCode == http.StatusNotFound {
			return nil, &ShutdownError{Message: notFound}
		}
		return nil, &ShutdownError{Message: statusMessage("look up agent "+label, apiErr)}
	}
	return nil, &ShutdownError{Message: fmt.Sprintf("Failed to look up agent %s: %s", label, TerminalSafe(err.Error()))}
}

// statusMessage words a refused call: the control plane owns the reason, so its detail is surfaced.
func statusMessage(verb string, apiErr *agentsclient.APIError) string {
	detail := strings.TrimSpace(TerminalSafe(string(apiErr.Body)))
	message := fmt.Sprintf("Failed to %s (HTTP %d)", verb, apiErr.StatusCode)
	if detail != "" {
		return message + ": " + detail
	}
	return message
}
