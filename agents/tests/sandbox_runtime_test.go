package tests

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	script "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
)

// toolResultText returns the text of the tool result entry at index of the session's history.
func toolResultText(t *testing.T, agent *agents.Agent, state agents.TurnState, index int) string {
	t.Helper()
	session, err := agent.Session(state.Record().SessionID)
	require.NoError(t, err)
	entries, err := session.History(ctx)
	require.NoError(t, err)
	require.Greater(t, len(entries), index)
	result, ok := entries[index].(agents.ToolResultEntry)
	require.True(t, ok, "entry %d is %T", index, entries[index])
	return result.Content.Text()
}

// TestSandboxToolsOnDangerousLocal runs the built-in file and shell tools on the host sandbox.
func TestSandboxToolsOnDangerousLocal(t *testing.T) {
	t.Setenv("ALLOW_DANGEROUS_LOCAL_HOST", "1")
	workspace := t.TempDir()
	box, err := agents.NewDangerousLocalSandbox(agents.DangerousLocalSandboxOptions{Workspace: workspace})
	require.NoError(t, err)
	agent, model := scripted(t, newAgent(t, agents.WithEnvironment(box)),
		script.Call("write_file", map[string]any{"file_path": "notes/hello.txt", "content": "hello\nworld\n"}),
		script.Call("read_file", map[string]any{"file_path": "notes/hello.txt"}),
		script.Call("edit", map[string]any{"file_path": "notes/hello.txt", "old_string": "world", "new_string": "sandbox"}),
		script.Call("bash", map[string]any{"command": "cat notes/hello.txt"}),
		script.Reply("done"))
	state, err := agent.Run(ctx, agents.UserText("Write a file"))
	require.NoError(t, err)
	assert.Equal(t, "done", text(completed(t, state)))
	require.NoError(t, model.AssertConsumed())
	data, err := os.ReadFile(filepath.Join(workspace, "notes", "hello.txt"))
	require.NoError(t, err)
	assert.Equal(t, "hello\nsandbox\n", string(data))
	assert.Contains(t, toolResultText(t, agent, state, 2), "hello")
	assert.Contains(t, toolResultText(t, agent, state, 8), "hello\\nsandbox")
}

// TestSandboxToolsOnBashkit runs the same tools in the virtual bash.
func TestSandboxToolsOnBashkit(t *testing.T) {
	box, err := agents.NewBashkitSandbox(agents.BashkitSandboxOptions{})
	require.NoError(t, err)
	agent, model := scripted(t, newAgent(t, agents.WithEnvironment(box)),
		script.Call("write_file", map[string]any{"file_path": "hello.txt", "content": "hello\n"}),
		script.Call("bash", map[string]any{"command": "cat hello.txt && echo from bash"}),
		script.Reply("done"))
	state, err := agent.Run(ctx, agents.UserText("Run"))
	require.NoError(t, err)
	assert.Equal(t, "done", text(completed(t, state)))
	require.NoError(t, model.AssertConsumed())
	assert.Contains(t, toolResultText(t, agent, state, 2), "hello")
	assert.Contains(t, toolResultText(t, agent, state, 4), "from bash")
}

