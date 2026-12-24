package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// Tools mirror vibe_agents.sdk.authoring.tool. Python's @agents.tool reads a function's signature and docstring;
// Go takes the input and output types as type parameters and the description as an option.

// ToolModelAccess is how the model reaches a tool: "direct" (a tool call), "programmatic" (from run_typescript), or
// "both".
type ToolModelAccess string

// The model access modes.
const (
	ToolAccessDirect       ToolModelAccess = "direct"
	ToolAccessProgrammatic ToolModelAccess = "programmatic"
	ToolAccessBoth         ToolModelAccess = "both"
)

func (a ToolModelAccess) valid() bool {
	return a == ToolAccessDirect || a == ToolAccessProgrammatic || a == ToolAccessBoth
}

// DefaultToolNamespace is the namespace of every tool your code declares: its ID is "client.<name>".
const DefaultToolNamespace = "client"

var (
	coreNamespaces     = []string{"self", "builtin", "file_system", "skill", "process", "agents", "subagent"}
	sdkNamespaces      = []string{"connectors", "guardrail"}
	sdkNamespacePrefix = "connector_"
)

// IsReservedNamespace reports whether namespace holds the Harness's or the SDK's own tools.
func IsReservedNamespace(namespace string) bool {
	return slices.Contains(coreNamespaces, namespace) || slices.Contains(sdkNamespaces, namespace) ||
		strings.HasPrefix(namespace, sdkNamespacePrefix)
}

func checkedToolName(name string) error {
	if !isProgrammaticIdentifier(name) {
		return sdkErrorf("Tool name %s must be an identifier: letters, digits, _ and $, not starting with a digit, "+
			"as in name='get_weather'", pyfmt.Repr(name))
	}
	return nil
}

func checkedToolNamespace(namespace, tool string) error {
	if !isProgrammaticIdentifier(namespace) {
		return sdkErrorf("Tool %s: namespace %s must be an identifier: letters, digits, _ and $, not starting with a "+
			"digit, as in namespace='billing'", pyfmt.Repr(tool), pyfmt.Repr(namespace))
	}
	if slices.Contains(coreNamespaces, namespace) {
		return sdkErrorf("Tool %s: namespace %s holds the Harness's built-in tools; choose another", pyfmt.Repr(tool),
			pyfmt.Repr(namespace))
	}
	if slices.Contains(sdkNamespaces, namespace) || strings.HasPrefix(namespace, sdkNamespacePrefix) {
		return sdkErrorf("Tool %s: namespace %s holds the SDK's connector and guardrail tools; choose another",
			pyfmt.Repr(tool), pyfmt.Repr(namespace))
	}
	return nil
}

// Tool is a tool the agent can call: a *FuncTool that runs in your process, or a *ClientTool[In, Out] that the
// caller answers through a callback.
type Tool interface {
	// Definition is what the model and approvers read about the tool.
	Definition() ToolDefinition
	// Namespace is the tool's group.
	Namespace() string
	// ToolID is "<namespace>.<name>", what permission rules and ToolCall.Name use.
	ToolID() string
	// ModelAccess is how the model reaches the tool.
	ModelAccess() ToolModelAccess
	// ModelAccessIsDefault reports whether the tool left its access to the default: "programmatic", or "direct"
	// when programmatic tool calling is off.
	ModelAccessIsDefault() bool
	// RequiredInputIDs are the IDs of the session inputs the tool depends on.
	RequiredInputIDs() []string
	tool() *toolBase
}

// ResolvedModelAccess is how the model reaches tool given whether programmatic tool calling is on.
func ResolvedModelAccess(tool Tool, programmatic bool) ToolModelAccess {
	if tool.ModelAccessIsDefault() && !programmatic {
		return ToolAccessDirect
	}
	return tool.ModelAccess()
}

type toolBase struct {
	definition    ToolDefinition
	namespace     string
	modelAccess   ToolModelAccess
	accessDefault bool
	sessionInputs []SessionInputDeclaration
}

