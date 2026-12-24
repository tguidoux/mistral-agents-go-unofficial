package agents

import (
	"context"
	cryptoRand "crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox/bashkit"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox/blokhus"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox/localdocker"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox/localhost"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox/mistral"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox/socket"
)

// The built-in file and shell tools of a sandbox (Python harness file_system.* tools and assembly/sandbox.py).
// Every sandbox kind runs them on its internal/sandbox runtime: the host, a Docker container, the virtual bash,
// Mistral Cloud, Blokhus or a sandbox served on a socket. NoSandbox has no tools.

// The bash timeouts the Agent docstring gives: 120 seconds when the call gives none, at most 300.
const (
	defaultBashSeconds = 120
	maxBashSeconds     = 300
)

// sandboxHost is the sandbox of one session tree: the manager that provisions the runtime and runs the hooks
// around it. It is the harness.SandboxHost the runtime releases when the session ends.
type sandboxHost struct {
	manager *sandbox.Manager
}

// Stop releases the sandbox: the hooks' on_destroy, then the sandbox's own deletion.
func (h *sandboxHost) Stop(ctx context.Context) error { return h.manager.Stop(ctx) }

// Release frees the sandbox while its Session stays open; the next tool call provisions a new one.
func (h *sandboxHost) Release(ctx context.Context) error { return h.manager.Release(ctx) }

// SandboxManager is the manager that provisions the session's sandbox, so a host can observe its provisioning
// and keep it past a loss (Python SandboxResource.on_provisioning and its durability).
func (h *sandboxHost) SandboxManager() *sandbox.Manager { return h.manager }

// sandboxRuntime is what one sandbox declaration compiles to (Python compile_sandbox).
type sandboxRuntime struct {
	// Build returns a fresh runtime; it is called once per generation of the sandbox.
	Build func() sandbox.Runtime
	// Hooks are the sandbox hooks, adapted to the runtime.
	Hooks []sandbox.Hook
	// SupportsBackgroundProcesses says whether the model may keep commands running.
	SupportsBackgroundProcesses bool
	// Session is told when the Session starts and ends, or nil.
	Session sandbox.SessionLifecycle
}

// compileSandbox turns the agent's sandbox declaration into what the session runs.
func compileSandbox(authored Sandbox) (*sandboxRuntime, error) {
	hooks, err := sandboxHooks(authored)
	if err != nil {
		return nil, err
	}
	compiled := &sandboxRuntime{Hooks: hooks}
	switch s := authored.(type) {
	case *NoSandbox:
		return nil, NewSdkError("NoSandbox runs no commands")
	case *DangerousLocalSandbox:
		def := localhost.Definition{Shell: string(s.Shell), Workspace: s.Workspace, DeleteOnCleanup: s.DeleteOnCleanup,
			DefaultExecTimeoutSeconds: derefInt(s.DefaultExecTimeoutSeconds)}
		compiled.SupportsBackgroundProcesses = true
		compiled.Build = func() sandbox.Runtime {
			// The driver asks the environment for ALLOW_DANGEROUS_LOCAL_HOST=1, as Python's does.
			return localhost.New(def)
		}
	case *LocalDockerSandbox:
		def := localdocker.Definition{Image: derefString(s.Image), Shell: string(s.Shell), Network: string(s.Network().Mode),
			DefaultExecTimeoutSeconds: derefInt(s.DefaultExecTimeoutSeconds),
			SetupScript:               derefString(s.SetupScript),
			SetupScriptTimeoutSeconds: derefInt(s.SetupScriptTimeoutSeconds)}
		compiled.SupportsBackgroundProcesses = s.SupportsBackgroundProcesses()
		compiled.Build = func() sandbox.Runtime { return localdocker.New(def, nil) }
	case *BashkitSandbox:
		def := bashkit.Definition{InstanceID: bashkitInstanceID(s.InstanceID), Network: bashkitNetwork(s)}
		compiled.SupportsBackgroundProcesses = true
		compiled.Build = func() sandbox.Runtime { return bashkit.New(def) }
	case *BlokhusSandbox:
		def, err := blokhusDefinition(s)
		if err != nil {
			return nil, err
		}
		compiled.SupportsBackgroundProcesses = s.SupportsBackgroundProcesses()
		compiled.Build = func() sandbox.Runtime {
			box, err := blokhus.New(def)
			if err != nil {
				return failedRuntime{err: err}
			}
			return box
		}
	case *MistralSandbox:
		def, err := mistralDefinition(s)
		if err != nil {
			return nil, err
		}
		settings, err := mistral.SettingsFromEnv()
		if err != nil {
			return nil, err
		}
		compiled.SupportsBackgroundProcesses = s.SupportsBackgroundProcesses()
		compiled.Build = func() sandbox.Runtime { return mistral.New(def, settings) }
	case *SocketSandbox:
		compiled.SupportsBackgroundProcesses = false
		compiled.Build = func() sandbox.Runtime { return socket.New(s.Path) }
	case *CustomSandbox:
		if err := s.compile(compiled); err != nil {
			return nil, err
		}
	default:
		return nil, NewSdkError("The local runtime does not support sandbox " + sandboxTypeName(authored))
	}
	return compiled, nil
}

