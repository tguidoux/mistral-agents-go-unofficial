package agents

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/tguidoux/mistralai-agents-go/internal/pyfmt"
)

// Sandboxes mirror the declarations of vibe_agents.sdk.authoring.contracts (Sandbox, NoSandbox, MistralSandbox,
// LocalDockerSandbox, DangerousLocalSandbox, BashkitSandbox). They are declarations only: the runtime creates and
// runs them.

// Sandbox is where the agent's commands and files live: NoSandbox, MistralSandbox, LocalDockerSandbox,
// DangerousLocalSandbox or BashkitSandbox.
type Sandbox interface {
	// Network is the network the sandbox reaches.
	Network() Network
	// HeaderBindings are the headers its proxy adds to outbound requests.
	HeaderBindings() []SandboxHeaderBinding
	// Hooks run when the sandbox is created and destroyed.
	Hooks() []SandboxHook
	// Access is how much of the sandbox the model reaches, or "" for the sandbox's maximum.
	Access() SandboxAccess
	// IsExecutable reports whether the sandbox runs commands.
	IsExecutable() bool
	sandbox() *sandboxBase
}

// SandboxHook runs code in the sandbox when it is created, such as cloning a repository, and when it is destroyed.
type SandboxHook interface {
	OnCreate(ctx context.Context, sc *SandboxCallbackContext) error
	OnDestroy(ctx context.Context, sc *SandboxCallbackContext) error
}

// SandboxHookFuncs is a SandboxHook of functions; a nil function does nothing.
type SandboxHookFuncs struct {
	Create  func(ctx context.Context, sc *SandboxCallbackContext) error
	Destroy func(ctx context.Context, sc *SandboxCallbackContext) error
	// ChangesHostState marks a hook that changes the host user's own configuration, which DangerousLocalSandbox
	// refuses.
	ChangesHostState bool
}

// OnCreate runs Create.
func (h SandboxHookFuncs) OnCreate(ctx context.Context, sc *SandboxCallbackContext) error {
	if h.Create == nil {
		return nil
	}
	return h.Create(ctx, sc)
}

// OnDestroy runs Destroy.
func (h SandboxHookFuncs) OnDestroy(ctx context.Context, sc *SandboxCallbackContext) error {
	if h.Destroy == nil {
		return nil
	}
	return h.Destroy(ctx, sc)
}

type hostStateChanger interface{ changesHostState() bool }

func (h SandboxHookFuncs) changesHostState() bool { return h.ChangesHostState }

// HostStateChanger is a SandboxHook that changes state outside the workspace that the host would keep, such as the
// user's global git configuration (Python SandboxHook._changes_host_state). DangerousLocalSandbox refuses it.
type HostStateChanger interface {
	// ChangesHostState reports whether the hook changes the host user's own configuration.
	ChangesHostState() bool
}

// changesHostStateOf reports whether hook changes the host's state, through either marker.
func changesHostStateOf(hook SandboxHook) bool {
	if changer, ok := hook.(hostStateChanger); ok && changer.changesHostState() {
		return true
	}
	changer, ok := hook.(HostStateChanger)
	return ok && changer.ChangesHostState()
}

// SandboxExecutionResult is the result of a command run in the sandbox.
type SandboxExecutionResult struct {
	ExitCode int
	Stdout   string
	Stderr   string
}

// ExecuteOptions are the options of HookSandbox.Execute.
type ExecuteOptions struct {
	// Cwd defaults to the workspace.
	Cwd            string
	TimeoutSeconds int
	Env            map[string]string
}

// HookSandbox is the sandbox as a hook or a tool reaches it. The runtime provides it.
type HookSandbox interface {
	// Workspace is the sandbox's workspace directory, or "" when it has none.
	Workspace() string
	// IsExecutable reports whether the session has a sandbox that runs commands.
	IsExecutable() bool
	Execute(ctx context.Context, command string, options ExecuteOptions) (SandboxExecutionResult, error)
	// ReadFile reads at most maxBytes of path; a relative path is under the workspace.
	ReadFile(ctx context.Context, path string, maxBytes int) ([]byte, error)
	// WriteFile writes content to a file the hook names, and returns its path in the sandbox.
	WriteFile(ctx context.Context, name string, content []byte) (string, error)
}

