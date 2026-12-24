package agents

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"

	agentstesting "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/orderedjson"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// Agent mirrors vibe_agents.sdk.authoring.agent.Agent: the declaration of an agent, which the runtime phase runs.
// Python's keyword arguments are functional options; every option is validated as Python validates the keyword.

// DefaultAgentName is the name of an agent that sets none. `agents serve` and `agents deploy` need another.
const DefaultAgentName = "default_agent"

// Agent is an agent: a model and its instructions, with the tools, sandbox, connectors, MCP servers, skills, hooks
// and subagents it can use. Build it with New; it is immutable, and With returns a changed copy.
type Agent struct {
	model                     string
	instructions              *string
	keyedInstructions         KeyedInstructions
	provider                  LLMProvider
	providerSet               bool
	completion                CompletionConfig
	name                      string
	maxIterations             *int
	firstOutputTimeoutSeconds *float64
	bashTimeout               *BashTimeout
	builtins                  *Builtins
	permissionMode            PermissionMode
	permissionPolicy          *PermissionPolicy
	autoCompactThreshold      *int
	description               *string
	reasoningEffort           *ReasoningEffort
	temperature               *float64
	outputSchema              json.RawMessage
	subagents                 []*Subagent
	subagentPolicy            *SubagentPolicy
	toolErrors                ToolErrors

	tools              []Tool
	sandbox            Sandbox
	connectors         []*Connector
	connectorDiscovery *AllConnectors
	mcps               map[string]*RemoteMCP
	skills             []AgentSkill
	workspaceSkills    []*SandboxWorkspaceSkills
	skillDiscovery     *AllRegistrySkills
	hooks              []*Hook
	guardrails         []*Hook
	secrets            map[string]MistralSecret
	redaction          []RedactionPolicy
	redactionSet       bool
	fileUploads        bool
	hasHarness         bool

	maxIdenticalToolFailures *int
	compactionCompletion     CompletionConfig
	streamIdleTimeoutSeconds *float64
	programTimeoutSeconds    *float64
	// declaredChannels is the channels= the agent declares, or nil (agents/channels.go).
	declaredChannels ChannelsDeclaration

	options []Option
	// override answers the model calls of an agent that Override returned.
	override *agentstesting.ScriptedModel
	// runtime runs the agent's local sessions; nil for DefaultLocalRuntime.
	runtime *LocalRuntime
	// remote is the deployment the agent's sessions run on, or nil for an agent that runs in-process.
	remote *RemoteDeployment
}

// KeyedInstruction is one keyed instruction: the instructions held under Key.
type KeyedInstruction struct {
	Key     string
	Content string
}

// KeyedInstructions are instructions by key, in delivery order (Python's dict of keyed_instructions, whose keys
// keep their order). On the wire they are a JSON object whose keys are written, and read, in that order.
type KeyedInstructions []KeyedInstruction

// MarshalJSON writes the instructions as one object, its keys in order.
func (k KeyedInstructions) MarshalJSON() ([]byte, error) {
	if k == nil {
		return []byte("null"), nil
	}
	pairs := make([]orderedjson.Pair, len(k))
	for i, instruction := range k {
		pairs[i] = orderedjson.Pair{Key: instruction.Key, Value: instruction.Content}
	}
	return orderedjson.Marshal(pairs)
}

// UnmarshalJSON reads an object of instructions, its keys in the order of the document. A key that comes again
// keeps its first place and its last text, as a Python dict does.
func (k *KeyedInstructions) UnmarshalJSON(data []byte) error {
	pairs, err := orderedjson.Unmarshal(data)
	if err != nil {
		return fmt.Errorf("keyed_instructions: %w", err)
	}
	if pairs == nil {
		*k = nil
		return nil
	}
	instructions := make(KeyedInstructions, len(pairs))
	for i, pair := range pairs {
		instructions[i] = KeyedInstruction{Key: pair.Key, Content: pair.Value}
	}
	*k = instructions
	return nil
}

// Map is the instructions by key.
func (k KeyedInstructions) Map() map[string]string {
	values := make(map[string]string, len(k))
	for _, instruction := range k {
		values[instruction.Key] = instruction.Content
	}
	return values
}

// Keys are the keys, in delivery order.
func (k KeyedInstructions) Keys() []string {
	keys := make([]string, len(k))
	for i, instruction := range k {
		keys[i] = instruction.Key
	}
	return keys
}

// deduplicated is k with each key once: in its first place, with its last text.
func (k KeyedInstructions) deduplicated() KeyedInstructions {
	if k == nil {
		return nil
	}
	out := make(KeyedInstructions, 0, len(k))
	index := map[string]int{}
	for _, instruction := range k {
		if at, seen := index[instruction.Key]; seen {
			out[at].Content = instruction.Content
			continue
		}
		index[instruction.Key] = len(out)
		out = append(out, instruction)
	}
	return out
}