// failedRuntime is the runtime of a sandbox whose declaration the driver refuses: every call fails at once.
type failedRuntime struct{ err error }

func (f failedRuntime) Workspace() string                 { return "" }
func (f failedRuntime) State() map[string]json.RawMessage { return nil }
func (f failedRuntime) Start(context.Context, sandbox.ProvisioningIdentity) error {
	return f.err
}
func (f failedRuntime) Stop(context.Context) error { return nil }
func (f failedRuntime) Execute(context.Context, sandbox.ExecuteRequest) (sandbox.ExecuteResult, error) {
	return sandbox.ExecuteResult{}, f.err
}
func (f failedRuntime) ReadFile(context.Context, sandbox.ReadFileRequest) (sandbox.ReadFileResult, error) {
	return sandbox.ReadFileResult{}, f.err
}
func (f failedRuntime) WriteFiles(context.Context, sandbox.WriteFilesRequest) (sandbox.WriteFilesResult, error) {
	return sandbox.WriteFilesResult{}, f.err
}

func derefString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func derefInt(value *int) int {
	if value == nil {
		return 0
	}
	return *value
}

func derefFloat(value *float64) float64 {
	if value == nil {
		return 0
	}
	return *value
}

func derefBool(value *bool) bool { return value != nil && *value }

// mistralDefinition is the Koyeb definition of a MistralSandbox (Python KoyebSandboxDefinition.of).
func mistralDefinition(s *MistralSandbox) (mistral.Definition, error) {
	o := s.Settings
	def := mistral.Definition{
		Image:                        derefString(o.Image),
		InstanceType:                 derefString(o.InstanceType),
		Region:                       derefString(o.Region),
		NamePrefix:                   derefString(o.NamePrefix),
		TTLSeconds:                   derefInt(o.TTLSeconds),
		IdleTimeoutSeconds:           derefInt(o.IdleTimeoutSeconds),
		DefaultExecTimeoutSeconds:    derefInt(o.DefaultExecTimeoutSeconds),
		Privileged:                   derefBool(o.Privileged),
		DockerDaemonEnabled:          derefBool(o.DockerDaemonEnabled),
		DockerDaemonNetworkMode:      derefString(o.DockerDaemonNetworkMode),
		EnableLightSleep:             derefBool(o.EnableLightSleep),
		SetupScript:                  derefString(o.SetupScript),
		SetupScriptTimeoutSeconds:    derefInt(o.SetupScriptTimeoutSeconds),
		ReadinessMaxRetries:          derefInt(o.ReadinessMaxRetries),
		ReadinessIntervalSeconds:     derefFloat(o.ReadinessIntervalSeconds),
		ReadinessProbeTimeoutSeconds: derefInt(o.ReadinessProbeTimeoutSeconds),
		WaitReadyTimeoutSeconds:      derefInt(o.WaitReadyTimeoutSeconds),
		EnableMesh:                   derefBool(o.EnableMesh),
		PreProvisionedSandboxID:      derefString(o.PreProvisionedSandboxID),
		Entrypoint:                   o.Entrypoint,
		Cmd:                          o.Cmd,
		LimitRuntimeMemory:           o.LimitRuntimeMemory,
	}
	integrations, err := proxyIntegrations(s.HeaderBindings(), s.secretOrigins)
	if err != nil {
		return mistral.Definition{}, err
	}
	def.Proxy = integrations
	return def, nil
}