// SandboxCallbackContext is the context a sandbox hook gets.
type SandboxCallbackContext struct {
	sandbox       HookSandbox
	agentSettings func() (AgentSettings, error)
}

// NewSandboxCallbackContext returns the context of a sandbox hook, for the runtime.
func NewSandboxCallbackContext(sandbox HookSandbox, agentSettings func() (AgentSettings, error)) *SandboxCallbackContext {
	return &SandboxCallbackContext{sandbox: sandbox, agentSettings: agentSettings}
}

// Sandbox is the sandbox the hook runs in.
func (c *SandboxCallbackContext) Sandbox() HookSandbox { return c.sandbox }

// AgentSettings returns the settings of the agent that runs the session.
func (c *SandboxCallbackContext) AgentSettings() (AgentSettings, error) {
	if c.agentSettings == nil {
		return AgentSettings{}, NewAgentsError("agent_settings() needs the ctx of a tool or a hook that runs in a Session")
	}
	return c.agentSettings()
}

// sandboxBase holds what every sandbox declares.
type sandboxBase struct {
	network        Network
	headerBindings []SandboxHeaderBinding
	hooks          []SandboxHook
	access         SandboxAccess
	secretOrigins  map[string]MistralSecret
}

func (s *sandboxBase) Network() Network { return s.network }
func (s *sandboxBase) HeaderBindings() []SandboxHeaderBinding {
	return slices.Clone(s.headerBindings)
}
func (s *sandboxBase) Hooks() []SandboxHook  { return slices.Clone(s.hooks) }
func (s *sandboxBase) Access() SandboxAccess { return s.access }
func (s *sandboxBase) sandbox() *sandboxBase { return s }
func (s *sandboxBase) IsExecutable() bool    { return true }
func (s *sandboxBase) SecretNames() []string { return secretNames(s.headerBindings) }
func (s *sandboxBase) SecretOrigins() map[string]MistralSecret {
	out := make(map[string]MistralSecret, len(s.secretOrigins))
	for name, origin := range s.secretOrigins {
		out[name] = origin
	}
	return out
}

func secretNames(bindings []SandboxHeaderBinding) []string {
	var names []string
	for _, binding := range bindings {
		if header, ok := binding.(HeaderBinding); ok && !slices.Contains(names, header.SecretName) {
			names = append(names, header.SecretName)
		}
	}
	return names
}

// sandboxRules is what a sandbox kind supports.
type sandboxRules struct {
	name             string
	networks         []NetworkMode
	bindingKinds     []string
	supportedAccess  SandboxAccess
	mistralHeaderCap bool
}

func newSandboxBase(rules sandboxRules, network *Network, bindings []SandboxHeaderBinding, hooks []SandboxHook,
	access SandboxAccess) (sandboxBase, error) {
	if access != "" && access.rank() < 0 {
		return sandboxBase{}, sdkErrorf("Sandbox access must be one of %s, not %s", sandboxAccessLevelsRepr,
			pyfmt.Repr(string(access)))
	}
	if access != "" && access.rank() > rules.supportedAccess.rank() {
		return sandboxBase{}, sdkErrorf("%s supports access up to %s, not %s", rules.name,
			pyfmt.Repr(string(rules.supportedAccess)), pyfmt.Repr(string(access)))
	}
	resolved := NoNetwork()
	if network != nil {
		resolved = *network
	}
	if err := resolved.normalize(); err != nil {
		return sandboxBase{}, err
	}
	checked := make([]SandboxHeaderBinding, 0, len(bindings))
	for _, binding := range bindings {
		if binding == nil {
			return sandboxBase{}, sdkErrorf("%s header_bindings must not hold nil", rules.name)
		}
		if header, ok := binding.(HeaderBinding); ok {
			if err := header.normalize(); err != nil {
				return sandboxBase{}, err
			}
			binding = header
		} else if pointer, ok := binding.(*HeaderBinding); ok {
			header := *pointer
			if err := header.normalize(); err != nil {
				return sandboxBase{}, err
			}
			binding = header
		} else if err := binding.validate(); err != nil {
			return sandboxBase{}, err
		}
		checked = append(checked, binding)
	}
	base := sandboxBase{network: resolved, headerBindings: checked, hooks: slices.Clone(hooks)}
	if err := base.checkPolicy(rules); err != nil {
		return sandboxBase{}, err
	}
	for _, hook := range hooks {
		if hook == nil {
			return sandboxBase{}, NewSdkError("Sandbox hooks must subclass agents.SandboxHook")
		}
	}
	base.access = access
	if access == "" && rules.supportedAccess != SandboxAccessFull {
		base.access = rules.supportedAccess
	}
	return base, nil
}

