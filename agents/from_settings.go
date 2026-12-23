package agents

import (
	"fmt"
	"maps"
)

// NewFromSettings builds the agent that settings describe: the same JSON that AgentSettings marshals to, which
// the Agents API and the Session API exchange (Python AgentSettings → an agent the worker runs). It takes the
// settings that name no code of their own: a model, its configuration, and the sandboxes, connectors, MCP servers
// and skills the settings union covers. A setting the union does not know is an SdkError, as Python's
// shared-worker compile refuses it.
func NewFromSettings(settings AgentSettings) (*Agent, error) {
	model := ""
	if settings.Model != nil {
		model = *settings.Model
	}
	if model == "" {
		return nil, NewSdkError("AgentSettings model: String should have at least 1 character")
	}
	var opts []Option
	if settings.Provider != nil {
		opts = append(opts, WithProvider(*settings.Provider))
	}
	if settings.Instructions != nil {
		opts = append(opts, WithInstructions(*settings.Instructions))
	}
	if len(settings.KeyedInstructions) > 0 {
		opts = append(opts, WithKeyedInstructions(maps.Clone(settings.KeyedInstructions)))
	}
	if settings.Description != nil {
		opts = append(opts, WithDescription(*settings.Description))
	}
	if settings.ReasoningEffort != nil {
		opts = append(opts, WithReasoningEffort(*settings.ReasoningEffort))
	}
	if settings.Temperature != nil {
		opts = append(opts, WithTemperature(*settings.Temperature))
	}
	if settings.MaxIterations != nil {
		opts = append(opts, WithMaxIterations(*settings.MaxIterations))
	}
	if settings.FirstOutputTimeoutSeconds != nil {
		opts = append(opts, WithFirstOutputTimeout(*settings.FirstOutputTimeoutSeconds))
	}
	if settings.MaxIdenticalToolFailures != nil {
		opts = append(opts, WithMaxIdenticalToolFailures(*settings.MaxIdenticalToolFailures))
	}
	if settings.StreamIdleTimeoutSeconds != nil {
		opts = append(opts, WithStreamIdleTimeout(*settings.StreamIdleTimeoutSeconds))
	}
	if settings.ProgramTimeoutSeconds != nil {
		opts = append(opts, WithProgramTimeout(*settings.ProgramTimeoutSeconds))
	}
	if settings.BashTimeout != nil {
		opts = append(opts, WithBashTimeout(*settings.BashTimeout))
	}
	if settings.AutoCompactThreshold != nil {
		opts = append(opts, WithAutoCompactThreshold(*settings.AutoCompactThreshold))
	}
	if settings.PermissionMode != nil {
		opts = append(opts, WithPermissionMode(*settings.PermissionMode))
	}
	if settings.PermissionPolicy != nil {
		opts = append(opts, WithPermissionPolicy(*settings.PermissionPolicy))
	}
	if settings.Builtins != nil {
		opts = append(opts, WithBuiltins(*settings.Builtins))
	}
	if settings.ToolErrors != nil {
		opts = append(opts, WithToolErrors(*settings.ToolErrors))
	}
	if settings.Environment != nil {
		sandbox, err := sandboxFromSettings(settings.Environment)
		if err != nil {
			return nil, err
		}
		opts = append(opts, WithEnvironment(sandbox))
	}
	connectors, err := connectorsFromSettings(settings.Connectors)
	if err != nil {
		return nil, err
	}
	if len(connectors) > 0 {
		opts = append(opts, WithConnectors(connectors...))
	}
	mcps, err := mcpsFromSettings(settings.MCPs)
	if err != nil {
		return nil, err
	}
	if len(mcps) > 0 {
		opts = append(opts, WithMCPs(mcps))
	}
	skills, err := skillsFromSettings(settings.Skills)
	if err != nil {
		return nil, err
	}
	if len(skills) > 0 {
		opts = append(opts, WithSkills(skills...))
	}
	return New(model, opts...)
}

