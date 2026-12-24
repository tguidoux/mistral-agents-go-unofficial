package agents

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// The start of a session with inputs mirrors vibe_agents.sdk.assembly.session_inputs and the checks of
// vibe.harness.runtime.configuration: the caller's values are serialized, checked against the classes the agent's
// tools and hooks declare, and every declared input must be given before anything starts.

// WithSessionInputs gives a new session its inputs, keyed by each value's InputID (StartSession only). They are
// fixed for the session's lifetime and reach only the tools and hooks that declare them with Depends. A second
// call adds to the first; a key it repeats replaces the earlier value.
func WithSessionInputs(inputs map[string]SessionInput) RunOption {
	return func(c *runConfig) {
		if c.sessionInputs == nil {
			c.sessionInputs = map[string]SessionInput{}
		}
		for key, value := range inputs {
			c.sessionInputs[key] = value
		}
		c.sessionInputKeys = appendNewKeys(c.sessionInputKeys, inputs)
	}
}

// WithSessionAgent changes this agent for the new session only (StartSession only): AdditionalInstructions are
// added after its instructions, and Model and ReasoningEffort override its completion defaults. A local session
// takes only these three; a session of a deployed agent takes the other settings the deployment allows.
func WithSessionAgent(customization SessionAgentCustomization) RunOption {
	return func(c *runConfig) { c.sessionAgent = &customization }
}

// appendNewKeys keeps the order the caller gave the keys in, so the first bad input is the one Python reports.
// A map has no order: keys of one call are sorted, which is the order a literal usually has.
func appendNewKeys(keys []string, inputs map[string]SessionInput) []string {
	added := make([]string, 0, len(inputs))
	for key := range inputs {
		if !slices.Contains(keys, key) {
			added = append(added, key)
		}
	}
	slices.Sort(added)
	return append(keys, added...)
}

// serializeSessionInputs checks the caller's inputs and returns their JSON by ID (Python serialize_session_inputs).
// With declared, a value must be of the type the agent declares for its ID: another type that only shares the ID
// would be rebuilt into the wrong shape on delivery.
func serializeSessionInputs(keys []string, inputs map[string]SessionInput,
	declared map[string]reflect.Type) (map[string]json.RawMessage, error) {
	if len(inputs) == 0 {
		return nil, nil
	}
	serialized := make(map[string]json.RawMessage, len(inputs))
	for _, key := range keys {
		value := inputs[key]
		if isNilInput(value) {
			return nil, NewSdkError(fmt.Sprintf("Session input %s must be an agents.SessionInput instance",
				pyfmt.Repr(key)))
		}
		inputID, err := requireInputID(reflect.TypeOf(value), value.InputID())
		if err != nil {
			return nil, err
		}
		if key != inputID {
			return nil, NewSdkError(fmt.Sprintf("Session input key %s must equal its value's input_id %s",
				pyfmt.Repr(key), pyfmt.Repr(inputID)))
		}
		if want, ok := declared[inputID]; ok && !sameInputType(reflect.TypeOf(value), want) {
			return nil, NewSdkError(fmt.Sprintf("Session input %s is a %s, but this Agent declares %s for it",
				pyfmt.Repr(inputID), qualifiedTypeName(reflect.TypeOf(value)), qualifiedTypeName(want)))
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, NewSdkError(fmt.Sprintf("Session input %s is not JSON: %v", pyfmt.Repr(inputID), err))
		}
		serialized[inputID] = encoded
	}
	return serialized, nil
}

func isNilInput(value SessionInput) bool {
	if value == nil {
		return true
	}
	v := reflect.ValueOf(value)
	return v.Kind() == reflect.Pointer && v.IsNil()
}

// requireInputID refuses a type whose InputID is blank (Python require_input_id).
func requireInputID(t reflect.Type, inputID string) (string, error) {
	if strings.TrimSpace(inputID) == "" {
		return "", sdkErrorf("Session input class %s must declare a non-empty input_id", baseType(t).Name())
	}
	return inputID, nil
}

