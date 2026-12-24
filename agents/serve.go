package agents

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// The project entry points of the `agents` CLI: a Go project's main.go builds its agent and hands it to Serve,
// which the CLI drives as `agents info`, `agents chat`, `agents serve` and `agents app-server` do (Python
// loader.py imports `main:agent`; a Go binary cannot be imported, so it runs and the CLI talks to it).

// ServeModeEnv is the variable the CLI sets in the project's process to say why it runs it.
const ServeModeEnv = "AGENTS_SERVE_MODE"

// The modes the CLI runs a project's binary in.
const (
	// ServeModeDescribe prints the agent's description as one JSON line on stdout and exits.
	ServeModeDescribe = "describe"
	// ServeModeAppServer serves the agent's Sessions on the session socket until stopped.
	ServeModeAppServer = "app-server"
	// ServeModeChat runs one turn, or a terminal chat, in the project's own process.
	ServeModeChat = "chat"
	// ServeModeWorker runs the agent's worker, which registers it and polls its task queue.
	ServeModeWorker = "worker"
)

// SessionSocketEnv is the Unix socket an app server serves its Sessions on.
const SessionSocketEnv = "AGENTS_SESSION_SOCKET"

// EnvironmentSocketEnv is the Unix socket of an environment a caller serves to the agent.
const EnvironmentSocketEnv = "AGENTS_ENVIRONMENT_SOCKET"

// Description is what a project says about its agent: the fields the CLI shows and sends to the control plane.
// It is the Go counterpart of what Python reads off the imported Agent.
type Description struct {
	Name           string             `json:"name"`
	Model          string             `json:"model"`
	Description    *string            `json:"description,omitempty"`
	Instructions   *string            `json:"instructions,omitempty"`
	Tools          []string           `json:"tools"`
	Connectors     []string           `json:"connectors"`
	MCPs           []string           `json:"mcps"`
	Skills         []DescriptionSkill `json:"skills"`
	Subagents      []string           `json:"subagents"`
	Hooks          []string           `json:"hooks"`
	Guardrails     []string           `json:"guardrails"`
	Sandbox        string             `json:"sandbox"`
	PermissionMode PermissionMode     `json:"permission_mode"`
	HasPolicy      bool               `json:"has_policy"`
	SDKVersion     string             `json:"sdk_version"`
	// Deploy is the configuration a deploy or a registration sends to the control plane.
	Deploy *DeployConfiguration `json:"deploy"`
}

// DescriptionSkill is a skill of the project's catalog.
type DescriptionSkill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

// Describe returns what the CLI shows and sends about agent.
func Describe(agent *Agent) *Description {
	description := &Description{Name: agent.Name(), Model: agent.Model(), Description: agent.Description(),
		Instructions: agent.Instructions(), SDKVersion: Version, PermissionMode: agent.PermissionMode(),
		HasPolicy: agent.PermissionPolicy() != nil, Tools: []string{}, Connectors: []string{}, MCPs: []string{},
		Skills: []DescriptionSkill{}, Subagents: []string{}, Hooks: []string{}, Guardrails: []string{},
		Deploy: DeployConfigurationOf(agent)}
	for _, tool := range agent.Tools() {
		description.Tools = append(description.Tools, tool.ToolID())
	}
	for _, connector := range agent.Connectors() {
		description.Connectors = append(description.Connectors, connector.ConnectorName)
	}
	for name := range agent.MCPs() {
		description.MCPs = append(description.MCPs, name)
	}
	sort.Strings(description.MCPs)
	for _, skill := range agent.Skills() {
		if local, ok := skill.(*LocalSkillBundle); ok {
			if folder, err := localSkillFolder(local); err == nil {
				description.Skills = append(description.Skills, DescriptionSkill{Name: folder.name, Description: folder.description})
			}
		}
	}
	for _, subagent := range agent.Subagents() {
		description.Subagents = append(description.Subagents, subagent.Name())
	}
	for _, hook := range agent.Hooks() {
		description.Hooks = append(description.Hooks, hook.Name)
	}
	for _, guardrail := range agent.Guardrails() {
		description.Guardrails = append(description.Guardrails, guardrail.Name)
	}
	if sandbox := agent.Environment(); sandbox != nil {
		description.Sandbox = sandboxName(sandbox)
	}
	return description
}

