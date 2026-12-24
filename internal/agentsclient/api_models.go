// Package agentsclient is the client for the Agents API (Python mistralai.vibe_agents.agents_client): the wire
// models of api_models, the client, its error, the must-understand contract and the registration operation.
package agentsclient

import (
	"encoding/json"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/orderedjson"
)

// SessionInputSchemas maps a session input ID to the JSON Schema of the value a caller must supply.
type SessionInputSchemas map[string]map[string]any

// HarnessConfigInput is the agent's model configuration as a deploy or a registration sends it.
type HarnessConfigInput struct {
	ModelName                 string            `json:"model_name"`
	Instructions              *string           `json:"instructions,omitempty"`
	PermissionMode            string            `json:"permission_mode"`
	PermissionPolicy          json.RawMessage   `json:"permission_policy,omitempty"`
	AutoCompactThreshold      *int              `json:"auto_compact_threshold,omitempty"`
	MaxIterations             *int              `json:"max_iterations,omitempty"`
	Temperature               *float64          `json:"temperature,omitempty"`
	Thinking                  *string           `json:"thinking,omitempty"`
	FirstOutputTimeoutSeconds *float64          `json:"first_output_timeout_seconds,omitempty"`
	BashTimeout               json.RawMessage   `json:"bash_timeout,omitempty"`
	Builtins                  map[string]any    `json:"builtins,omitempty"`
	Provider                  *string           `json:"provider,omitempty"`
	ToolErrors                *string           `json:"tool_errors,omitempty"`
	KeyedInstructions         KeyedInstructions `json:"keyed_instructions,omitempty"`
	MaxIdenticalToolFailures  *int              `json:"max_identical_tool_failures,omitempty"`
	StreamIdleTimeoutSeconds  *float64          `json:"stream_idle_timeout_seconds,omitempty"`
	ProgramTimeoutSeconds     *float64          `json:"program_timeout_seconds,omitempty"`
}

// KeyedInstructions are instructions by key, in delivery order: a JSON object whose keys are written, and read, in
// that order (Python's dict).
type KeyedInstructions []orderedjson.Pair

// MarshalJSON writes the object, its keys in order.
func (k KeyedInstructions) MarshalJSON() ([]byte, error) { return orderedjson.Marshal(k) }

// UnmarshalJSON reads the object, its keys in the order of the document.
func (k *KeyedInstructions) UnmarshalJSON(data []byte) error {
	pairs, err := orderedjson.Unmarshal(data)
	if err != nil {
		return err
	}
	*k = pairs
	return nil
}

// MustUnderstandPaths are the fields a control plane must apply (Python MustUnderstand()).
func (h HarnessConfigInput) MustUnderstandPaths() []string {
	return []string{"permission_mode", "permission_policy", "builtins.*"}
}

// SkillInput is a skill of the registration's catalog.
type SkillInput struct {
	Name        string `json:"name"`
	Body        string `json:"body"`
	Description string `json:"description"`
}

// ConnectorInput is a connector the agent asks for.
type ConnectorInput struct {
	ConnectorName   string  `json:"connector_name"`
	RunAs           string  `json:"run_as"`
	AutoAuth        bool    `json:"auto_auth"`
	CredentialsName *string `json:"credentials_name,omitempty"`
	AllowMCPUI      bool    `json:"allow_mcp_ui"`
}

// SecretBindingInput is one env var on the deployed worker, bound to a workspace secret.
type SecretBindingInput struct {
	EnvVarName string `json:"env_var_name"`
	Reference  string `json:"reference"`
}

// ConnectorSelectionInput is the connector set the agent asks for when it names no connectors.
type ConnectorSelectionInput struct {
	Type          string   `json:"type"`
	Exclude       []string `json:"exclude"`
	MaxConnectors *int     `json:"max_connectors,omitempty"`
	AutoAuth      bool     `json:"auto_auth"`
	AllowMCPUI    bool     `json:"allow_mcp_ui"`
}

