package agents

import (
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// Settings mirror vibe_agents.session_workflow.agent_settings: an agent as data, which the control plane stores
// and a Session patches. Fields left nil are omitted on the wire. Each union is discriminated by "kind"; a kind
// this SDK version does not know decodes into its Unknown* type and is written back unchanged.

// AgentSettings describes an agent as data.
type AgentSettings struct {
	Model                     *string                       `json:"model,omitempty"`
	Provider                  *LLMProvider                  `json:"provider,omitempty"`
	Instructions              *string                       `json:"instructions,omitempty"`
	KeyedInstructions         KeyedInstructions             `json:"keyed_instructions,omitempty"`
	Description               *string                       `json:"description,omitempty"`
	ReasoningEffort           *ReasoningEffort              `json:"reasoning_effort,omitempty"`
	Temperature               *float64                      `json:"temperature,omitempty"`
	MaxIterations             *int                          `json:"max_iterations,omitempty"`
	FirstOutputTimeoutSeconds *float64                      `json:"first_output_timeout_seconds,omitempty"`
	MaxIdenticalToolFailures  *int                          `json:"max_identical_tool_failures,omitempty"`
	StreamIdleTimeoutSeconds  *float64                      `json:"stream_idle_timeout_seconds,omitempty"`
	ProgramTimeoutSeconds     *float64                      `json:"program_timeout_seconds,omitempty"`
	BashTimeout               *BashTimeout                  `json:"bash_timeout,omitempty"`
	AutoCompactThreshold      *int                          `json:"auto_compact_threshold,omitempty"`
	PermissionMode            *PermissionMode               `json:"permission_mode,omitempty"`
	PermissionPolicy          *PermissionPolicy             `json:"permission_policy,omitempty"`
	Builtins                  *Builtins                     `json:"builtins,omitempty"`
	ToolErrors                *ToolErrors                   `json:"tool_errors,omitempty"`
	Environment               SandboxSettings               `json:"environment,omitempty"`
	Connectors                ConnectorEntries              `json:"connectors,omitempty"`
	MCPs                      map[string]*RemoteMCPSettings `json:"mcps,omitempty"`
	Skills                    SkillEntries                  `json:"skills,omitempty"`
}

// SkillsMaxCount is the most skills settings may list.
const SkillsMaxCount = 64

// UnmarshalJSON reads the unions by their kind. A field the settings do not have fails, as in Python
// (extra="forbid"); a union member of a kind this SDK version does not know keeps every field.
func (s *AgentSettings) UnmarshalJSON(data []byte) error {
	type plain AgentSettings
	var decoded struct {
		plain
		Environment json.RawMessage `json:"environment"`
	}
	if err := decodeStrict(data, &decoded); err != nil {
		return err
	}
	*s = AgentSettings(decoded.plain)
	environment, err := decodeOptional(decoded.Environment, DecodeSandboxSettings)
	if err != nil {
		return fmt.Errorf("environment: %w", err)
	}
	s.Environment = environment
	return nil
}

func decodeOptional[T any](data json.RawMessage, decode func([]byte) (T, error)) (T, error) {
	var zero T
	if len(data) == 0 || string(data) == "null" {
		return zero, nil
	}
	return decode(data)
}

// Validate checks the settings as Python's AgentSettings model does.
func (s AgentSettings) Validate() error {
	if s.Model != nil && *s.Model == "" {
		return NewSdkError("model: String should have at least 1 character")
	}
	if s.Provider != nil && !s.Provider.valid() {
		return NewSdkError("provider: Input should be 'mistral', 'openai' or 'anthropic'")
	}
	if err := checkKeyedInstructions(s.KeyedInstructions, "settings"); err != nil {
		return err
	}
	if err := checkSettingsScalars(s.ReasoningEffort, s.Temperature, s.MaxIterations, s.FirstOutputTimeoutSeconds,
		s.AutoCompactThreshold, s.BashTimeout); err != nil {
		return err
	}
	if err := checkExperimentalScalars(s.MaxIdenticalToolFailures, s.StreamIdleTimeoutSeconds,
		s.ProgramTimeoutSeconds); err != nil {
		return err
	}
	if s.PermissionMode != nil && !s.PermissionMode.valid() {
		return NewSdkError("permission_mode: Input should be 'auto', 'ask' or 'deny'")
	}
	if s.PermissionPolicy != nil {
		if err := s.PermissionPolicy.Validate(); err != nil {
			return err
		}
	}
	if s.Builtins != nil {
		if err := s.Builtins.Validate(); err != nil {
			return err
		}
	}
	if s.ToolErrors != nil && !s.ToolErrors.valid() {
		return NewSdkError("tool_errors: Input should be 'hide', 'show' or 'raise'")
	}
	if s.Environment != nil {
		if err := s.Environment.validate(); err != nil {
			return err
		}
	}
	if s.Connectors != nil {
		if err := checkConnectorEntries(s.Connectors); err != nil {
			return err
		}
	}
	mode := PermissionModeAuto
	if s.PermissionMode != nil {
		mode = *s.PermissionMode
	}
	if err := checkPermissions(mode, s.PermissionPolicy != nil); err != nil {
		return err
	}
	for _, key := range sortedKeys(s.MCPs) {
		if s.MCPs[key] == nil {
			return sdkErrorf("mcps.%s: Input should be an object", key)
		}
		if err := s.MCPs[key].Validate(); err != nil {
			return err
		}
	}
	if s.Skills != nil {
		if err := checkSkillEntries(s.Skills); err != nil {
			return err
		}
	}
	return nil
}

func checkSettingsScalars(effort *ReasoningEffort, temperature *float64, maxIterations *int,
	firstOutput *float64, autoCompact *int, bash *BashTimeout) error {
	if effort != nil && !effort.valid() {
		return NewSdkError("reasoning_effort: Input should be 'off', 'none', 'minimal', 'low', 'medium', 'high', " +
			"'xhigh' or 'max'")
	}
	if temperature != nil && (*temperature < 0 || *temperature > 2 || math.IsNaN(*temperature)) {
		return NewSdkError("temperature: Input should be between 0 and 2")
	}
	if maxIterations != nil && *maxIterations <= 0 {
		return NewSdkError("max_iterations: Input should be greater than 0")
	}
	if firstOutput != nil && *firstOutput <= 0 {
		return NewSdkError("first_output_timeout_seconds: Input should be greater than 0")
	}
	if autoCompact != nil && *autoCompact <= 0 {
		return NewSdkError("auto_compact_threshold: Input should be greater than 0")
	}
	if bash != nil {
		return bash.Validate()
	}
	return nil
}

func checkExperimentalScalars(maxFailures *int, streamIdle, program *float64) error {
	if maxFailures != nil && *maxFailures <= 0 {
		return NewSdkError("max_identical_tool_failures: Input should be greater than 0")
	}
	if streamIdle != nil && !(*streamIdle > 0 && finite(*streamIdle)) {
		return NewSdkError("stream_idle_timeout_seconds: Input should be a finite number greater than 0")
	}
	if program != nil && !(*program > 0 && *program <= MaxProgramTimeoutSeconds) {
		return sdkErrorf("program_timeout_seconds: Input should be greater than 0 and less than or equal to %d",
			MaxProgramTimeoutSeconds)
	}
	return nil
}

func finite(f float64) bool { return !math.IsNaN(f) && !math.IsInf(f, 0) }

// RemoteMCPSettings is a RemoteMCP as settings.
type RemoteMCPSettings struct {
	URL                   string            `json:"url"`
	AuthHeaderEnvVars     map[string]string `json:"auth_header_env_vars"`
	ModelAccess           ToolModelAccess   `json:"model_access"`
	DisabledTools         []string          `json:"disabled_tools"`
	StartupTimeoutSeconds float64           `json:"startup_timeout_seconds"`
	ToolTimeoutSeconds    float64           `json:"tool_timeout_seconds"`
	Namespace             *string           `json:"namespace,omitempty"`
	ID                    *string           `json:"id,omitempty"`
	Name                  *string           `json:"name,omitempty"`
}

// Validate checks the settings as NewRemoteMCP does.
func (r RemoteMCPSettings) Validate() error {
	options := RemoteMCPOptions{AuthHeaderEnvVars: r.AuthHeaderEnvVars, ModelAccess: r.ModelAccess,
		DisabledTools: r.DisabledTools, StartupTimeoutSeconds: r.StartupTimeoutSeconds,
		ToolTimeoutSeconds: r.ToolTimeoutSeconds}
	for _, field := range []struct {
		name  string
		value *string
		into  *string
	}{{"namespace", r.Namespace, &options.Namespace}, {"id", r.ID, &options.ID}, {"name", r.Name, &options.Name}} {
		if field.value != nil {
			if *field.value == "" {
				return sdkErrorf("%s: String should have at least 1 character", field.name)
			}
			*field.into = *field.value
		}
	}
	_, err := NewRemoteMCP(r.URL, options)
	return err
}

// The kind unions.

// unknownKind is a settings value whose kind this SDK version does not know.
type unknownKind struct {
	Kind string
	Raw  map[string]json.RawMessage
}

func (u unknownKind) marshal() ([]byte, error) { return marshalUnknown("kind", u.Kind, u.Raw) }

func decodeUnknownKind(data []byte, kind string) (unknownKind, error) {
	if kind == "" || len(kind) > 64 {
		return unknownKind{}, NewSdkError("kind: Needs a string `kind` that this field takes")
	}
	raw, err := rawObject(data)
	if err != nil {
		return unknownKind{}, err
	}
	delete(raw, "kind")
	return unknownKind{Kind: kind, Raw: raw}, nil
}

// SandboxSettings is the environment of AgentSettings: *NoSandboxSettings, *BashkitSandboxSettings,
// *MistralSandboxSettings or *UnknownSandboxSettings.
type SandboxSettings interface {
	SandboxKind() string
	validate() error
}

// NoSandboxSettings is NoSandbox as settings.
type NoSandboxSettings struct{}

// BashkitSandboxSettings is BashkitSandbox as settings.
type BashkitSandboxSettings struct {
	InstanceID      *string        `json:"instance_id,omitempty"`
	Network         *Network       `json:"network,omitempty"`
	BlockPrivateIPs *bool          `json:"block_private_ips,omitempty"`
	Access          *SandboxAccess `json:"access,omitempty"`
}

// MistralSandboxSettings is MistralSandbox as settings.
type MistralSandboxSettings struct {
	Image                        *string                   `json:"image,omitempty"`
	SupportsBackgroundProcesses  *bool                     `json:"supports_background_processes,omitempty"`
	InstanceType                 *string                   `json:"instance_type,omitempty"`
	Region                       *string                   `json:"region,omitempty"`
	NamePrefix                   *string                   `json:"name_prefix,omitempty"`
	TTLSeconds                   *int                      `json:"ttl_seconds,omitempty"`
	IdleTimeoutSeconds           *int                      `json:"idle_timeout_seconds,omitempty"`
	DefaultExecTimeoutSeconds    *int                      `json:"default_exec_timeout_seconds,omitempty"`
	Privileged                   *bool                     `json:"privileged,omitempty"`
	DockerDaemonEnabled          *bool                     `json:"docker_daemon_enabled,omitempty"`
	DockerDaemonNetworkMode      *string                   `json:"docker_daemon_network_mode,omitempty"`
	EnableLightSleep             *bool                     `json:"enable_light_sleep,omitempty"`
	SetupScript                  *string                   `json:"setup_script,omitempty"`
	SetupScriptTimeoutSeconds    *int                      `json:"setup_script_timeout_seconds,omitempty"`
	ReadinessMaxRetries          *int                      `json:"readiness_max_retries,omitempty"`
	ReadinessIntervalSeconds     *float64                  `json:"readiness_interval_seconds,omitempty"`
	ReadinessProbeTimeoutSeconds *int                      `json:"readiness_probe_timeout_seconds,omitempty"`
	WaitReadyTimeoutSeconds      *int                      `json:"wait_ready_timeout_seconds,omitempty"`
	EnableMesh                   *bool                     `json:"enable_mesh,omitempty"`
	Network                      *Network                  `json:"network,omitempty"`
	Egress                       *EgressPolicy             `json:"egress,omitempty"`
	HeaderBindings               HeaderBindingSettingsList `json:"header_bindings"`
	PreProvisionedSandboxID      *string                   `json:"pre_provisioned_sandbox_id,omitempty"`
	Access                       *SandboxAccess            `json:"access,omitempty"`
}

// UnknownSandboxSettings is an environment whose kind this SDK version does not know.
type UnknownSandboxSettings struct {
	Kind string
	Raw  map[string]json.RawMessage
}

func (*NoSandboxSettings) SandboxKind() string      { return "none" }
func (*BashkitSandboxSettings) SandboxKind() string { return "bashkit" }
func (*MistralSandboxSettings) SandboxKind() string { return "mistral" }
func (u *UnknownSandboxSettings) SandboxKind() string {
	return u.Kind
}

func (*NoSandboxSettings) validate() error { return nil }

func (s *BashkitSandboxSettings) validate() error {
	if s.Network != nil {
		return s.Network.Validate()
	}
	if s.Access != nil && s.Access.rank() < 0 {
		return NewSdkError("access: Input should be 'none', 'files' or 'full'")
	}
	return nil
}

func (s *MistralSandboxSettings) validate() error {
	network := NoNetwork()
	if s.Network != nil {
		network = *s.Network
		if err := network.normalize(); err != nil {
			return err
		}
	}
	if s.Egress != nil {
		if err := s.Egress.Validate(); err != nil {
			return err
		}
	}
	if err := checkMistralSandboxNetwork(network.Mode, s.Egress); err != nil {
		return err
	}
	var headers []SandboxHeaderBinding
	for _, binding := range s.HeaderBindings {
		if err := binding.validate(); err != nil {
			return err
		}
		if blocked := binding.blockedBy(network); blocked != "" {
			return NewSdkError(blocked)
		}
		if header, ok := binding.(*HeaderBindingSettings); ok {
			headers = append(headers, HeaderBinding{Host: header.Host, Header: header.Header,
				PathPrefix: header.PathPrefix})
		}
		if _, ok := binding.(*SessionWorkspaceHeaderBindings); ok {
			headers = append(headers, WorkspaceHeaderBindings{})
		}
	}
	if err := oneBindingPerProvider(s.HeaderBindings); err != nil {
		return err
	}
	return mistralSandboxHeaderBindingsError("MistralSandbox", headers)
}

func (u *UnknownSandboxSettings) validate() error {
	if slices.Contains([]string{"none", "bashkit", "mistral"}, u.Kind) {
		return sdkErrorf("%s is a known kind", pyfmt.Repr(u.Kind))
	}
	return nil
}

// MarshalJSON writes the settings with their "kind".
func (s *NoSandboxSettings) MarshalJSON() ([]byte, error) {
	return marshalTagged("kind", s.SandboxKind(), struct{}{})
}

// MarshalJSON writes the settings with their "kind".
func (s *BashkitSandboxSettings) MarshalJSON() ([]byte, error) {
	type plain BashkitSandboxSettings
	return marshalTagged("kind", s.SandboxKind(), (*plain)(s))
}

// MarshalJSON writes the settings with their "kind".
func (s *MistralSandboxSettings) MarshalJSON() ([]byte, error) {
	type plain MistralSandboxSettings
	copied := *s
	if copied.HeaderBindings == nil {
		copied.HeaderBindings = HeaderBindingSettingsList{}
	}
	return marshalTagged("kind", s.SandboxKind(), (*plain)(&copied))
}

// MarshalJSON writes back the object the settings were read from.
func (u *UnknownSandboxSettings) MarshalJSON() ([]byte, error) {
	return unknownKind{u.Kind, u.Raw}.marshal()
}

// DecodeSandboxSettings reads an environment by its "kind".
func DecodeSandboxSettings(data []byte) (SandboxSettings, error) {
	tag, _, err := readTag(data, "kind")
	if err != nil {
		return nil, err
	}
	switch tag {
	case "none":
		if err := decodeStrict(data, &struct{}{}, "kind"); err != nil {
			return nil, err
		}
		return &NoSandboxSettings{}, nil
	case "bashkit":
		return decodeStrictAs[BashkitSandboxSettings](data, "kind")
	case "mistral":
		return decodeStrictAs[MistralSandboxSettings](data, "kind")
	}
	unknown, err := decodeUnknownKind(data, tag)
	if err != nil {
		return nil, err
	}
	return &UnknownSandboxSettings{Kind: unknown.Kind, Raw: unknown.Raw}, nil
}

// HeaderBindingSettings is a HeaderBinding as settings: the secret is a workspace secret reference.
type HeaderBindingSettings struct {
	Host       string `json:"host"`
	Header     string `json:"header"`
	SecretRef  string `json:"secret_ref"`
	PathPrefix string `json:"path_prefix"`
	Prefix     string `json:"prefix"`
	Suffix     string `json:"suffix"`
}

// SessionGitResource is a repository a git provider binding grants.
type SessionGitResource struct {
	Path       string  `json:"path"`
	ResourceID *string `json:"resource_id,omitempty"`
	Branch     *string `json:"branch,omitempty"`
}

// SessionGitProviderIntegration grants the sandbox a git provider's repositories.
type SessionGitProviderIntegration struct {
	Provider      string               `json:"provider"`
	ConnectorName *string              `json:"connector_name,omitempty"`
	Host          string               `json:"host"`
	Resources     []SessionGitResource `json:"-"`
	AllResources  bool                 `json:"-"`
	TTLSeconds    *int                 `json:"ttl_seconds,omitempty"`
}

// SessionMistralApiBinding is MistralApiBinding as settings.
type SessionMistralApiBinding struct {
	RunAs      string `json:"run_as"`
	TTLSeconds int    `json:"ttl_seconds"`
}

// SessionWorkspaceHeaderBindings is WorkspaceHeaderBindings as settings.
type SessionWorkspaceHeaderBindings struct{}

// UnknownHeaderBindingSettings is a binding whose kind this SDK version does not know.
type UnknownHeaderBindingSettings struct {
	Kind string
	Raw  map[string]json.RawMessage
}

// SandboxHeaderBindingSettings is a header binding of MistralSandboxSettings: *HeaderBindingSettings,
// *SessionGitProviderIntegration, *SessionMistralApiBinding, *SessionWorkspaceHeaderBindings or
// *UnknownHeaderBindingSettings. SessionHeaderBindingSettings, the bindings a Session may set, are the same union
// without *HeaderBindingSettings.
type SandboxHeaderBindingSettings interface {
	BindingKind() string
	validate() error
	blockedBy(network Network) string
}

// SessionHeaderBindingSettings is a header binding a Session may set.
type SessionHeaderBindingSettings = SandboxHeaderBindingSettings

func (*HeaderBindingSettings) BindingKind() string          { return "header_binding" }
func (*SessionGitProviderIntegration) BindingKind() string  { return "git_provider" }
func (*SessionMistralApiBinding) BindingKind() string       { return "mistral_api" }
func (*SessionWorkspaceHeaderBindings) BindingKind() string { return "workspace_header_bindings" }
func (u *UnknownHeaderBindingSettings) BindingKind() string { return u.Kind }

func (h *HeaderBindingSettings) validate() error {
	host, err := normalizeHost(h.Host)
	if err != nil {
		return err
	}
	h.Host = host
	if err := checkSecretHeader(h.Header); err != nil {
		return err
	}
	if !secretReference.MatchString(h.SecretRef) || !mistralSandboxSecretName(strings.TrimPrefix(h.SecretRef, workspaceSecretPrefix)) {
		return NewSdkError("secret_ref: String should match pattern '^secret:workspace:[a-z0-9_][a-z0-9_-]*$'")
	}
	if h.PathPrefix == "" {
		h.PathPrefix = "/"
	}
	if err := checkPathPrefix(h.PathPrefix); err != nil {
		return err
	}
	if err := checkHeaderAffix(h.Prefix); err != nil {
		return err
	}
	return checkHeaderAffix(h.Suffix)
}

var (
	gitProviderPattern = regexpMust(`^[a-z][a-z0-9_-]*$`)
	gitHostPattern     = regexpMust(`^[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*(:[1-9][0-9]{0,4})?$`)
)

func (g *SessionGitProviderIntegration) validate() error {
	if len(g.Provider) == 0 || len(g.Provider) > 64 || !gitProviderPattern.MatchString(g.Provider) {
		return NewSdkError("provider: String should match pattern '^[a-z][a-z0-9_-]*$'")
	}
	if len(g.Host) == 0 || len(g.Host) > 259 || !gitHostPattern.MatchString(g.Host) {
		return NewSdkError("host: String should match pattern '^[A-Za-z0-9-]+(\\.[A-Za-z0-9-]+)*(:[1-9][0-9]{0,4})?$'")
	}
	name, port, _ := strings.Cut(g.Host, ":")
	for _, label := range strings.Split(name, ".") {
		if len(name) > 253 || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return NewSdkError("the host must be a DNS name of at most 253 characters, whose labels have 1 to 63 " +
				"characters and do not start or end with '-'")
		}
	}
	if len(port) > 0 && (len(port) > 5 || port > "65535" && len(port) == 5) {
		return NewSdkError("the port must be 65535 or less")
	}
	g.Host = strings.TrimSuffix(strings.ToLower(g.Host), ":443")
	if !g.AllResources && len(g.Resources) == 0 {
		return NewSdkError(`name at least one resource, or "all"`)
	}
	if g.TTLSeconds != nil && *g.TTLSeconds <= sandboxProxyRenewalMarginSeconds {
		return sdkErrorf("ttl_seconds: Input should be greater than %d", sandboxProxyRenewalMarginSeconds)
	}
	return nil
}

