package tests

import (
	"context"
	"encoding/json"
	"errors"
	"path"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental"
	script "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
)

// memoryProvider is a CustomSandboxProvider over an in-memory filesystem; its commands only echo.
type memoryProvider struct {
	mu       sync.Mutex
	files    map[string][]byte
	events   []string
	commands []experimental.CustomSandboxExecuteRequest
}

func (p *memoryProvider) record(event string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.events = append(p.events, event)
}

func (p *memoryProvider) Create(context.Context) (string, error) {
	p.record("create")
	return "/work", nil
}

func (p *memoryProvider) Delete(context.Context) error {
	p.record("delete")
	return nil
}

func (p *memoryProvider) OnSessionStart(context.Context) error {
	p.record("start")
	return nil
}

func (p *memoryProvider) OnSessionEnd(context.Context) error {
	p.record("end")
	return nil
}

func (p *memoryProvider) Execute(_ context.Context, request experimental.CustomSandboxExecuteRequest) (
	experimental.CustomSandboxExecuteResult, error) {
	p.mu.Lock()
	p.commands = append(p.commands, request)
	p.mu.Unlock()
	return experimental.CustomSandboxExecuteResult{Stdout: "ran: " + request.Command}, nil
}

func (p *memoryProvider) ReadFile(_ context.Context, request experimental.CustomSandboxReadFileRequest) (
	experimental.CustomSandboxReadFileResult, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	content, ok := p.files[request.Path]
	if !ok {
		return experimental.CustomSandboxReadFileResult{}, experimental.ErrSandboxFileNotFound
	}
	return experimental.NewCustomSandboxReadFileResult(content), nil
}