// PerSessionRuleInput is one Session per value of key.
type PerSessionRuleInput struct {
	Rule   string `json:"rule"`
	Key    string `json:"key"`
	Create bool   `json:"create"`
}

// NewSessionRuleInput makes every event start a new Session.
type NewSessionRuleInput struct {
	Rule string `json:"rule"`
}

// InboundSessionRule is the rule of an inbound: PerSessionRuleInput or NewSessionRuleInput.
type InboundSessionRule interface{ inboundRule() }

func (PerSessionRuleInput) inboundRule() {}
func (NewSessionRuleInput) inboundRule() {}

// InboundInput is one inbound, as the control plane receives it.
type InboundInput struct {
	ID        string             `json:"id"`
	WebhookID string             `json:"webhook_id"`
	Match     string             `json:"match"`
	Session   InboundSessionRule `json:"session"`
}

// ChannelsInput is the agent's channels: where its events come from.
type ChannelsInput struct {
	Inbounds []InboundInput `json:"inbounds"`
}

// AgentConfigurationRequest is the agent's configuration, the same fields in a deploy and in a registration.
type AgentConfigurationRequest struct {
	Description        *string                  `json:"description,omitempty"`
	HarnessConfig      *HarnessConfigInput      `json:"harness_config,omitempty"`
	SandboxConfig      json.RawMessage          `json:"sandbox_config,omitempty"`
	Skills             []SkillInput             `json:"skills,omitempty"`
	Connectors         []ConnectorInput         `json:"connectors,omitempty"`
	ConnectorSelection *ConnectorSelectionInput `json:"connector_selection,omitempty"`
	MCPServers         []json.RawMessage        `json:"mcp_servers,omitempty"`
	Channels           *ChannelsInput           `json:"channels,omitempty"`
}

// MustUnderstandPaths are the fields a control plane must apply.
func (r AgentConfigurationRequest) MustUnderstandPaths() []string {
	return []string{"connectors", "connector_selection.*", "channels.*"}
}

// CreateManagedAgentRequest is the body of a deploy.
type CreateManagedAgentRequest struct {
	AgentName             string               `json:"agent_name"`
	WorkflowName          string               `json:"workflow_name"`
	GithubURL             *string              `json:"github_url,omitempty"`
	Revision              *string              `json:"revision,omitempty"`
	WorkingDir            *string              `json:"working_dir,omitempty"`
	DockerfilePath        *string              `json:"dockerfile_path,omitempty"`
	IsHardened            bool                 `json:"is_hardened"`
	Description           *string              `json:"description,omitempty"`
	HarnessConfig         *HarnessConfigInput  `json:"harness_config,omitempty"`
	Skills                []SkillInput         `json:"skills"`
	Connectors            []ConnectorInput     `json:"connectors"`
	SecretBindings        []SecretBindingInput `json:"secret_bindings"`
	SessionInputSchemas   SessionInputSchemas  `json:"session_input_schemas,omitempty"`
	DefaultSubagentPolicy json.RawMessage      `json:"default_subagent_policy,omitempty"`
	SandboxConfig         json.RawMessage      `json:"sandbox_config,omitempty"`
	MCPServers            []json.RawMessage    `json:"mcp_servers"`
	SDKVersion            *string              `json:"sdk_version,omitempty"`
	HasCode               bool                 `json:"has_code,omitempty"`
	Channels              *ChannelsInput       `json:"channels,omitempty"`
	Default               bool                 `json:"default,omitempty"`
}

// MustUnderstandPaths are the fields a control plane must apply.
func (r CreateManagedAgentRequest) MustUnderstandPaths() []string {
	return []string{"connectors", "connector_selection.*", "channels.*", "secret_bindings", "session_input_schemas",
		"default_subagent_policy", "has_code=true", "default=true"}
}

// InboundTriggerResponse is the trigger the control plane keeps for one inbound of the agent.
type InboundTriggerResponse struct {
	InboundID  string  `json:"inbound_id"`
	TriggerID  *string `json:"trigger_id"`
	WebhookID  string  `json:"webhook_id"`
	WebhookURL *string `json:"webhook_url"`
}