func (m *SessionMistralApiBinding) validate() error {
	if m.RunAs != "" && m.RunAs != "auto" {
		return NewSdkError("run_as: Input should be 'auto'")
	}
	if m.TTLSeconds != 0 && m.TTLSeconds <= sandboxProxyRenewalMarginSeconds {
		return sdkErrorf("ttl_seconds: Input should be greater than %d", sandboxProxyRenewalMarginSeconds)
	}
	return nil
}

func (*SessionWorkspaceHeaderBindings) validate() error { return nil }
func (*UnknownHeaderBindingSettings) validate() error   { return nil }

func (h *HeaderBindingSettings) blockedBy(network Network) string {
	if network.Reaches(h.Host) {
		return ""
	}
	return fmt.Sprintf("a %s binding needs network access to %s", h.BindingKind(), h.Host)
}

func (g *SessionGitProviderIntegration) blockedBy(network Network) string {
	if network.Reaches(g.Host) {
		return ""
	}
	return fmt.Sprintf("a %s binding needs network access to %s", g.BindingKind(), g.Host)
}

func (m *SessionMistralApiBinding) blockedBy(network Network) string {
	if network.Mode != NetworkNone {
		return ""
	}
	return fmt.Sprintf("a %s binding needs an open network", m.BindingKind())
}