// Option sets an argument of New, the keyword argument of Python's Agent of the same name.
type Option func(*agentConfig) error

type agentConfig struct {
	agent           *Agent
	keyed           KeyedInstructions
	keyedSet        bool
	toolsSet        bool
	environmentSet  bool
	connectorsArg   []AgentConnector
	connectorsSet   bool
	mcpsSet         bool
	skillsArg       []AgentSkill
	skillsSet       bool
	hooksSet        bool
	guardrailsSet   bool
	secretsSet      bool
	providerArg     *LLMProvider
	outputSchemaErr error
	// handleName is set while the name is a deployment handle's, which may be a platform agent's.
	handleName bool
}

// WithInstructions sets the agent's instructions.
func WithInstructions(instructions string) Option {
	return func(c *agentConfig) error { c.agent.instructions = &instructions; return nil }
}

// WithKeyedInstruction adds instructions under key, delivered in the order given. A root session starts with them;
// a subagent's session starts with none. Keys are 1 to 128 letters, digits, '.', '_', ':' or '-', not starting with
// "core." or "core:".
func WithKeyedInstruction(key, content string) Option {
	return func(c *agentConfig) error {
		c.keyed = append(c.keyed, KeyedInstruction{Key: key, Content: content}).deduplicated()
		c.keyedSet = true
		return nil
	}
}

// WithKeyedInstructions replaces the keyed instructions with instructions, delivered in their order (Python
// keyed_instructions=, whose dict keeps its order). A key given twice keeps its first place and its last text.
func WithKeyedInstructions(instructions KeyedInstructions) Option {
	return func(c *agentConfig) error {
		c.keyed = slices.Clone(instructions).deduplicated()
		if c.keyed == nil {
			c.keyed = KeyedInstructions{}
		}
		c.keyedSet = true
		return nil
	}
}

// WithProvider sets a built-in provider: "mistral" (the default), "openai" or "anthropic". It cannot be combined
// with WithCompletion.
func WithProvider(provider LLMProvider) Option {
	return func(c *agentConfig) error { c.providerArg = &provider; return nil }
}

// WithCompletion sets a full provider configuration, which replaces the provider. Its model must be the agent's.
func WithCompletion(completion CompletionConfig) Option {
	return func(c *agentConfig) error { c.agent.completion = completion; return nil }
}

// WithName names the agent. A name with "." is reserved for the platform's agents.
func WithName(name string) Option {
	return func(c *agentConfig) error { c.agent.name = name; c.handleName = false; return nil }
}

// deploymentName names a copy of a deployment handle as the handle: the control plane already serves it, so it may
// name a platform agent (Python allow_reserved_agent_name).
func deploymentName(name string) Option {
	return func(c *agentConfig) error { c.agent.name = name; c.handleName = true; return nil }
}

// WithMaxIterations caps the model calls of a turn; it must be greater than 0.
func WithMaxIterations(n int) Option {
	return func(c *agentConfig) error { c.agent.maxIterations = &n; return nil }
}

// WithFirstOutputTimeout sets how long, in seconds, a model call may take to send its first output.
func WithFirstOutputTimeout(seconds float64) Option {
	return func(c *agentConfig) error { c.agent.firstOutputTimeoutSeconds = &seconds; return nil }
}

// WithBashTimeout sets how long a bash command may run. Experimental.
func WithBashTimeout(timeout BashTimeout) Option {
	return func(c *agentConfig) error { c.agent.bashTimeout = &timeout; return nil }
}

// WithBuiltins switches the agent's built-in tools.
func WithBuiltins(builtins Builtins) Option {
	return func(c *agentConfig) error { c.agent.builtins = builtins.clone(); return nil }
}

// WithPermissionMode sets which tool calls need an approval: "auto" (the default), "ask" or "deny".
func WithPermissionMode(mode PermissionMode) Option {
	return func(c *agentConfig) error { c.agent.permissionMode = mode; return nil }
}

// WithPermissionPolicy decides each tool call by rules. It needs permission mode "auto".
func WithPermissionPolicy(policy PermissionPolicy) Option {
	return func(c *agentConfig) error { c.agent.permissionPolicy = policy.clone(); return nil }
}

// WithAutoCompactThreshold sets the context size, in tokens, past which the session compacts its history.
func WithAutoCompactThreshold(tokens int) Option {
	return func(c *agentConfig) error { c.agent.autoCompactThreshold = &tokens; return nil }
}

// WithDescription describes the agent.
func WithDescription(description string) Option {
	return func(c *agentConfig) error { c.agent.description = &description; return nil }
}