// ChannelsResponse is the agent's channels, as a register or a deploy left them.
type ChannelsResponse struct {
	Triggers []InboundTriggerResponse `json:"triggers"`
}

// ManagedAgentResponse is the answer of a deploy.
type ManagedAgentResponse struct {
	AgentID    string            `json:"agent_id"`
	AgentName  string            `json:"agent_name"`
	Hosting    string            `json:"hosting"`
	ServiceID  *string           `json:"service_id"`
	ChatURL    *string           `json:"chat_url"`
	ConsoleURL *string           `json:"console_url"`
	Channels   *ChannelsResponse `json:"channels"`
	IsDefault  bool              `json:"is_default"`
}

// SandboxImageInput is the image a sandbox runs.
type SandboxImageInput struct {
	Image        *string `json:"image,omitempty"`
	InstanceType *string `json:"instance_type,omitempty"`
	Region       *string `json:"region,omitempty"`
	NamePrefix   *string `json:"name_prefix,omitempty"`
}

// BashkitNetworkInput is the network of a Bashkit sandbox.
type BashkitNetworkInput struct {
	Allow    []string `json:"allow"`
	AllowAll bool     `json:"allow_all"`
}

// GitHubProxyInput is a GitHub proxy integration.
type GitHubProxyInput struct {
	Type               string   `json:"type"`
	RepoWhitelist      []string `json:"repo_whitelist"`
	AllAccessibleRepos bool     `json:"all_accessible_repos"`
	TTLSeconds         int      `json:"ttl_seconds"`
	Host               string   `json:"host"`
}

// HeaderBindingProxyInput is a header-binding proxy integration.
type HeaderBindingProxyInput struct {
	Type       string `json:"type"`
	Host       string `json:"host"`
	PathPrefix string `json:"path_prefix"`
	Header     string `json:"header"`
	Prefix     string `json:"prefix"`
	Suffix     string `json:"suffix"`
	SecretRef  string `json:"secret_ref"`
}

// MistralApiProxyInput is a Mistral API proxy integration.
type MistralApiProxyInput struct {
	Type       string `json:"type"`
	RunAs      string `json:"run_as"`
	TTLSeconds int    `json:"ttl_seconds"`
}

// WorkspaceHeaderBindingsProxyInput is the workspace header bindings proxy integration.
type WorkspaceHeaderBindingsProxyInput struct {
	Type string `json:"type"`
}

// SandboxProxyInput is the sandbox's proxy integrations.
type SandboxProxyInput struct {
	Integrations []json.RawMessage `json:"integrations"`
}

// SandboxConfigInput is the agent's sandbox as a deploy or a registration sends it.
type SandboxConfigInput struct {
	Kind                         string               `json:"kind,omitempty"`
	Image                        *SandboxImageInput   `json:"image,omitempty"`
	PreProvisionedSandboxID      *string              `json:"pre_provisioned_sandbox_id,omitempty"`
	Privileged                   *bool                `json:"privileged,omitempty"`
	DockerDaemonEnabled          *bool                `json:"docker_daemon_enabled,omitempty"`
	DockerDaemonNetworkMode      *string              `json:"docker_daemon_network_mode,omitempty"`
	TTLSeconds                   *int                 `json:"ttl_seconds,omitempty"`
	IdleTimeoutSeconds           *int                 `json:"idle_timeout_seconds,omitempty"`
	DefaultExecTimeoutSeconds    *int                 `json:"default_exec_timeout_seconds,omitempty"`
	EnableLightSleep             *bool                `json:"enable_light_sleep,omitempty"`
	SetupScript                  *string              `json:"setup_script,omitempty"`
	SetupScriptTimeoutSeconds    *int                 `json:"setup_script_timeout_seconds,omitempty"`
	ReadinessMaxRetries          *int                 `json:"readiness_max_retries,omitempty"`
	ReadinessIntervalSeconds     *float64             `json:"readiness_interval_seconds,omitempty"`
	ReadinessProbeTimeoutSeconds *float64             `json:"readiness_probe_timeout_seconds,omitempty"`
	WaitReadyTimeoutSeconds      *float64             `json:"wait_ready_timeout_seconds,omitempty"`
	EnableMesh                   *bool                `json:"enable_mesh,omitempty"`
	SandboxProxy                 *SandboxProxyInput   `json:"sandbox_proxy,omitempty"`
	BashkitNetwork               *BashkitNetworkInput `json:"bashkit_network,omitempty"`
	Access                       *string              `json:"access,omitempty"`
	Network                      json.RawMessage      `json:"network,omitempty"`
	Egress                       json.RawMessage      `json:"egress,omitempty"`
	SupportsBackgroundProcesses  *bool                `json:"supports_background_processes,omitempty"`
	BashkitInstanceID            *string              `json:"bashkit_instance_id,omitempty"`
	BashkitBlockPrivateIPs       *bool                `json:"bashkit_block_private_ips,omitempty"`
}