func (w *SessionWorkspaceHeaderBindings) blockedBy(network Network) string {
	if network.Mode != NetworkNone {
		return ""
	}
	return fmt.Sprintf("a %s binding needs an open network", w.BindingKind())
}

func (*UnknownHeaderBindingSettings) blockedBy(Network) string { return "" }

// MarshalJSON writes the binding with its "kind".
func (h *HeaderBindingSettings) MarshalJSON() ([]byte, error) {
	type plain HeaderBindingSettings
	copied := *h
	if copied.PathPrefix == "" {
		copied.PathPrefix = "/"
	}
	return marshalTagged("kind", h.BindingKind(), (*plain)(&copied))
}

// MarshalJSON writes the binding with its "kind", resources as a list or "all".
func (g *SessionGitProviderIntegration) MarshalJSON() ([]byte, error) {
	type plain SessionGitProviderIntegration
	var resources any = g.Resources
	if g.AllResources {
		resources = "all"
	}
	return marshalTagged("kind", g.BindingKind(), struct {
		*plain
		Resources any `json:"resources"`
	}{(*plain)(g), resources})
}

// UnmarshalJSON reads resources as a list or "all".
func (g *SessionGitProviderIntegration) UnmarshalJSON(data []byte) error {
	type plain SessionGitProviderIntegration
	var decoded struct {
		plain
		Resources json.RawMessage `json:"resources"`
	}
	if err := decodeStrict(data, &decoded, "kind"); err != nil {
		return err
	}
	*g = SessionGitProviderIntegration(decoded.plain)
	var all string
	if json.Unmarshal(decoded.Resources, &all) == nil {
		if all != "all" {
			return fmt.Errorf(`resources takes a list or "all", not %s`, pyfmt.Repr(all))
		}
		g.AllResources = true
		return nil
	}
	return decodeStrict(decoded.Resources, &g.Resources)
}