// WithReasoningEffort sets how much the model reasons.
func WithReasoningEffort(effort ReasoningEffort) Option {
	return func(c *agentConfig) error { c.agent.reasoningEffort = &effort; return nil }
}

// WithTemperature sets the model's temperature, between 0 and 2.
func WithTemperature(temperature float64) Option {
	return func(c *agentConfig) error { c.agent.temperature = &temperature; return nil }
}

// WithOutputType makes every turn's final answer match T's JSON Schema (Python output_type=). A subagent never
// inherits it. Decode the answer with CompletedOutput[T].
func WithOutputType[T any]() Option {
	return func(c *agentConfig) error {
		encoded, err := outputSchemaOf[T]()
		if err != nil {
			return err
		}
		c.agent.outputSchema = encoded
		return nil
	}
}

// outputSchemaOf is T's JSON Schema as an output type, or an SdkError for a type whose schema is not an object
// (Python checked_output_type, which asks for a Pydantic model; Go asks for a struct).
func outputSchemaOf[T any]() (json.RawMessage, error) {
	schema, err := JSONSchemaOf[T]()
	if err != nil {
		return nil, sdkErrorf("output_type must be a struct, not %T: wrap the shape in a struct, such "+
			"as `type Answer struct{ Items []string }` (%v)", *new(T), err)
	}
	if schema["type"] != "object" {
		return nil, sdkErrorf("output_type must be a struct, not %s: wrap the shape in a struct, such "+
			"as `type Answer struct{ Items []string }`", typeLabel[T]())
	}
	return json.Marshal(schema)
}

// WithOutputSchema makes every turn's final answer match schema, a JSON Schema of an object.
func WithOutputSchema(schema json.RawMessage) Option {
	return func(c *agentConfig) error {
		var decoded map[string]any
		if err := json.Unmarshal(schema, &decoded); err != nil || decoded["type"] != "object" {
			return NewSdkError("output_type must be a struct: the output schema must be a JSON " +
				"Schema of an object")
		}
		c.agent.outputSchema = slices.Clone(schema)
		return nil
	}
}

func typeLabel[T any]() string {
	return fmt.Sprintf("%T", *new(T))
}

// WithSubagents sets the agents the model can start.
func WithSubagents(subagents ...*Subagent) Option {
	return func(c *agentConfig) error { c.agent.subagents = slices.Clone(subagents); return nil }
}

// WithSubagentPolicy bounds the subagents of the agent's tree. A field left at its zero value takes its default.
func WithSubagentPolicy(policy SubagentPolicy) Option {
	return func(c *agentConfig) error {
		policy = policy.withDefaults()
		c.agent.subagentPolicy = policy.clone()
		return nil
	}
}

// WithToolErrors sets what the model sees when a tool fails: "hide" (the default), "show" or "raise".
func WithToolErrors(toolErrors ToolErrors) Option {
	return func(c *agentConfig) error { c.agent.toolErrors = toolErrors; return nil }
}

// WithTools sets the agent's tools: *FuncTool and *ClientTool values.
func WithTools(tools ...Tool) Option {
	return func(c *agentConfig) error { c.agent.tools = slices.Clone(tools); c.toolsSet = true; return nil }
}

// WithEnvironment sets the agent's sandbox (Python environment=). It defaults to NoSandbox.
func WithEnvironment(sandbox Sandbox) Option {
	return func(c *agentConfig) error { c.agent.sandbox = sandbox; c.environmentSet = true; return nil }
}

// WithConnectors sets the agent's connectors: *Connector values and at most one *AllConnectors.
func WithConnectors(connectors ...AgentConnector) Option {
	return func(c *agentConfig) error {
		c.connectorsArg = slices.Clone(connectors)
		c.connectorsSet = true
		return nil
	}
}

// WithMCPs sets the agent's MCP servers by key.
func WithMCPs(mcps map[string]*RemoteMCP) Option {
	return func(c *agentConfig) error { c.agent.mcps = maps.Clone(mcps); c.mcpsSet = true; return nil }
}

// WithSkills sets the agent's skills.
func WithSkills(skills ...AgentSkill) Option {
	return func(c *agentConfig) error { c.skillsArg = slices.Clone(skills); c.skillsSet = true; return nil }
}

// WithHooks sets the agent's hooks.
func WithHooks(hooks ...*Hook) Option {
	return func(c *agentConfig) error { c.agent.hooks = slices.Clone(hooks); c.hooksSet = true; return nil }
}

// WithGuardrails sets the agent's guardrails: hooks that run for every tool call.
func WithGuardrails(guardrails ...*Hook) Option {
	return func(c *agentConfig) error {
		c.agent.guardrails = slices.Clone(guardrails)
		c.guardrailsSet = true
		return nil
	}
}

