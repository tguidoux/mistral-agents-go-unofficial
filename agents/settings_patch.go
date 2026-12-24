package agents

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// Patches mirror the *Patch models of vibe_agents.session_workflow.agent_settings and SessionAgentCustomization of
// session_workflow.inputs: the settings a Session or a deployment changes. A nil field keeps the agent's value; a
// patch cannot set null.

func regexpMust(pattern string) *regexp.Regexp { return regexp.MustCompile(pattern) }

// Session limits.
const (
	SessionInstructionsMaxLength           = 64_000
	SessionSetupScriptMaxLength            = 16_000
	SessionPermissionPolicyMaxBytes        = 32_000
	SessionAdditionalInstructionsMaxLength = 8_000
)

// BuiltinsSettingsPatch changes some built-in switches.
type BuiltinsSettingsPatch struct {
	Skills                  *bool                    `json:"skills,omitempty"`
	Subagents               *bool                    `json:"subagents,omitempty"`
	ProgrammaticToolCalling *ProgrammaticToolCalling `json:"programmatic_tool_calling,omitempty"`
	BackgroundProcesses     *bool                    `json:"background_processes,omitempty"`
}

// SessionSandboxSettingsPatch changes the sandbox settings a Session may change.
type SessionSandboxSettingsPatch struct {
	Kind                         *string                   `json:"kind,omitempty"`
	SupportsBackgroundProcesses  *bool                     `json:"supports_background_processes,omitempty"`
	InstanceType                 *string                   `json:"instance_type,omitempty"`
	Region                       *string                   `json:"region,omitempty"`
	NamePrefix                   *string                   `json:"name_prefix,omitempty"`
	TTLSeconds                   *int                      `json:"ttl_seconds,omitempty"`
	IdleTimeoutSeconds           *int                      `json:"idle_timeout_seconds,omitempty"`
	DefaultExecTimeoutSeconds    *int                      `json:"default_exec_timeout_seconds,omitempty"`
	EnableLightSleep             *bool                     `json:"enable_light_sleep,omitempty"`
	SetupScriptTimeoutSeconds    *int                      `json:"setup_script_timeout_seconds,omitempty"`
	ReadinessMaxRetries          *int                      `json:"readiness_max_retries,omitempty"`
	ReadinessIntervalSeconds     *float64                  `json:"readiness_interval_seconds,omitempty"`
	ReadinessProbeTimeoutSeconds *int                      `json:"readiness_probe_timeout_seconds,omitempty"`
	WaitReadyTimeoutSeconds      *int                      `json:"wait_ready_timeout_seconds,omitempty"`
	BlockPrivateIPs              *bool                     `json:"block_private_ips,omitempty"`
	HeaderBindings               HeaderBindingSettingsList `json:"header_bindings,omitempty"`
}

// SandboxSettingsPatch changes the agent's sandbox settings; it adds the settings only the agent's code sets.
type SandboxSettingsPatch struct {
	SessionSandboxSettingsPatch
	InstanceID              *string        `json:"instance_id,omitempty"`
	Image                   *string        `json:"image,omitempty"`
	Privileged              *bool          `json:"privileged,omitempty"`
	DockerDaemonEnabled     *bool          `json:"docker_daemon_enabled,omitempty"`
	DockerDaemonNetworkMode *string        `json:"docker_daemon_network_mode,omitempty"`
	SetupScript             *string        `json:"setup_script,omitempty"`
	EnableMesh              *bool          `json:"enable_mesh,omitempty"`
	Network                 *Network       `json:"network,omitempty"`
	Egress                  *EgressPolicy  `json:"egress,omitempty"`
	PreProvisionedSandboxID *string        `json:"pre_provisioned_sandbox_id,omitempty"`
	Access                  *SandboxAccess `json:"access,omitempty"`
}

// setFields are the JSON names of the non-nil fields of a patch struct.
func setFields(value any) []string {
	var names []string
	var walk func(v reflect.Value)
	walk = func(v reflect.Value) {
		t := v.Type()
		for i := range t.NumField() {
			field := t.Field(i)
			if field.Anonymous {
				walk(v.Field(i))
				continue
			}
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if name == "" || name == "-" {
				continue
			}
			if !v.Field(i).IsZero() {
				names = append(names, name)
			}
		}
	}
	walk(reflect.Indirect(reflect.ValueOf(value)))
	slices.Sort(names)
	return names
}

