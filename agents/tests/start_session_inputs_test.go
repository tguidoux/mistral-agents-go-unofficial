package tests

import (
	"context"
	"encoding/json"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	script "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
)

// The cases below start the agents of testdata/start_session_inputs.py, whose run of Python 1.2.1 is recorded in
// testdata/start_session_inputs.json, and expect the same start or the same error.

type repoInput struct {
	Name string `json:"name"`
}

func (repoInput) InputID() string { return "repository" }

type repoInput2 struct {
	Name string `json:"name"`
}

func (repoInput2) InputID() string { return "repository" }

type orgInput struct {
	Slug string `json:"slug,omitempty"`
}

func (orgInput) InputID() string { return "org" }

type pathInput struct {
	V string `json:"v"`
}

func (pathInput) InputID() string { return "path" }

type pathArgs struct {
	Path string `json:"path"`
}

// typeName is how the errors name an input type, as Python names a class by its module: the package path, which
// Bazel and go test set differently, then the name.
func typeName[T any]() string {
	t := reflect.TypeFor[T]()
	return t.PkgPath() + "." + t.Name()
}

func inputTool[T agents.SessionInput](t *testing.T, name string, args func(context.Context) (string, error)) *agents.FuncTool {
	t.Helper()
	tool, err := agents.NewTool(name, func(ctx context.Context, _ pathArgs) (string, error) { return args(ctx) },
		agents.ToolDescription("Read."), agents.ToolAccess(agents.ToolAccessDirect), agents.ToolDepends(agents.Depends[T]()))
	require.NoError(t, err)
	return tool
}

func readRepo(t *testing.T) *agents.FuncTool {
	return inputTool[repoInput](t, "read_repo", func(ctx context.Context) (string, error) {
		repo, err := agents.SessionInputValue[repoInput](ctx, "tool 'read_repo'")
		return repo.Name, err
	})
}