// TestSandboxHookRunsAndSandboxIsReleased runs a sandbox hook on create and destroy, and checks the workspace
// goes away with the session.
func TestSandboxHookRunsAndSandboxIsReleased(t *testing.T) {
	t.Setenv("ALLOW_DANGEROUS_LOCAL_HOST", "1")
	events := []string{}
	hook := agents.SandboxHookFuncs{
		Create: func(ctx context.Context, sc *agents.SandboxCallbackContext) error {
			result, err := sc.Sandbox().Execute(ctx, "echo created", agents.ExecuteOptions{})
			if err != nil {
				return err
			}
			events = append(events, result.Stdout)
			return nil
		},
		Destroy: func(ctx context.Context, sc *agents.SandboxCallbackContext) error {
			events = append(events, "destroyed")
			return nil
		},
	}
	box, err := agents.NewDangerousLocalSandbox(agents.DangerousLocalSandboxOptions{Hooks: []agents.SandboxHook{hook}})
	require.NoError(t, err)
	agent, _ := scripted(t, newAgent(t, agents.WithEnvironment(box)), script.Reply("ok"))
	_, err = agent.Run(ctx, agents.UserText("hi"))
	require.NoError(t, err)
	// The sandbox is created on the first tool call; a turn without one leaves the hooks alone.
	assert.Empty(t, events)
	agent, _ = scripted(t, newAgent(t, agents.WithEnvironment(box)), script.Call("bash", map[string]any{"command": "true"}),
		script.Reply("ok"))
	state, err := agent.Run(ctx, agents.UserText("hi"))
	require.NoError(t, err)
	assert.Equal(t, []string{"created\n"}, events)
	// The sandbox lives as long as the session: cancelling it releases the sandbox.
	session, err := agent.Session(state.Record().SessionID)
	require.NoError(t, err)
	require.NoError(t, session.Cancel(ctx))
	assert.Equal(t, []string{"created\n", "destroyed"}, events)
}

// TestNoSandboxHasNoTools gives the model no file or shell tool.
func TestNoSandboxHasNoTools(t *testing.T) {
	agent, model := scripted(t, newAgent(t), script.Reply("ok"))
	_, err := agent.Run(ctx, agents.UserText("hi"))
	require.NoError(t, err)
	assert.NotContains(t, model.ToolNames(0), "bash")
	assert.NotContains(t, model.ToolNames(0), "read_file")
}

// TestSandboxFilesAccess gives "files" the file tools but no bash.
func TestSandboxFilesAccess(t *testing.T) {
	t.Setenv("ALLOW_DANGEROUS_LOCAL_HOST", "1")
	box, err := agents.NewDangerousLocalSandbox(agents.DangerousLocalSandboxOptions{Workspace: t.TempDir(),
		Access: agents.SandboxAccessFiles})
	require.NoError(t, err)
	agent, model := scripted(t, newAgent(t, agents.WithEnvironment(box)), script.Reply("ok"))
	_, err = agent.Run(ctx, agents.UserText("hi"))
	require.NoError(t, err)
	names := model.ToolNames(0)
	assert.Contains(t, names, "read_file")
	assert.NotContains(t, names, "bash")
}

func TestBashTimeoutOption(t *testing.T) {
	t.Setenv("ALLOW_DANGEROUS_LOCAL_HOST", "1")
	box, err := agents.NewDangerousLocalSandbox(agents.DangerousLocalSandboxOptions{Workspace: t.TempDir()})
	require.NoError(t, err)
	agent, model := scripted(t, newAgent(t, agents.WithEnvironment(box),
		agents.WithBashTimeout(agents.BashTimeout{DefaultSeconds: 7, MaxSeconds: 8})),
		script.Call("bash", map[string]any{"command": "sleep 20", "timeout_seconds": 1}), script.Reply("ok"))
	start := time.Now()
	state, err := agent.Run(ctx, agents.UserText("hi"))
	require.NoError(t, err)
	assert.Less(t, time.Since(start), 10*time.Second)
	result := toolResultText(t, agent, state, 2)
	var structured map[string]any
	require.NoError(t, json.Unmarshal([]byte(result), &structured))
	assert.Equal(t, float64(124), structured["returncode"])
	_ = model
}

// TestDangerousLocalRefusesWithoutConsent fails the tool call when the environment does not allow the host.
func TestDangerousLocalRefusesWithoutConsent(t *testing.T) {
	t.Setenv("ALLOW_DANGEROUS_LOCAL_HOST", "")
	box, err := agents.NewDangerousLocalSandbox(agents.DangerousLocalSandboxOptions{Workspace: t.TempDir()})
	require.NoError(t, err)
	agent, _ := scripted(t, newAgent(t, agents.WithEnvironment(box)),
		script.Call("bash", map[string]any{"command": "true"}), script.Reply("ok"))
	state, err := agent.Run(ctx, agents.UserText("hi"))
	require.NoError(t, err)
	assert.Contains(t, toolResultText(t, agent, state, 2), "ALLOW_DANGEROUS_LOCAL_HOST=1")
}