// sameInputType is Python's isinstance for a session input: a pointer to the declared type is that type too.
func sameInputType(got, want reflect.Type) bool { return baseType(got) == baseType(want) }

func baseType(t reflect.Type) reflect.Type {
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	return t
}

// qualifiedTypeName names a type as Python names a class, by its module and name: the package path in Go.
func qualifiedTypeName(t reflect.Type) string {
	t = baseType(t)
	if t.PkgPath() == "" {
		return t.String()
	}
	return t.PkgPath() + "." + t.Name()
}

// sessionInputConsumer is a tool or a hook point with the session inputs it declares.
type sessionInputConsumer struct {
	label        string
	declarations []SessionInputDeclaration
}

// sessionInputConsumers lists the agent's consumers in Python's order (assemble_agent): the root's tools, its
// subagents' tools, the root's guardrails and hooks, then its subagents' hooks.
func (a *Agent) sessionInputConsumers() []sessionInputConsumer {
	var consumers []sessionInputConsumer
	addTools := func(tools []Tool, hooks []*Hook) {
		for _, tool := range tools {
			consumers = append(consumers, toolConsumer(tool))
		}
		for _, hook := range hooks {
			for _, tool := range hook.Tools {
				consumers = append(consumers, toolConsumer(tool))
			}
		}
	}
	rootHooks := append(slices.Clone(a.guardrails), a.hooks...)
	addTools(a.tools, rootHooks)
	var subagentHooks [][]*Hook
	var visit func(subs []*Subagent)
	visit = func(subs []*Subagent) {
		for _, sub := range subs {
			if sub.toolsSet {
				addTools(sub.tools, nil)
			}
			if sub.hooksSet {
				addTools(nil, sub.hooks)
				subagentHooks = append(subagentHooks, sub.hooks)
			}
			visit(sub.subagents)
		}
	}
	visit(a.subagents)
	for _, hooks := range append([][]*Hook{rootHooks}, subagentHooks...) {
		for _, hook := range hooks {
			for _, point := range hook.Points() {
				consumers = append(consumers, sessionInputConsumer{
					label: fmt.Sprintf("hook %s.%s", hook.label(), point), declarations: hook.Depends})
			}
		}
	}
	return consumers
}

func toolConsumer(tool Tool) sessionInputConsumer {
	return sessionInputConsumer{label: "tool " + pyfmt.Repr(tool.Definition().Name), declarations: tool.tool().sessionInputs}
}

// sessionInputTypes maps each input ID the agent's consumers declare to its type, refusing two types that claim
// one ID: one value per session is rebuilt into the declaring type, so two types would read it in two shapes
// (Python collect_input_classes).
func (a *Agent) sessionInputTypes() (map[string]reflect.Type, error) {
	types := map[string]reflect.Type{}
	declaredBy := map[string]string{}
	for _, consumer := range a.sessionInputConsumers() {
		for _, declaration := range consumer.declarations {
			inputID, err := requireInputID(declaration.Type, declaration.InputID)
			if err != nil {
				return nil, err
			}
			known, ok := types[inputID]
			if !ok {
				types[inputID], declaredBy[inputID] = declaration.Type, consumer.label
				continue
			}
			if !sameInputType(known, declaration.Type) {
				return nil, NewSdkError(fmt.Sprintf("Session input %s is declared by two classes: %s (%s) "+
					"and %s (%s)", pyfmt.Repr(inputID), qualifiedTypeName(known), declaredBy[inputID],
					qualifiedTypeName(declaration.Type), consumer.label))
			}
		}
	}
	return types, nil
}