func sandboxFromSettings(settings SandboxSettings) (Sandbox, error) {
	switch sandbox := settings.(type) {
	case *NoSandboxSettings:
		return NewNoSandbox()
	case *BashkitSandboxSettings:
		options := BashkitSandboxOptions{InstanceID: sandbox.InstanceID, Network: sandbox.Network,
			BlockPrivateIPs: sandbox.BlockPrivateIPs}
		if sandbox.Access != nil {
			options.Access = *sandbox.Access
		}
		return NewBashkitSandbox(options)
	case *MistralSandboxSettings:
		options := MistralSandboxOptions{Image: sandbox.Image, SupportsBackgroundProcesses: sandbox.SupportsBackgroundProcesses,
			InstanceType: sandbox.InstanceType, Region: sandbox.Region, NamePrefix: sandbox.NamePrefix,
			TTLSeconds: sandbox.TTLSeconds, IdleTimeoutSeconds: sandbox.IdleTimeoutSeconds,
			DefaultExecTimeoutSeconds: sandbox.DefaultExecTimeoutSeconds, Privileged: sandbox.Privileged,
			DockerDaemonEnabled: sandbox.DockerDaemonEnabled, DockerDaemonNetworkMode: sandbox.DockerDaemonNetworkMode,
			EnableLightSleep: sandbox.EnableLightSleep, SetupScript: sandbox.SetupScript,
			SetupScriptTimeoutSeconds: sandbox.SetupScriptTimeoutSeconds, ReadinessMaxRetries: sandbox.ReadinessMaxRetries,
			ReadinessIntervalSeconds: sandbox.ReadinessIntervalSeconds, ReadinessProbeTimeoutSeconds: sandbox.ReadinessProbeTimeoutSeconds,
			WaitReadyTimeoutSeconds: sandbox.WaitReadyTimeoutSeconds, EnableMesh: sandbox.EnableMesh,
			Network: sandbox.Network, Egress: sandbox.Egress}
		if sandbox.Access != nil {
			options.Access = *sandbox.Access
		}
		return NewMistralSandbox(options)
	}
	return nil, NewSdkError(fmt.Sprintf("AgentSettings environment: this worker runs no sandbox of kind %q",
		settings.SandboxKind()))
}

func connectorsFromSettings(entries ConnectorEntries) ([]AgentConnector, error) {
	var out []AgentConnector
	for _, entry := range entries {
		switch connector := entry.(type) {
		case *ConnectorSettings:
			built, err := NewConnector(connector.ConnectorName, ConnectorAs(connector.RunAs),
				ConnectorAutoAuth(connector.AutoAuth), ConnectorCredentials(stringValue(connector.CredentialsName)),
				ConnectorMCPUI(connector.AllowMCPUI))
			if err != nil {
				return nil, err
			}
			out = append(out, built)
		case *AllConnectorsSettings:
			var opts []AllConnectorsOption
			if connector.MaxConnectors != nil {
				opts = append(opts, MaxConnectors(*connector.MaxConnectors))
			}
			built, err := NewAllConnectors(append(opts, ExcludeConnectors(connector.Exclude...),
				AllConnectorsAutoAuth(connector.AutoAuth), AllConnectorsMCPUI(connector.AllowMCPUI))...)
			if err != nil {
				return nil, err
			}
			out = append(out, built)
		default:
			return nil, NewSdkError(fmt.Sprintf("AgentSettings connectors: this worker runs no connector of kind %q",
				entry.ConnectorKind()))
		}
	}
	return out, nil
}

func mcpsFromSettings(entries map[string]*RemoteMCPSettings) (map[string]*RemoteMCP, error) {
	if len(entries) == 0 {
		return nil, nil
	}
	out := make(map[string]*RemoteMCP, len(entries))
	for name, settings := range entries {
		if settings == nil {
			return nil, NewSdkError(fmt.Sprintf("AgentSettings mcps[%s]: needs a remote MCP server", name))
		}
		options := RemoteMCPOptions{AuthHeaderEnvVars: settings.AuthHeaderEnvVars, ModelAccess: settings.ModelAccess,
			DisabledTools: settings.DisabledTools, StartupTimeoutSeconds: settings.StartupTimeoutSeconds,
			ToolTimeoutSeconds: settings.ToolTimeoutSeconds, Namespace: stringValue(settings.Namespace),
			ID: stringValue(settings.ID), Name: stringValue(settings.Name)}
		built, err := NewRemoteMCP(settings.URL, options)
		if err != nil {
			return nil, err
		}
		out[name] = built
	}
	return out, nil
}

func skillsFromSettings(entries SkillEntries) ([]AgentSkill, error) {
	var out []AgentSkill
	for _, entry := range entries {
		switch skill := entry.(type) {
		case *RegistrySkillSettings:
			out = append(out, &RegistrySkill{ID: skill.ID, Version: skill.Version})
		case *AllRegistrySkillsSettings:
			out = append(out, NewAllRegistrySkills())
		case *LocalSkillBundleSettings:
			bundle, err := LocalSkillBundleFromDirectory(skill.Directory)
			if err != nil {
				return nil, err
			}
			out = append(out, bundle)
		default:
			return nil, NewSdkError(fmt.Sprintf("AgentSettings skills: this worker runs no skill of kind %q",
				entry.SkillKind()))
		}
	}
	return out, nil
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