func bindingTypeName(binding SandboxHeaderBinding) string {
	switch binding.(type) {
	case HeaderBinding:
		return "HeaderBinding"
	case GitHubBinding:
		return "GitHubBinding"
	case MistralApiBinding:
		return "MistralApiBinding"
	case WorkspaceHeaderBindings:
		return "WorkspaceHeaderBindings"
	}
	return fmt.Sprintf("%T", binding)
}

func (s *sandboxBase) checkPolicy(rules sandboxRules) error {
	mode := s.network.Mode
	if !slices.Contains(rules.networks, mode) {
		supported := make([]string, len(rules.networks))
		for i, network := range rules.networks {
			supported[i] = fmt.Sprintf("network=Network.%s()", network)
		}
		return sdkErrorf("%s does not support Network.%s(); pass %s", rules.name, mode, strings.Join(supported, " or "))
	}
	seen := map[string]bool{}
	for _, binding := range s.headerBindings {
		kind := binding.BindingKind()
		if !slices.Contains(rules.bindingKinds, kind) {
			return sdkErrorf("%s does not support agents.%s", rules.name, bindingTypeName(binding))
		}
		if kind != "header_binding" && seen[kind] {
			return sdkErrorf("%s accepts at most one agents.%s", rules.name, bindingTypeName(binding))
		}
		seen[kind] = true
	}
	for _, binding := range s.headerBindings {
		blocked := binding.blockedBy(s.network)
		if blocked == "" {
			continue
		}
		var hints []string
		if slices.Contains(rules.networks, NetworkAll) {
			hints = append(hints, "network=Network.all()")
		}
		if _, workspace := binding.(WorkspaceHeaderBindings); slices.Contains(rules.networks, NetworkAllow) && !workspace {
			hints = append(hints, "the hosts in Network.allow(hosts=...)")
		}
		fix := rules.name + " supports no network that reaches it"
		if len(hints) > 0 {
			fix = "pass " + strings.Join(hints, " or ")
		}
		return sdkErrorf("%s: agents.%s %s, which Network.%s() blocks; %s", rules.name, bindingTypeName(binding),
			blocked, mode, fix)
	}
	if rules.mistralHeaderCap {
		return mistralSandboxHeaderBindingsError(rules.name, s.headerBindings)
	}
	return nil
}

const mistralSandboxMaxHeaderBindings = 32