// withOmittedOptionalInputs adds an empty value for each declared input the caller left out whose fields all have
// defaults: its consumers then read the type's zero value (Python with_omitted_optional_inputs).
func withOmittedOptionalInputs(types map[string]reflect.Type, supplied map[string]json.RawMessage) map[string]json.RawMessage {
	completed := map[string]json.RawMessage{}
	for inputID, t := range types {
		if _, given := supplied[inputID]; !given && !hasRequiredFields(t) {
			completed[inputID] = json.RawMessage(`{}`)
		}
	}
	for inputID, value := range supplied {
		completed[inputID] = value
	}
	if len(completed) == 0 {
		return nil
	}
	return completed
}

// hasRequiredFields reports whether t's JSON Schema requires a property, by the rules of the tool schemas.
func hasRequiredFields(t reflect.Type) bool {
	schema, err := JSONSchemaFor(baseType(t))
	if err != nil {
		return true
	}
	required, _ := schema["required"].([]string)
	return len(required) > 0
}

// localSessionInputs checks a local session's inputs against the agent before anything starts, and returns what
// the runtime delivers (Python _validated_session_inputs).
func (a *Agent) localSessionInputs(keys []string, inputs map[string]SessionInput) (map[string]json.RawMessage, error) {
	types, err := a.sessionInputTypes()
	if err != nil {
		return nil, err
	}
	serialized, err := serializeSessionInputs(keys, inputs, types)
	if err != nil {
		return nil, err
	}
	serialized = withOmittedOptionalInputs(types, serialized)
	if err := a.checkSessionInputDeclarations(serialized); err != nil {
		return nil, err
	}
	if err := checkSessionInputIsolation(a.rootTools()); err != nil {
		return nil, err
	}
	return serialized, nil
}

// rootTools are the root's tools and its hooks' tools, once each, as the root's configuration lists them.
func (a *Agent) rootTools() []Tool {
	all := slices.Clone(a.tools)
	for _, hook := range append(slices.Clone(a.guardrails), a.hooks...) {
		all = append(all, hook.Tools...)
	}
	seen := map[string]bool{}
	return slices.DeleteFunc(all, func(tool Tool) bool {
		duplicate := seen[tool.ToolID()]
		seen[tool.ToolID()] = true
		return duplicate
	})
}

// checkSessionInputDeclarations refuses a start that leaves out an input the root's tools, guardrails or hooks
// declare, naming each missing input once (Python validate_session_input_declarations).
func (a *Agent) checkSessionInputDeclarations(inputs map[string]json.RawMessage) error {
	var unresolved []string
	seen := map[string]bool{}
	require := func(consumer string, inputIDs []string) {
		for _, inputID := range inputIDs {
			if _, ok := inputs[inputID]; !ok && !seen[inputID] {
				seen[inputID] = true
				unresolved = append(unresolved, fmt.Sprintf("%s requires %s", consumer, pyfmt.Repr(inputID)))
			}
		}
	}
	for _, tool := range a.rootTools() {
		require("tool "+pyfmt.Repr(tool.Definition().Name), tool.RequiredInputIDs())
	}
	for _, hook := range a.rootHookPoints() {
		require("hook "+pyfmt.Repr(hook.name), hook.inputIDs)
	}
	if len(unresolved) > 0 {
		return NewSdkError("Missing required session inputs: " + strings.Join(unresolved, "; "))
	}
	return nil
}

type hookPointInputs struct {
	name     string
	inputIDs []string
}

// rootHookPoints names each point of the root's guardrails, then hooks, as Python names the hooks it compiles:
// "agents-sdk[:guardrail]:<index>:<name>:<point>".
func (a *Agent) rootHookPoints() []hookPointInputs {
	var points []hookPointInputs
	for _, group := range []struct {
		prefix string
		hooks  []*Hook
	}{{"agents-sdk:guardrail", a.guardrails}, {"agents-sdk", a.hooks}} {
		for index, hook := range group.hooks {
			for _, point := range hook.Points() {
				points = append(points, hookPointInputs{
					name:     fmt.Sprintf("%s:%d:%s:%s", group.prefix, index, hook.label(), point),
					inputIDs: hook.RequiredInputIDs()})
			}
		}
	}
	return points
}