// WithSecrets declares the agent's secrets by name. Destinations, such as a HeaderBinding, name them.
func WithSecrets(secrets map[string]MistralSecret) Option {
	return func(c *agentConfig) error { c.agent.secrets = maps.Clone(secrets); c.secretsSet = true; return nil }
}

// RedactionPolicy masks secrets and personal data in the agent's traces: it returns the value to record, or false
// to drop it.
type RedactionPolicy func(key string, value any) (any, bool)

// WithRedaction sets the agent's redaction policies, applied in order. No policies turn redaction off.
func WithRedaction(policies ...RedactionPolicy) Option {
	return func(c *agentConfig) error {
		for _, policy := range policies {
			if policy == nil {
				return NewSdkError("Agent redaction must be a redaction policy, a (key, value) -> value | None " +
					"function, or a list of them; got NoneType")
			}
		}
		c.agent.redaction = slices.Clone(policies)
		c.agent.redactionSet = true
		return nil
	}
}

// WithFileUploads lets the session take uploaded files. It needs a MistralSandbox. Experimental.
func WithFileUploads(enabled bool) Option {
	return func(c *agentConfig) error { c.agent.fileUploads = enabled; return nil }
}

// WithMaxIdenticalToolFailures stops the turn after n identical failed tool calls. Experimental.
func WithMaxIdenticalToolFailures(n int) Option {
	return func(c *agentConfig) error { c.agent.maxIdenticalToolFailures = &n; return nil }
}

// WithCompactionCompletion sets the model configuration that compacts the history. Experimental.
func WithCompactionCompletion(completion CompletionConfig) Option {
	return func(c *agentConfig) error {
		if completion == nil {
			return NewSdkError("Agent compaction_completion takes a completion config, not NoneType")
		}
		c.agent.compactionCompletion = completion
		return nil
	}
}

// WithStreamIdleTimeout sets how long, in seconds, a model's stream may stay idle. Experimental.
func WithStreamIdleTimeout(seconds float64) Option {
	return func(c *agentConfig) error { c.agent.streamIdleTimeoutSeconds = &seconds; return nil }
}

// WithProgramTimeout sets how long, in seconds, each run_typescript program may run, at most 14400. Experimental.
func WithProgramTimeout(seconds float64) Option {
	return func(c *agentConfig) error { c.agent.programTimeoutSeconds = &seconds; return nil }
}

// New declares an agent of model, or returns the SdkError Python raises for the same arguments.
func New(model string, opts ...Option) (*Agent, error) {
	return build(model, slices.Clone(opts))
}

func build(model string, opts []Option) (*Agent, error) {
	agent := &Agent{
		model:          model,
		provider:       ProviderMistral,
		name:           DefaultAgentName,
		permissionMode: PermissionModeAuto,
		toolErrors:     DefaultToolErrors,
		options:        opts,
	}
	config := &agentConfig{agent: agent}
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		if err := opt(config); err != nil {
			return nil, err
		}
	}
	if err := agent.validate(config); err != nil {
		return nil, err
	}
	return agent, nil
}

// With returns a copy of the agent with opts applied after its own options (Python model_copy(update=...)). A copy
// of a deployment handle (LoadFrom) is a handle to the same deployment.
func (a *Agent) With(opts ...Option) (*Agent, error) {
	return a.rebuilt(build(a.model, a.copiedOptions(opts)))
}

// WithModel returns a copy of the agent with another model.
func (a *Agent) WithModel(model string, opts ...Option) (*Agent, error) {
	return a.rebuilt(build(model, a.copiedOptions(opts)))
}

// copiedOptions are the options of a copy: the agent's own, then opts. A deployment handle's name, which LoadFrom
// sets outside the options, comes first so that opts may change it.
func (a *Agent) copiedOptions(opts []Option) []Option {
	var copied []Option
	if a.remote != nil {
		copied = append(copied, deploymentName(a.name))
	}
	copied = append(copied, a.options...)
	return append(copied, opts...)
}

// rebuilt keeps the copy's override, runtime and deployment.
func (a *Agent) rebuilt(copied *Agent, err error) (*Agent, error) {
	if err != nil {
		return nil, err
	}
	copied.override, copied.runtime, copied.remote = a.override, a.runtime, a.remote
	if a.remote != nil {
		// The handle's own options stay as LoadFrom left them: its name is not one of them.
		copied.options = copied.options[1:]
	}
	return copied, nil
}