func sandboxName(sandbox Sandbox) string {
	switch sandbox.(type) {
	case *MistralSandbox:
		return "MistralSandbox"
	case *LocalDockerSandbox:
		return "LocalDockerSandbox"
	case *DangerousLocalSandbox:
		return "DangerousLocalSandbox"
	case *BashkitSandbox:
		return "BashkitSandbox"
	case *BlokhusSandbox:
		return "BlokhusSandbox"
	case *SocketSandbox:
		return "SocketSandbox"
	case *CustomSandbox:
		return sandbox.(*CustomSandbox).Name()
	case *NoSandbox:
		return "NoSandbox"
	}
	return "Sandbox"
}

// skillFolder is the name and description a local skill's SKILL.md declares in its YAML frontmatter.
type skillFolder struct {
	name        string
	description string
	body        string
}

func localSkillFolder(bundle *LocalSkillBundle) (*skillFolder, error) {
	for _, file := range bundle.Files {
		if file.Path != SkillEntryFile {
			continue
		}
		content, err := base64.StdEncoding.DecodeString(file.ContentBase64)
		if err != nil {
			return nil, err
		}
		name, description := skillFrontmatter(string(content))
		if name == "" {
			if dir := filepath.Base(bundle.Directory); dir != "." && dir != string(filepath.Separator) {
				name = dir
			}
		}
		text := string(content)
		if parts := strings.SplitN(text, "---", 3); len(parts) == 3 {
			return &skillFolder{name: name, description: description, body: strings.TrimLeft(parts[2], "\n")}, nil
		}
		return &skillFolder{name: name, description: description, body: text}, nil
	}
	return nil, NewSdkError("a local skill has no SKILL.md")
}

// skillFrontmatter reads the name and description of a SKILL.md's YAML frontmatter.
func skillFrontmatter(content string) (string, string) {
	lines := strings.Split(content, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return "", ""
	}
	var name, description string
	for _, line := range lines[1:] {
		if strings.TrimSpace(line) == "---" {
			break
		}
		key, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		value = strings.TrimSpace(value)
		value = strings.Trim(value, `"'`)
		switch strings.TrimSpace(key) {
		case "name":
			name = value
		case "description":
			description = value
		}
	}
	return name, description
}

// Server serves an agent's Sessions on a Unix socket, as `agents app-server` does. Register one with
// RegisterServer; the CLI and the `agents/serve` package do.
type Server interface {
	// Serve serves agent's Sessions on socketPath until ctx is done. onReady is called once the socket
	// accepts connections, with the ready line to print.
	Serve(ctx context.Context, agent *Agent, socketPath, environmentSocket string, onReady func(Ready)) error
}

// Ready is what an app server reports once it serves.
type Ready struct {
	Socket     string `json:"socket"`
	AgentName  string `json:"agent_name"`
	SDKVersion string `json:"sdk_version"`
	PID        int    `json:"pid"`
}

var (
	serverMu sync.Mutex
	server   Server
)

// RegisterServer registers the app server Serve runs. The `agents/serve` package does this in its init.
func RegisterServer(s Server) {
	serverMu.Lock()
	defer serverMu.Unlock()
	server = s
}

// Serve is what a project's main.go calls with its agent. With no AGENTS_SERVE_MODE it serves the agent's
// Sessions on the Unix socket AGENTS_SESSION_SOCKET names (agent-sessions.sock by default), as
// `agents app-server` does; the CLI runs the binary in its other modes itself. It blocks until the process is
// stopped, and returns nil on a normal stop.
func Serve(ctx context.Context, agent *Agent) error {
	mode := strings.TrimSpace(os.Getenv(ServeModeEnv))
	switch mode {
	case ServeModeDescribe:
		encoded, err := json.Marshal(Describe(agent))
		if err != nil {
			return err
		}
		_, err = fmt.Println(string(encoded))
		return err
	case ServeModeChat:
		return serveChat(ctx, agent)
	case ServeModeWorker:
		return serveWorker(ctx, agent)
	}
	serverMu.Lock()
	s := server
	serverMu.Unlock()
	if s == nil {
		return NewSdkError("the app server is not registered: import github.com/tguidoux/mistral-agents-go-unofficial/agents/serve")
	}
	socket := os.Getenv(SessionSocketEnv)
	if socket == "" {
		socket = "agent-sessions.sock"
	}
	return s.Serve(ctx, agent, socket, os.Getenv(EnvironmentSocketEnv), func(Ready) {})
}

// serveChat and serveWorker are set by the packages that implement those modes.
var (
	chatHandler   func(ctx context.Context, agent *Agent) error
	workerHandler func(ctx context.Context, agent *Agent) error
)

