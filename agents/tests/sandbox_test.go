package tests

import (
	"context"
	mathrand "math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
)

func TestNetworkAndEgressValidation(t *testing.T) {
	network, err := agents.AllowNetwork("API.Example.com", "api.example.com", "10.0.0.1:8443")
	require.NoError(t, err)
	assert.Equal(t, []string{"api.example.com", "10.0.0.1:8443"}, network.Hosts)
	assert.True(t, network.Reaches("api.example.com"))
	assert.False(t, network.Reaches("other.example.com"))

	_, err = agents.AllowNetwork()
	assert.Equal(t, "Network.allow needs at least one host; use Network.none() instead", sdkMessage(t, err))
	_, err = agents.AllowNetwork("https://x.example")
	assert.Equal(t, "Invalid host 'https://x.example': expected a host name or IP address, with an optional :port",
		sdkMessage(t, err))
	err = agents.Network{Mode: agents.NetworkAll, Hosts: []string{"a.example"}}.Validate()
	assert.Equal(t, "hosts is only valid with Network.allow, not Network.all()", sdkMessage(t, err))

	_, err = agents.EgressCustomPolicy("not-an-ip")
	assert.Equal(t, "Invalid allow_cidrs entry 'not-an-ip': expected an IP address or CIDR", sdkMessage(t, err))
	_, err = agents.EgressCustomPolicy()
	assert.Equal(t, "EgressPolicy.custom needs at least one CIDR; use Network.none() instead", sdkMessage(t, err))
}

func TestMistralSandboxValidation(t *testing.T) {
	allow, err := agents.AllowNetwork("a.example")
	require.NoError(t, err)
	_, err = agents.NewMistralSandbox(agents.MistralSandboxOptions{Network: &allow})
	assert.Equal(t, "MistralSandbox does not support Network.allow(); pass network=Network.none() or "+
		"network=Network.all()", sdkMessage(t, err))

	open, _ := agents.EgressCustomPolicy("0.0.0.0/0")
	_, err = agents.NewMistralSandbox(agents.MistralSandboxOptions{Egress: &open})
	assert.Equal(t, "MistralSandbox(egress=EgressPolicy.custom(...)) cannot open every address; pass "+
		"network=Network.all() instead", sdkMessage(t, err))

	block := agents.EgressBlockAllPolicy()
	_, err = agents.NewMistralSandbox(agents.MistralSandboxOptions{Egress: &block})
	assert.Contains(t, sdkMessage(t, err), "MistralSandbox(egress=...) takes only EgressPolicy.custom")

	_, err = agents.NewMistralSandbox(agents.MistralSandboxOptions{HeaderBindings: []agents.SandboxHeaderBinding{
		agents.MistralApiBinding{}}})
	assert.Equal(t, "MistralSandbox: agents.MistralApiBinding needs network access to the Mistral API, which "+
		"Network.none() blocks; pass network=Network.all()", sdkMessage(t, err))

	all := agents.AllNetwork()
	_, err = agents.NewMistralSandbox(agents.MistralSandboxOptions{Network: &all, HeaderBindings: []agents.SandboxHeaderBinding{
		agents.GitHubBinding{AllRepos: true}, agents.GitHubBinding{Repos: []string{"a/b"}}}})
	assert.Equal(t, "MistralSandbox accepts at most one agents.GitHubBinding", sdkMessage(t, err))

	_, err = agents.NewMistralSandbox(agents.MistralSandboxOptions{Network: &all, HeaderBindings: []agents.SandboxHeaderBinding{
		agents.HeaderBinding{Host: "a.example:8443", Header: "X-Key", SecretName: "KEY"}}})
	assert.Equal(t, "MistralSandbox: agents.HeaderBinding host 'a.example:8443' names a port; MistralSandbox adds "+
		"headers only on the default HTTPS port, so pass the host alone", sdkMessage(t, err))

	_, err = agents.NewMistralSandbox(agents.MistralSandboxOptions{Network: &all, HeaderBindings: []agents.SandboxHeaderBinding{
		agents.HeaderBinding{Host: "a.example", Header: "Host", SecretName: "KEY"}}})
	assert.Equal(t, "Header 'Host' frames the request or is hop-by-hop; it cannot carry a secret", sdkMessage(t, err))

	_, err = agents.NewMistralSandbox(agents.MistralSandboxOptions{Cmd: []string{"run"}})
	assert.Equal(t, "MistralSandbox(cmd=...) needs entrypoint=...: pass the image's ENTRYPOINT too", sdkMessage(t, err))

	_, err = agents.NewMistralSandbox(agents.MistralSandboxOptions{Access: "admin"})
	assert.Equal(t, "Sandbox access must be one of ('none', 'files', 'full'), not 'admin'", sdkMessage(t, err))

	sandbox, err := agents.NewMistralSandbox(agents.MistralSandboxOptions{Network: &all,
		HeaderBindings: []agents.SandboxHeaderBinding{agents.GitHubBinding{Repos: []string{"tguidoux/openaws"}}}})
	require.NoError(t, err)
	assert.True(t, sandbox.SupportsBackgroundProcesses())
	assert.Equal(t, agents.EgressAllowAll, sandbox.EgressPolicy().Mode)
	assert.True(t, sandbox.IsExecutable())
}