// validate checks the agent as Python's Agent.__init__ does. The checks run in Python's order, so the first
// error is the one Python raises for the same arguments.
func (a *Agent) validate(c *agentConfig) error {
	for _, check := range []func(*agentConfig) error{
		func(*agentConfig) error { return a.validateExperimental() },
		func(*agentConfig) error { return a.validateBashTimeout() },
		a.validateNameAndLimits,
		a.validateModel,
		func(*agentConfig) error { return a.validatePermissions() },
		func(*agentConfig) error { return a.validateSubagents() },
	} {
		if err := check(c); err != nil {
			return err
		}
	}
	a.hasHarness = a.fileUploads || c.toolsSet || c.environmentSet || c.connectorsSet || c.mcpsSet || c.skillsSet ||
		c.hooksSet || c.guardrailsSet || c.secretsSet
	if a.hasHarness {
		if err := a.validateHarness(c); err != nil {
			return err
		}
	}
	if err := a.checkChannels(); err != nil {
		return err
	}
	return a.checkAgent()
}

func (a *Agent) validateBashTimeout() error {
	if a.bashTimeout == nil {
		return nil
	}
	warnExperimental("bash_timeout=")
	return a.bashTimeout.Validate()
}

// validateNameAndLimits checks the name, the loop limits, the temperature and the keyed instructions.
func (a *Agent) validateNameAndLimits(c *agentConfig) error {
	label := "Agent " + pyfmt.Repr(a.name)
	if strings.Contains(a.name, ".") && !c.handleName {
		return sdkErrorf("Agent name %s is reserved by the platform: names that contain '.' belong to platform "+
			"agents. Choose another name.", pyfmt.Repr(a.name))
	}
	if a.maxIterations != nil && *a.maxIterations <= 0 {
		return NewSdkError("Agent max_iterations must be greater than 0; omit it for no limit")
	}
	if a.autoCompactThreshold != nil && *a.autoCompactThreshold <= 0 {
		return NewSdkError("Agent auto_compact_threshold must be greater than 0; omit it to use the model's default")
	}
	if err := checkTemperature(a.temperature, label); err != nil {
		return err
	}
	if c.keyedSet {
		if err := checkKeyedInstructions(c.keyed, label); err != nil {
			return err
		}
		a.keyedInstructions = c.keyed
	}
	return nil
}

// validateModel checks the provider or completion configuration and the model call timeout.
func (a *Agent) validateModel(c *agentConfig) error {
	if c.providerArg != nil {
		if a.completion != nil {
			return NewSdkError("Pass either provider or completion, not both")
		}
		if !c.providerArg.valid() {
			return sdkErrorf("Agent provider: Input should be 'mistral', 'openai' or 'anthropic'")
		}
		a.provider = *c.providerArg
		a.providerSet = true
	}
	if a.completion != nil && a.completion.CompletionModel() != a.model {
		return sdkErrorf("completion.model %s must match Agent.model %s", pyfmt.Repr(a.completion.CompletionModel()),
			pyfmt.Repr(a.model))
	}
	if a.firstOutputTimeoutSeconds != nil && *a.firstOutputTimeoutSeconds <= 0 {
		return NewSdkError("first_output_timeout_seconds: Input should be greater than 0")
	}
	return nil
}

// validatePermissions checks the permission mode and policy, the reasoning effort, tool_errors and the builtins.
func (a *Agent) validatePermissions() error {
	if !a.permissionMode.valid() {
		return sdkErrorf("permission_mode: Input should be 'auto', 'ask' or 'deny'")
	}
	if a.permissionPolicy != nil {
		if err := a.permissionPolicy.Validate(); err != nil {
			return err
		}
	}
	if err := checkPermissions(a.permissionMode, a.permissionPolicy != nil); err != nil {
		return err
	}
	if a.reasoningEffort != nil && !a.reasoningEffort.valid() {
		return NewSdkError("reasoning_effort: Input should be 'off', 'none', 'minimal', 'low', 'medium', 'high', " +
			"'xhigh' or 'max'")
	}
	if !a.toolErrors.valid() {
		return NewSdkError("tool_errors: Input should be 'hide', 'show' or 'raise'")
	}
	if a.builtins != nil {
		return a.builtins.Validate()
	}
	return nil
}

// validateSubagents checks the subagent policy and the subagents, and warns when the policy denies starting them.
func (a *Agent) validateSubagents() error {
	if a.subagentPolicy != nil {
		if err := a.subagentPolicy.Validate(); err != nil {
			return err
		}
	}
	for _, subagent := range a.subagents {
		if subagent == nil {
			return NewSdkError("Agent subagents must not hold nil")
		}
	}
	if err := refuseSubagentsWithoutTheirBuiltins(a.name, a.builtins, a.subagents, a.subagentPolicy); err != nil {
		return err
	}
	if len(a.subagents) > 0 && a.permissionPolicy != nil && a.permissionPolicy.AlwaysDenies("agents.spawn") {
		slog.Warn("This agent declares subagents, but its permission policy denies 'agents.spawn', so the model " +
			"cannot start them. Put a PermissionRule that allows or asks for 'agents.spawn' before the first rule " +
			"that matches it, or change that rule; if no rule matches, change the policy default from 'deny'.")
	}
	return nil
}