// blokhusDefinition is the Blokhus definition of a BlokhusSandbox (Python BlokhusSandboxDefinition.from_authored).
func blokhusDefinition(s *BlokhusSandbox) (blokhus.Definition, error) {
	o := s.MistralSandbox.Settings
	def := blokhus.Definition{
		Image:                     derefString(o.Image),
		InstanceType:              derefString(o.InstanceType),
		NamePrefix:                derefString(o.NamePrefix),
		TTLSeconds:                derefInt(o.TTLSeconds),
		IdleTimeoutSeconds:        derefInt(o.IdleTimeoutSeconds),
		DefaultExecTimeoutSeconds: derefInt(o.DefaultExecTimeoutSeconds),
		DockerDaemonEnabled:       derefBool(o.DockerDaemonEnabled),
		SetupScript:               derefString(o.SetupScript),
		SetupScriptTimeoutSeconds: derefInt(o.SetupScriptTimeoutSeconds),
		PreProvisionedSandboxID:   derefString(o.PreProvisionedSandboxID),
		PrivateHosts:              s.PrivateHosts,
		LimitRuntimeMemory:        o.LimitRuntimeMemory,
		CheckpointTag:             s.CheckpointTag,
	}
	egress := s.EgressPolicy()
	def.Egress = sandbox.EgressPolicy{Mode: string(egress.Mode), AllowCIDRs: egress.AllowCIDRs}
	for _, volume := range s.Volumes {
		def.Volumes = append(def.Volumes, blokhus.Volume{Volume: volume.Volume, Path: volume.Path, Ref: volume.Ref,
			ReadOnly: volume.ReadOnly})
	}
	integrations, err := proxyIntegrations(s.HeaderBindings(), s.secretOrigins)
	if err != nil {
		return blokhus.Definition{}, err
	}
	def.Proxy = integrations
	return def, nil
}

// proxyIntegrations translates the header bindings Sandbox Proxy serves into its integrations (Python
// proxy_integrations).
func proxyIntegrations(bindings []SandboxHeaderBinding, origins map[string]MistralSecret) ([]sandbox.ProxyIntegration, error) {
	var integrations []sandbox.ProxyIntegration
	var rules []sandbox.SecretInjectionRule
	for _, binding := range bindings {
		header, ok := binding.(HeaderBinding)
		if !ok {
			continue
		}
		origin, declared := origins[header.SecretName]
		name, isWorkspace := origin.workspaceName()
		if !declared || !isWorkspace {
			return nil, NewSdkError("agents.HeaderBinding secret " + pyfmt.Repr(header.SecretName) +
				" has no workspace secret reference")
		}
		rules = append(rules, sandbox.SecretInjectionRule{Host: header.Host, PathPrefix: header.PathPrefix,
			SecretRef: sandbox.WorkspaceSecretRef{Scope: "workspace", Name: name}, Header: header.Header,
			Prefix: header.Prefix, Suffix: header.Suffix})
	}
	if len(rules) > 0 {
		integrations = append(integrations, sandbox.ProxyIntegration{Type: sandbox.ProxyIntegrationSecretInjection,
			Rules: rules})
	}
	for _, binding := range bindings {
		switch b := binding.(type) {
		case GitHubBinding:
			integrations = append(integrations, sandbox.ProxyIntegration{Type: sandbox.ProxyIntegrationGitHub,
				RepoWhitelist: b.Repos, AllAccessibleRepos: b.AllRepos, TTLSeconds: b.TTLSeconds, Host: b.Host})
		case MistralApiBinding:
			integrations = append(integrations, sandbox.ProxyIntegration{Type: sandbox.ProxyIntegrationMistralAPI,
				TTLSeconds: b.TTLSeconds})
		case WorkspaceHeaderBindings:
			integrations = append(integrations, sandbox.ProxyIntegration{Type: sandbox.ProxyIntegrationSecretInjection})
		}
	}
	return integrations, nil
}