// MarshalJSON writes the binding with its "kind".
func (m *SessionMistralApiBinding) MarshalJSON() ([]byte, error) {
	copied := *m
	if copied.RunAs == "" {
		copied.RunAs = "auto"
	}
	if copied.TTLSeconds == 0 {
		copied.TTLSeconds = 3600
	}
	type plain SessionMistralApiBinding
	return marshalTagged("kind", m.BindingKind(), (*plain)(&copied))
}

// MarshalJSON writes the binding with its "kind".
func (w *SessionWorkspaceHeaderBindings) MarshalJSON() ([]byte, error) {
	return marshalTagged("kind", w.BindingKind(), struct{}{})
}

// MarshalJSON writes back the object the binding was read from.
func (u *UnknownHeaderBindingSettings) MarshalJSON() ([]byte, error) {
	return unknownKind{u.Kind, u.Raw}.marshal()
}

// DecodeHeaderBindingSettings reads a binding by its "kind".
func DecodeHeaderBindingSettings(data []byte) (SandboxHeaderBindingSettings, error) {
	tag, _, err := readTag(data, "kind")
	if err != nil {
		return nil, err
	}
	switch tag {
	case "header_binding":
		return decodeStrictAs[HeaderBindingSettings](data, "kind")
	case "git_provider":
		return decodeStrictAs[SessionGitProviderIntegration](data, "kind")
	case "mistral_api":
		return decodeStrictAs[SessionMistralApiBinding](data, "kind")
	case "workspace_header_bindings":
		if err := decodeStrict(data, &struct{}{}, "kind"); err != nil {
			return nil, err
		}
		return &SessionWorkspaceHeaderBindings{}, nil
	}
	unknown, err := decodeUnknownKind(data, tag)
	if err != nil {
		return nil, err
	}
	return &UnknownHeaderBindingSettings{Kind: unknown.Kind, Raw: unknown.Raw}, nil
}