// checkSessionInputIsolation refuses a tool whose model-visible arguments are named like an input it reads: the
// model could otherwise pass the input itself (Python validate_session_input_schema_isolation).
func checkSessionInputIsolation(tools []Tool) error {
	for _, tool := range tools {
		var schema struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		_ = json.Unmarshal(tool.Definition().InputSchema, &schema)
		var collisions []string
		for _, inputID := range tool.RequiredInputIDs() {
			if _, ok := schema.Properties[inputID]; ok {
				collisions = append(collisions, inputID)
			}
		}
		if len(collisions) > 0 {
			slices.Sort(collisions)
			return NewSdkError(fmt.Sprintf("tool %s declares context dependencies that collide with its "+
				"model-visible input schema: %s", pyfmt.Repr(tool.Definition().Name), strings.Join(collisions, ", ")))
		}
	}
	return nil
}

// deliveredInputs is the part of the session's inputs a consumer declares: a tool or hook reads only those (Python
// _injected_session_inputs).
func deliveredInputs(all map[string]json.RawMessage, inputIDs []string) map[string]json.RawMessage {
	if len(inputIDs) == 0 {
		return nil
	}
	delivered := make(map[string]json.RawMessage, len(inputIDs))
	for _, inputID := range inputIDs {
		if value, ok := all[inputID]; ok {
			delivered[inputID] = value
		}
	}
	return delivered
}

// startInputs are what a local start delivers: the caller's inputs checked against the agent's declarations, plus
// the optional ones it left out.
func (a *Agent) startInputs(request StartRequest) (map[string]json.RawMessage, error) {
	if request.inputValues != nil {
		return a.localSessionInputs(request.inputValues.keys, request.inputValues.values)
	}
	// Raw inputs come from a caller that already holds their JSON, such as the app server: they are checked
	// against the declarations, but not against the types.
	types, err := a.sessionInputTypes()
	if err != nil {
		return nil, err
	}
	inputs := withOmittedOptionalInputs(types, request.SessionInputs)
	if err := a.checkSessionInputDeclarations(inputs); err != nil {
		return nil, err
	}
	if err := checkSessionInputIsolation(a.rootTools()); err != nil {
		return nil, err
	}
	return inputs, nil
}

// customizeRoot applies a session's customization to the root's configuration only: its subagents keep the
// completion they were built with (Python with_session_agent_customization).
func (a *Agent) customizeRoot(cfg *harness.AgentConfig, customization SessionAgentCustomization) error {
	cfg.Instructions = customization.ApplyInstructions(cfg.Instructions)
	if customization.Model == nil && customization.ReasoningEffort == nil {
		return nil
	}
	if a.completion != nil && !slices.Contains([]string{"mistral", "openai", "anthropic"}, a.completion.CompletionType()) {
		return NewUnsupportedAgentFeatureError("completion_provider",
			"model and reasoning_effort overrides require a built-in completion provider")
	}
	if customization.ReasoningEffort != nil {
		effort := string(*customization.ReasoningEffort)
		cfg.ReasoningEffort = &effort
	}
	if customization.Model == nil {
		return nil
	}
	cfg.Model = *customization.Model
	if a.override != nil {
		// A scripted model answers whatever the model's name.
		return nil
	}
	completion := a.completion
	if config, ok := completion.(ProviderCompletionConfig); ok {
		config.Model = cfg.Model
		completion = config
	}
	provider, err := providerFor(string(a.provider), completion, cfg.Model)
	if err != nil {
		return err
	}
	cfg.Provider = provider
	return nil
}

// DeclaredSessionInputIDs are the IDs of the session inputs the agent's tools, hooks and subagents declare, sorted.
// It refuses two types that claim one ID, as a start does.
func (a *Agent) DeclaredSessionInputIDs() ([]string, error) {
	types, err := a.sessionInputTypes()
	if err != nil {
		return nil, err
	}
	return slices.Sorted(maps.Keys(types)), nil
}