// sandboxHooks adapts the agent's sandbox hooks to the runtime's.
func sandboxHooks(authored Sandbox) ([]sandbox.Hook, error) {
	var hooks []sandbox.Hook
	for _, hook := range authored.Hooks() {
		if hook == nil {
			return nil, NewSdkError("Sandbox hooks must subclass agents.SandboxHook")
		}
		hooks = append(hooks, sandboxHookAdapter{hook: hook})
	}
	return hooks, nil
}

// sandboxHookAdapter runs an agents.SandboxHook on the session's runtime.
type sandboxHookAdapter struct {
	hook SandboxHook
}

func (a sandboxHookAdapter) OnCreate(ctx context.Context, box *sandbox.HookSandbox) error {
	return a.hook.OnCreate(ctx, NewSandboxCallbackContext(&hookSandboxPort{box}, nil))
}

func (a sandboxHookAdapter) OnDestroy(ctx context.Context, box *sandbox.HookSandbox) error {
	return a.hook.OnDestroy(ctx, NewSandboxCallbackContext(&hookSandboxPort{box}, nil))
}

// hookSandboxPort is the agents.HookSandbox of a session's runtime.
type hookSandboxPort struct {
	box *sandbox.HookSandbox
}

func (p *hookSandboxPort) Workspace() string  { return p.box.Workspace() }
func (p *hookSandboxPort) IsExecutable() bool { return p.box.IsExecutable() }

func (p *hookSandboxPort) Execute(ctx context.Context, command string, options ExecuteOptions) (SandboxExecutionResult, error) {
	result, err := p.box.Execute(ctx, command, sandbox.ExecuteOptions{Cwd: options.Cwd,
		TimeoutSeconds: options.TimeoutSeconds, Env: options.Env})
	if err != nil {
		return SandboxExecutionResult{}, err
	}
	return SandboxExecutionResult{ExitCode: result.ExitCode, Stdout: result.Stdout, Stderr: result.Stderr}, nil
}

func (p *hookSandboxPort) ReadFile(ctx context.Context, path string, maxBytes int) ([]byte, error) {
	return p.box.ReadFile(ctx, path, maxBytes)
}

func (p *hookSandboxPort) WriteFile(ctx context.Context, name string, content []byte) (string, error) {
	return p.box.WriteFile(ctx, name, content)
}