func (t *toolBase) Definition() ToolDefinition {
	definition := t.definition
	definition.InputSchema = slices.Clone(definition.InputSchema)
	definition.OutputSchema = slices.Clone(definition.OutputSchema)
	return definition
}
func (t *toolBase) Name() string                 { return t.definition.Name }
func (t *toolBase) Namespace() string            { return t.namespace }
func (t *toolBase) ToolID() string               { return t.namespace + "." + t.definition.Name }
func (t *toolBase) ModelAccess() ToolModelAccess { return t.modelAccess }
func (t *toolBase) ModelAccessIsDefault() bool   { return t.accessDefault }
func (t *toolBase) tool() *toolBase              { return t }
func (t *toolBase) DisplayTitle() string         { return t.definition.DisplayTitle() }
func (t *toolBase) SessionInputs() []SessionInputDeclaration {
	return slices.Clone(t.sessionInputs)
}
func (t *toolBase) RequiredInputIDs() []string {
	var ids []string
	for _, input := range t.sessionInputs {
		if !slices.Contains(ids, input.InputID) {
			ids = append(ids, input.InputID)
		}
	}
	return ids
}

// ToolOption configures a tool.
type ToolOption func(*toolConfig) error

type toolConfig struct {
	namespace     string
	description   *string
	modelAccess   *ToolModelAccess
	annotations   *ToolAnnotations
	title         *string
	inputSchema   json.RawMessage
	outputSchema  json.RawMessage
	sessionInputs []SessionInputDeclaration
}

// ToolNamespace groups the tool: its ID is "<namespace>.<name>". It defaults to "client".
func ToolNamespace(namespace string) ToolOption {
	return func(c *toolConfig) error { c.namespace = namespace; return nil }
}

// ToolDescription is what the model reads about the tool. A tool needs one.
func ToolDescription(description string) ToolOption {
	return func(c *toolConfig) error { c.description = &description; return nil }
}

// ToolAccess is how the model reaches the tool. It defaults to "programmatic".
func ToolAccess(access ToolModelAccess) ToolOption {
	return func(c *toolConfig) error { c.modelAccess = &access; return nil }
}

// ToolHints declares hints that every approval of a call to the tool carries.
func ToolHints(annotations ToolAnnotations) ToolOption {
	return func(c *toolConfig) error { c.annotations = &annotations; return nil }
}

// ToolTitle is a name for people, for example in an approval prompt; the model does not see it.
func ToolTitle(title string) ToolOption {
	return func(c *toolConfig) error { c.title = &title; return nil }
}

// ToolInputSchema replaces the input schema built from the input type. Its top-level type must be "object".
func ToolInputSchema(schema json.RawMessage) ToolOption {
	return func(c *toolConfig) error { c.inputSchema = slices.Clone(schema); return nil }
}

// ToolOutputSchema replaces the output schema built from the output type.
func ToolOutputSchema(schema json.RawMessage) ToolOption {
	return func(c *toolConfig) error { c.outputSchema = slices.Clone(schema); return nil }
}

// ToolDepends declares the session inputs the tool reads (Python Annotated[T, agents.Depends()]). Read them in the
// tool with SessionInputValue.
func ToolDepends(inputs ...SessionInputDeclaration) ToolOption {
	return func(c *toolConfig) error {
		for _, input := range inputs {
			if strings.TrimSpace(input.InputID) == "" {
				return sdkErrorf("Session input class %s must declare a non-empty input_id", input.TypeName)
			}
		}
		c.sessionInputs = append(c.sessionInputs, inputs...)
		return nil
	}
}

func buildToolConfig(opts []ToolOption) (*toolConfig, error) {
	config := &toolConfig{namespace: DefaultToolNamespace}
	for _, opt := range opts {
		if opt == nil {
			continue
		}
		if err := opt(config); err != nil {
			return nil, err
		}
	}
	return config, nil
}