func (p *memoryProvider) WriteFiles(ctx context.Context, request experimental.CustomSandboxWriteFilesRequest) (
	experimental.CustomSandboxWriteFilesResult, error) {
	resolved, err := experimental.ResolveFileSource(ctx, request.Source)
	if err != nil {
		return experimental.CustomSandboxWriteFilesResult{}, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, file := range resolved.Files {
		p.files[path.Join(request.Root, file.Path)] = file.Content
	}
	return experimental.CustomSandboxWriteFilesResult{Root: request.Root + "/", SourceResult: resolved.Result}, nil
}

func newMemorySandbox(t *testing.T, providers *[]*memoryProvider) *experimental.CustomSandbox {
	t.Helper()
	box, err := experimental.NewCustomSandbox(func() (experimental.CustomSandboxProvider, error) {
		provider := &memoryProvider{files: map[string][]byte{}}
		*providers = append(*providers, provider)
		return provider, nil
	}, experimental.CustomSandboxOptions{Name: "MemorySandbox",
		SupportedNetwork: []agents.NetworkMode{agents.NetworkNone}})
	require.NoError(t, err)
	return box
}

// TestCustomSandboxRunsTheTools runs the built-in tools on a provider the author wrote: each Session gets its own
// provider, created on first use, told when the Session starts and ends, and deleted with it.
func TestCustomSandboxRunsTheTools(t *testing.T) {
	var providers []*memoryProvider
	box := newMemorySandbox(t, &providers)
	agent, model := scripted(t, newAgent(t, agents.WithEnvironment(box)),
		script.Call("write_file", map[string]any{"file_path": "notes.txt", "content": "hello"}),
		script.Call("read_file", map[string]any{"file_path": "notes.txt"}),
		script.Call("bash", map[string]any{"command": "ls"}),
		script.Reply("done"))
	state, err := agent.Run(ctx, agents.UserText("go"))
	require.NoError(t, err)
	assert.Equal(t, "done", text(completed(t, state)))
	require.NoError(t, model.AssertConsumed())
	require.Len(t, providers, 1)
	provider := providers[0]
	assert.Equal(t, []byte("hello"), provider.files["/work/notes.txt"])
	assert.Contains(t, toolResultText(t, agent, state, 4), "hello")
	assert.Contains(t, toolResultText(t, agent, state, 6), "ran: ls")
	var bash *experimental.CustomSandboxExecuteRequest
	for i := range provider.commands {
		if provider.commands[i].OperationName == "bash" {
			bash = &provider.commands[i]
		}
	}
	require.NotNil(t, bash)
	assert.Equal(t, "/work", bash.Cwd)
	assert.Equal(t, "retry_safe", bash.RetryMode)
	assert.True(t, bash.RedactStdoutJSON)
	assert.NotNil(t, bash.Arguments)
	assert.NotNil(t, bash.Env)

	session, err := agent.Session(state.Record().SessionID)
	require.NoError(t, err)
	require.NoError(t, session.Cancel(ctx))
	assert.Equal(t, []string{"start", "create", "end", "delete"}, provider.events)
}

// TestCustomSandboxDeclarations checks the policy checks against Python 1.2.1's CustomSandbox messages.
func TestCustomSandboxDeclarations(t *testing.T) {
	provider := func() (experimental.CustomSandboxProvider, error) { return &memoryProvider{}, nil }
	_, err := experimental.NewCustomSandbox(provider, experimental.CustomSandboxOptions{Name: "A"})
	assert.Equal(t, "A declares no network policy it can enforce; set A.supported_network", sdkMessage(t, err))
	all := agents.AllNetwork()
	_, err = experimental.NewCustomSandbox(provider, experimental.CustomSandboxOptions{Name: "A", Network: &all})
	assert.Equal(t, "A declares no network policy it can enforce; set A.supported_network", sdkMessage(t, err))

	_, err = experimental.NewCustomSandbox(provider, experimental.CustomSandboxOptions{Name: "B",
		SupportedNetwork: []agents.NetworkMode{agents.NetworkNone, agents.NetworkAll},
		HeaderBindings:   []agents.SandboxHeaderBinding{agents.HeaderBinding{Host: "a.com", Header: "X", SecretName: "s"}}})
	assert.Equal(t, "B does not support agents.HeaderBinding", sdkMessage(t, err))

	files, err := experimental.NewCustomSandbox(provider, experimental.CustomSandboxOptions{Name: "C",
		SupportedNetwork: []agents.NetworkMode{agents.NetworkNone}, SupportedAccess: agents.SandboxAccessFiles})
	require.NoError(t, err)
	assert.Equal(t, agents.SandboxAccessFiles, files.Access())
	_, err = experimental.NewCustomSandbox(provider, experimental.CustomSandboxOptions{Name: "C",
		SupportedNetwork: []agents.NetworkMode{agents.NetworkNone}, SupportedAccess: agents.SandboxAccessFiles,
		Access: agents.SandboxAccessFull})
	assert.Equal(t, "C supports access up to 'files', not 'full'", sdkMessage(t, err))

	box, err := experimental.NewCustomSandbox(provider, experimental.CustomSandboxOptions{
		SupportedNetwork: []agents.NetworkMode{agents.NetworkNone}})
	require.NoError(t, err)
	assert.Equal(t, "/workspace", box.Workspace())
	assert.True(t, box.DeleteOnCleanup())
	assert.False(t, box.SupportsBackgroundProcesses())
	assert.Equal(t, agents.SandboxAccess(""), box.Access())
	assert.True(t, box.IsExecutable())
}

// echoOnly is a provider without files: the SDK cannot write into it.
type echoOnly struct{}

func (echoOnly) Create(context.Context) (string, error) { return "/workspace", nil }
func (echoOnly) Execute(context.Context, experimental.CustomSandboxExecuteRequest) (
	experimental.CustomSandboxExecuteResult, error) {
	return experimental.CustomSandboxExecuteResult{}, nil
}

// TestCustomSandboxWithoutFiles refuses the file tools with Python's NotImplementedError messages: write_file
// checks the file first, so read_file's message comes first.
func TestCustomSandboxWithoutFiles(t *testing.T) {
	box, err := experimental.NewCustomSandbox(func() (experimental.CustomSandboxProvider, error) {
		return echoOnly{}, nil
	}, experimental.CustomSandboxOptions{Name: "Echo", SupportedNetwork: []agents.NetworkMode{agents.NetworkNone}})
	require.NoError(t, err)
	agent, _ := scripted(t, newAgent(t, agents.WithEnvironment(box)),
		script.Call("write_file", map[string]any{"file_path": "a.txt", "content": "x"}), script.Reply("done"))
	state, err := agent.Run(ctx, agents.UserText("go"))
	require.NoError(t, err)
	assert.Contains(t, toolResultText(t, agent, state, 2), "Echo.read_file() is not implemented")
}

// TestSandboxExists mirrors experimental.sandbox_exists: false without a sandbox, TypeError's message for another
// value.
func TestSandboxExists(t *testing.T) {
	exists, err := experimental.SandboxExists(agents.LocalToolCallbackContext())
	require.NoError(t, err)
	assert.False(t, exists)
	_, err = experimental.SandboxExists(struct{}{})
	assert.Equal(t, "sandbox_exists() takes a tool's or a hook's ctx, not struct {}", sdkMessage(t, err))
	_, err = experimental.SandboxExists(agents.NewSandboxCallbackContext(nil, nil))
	assert.Equal(t, "sandbox_exists() takes a tool's or a hook's ctx, not SandboxCallbackContext", sdkMessage(t, err))
}

// TestResolveFileSourceMessages checks resolve_file_source's errors against Python's.
func TestResolveFileSourceMessages(t *testing.T) {
	_, err := experimental.ResolveFileSource(ctx, experimental.FileSource{Resolver: "nope"})
	assert.EqualError(t, err, "no file resolver named 'nope' is registered on this worker")
	refs, _ := json.Marshal([]map[string]string{{"path": "a", "content": "1"}, {"path": "./a", "content": "2"}})
	_, err = experimental.ResolveFileSource(ctx, experimental.FileSource{Resolver: "inline", Refs: refs})
	assert.EqualError(t, err, "file source 'inline' returned 'a' twice")
	refs, _ = json.Marshal([]map[string]string{{"path": "../a", "content": "1"}})
	_, err = experimental.ResolveFileSource(ctx, experimental.FileSource{Resolver: "inline", Refs: refs})
	assert.EqualError(t, err, "file path must stay under the root: '../a'")
	refs, _ = json.Marshal([]map[string]string{{"path": "x/y", "content": "hi"}})
	resolved, err := experimental.ResolveFileSource(ctx, experimental.FileSource{Resolver: "inline", Refs: refs})
	require.NoError(t, err)
	require.Len(t, resolved.Files, 1)
	assert.Equal(t, "x/y", resolved.Files[0].Path)
	assert.Equal(t, "hi", string(resolved.Files[0].Content))
	assert.Equal(t, 0o644, int(resolved.Files[0].Mode()))
	assert.Equal(t, 0o555, int(experimental.ResolvedFile{Executable: true, ReadOnly: true}.Mode()))
	assert.True(t, errors.Is(experimental.ErrSandboxFileNotFound, agents.ErrSandboxFileNotFound))
}