// HeaderBindingSettingsList is a list of bindings that decodes each binding by its kind.
type HeaderBindingSettingsList []SandboxHeaderBindingSettings

// UnmarshalJSON decodes each binding by its kind.
func (l *HeaderBindingSettingsList) UnmarshalJSON(data []byte) error {
	values, err := decodeList(data, DecodeHeaderBindingSettings)
	if err != nil {
		return err
	}
	*l = values
	return nil
}

func oneBindingPerProvider(bindings []SandboxHeaderBindingSettings) error {
	seen := map[string]bool{}
	for _, binding := range bindings {
		var key string
		switch b := binding.(type) {
		case *HeaderBindingSettings, *UnknownHeaderBindingSettings:
			continue
		case *SessionGitProviderIntegration:
			key = b.BindingKind() + "/" + b.Provider
		default:
			key = b.BindingKind()
		}
		if seen[key] {
			return NewSdkError("header_bindings names the same Git provider, or the same kind of binding, twice")
		}
		seen[key] = true
	}
	return nil
}

// ConnectorEntry is a connector of AgentSettings: *ConnectorSettings, *AllConnectorsSettings or
// *UnknownConnectorSettings.
type ConnectorEntry interface{ ConnectorKind() string }

// ConnectorSettings is a Connector as settings.
type ConnectorSettings struct {
	ConnectorName   string         `json:"connector_name"`
	RunAs           ConnectorRunAs `json:"run_as"`
	AutoAuth        bool           `json:"auto_auth"`
	CredentialsName *string        `json:"credentials_name,omitempty"`
	AllowMCPUI      bool           `json:"allow_mcp_ui"`
}