// bashkitInstanceID names the virtual bash's host folders, one per session (Python _session_instance_id).
func bashkitInstanceID(instanceID *string) string {
	if instanceID != nil && *instanceID != "" {
		return *instanceID
	}
	var b [16]byte
	_, _ = cryptoRand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// bashkitNetwork is the network policy of the virtual bash (Python _bashkit_network): an allowed host is reached
// over HTTPS only.
func bashkitNetwork(s *BashkitSandbox) *bashkit.NetworkPolicy {
	network := s.Network()
	switch network.Mode {
	case NetworkNone:
		return nil
	case NetworkAll:
		return &bashkit.NetworkPolicy{AllowAll: true, BlockPrivateIPs: s.BlockPrivateIPs}
	}
	allow := make([]string, 0, len(network.Hosts))
	for _, host := range network.Hosts {
		allow = append(allow, "https://"+host)
	}
	return &bashkit.NetworkPolicy{Allow: allow, BlockPrivateIPs: s.BlockPrivateIPs}
}

// sessionDigest is the hash of a session ID that names its sandbox's folders.
func sessionDigest(sessionID string) string {
	sum := sha256.Sum256([]byte(sessionID))
	return hex.EncodeToString(sum[:])
}

// assembleSandboxTools builds the file and shell tools the sandbox's access level gives, and the host the
// runtime releases: none for "none" or NoSandbox, the file tools for "files", and bash and the process tools
// too for "full".
func assembleSandboxTools(authored Sandbox, timeout *BashTimeout) ([]*harness.ToolSpec, harness.SandboxHost, error) {
	if authored == nil || !authored.IsExecutable() {
		return nil, nil, nil
	}
	access := authored.Access()
	if access == "" {
		access = SandboxAccessFull
	}
	compiled, err := compileSandbox(authored)
	if err != nil {
		return nil, nil, err
	}
	host := &sandboxHost{manager: sandbox.NewManager(compiled.Build, compiled.Hooks)}
	host.manager.Session = compiled.Session
	if access == SandboxAccessNone {
		return nil, host, nil
	}
	timeouts := sandbox.BashTimeouts{DefaultSeconds: defaultBashSeconds, MaxSeconds: maxBashSeconds}
	if timeout != nil {
		timeouts = sandbox.BashTimeouts{DefaultSeconds: int(timeout.DefaultSeconds), MaxSeconds: int(timeout.MaxSeconds)}
	}
	tools := sandbox.NewTools(host.manager, sandbox.ToolAccess(access), timeouts)
	if compiled.SupportsBackgroundProcesses {
		tools = tools.WithProcesses()
	}
	specs := make([]*harness.ToolSpec, 0, 8)
	for _, tool := range tools.Specs() {
		specs = append(specs, sandboxToolSpec(tool))
	}
	return specs, host, nil
}

// sandboxToolSpec turns a sandbox tool into the harness's tool specification.
func sandboxToolSpec(tool sandbox.Tool) *harness.ToolSpec {
	annotations, _ := json.Marshal(ToolAnnotations{ReadOnlyHint: tool.ReadOnly})
	return &harness.ToolSpec{ID: tool.ID, ModelName: tool.Name, Kind: string(ApprovalToolBuiltin), Description: tool.Description,
		InputSchema: tool.InputSchema, Annotations: annotations, Run: func(ctx context.Context, call harness.ToolInvocation) harness.ToolOutcome {
			return sandboxOutcome(tool.Run(ctx, call.Arguments))
		}}
}

// sandboxOutcome turns a sandbox tool's result into the harness's.
func sandboxOutcome(outcome sandbox.Outcome) harness.ToolOutcome {
	result := harness.ToolOutcome{Content: harness.TextContent(outcome.Content), StructuredContent: outcome.Structured,
		IsError: outcome.IsError}
	if outcome.Code != "" {
		result.Error = &harness.ProtocolError{Code: outcome.Code, Message: outcome.Content}
	}
	return result
}

// builtinToolsOf returns the built-in sandbox tools among tools.
func builtinToolsOf(tools []*harness.ToolSpec) []*harness.ToolSpec {
	var builtins []*harness.ToolSpec
	for _, tool := range tools {
		if strings.HasPrefix(tool.ID, "file_system.") || strings.HasPrefix(tool.ID, "process.") {
			builtins = append(builtins, tool)
		}
	}
	return builtins
}

// filterSandboxTools keeps the tools a subagent's access level gives.
func filterSandboxTools(tools []*harness.ToolSpec, access SandboxAccess) []*harness.ToolSpec {
	if access == SandboxAccessFull || access == "" {
		return tools
	}
	var kept []*harness.ToolSpec
	for _, tool := range tools {
		if access == SandboxAccessFiles && strings.HasPrefix(tool.ID, "file_system.") && tool.ID != "file_system.bash" {
			kept = append(kept, tool)
		}
	}
	return kept
}