func mistralSandboxHeaderBindingsError(sandbox string, bindings []SandboxHeaderBinding) error {
	var headers []HeaderBinding
	workspaceRules := false
	for _, binding := range bindings {
		switch b := binding.(type) {
		case HeaderBinding:
			headers = append(headers, b)
		case WorkspaceHeaderBindings:
			workspaceRules = true
		}
	}
	if len(headers) == 0 {
		return nil
	}
	if workspaceRules {
		return sdkErrorf("%s takes agents.HeaderBinding or agents.WorkspaceHeaderBindings, not both", sandbox)
	}
	if len(headers) > mistralSandboxMaxHeaderBindings {
		return sdkErrorf("%s takes at most %d agents.HeaderBinding", sandbox, mistralSandboxMaxHeaderBindings)
	}
	seen := map[[3]string]bool{}
	for _, binding := range headers {
		if strings.HasPrefix(binding.Host, "[") {
			return sdkErrorf("%s: agents.HeaderBinding host %s is an IPv6 address; %s adds headers only for a host "+
				"name or an IPv4 address", sandbox, pyfmt.Repr(binding.Host), sandbox)
		}
		if strings.Contains(binding.Host, ":") {
			return sdkErrorf("%s: agents.HeaderBinding host %s names a port; %s adds headers only on the default "+
				"HTTPS port, so pass the host alone", sandbox, pyfmt.Repr(binding.Host), sandbox)
		}
		key := [3]string{binding.Host, binding.PathPrefix, strings.ToLower(binding.Header)}
		if seen[key] {
			return sdkErrorf("%s: two agents.HeaderBinding set header %s on %s%s; keep one", sandbox,
				pyfmt.Repr(binding.Header), binding.Host, binding.PathPrefix)
		}
		seen[key] = true
	}
	return nil
}

// NoSandbox is no sandbox: the agent runs no commands and has no files.
type NoSandbox struct{ sandboxBase }

// NewNoSandbox returns a NoSandbox with hooks.
func NewNoSandbox(hooks ...SandboxHook) (*NoSandbox, error) {
	base, err := newSandboxBase(sandboxRules{name: "NoSandbox", networks: []NetworkMode{NetworkNone},
		supportedAccess: SandboxAccessFull}, nil, nil, hooks, "")
	if err != nil {
		return nil, err
	}
	return &NoSandbox{base}, nil
}

// IsExecutable is false.
func (*NoSandbox) IsExecutable() bool { return false }

// MistralSandbox is a sandbox Mistral runs for the session.
type MistralSandbox struct {
	sandboxBase
	// Settings are the sandbox's settings as declared; nil fields take the platform's defaults.
	Settings MistralSandboxOptions
}

// MistralSandboxOptions are the arguments of MistralSandbox; a nil field takes the platform's default.
type MistralSandboxOptions struct {
	Image                        *string
	SupportsBackgroundProcesses  *bool
	InstanceType                 *string
	Region                       *string
	NamePrefix                   *string
	TTLSeconds                   *int
	IdleTimeoutSeconds           *int
	DefaultExecTimeoutSeconds    *int
	Privileged                   *bool
	DockerDaemonEnabled          *bool
	DockerDaemonNetworkMode      *string
	EnableLightSleep             *bool
	SetupScript                  *string
	SetupScriptTimeoutSeconds    *int
	ReadinessMaxRetries          *int
	ReadinessIntervalSeconds     *float64
	ReadinessProbeTimeoutSeconds *int
	WaitReadyTimeoutSeconds      *int
	EnableMesh                   *bool
	// Network defaults to NoNetwork; MistralSandbox takes NoNetwork or AllNetwork.
	Network *Network
	// Egress opens addresses on top of NoNetwork: only EgressCustomPolicy.
	Egress                  *EgressPolicy
	HeaderBindings          []SandboxHeaderBinding
	PreProvisionedSandboxID *string
	// Entrypoint and Cmd override the image's ENTRYPOINT and CMD. Experimental.
	Entrypoint []string
	Cmd        []string
	Hooks      []SandboxHook
	Access     SandboxAccess
	// LimitRuntimeMemory is experimental.
	LimitRuntimeMemory bool
}