func newToolBase(kind, name string, config *toolConfig, input, output reflect.Type) (*toolBase, error) {
	if err := checkedToolName(name); err != nil {
		return nil, err
	}
	if err := checkedToolNamespace(config.namespace, name); err != nil {
		return nil, err
	}
	accessDefault := config.modelAccess == nil
	access := ToolAccessProgrammatic
	if !accessDefault {
		access = *config.modelAccess
		if !access.valid() {
			return nil, sdkErrorf("%s %s model_access must be 'direct', 'programmatic' or 'both', not %s", kind,
				pyfmt.Repr(name), pyfmt.Repr(string(access)))
		}
	}
	if config.description == nil {
		return nil, sdkErrorf("%s %s needs a description: pass agents.ToolDescription(...)", kind, pyfmt.Repr(name))
	}
	inputSchema := config.inputSchema
	if inputSchema == nil {
		schema, err := toolInputSchema(kind, name, input)
		if err != nil {
			return nil, err
		}
		inputSchema = schema
	} else if err := checkObjectSchema(kind, name, inputSchema); err != nil {
		return nil, err
	}
	outputSchema := config.outputSchema
	if outputSchema == nil {
		schema, err := toolOutputSchema(kind, name, output)
		if err != nil {
			return nil, err
		}
		outputSchema = schema
	}
	annotations := DefaultToolAnnotations()
	if config.annotations != nil {
		annotations = *config.annotations
	}
	return &toolBase{
		definition: ToolDefinition{
			Name:         name,
			Title:        config.title,
			Description:  *config.description,
			InputSchema:  inputSchema,
			OutputSchema: outputSchema,
			Annotations:  annotations,
		},
		namespace:     config.namespace,
		modelAccess:   access,
		accessDefault: accessDefault,
		sessionInputs: config.sessionInputs,
	}, nil
}

var emptyStructType = reflect.TypeFor[struct{}]()

func toolInputSchema(kind, name string, input reflect.Type) (json.RawMessage, error) {
	t := input
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t == emptyStructType {
		return slices.Clone(noArguments), nil
	}
	if t.Kind() != reflect.Struct && t.Kind() != reflect.Map {
		return nil, sdkErrorf("%s %s input type %s must be a struct: the model sends the arguments as a JSON object",
			kind, pyfmt.Repr(name), input)
	}
	schema, err := JSONSchemaFor(t)
	if err != nil {
		return nil, sdkErrorf("%s %s parameters cannot form an input schema: %v", kind, pyfmt.Repr(name), err)
	}
	if properties, ok := schema["properties"].(map[string]any); ok {
		for _, property := range sortedKeys(properties) {
			if strings.HasPrefix(property, "_") {
				return nil, sdkErrorf("%s %s parameter %s starts with an underscore, which a tool argument cannot",
					kind, pyfmt.Repr(name), pyfmt.Repr(property))
			}
		}
	}
	return json.Marshal(schema)
}

func checkObjectSchema(kind, name string, schema json.RawMessage) error {
	var decoded map[string]any
	if err := json.Unmarshal(schema, &decoded); err != nil {
		return sdkErrorf("%s %s input schema must be a JSON object: %v", kind, pyfmt.Repr(name), err)
	}
	if t, ok := decoded["type"]; ok && t != "object" {
		return sdkErrorf("%s %s input schema's top-level type must be \"object\": the model can only send an object",
			kind, pyfmt.Repr(name))
	}
	return nil
}

var (
	toolResultType   = reflect.TypeFor[ToolResult]()
	contentBlockType = reflect.TypeFor[ContentBlock]()
	contentListType  = reflect.TypeFor[ContentBlocks]()
)

// toolOutputSchema is the schema of output, or nil for a rich result or any value.
func toolOutputSchema(kind, name string, output reflect.Type) (json.RawMessage, error) {
	t := output
	for t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t.Kind() == reflect.Interface || t == toolResultType || t == contentListType ||
		t.Implements(contentBlockType) || (t.Kind() == reflect.Slice && t.Elem().Implements(contentBlockType)) {
		return nil, nil
	}
	schema, err := JSONSchemaFor(t)
	if err != nil {
		return nil, sdkErrorf("%s %s return annotation %s cannot form an output schema: %v. Pass "+
			"agents.ToolOutputSchema(...)", kind, pyfmt.Repr(name), output, err)
	}
	if len(schema) == 0 {
		return nil, nil
	}
	return json.Marshal(schema)
}