var sandboxKindFields = map[string][]string{
	"none":    {"kind"},
	"bashkit": {"kind", "instance_id", "network", "block_private_ips", "access"},
	"mistral": {"kind", "image", "supports_background_processes", "instance_type", "region", "name_prefix",
		"ttl_seconds", "idle_timeout_seconds", "default_exec_timeout_seconds", "privileged", "docker_daemon_enabled",
		"docker_daemon_network_mode", "enable_light_sleep", "setup_script", "setup_script_timeout_seconds",
		"readiness_max_retries", "readiness_interval_seconds", "readiness_probe_timeout_seconds",
		"wait_ready_timeout_seconds", "enable_mesh", "network", "egress", "header_bindings",
		"pre_provisioned_sandbox_id", "access"},
}

func checkSandboxPatchKind(kind *string, fields []string) error {
	if kind == nil {
		return nil
	}
	allowed, ok := sandboxKindFields[*kind]
	if !ok {
		return sdkErrorf("kind: Input should be 'none', 'bashkit' or 'mistral'")
	}
	var foreign []string
	for _, field := range fields {
		if !slices.Contains(allowed, field) {
			foreign = append(foreign, field)
		}
	}
	if len(foreign) > 0 {
		return sdkErrorf("a %s sandbox has no %s", pyfmt.Repr(*kind), strings.Join(foreign, ", "))
	}
	return nil
}

// Validate checks the patch as Python's model does.
func (p SessionSandboxSettingsPatch) Validate() error {
	if err := checkSandboxPatchKind(p.Kind, setFields(p)); err != nil {
		return err
	}
	return p.checkBindings()
}

func (p SessionSandboxSettingsPatch) checkBindings() error {
	for _, binding := range p.HeaderBindings {
		if _, ok := binding.(*HeaderBindingSettings); ok {
			return NewSdkError("environment.header_bindings: a header_binding binds a secret, which only the agent's " +
				"code does")
		}
		if err := binding.validate(); err != nil {
			return err
		}
	}
	return oneBindingPerProvider(p.HeaderBindings)
}

// Validate checks the patch as Python's model does.
func (p SandboxSettingsPatch) Validate() error {
	if err := checkSandboxPatchKind(p.Kind, setFields(p)); err != nil {
		return err
	}
	if p.SetupScript != nil && len([]rune(*p.SetupScript)) > SessionSetupScriptMaxLength {
		return sdkErrorf("setup_script: String should have at most %d characters", SessionSetupScriptMaxLength)
	}
	if p.Network != nil {
		if err := p.Network.Validate(); err != nil {
			return err
		}
	}
	if p.Egress != nil {
		if err := p.Egress.Validate(); err != nil {
			return err
		}
	}
	for _, binding := range p.HeaderBindings {
		if err := binding.validate(); err != nil {
			return err
		}
	}
	return oneBindingPerProvider(p.HeaderBindings)
}

// SessionAgentSettingsPatch changes the settings a Session may change.
type SessionAgentSettingsPatch struct {
	Model                     *string                      `json:"model,omitempty"`
	Instructions              *string                      `json:"instructions,omitempty"`
	ReasoningEffort           *ReasoningEffort             `json:"reasoning_effort,omitempty"`
	Temperature               *float64                     `json:"temperature,omitempty"`
	MaxIterations             *int                         `json:"max_iterations,omitempty"`
	FirstOutputTimeoutSeconds *float64                     `json:"first_output_timeout_seconds,omitempty"`
	BashTimeout               *BashTimeout                 `json:"bash_timeout,omitempty"`
	AutoCompactThreshold      *int                         `json:"auto_compact_threshold,omitempty"`
	Builtins                  *BuiltinsSettingsPatch       `json:"builtins,omitempty"`
	Environment               *SessionSandboxSettingsPatch `json:"environment,omitempty"`
	Connectors                ConnectorEntries             `json:"connectors,omitempty"`
	Skills                    SkillEntries                 `json:"skills,omitempty"`
}