// NewMistralSandbox returns a MistralSandbox, or the error Python raises for the same arguments.
func NewMistralSandbox(options MistralSandboxOptions) (*MistralSandbox, error) {
	base, err := newSandboxBase(sandboxRules{
		name:             "MistralSandbox",
		networks:         []NetworkMode{NetworkNone, NetworkAll},
		bindingKinds:     []string{"github", "mistral_api", "header_binding", "workspace_header_bindings"},
		supportedAccess:  SandboxAccessFull,
		mistralHeaderCap: true,
	}, options.Network, options.HeaderBindings, options.Hooks, options.Access)
	if err != nil {
		return nil, err
	}
	if options.Egress != nil {
		egress := *options.Egress
		if err := egress.normalize(); err != nil {
			return nil, err
		}
		options.Egress = &egress
	}
	if err := checkMistralSandboxNetwork(base.network.Mode, options.Egress); err != nil {
		return nil, err
	}
	if options.Entrypoint != nil {
		warnExperimental("entrypoint=")
	}
	if options.Cmd != nil {
		warnExperimental("cmd=")
	}
	if options.LimitRuntimeMemory {
		warnExperimental("limit_runtime_memory=")
	}
	if options.Cmd != nil && options.Entrypoint == nil {
		return nil, NewSdkError("MistralSandbox(cmd=...) needs entrypoint=...: pass the image's ENTRYPOINT too")
	}
	if options.Entrypoint != nil && len(options.Entrypoint) == 0 {
		return nil, NewSdkError("MistralSandbox(entrypoint=[]) names no command; leave entrypoint out instead")
	}
	options.Network = &base.network
	options.HeaderBindings = base.headerBindings
	return &MistralSandbox{sandboxBase: base, Settings: options}, nil
}

// SupportsBackgroundProcesses is the declared value, or true without an image of its own.
func (s *MistralSandbox) SupportsBackgroundProcesses() bool {
	if s.Settings.SupportsBackgroundProcesses != nil {
		return *s.Settings.SupportsBackgroundProcesses
	}
	return s.Settings.Image == nil
}

// EgressPolicy is the declared egress, or the one its network implies.
func (s *MistralSandbox) EgressPolicy() EgressPolicy {
	if s.Settings.Egress != nil {
		return *s.Settings.Egress
	}
	if s.network.Mode == NetworkAll {
		return EgressAllowAllPolicy()
	}
	return EgressBlockAllPolicy()
}

// checkSecretOrigins refuses an origin a HeaderBinding of a MistralSandbox cannot read.
func (s *MistralSandbox) checkSecretOrigins(origins map[string]MistralSecret) error {
	for _, name := range sortedKeys(origins) {
		origin := origins[name]
		if origin.Ref == nil {
			return sdkErrorf("Secret %s that an agents.HeaderBinding names needs its reference in code: pass "+
				"agents.MistralSecret.workspace(NAME); --secret-binding cannot set it", pyfmt.Repr(name))
		}
		workspaceName, ok := origin.workspaceName()
		if !ok {
			return sdkErrorf("Secret %s that an agents.HeaderBinding names must be a workspace secret: pass "+
				"agents.MistralSecret.workspace(NAME)", pyfmt.Repr(name))
		}
		if !mistralSandboxSecretName(workspaceName) {
			return sdkErrorf("Secret %s that an agents.HeaderBinding names references a workspace secret whose name "+
				"is not lowercase letters, digits, underscores and hyphens; rename it in the workspace", pyfmt.Repr(name))
		}
	}
	return nil
}

func mistralSandboxSecretName(name string) bool {
	if name == "" {
		return false
	}
	for i, r := range name {
		ok := r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || (r == '-' && i > 0)
		if !ok {
			return false
		}
	}
	return true
}

// Shell is the shell a local sandbox runs commands with: "bash" or "sh".
type Shell string

// The shells.
const (
	ShellBash Shell = "bash"
	ShellSh   Shell = "sh"
)

func checkShell(sandbox string, shell Shell) error {
	if shell != "" && shell != ShellBash && shell != ShellSh {
		return sdkErrorf("%s shell must be 'bash' or 'sh', not %s", sandbox, pyfmt.Repr(string(shell)))
	}
	return nil
}

// LocalDockerSandbox is a sandbox in a Docker container on your machine, for development.
type LocalDockerSandbox struct {
	sandboxBase
	Image                       *string
	Shell                       Shell
	DefaultExecTimeoutSeconds   *int
	SetupScript                 *string
	SetupScriptTimeoutSeconds   *int
	supportsBackgroundProcesses bool
}

