// Package workerbridge binds the CLI's worker seam (internal/app/workerrunner) to the Temporal worker
// (internal/app/worker): it registers the agent in its workspace as Python's serve does, then runs its worker.
package workerbridge

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/agentsclient"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/worker"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/workerrunner"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/channels/workerchannels"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
)

// Options configure the bridge; the zero value reads the process environment.
type Options struct {
	// Env is the environment the control plane settings are read from; nil for the process environment.
	Env app.Env
	// HTTPClient reaches the Agents API; nil for the default client.
	HTTPClient *http.Client
}

// New returns the worker entry point the CLI's seam calls.
func New(opts Options) workerrunner.Entry { return &bridge{opts: opts} }

// Register binds the seam to the worker. A binary that imports this package serves and deploys agents.
func Register(opts Options) {
	workerrunner.Register(New(opts))
}

type bridge struct{ opts Options }

func (b *bridge) settings() (*app.ControlPlaneSettings, error) {
	env := b.opts.Env
	if env == nil {
		env = app.ProcessEnv()
	}
	return app.LoadControlPlaneSettings(env)
}

func (b *bridge) RunWorker(ctx context.Context, agent *agents.Agent) error {
	settings, err := b.settings()
	if err != nil {
		return err
	}
	options := worker.Options{Agent: agent, APIKey: settings.APIKey, AgentsAPIURL: settings.DeployControlPlaneURL}
	if err := WithChannels(&options, agent, agent.Name()); err != nil {
		return err
	}
	return worker.Run(ctx, options)
}

// WithChannels plugs the agent's inbounds and outbounds into the worker (Python register_inbounds when the
// Workflow is built): the handlers run as the agent registered as agentName declares its inbounds.
func WithChannels(options *worker.Options, agent *agents.Agent, agentName string) error {
	if agent.Channels() != nil {
		key, err := worker.WorkerContentKey(nil)
		if err != nil {
			return err
		}
		if key != nil {
			// An outbound posts the Session's content, and the Session's channels are stored in clear.
			return worker.ErrEncryptedChannels
		}
	}
	inbounds, err := workerchannels.NewInbounds(agent, agentName)
	if err != nil {
		return err
	}
	options.InboundRouter = inbounds
	options.OutboundSink = workerchannels.NewOutbounds(agent)
	return nil
}

func (b *bridge) RunSharedWorker(ctx context.Context) error {
	settings, err := b.settings()
	if err != nil {
		return err
	}
	return worker.Run(ctx, worker.Options{SharedWorker: true, APIKey: settings.APIKey,
		AgentsAPIURL: settings.DeployControlPlaneURL, CompileSharedAgent: compileSharedAgent})
}

func (b *bridge) Serve(ctx context.Context, agent *agents.Agent, options workerrunner.ServeOptions,
	onReady func(workerrunner.Ready)) error {
	settings, err := b.settings()
	if err != nil {
		return err
	}
	name := app.ResolveAgentName(agent.Name(), options.Name)
	registration, err := b.register(ctx, agent, name, settings, options)
	if err != nil {
		return err
	}
	ready := workerrunner.Ready{AgentName: registration.AgentName, AgentID: registration.AgentID,
		DeploymentName: registration.DeploymentName, ChatURL: stringValue(registration.ChatURL),
		DebugURL: stringValue(registration.ConsoleURL), IsDefault: registration.IsDefault}
	for _, trigger := range triggersOf(registration) {
		ready.Triggers = append(ready.Triggers, workerrunner.Trigger{InboundID: trigger.InboundID,
			TriggerID: trigger.TriggerID, WebhookURL: trigger.WebhookURL})
	}
	if onReady != nil {
		onReady(ready)
	}
	workerOptions := worker.Options{Agent: agent, DeploymentName: registration.DeploymentName,
		WorkflowName: registration.WorkflowName, APIKey: settings.APIKey, AgentsAPIURL: settings.DeployControlPlaneURL}
	if err := WithChannels(&workerOptions, agent, registration.AgentName); err != nil {
		return err
	}
	return worker.Run(ctx, workerOptions)
}

// register binds the agent in its workspace (Python serve's registration).
func (b *bridge) register(ctx context.Context, agent *agents.Agent, name string, settings *app.ControlPlaneSettings,
	options workerrunner.ServeOptions) (*agentsclient.RegisterAgentResponse, error) {
	configuration := agents.DeployConfigurationOf(agent)
	request := agentsclient.RegisterAgentRequest{AgentName: name, WorkflowName: name, Description: agent.Description(),
		Default: !options.NonDefault, CodeVersion: optionalString(settings.CodeVersion)}
	if options.SendConfig && configuration != nil {
		request.HarnessConfig = app.HarnessConfigInput(configuration.HarnessConfig)
		request.SandboxConfig = configuration.SandboxConfig
		request.Skills = app.SkillInputs(configuration.Skills)
		request.Connectors = app.ConnectorInputs(configuration.Connectors)
		request.MCPServers = app.MCPServerInputs(configuration.MCPServers)
	}
	client, err := agentsclient.New(settings.DeployControlPlaneURL, settings.APIKey, b.opts.HTTPClient)
	if err != nil {
		return nil, err
	}
	defer client.Close()
	response, err := client.RegisterAgent(ctx, request, options.AllowUnsupportedSettings)
	if err != nil {
		return nil, fmt.Errorf("cannot register agent %s: %w", name, err)
	}
	return response, nil
}

func triggersOf(registration *agentsclient.RegisterAgentResponse) []agentsclient.InboundTriggerResponse {
	if registration.Channels == nil {
		return nil
	}
	return registration.Channels.Triggers
}

// compileSharedAgent builds the agent a shared worker's Session names from its settings (Python
// _compile_shared_worker_agent).
func compileSharedAgent(ctx context.Context, settings map[string]any) (*harness.AgentConfig, error) {
	encoded, err := json.Marshal(settings)
	if err != nil {
		return nil, &worker.OptionsError{Message: "The start input's shared worker agent settings do not encode"}
	}
	var agentSettings agents.AgentSettings
	if err := json.Unmarshal(encoded, &agentSettings); err != nil {
		return nil, &worker.OptionsError{Message: "The start input's shared worker agent settings are not valid: " + err.Error()}
	}
	agent, err := agents.NewFromSettings(agentSettings)
	if err != nil {
		return nil, &worker.OptionsError{Message: "The start input's agent cannot run on the shared worker: " + err.Error()}
	}
	return worker.CompileAgent(agent)
}

func optionalString(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