// FuncTool is a tool that runs a Go function where the agent runs (Python PythonTool).
type FuncTool struct {
	toolBase
	takesContext bool
	call         func(ctx context.Context, tc *ToolCallbackContext, arguments json.RawMessage) (any, error)
}

// NewTool declares a tool that runs fn with the model's arguments decoded as In. Its input schema is In's (a struct,
// or struct{} for a tool without arguments) and its output schema Out's. A *ToolError that fn returns is what the
// model reads; any other error follows the agent's ToolErrors policy.
func NewTool[In, Out any](name string, fn func(ctx context.Context, in In) (Out, error), opts ...ToolOption) (*FuncTool, error) {
	if fn == nil {
		return nil, sdkErrorf("Tool %s needs a function", pyfmt.Repr(name))
	}
	return newFuncTool[In, Out](name, false, func(ctx context.Context, _ *ToolCallbackContext, in In) (Out, error) {
		return fn(ctx, in)
	}, opts)
}

// NewToolWithContext declares a tool whose function also gets the call's *ToolCallbackContext.
func NewToolWithContext[In, Out any](name string, fn func(ctx context.Context, tc *ToolCallbackContext, in In) (Out, error),
	opts ...ToolOption) (*FuncTool, error) {
	if fn == nil {
		return nil, sdkErrorf("Tool %s needs a function", pyfmt.Repr(name))
	}
	return newFuncTool[In, Out](name, true, fn, opts)
}

func newFuncTool[In, Out any](name string, takesContext bool,
	fn func(ctx context.Context, tc *ToolCallbackContext, in In) (Out, error), opts []ToolOption) (*FuncTool, error) {
	config, err := buildToolConfig(opts)
	if err != nil {
		return nil, err
	}
	base, err := newToolBase("Tool", name, config, reflect.TypeFor[In](), reflect.TypeFor[Out]())
	if err != nil {
		return nil, err
	}
	return &FuncTool{
		toolBase:     *base,
		takesContext: takesContext,
		call: func(ctx context.Context, tc *ToolCallbackContext, arguments json.RawMessage) (any, error) {
			in, err := decodeArguments[In](arguments)
			if err != nil {
				return nil, err
			}
			if tc == nil {
				tc = LocalToolCallbackContext()
			}
			return fn(ctx, tc, in)
		},
	}, nil
}

func decodeArguments[In any](arguments json.RawMessage) (In, error) {
	var in In
	if len(arguments) == 0 || string(arguments) == "null" {
		arguments = json.RawMessage("{}")
	}
	if err := json.Unmarshal(arguments, &in); err != nil {
		return in, NewToolError(fmt.Sprintf("%s: %v", "ValidationError", err))
	}
	return in, nil
}

// TakesContext reports whether the function gets the call's context.
func (t *FuncTool) TakesContext() bool { return t.takesContext }

// Call decodes arguments and runs the tool's function; tc may be nil outside a session.
func (t *FuncTool) Call(ctx context.Context, tc *ToolCallbackContext, arguments json.RawMessage) (any, error) {
	return t.call(ctx, tc, arguments)
}

// String names the tool, as the Python repr.
func (t *FuncTool) String() string {
	return fmt.Sprintf("FuncTool(name=%s)", pyfmt.Repr(t.definition.Name))
}

// ClientTool is a tool the caller answers through a callback: the model calls it, the turn blocks on an
// OpenClientToolCall, and an answer (ClientToolAnswers, or Turn.Answer) gives its result.
type ClientTool[In, Out any] struct {
	toolBase
}

