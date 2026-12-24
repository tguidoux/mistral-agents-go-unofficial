package app

import (
	"fmt"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/agentsclient"
)

// AgentProjectError is returned for a file-defined agent project that is invalid (Python AgentProjectError).
type AgentProjectError struct{ Message string }

func (e *AgentProjectError) Error() string { return e.Message }

func projectError(format string, args ...any) *AgentProjectError {
	return &AgentProjectError{Message: fmt.Sprintf(format, args...)}
}

// PreflightError says the environment or the project cannot run the command; one line per issue (Python
// PreflightError).
type PreflightError struct{ Issues []string }

func (e *PreflightError) Error() string { return joinIssues(e.Issues) }

func joinIssues(issues []string) string {
	out := ""
	for i, issue := range issues {
		if i > 0 {
			out += "; "
		}
		out += issue
	}
	return out
}

// missingAgentFile is the refusal of a project without a main.go.
func missingAgentFile(root string) *AgentProjectError {
	return projectError("No agent found: expected 'main.go' under %s. Create it with `agent, err := agents.New(model, "+
		"agents.WithName(...))` and `agents.Serve(ctx, agent)`.", root)
}

// missingAgentName is the refusal of an agent that sets no explicit name.
func missingAgentName(root string) *AgentProjectError {
	return projectError("main.go under %s must set an explicit name: `agents.New(model, agents.WithName(...))`. "+
		"`agents serve` and `agents deploy` register the agent under this name.", root)
}

// reservedAgentName is the refusal of a name the platform keeps for its own agents.
func reservedAgentName(name string) *AgentProjectError {
	return projectError("%s. Choose another name with `agents.New(model, agents.WithName(...))` or `--name`.",
		agentsclient.ReservedAgentNameMessage(name))
}

// invalidProjectRuntime is the refusal of a project that still declares a retired runtime.
func invalidProjectRuntime(message string) *AgentProjectError {
	return projectError("%s", message)
}