func TestOtherSandboxes(t *testing.T) {
	none, err := agents.NewNoSandbox()
	require.NoError(t, err)
	assert.False(t, none.IsExecutable())

	allow, _ := agents.AllowNetwork("a.example")
	_, err = agents.NewLocalDockerSandbox(agents.LocalDockerSandboxOptions{Network: &allow})
	assert.Equal(t, "LocalDockerSandbox does not support Network.allow(); pass network=Network.none() or "+
		"network=Network.all()", sdkMessage(t, err))

	bashkit, err := agents.NewBashkitSandbox(agents.BashkitSandboxOptions{Network: &allow})
	require.NoError(t, err)
	assert.True(t, bashkit.BlockPrivateIPs)

	_, err = agents.NewBashkitSandbox(agents.BashkitSandboxOptions{HeaderBindings: []agents.SandboxHeaderBinding{
		agents.GitHubBinding{AllRepos: true}}})
	assert.Equal(t, "BashkitSandbox does not support agents.GitHubBinding", sdkMessage(t, err))

	noNetwork := agents.NoNetwork()
	_, err = agents.NewDangerousLocalSandbox(agents.DangerousLocalSandboxOptions{Network: &noNetwork})
	assert.Equal(t, "DangerousLocalSandbox runs on the host, so it always has the host's network and cannot enforce "+
		"another policy: remove the network argument", sdkMessage(t, err))
	hook := agents.SandboxHookFuncs{ChangesHostState: true,
		Create: func(context.Context, *agents.SandboxCallbackContext) error { return nil }}
	_, err = agents.NewDangerousLocalSandbox(agents.DangerousLocalSandboxOptions{Hooks: []agents.SandboxHook{hook}})
	assert.Equal(t, "DangerousLocalSandbox runs on the host, so it refuses agents.SandboxHookFuncs: it would change "+
		"the host user's own configuration", sdkMessage(t, err))
	local, err := agents.NewDangerousLocalSandbox(agents.DangerousLocalSandboxOptions{Workspace: "/tmp/w"})
	require.NoError(t, err)
	assert.False(t, local.DeleteOnCleanup)
	assert.Equal(t, agents.NetworkAll, local.Network().Mode)
}

func TestSkills(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "skills", "review")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "scripts"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("# Review"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "scripts", "run.sh"), []byte("#!/bin/sh"), 0o755))
	bundle, err := agents.LocalSkillBundleFromDirectory(dir)
	require.NoError(t, err)
	require.Len(t, bundle.Files, 2)
	assert.Equal(t, "SKILL.md", bundle.Files[0].Path)
	assert.True(t, bundle.Files[1].Executable)

	_, err = agents.LocalSkillBundleFromDirectory(t.TempDir())
	assert.Contains(t, sdkMessage(t, err), "is not a skill directory: it has no SKILL.md.")

	workspace, err := agents.NewSandboxWorkspaceSkills("/repo/")
	require.NoError(t, err)
	assert.Equal(t, "/repo", workspace.Root)
	assert.Equal(t, agents.DefaultSkillDirs, workspace.Dirs)
	_, err = agents.NewSandboxWorkspaceSkills("", "../up")
	assert.Equal(t, "file path must stay under the root: '../up'", sdkMessage(t, err))

	_, err = agents.New("m", agents.WithSkills(bundle), agents.WithBuiltins(agents.Builtins{Skills: agents.Bool(false)}))
	assert.Equal(t, "Agent 'default_agent' sets skills= but has agents.Builtins(skills=False), so the model cannot "+
		"use them. Remove skills=, or remove skills=False from builtins=", sdkMessage(t, err))

	_, err = agents.New("m", agents.WithSkills(agents.NewAllRegistrySkills(), agents.NewAllRegistrySkills()))
	assert.Equal(t, "Harness skills accept at most one all_registry_skills() selection", sdkMessage(t, err))
}

type fixedClock struct{ at time.Time }

func (f fixedClock) Now() time.Time                           { return f.at }
func (fixedClock) UUID4() string                              { return "00000000-0000-4000-8000-000000000000" }
func (fixedClock) Random() *mathrand.Rand                     { return mathrand.New(mathrand.NewPCG(1, 2)) }
func (fixedClock) Sleep(context.Context, time.Duration) error { return nil }

func TestDeterminism(t *testing.T) {
	ctx := context.Background()
	assert.Regexp(t, `^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`, agents.UUID4(ctx))
	assert.Equal(t, time.UTC, agents.Now(ctx).Location())
	assert.NotNil(t, agents.Random(ctx))
	assert.NoError(t, agents.Sleep(ctx, 0))

	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	assert.ErrorIs(t, agents.Sleep(cancelled, time.Hour), context.Canceled)

	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	workflow := agents.WithDeterminism(ctx, fixedClock{at})
	assert.Equal(t, at, agents.Now(workflow))
	assert.Equal(t, "00000000-0000-4000-8000-000000000000", agents.UUID4(workflow))
}