// MustUnderstandPaths are the fields a control plane must apply.
func (s SandboxConfigInput) MustUnderstandPaths() []string {
	return []string{"kind", "sandbox_proxy.*", "bashkit_network.*", "access"}
}

// MistralSandboxSettingsByName are the authored MistralSandbox settings SandboxConfigInput stores under their
// own name.
var MistralSandboxSettingsByName = map[string]bool{
	"pre_provisioned_sandbox_id": true, "privileged": true, "docker_daemon_enabled": true,
	"docker_daemon_network_mode": true, "ttl_seconds": true, "idle_timeout_seconds": true,
	"default_exec_timeout_seconds": true, "enable_light_sleep": true, "setup_script": true,
	"setup_script_timeout_seconds": true, "readiness_max_retries": true, "readiness_interval_seconds": true,
	"readiness_probe_timeout_seconds": true, "wait_ready_timeout_seconds": true, "enable_mesh": true,
	"supports_background_processes": true, "image": true, "instance_type": true, "region": true,
	"name_prefix": true,
}

// PlainMCPServerInput is a remote MCP server.
type PlainMCPServerInput struct {
	Name              string          `json:"name"`
	URL               string          `json:"url"`
	DisabledTools     []string        `json:"disabled_tools"`
	StartupTimeoutSec float64         `json:"startup_timeout_sec"`
	ToolTimeoutSec    float64         `json:"tool_timeout_sec"`
	ModelAccess       json.RawMessage `json:"model_access,omitempty"`
	Namespace         *string         `json:"namespace,omitempty"`
	SourceID          *string         `json:"source_id,omitempty"`
	DisplayName       *string         `json:"display_name,omitempty"`
}

// AgentDetailResponse is one catalog agent plus the live status of its deployment.
type AgentDetailResponse struct {
	AgentID                 string              `json:"agent_id"`
	AgentName               string              `json:"agent_name"`
	DeploymentName          string              `json:"deployment_name"`
	Source                  string              `json:"source"`
	IsActive                bool                `json:"is_active"`
	Managed                 bool                `json:"managed"`
	SharedWorker            bool                `json:"shared_worker"`
	RolloutStatus           *string             `json:"rollout_status"`
	Message                 *string             `json:"message"`
	BuildPhase              *string             `json:"build_phase"`
	BuildMessage            *string             `json:"build_message"`
	BuildCommitSHA          *string             `json:"build_commit_sha"`
	BuildStartedAt          *string             `json:"build_started_at"`
	ChatURL                 *string             `json:"chat_url"`
	ConsoleURL              *string             `json:"console_url"`
	SessionInputSchemas     SessionInputSchemas `json:"session_input_schemas"`
	RequiredSessionInputIDs []string            `json:"required_session_input_ids"`
	ServiceID               *string             `json:"service_id"`
	BaseAgentID             *string             `json:"base_agent_id"`
	SettingsPatch           map[string]any      `json:"settings_patch"`
	IsDefault               bool                `json:"is_default"`
}