// AllConnectorsSettings is AllConnectors as settings.
type AllConnectorsSettings struct {
	Exclude       []string `json:"exclude"`
	MaxConnectors *int     `json:"max_connectors,omitempty"`
	AutoAuth      bool     `json:"auto_auth"`
	AllowMCPUI    bool     `json:"allow_mcp_ui"`
}

// UnknownConnectorSettings is a connector whose kind this SDK version does not know.
type UnknownConnectorSettings struct {
	Kind string
	Raw  map[string]json.RawMessage
}

func (*ConnectorSettings) ConnectorKind() string          { return "connector" }
func (*AllConnectorsSettings) ConnectorKind() string      { return "all_connectors" }
func (u *UnknownConnectorSettings) ConnectorKind() string { return u.Kind }

// MarshalJSON writes the connector with its "kind".
func (c *ConnectorSettings) MarshalJSON() ([]byte, error) {
	type plain ConnectorSettings
	copied := *c
	if copied.RunAs == "" {
		copied.RunAs = ConnectorRunAsAuto
	}
	return marshalTagged("kind", c.ConnectorKind(), (*plain)(&copied))
}

// UnmarshalJSON reads the connector, with auto_auth true by default.
func (c *ConnectorSettings) UnmarshalJSON(data []byte) error {
	type plain ConnectorSettings
	decoded := plain{RunAs: ConnectorRunAsAuto, AutoAuth: true}
	if err := decodeStrict(data, &decoded, "kind"); err != nil {
		return err
	}
	*c = ConnectorSettings(decoded)
	return nil
}