// RegisterChatHandler registers what Serve does in the chat mode.
func RegisterChatHandler(handler func(ctx context.Context, agent *Agent) error) {
	chatHandler = handler
}

// RegisterWorkerHandler registers what Serve does in the worker mode.
func RegisterWorkerHandler(handler func(ctx context.Context, agent *Agent) error) {
	workerHandler = handler
}

func serveChat(ctx context.Context, agent *Agent) error {
	if chatHandler == nil {
		return NewSdkError("the chat is not registered: import github.com/tguidoux/mistral-agents-go-unofficial/agents/serve")
	}
	return chatHandler(ctx, agent)
}

func serveWorker(ctx context.Context, agent *Agent) error {
	if workerHandler == nil {
		return NewSdkError("the worker is not registered: import github.com/tguidoux/mistral-agents-go-unofficial/agents/serve")
	}
	return workerHandler(ctx, agent)
}

// WorkerUnavailable is the error of a project binary built without the worker.
var WorkerUnavailable = NewSdkError("the Temporal worker is not available in this build")

// DeployConfiguration is the agent's configuration as a deploy or a registration sends it to the control plane
// (Python deploy.agent_configuration and published_config): the fields the control plane stores to show the
// agent and run its sessions. Secrets are never part of it: a secret is bound by reference.
type DeployConfiguration struct {
	Description        *string                   `json:"description,omitempty"`
	HarnessConfig      *DeployHarnessConfig      `json:"harness_config,omitempty"`
	SandboxConfig      json.RawMessage           `json:"sandbox_config,omitempty"`
	Skills             []DeploySkill             `json:"skills,omitempty"`
	Connectors         []DeployConnector         `json:"connectors"`
	ConnectorSelection *DeployConnectorSelection `json:"connector_selection,omitempty"`
	MCPServers         []DeployMCPServer         `json:"mcp_servers"`
	// SecretNames are the secrets the agent declares, to bind at deploy time.
	SecretNames []string `json:"secret_names,omitempty"`
	// AuthHeaderEnvVars maps each MCP server to the variables its auth headers are read from.
	AuthHeaderEnvVars map[string][]string `json:"auth_header_env_vars,omitempty"`
	// FileUploads says the agent takes file uploads, which a hardened deployment exchanges.
	FileUploads bool `json:"file_uploads"`
	// HasCode is true: a Go agent always runs code of its own.
	HasCode bool `json:"has_code"`
}

// DeployHarnessConfig is the agent's model configuration (Python HarnessConfigInput).
type DeployHarnessConfig struct {
	ModelName                 string            `json:"model_name"`
	Instructions              *string           `json:"instructions,omitempty"`
	PermissionMode            PermissionMode    `json:"permission_mode"`
	PermissionPolicy          *PermissionPolicy `json:"permission_policy,omitempty"`
	AutoCompactThreshold      *int              `json:"auto_compact_threshold,omitempty"`
	MaxIterations             *int              `json:"max_iterations,omitempty"`
	Temperature               *float64          `json:"temperature,omitempty"`
	Thinking                  *ReasoningEffort  `json:"thinking,omitempty"`
	FirstOutputTimeoutSeconds *float64          `json:"first_output_timeout_seconds,omitempty"`
	BashTimeout               *BashTimeout      `json:"bash_timeout,omitempty"`
	Builtins                  *Builtins         `json:"builtins,omitempty"`
	Provider                  *LLMProvider      `json:"provider,omitempty"`
	ToolErrors                *ToolErrors       `json:"tool_errors,omitempty"`
	KeyedInstructions         KeyedInstructions `json:"keyed_instructions,omitempty"`
	MaxIdenticalToolFailures  *int              `json:"max_identical_tool_failures,omitempty"`
	StreamIdleTimeoutSeconds  *float64          `json:"stream_idle_timeout_seconds,omitempty"`
	ProgramTimeoutSeconds     *float64          `json:"program_timeout_seconds,omitempty"`
}

// DeploySkill is a skill of the deploy's catalog.
type DeploySkill struct {
	Name        string `json:"name"`
	Body        string `json:"body"`
	Description string `json:"description"`
}

// DeployConnector is a connector the agent asks for.
type DeployConnector struct {
	ConnectorName   string  `json:"connector_name"`
	RunAs           string  `json:"run_as"`
	AutoAuth        bool    `json:"auto_auth"`
	CredentialsName *string `json:"credentials_name,omitempty"`
	AllowMCPUI      bool    `json:"allow_mcp_ui"`
}

