// Package agentsinternal holds the seams package agents and agents/testing open to the rest of the module, so that
// their exported API never names an internal type. Each hook is set in the init of the package that owns it, which
// runs before any caller can reach the hook.
package agentsinternal

import (
	"encoding/json"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
)

// CompileHarness compiles an *agents.Agent into the configuration the harness runs (Python assemble), for a host
// that runs the agent outside the local runtime, such as the worker. Package agents sets it.
var CompileHarness func(agent any) (*harness.AgentConfig, error)

// ScriptedProvider is the completion provider of an *agents/testing.ScriptedModel. Package agents/testing sets it.
var ScriptedProvider func(model any) harness.CompletionProvider

// SubagentLink is what the runtime knows of one subagent session: its path in the tree, its name and the subagent
// configuration it runs ("" for a generic child).
type SubagentLink struct {
	AgentPath  string
	Name       string
	ConfigName string
}

// SubagentLinks returns the links of a session's direct subagents by session id, read from a local transport (an
// agents.Transport). It reports false for a transport that keeps no such record. Package agents sets it.
var SubagentLinks func(transport any, sessionID string) (map[string]SubagentLink, bool, error)

// BindSessionInputs checks a Session's inputs, as JSON by ID, against what an *agents.Agent's tools and hooks
// declare and returns what its runtime delivers: the inputs plus an empty value for each optional one left out
// (Python bind_session_inputs after with_omitted_optional_inputs). Package agents sets it.
var BindSessionInputs func(agent any, inputs map[string]json.RawMessage) (map[string]json.RawMessage, error)
