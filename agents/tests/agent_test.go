package tests

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistralai-agents-go/agents"
)

func sdkMessage(t *testing.T, err error) string {
	t.Helper()
	require.Error(t, err)
	var sdk *agents.SdkError
	require.ErrorAs(t, err, &sdk, "%v", err)
	return sdk.Message
}

func TestNewDefaults(t *testing.T) {
	agent, err := agents.New("mistral-medium-latest", agents.WithInstructions("Be brief."))
	require.NoError(t, err)
	assert.Equal(t, "mistral-medium-latest", agent.Model())
	assert.Equal(t, agents.DefaultAgentName, agent.Name())
	assert.Equal(t, agents.ProviderMistral, agent.Provider())
	assert.Equal(t, agents.PermissionModeAuto, agent.PermissionMode())
	assert.Equal(t, agents.ToolErrorsHide, agent.ToolErrors())
	assert.Equal(t, "Be brief.", *agent.Instructions())
	_, ok := agent.Environment().(*agents.NoSandbox)
	assert.True(t, ok)
}

func TestNewRefusesWhatPythonRefuses(t *testing.T) {
	completion := agents.ProviderCompletionConfig{Type: "openai", Model: "other"}
	policy := agents.PermissionPolicy{Default: agents.PermissionAllow}
	cases := map[string]struct {
		opts    []agents.Option
		message string
	}{
		"reserved name": {
			[]agents.Option{agents.WithName("vibe.code")},
			"Agent name 'vibe.code' is reserved by the platform: names that contain '.' belong to platform agents. " +
				"Choose another name.",
		},
		"max iterations": {
			[]agents.Option{agents.WithMaxIterations(0)},
			"Agent max_iterations must be greater than 0; omit it for no limit",
		},
		"auto compact": {
			[]agents.Option{agents.WithAutoCompactThreshold(-1)},
			"Agent auto_compact_threshold must be greater than 0; omit it to use the model's default",
		},
		"temperature": {
			[]agents.Option{agents.WithName("bot"), agents.WithTemperature(2.5)},
			"Agent 'bot' temperature must be between 0 and 2, got 2.5",
		},
		"provider and completion": {
			[]agents.Option{agents.WithProvider(agents.ProviderOpenAI), agents.WithCompletion(completion)},
			"Pass either provider or completion, not both",
		},
		"completion model": {
			[]agents.Option{agents.WithCompletion(completion)},
			"completion.model 'other' must match Agent.model 'm'",
		},
		"policy with ask": {
			[]agents.Option{agents.WithPermissionMode(agents.PermissionModeAsk), agents.WithPermissionPolicy(policy)},
			"A custom permission policy cannot be combined with permission_mode='ask' or 'deny'",
		},
		"keyed instructions": {
			[]agents.Option{agents.WithName("bot"), agents.WithKeyedInstruction("core.x", "hi"),
				agents.WithKeyedInstruction("ok", "  ")},
			"Agent 'bot' keyed_instructions: 'core.x': key: Value error, instructions keys starting with 'core.' " +
				"or 'core:', in any letter case, are reserved for the harness; 'ok': content: String should match " +
				"pattern '\\S'",
		},
		"stream idle timeout": {
			[]agents.Option{agents.WithStreamIdleTimeout(0)},
			"Agent stream_idle_timeout_seconds must be a finite number of seconds greater than 0; omit it for the " +
				"default",
		},
		"program timeout": {
			[]agents.Option{agents.WithProgramTimeout(20000)},
			"Agent program_timeout_seconds must be a finite number of seconds greater than 0 and at most 14400 " +
				"(4 hours); omit it for the default",
		},
		"identical failures": {
			[]agents.Option{agents.WithMaxIdenticalToolFailures(0)},
			"Agent max_identical_tool_failures must be greater than 0; omit it for no limit",
		},
		"subagents off": {
			[]agents.Option{agents.WithName("bot"), agents.WithBuiltins(agents.Builtins{Subagents: agents.Bool(false)}),
				agents.WithSubagentPolicy(agents.DefaultSubagentPolicy())},
			"Agent 'bot' sets subagent_policy= but has agents.Builtins(subagents=False), so the model cannot use " +
				"them. Remove subagent_policy=, or remove subagents=False from builtins=",
		},
		"subagents need programmatic": {
			[]agents.Option{agents.WithBuiltins(agents.Builtins{ProgrammaticToolCalling: agents.ProgrammaticToolCallingOff()})},
			"builtins.subagents requires builtins.programmatic_tool_calling; set subagents to false",
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := agents.New("m", tc.opts...)
			assert.Equal(t, tc.message, sdkMessage(t, err))
		})
	}
}