// Validate checks the patch as Python's model does.
func (p SessionAgentSettingsPatch) Validate() error {
	if p.Model != nil && *p.Model == "" {
		return NewSdkError("model: String should have at least 1 character")
	}
	if p.Instructions != nil && len([]rune(*p.Instructions)) > SessionInstructionsMaxLength {
		return sdkErrorf("instructions: String should have at most %d characters", SessionInstructionsMaxLength)
	}
	if err := checkSettingsScalars(p.ReasoningEffort, p.Temperature, p.MaxIterations, p.FirstOutputTimeoutSeconds,
		p.AutoCompactThreshold, p.BashTimeout); err != nil {
		return err
	}
	if p.Environment != nil {
		if err := checkSandboxPatchKind(p.Environment.Kind, setFields(p.Environment)); err != nil {
			return err
		}
		if err := oneBindingPerProvider(p.Environment.HeaderBindings); err != nil {
			return err
		}
	}
	if p.Connectors != nil {
		if err := checkConnectorEntries(p.Connectors); err != nil {
			return err
		}
	}
	if p.Skills != nil {
		return checkSkillEntries(p.Skills)
	}
	return nil
}

// UnmarshalJSON refuses null, which a patch cannot set, and a field the patch does not have.
func (p *SessionAgentSettingsPatch) UnmarshalJSON(data []byte) error {
	if err := refuseNulls(data); err != nil {
		return err
	}
	type plain SessionAgentSettingsPatch
	return decodeStrict(data, (*plain)(p))
}

func refuseNulls(data []byte) error {
	fields, err := rawObject(data)
	if err != nil {
		return err
	}
	var nulls []string
	for key, value := range fields {
		if string(value) == "null" {
			nulls = append(nulls, key)
		}
	}
	if len(nulls) > 0 {
		slices.Sort(nulls)
		return sdkErrorf("a patch cannot set null: leave out %s to keep the agent's value", strings.Join(nulls, ", "))
	}
	return nil
}

// AgentSettingsPatch changes an agent's settings; it adds the settings only the agent's code sets.
type AgentSettingsPatch struct {
	Model                     *string                       `json:"model,omitempty"`
	Instructions              *string                       `json:"instructions,omitempty"`
	ReasoningEffort           *ReasoningEffort              `json:"reasoning_effort,omitempty"`
	Temperature               *float64                      `json:"temperature,omitempty"`
	MaxIterations             *int                          `json:"max_iterations,omitempty"`
	FirstOutputTimeoutSeconds *float64                      `json:"first_output_timeout_seconds,omitempty"`
	BashTimeout               *BashTimeout                  `json:"bash_timeout,omitempty"`
	AutoCompactThreshold      *int                          `json:"auto_compact_threshold,omitempty"`
	Builtins                  *BuiltinsSettingsPatch        `json:"builtins,omitempty"`
	Environment               EnvironmentPatch              `json:"environment,omitempty"`
	Connectors                ConnectorEntries              `json:"connectors,omitempty"`
	Skills                    SkillEntries                  `json:"skills,omitempty"`
	Provider                  *LLMProvider                  `json:"provider,omitempty"`
	PermissionMode            *PermissionMode               `json:"permission_mode,omitempty"`
	PermissionPolicy          *PermissionPolicy             `json:"permission_policy,omitempty"`
	ToolErrors                *ToolErrors                   `json:"tool_errors,omitempty"`
	KeyedInstructions         KeyedInstructions             `json:"keyed_instructions,omitempty"`
	MaxIdenticalToolFailures  *int                          `json:"max_identical_tool_failures,omitempty"`
	StreamIdleTimeoutSeconds  *float64                      `json:"stream_idle_timeout_seconds,omitempty"`
	ProgramTimeoutSeconds     *float64                      `json:"program_timeout_seconds,omitempty"`
	MCPs                      map[string]*RemoteMCPSettings `json:"mcps,omitempty"`
}

// EnvironmentPatch is the environment of an AgentSettingsPatch: a *SandboxSettingsPatch, or an
// *UnknownSandboxSettings that replaces the environment with a kind this SDK version does not know.
type EnvironmentPatch interface{ environmentPatch() }