// LocalDockerSandboxOptions are the arguments of LocalDockerSandbox.
type LocalDockerSandboxOptions struct {
	Image                       *string
	SupportsBackgroundProcesses *bool
	Shell                       Shell
	DefaultExecTimeoutSeconds   *int
	SetupScript                 *string
	SetupScriptTimeoutSeconds   *int
	// Network defaults to NoNetwork; LocalDockerSandbox takes NoNetwork or AllNetwork.
	Network        *Network
	HeaderBindings []SandboxHeaderBinding
	Hooks          []SandboxHook
	Access         SandboxAccess
}

// NewLocalDockerSandbox returns a LocalDockerSandbox.
func NewLocalDockerSandbox(options LocalDockerSandboxOptions) (*LocalDockerSandbox, error) {
	if err := checkShell("LocalDockerSandbox", options.Shell); err != nil {
		return nil, err
	}
	base, err := newSandboxBase(sandboxRules{name: "LocalDockerSandbox", networks: []NetworkMode{NetworkNone, NetworkAll},
		supportedAccess: SandboxAccessFull}, options.Network, options.HeaderBindings, options.Hooks, options.Access)
	if err != nil {
		return nil, err
	}
	background := options.Image == nil
	if options.SupportsBackgroundProcesses != nil {
		background = *options.SupportsBackgroundProcesses
	}
	return &LocalDockerSandbox{
		sandboxBase:                 base,
		Image:                       options.Image,
		Shell:                       options.Shell,
		DefaultExecTimeoutSeconds:   options.DefaultExecTimeoutSeconds,
		SetupScript:                 options.SetupScript,
		SetupScriptTimeoutSeconds:   options.SetupScriptTimeoutSeconds,
		supportsBackgroundProcesses: background,
	}, nil
}

// SupportsBackgroundProcesses is the declared value, or true without an image of its own.
func (s *LocalDockerSandbox) SupportsBackgroundProcesses() bool { return s.supportsBackgroundProcesses }

// DangerousLocalSandbox runs model-generated commands directly on the host with no isolation. Use it for local
// development and CI only.
type DangerousLocalSandbox struct {
	sandboxBase
	Shell                     Shell
	DefaultExecTimeoutSeconds *int
	// Workspace is the directory commands run in, or "" for a temporary one.
	Workspace       string
	DeleteOnCleanup bool
}

// DangerousLocalSandboxOptions are the arguments of DangerousLocalSandbox.
type DangerousLocalSandboxOptions struct {
	Shell                     Shell
	DefaultExecTimeoutSeconds *int
	Workspace                 string
	// DeleteOnCleanup defaults to true without a Workspace.
	DeleteOnCleanup *bool
	// Network is deprecated: the sandbox always has the host's network. Only AllNetwork is accepted.
	Network        *Network
	HeaderBindings []SandboxHeaderBinding
	Hooks          []SandboxHook
	Access         SandboxAccess
}

// NewDangerousLocalSandbox returns a DangerousLocalSandbox, and logs that it runs commands on the host.
func NewDangerousLocalSandbox(options DangerousLocalSandboxOptions) (*DangerousLocalSandbox, error) {
	var refused []string
	for _, hook := range options.Hooks {
		if changesHostStateOf(hook) {
			refused = append(refused, fmt.Sprintf("%T", hook))
		}
	}
	if len(refused) > 0 {
		return nil, sdkErrorf("DangerousLocalSandbox runs on the host, so it refuses %s: it would change the host "+
			"user's own configuration", strings.Join(refused, ", "))
	}
	if err := checkShell("DangerousLocalSandbox", options.Shell); err != nil {
		return nil, err
	}
	network := AllNetwork()
	if options.Network != nil {
		if options.Network.Mode != NetworkAll {
			return nil, NewSdkError("DangerousLocalSandbox runs on the host, so it always has the host's network and " +
				"cannot enforce another policy: remove the network argument")
		}
		warnExperimentalOnce("DangerousLocalSandbox(network=...)", "DangerousLocalSandbox(network=...) is deprecated: "+
			"the sandbox always has the host's network, Network.all(). Leave the argument out.")
	}
	base, err := newSandboxBase(sandboxRules{name: "DangerousLocalSandbox", networks: []NetworkMode{NetworkAll},
		supportedAccess: SandboxAccessFull}, &network, options.HeaderBindings, options.Hooks, options.Access)
	if err != nil {
		return nil, err
	}
	warnExperimentalOnce("DangerousLocalSandbox", "DangerousLocalSandbox runs model-generated commands directly on "+
		"the host with no isolation. Use for local development and CI only.")
	deleteOnCleanup := options.Workspace == ""
	if options.DeleteOnCleanup != nil {
		deleteOnCleanup = *options.DeleteOnCleanup
	}
	return &DangerousLocalSandbox{
		sandboxBase:               base,
		Shell:                     options.Shell,
		DefaultExecTimeoutSeconds: options.DefaultExecTimeoutSeconds,
		Workspace:                 options.Workspace,
		DeleteOnCleanup:           deleteOnCleanup,
	}, nil
}