func (a *Agent) validateExperimental() error {
	if a.fileUploads {
		warnExperimental("file_uploads=")
	}
	if a.maxIdenticalToolFailures != nil {
		if *a.maxIdenticalToolFailures <= 0 {
			return NewSdkError("Agent max_identical_tool_failures must be greater than 0; omit it for no limit")
		}
		warnExperimental("max_identical_tool_failures=")
	}
	if a.compactionCompletion != nil {
		warnExperimental("compaction_completion=")
	}
	if a.streamIdleTimeoutSeconds != nil {
		value := *a.streamIdleTimeoutSeconds
		if math.IsNaN(value) || math.IsInf(value, 0) || value <= 0 {
			return NewSdkError("Agent stream_idle_timeout_seconds must be a finite number of seconds greater than 0; " +
				"omit it for the default")
		}
		warnExperimental("stream_idle_timeout_seconds=")
	}
	if a.programTimeoutSeconds != nil {
		value := *a.programTimeoutSeconds
		if math.IsNaN(value) || !(value > 0 && value <= MaxProgramTimeoutSeconds) {
			return sdkErrorf("Agent program_timeout_seconds must be a finite number of seconds greater than 0 and at "+
				"most %d (4 hours); omit it for the default", MaxProgramTimeoutSeconds)
		}
		warnExperimental("program_timeout_seconds=")
	}
	return nil
}

// validateHarness checks the capabilities as Python's Harness does.
func (a *Agent) validateHarness(c *agentConfig) error {
	if a.sandbox == nil {
		sandbox, err := NewNoSandbox()
		if err != nil {
			return err
		}
		a.sandbox = sandbox
	}
	readBySandbox := []string{}
	if mistral, ok := a.sandbox.(*MistralSandbox); ok {
		readBySandbox = mistral.SecretNames()
	}
	for _, name := range sortedKeys(a.secrets) {
		if err := validateSecretName(name); err != nil {
			return err
		}
		origin := a.secrets[name]
		if err := origin.Validate(); err != nil {
			return err
		}
		if !origin.WorkerEnv && !slices.Contains(readBySandbox, name) {
			return sdkErrorf("Secret %s is a MistralSecret without worker_env=True that no agents.HeaderBinding of "+
				"a MistralSandbox names; set worker_env=True to give it to the worker, or name it in a HeaderBinding",
				pyfmt.Repr(name))
		}
	}
	bound, err := bindSecretOrigins(a.sandbox, a.secrets)
	if err != nil {
		return err
	}
	a.sandbox = bound
	if err := checkTools(a.tools); err != nil {
		return err
	}
	for _, guardrail := range a.guardrails {
		if guardrail == nil {
			return NewSdkError("Harness guardrails must subclass agents.Hook")
		}
		if err := guardrail.validate("Harness guardrail"); err != nil {
			return err
		}
		if guardrail.MatchTools != nil {
			return sdkErrorf("Harness guardrail %s sets match_tools: a guardrail runs for every tool call, so a wrong "+
				"ID never lets a call past it. Check the tool in pre_tool_call.", guardrail.label())
		}
	}
	for _, hook := range a.hooks {
		if hook == nil {
			return NewSdkError("Harness hooks must subclass agents.Hook")
		}
		if err := hook.validate("Harness hook"); err != nil {
			return err
		}
	}
	connectors, discovery, err := splitConnectors(c.connectorsArg, "Agent")
	if err != nil {
		return err
	}
	a.connectors, a.connectorDiscovery = connectors, discovery
	skills, workspace, skillDiscovery, err := splitSkills(c.skillsArg)
	if err != nil {
		return err
	}
	a.skills, a.workspaceSkills, a.skillDiscovery = skills, workspace, skillDiscovery
	if a.fileUploads {
		if _, ok := a.sandbox.(*MistralSandbox); !ok {
			// Python refuses this when the agent starts a session; the declaration keeps it.
			slog.Debug("file_uploads needs a MistralSandbox", slog.String("sandbox", sandboxTypeName(a.sandbox)))
		}
	}
	return nil
}