func TestLocalStartChecksSessionInputsAsPythonDoes(t *testing.T) {
	data, err := os.ReadFile("testdata/start_session_inputs.json")
	require.NoError(t, err)
	var oracle map[string]struct {
		Started bool   `json:"started"`
		Message string `json:"message"`
	}
	require.NoError(t, json.Unmarshal(data, &oracle))

	readRepo2 := inputTool[repoInput2](t, "read_repo2", func(context.Context) (string, error) { return "", nil })
	readOrg, err := agents.NewTool("read_org", func(ctx context.Context, _ struct{}) (string, error) {
		org, err := agents.SessionInputValue[orgInput](ctx, "tool 'read_org'")
		return org.Slug, err
	}, agents.ToolDescription("Org."), agents.ToolDepends(agents.Depends[orgInput]()))
	require.NoError(t, err)
	collide := inputTool[pathInput](t, "collide", func(context.Context) (string, error) { return "", nil })
	guard := func() *agents.Hook {
		return &agents.Hook{Name: "Guard", Depends: []agents.SessionInputDeclaration{agents.Depends[repoInput]()},
			PreLlmCall: func(context.Context, *agents.HookCallbackContext, agents.PreLlmCall) (agents.HookResult, error) {
				return nil, nil
			}}
	}
	sub, err := agents.NewSubagent("r", "d", "i", agents.SubagentOptions{Tools: []agents.Tool{readRepo(t)}})
	require.NoError(t, err)
	temperature, iterations, ttl := 0.5, 3, 5
	low := agents.ReasoningEffort("low")

	cases := map[string]struct {
		opts []agents.Option
		run  []agents.RunOption
	}{
		"missing":   {opts: []agents.Option{agents.WithTools(readRepo(t))}},
		"wrong_key": {opts: []agents.Option{agents.WithTools(readRepo(t))}, run: inputs("repo", repoInput{Name: "x"})},
		// Go's nearest to a value that is not a SessionInput: a nil one.
		"not_an_input":      {opts: []agents.Option{agents.WithTools(readRepo(t))}, run: inputs("repository", nil)},
		"other_class":       {opts: []agents.Option{agents.WithTools(readRepo(t))}, run: inputs("repository", repoInput2{Name: "x"})},
		"ok":                {opts: []agents.Option{agents.WithTools(readRepo(t))}, run: inputs("repository", repoInput{Name: "x"})},
		"undeclared_extra":  {opts: []agents.Option{agents.WithTools(readRepo(t))}, run: append(inputs("repository", repoInput{Name: "x"}), inputs("org", orgInput{})...)},
		"optional_left_out": {opts: []agents.Option{agents.WithTools(readOrg)}},
		"two_classes":       {opts: []agents.Option{agents.WithTools(readRepo(t), readRepo2)}},
		"subagent_tool":     {opts: []agents.Option{agents.WithSubagents(sub)}},
		"guardrail_and_hook": {opts: []agents.Option{agents.WithTools(readOrg), agents.WithGuardrails(guard()),
			agents.WithHooks(guard())}},
		"collision": {opts: []agents.Option{agents.WithTools(collide)}, run: inputs("path", pathInput{V: "x"})},
		"agent_refused_settings": {run: []agents.RunOption{agents.WithSessionAgent(agents.SessionAgentCustomization{
			SessionAgentSettingsPatch: agents.SessionAgentSettingsPatch{Temperature: &temperature,
				MaxIterations: &iterations, Environment: &agents.SessionSandboxSettingsPatch{TTLSeconds: &ttl},
				Instructions: strp("x")}})}},
		"agent_completion_settings": {run: []agents.RunOption{agents.WithSessionAgent(agents.SessionAgentCustomization{
			SessionAgentSettingsPatch: agents.SessionAgentSettingsPatch{Model: strp("m2"), ReasoningEffort: &low},
			AdditionalInstructions:    "More."})}},
	}
	require.Len(t, cases, len(oracle), "every case of the oracle runs")
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			want, ok := oracle[name]
			require.True(t, ok)
			agent, _ := scripted(t, newAgent(t, append([]agents.Option{agents.WithInstructions("Base.")}, c.opts...)...))
			_, err := agent.StartSession(context.Background(), c.run...)
			if want.Started {
				require.NoError(t, err)
				return
			}
			message := strings.NewReplacer("{Repo2}", typeName[repoInput2](), "{Repo}", typeName[repoInput]()).
				Replace(want.Message)
			assert.Equal(t, message, sdkMessage(t, err))
		})
	}
}

func inputs(key string, value agents.SessionInput) []agents.RunOption {
	return []agents.RunOption{agents.WithSessionInputs(map[string]agents.SessionInput{key: value})}
}

func strp(s string) *string { return &s }

func TestSessionInputsReachToolsHooksAndSubagents(t *testing.T) {
	var hookSaw string
	hook := &agents.Hook{Name: "Audit", Depends: []agents.SessionInputDeclaration{agents.Depends[orgInput]()},
		PreLlmCall: func(ctx context.Context, _ *agents.HookCallbackContext, _ agents.PreLlmCall) (agents.HookResult, error) {
			org, err := agents.SessionInputValue[orgInput](ctx, "hook Audit")
			hookSaw = org.Slug
			return nil, err
		}}
	repo := inputTool[repoInput](t, "read_repo", func(ctx context.Context) (string, error) {
		// A tool reads only what it declares.
		if _, err := agents.SessionInputValue[orgInput](ctx, "tool 'read_repo'"); err == nil {
			return "", assert.AnError
		}
		repo, err := agents.SessionInputValue[repoInput](ctx, "tool 'read_repo'")
		return "repo " + repo.Name, err
	})
	agent, model := scripted(t, newAgent(t, agents.WithTools(repo), agents.WithHooks(hook)),
		script.Call("read_repo", map[string]any{"path": "README.md"}), script.Reply("done"))
	session, err := agent.StartSession(ctx, agents.WithSessionInputs(map[string]agents.SessionInput{
		"repository": repoInput{Name: "openaws"}}))
	require.NoError(t, err)
	state, _, err := session.Run(ctx, agents.UserText("go"))
	require.NoError(t, err)
	assert.Equal(t, "done", text(completed(t, state)))
	require.NoError(t, model.AssertConsumed())
	assert.Contains(t, strings.Join(model.Transcript(1), "\n"), "repo openaws")
	// The org input was left out: its fields all have defaults, so the hook reads the zero value.
	assert.Equal(t, "", hookSaw)
}

