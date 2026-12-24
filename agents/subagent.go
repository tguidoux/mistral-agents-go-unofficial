package agents

import (
	"fmt"
	"slices"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// Subagent mirrors vibe_agents.sdk.authoring.subagent.

// Subagent is an agent the model can start for a task. A nil field inherits the parent's value.
type Subagent struct {
	name                      string
	description               string
	instructions              string
	model                     *string
	provider                  *LLMProvider
	completion                CompletionConfig
	reasoningEffort           *ReasoningEffort
	temperature               *float64
	maxIterations             *int
	firstOutputTimeoutSeconds *float64
	autoCompactThreshold      *int
	tools                     []Tool
	toolsSet                  bool
	hooks                     []*Hook
	hooksSet                  bool
	mcps                      map[string]*RemoteMCP
	connectors                []*Connector
	connectorsSet             bool
	connectorDiscovery        *AllConnectors
	skills                    []AgentSkill
	skillsSet                 bool
	subagents                 []*Subagent
	subagentsSet              bool
	builtins                  *Builtins
	sandboxAccess             SandboxAccess
}

// SubagentOptions are the optional arguments of NewSubagent. A nil field inherits; an empty, non-nil slice clears.
type SubagentOptions struct {
	Model                     *string
	Provider                  *LLMProvider
	Completion                CompletionConfig
	ReasoningEffort           *ReasoningEffort
	Temperature               *float64
	MaxIterations             *int
	FirstOutputTimeoutSeconds *float64
	AutoCompactThreshold      *int
	Tools                     []Tool
	Hooks                     []*Hook
	MCPs                      map[string]*RemoteMCP
	Connectors                []AgentConnector
	Skills                    []AgentSkill
	Subagents                 []*Subagent
	Builtins                  *Builtins
	SandboxAccess             SandboxAccess
}

// NewSubagent returns a subagent, or the SdkError Python raises for the same arguments.
func NewSubagent(name, description, instructions string, options SubagentOptions) (*Subagent, error) {
	for _, field := range []struct{ name, value string }{
		{"name", name}, {"description", description}, {"instructions", instructions},
	} {
		if strings.TrimSpace(field.value) == "" {
			return nil, sdkErrorf("Subagent %s must not be blank", field.name)
		}
	}
	label := "Subagent " + pyfmt.Repr(name)
	if err := checkSubagentModel(label, options); err != nil {
		return nil, err
	}
	if err := checkSubagentLimits(label, options); err != nil {
		return nil, err
	}
	if err := checkSubagentHooksAndTools(label, options); err != nil {
		return nil, err
	}
	subagent := &Subagent{
		name:                      name,
		description:               description,
		instructions:              instructions,
		model:                     clonePointer(options.Model),
		provider:                  clonePointer(options.Provider),
		completion:                options.Completion,
		reasoningEffort:           clonePointer(options.ReasoningEffort),
		temperature:               clonePointer(options.Temperature),
		maxIterations:             clonePointer(options.MaxIterations),
		firstOutputTimeoutSeconds: clonePointer(options.FirstOutputTimeoutSeconds),
		autoCompactThreshold:      clonePointer(options.AutoCompactThreshold),
		tools:                     slices.Clone(options.Tools),
		toolsSet:                  options.Tools != nil,
		hooks:                     slices.Clone(options.Hooks),
		hooksSet:                  options.Hooks != nil,
		builtins:                  options.Builtins.clone(),
		sandboxAccess:             options.SandboxAccess,
	}
	for _, set := range []func(*Subagent, string, SubagentOptions) error{
		setSubagentConnectors, setSubagentMCPs, setSubagentSkills, setSubagentChildren,
	} {
		if err := set(subagent, label, options); err != nil {
			return nil, err
		}
	}
	return subagent, nil
}

// checkSubagentModel checks the subagent's model, provider and completion configuration.
func checkSubagentModel(label string, options SubagentOptions) error {
	if options.Model != nil && strings.TrimSpace(*options.Model) == "" {
		return sdkErrorf("%s model must not be blank; omit it to inherit", label)
	}
	if options.Provider != nil && options.Completion != nil {
		return sdkErrorf("%s: pass either provider or completion, not both", label)
	}
	if options.Provider != nil && options.Model == nil {
		return sdkErrorf("%s sets provider, which needs model as well", label)
	}
	if options.Completion != nil && options.Model != nil && options.Completion.CompletionModel() != *options.Model {
		return sdkErrorf("%s completion.model %s must match model %s", label,
			pyfmt.Repr(options.Completion.CompletionModel()), pyfmt.Repr(*options.Model))
	}
	return nil
}

// checkSubagentLimits checks the loop limits, temperature, timeouts, reasoning effort and sandbox access.
func checkSubagentLimits(label string, options SubagentOptions) error {
	if options.MaxIterations != nil && *options.MaxIterations <= 0 {
		return sdkErrorf("%s max_iterations must be greater than 0; omit it to inherit", label)
	}
	if err := checkTemperature(options.Temperature, label); err != nil {
		return err
	}
	if options.FirstOutputTimeoutSeconds != nil && *options.FirstOutputTimeoutSeconds <= 0 {
		return sdkErrorf("%s first_output_timeout_seconds must be greater than 0", label)
	}
	if options.AutoCompactThreshold != nil && *options.AutoCompactThreshold <= 0 {
		return sdkErrorf("%s auto_compact_threshold must be greater than 0; omit it to inherit", label)
	}
	if options.ReasoningEffort != nil && !options.ReasoningEffort.valid() {
		return sdkErrorf("%s reasoning_effort %s is not one of 'off', 'none', 'minimal', 'low', 'medium', "+
			"'high', 'xhigh', 'max'", label, pyfmt.Repr(string(*options.ReasoningEffort)))
	}
	if options.SandboxAccess != "" && options.SandboxAccess.rank() < 0 {
		return sdkErrorf("%s sandbox_access must be one of %s, not %s", label, sandboxAccessLevelsRepr,
			pyfmt.Repr(string(options.SandboxAccess)))
	}
	return nil
}

// checkSubagentHooksAndTools checks the subagent's hooks and tools.
func checkSubagentHooksAndTools(label string, options SubagentOptions) error {
	for _, hook := range options.Hooks {
		if hook == nil {
			return NewSdkError("Subagent hooks must subclass agents.Hook")
		}
		if err := hook.validate(label + " hook"); err != nil {
			return err
		}
	}
	if options.Tools != nil {
		return checkTools(options.Tools)
	}
	return nil
}

func setSubagentConnectors(subagent *Subagent, label string, options SubagentOptions) error {
	if options.Connectors == nil {
		return nil
	}
	connectors, discovery, err := splitConnectors(options.Connectors, label)
	if err != nil {
		return err
	}
	turnsOff := options.Builtins != nil && options.Builtins.ProgrammaticToolCalling != nil &&
		!options.Builtins.ProgrammaticToolCalling.Enabled
	if turnsOff && (len(connectors) > 0 || discovery != nil) {
		return connectorsNeedProgrammaticToolCalling(label, true)
	}
	subagent.connectors, subagent.connectorDiscovery, subagent.connectorsSet = connectors, discovery, true
	return nil
}

func setSubagentMCPs(subagent *Subagent, label string, options SubagentOptions) error {
	if options.MCPs == nil {
		return nil
	}
	if err := checkMCPSources(options.MCPs, nil, label); err != nil {
		return err
	}
	authored := slices.Clone(options.Tools)
	for _, hook := range options.Hooks {
		authored = append(authored, hook.Tools...)
	}
	if err := refuseToolNamespaces(authored, options.MCPs, []string{subagent.name}); err != nil {
		return err
	}
	subagent.mcps = make(map[string]*RemoteMCP, len(options.MCPs))
	for key, source := range options.MCPs {
		copied := *source
		subagent.mcps[key] = &copied
	}
	return nil
}

func setSubagentSkills(subagent *Subagent, _ string, options SubagentOptions) error {
	if options.Skills == nil {
		return nil
	}
	for _, skill := range options.Skills {
		switch skill.(type) {
		case *AllRegistrySkills:
			return NewSdkError("all_registry_skills() is only supported on the root Harness; omit Subagent " +
				"skills to inherit")
		case *LocalSkillBundle, *RegistrySkill:
		default:
			return NewSdkError("Subagent skills must be agents.LocalSkillBundle or agents.RegistrySkill")
		}
	}
	subagent.skills, subagent.skillsSet = slices.Clone(options.Skills), true
	return nil
}

func setSubagentChildren(subagent *Subagent, label string, options SubagentOptions) error {
	if options.Subagents == nil {
		return nil
	}
	for _, child := range options.Subagents {
		if child == nil {
			return sdkErrorf("%s subagents must not hold nil", label)
		}
	}
	subagent.subagents, subagent.subagentsSet = slices.Clone(options.Subagents), true
	return nil
}

// Name is the name the model starts the subagent by.
func (s *Subagent) Name() string { return s.name }

// Description is what the model reads about the subagent.
func (s *Subagent) Description() string { return s.description }

// Instructions are the subagent's instructions.
func (s *Subagent) Instructions() string { return s.instructions }

// Model is the subagent's model, or nil to inherit.
func (s *Subagent) Model() *string { return clonePointer(s.model) }

// Provider is the subagent's provider, or nil to inherit.
func (s *Subagent) Provider() *LLMProvider { return clonePointer(s.provider) }

// Completion is the subagent's completion config, or nil to inherit.
func (s *Subagent) Completion() CompletionConfig { return s.completion }

// ReasoningEffort is nil to inherit.
func (s *Subagent) ReasoningEffort() *ReasoningEffort { return clonePointer(s.reasoningEffort) }

// Temperature is nil to inherit.
func (s *Subagent) Temperature() *float64 { return clonePointer(s.temperature) }

// MaxIterations is nil to inherit.
func (s *Subagent) MaxIterations() *int { return clonePointer(s.maxIterations) }

// FirstOutputTimeoutSeconds is nil to inherit.
func (s *Subagent) FirstOutputTimeoutSeconds() *float64 {
	return clonePointer(s.firstOutputTimeoutSeconds)
}

// AutoCompactThreshold is nil to inherit.
func (s *Subagent) AutoCompactThreshold() *int { return clonePointer(s.autoCompactThreshold) }

// Tools are the subagent's tools, and false to inherit.
func (s *Subagent) Tools() ([]Tool, bool) { return slices.Clone(s.tools), s.toolsSet }

// Hooks are the subagent's hooks, and false to inherit.
func (s *Subagent) Hooks() ([]*Hook, bool) { return slices.Clone(s.hooks), s.hooksSet }

// MCPs are the subagent's MCP servers, or nil to inherit.
func (s *Subagent) MCPs() map[string]*RemoteMCP {
	if s.mcps == nil {
		return nil
	}
	out := make(map[string]*RemoteMCP, len(s.mcps))
	for key, source := range s.mcps {
		copied := *source
		out[key] = &copied
	}
	return out
}

// Connectors are the subagent's named connectors, and false to inherit.
func (s *Subagent) Connectors() ([]*Connector, bool) {
	return slices.Clone(s.connectors), s.connectorsSet
}

// ConnectorDiscovery is the subagent's all_connectors() selection, or nil.
func (s *Subagent) ConnectorDiscovery() *AllConnectors { return s.connectorDiscovery.clone() }

// Skills are the subagent's skills, and false to inherit.
func (s *Subagent) Skills() ([]AgentSkill, bool) { return slices.Clone(s.skills), s.skillsSet }

// Subagents are the subagent's own subagents, and false to inherit the catalog.
func (s *Subagent) Subagents() ([]*Subagent, bool) { return slices.Clone(s.subagents), s.subagentsSet }

// Builtins are the switches the subagent overrides, or nil to inherit.
func (s *Subagent) Builtins() *Builtins { return s.builtins.clone() }

// SandboxAccess is the subagent's access to the root's sandbox, or "" to inherit.
func (s *Subagent) SandboxAccess() SandboxAccess { return s.sandboxAccess }

// String names the subagent, as the Python repr.
func (s *Subagent) String() string { return fmt.Sprintf("Subagent(name=%s)", pyfmt.Repr(s.name)) }

// IdleMessageStarts says which agents a message to an idle agent starts: "direct_children" or "none".
type IdleMessageStarts string

// The idle message start policies.
const (
	IdleStartsDirectChildren IdleMessageStarts = "direct_children"
	IdleStartsNone           IdleMessageStarts = "none"
)

// IdleStarts is experimental: whether a stop holds the turns the agents of the tree start on their own.
type IdleStarts struct {
	HoldAfterStop bool `json:"hold_after_stop"`
}

// SubagentPolicy bounds the subagents of a tree. WithSubagentPolicy gives a field left at its zero value its
// default, so SubagentPolicy{MaxDepth: 3} changes only the depth.
type SubagentPolicy struct {
	// ConcurrentChildTurnLimit defaults to 10 (0 takes the default).
	ConcurrentChildTurnLimit int `json:"concurrent_child_turn_limit"`
	// MaxDepth defaults to 2 (0 takes the default).
	MaxDepth int `json:"max_depth"`
	// IdleMessageStarts defaults to "direct_children" ("" takes the default).
	IdleMessageStarts      IdleMessageStarts `json:"idle_message_starts"`
	ExperimentalIdleStarts *IdleStarts       `json:"experimental_idle_starts,omitempty"`
}

// DefaultSubagentPolicy is the policy of an agent that sets none.
func DefaultSubagentPolicy() SubagentPolicy {
	return SubagentPolicy{ConcurrentChildTurnLimit: 10, MaxDepth: 2, IdleMessageStarts: IdleStartsDirectChildren}
}

// withDefaults is p with each field left at its zero value set to its default.
func (p SubagentPolicy) withDefaults() SubagentPolicy {
	defaults := DefaultSubagentPolicy()
	if p.ConcurrentChildTurnLimit == 0 {
		p.ConcurrentChildTurnLimit = defaults.ConcurrentChildTurnLimit
	}
	if p.MaxDepth == 0 {
		p.MaxDepth = defaults.MaxDepth
	}
	if p.IdleMessageStarts == "" {
		p.IdleMessageStarts = defaults.IdleMessageStarts
	}
	return p
}

// clone is a copy of p, or nil.
func (p *SubagentPolicy) clone() *SubagentPolicy {
	if p == nil {
		return nil
	}
	copied := *p
	copied.ExperimentalIdleStarts = clonePointer(p.ExperimentalIdleStarts)
	return &copied
}

// Validate checks the policy as Python's SubagentPolicy model does. A field left at its zero value is invalid
// here: WithSubagentPolicy gives it its default first.
func (p SubagentPolicy) Validate() error {
	if p.ConcurrentChildTurnLimit < 1 {
		return NewSdkError("SubagentPolicy concurrent_child_turn_limit: Input should be greater than or equal to 1")
	}
	if p.MaxDepth < 1 {
		return NewSdkError("SubagentPolicy max_depth: Input should be greater than or equal to 1")
	}
	if p.IdleMessageStarts != IdleStartsDirectChildren && p.IdleMessageStarts != IdleStartsNone {
		return NewSdkError("SubagentPolicy idle_message_starts: Input should be 'direct_children' or 'none'")
	}
	return nil
}

// WithIdleStarts returns policy with experimental idle starts (Python experimental.with_idle_starts).
func WithIdleStarts(policy SubagentPolicy, holdAfterStop bool) SubagentPolicy {
	policy.ExperimentalIdleStarts = &IdleStarts{HoldAfterStop: holdAfterStop}
	return policy
}

// builtinsMessage is the refusal of a declaration whose built-in is off.
func builtinsMessage(owner string, declared []string, builtin string, inherited bool) string {
	fields := make([]string, len(declared))
	for i, name := range declared {
		fields[i] = name + "="
	}
	joined := strings.Join(fields, " and ")
	if inherited {
		return fmt.Sprintf("%s sets %s but inherits agents.Builtins(%s=False), so the model cannot use them. Remove %s, "+
			"or pass builtins=agents.Builtins(%s=True) to the subagent", owner, joined, builtin, joined, builtin)
	}
	return fmt.Sprintf("%s sets %s but has agents.Builtins(%s=False), so the model cannot use them. Remove %s, or "+
		"remove %s=False from builtins=", owner, joined, builtin, joined, builtin)
}

func refuseSubagentsWithoutTheirBuiltins(agentName string, builtins *Builtins, subagents []*Subagent,
	policy *SubagentPolicy) error {
	resolved := builtins.resolve()
	if !resolved.subagents {
		var fields []string
		if len(subagents) > 0 {
			fields = append(fields, "subagents")
		}
		if policy != nil {
			fields = append(fields, "subagent_policy")
		}
		if len(fields) > 0 {
			return NewSdkError(builtinsMessage("Agent "+pyfmt.Repr(agentName), fields, "subagents", false))
		}
	}
	type pending struct {
		parent resolvedBuiltins
		child  *Subagent
		path   []string
	}
	var queue []pending
	for _, child := range subagents {
		queue = append(queue, pending{resolved, child, []string{child.name}})
	}
	for len(queue) > 0 {
		item := queue[len(queue)-1]
		queue = queue[:len(queue)-1]
		childBuiltins, err := mergeBuiltins(item.parent, item.child.builtins, item.path)
		if err != nil {
			return err
		}
		owner := "Subagent " + pyfmt.Repr(strings.Join(item.path, "/"))
		for _, check := range []struct {
			name     string
			declares bool
			enabled  bool
			own      bool
		}{
			{"skills", len(item.child.skills) > 0, childBuiltins.skills,
				item.child.builtins != nil && item.child.builtins.Skills != nil},
			{"subagents", len(item.child.subagents) > 0, childBuiltins.subagents,
				item.child.builtins != nil && item.child.builtins.Subagents != nil},
		} {
			if check.declares && !check.enabled {
				return NewSdkError(builtinsMessage(owner, []string{check.name}, check.name, !check.own))
			}
		}
		for _, nested := range item.child.subagents {
			queue = append(queue, pending{childBuiltins, nested, append(slices.Clone(item.path), nested.name)})
		}
	}
	return nil
}

func mergeBuiltins(parent resolvedBuiltins, layer *Builtins, path []string) (resolvedBuiltins, error) {
	merged := parent.overlay(layer)
	if layer == nil {
		return merged, nil
	}
	if err := merged.validate(); err != nil {
		return resolvedBuiltins{}, sdkErrorf("Subagent %s builtins: %s", pyfmt.Repr(strings.Join(path, "/")),
			messageOf(err))
	}
	return merged, nil
}

func messageOf(err error) string {
	if sdk, ok := err.(*SdkError); ok {
		return sdk.Message
	}
	return err.Error()
}

func refuseConnectorsWithoutProgrammaticToolCalling(builtins resolvedBuiltins, hasConnectors bool,
	subagents []*Subagent) error {
	if hasConnectors && !builtins.programmatic {
		return connectorsNeedProgrammaticToolCalling("Agent", false)
	}
	type key struct {
		layer         *Subagent
		hasConnectors bool
		builtins      resolvedBuiltins
	}
	checked := map[key]bool{}
	var check func(catalog []*Subagent, path []string, hasConnectors bool, parent resolvedBuiltins) error
	check = func(catalog []*Subagent, path []string, hasConnectors bool, parent resolvedBuiltins) error {
		type descent struct {
			catalog       []*Subagent
			path          []string
			hasConnectors bool
			builtins      resolvedBuiltins
		}
		var descend []descent
		for _, layer := range catalog {
			k := key{layer, hasConnectors, parent}
			if checked[k] {
				continue
			}
			checked[k] = true
			childPath := append(slices.Clone(path), layer.name)
			childBuiltins, err := mergeBuiltins(parent, layer.builtins, childPath)
			if err != nil {
				return err
			}
			childHas := hasConnectors
			if layer.connectorsSet {
				childHas = len(layer.connectors) > 0 || layer.connectorDiscovery != nil
			}
			if childHas && !childBuiltins.programmatic {
				return connectorsNeedProgrammaticToolCalling("Subagent "+pyfmt.Repr(strings.Join(childPath, "/")), true)
			}
			if !childBuiltins.subagents {
				continue
			}
			childCatalog := catalog
			if layer.subagentsSet {
				childCatalog = layer.subagents
			}
			descend = append(descend, descent{childCatalog, childPath, childHas, childBuiltins})
		}
		for _, d := range descend {
			if err := check(d.catalog, d.path, d.hasConnectors, d.builtins); err != nil {
				return err
			}
		}
		return nil
	}
	return check(subagents, nil, hasConnectors, builtins)
}