func TestConnectorsNeedProgrammaticToolCalling(t *testing.T) {
	gmail, err := agents.NewConnector("gmail")
	require.NoError(t, err)
	_, err = agents.New("m", agents.WithConnectors(gmail),
		agents.WithBuiltins(*agents.BuiltinsNone()))
	assert.Equal(t, "Agent has connectors but programmatic_tool_calling is off: the model reaches connector tools "+
		"only through search_tool_functions. Turn programmatic_tool_calling back on, or remove the connectors",
		sdkMessage(t, err))
}

func TestConnectorDeclarationErrors(t *testing.T) {
	gmail, _ := agents.NewConnector("gmail")
	again, _ := agents.NewConnector("gmail")
	_, err := agents.New("m", agents.WithConnectors(gmail, again))
	assert.Equal(t, "Agent connectors declare 'gmail' more than once; declare each connector once", sdkMessage(t, err))

	deployed, _ := agents.NewConnector("slack", agents.ConnectorAs(agents.ConnectorRunAsDeployment))
	all, err := agents.NewAllConnectors()
	require.NoError(t, err)
	_, err = agents.New("m", agents.WithConnectors(deployed, all))
	assert.Contains(t, sdkMessage(t, err), "Agent connectors cannot combine all_connectors() with "+
		"run_as='deployment' connector('slack')")

	_, err = agents.NewAllConnectors(agents.MaxConnectors(0))
	assert.Equal(t, "all_connectors(max_connectors=...) must be at least 1", sdkMessage(t, err))
	_, err = agents.NewAllConnectors(agents.ExcludeConnectors(" "))
	assert.Equal(t, "all_connectors(exclude=...) must not contain blank connector names", sdkMessage(t, err))
}

func TestSecretsMustBeReadByAWorkerOrAHeaderBinding(t *testing.T) {
	secret, err := agents.WorkspaceSecret("github_token", false)
	require.NoError(t, err)
	_, err = agents.New("m", agents.WithSecrets(map[string]agents.MistralSecret{"GITHUB_TOKEN": secret}))
	assert.Equal(t, "Secret 'GITHUB_TOKEN' is a MistralSecret without worker_env=True that no agents.HeaderBinding "+
		"of a MistralSandbox names; set worker_env=True to give it to the worker, or name it in a HeaderBinding",
		sdkMessage(t, err))

	sandbox, err := agents.NewMistralSandbox(agents.MistralSandboxOptions{
		Network: ptr(agents.AllNetwork()),
		HeaderBindings: []agents.SandboxHeaderBinding{agents.HeaderBinding{
			Host: "api.github.com", Header: "Authorization", SecretName: "GITHUB_TOKEN", Prefix: "Bearer ",
		}},
	})
	require.NoError(t, err)
	agent, err := agents.New("m", agents.WithEnvironment(sandbox),
		agents.WithSecrets(map[string]agents.MistralSecret{"GITHUB_TOKEN": secret}))
	require.NoError(t, err)
	assert.Equal(t, []string{"GITHUB_TOKEN"}, agent.Environment().(*agents.MistralSandbox).SecretNames())

	_, err = agents.New("m", agents.WithEnvironment(sandbox))
	assert.Equal(t, "MistralSandbox header_bindings names undeclared secrets ['GITHUB_TOKEN']; declare each in "+
		"Agent(secrets={name: agents.MistralSecret(...)})", sdkMessage(t, err))

	bad := "plaintext-token"
	assert.Contains(t, sdkMessage(t, agents.MistralSecret{Ref: &bad}.Validate()), "MistralSecret ref must point at")
}

func TestWithCopiesAndOverrides(t *testing.T) {
	agent, err := agents.New("m", agents.WithName("bot"), agents.WithTemperature(0.2))
	require.NoError(t, err)
	changed, err := agent.With(agents.WithTemperature(0.7))
	require.NoError(t, err)
	assert.Equal(t, 0.2, *agent.Temperature())
	assert.Equal(t, 0.7, *changed.Temperature())
	assert.Equal(t, "bot", changed.Name())

	_, err = agent.With(agents.WithTemperature(-1))
	assert.Error(t, err)

	other, err := agent.WithModel("m2")
	require.NoError(t, err)
	assert.Equal(t, "m2", other.Model())
}