func (*SandboxSettingsPatch) environmentPatch()   {}
func (*UnknownSandboxSettings) environmentPatch() {}

// UnmarshalJSON refuses null and a field the patch does not have, and reads the environment by its kind.
func (p *AgentSettingsPatch) UnmarshalJSON(data []byte) error {
	if err := refuseNulls(data); err != nil {
		return err
	}
	type plain AgentSettingsPatch
	var decoded struct {
		plain
		Environment json.RawMessage `json:"environment"`
	}
	if err := decodeStrict(data, &decoded); err != nil {
		return err
	}
	*p = AgentSettingsPatch(decoded.plain)
	if len(decoded.Environment) == 0 {
		return nil
	}
	environment, err := decodeEnvironmentPatch(decoded.Environment)
	if err != nil {
		return fmt.Errorf("environment: %w", err)
	}
	p.Environment = environment
	return nil
}

func decodeEnvironmentPatch(data []byte) (EnvironmentPatch, error) {
	tag, ok, err := readTag(data, "kind")
	if err != nil {
		return nil, err
	}
	if ok && !slices.Contains([]string{"none", "bashkit", "mistral"}, tag) {
		unknown, err := decodeUnknownKind(data, tag)
		if err != nil {
			return nil, err
		}
		return &UnknownSandboxSettings{Kind: unknown.Kind, Raw: unknown.Raw}, nil
	}
	return decodeStrictAs[SandboxSettingsPatch](data)
}

// Validate checks the patch as Python's model does.
func (p AgentSettingsPatch) Validate() error {
	session := SessionAgentSettingsPatch{Model: p.Model, Instructions: p.Instructions,
		ReasoningEffort: p.ReasoningEffort, Temperature: p.Temperature, MaxIterations: p.MaxIterations,
		FirstOutputTimeoutSeconds: p.FirstOutputTimeoutSeconds, BashTimeout: p.BashTimeout,
		AutoCompactThreshold: p.AutoCompactThreshold, Builtins: p.Builtins, Connectors: p.Connectors, Skills: p.Skills}
	if err := session.Validate(); err != nil {
		return err
	}
	if sandbox, ok := p.Environment.(*SandboxSettingsPatch); ok && sandbox != nil {
		if err := sandbox.Validate(); err != nil {
			return err
		}
	}
	if p.Provider != nil && !p.Provider.valid() {
		return NewSdkError("provider: Input should be 'mistral', 'openai' or 'anthropic'")
	}
	if p.PermissionMode != nil && !p.PermissionMode.valid() {
		return NewSdkError("permission_mode: Input should be 'auto', 'ask' or 'deny'")
	}
	if p.PermissionPolicy != nil {
		if err := p.PermissionPolicy.Validate(); err != nil {
			return err
		}
		encoded, err := json.Marshal(p.PermissionPolicy)
		if err != nil {
			return err
		}
		if len(encoded) > SessionPermissionPolicyMaxBytes {
			return sdkErrorf("permission_policy is over %d bytes of JSON", SessionPermissionPolicyMaxBytes)
		}
	}
	if p.ToolErrors != nil && !p.ToolErrors.valid() {
		return NewSdkError("tool_errors: Input should be 'hide', 'show' or 'raise'")
	}
	if err := checkKeyedInstructions(p.KeyedInstructions, "settings"); err != nil {
		return err
	}
	if err := checkExperimentalScalars(p.MaxIdenticalToolFailures, p.StreamIdleTimeoutSeconds,
		p.ProgramTimeoutSeconds); err != nil {
		return err
	}
	if p.PermissionMode != nil {
		if err := checkPermissions(*p.PermissionMode, p.PermissionPolicy != nil); err != nil {
			return err
		}
	}
	for _, key := range sortedKeys(p.MCPs) {
		if p.MCPs[key] == nil {
			return sdkErrorf("mcps.%s: a patch cannot set null", key)
		}
		if err := p.MCPs[key].Validate(); err != nil {
			return err
		}
	}
	return nil
}