// BashkitSandbox is a virtual bash in the agent's process: no real processes or Python.
type BashkitSandbox struct {
	sandboxBase
	InstanceID      *string
	BlockPrivateIPs bool
}

// BashkitSandboxOptions are the arguments of BashkitSandbox.
type BashkitSandboxOptions struct {
	InstanceID *string
	// Network defaults to NoNetwork; BashkitSandbox takes every network mode.
	Network *Network
	// BlockPrivateIPs defaults to true.
	BlockPrivateIPs *bool
	HeaderBindings  []SandboxHeaderBinding
	Hooks           []SandboxHook
	Access          SandboxAccess
}

// NewBashkitSandbox returns a BashkitSandbox.
func NewBashkitSandbox(options BashkitSandboxOptions) (*BashkitSandbox, error) {
	base, err := newSandboxBase(sandboxRules{name: "BashkitSandbox",
		networks: []NetworkMode{NetworkNone, NetworkAll, NetworkAllow}, supportedAccess: SandboxAccessFull},
		options.Network, options.HeaderBindings, options.Hooks, options.Access)
	if err != nil {
		return nil, err
	}
	block := true
	if options.BlockPrivateIPs != nil {
		block = *options.BlockPrivateIPs
	}
	return &BashkitSandbox{sandboxBase: base, InstanceID: options.InstanceID, BlockPrivateIPs: block}, nil
}

// cloneSandbox returns a shallow copy of sandbox, so binding it never changes the caller's value.
func cloneSandbox(sandbox Sandbox) Sandbox {
	switch s := sandbox.(type) {
	case *NoSandbox:
		c := *s
		return &c
	case *MistralSandbox:
		c := *s
		return &c
	case *LocalDockerSandbox:
		c := *s
		return &c
	case *DangerousLocalSandbox:
		c := *s
		return &c
	case *BashkitSandbox:
		c := *s
		return &c
	case *BlokhusSandbox:
		c := *s
		return &c
	case *SocketSandbox:
		c := *s
		return &c
	}
	return sandbox
}

// bindSecretOrigins checks that the sandbox's bindings name declared secrets, and returns a copy that records their
// origins.
func bindSecretOrigins(sandbox Sandbox, origins map[string]MistralSecret) (Sandbox, error) {
	sandbox = cloneSandbox(sandbox)
	base := sandbox.sandbox()
	var missing []string
	needed := map[string]MistralSecret{}
	for _, name := range base.SecretNames() {
		origin, ok := origins[name]
		if !ok {
			missing = append(missing, name)
			continue
		}
		needed[name] = origin
	}
	if len(missing) > 0 {
		return nil, sdkErrorf("%s header_bindings names undeclared secrets %s; declare each in "+
			"Agent(secrets={name: agents.MistralSecret(...)})", sandboxTypeName(sandbox), pyfmt.ListRepr(missing))
	}
	if mistral, ok := sandbox.(*MistralSandbox); ok && len(needed) > 0 {
		if err := mistral.checkSecretOrigins(needed); err != nil {
			return nil, err
		}
	}
	base.secretOrigins = needed
	return sandbox, nil
}

func sandboxTypeName(sandbox Sandbox) string {
	return strings.TrimPrefix(fmt.Sprintf("%T", sandbox), "*agents.")
}