// RegisterAgentRequest is the body of a registration.
type RegisterAgentRequest struct {
	AgentName             string                   `json:"agent_name"`
	WorkflowName          string                   `json:"workflow_name"`
	DeploymentName        *string                  `json:"deployment_name,omitempty"`
	Description           *string                  `json:"description,omitempty"`
	HarnessConfig         *HarnessConfigInput      `json:"harness_config,omitempty"`
	SandboxConfig         json.RawMessage          `json:"sandbox_config,omitempty"`
	Skills                []SkillInput             `json:"skills,omitempty"`
	Connectors            []ConnectorInput         `json:"connectors,omitempty"`
	ConnectorSelection    *ConnectorSelectionInput `json:"connector_selection,omitempty"`
	MCPServers            []json.RawMessage        `json:"mcp_servers,omitempty"`
	Channels              *ChannelsInput           `json:"channels,omitempty"`
	SessionInputSchemas   SessionInputSchemas      `json:"session_input_schemas,omitempty"`
	DefaultSubagentPolicy json.RawMessage          `json:"default_subagent_policy,omitempty"`
	MakesOwnSandbox       bool                     `json:"makes_own_sandbox,omitempty"`
	ContentEncryption     *string                  `json:"content_encryption,omitempty"`
	CodeVersion           *string                  `json:"code_version,omitempty"`
	CodeVersionSource     *string                  `json:"code_version_source,omitempty"`
	Default               bool                     `json:"default,omitempty"`
}

// MustUnderstandPaths are the fields a control plane must apply.
func (r RegisterAgentRequest) MustUnderstandPaths() []string {
	return []string{"connectors", "connector_selection.*", "channels.*", "session_input_schemas",
		"default_subagent_policy", "makes_own_sandbox", "content_encryption", "default=true"}
}

// AgentResponse is an agent with its task queue.
type AgentResponse struct {
	AgentID            string  `json:"agent_id"`
	AgentName          string  `json:"agent_name"`
	WorkflowName       string  `json:"workflow_name"`
	DeploymentName     string  `json:"deployment_name"`
	Source             string  `json:"source"`
	IsActive           bool    `json:"is_active"`
	Managed            bool    `json:"managed"`
	ChatURL            *string `json:"chat_url"`
	ConsoleURL         *string `json:"console_url"`
	Shutdown           bool    `json:"shutdown"`
	ShuttingDown       bool    `json:"shutting_down"`
	ActiveSessionCount *int    `json:"active_session_count"`
	IsDefault          bool    `json:"is_default"`
}

// RegisterAgentResponse is the agent a register bound, with the triggers of its inbounds.
type RegisterAgentResponse struct {
	AgentResponse
	Channels *ChannelsResponse `json:"channels"`
}

// ListAgentsResponse is one page of the agents the API key's workspace can reach.
type ListAgentsResponse struct {
	Items      []AgentResponse `json:"items"`
	NextCursor *string         `json:"nextCursor"`
}

// marshalWithDefault encodes request as its fields do, then sends `default` explicitly when it is false: Python
// leaves the field out only at its default (true), so a control plane reads false as "not the default version".
func marshalWithDefault(encoded []byte, err error) ([]byte, error) {
	if err != nil {
		return nil, err
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &body); err != nil {
		return nil, err
	}
	if _, sent := body["default"]; !sent {
		body["default"] = json.RawMessage("false")
	}
	return json.Marshal(body)
}

// MarshalJSON sends `default` explicitly when it is false.
func (r RegisterAgentRequest) MarshalJSON() ([]byte, error) {
	type plain RegisterAgentRequest
	encoded, err := json.Marshal(plain(r))
	return marshalWithDefault(encoded, err)
}

// MarshalJSON sends `default` explicitly when it is false.
func (r CreateManagedAgentRequest) MarshalJSON() ([]byte, error) {
	type plain CreateManagedAgentRequest
	encoded, err := json.Marshal(plain(r))
	return marshalWithDefault(encoded, err)
}