// DeployConnectorSelection is the connector set the agent asks for when it names no connectors.
type DeployConnectorSelection struct {
	Type          string   `json:"type"`
	Exclude       []string `json:"exclude"`
	MaxConnectors *int     `json:"max_connectors,omitempty"`
	AutoAuth      bool     `json:"auto_auth"`
	AllowMCPUI    bool     `json:"allow_mcp_ui"`
}

// DeployMCPServer is a remote MCP server.
type DeployMCPServer struct {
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

// DeployConfigurationOf builds the control-plane configuration of agent.
func DeployConfigurationOf(agent *Agent) *DeployConfiguration {
	config := &DeployConfiguration{
		Description: agent.Description(),
		HarnessConfig: &DeployHarnessConfig{
			ModelName: agent.Model(), Instructions: agent.Instructions(), PermissionMode: agent.PermissionMode(),
			PermissionPolicy: agent.PermissionPolicy(), AutoCompactThreshold: agent.AutoCompactThreshold(),
			MaxIterations: agent.MaxIterations(), Temperature: agent.Temperature(), Thinking: agent.ReasoningEffort(),
			FirstOutputTimeoutSeconds: agent.FirstOutputTimeoutSeconds(), BashTimeout: agent.BashTimeout(),
			MaxIdenticalToolFailures: agent.MaxIdenticalToolFailures(),
			StreamIdleTimeoutSeconds: agent.StreamIdleTimeoutSeconds(), ProgramTimeoutSeconds: agent.ProgramTimeoutSeconds(),
		},
		Connectors: []DeployConnector{}, MCPServers: []DeployMCPServer{}, HasCode: true, FileUploads: agent.FileUploads(),
	}
	// Left out at the value every agent had before these fields, so an unchanged agent sends the same body.
	if agent.Builtins() != nil {
		config.HarnessConfig.Builtins = agent.Builtins()
	}
	if agent.Provider() != ProviderMistral {
		provider := agent.Provider()
		config.HarnessConfig.Provider = &provider
	}
	if agent.ToolErrors() != DefaultToolErrors {
		errors := agent.ToolErrors()
		config.HarnessConfig.ToolErrors = &errors
	}
	if keyed := agent.OrderedKeyedInstructions(); len(keyed) > 0 {
		config.HarnessConfig.KeyedInstructions = keyed
	}
	for _, connector := range agent.Connectors() {
		config.Connectors = append(config.Connectors, DeployConnector{ConnectorName: connector.ConnectorName,
			RunAs: string(connector.RunAs), AutoAuth: connector.AutoAuth, CredentialsName: connector.CredentialsName,
			AllowMCPUI: connector.AllowMCPUI})
	}
	if discovery := agent.ConnectorDiscovery(); discovery != nil {
		config.ConnectorSelection = &DeployConnectorSelection{Type: "all", Exclude: discovery.Exclude,
			MaxConnectors: discovery.MaxConnectors, AutoAuth: discovery.AutoAuth, AllowMCPUI: discovery.AllowMCPUI}
	}
	config.AuthHeaderEnvVars = map[string][]string{}
	for name, source := range agent.MCPs() {
		var variables []string
		for _, variable := range source.AuthHeaderEnvVars {
			variables = append(variables, variable)
		}
		sort.Strings(variables)
		config.AuthHeaderEnvVars[name] = variables
		server := DeployMCPServer{Name: name, URL: source.URL, DisabledTools: source.DisabledTools,
			StartupTimeoutSec: source.StartupTimeoutSeconds, ToolTimeoutSec: source.ToolTimeoutSeconds,
			Namespace: source.Namespace, SourceID: source.ID, DisplayName: source.Name}
		if !source.ModelAccessIsDefault() {
			server.ModelAccess, _ = json.Marshal(source.ModelAccess)
		}
		config.MCPServers = append(config.MCPServers, server)
	}
	sort.Slice(config.MCPServers, func(i, j int) bool { return config.MCPServers[i].Name < config.MCPServers[j].Name })
	for _, skill := range agent.Skills() {
		if local, ok := skill.(*LocalSkillBundle); ok {
			if folder, err := localSkillFolder(local); err == nil {
				config.Skills = append(config.Skills, DeploySkill{Name: folder.name, Description: folder.description,
					Body: folder.body})
			}
		}
	}
	if sandbox := agent.Environment(); sandbox != nil {
		config.SandboxConfig = deploySandboxConfig(sandbox)
		for name := range sandbox.(interface {
			SecretOrigins() map[string]MistralSecret
		}).SecretOrigins() {
			config.SecretNames = append(config.SecretNames, name)
		}
		sort.Strings(config.SecretNames)
	}
	return config
}

// deploySandboxConfig is the sandbox as the control plane stores it, or nil for one it makes none of.
func deploySandboxConfig(sandbox Sandbox) json.RawMessage {
	switch s := sandbox.(type) {
	case *BashkitSandbox:
		config := map[string]any{"kind": "bashkit", "access": string(s.Access())}
		if network := s.Network(); network.Mode != NetworkNone {
			config["bashkit_network"] = map[string]any{"allow": network.Hosts, "allow_all": network.Mode == NetworkAll}
		}
		if s.InstanceID != nil {
			config["bashkit_instance_id"] = *s.InstanceID
		}
		if !s.BlockPrivateIPs {
			config["bashkit_block_private_ips"] = false
		}
		encoded, _ := json.Marshal(config)
		return encoded
	case *BlokhusSandbox:
		encoded, _ := json.Marshal(map[string]any{"kind": "blokhus", "access": string(s.Access())})
		return encoded
	case *MistralSandbox:
		return mistralSandboxConfig(s)
	}
	return nil
}

// mistralSandboxConfig sends only what the author passed: the worker that makes the sandbox applies its own
// defaults.
func mistralSandboxConfig(sandbox *MistralSandbox) json.RawMessage {
	options := sandbox.Settings
	config := map[string]any{"kind": "mistral"}
	if access := sandbox.Access(); access != "" {
		config["access"] = string(access)
	}
	image := map[string]any{}
	for key, value := range map[string]*string{"image": options.Image, "instance_type": options.InstanceType,
		"region": options.Region, "name_prefix": options.NamePrefix} {
		if value != nil {
			image[key] = *value
		}
	}
	if len(image) > 0 {
		config["image"] = image
	}
	for key, value := range map[string]*int{"ttl_seconds": options.TTLSeconds, "idle_timeout_seconds": options.IdleTimeoutSeconds,
		"default_exec_timeout_seconds": options.DefaultExecTimeoutSeconds, "setup_script_timeout_seconds": options.SetupScriptTimeoutSeconds,
		"readiness_max_retries": options.ReadinessMaxRetries, "readiness_probe_timeout_seconds": options.ReadinessProbeTimeoutSeconds,
		"wait_ready_timeout_seconds": options.WaitReadyTimeoutSeconds} {
		if value != nil {
			config[key] = *value
		}
	}
	for key, value := range map[string]*bool{"privileged": options.Privileged, "docker_daemon_enabled": options.DockerDaemonEnabled,
		"enable_light_sleep": options.EnableLightSleep, "enable_mesh": options.EnableMesh,
		"supports_background_processes": options.SupportsBackgroundProcesses} {
		if value != nil {
			config[key] = *value
		}
	}
	for key, value := range map[string]*float64{"readiness_interval_seconds": options.ReadinessIntervalSeconds} {
		if value != nil {
			config[key] = *value
		}
	}
	for key, value := range map[string]*string{"docker_daemon_network_mode": options.DockerDaemonNetworkMode,
		"setup_script": options.SetupScript, "pre_provisioned_sandbox_id": options.PreProvisionedSandboxID} {
		if value != nil {
			config[key] = *value
		}
	}
	// No network, the default, is left out for the same reason.
	if network := sandbox.Network(); network.Mode != NetworkNone {
		encoded, _ := json.Marshal(network)
		config["network"] = encoded
	}
	if egress := sandbox.EgressPolicy(); egress.Mode != "" {
		encoded, _ := json.Marshal(egress)
		config["egress"] = encoded
	}
	if integrations, err := proxyIntegrations(sandbox.HeaderBindings(), sandbox.secretOrigins); err == nil && len(integrations) > 0 {
		encoded, _ := json.Marshal(map[string]any{"integrations": integrations})
		config["sandbox_proxy"] = encoded
	}
	encoded, _ := json.Marshal(config)
	return encoded
}

// BindSession returns the handle of a session that runs on transport, a host of the caller's: the app server
// of a project's own process, for instance. The handle keeps the handlers of opts for its waits.
func BindSession(transport Transport, sessionID string, opts ...RunOption) (*Session, error) {
	config := newRunConfig(opts)
	session := &Session{id: sessionID, transport: transport, config: config}
	if closer, ok := transport.(interface{ Close() }); ok {
		session.closer = closer
	}
	return session, nil
}
