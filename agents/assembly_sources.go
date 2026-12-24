package agents

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/mistral"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sources"
)

// The capability sources a local session reaches at run time: MCP servers, Mistral connectors and skills (Python
// the local runtime's capability hosts). Each configuration gets a sources.Set the loop asks at the start of each
// turn.

// sourcesDeclaration is what one configuration declares of its sources.
type sourcesDeclaration struct {
	owner              string
	mcps               map[string]*RemoteMCP
	connectors         []*Connector
	connectorDiscovery *AllConnectors
	skills             []AgentSkill
	workspaceSkills    []*SandboxWorkspaceSkills
	subagent           bool
}

// assembleSources attaches the agent's sources to cfg, and each subagent's that declares its own.
func (a *Agent) assembleSources(cfg *harness.AgentConfig) error {
	root := sourcesDeclaration{mcps: a.mcps, connectors: a.connectors, connectorDiscovery: a.connectorDiscovery,
		skills: a.skills, workspaceSkills: a.workspaceSkills}
	set, err := a.sourcesOf(root, cfg)
	if err != nil {
		return err
	}
	cfg.Sources = set
	return a.assembleSubagentSources(a.subagents, cfg)
}

// assembleSubagentSources gives each subagent that declares sources its own set; the others inherit their parent's.
func (a *Agent) assembleSubagentSources(subagents []*Subagent, parent *harness.AgentConfig) error {
	for i, sub := range subagents {
		if i >= len(parent.Subagents) {
			break
		}
		child := parent.Subagents[i].Config
		child.Sources = parent.Sources
		if sub.mcps != nil || sub.connectorsSet || sub.skillsSet {
			declared := sourcesDeclaration{owner: "Subagent " + quote(sub.name), mcps: a.mcps,
				connectors: a.connectors, connectorDiscovery: a.connectorDiscovery, skills: a.skills, subagent: true}
			if sub.mcps != nil {
				declared.mcps = sub.mcps
			}
			if sub.connectorsSet {
				declared.connectors, declared.connectorDiscovery = sub.connectors, sub.connectorDiscovery
			}
			if sub.skillsSet {
				declared.skills = sub.skills
			}
			set, err := a.sourcesOf(declared, child)
			if err != nil {
				return err
			}
			child.Sources = set
		}
		if err := a.assembleSubagentSources(sub.subagents, child); err != nil {
			return err
		}
	}
	return nil
}

func quote(name string) string { return "'" + strings.ReplaceAll(name, "'", "\\'") + "'" }

// sourcesOf builds the sources of one configuration, or nil when it declares none.
func (a *Agent) sourcesOf(declared sourcesDeclaration, cfg *harness.AgentConfig) (harness.Sources, error) {
	config := sources.Config{Programmatic: cfg.Programmatic}
	for _, key := range sortedKeys(declared.mcps) {
		config.MCPs = append(config.MCPs, mcpServer(key, declared.mcps[key]))
	}
	if len(declared.connectors) > 0 || declared.connectorDiscovery != nil {
		config.Connectors = connectorsOf(declared.connectors, declared.connectorDiscovery)
	}
	skills, err := a.skillsOf(declared, cfg)
	if err != nil {
		return nil, err
	}
	config.Skills = skills
	if len(config.MCPs) == 0 && config.Connectors == nil && config.Skills == nil {
		return nil, nil
	}
	return sources.New(config), nil
}

// mcpServer is the runtime form of one RemoteMCP (Python McpHttpSourceConfiguration).
func mcpServer(key string, source *RemoteMCP) *sources.MCPServer {
	return &sources.MCPServer{Key: key, ID: stringOr(source.ID, key), Name: stringOr(source.Name, key),
		Namespace: stringOr(source.Namespace, key), URL: source.URL, AuthHeaderEnvVars: source.AuthHeaderEnvVars,
		ModelAccess: string(source.ModelAccess), DisabledTools: source.DisabledTools,
		StartupTimeout: time.Duration(source.StartupTimeoutSeconds * float64(time.Second)),
		ToolTimeout:    time.Duration(source.ToolTimeoutSeconds * float64(time.Second))}
}

// connectorsOf is the runtime form of the agent's connectors (Python MistralConnectorConfiguration).
func connectorsOf(slots []*Connector, discovery *AllConnectors) *sources.Connectors {
	connectors := &sources.Connectors{Client: func() (*mistral.Client, error) { return mistral.New() }}
	interactive := discovery != nil && discovery.AutoAuth
	for _, slot := range slots {
		credentials := ""
		if slot.CredentialsName != nil {
			credentials = *slot.CredentialsName
		}
		connectors.Slots = append(connectors.Slots, sources.ConnectorSlot{Name: slot.ConnectorName,
			CredentialsName: credentials})
		interactive = interactive || slot.AutoAuth
	}
	connectors.Interactive = interactive
	if discovery != nil {
		selection := discovery.clone()
		connectors.Discovery = &sources.ConnectorDiscovery{Exclude: selection.Exclude, Capped: selection.MaxConnectors != nil,
			Cap: selection.Cap, Candidates: selection.Candidates}
		if selection.MaxConnectors != nil {
			connectors.Discovery.MaxConnectors = *selection.MaxConnectors
		}
	}
	return connectors
}