func TestBashkitNetworkPolicy(t *testing.T) {
	box, err := agents.NewBashkitSandbox(agents.BashkitSandboxOptions{})
	require.NoError(t, err)
	assert.Equal(t, agents.NetworkNone, box.Network().Mode)
	allowed, err := agents.NewBashkitSandbox(agents.BashkitSandboxOptions{Network: &agents.Network{Mode: agents.NetworkAllow,
		Hosts: []string{"api.example.com"}}})
	require.NoError(t, err)
	assert.Equal(t, agents.NetworkAllow, allowed.Network().Mode)
}

func TestBlokhusAndSocketDeclarations(t *testing.T) {
	blokhus, err := agents.NewBlokhusSandbox(agents.BlokhusSandboxOptions{})
	require.NoError(t, err)
	assert.True(t, blokhus.IsExecutable())
	_, err = agents.NewBlokhusSandbox(agents.BlokhusSandboxOptions{MistralSandboxOptions: agents.MistralSandboxOptions{
		InstanceType: ptr("2xlarge")}})
	assert.EqualError(t, err, "BlokhusSandbox does not size instance type '2xlarge'")

	served, err := agents.NewSocketSandbox("/tmp/agents.sock", agents.SocketSandboxOptions{})
	require.NoError(t, err)
	assert.Equal(t, "/tmp/agents.sock", served.Path)
	assert.Equal(t, agents.NetworkAll, served.Network().Mode)
	_, err = agents.NewSocketSandbox("  ", agents.SocketSandboxOptions{})
	assert.Error(t, err)
}

// TestBlokhusAuthoringMessages checks BlokhusSandbox's validation against Python 1.2.1's messages: the pydantic
// field constraints of BlokhusVolume and checkpoint_tag, and check_volumes's sorted names.
func TestBlokhusAuthoringMessages(t *testing.T) {
	newWith := func(options agents.BlokhusSandboxOptions) error {
		_, err := agents.NewBlokhusSandbox(options)
		return err
	}
	assert.Equal(t, "BlokhusVolume volume: String should have at least 1 character", sdkMessage(t,
		newWith(agents.BlokhusSandboxOptions{Volumes: []agents.BlokhusVolume{{Path: "/a"}}})))
	assert.Equal(t, "BlokhusVolume volume: String should have at most 255 characters", sdkMessage(t,
		newWith(agents.BlokhusSandboxOptions{Volumes: []agents.BlokhusVolume{{Volume: strings.Repeat("x", 256),
			Path: "/a"}}})))
	assert.Equal(t, "BlokhusSandbox mounts every mount of a volume read-only, or every one read-write: a, b",
		sdkMessage(t, newWith(agents.BlokhusSandboxOptions{Volumes: []agents.BlokhusVolume{{Volume: "b", Path: "/a"},
			{Volume: "b", Path: "/b", ReadOnly: true}, {Volume: "a", Path: "/c"},
			{Volume: "a", Path: "/d", ReadOnly: true}}})))
	setup := agents.MistralSandboxOptions{SetupScript: ptr("x")}
	for _, tag := range []string{"bad tag", "", "org/repo:v1"} {
		assert.Equal(t, "BlokhusSandbox checkpoint_tag: String should match pattern "+
			"'^[A-Za-z0-9][A-Za-z0-9._-]*(/[A-Za-z0-9][A-Za-z0-9._-]*)*$'", sdkMessage(t,
			newWith(agents.BlokhusSandboxOptions{MistralSandboxOptions: setup, CheckpointTag: ptr(tag)})), tag)
	}
	assert.Equal(t, "BlokhusSandbox checkpoint_tag: String should have at most 128 characters", sdkMessage(t,
		newWith(agents.BlokhusSandboxOptions{MistralSandboxOptions: setup, CheckpointTag: ptr(strings.Repeat("x", 129))})))
	require.NoError(t, newWith(agents.BlokhusSandboxOptions{MistralSandboxOptions: setup,
		CheckpointTag: ptr("team/base.v1")}))
}