// MarshalJSON writes the selection with its "kind".
func (a *AllConnectorsSettings) MarshalJSON() ([]byte, error) {
	type plain AllConnectorsSettings
	copied := *a
	if copied.Exclude == nil {
		copied.Exclude = []string{}
	}
	return marshalTagged("kind", a.ConnectorKind(), (*plain)(&copied))
}

// UnmarshalJSON reads the selection, with auto_auth true by default.
func (a *AllConnectorsSettings) UnmarshalJSON(data []byte) error {
	type plain AllConnectorsSettings
	decoded := plain{AutoAuth: true}
	if err := decodeStrict(data, &decoded, "kind"); err != nil {
		return err
	}
	*a = AllConnectorsSettings(decoded)
	return nil
}

// MarshalJSON writes back the object the connector was read from.
func (u *UnknownConnectorSettings) MarshalJSON() ([]byte, error) {
	return unknownKind{u.Kind, u.Raw}.marshal()
}

// DecodeConnectorEntry reads a connector by its "kind"; an entry without one is a connector.
func DecodeConnectorEntry(data []byte) (ConnectorEntry, error) {
	tag, ok, err := readTag(data, "kind")
	if err != nil {
		return nil, err
	}
	if !ok {
		tag = "connector"
	}
	switch tag {
	case "connector":
		return decodeStrictAs[ConnectorSettings](data)
	case "all_connectors":
		return decodeStrictAs[AllConnectorsSettings](data)
	}
	unknown, err := decodeUnknownKind(data, tag)
	if err != nil {
		return nil, err
	}
	return &UnknownConnectorSettings{Kind: unknown.Kind, Raw: unknown.Raw}, nil
}

// ConnectorEntries is a list of connectors that decodes each by its kind.
type ConnectorEntries []ConnectorEntry

// UnmarshalJSON decodes each connector by its kind.
func (c *ConnectorEntries) UnmarshalJSON(data []byte) error {
	values, err := decodeList(data, DecodeConnectorEntry)
	if err != nil {
		return err
	}
	*c = values
	return nil
}

func checkConnectorEntries(entries ConnectorEntries) error {
	var named []*Connector
	var selection *AllConnectors
	selections := 0
	for _, entry := range entries {
		switch e := entry.(type) {
		case *ConnectorSettings:
			if e.ConnectorName == "" {
				return NewSdkError("connector_name: String should have at least 1 character")
			}
			runAs := e.RunAs
			if runAs == "" {
				runAs = ConnectorRunAsAuto
			}
			named = append(named, &Connector{ConnectorName: e.ConnectorName, RunAs: runAs, AutoAuth: e.AutoAuth})
		case *AllConnectorsSettings:
			selections++
			if e.MaxConnectors != nil && *e.MaxConnectors < 1 {
				return NewSdkError("max_connectors: Input should be greater than or equal to 1")
			}
			selection = &AllConnectors{Exclude: e.Exclude, MaxConnectors: e.MaxConnectors, AutoAuth: e.AutoAuth}
		}
	}
	if selections > 1 {
		return NewSdkError("connectors holds more than one all_connectors entry")
	}
	if problem := connectorDeclarationError(named, selection, "Agent"); problem != "" {
		return NewSdkError(problem)
	}
	return nil
}

