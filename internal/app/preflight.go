package app

import (
	"context"
	"fmt"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// The checks a command runs before it starts an agent (Python preflight.py): name each missing requirement as one
// line, so the CLI prints them and stops before the agent fails with a raw error.

// credentialVars are the variables that authenticate a worker.
var credentialVars = []string{"MISTRAL_API_KEY", "PROD_MISTRAL_API_KEY", "MISTRAL_SA_TOKEN_PATH"}

// MissingMistralAPIKey is the refusal of a worker without a credential.
const MissingMistralAPIKey = "MISTRAL_API_KEY is not set. Export it in your shell, or put it in .env and run the " +
	"command with `agents --env-file .env ...`."

// WorkerConfigIssues is the pre-flight of `agents serve`: one line per missing requirement.
func WorkerConfigIssues(env Env) []string {
	for _, name := range credentialVars {
		if strings.TrimSpace(env.get(name)) != "" {
			return nil
		}
	}
	return []string{MissingMistralAPIKey}
}

// ModelKeyIssues names a missing Mistral key before a project's agent runs in this process, as `agents chat` does.
func ModelKeyIssues(app *AgentApp, env Env) []string {
	if app == nil || app.Description.Deploy == nil || app.Description.Deploy.HarnessConfig == nil ||
		app.Description.Deploy.HarnessConfig.Provider != nil && *app.Description.Deploy.HarnessConfig.Provider != "mistral" {
		return nil
	}
	for _, name := range credentialVars {
		if strings.TrimSpace(env.get(name)) != "" {
			return nil
		}
	}
	return []string{MissingMistralAPIKey}
}

// LoadWorkerApp checks the worker environment, then loads the project's agent.
func LoadWorkerApp(ctx context.Context, env Env, path string, loader *Loader) (*AgentApp, error) {
	if issues := WorkerConfigIssues(env); len(issues) > 0 {
		return nil, &PreflightError{Issues: issues}
	}
	if loader == nil {
		loader = &Loader{}
	}
	return loader.Load(ctx, path)
}

// whereTheAgentRuns says where a deployed agent gets its variables.
func whereTheAgentRuns(env Env) string {
	if IsManagedWorker(env) {
		return "in this deployment"
	}
	return "here"
}

// SandboxDependencyIssues checks that this environment can create the agent's sandbox.
func SandboxDependencyIssues(app *AgentApp, env Env) []string {
	// A Go sandbox needs no extra package: the SDK builds every backend in.
	return nil
}

// WorkerSecretIssues names each declared secret that is not set where the agent runs.
func WorkerSecretIssues(app *AgentApp, env Env) []string {
	var issues []string
	for _, name := range app.Description.Deploy.SecretNames {
		if strings.TrimSpace(env.get(name)) == "" {
			issues = append(issues, fmt.Sprintf("Secret %s is not set %s. Export it in your shell, or put it in .env "+
				"and run the command with `agents --env-file .env ...`.", name, whereTheAgentRuns(env)))
		}
	}
	return issues
}

// MCPCredentialIssues names each MCP credential variable that the worker cannot send.
func MCPCredentialIssues(app *AgentApp, env Env) []string {
	var issues []string
	for _, server := range app.Description.Deploy.MCPServers {
		for _, variable := range app.Description.Deploy.AuthHeaderEnvVars[server.Name] {
			if strings.TrimSpace(env.get(variable)) == "" {
				issues = append(issues, fmt.Sprintf("MCP server %s reads its auth headers from %s, which is not set %s. "+
					"Export it in your shell, or put it in .env and run the command with `agents --env-file .env ...`.",
					pyfmt.Repr(server.Name), variable, whereTheAgentRuns(env)))
			}
		}
	}
	return issues
}

// SandboxConfigIssues names what the worker environment lacks to create the agent's sandbox.
func SandboxConfigIssues(app *AgentApp, env Env) []string {
	if app.Description.Sandbox != "MistralSandbox" && app.Description.Sandbox != "BlokhusSandbox" {
		return nil
	}
	for _, name := range credentialVars {
		if strings.TrimSpace(env.get(name)) != "" {
			return nil
		}
	}
	return []string{"The agent uses a MistralSandbox but no credential to create it with is set " + whereTheAgentRuns(env) +
		". Set MISTRAL_API_KEY, whose user needs the cloud_user role."}
}