// skillsOf checks the declared skills against the sandbox and prepares their files (Python _skill_delivery and
// _prepare_skill_files): a bad bundle fails before the session starts.
func (a *Agent) skillsOf(declared sourcesDeclaration, cfg *harness.AgentConfig) (*sources.Skills, error) {
	if len(declared.skills) == 0 && len(declared.workspaceSkills) == 0 {
		return nil, nil
	}
	prefix := ""
	if declared.owner != "" {
		prefix = declared.owner + " sets skills: "
	}
	executable := a.sandbox != nil && a.sandbox.IsExecutable()
	if len(declared.workspaceSkills) > 0 {
		if _, bashkit := a.sandbox.(*BashkitSandbox); !executable || bashkit {
			return nil, NewUnsupportedAgentFeatureError("skills", "SandboxWorkspaceSkills finds skills with a Python "+
				"program in the sandbox; use a sandbox that runs Python, such as environment=MistralSandbox()")
		}
	}
	if len(declared.skills) > 0 && !executable {
		return nil, NewUnsupportedAgentFeatureError("skills", prefix+"skills are served as sandbox files and "+
			sandboxTypeName(a.sandbox)+"() cannot hold files; use a sandbox that holds files, such as "+
			"environment=MistralSandbox()")
	}
	var declarations []sources.SkillDeclaration
	var unpinned []string
	for _, skill := range declared.skills {
		switch s := skill.(type) {
		case *RegistrySkill:
			if s.Version == nil {
				unpinned = append(unpinned, strings.ToLower(s.ID))
				continue
			}
			declarations = append(declarations, sources.SkillDeclaration{Registry: &sources.RegistrySkill{
				ID: strings.ToLower(s.ID), Version: *s.Version}})
		case *LocalSkillBundle:
			files := make([]sources.SkillFile, 0, len(s.Files))
			for _, file := range s.Files {
				content, err := base64.StdEncoding.DecodeString(file.ContentBase64)
				if err != nil {
					return nil, NewSdkError("content_base64 must be valid base64")
				}
				files = append(files, sources.SkillFile{Path: file.Path, Content: content, Executable: file.Executable})
			}
			declarations = append(declarations, sources.SkillDeclaration{Files: files})
		}
	}
	if len(unpinned) > 0 {
		return nil, NewUnsupportedAgentFeatureError("skills", prefix+"registry skill "+strings.Join(unpinned, ", ")+
			" has no version; sandbox files serve one exact version, so set RegistrySkill(version=...)")
	}
	refs, err := sources.PrepareSkills(declarations)
	if err != nil {
		if provisioning, ok := err.(*sources.ProvisioningError); ok {
			return nil, NewSkillProvisioningError(provisioning.Message)
		}
		return nil, err
	}
	host, ok := cfg.Sandbox.(*sandboxHost)
	if !ok {
		return nil, NewUnsupportedAgentFeatureError("skills", prefix+"skills are served as sandbox files and "+
			sandboxTypeName(a.sandbox)+"() cannot hold files; use a sandbox that holds files, such as "+
			"environment=MistralSandbox()")
	}
	skills := &sources.Skills{Refs: refs, Sandbox: host.manager, Subagent: declared.subagent}
	for _, workspace := range declared.workspaceSkills {
		skills.Workspace = append(skills.Workspace, sandbox.WorkspaceSkillSource{Root: workspace.Root, Dirs: workspace.Dirs})
	}
	return skills, nil
}

// SkillProvisioningError is a declared skill the sandbox cannot serve, such as a local bundle whose SKILL.md is not
// valid (Python SkillProvisioningError, a Temporal ApplicationError: its message starts with the class name).
type SkillProvisioningError struct {
	// Message is the reason, without the class name.
	Message string
}

// NewSkillProvisioningError returns a SkillProvisioningError.
func NewSkillProvisioningError(message string) *SkillProvisioningError {
	return &SkillProvisioningError{Message: message}
}

func (e *SkillProvisioningError) Error() string { return "SkillProvisioningError: " + e.Message }

// startSources lists the root's sources before its session starts (Python the start's materialization), and
// returns the notice of each source the session would start without.
func startSources(ctx context.Context, cfg *harness.AgentConfig) ([]string, error) {
	set, ok := cfg.Sources.(*sources.Set)
	if !ok {
		return nil, nil
	}
	update, err := set.Start(ctx)
	if err != nil {
		if provisioning, ok := err.(*sources.ProvisioningError); ok {
			return nil, NewSkillProvisioningError(provisioning.Message)
		}
		return nil, err
	}
	var leftOut []string
	for _, notice := range update.Notices {
		if sources.LeftOutSource(notice.Details) {
			leftOut = append(leftOut, notice.Message)
		}
	}
	return leftOut, nil
}

// raiseIfSourcesLeftOut cancels a session that started without some of its sources and returns
// SourcesLeftOutError, with AGENTS_SDK_STRICT_SOURCES on (Python raise_if_sources_left_out).
func (t *localTransport) raiseIfSourcesLeftOut(ctx context.Context, sessionID string, leftOut []string) error {
	if len(leftOut) == 0 || !sources.StrictSources() {
		return nil
	}
	var listed strings.Builder
	for _, message := range leftOut {
		listed.WriteString("- " + message + "\n")
	}
	message := fmt.Sprintf("%s is on, and Session %s started without these sources:\n%sFix them, or turn %s off "+
		"to start without them.", sources.StrictSourcesEnv, sessionID, listed.String(), sources.StrictSourcesEnv)
	if err := t.Cancel(ctx, sessionID); err != nil {
		message += fmt.Sprintf(" Session %s could not be cancelled: %v. To end it: session(%s).Cancel().", sessionID,
			err, pyfmt.Repr(sessionID))
	}
	return NewSourcesLeftOutError(message)
}