// SkillEntry is a skill of AgentSettings: *LocalSkillBundleSettings, *RegistrySkillSettings,
// *AllRegistrySkillsSettings or *UnknownSkillSettings.
type SkillEntry interface{ SkillKind() string }

// LocalSkillBundleSettings is a local skill as settings: its directory under "skills/".
type LocalSkillBundleSettings struct {
	Directory string `json:"directory"`
}

// RegistrySkillSettings is a RegistrySkill as settings.
type RegistrySkillSettings struct {
	ID      string `json:"id"`
	Version *int   `json:"version,omitempty"`
}

// AllRegistrySkillsSettings is AllRegistrySkills as settings.
type AllRegistrySkillsSettings struct{}

// UnknownSkillSettings is a skill whose kind this SDK version does not know.
type UnknownSkillSettings struct {
	Kind string
	Raw  map[string]json.RawMessage
}

func (*LocalSkillBundleSettings) SkillKind() string  { return "local_skill_bundle" }
func (*RegistrySkillSettings) SkillKind() string     { return "registry_skill" }
func (*AllRegistrySkillsSettings) SkillKind() string { return "all_registry_skills" }
func (u *UnknownSkillSettings) SkillKind() string    { return u.Kind }

// MarshalJSON writes the skill with its "kind".
func (l *LocalSkillBundleSettings) MarshalJSON() ([]byte, error) {
	type plain LocalSkillBundleSettings
	return marshalTagged("kind", l.SkillKind(), (*plain)(l))
}

// MarshalJSON writes the skill with its "kind".
func (r *RegistrySkillSettings) MarshalJSON() ([]byte, error) {
	type plain RegistrySkillSettings
	return marshalTagged("kind", r.SkillKind(), (*plain)(r))
}

// MarshalJSON writes the selection with its "kind".
func (a *AllRegistrySkillsSettings) MarshalJSON() ([]byte, error) {
	return marshalTagged("kind", a.SkillKind(), struct{}{})
}

// MarshalJSON writes back the object the skill was read from.
func (u *UnknownSkillSettings) MarshalJSON() ([]byte, error) {
	return unknownKind{u.Kind, u.Raw}.marshal()
}

// DecodeSkillEntry reads a skill by its "kind".
func DecodeSkillEntry(data []byte) (SkillEntry, error) {
	tag, _, err := readTag(data, "kind")
	if err != nil {
		return nil, err
	}
	switch tag {
	case "local_skill_bundle":
		return decodeStrictAs[LocalSkillBundleSettings](data, "kind")
	case "registry_skill":
		return decodeStrictAs[RegistrySkillSettings](data, "kind")
	case "all_registry_skills":
		if err := decodeStrict(data, &struct{}{}, "kind"); err != nil {
			return nil, err
		}
		return &AllRegistrySkillsSettings{}, nil
	}
	unknown, err := decodeUnknownKind(data, tag)
	if err != nil {
		return nil, err
	}
	return &UnknownSkillSettings{Kind: unknown.Kind, Raw: unknown.Raw}, nil
}

// SkillEntries is a list of skills that decodes each by its kind.
type SkillEntries []SkillEntry

// UnmarshalJSON decodes each skill by its kind.
func (s *SkillEntries) UnmarshalJSON(data []byte) error {
	values, err := decodeList(data, DecodeSkillEntry)
	if err != nil {
		return err
	}
	*s = values
	return nil
}

var skillDirectory = regexpMust(`^skills/[A-Za-z0-9][A-Za-z0-9_.-]*$`)

func checkSkillEntries(entries SkillEntries) error {
	if len(entries) > SkillsMaxCount {
		return sdkErrorf("skills: Tuple should have at most %d items after validation, not %d", SkillsMaxCount,
			len(entries))
	}
	all := 0
	var keys []string
	for _, entry := range entries {
		switch e := entry.(type) {
		case *AllRegistrySkillsSettings:
			all++
		case *LocalSkillBundleSettings:
			if !skillDirectory.MatchString(e.Directory) || len(e.Directory) > len("skills/")+255 {
				return NewSdkError("directory: String should match pattern '^skills/[A-Za-z0-9][A-Za-z0-9_.-]*$'")
			}
			keys = append(keys, e.Directory)
		case *RegistrySkillSettings:
			if err := (RegistrySkill{ID: e.ID, Version: e.Version}).Validate(); err != nil {
				return err
			}
			keys = append(keys, strings.ToLower(e.ID))
		}
	}
	if all > 1 {
		return NewSdkError("skills holds more than one all_registry_skills entry")
	}
	if len(slices.Compact(slices.Sorted(slices.Values(keys)))) != len(keys) {
		return NewSdkError("skills names the same skill twice")
	}
	return nil
}