// The settings only the agent's code sets (Python _AGENT_ONLY_SETTINGS, _NOT_YET_SESSION_SETTINGS,
// _AGENT_ONLY_SANDBOX_SETTINGS and _AGENT_ONLY_BINDING_KINDS).
var (
	agentOnlySettings        = []string{"permission_mode", "permission_policy", "provider", "tool_errors"}
	notYetSessionSettings    = []string{"mcps"}
	agentOnlySandboxSettings = []string{"access", "docker_daemon_enabled", "docker_daemon_network_mode", "egress",
		"enable_mesh", "image", "instance_id", "network", "pre_provisioned_sandbox_id", "privileged", "setup_script"}
	agentOnlyBindingKinds = []string{"header_binding"}
)

// SessionRefusedSettings says why a Session's agent settings, the JSON object data, name a setting only the agent's
// code sets: one reason for each such setting, or none (Python session_refused_settings). A sandbox of a kind this
// SDK version does not know has its own rules, which what applies it checks.
func SessionRefusedSettings(data json.RawMessage) []string {
	fields, err := rawObject(data)
	if err != nil {
		return nil
	}
	var issues []string
	for _, name := range agentOnlySettings {
		if _, ok := fields[name]; ok {
			issues = append(issues, name+" is set by the agent's code, not by a Session")
		}
	}
	for _, name := range notYetSessionSettings {
		if _, ok := fields[name]; ok {
			issues = append(issues, name+" cannot be changed by a Session yet")
		}
	}
	environment, err := rawObject(fields["environment"])
	if err != nil || environment == nil || !knownOrNoSandboxKind(environment["kind"]) {
		return issues
	}
	for _, name := range agentOnlySandboxSettings {
		if _, ok := environment[name]; ok {
			issues = append(issues, "environment."+name+" is set by the agent's code, not by a Session")
		}
	}
	var bindings []map[string]json.RawMessage
	if json.Unmarshal(environment["header_bindings"], &bindings) != nil {
		return issues
	}
	for _, kind := range agentOnlyBindingKinds {
		for _, binding := range bindings {
			var named string
			if json.Unmarshal(binding["kind"], &named) == nil && named == kind {
				issues = append(issues, fmt.Sprintf("environment.header_bindings: a %s binds a secret, which only "+
					"the agent's code does", kind))
				break
			}
		}
	}
	return issues
}

// knownOrNoSandboxKind reports whether a patch's environment kind is absent or not one this SDK version leaves to
// a newer one: no kind, a known kind, or a kind that is not a string.
func knownOrNoSandboxKind(raw json.RawMessage) bool {
	if raw == nil || string(raw) == "null" {
		return true
	}
	var kind string
	if json.Unmarshal(raw, &kind) != nil {
		return true
	}
	return slices.Contains([]string{"none", "bashkit", "mistral"}, kind)
}

// SessionAgentCustomization is what a Session's starter changes of the agent: a SessionAgentSettingsPatch plus
// instructions added after the agent's own.
type SessionAgentCustomization struct {
	SessionAgentSettingsPatch
	AdditionalInstructions string `json:"additional_instructions,omitempty"`
}

// UnmarshalJSON reads the customization, refusing what SessionRefusedSettings refuses with its reasons, a field
// it does not have, and null.
func (c *SessionAgentCustomization) UnmarshalJSON(data []byte) error {
	if issues := SessionRefusedSettings(data); len(issues) > 0 {
		return NewSdkError(strings.Join(issues, "; "))
	}
	fields, err := rawObject(data)
	if err != nil {
		return err
	}
	var additional string
	if raw, ok := fields["additional_instructions"]; ok {
		if err := json.Unmarshal(raw, &additional); err != nil || string(raw) == "null" {
			return NewSdkError("additional_instructions: Input should be a valid string")
		}
		delete(fields, "additional_instructions")
	}
	rest, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	var patch SessionAgentSettingsPatch
	if err := json.Unmarshal(rest, &patch); err != nil {
		return err
	}
	*c = SessionAgentCustomization{SessionAgentSettingsPatch: patch, AdditionalInstructions: additional}
	return nil
}