func TestKeyedInstructionsKeepTheirOrder(t *testing.T) {
	agent, err := agents.New("m", agents.WithKeyedInstruction("b", "second"), agents.WithKeyedInstruction("a", "first"))
	require.NoError(t, err)
	values, order := agent.KeyedInstructions()
	assert.Equal(t, []string{"b", "a"}, order)
	assert.Equal(t, "first", values["a"])
}

func TestOutputType(t *testing.T) {
	type Answer struct {
		Items []string `json:"items"`
	}
	agent, err := agents.New("m", agents.WithOutputType[Answer]())
	require.NoError(t, err)
	assert.JSONEq(t, `{"type":"object","title":"Answer","properties":{"items":{"type":"array","items":{"type":"string"}}},"required":["items"]}`,
		string(agent.OutputSchema()))

	_, err = agents.New("m", agents.WithOutputType[[]string]())
	assert.Contains(t, sdkMessage(t, err), "output_type must be a Pydantic model class, not []string")
}

func TestMCPSourcesMustNotCollide(t *testing.T) {
	first, err := agents.NewRemoteMCP("https://a.example/mcp", agents.RemoteMCPOptions{Namespace: "github"})
	require.NoError(t, err)
	second, err := agents.NewRemoteMCP("https://b.example/mcp", agents.RemoteMCPOptions{Namespace: "github"})
	require.NoError(t, err)
	_, err = agents.New("m", agents.WithMCPs(map[string]*agents.RemoteMCP{"a": first, "b": second}))
	assert.Equal(t, "MCP sources 'a' and 'b' both put their tools in namespace 'github'; give one of them another "+
		"namespace= or key", sdkMessage(t, err))

	reserved, err := agents.NewRemoteMCP("https://a.example/mcp", agents.RemoteMCPOptions{})
	require.NoError(t, err)
	_, err = agents.New("m", agents.WithMCPs(map[string]*agents.RemoteMCP{"agents": reserved}))
	assert.Equal(t, "MCP source 'agents': namespace 'agents' holds the Harness's or the SDK's own tools; give the "+
		"source another namespace= or key", sdkMessage(t, err))

	_, err = agents.NewRemoteMCP("ftp://x", agents.RemoteMCPOptions{AuthHeaderEnvVars: map[string]string{"Authorization": "ghp_abc"}})
	assert.Equal(t, "Invalid RemoteMCP: url: 'ftp://x' is not an http:// or https:// URL with a host; "+
		"auth_header_env_vars: auth_header_env_vars['Authorization'] must be the NAME of an environment variable "+
		"holding the header value, such as 'MY_MCP_TOKEN', never the value itself", sdkMessage(t, err))

	tool, err := agents.NewTool("search", func(context.Context, struct{}) (string, error) { return "", nil },
		agents.ToolNamespace("docs"), agents.ToolDescription("Search."))
	require.NoError(t, err)
	docs, _ := agents.NewRemoteMCP("https://docs.example/mcp", agents.RemoteMCPOptions{})
	_, err = agents.New("m", agents.WithTools(tool), agents.WithMCPs(map[string]*agents.RemoteMCP{"docs": docs}))
	assert.Equal(t, "Tool 'search': namespace 'docs' holds the tools of MCP source 'docs'; give the tool another "+
		"namespace= or the source another name", sdkMessage(t, err))
}