func TestSessionAgentCustomizationAppliesToTheRootOnly(t *testing.T) {
	agent, model := scripted(t, newAgent(t, agents.WithInstructions("Base.")), script.Reply("ok"))
	session, err := agent.StartSession(ctx, agents.WithSessionAgent(agents.SessionAgentCustomization{
		AdditionalInstructions: "Answer in French."}))
	require.NoError(t, err)
	_, _, err = session.Run(ctx, agents.UserText("hi"))
	require.NoError(t, err)
	assert.Contains(t, strings.Join(model.Transcript(0), "\n"), "Base.\n\nAnswer in French.")

	_, err = agent.StartSession(ctx, agents.WithSessionAgent(agents.SessionAgentCustomization{
		AdditionalInstructions: strings.Repeat("x", 8001)}))
	assert.Contains(t, sdkMessage(t, err), "additional_instructions: String should have at most 8000 characters")
}

func TestSessionInputsReachASubagentsTool(t *testing.T) {
	researcher, err := agents.NewSubagent("researcher", "Reads repositories.", "Read the repository.",
		agents.SubagentOptions{Tools: []agents.Tool{readRepo(t)}})
	require.NoError(t, err)
	agent, model := scripted(t, newAgent(t, agents.WithSubagents(researcher)),
		script.RunTypescript("async function main() { return await tools.agents.spawn({name: 'r1', message: 'Read', "+
			"config_name: 'researcher'}); }"),
		script.Call("read_repo", map[string]any{"path": "README.md"}),
		script.Reply("Read."),
		script.Call("wait", map[string]any{"timeout_ms": 1000}),
		script.Reply("Done."))
	// Only the root's tools and hooks must have their inputs at the start, as in Python (see the subagent_tool
	// case of the oracle); a subagent's tool reads what the root was given.
	session, err := agent.StartSession(ctx, agents.WithSessionInputs(map[string]agents.SessionInput{
		"repository": repoInput{Name: "openaws"}}))
	require.NoError(t, err)
	_, _, err = session.Run(ctx, agents.UserText("Go"))
	require.NoError(t, err)
	var transcripts []string
	for n := range model.Used() {
		transcripts = append(transcripts, model.Transcript(n)...)
	}
	assert.Contains(t, strings.Join(transcripts, "\n"), "tool: openaws")
}

func TestAReopenedSessionKeepsItsInputs(t *testing.T) {
	saved := map[string][]byte{}
	journals := agents.JournalFactory(func(sessionID string) (agents.Journal, error) {
		return memoryJournal{saved: saved, id: sessionID}, nil
	})
	model := script.NewScriptedModel(script.Call("read_repo", map[string]any{"path": "a"}), script.Reply("First."),
		script.Call("read_repo", map[string]any{"path": "b"}), script.Reply("Second."))
	base, err := newAgent(t, agents.WithTools(readRepo(t))).Override(model)
	require.NoError(t, err)

	first, err := agents.NewLocalRuntime(agents.LocalRuntimeOptions{Journals: journals})
	require.NoError(t, err)
	session, err := base.OnRuntime(first).StartSession(ctx, agents.WithSessionInputs(map[string]agents.SessionInput{
		"repository": repoInput{Name: "openaws"}}))
	require.NoError(t, err)
	_, _, err = session.Run(ctx, agents.UserText("Hi"))
	require.NoError(t, err)
	first.Close()

	second := newRuntime(t, agents.LocalRuntimeOptions{Journals: journals})
	reopened, err := base.OnRuntime(second).GetSession(ctx, session.ID())
	require.NoError(t, err)
	state, _, err := reopened.Run(ctx, agents.UserText("Again"))
	require.NoError(t, err)
	assert.Equal(t, "Second.", text(completed(t, state)))
	assert.Contains(t, model.Transcript(3), "tool: openaws")
}