// NewClientTool declares a client tool whose arguments are In and result Out. Use any as Out for a result without
// an output schema.
func NewClientTool[In, Out any](name string, opts ...ToolOption) (*ClientTool[In, Out], error) {
	config, err := buildToolConfig(opts)
	if err != nil {
		return nil, err
	}
	for _, input := range config.sessionInputs {
		return nil, sdkErrorf("Client tool %s declares Session inputs (%s): it is answered through a callback, not "+
			"within the session, so read them in the answer", name, input.TypeName)
	}
	base, err := newToolBase("Client tool", name, config, reflect.TypeFor[In](), reflect.TypeFor[Out]())
	if err != nil {
		return nil, err
	}
	if base.definition.OutputSchema == nil {
		warnExperimentalOnce("client_tool_output:"+base.ToolID(), fmt.Sprintf("Client tool %s has no output_schema=, "+
			"so the model gets no output schema and its answer's return is neither typed nor checked: pass "+
			"output_schema=", pyfmt.Repr(name)))
	}
	return &ClientTool[In, Out]{toolBase: *base}, nil
}

// Called reports whether callback is a call of this tool.
func (t *ClientTool[In, Out]) Called(callback OpenCallback) bool {
	call, ok := callback.(OpenClientToolCall)
	return ok && call.Call.Name == t.ToolID()
}

// Arguments decodes the arguments of a call of this tool.
func (t *ClientTool[In, Out]) Arguments(call ClientToolCall) (In, error) {
	encoded, err := json.Marshal(call.Arguments)
	if err != nil {
		var zero In
		return zero, err
	}
	return decodeArguments[In](encoded)
}

// Answer returns the answer that runs fn for each call of this tool.
func (t *ClientTool[In, Out]) Answer(fn func(ctx context.Context, tc *ToolCallbackContext, in In) (Out, error)) ClientToolAnswer {
	return t.AnswerAny(func(ctx context.Context, tc *ToolCallbackContext, in In) (any, error) { return fn(ctx, tc, in) })
}

// AnswerAny returns an answer whose function may also return a ToolResult or KeepCallbackOpen.
func (t *ClientTool[In, Out]) AnswerAny(fn func(ctx context.Context, tc *ToolCallbackContext, in In) (any, error)) ClientToolAnswer {
	return ClientToolAnswer{
		tool: t,
		call: func(ctx context.Context, tc *ToolCallbackContext, arguments json.RawMessage) (any, error) {
			in, err := decodeArguments[In](arguments)
			if err != nil {
				return nil, err
			}
			if tc == nil {
				tc = LocalToolCallbackContext()
			}
			return fn(ctx, tc, in)
		},
	}
}

// String names the tool, as the Python repr.
func (t *ClientTool[In, Out]) String() string {
	return fmt.Sprintf("ClientTool(name=%s)", pyfmt.Repr(t.definition.Name))
}

// ClientToolAnswer is the function that answers the calls of one client tool.
type ClientToolAnswer struct {
	tool Tool
	call func(ctx context.Context, tc *ToolCallbackContext, arguments json.RawMessage) (any, error)
}

// Tool is the answered tool.
func (a ClientToolAnswer) Tool() Tool { return a.tool }

// Call decodes arguments and runs the answer; tc may be nil outside a session.
func (a ClientToolAnswer) Call(ctx context.Context, tc *ToolCallbackContext, arguments json.RawMessage) (any, error) {
	if a.call == nil {
		return nil, NewSdkError("ClientToolAnswer has no function: build it with <tool>.Answer(function)")
	}
	return a.call(ctx, tc, arguments)
}

// notATool is the error of an entry of tools= that is not a tool.
func notATool(entry string) error {
	return sdkErrorf("tools= takes agents.NewTool tools or agents.NewClientTool stubs, not %s. Built-in tools are "+
		"not listed in tools=: the file tools and bash come from the environment's access level, as in "+
		"environment=agents.MistralSandbox(access='full'), and the other built-ins are switched with "+
		"builtins=agents.Builtins(...).", entry)
}

func checkTools(tools []Tool) error {
	for _, tool := range tools {
		if tool == nil || reflect.ValueOf(tool).IsNil() {
			return notATool("a nil value")
		}
	}
	return nil
}