func TestSubagentValidation(t *testing.T) {
	_, err := agents.NewSubagent("researcher", " ", "Research.", agents.SubagentOptions{})
	assert.Equal(t, "Subagent description must not be blank", sdkMessage(t, err))

	provider := agents.ProviderOpenAI
	_, err = agents.NewSubagent("researcher", "Researches", "Research.", agents.SubagentOptions{Provider: &provider})
	assert.Equal(t, "Subagent 'researcher' sets provider, which needs model as well", sdkMessage(t, err))

	_, err = agents.NewSubagent("researcher", "Researches", "Research.",
		agents.SubagentOptions{SandboxAccess: "root"})
	assert.Equal(t, "Subagent 'researcher' sandbox_access must be one of ('none', 'files', 'full'), not 'root'",
		sdkMessage(t, err))

	_, err = agents.NewSubagent("researcher", "Researches", "Research.",
		agents.SubagentOptions{Skills: []agents.AgentSkill{agents.NewAllRegistrySkills()}})
	assert.Equal(t, "all_registry_skills() is only supported on the root Harness; omit Subagent skills to inherit",
		sdkMessage(t, err))

	child, err := agents.NewSubagent("researcher", "Researches", "Research.", agents.SubagentOptions{
		Skills:   []agents.AgentSkill{&agents.RegistrySkill{ID: "0e9e4d3b-77c8-4a3d-9a5e-1e1b3f0c6b11"}},
		Builtins: &agents.Builtins{Skills: agents.Bool(false)},
	})
	require.NoError(t, err)
	_, err = agents.New("m", agents.WithSubagents(child))
	assert.Equal(t, "Subagent 'researcher' sets skills= but has agents.Builtins(skills=False), so the model cannot "+
		"use them. Remove skills=, or remove skills=False from builtins=", sdkMessage(t, err))
}

func TestHooksAndGuardrails(t *testing.T) {
	hook := &agents.Hook{
		Name:       "Audit",
		MatchTools: []string{"client.refund"},
		PreAgentTurn: func(context.Context, *agents.HookCallbackContext, agents.PreAgentTurn) (agents.HookResult, error) {
			return nil, nil
		},
	}
	_, err := agents.New("m", agents.WithHooks(hook))
	assert.Equal(t, "Harness hook Audit sets match_tools but overrides neither pre_tool_call nor post_tool_call, "+
		"the only points it narrows", sdkMessage(t, err))

	hook.MatchTools = []string{"refund"}
	hook.PreToolCall = func(context.Context, *agents.HookCallbackContext, agents.PreToolCall) (agents.HookResult, error) {
		return agents.Skip("no"), nil
	}
	_, err = agents.New("m", agents.WithHooks(hook))
	assert.Equal(t, "Hook Audit match_tools names 'refund', which is not a tool ID: a tool ID is "+
		"`<namespace>.<name>`, as PreToolCall.tool_id gives it, such as 'client.refund' for your own tool",
		sdkMessage(t, err))

	hook.MatchTools = []string{"client.refund", "github.*"}
	agent, err := agents.New("m", agents.WithHooks(hook))
	require.NoError(t, err)
	assert.Len(t, agent.Hooks(), 1)
	assert.True(t, hook.MatchesTool("github.create_issue"))
	assert.False(t, hook.MatchesTool("client.lookup"))
	assert.Equal(t, []agents.HookPoint{agents.HookPreAgentTurn, agents.HookPreToolCall}, hook.Points())

	_, err = agents.New("m", agents.WithGuardrails(hook))
	assert.Equal(t, "Harness guardrail Audit sets match_tools: a guardrail runs for every tool call, so a wrong ID "+
		"never lets a call past it. Check the tool in pre_tool_call.", sdkMessage(t, err))

	assert.Equal(t, agents.HookDecision{Kind: agents.DecisionRetry, Message: "again"}, agents.Retry("again"))
	assert.Equal(t, agents.DecisionReject, agents.Reject("no").Kind)
}

func TestPermissionPolicy(t *testing.T) {
	err := agents.PermissionRule{Tools: []string{"refund"}, Decision: agents.PermissionDeny}.Validate()
	assert.Equal(t, "PermissionRule for tools ['refund']: tools pattern 'refund' matches no tool. Rules match the "+
		"stable tool ID '<namespace>.<name>', not the name the model sees; for an SDK tool use 'client.refund', or "+
		"its own namespace if it declares one", sdkMessage(t, err))

	policy := agents.PermissionPolicy{Default: agents.PermissionAllow, Rules: []agents.PermissionRule{
		{Tools: []string{"agents.*"}, Decision: agents.PermissionDeny},
		{Tools: []string{"client.*"}, Decision: agents.PermissionAllow, Denylist: []string{"*"}},
	}}
	require.NoError(t, policy.Validate())
	assert.True(t, policy.AlwaysDenies("agents.spawn"))
	assert.True(t, policy.AlwaysDenies("client.refund"))
	assert.True(t, policy.AlwaysAllows("github.search"))
	assert.False(t, policy.AlwaysAllows("client.refund"))
}

func ptr[T any](v T) *T { return &v }