// checkAgent runs the checks that span the agent's arguments (Python check_agent).
func (a *Agent) checkAgent() error {
	if err := checkTemperature(a.temperature, "Agent "+pyfmt.Repr(a.name)); err != nil {
		return err
	}
	resolved := a.builtins.resolve()
	if a.hasHarness {
		if len(a.mcps) > 0 {
			programmatic := resolved.programmatic
			if err := checkMCPSources(a.mcps, &programmatic, ""); err != nil {
				return err
			}
			authored := slices.Clone(a.tools)
			for _, hook := range append(slices.Clone(a.guardrails), a.hooks...) {
				authored = append(authored, hook.Tools...)
			}
			if err := refuseToolNamespaces(authored, a.mcps, nil); err != nil {
				return err
			}
		}
		if !resolved.skills && (len(a.skills) > 0 || len(a.workspaceSkills) > 0 || a.skillDiscovery != nil) {
			return NewSdkError(builtinsMessage("Agent "+pyfmt.Repr(a.name), []string{"skills"}, "skills", false))
		}
	}
	hasConnectors := a.hasHarness && (len(a.connectors) > 0 || a.connectorDiscovery != nil)
	return refuseConnectorsWithoutProgrammaticToolCalling(resolved, hasConnectors, a.subagents)
}

var instructionsKey = regexp.MustCompile(`^[A-Za-z0-9._:-]+$`)

// checkKeyedInstructions refuses each key or text a session refuses, in order, as Python's
// _checked_keyed_instructions.
func checkKeyedInstructions(instructions KeyedInstructions, owner string) error {
	var issues []string
	for _, instruction := range instructions {
		key, content := instruction.Key, instruction.Content
		switch {
		case key == "":
			issues = append(issues, fmt.Sprintf("%s: key: String should have at least 1 character", pyfmt.Repr(key)))
		case len(key) > 128:
			issues = append(issues, fmt.Sprintf("%s: key: String should have at most 128 characters", pyfmt.Repr(key)))
		case !instructionsKey.MatchString(key):
			issues = append(issues, fmt.Sprintf("%s: key: String should match pattern '^[A-Za-z0-9._:-]+$'", pyfmt.Repr(key)))
		case strings.HasPrefix(strings.ToLower(key), "core.") || strings.HasPrefix(strings.ToLower(key), "core:"):
			issues = append(issues, fmt.Sprintf("%s: key: Value error, instructions keys starting with 'core.' or "+
				"'core:', in any letter case, are reserved for the harness", pyfmt.Repr(key)))
		}
		if strings.TrimSpace(content) == "" {
			issues = append(issues, fmt.Sprintf("%s: content: String should match pattern '\\S'", pyfmt.Repr(key)))
		}
	}
	if len(issues) > 0 {
		return sdkErrorf("%s keyed_instructions: %s", owner, strings.Join(issues, "; "))
	}
	return nil
}

// The getters return copies: changing what they return never changes the agent.

// clonePointer is a copy of *p, or nil.
func clonePointer[T any](p *T) *T {
	if p == nil {
		return nil
	}
	copied := *p
	return &copied
}

// Model is the model the agent calls.
func (a *Agent) Model() string { return a.model }

// Instructions are the agent's instructions, or nil.
func (a *Agent) Instructions() *string { return clonePointer(a.instructions) }

// KeyedInstructions are the instructions a root session starts with, by key, and the keys in delivery order.
func (a *Agent) KeyedInstructions() (map[string]string, []string) {
	return a.keyedInstructions.Map(), a.keyedInstructions.Keys()
}

// OrderedKeyedInstructions are the instructions a root session starts with, in delivery order.
func (a *Agent) OrderedKeyedInstructions() KeyedInstructions {
	return slices.Clone(a.keyedInstructions)
}

// Provider is the built-in provider; it is "mistral" unless set, and meaningless with a Completion.
func (a *Agent) Provider() LLMProvider { return a.provider }

// Completion is the full provider configuration, or nil.
func (a *Agent) Completion() CompletionConfig { return a.completion }

// Name is the agent's name.
func (a *Agent) Name() string { return a.name }

// MaxIterations is the cap on a turn's model calls, or nil.
func (a *Agent) MaxIterations() *int { return clonePointer(a.maxIterations) }

// FirstOutputTimeoutSeconds is nil for the default.
func (a *Agent) FirstOutputTimeoutSeconds() *float64 {
	return clonePointer(a.firstOutputTimeoutSeconds)
}

// BashTimeout is nil for the host's timeouts.
func (a *Agent) BashTimeout() *BashTimeout { return clonePointer(a.bashTimeout) }

// Builtins are the built-in switches the agent sets, or nil for the defaults.
func (a *Agent) Builtins() *Builtins { return a.builtins.clone() }

// PermissionMode is "auto", "ask" or "deny".
func (a *Agent) PermissionMode() PermissionMode { return a.permissionMode }

// PermissionPolicy is the agent's policy, or nil.
func (a *Agent) PermissionPolicy() *PermissionPolicy { return a.permissionPolicy.clone() }

