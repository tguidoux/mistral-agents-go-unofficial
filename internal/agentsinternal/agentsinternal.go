// Package agentsinternal holds the seams package agents and agents/testing open to the rest of the module, so that
// their exported API never names an internal type. Each hook is set in the init of the package that owns it, which
// runs before any caller can reach the hook.
package agentsinternal

import "github.com/tguidoux/mistralai-agents-go/internal/harness"

// CompileHarness compiles an *agents.Agent into the configuration the harness runs (Python assemble), for a host
// that runs the agent outside the local runtime, such as the worker. Package agents sets it.
var CompileHarness func(agent any) (*harness.AgentConfig, error)

// ScriptedProvider is the completion provider of an *agents/testing.ScriptedModel. Package agents/testing sets it.
var ScriptedProvider func(model any) harness.CompletionProvider