// Validate checks the customization as Python's model does: the settings only the agent's code sets, the patch,
// and the limits of a Session.
func (c SessionAgentCustomization) Validate() error {
	encoded, err := json.Marshal(c.SessionAgentSettingsPatch)
	if err != nil {
		return err
	}
	if issues := SessionRefusedSettings(encoded); len(issues) > 0 {
		return NewSdkError(strings.Join(issues, "; "))
	}
	if len([]rune(c.AdditionalInstructions)) > SessionAdditionalInstructionsMaxLength {
		return sdkErrorf("additional_instructions: String should have at most %d characters",
			SessionAdditionalInstructionsMaxLength)
	}
	if err := c.SessionAgentSettingsPatch.Validate(); err != nil {
		return err
	}
	var issues []string
	if c.Environment != nil {
		if c.Environment.BlockPrivateIPs != nil && !*c.Environment.BlockPrivateIPs {
			issues = append(issues, "environment.block_private_ips cannot be turned off by a Session")
		}
	}
	for _, entry := range c.Connectors {
		connector, ok := entry.(*ConnectorSettings)
		if !ok {
			continue
		}
		if connector.RunAs == ConnectorRunAsDeployment {
			issues = append(issues, fmt.Sprintf("connector %s cannot run as the deployment in a Session",
				pyfmt.Repr(connector.ConnectorName)))
		}
		if slices.Contains(gatewayConnectorNames, connector.ConnectorName) {
			issues = append(issues, fmt.Sprintf("connector %s comes from the agent's code: a Session keeps it",
				pyfmt.Repr(connector.ConnectorName)))
		}
		for _, name := range []*string{&connector.ConnectorName, connector.CredentialsName} {
			if name != nil && !urlPathSafeConnectorName(*name) {
				issues = append(issues, fmt.Sprintf("connector name %s may use only letters, digits, '_', '.' and "+
					"'-', and cannot be '.' or '..'", pyfmt.Repr(*name)))
			}
		}
	}
	for _, entry := range c.Skills {
		if _, ok := entry.(*RegistrySkillSettings); ok {
			issues = append(issues, "a Session's skills cannot name a registry_skill: use all_registry_skills")
			break
		}
	}
	if len(issues) > 0 {
		return NewSdkError(strings.Join(issues, "; "))
	}
	return nil
}

var urlPathSafe = regexpMust(`^[A-Za-z0-9_.-]+$`)

func urlPathSafeConnectorName(name string) bool {
	return urlPathSafe.MatchString(name) && name != "." && name != ".."
}

// ApplyInstructions adds the customization's instructions after base.
func (c SessionAgentCustomization) ApplyInstructions(base string) string {
	switch {
	case c.AdditionalInstructions == "":
		return base
	case base == "":
		return c.AdditionalInstructions
	}
	return base + "\n\n" + c.AdditionalInstructions
}

// MarshalJSON writes the customization as Python dumps it: the patch's set fields, then additional_instructions,
// always, even empty.
func (c SessionAgentCustomization) MarshalJSON() ([]byte, error) {
	patch, err := json.Marshal(c.SessionAgentSettingsPatch)
	if err != nil {
		return nil, err
	}
	additional, err := json.Marshal(c.AdditionalInstructions)
	if err != nil {
		return nil, err
	}
	head := bytes.TrimSuffix(bytes.TrimSpace(patch), []byte("}"))
	if len(bytes.TrimSpace(head)) > 1 {
		head = append(head, ',')
	}
	return append(append(append(head, `"additional_instructions":`...), additional...), '}'), nil
}

// changedSettings are the settings the customization changes beyond the completion's, as sorted paths such as
// "environment.ttl_seconds": every agent takes model, reasoning_effort and additional_instructions, only a deployed
// one the others (Python changed_settings).
func (c SessionAgentCustomization) changedSettings() []string {
	var paths []string
	for _, name := range setFields(c.SessionAgentSettingsPatch) {
		if name != "model" && name != "reasoning_effort" && name != "environment" {
			paths = append(paths, name)
		}
	}
	if c.Environment != nil {
		for _, name := range setFields(c.Environment) {
			paths = append(paths, "environment."+name)
		}
	}
	slices.Sort(paths)
	return paths
}