// AutoCompactThreshold is nil for the model's default.
func (a *Agent) AutoCompactThreshold() *int { return clonePointer(a.autoCompactThreshold) }

// Description is the agent's description, or nil.
func (a *Agent) Description() *string { return clonePointer(a.description) }

// ReasoningEffort is nil for the model's default.
func (a *Agent) ReasoningEffort() *ReasoningEffort { return clonePointer(a.reasoningEffort) }

// Temperature is nil for the model's default.
func (a *Agent) Temperature() *float64 { return clonePointer(a.temperature) }

// OutputSchema is the JSON Schema every turn's final answer must match, or nil.
func (a *Agent) OutputSchema() json.RawMessage { return slices.Clone(a.outputSchema) }

// Subagents are the agents the model can start.
func (a *Agent) Subagents() []*Subagent { return slices.Clone(a.subagents) }

// SubagentPolicy is nil for the default policy.
func (a *Agent) SubagentPolicy() *SubagentPolicy { return a.subagentPolicy.clone() }

// ToolErrors is the agent's tool error policy.
func (a *Agent) ToolErrors() ToolErrors { return a.toolErrors }

// Tools are the agent's tools.
func (a *Agent) Tools() []Tool { return slices.Clone(a.tools) }

// Environment is the agent's sandbox: NoSandbox unless set.
func (a *Agent) Environment() Sandbox {
	if a.sandbox == nil {
		sandbox, _ := NewNoSandbox()
		return sandbox
	}
	return a.sandbox
}

// Connectors are the agent's named connectors.
func (a *Agent) Connectors() []*Connector { return slices.Clone(a.connectors) }

// ConnectorDiscovery is the agent's all_connectors() selection, or nil.
func (a *Agent) ConnectorDiscovery() *AllConnectors { return a.connectorDiscovery.clone() }

// MCPs are the agent's MCP servers by key.
func (a *Agent) MCPs() map[string]*RemoteMCP { return maps.Clone(a.mcps) }

// Skills are the skills the agent carries: *LocalSkillBundle and *RegistrySkill.
func (a *Agent) Skills() []AgentSkill { return slices.Clone(a.skills) }

// WorkspaceSkills are the declarations of the skills already in the sandbox.
func (a *Agent) WorkspaceSkills() []*SandboxWorkspaceSkills { return slices.Clone(a.workspaceSkills) }

// SkillDiscovery is the agent's all_registry_skills() selection, or nil.
func (a *Agent) SkillDiscovery() *AllRegistrySkills { return a.skillDiscovery }

// Hooks are the agent's hooks.
func (a *Agent) Hooks() []*Hook { return slices.Clone(a.hooks) }

// Guardrails are the agent's guardrails.
func (a *Agent) Guardrails() []*Hook { return slices.Clone(a.guardrails) }

// Secrets are the agent's secrets by name.
func (a *Agent) Secrets() map[string]MistralSecret { return maps.Clone(a.secrets) }

// Redaction are the agent's redaction policies, and false when the agent sets none.
func (a *Agent) Redaction() ([]RedactionPolicy, bool) {
	return slices.Clone(a.redaction), a.redactionSet
}

// FileUploads reports whether the session takes uploaded files.
func (a *Agent) FileUploads() bool { return a.fileUploads }

// FileUploadsIssue is why the agent cannot take uploaded files, or "".
func (a *Agent) FileUploadsIssue() string {
	if !a.fileUploads {
		return ""
	}
	if _, ok := a.sandbox.(*MistralSandbox); ok {
		return ""
	}
	return fmt.Sprintf("Agent(file_uploads=True) needs environment=MistralSandbox(), but the agent's environment is "+
		"%s: only a MistralSandbox can receive uploaded files", sandboxTypeName(a.Environment()))
}

// MaxIdenticalToolFailures is nil for no limit.
func (a *Agent) MaxIdenticalToolFailures() *int { return clonePointer(a.maxIdenticalToolFailures) }

// CompactionCompletion is nil for the agent's own model.
func (a *Agent) CompactionCompletion() CompletionConfig { return a.compactionCompletion }

// StreamIdleTimeoutSeconds is nil for the default.
func (a *Agent) StreamIdleTimeoutSeconds() *float64 { return clonePointer(a.streamIdleTimeoutSeconds) }

// ProgramTimeoutSeconds is nil for the runtime's budget.
func (a *Agent) ProgramTimeoutSeconds() *float64 { return clonePointer(a.programTimeoutSeconds) }

// String names the agent.
func (a *Agent) String() string {
	return fmt.Sprintf("Agent(name=%s, model=%s)", pyfmt.Repr(a.name), pyfmt.Repr(a.model))
}
