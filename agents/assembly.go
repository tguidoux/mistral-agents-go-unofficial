package agents

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/agentsinternal"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/mistral"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// Assembly mirrors vibe_agents.sdk.assembly: it turns an authored Agent into what the harness runs. With
// programmatic tool calling on (the default), a tool whose ToolModelAccess is "programmatic" is reached inside
// run_typescript, as tools.<namespace>.<name>, and a "direct" or "both" one is offered to the model as a tool call;
// off, every tool is a direct call.

// assemble builds the harness configuration of a.
func (a *Agent) assemble() (*harness.AgentConfig, error) {
	if err := a.checkRunnable(); err != nil {
		return nil, err
	}
	provider, err := a.completionProvider()
	if err != nil {
		return nil, err
	}
	cfg, err := a.assembleConfig(provider, nil)
	if err != nil {
		return nil, err
	}
	if a.compactionCompletion != nil && a.override == nil {
		compaction, err := providerFor(string(a.provider), a.compactionCompletion, a.compactionCompletion.CompletionModel())
		if err != nil {
			return nil, err
		}
		cfg.CompactionProvider = compaction
		cfg.CompactionModel = a.compactionCompletion.CompletionModel()
	}
	return cfg, nil
}

// checkRunnable refuses what a local run cannot do.
func (a *Agent) checkRunnable() error {
	if a.temperature != nil && a.override == nil && a.completion == nil && a.provider == ProviderAnthropic {
		return NewUnsupportedAgentFeatureError("temperature", "the 'anthropic' provider takes no temperature")
	}
	if a.temperature != nil && a.override == nil && a.completion != nil && a.completion.CompletionType() == "anthropic" {
		return NewUnsupportedAgentFeatureError("temperature", "AnthropicCompletionConfig takes no temperature")
	}
	return nil
}

func (a *Agent) completionProvider() (harness.CompletionProvider, error) {
	if a.override != nil {
		return agentsinternal.ScriptedProvider(a.override), nil
	}
	return providerFor(string(a.provider), a.completion, a.model)
}

// providerFor builds the provider of a built-in provider name, or of a completion config.
func providerFor(provider string, completion CompletionConfig, model string) (harness.CompletionProvider, error) {
	fields := map[string]json.RawMessage{}
	if completion != nil {
		provider = completion.CompletionType()
		if config, ok := completion.(ProviderCompletionConfig); ok {
			fields = config.Fields
		}
		model = completion.CompletionModel()
	}
	field := func(names ...string) string {
		for _, name := range names {
			var value string
			if raw, ok := fields[name]; ok && json.Unmarshal(raw, &value) == nil && value != "" {
				return value
			}
		}
		return ""
	}
	var maxTokens *int
	if raw, ok := fields["max_tokens"]; ok {
		var n int
		if json.Unmarshal(raw, &n) == nil {
			maxTokens = &n
		}
	}
	switch provider {
	case "", string(ProviderMistral):
		var opts []mistral.Option
		if key := field("api_key"); key != "" {
			opts = append(opts, mistral.WithAPIKey(key))
		}
		if url := field("server_url", "base_url"); url != "" {
			opts = append(opts, mistral.WithServerURL(url))
		}
		client, err := mistral.New(opts...)
		if err != nil {
			return nil, NewSdkError(err.Error())
		}
		return &harness.MistralProvider{Client: client, Model: model, MaxTokens: maxTokens}, nil
	case string(ProviderOpenAI):
		key := field("api_key")
		if key == "" {
			key = os.Getenv("OPENAI_API_KEY")
		}
		base := field("base_url", "server_url")
		if base == "" {
			base = os.Getenv("OPENAI_BASE_URL")
		}
		return &harness.OpenAIProvider{APIKey: key, BaseURL: base, Model: model, MaxTokens: maxTokens}, nil
	case string(ProviderAnthropic):
		key := field("api_key")
		if key == "" {
			key = os.Getenv("ANTHROPIC_API_KEY")
		}
		tokens := 0
		if maxTokens != nil {
			tokens = *maxTokens
		}
		return &harness.AnthropicProvider{APIKey: key, BaseURL: field("base_url", "server_url"), Model: model,
			MaxTokens: tokens}, nil
	}
	return nil, NewUnsupportedAgentFeatureError("completion", fmt.Sprintf("the local runtime has no completion "+
		"provider of type %s", pyfmt.Repr(provider)))
}

// assembleConfig builds the configuration of the agent, or of one of its subagents when sub is set.
func (a *Agent) assembleConfig(provider harness.CompletionProvider, parent *harness.AgentConfig) (*harness.AgentConfig, error) {
	cfg := &harness.AgentConfig{Name: a.name, Model: a.model, Provider: provider,
		CompletionMetadata: telemetryEnabled()}
	if a.instructions != nil {
		cfg.Instructions = *a.instructions
	}
	cfg.KeyedInstructions, cfg.KeyedOrder = a.KeyedInstructions()
	// A root session starts with the instructions its inbounds need too, such as how to mark what it writes on
	// GitHub, under keys of their own: a key of the agent's own wins (Python Agent._start_instructions).
	if a.declaredChannels != nil {
		{
			for key, content := range a.declaredChannels.InstructionsFor(a.name) {
				if _, own := cfg.KeyedInstructions[key]; !own {
					cfg.KeyedInstructions[key] = content
					cfg.KeyedOrder = append(cfg.KeyedOrder, key)
				}
			}
		}
	}
	if a.maxIterations != nil {
		cfg.MaxIterations = *a.maxIterations
	}
	if a.maxIdenticalToolFailures != nil {
		cfg.MaxIdenticalToolFailures = *a.maxIdenticalToolFailures
	}
	if a.autoCompactThreshold != nil {
		cfg.AutoCompactThreshold = *a.autoCompactThreshold
	}
	if a.reasoningEffort != nil {
		effort := string(*a.reasoningEffort)
		cfg.ReasoningEffort = &effort
	}
	cfg.Temperature = a.temperature
	if a.firstOutputTimeoutSeconds != nil {
		cfg.FirstOutputTimeout = seconds(*a.firstOutputTimeoutSeconds)
	}
	if a.streamIdleTimeoutSeconds != nil {
		cfg.StreamIdleTimeout = seconds(*a.streamIdleTimeoutSeconds)
	}
	if len(a.outputSchema) > 0 {
		cfg.OutputType = &harness.OutputType{Name: outputTypeName(a.outputSchema), Schema: a.outputSchema}
	}
	cfg.PermissionMode = string(a.permissionMode)
	if a.permissionPolicy != nil {
		cfg.Policy = harnessPolicy(*a.permissionPolicy)
	}
	tools, err := assembleTools(a.tools, append(slices.Clone(a.guardrails), a.hooks...), a.toolErrors)
	if err != nil {
		return nil, err
	}
	sandboxTools, host, err := assembleSandboxTools(a.sandbox, a.bashTimeout)
	if err != nil {
		return nil, err
	}
	cfg.Sandbox = host
	cfg.Tools = append(tools, sandboxTools...)
	cfg.Hooks = assembleHooks(append(slices.Clone(a.guardrails), a.hooks...))
	policy := DefaultSubagentPolicy()
	if a.subagentPolicy != nil {
		policy = *a.subagentPolicy
	}
	cfg.SubagentPolicy = harness.SubagentPolicy{ConcurrentChildTurnLimit: policy.ConcurrentChildTurnLimit,
		MaxDepth: policy.MaxDepth, IdleMessageStarts: string(policy.IdleMessageStarts)}
	resolved := a.builtins.resolve()
	cfg.SubagentsEnabled = resolved.subagents && len(a.subagents) > 0
	cfg.GenericSubagents = cfg.SubagentsEnabled
	resolved = a.builtins.resolve()
	cfg.Programmatic = resolved.programmatic
	// tools.self.sleep is on with programmatic tool calling unless its config turns it off (Python
	// ProgrammaticToolCallingConfig.sleep defaults to True).
	cfg.ProgramSleep = resolved.programmatic
	if resolved.programmatic && a.builtins != nil && a.builtins.ProgrammaticToolCalling != nil &&
		a.builtins.ProgrammaticToolCalling.Config != nil {
		cfg.ProgramSleep = a.builtins.ProgrammaticToolCalling.Config.Sleep
	}
	if a.programTimeoutSeconds != nil {
		cfg.ProgramTimeout = seconds(*a.programTimeoutSeconds)
	}
	// The children are built from the finished parent and share its list of subagents (Python: a child can start
	// the tree's named configurations too).
	for _, sub := range a.subagents {
		cfg.Subagents = append(cfg.Subagents, &harness.SubagentSpec{Name: sub.name, Description: sub.description})
	}
	for i, sub := range a.subagents {
		child, err := a.assembleSubagent(sub, cfg, provider)
		if err != nil {
			return nil, err
		}
		cfg.Subagents[i].Config = child
	}
	if err := a.assembleSources(cfg); err != nil {
		return nil, err
	}
	cfg.Fingerprint = fingerprint(cfg, a.sandbox)
	return cfg, nil
}

// assembleSubagent builds the configuration of sub: what it does not set, it inherits from the parent.
func (a *Agent) assembleSubagent(sub *Subagent, parent *harness.AgentConfig, provider harness.CompletionProvider) (*harness.AgentConfig, error) {
	child := *parent
	child.Name = sub.name
	child.Instructions = sub.instructions
	child.KeyedInstructions, child.KeyedOrder = nil, nil
	child.OutputType = nil
	// A child inherits the tree's subagents (Python): its own spawns are bounded by the tree's maximum depth.
	if sub.model != nil {
		child.Model = *sub.model
		if a.override == nil {
			name := string(a.provider)
			if a.completion != nil {
				name = a.completion.CompletionType()
			}
			if sub.provider != nil {
				name = string(*sub.provider)
			}
			built, err := providerFor(name, sub.completion, *sub.model)
			if err != nil {
				return nil, err
			}
			child.Provider = built
		}
	}
	if sub.maxIterations != nil {
		child.MaxIterations = *sub.maxIterations
	}
	if sub.temperature != nil {
		child.Temperature = sub.temperature
	}
	if sub.reasoningEffort != nil {
		effort := string(*sub.reasoningEffort)
		child.ReasoningEffort = &effort
	}
	if sub.firstOutputTimeoutSeconds != nil {
		child.FirstOutputTimeout = seconds(*sub.firstOutputTimeoutSeconds)
	}
	if sub.autoCompactThreshold != nil {
		child.AutoCompactThreshold = *sub.autoCompactThreshold
	}
	hooks := append(slices.Clone(a.guardrails), a.hooks...)
	if sub.hooksSet {
		hooks = append(slices.Clone(a.guardrails), sub.hooks...)
	}
	tools := a.tools
	if sub.toolsSet {
		tools = sub.tools
	}
	assembled, err := assembleTools(tools, hooks, a.toolErrors)
	if err != nil {
		return nil, err
	}
	// A subagent runs in its root session's sandbox (child.Sandbox, copied with the parent's configuration), with
	// the tools its access level gives.
	sandboxTools := builtinToolsOf(parent.Tools)
	if sub.sandboxAccess != "" {
		sandboxTools = filterSandboxTools(sandboxTools, sub.sandboxAccess)
	}
	child.Tools = append(assembled, sandboxTools...)
	child.Hooks = assembleHooks(hooks)
	if sub.subagentsSet && len(sub.subagents) > 0 && a.builtins.resolve().subagents {
		child.SubagentsEnabled, child.GenericSubagents = true, true
		child.Subagents = nil
		for _, grandchild := range sub.subagents {
			spec, err := a.assembleSubagent(grandchild, &child, provider)
			if err != nil {
				return nil, err
			}
			child.Subagents = append(child.Subagents, &harness.SubagentSpec{Name: grandchild.name,
				Description: grandchild.description, Config: spec})
		}
	}
	return &child, nil
}

func seconds(value float64) time.Duration { return time.Duration(value * float64(time.Second)) }

func harnessPolicy(policy PermissionPolicy) *harness.Policy {
	out := &harness.Policy{Default: string(policy.Default)}
	for _, rule := range policy.Rules {
		out.Rules = append(out.Rules, harness.PolicyRule{Tools: rule.Tools, Decision: string(rule.Decision),
			Allowlist: rule.Allowlist, Denylist: rule.Denylist, Sensitive: rule.Sensitive})
	}
	return out
}

// fingerprint names what a saved session must find again: the tools, hooks, subagents and sandbox.
func fingerprint(cfg *harness.AgentConfig, sandbox Sandbox) string {
	var b strings.Builder
	for _, tool := range cfg.Tools {
		fmt.Fprintf(&b, "tool:%s:%s:%t\n", tool.ID, harness.CanonicalJSON(tool.InputSchema), tool.Client)
	}
	for _, hook := range cfg.Hooks {
		points := make([]string, 0, len(hook.Points))
		for point := range hook.Points {
			points = append(points, point)
		}
		slices.Sort(points)
		fmt.Fprintf(&b, "hook:%s:%s\n", hook.Name, strings.Join(points, ","))
	}
	for _, sub := range cfg.Subagents {
		fmt.Fprintf(&b, "subagent:%s:%s\n", sub.Name, sub.Config.Fingerprint)
	}
	fmt.Fprintf(&b, "sandbox:%s\n", sandboxTypeName(sandbox))
	sum := sha256.Sum256([]byte(b.String()))
	return hex.EncodeToString(sum[:])
}

// modelNames gives each tool the name the model calls: its name, or "<namespace>_<name>" when two tools share it.
func modelNames(tools []Tool) map[string]string {
	count := map[string]int{}
	for _, tool := range tools {
		count[tool.Definition().Name]++
	}
	names := map[string]string{}
	for _, tool := range tools {
		name := tool.Definition().Name
		if count[name] > 1 {
			name = tool.Namespace() + "_" + name
		}
		names[tool.ToolID()] = name
	}
	return names
}

// assembleTools builds the agent's tools and its hooks' tools.
func assembleTools(tools []Tool, hooks []*Hook, toolErrors ToolErrors) ([]*harness.ToolSpec, error) {
	all := slices.Clone(tools)
	for _, hook := range hooks {
		all = append(all, hook.Tools...)
	}
	names := modelNames(all)
	seen := map[string]bool{}
	var specs []*harness.ToolSpec
	for _, tool := range all {
		if seen[tool.ToolID()] {
			continue
		}
		seen[tool.ToolID()] = true
		definition := tool.Definition()
		annotations, _ := json.Marshal(definition.Annotations)
		spec := &harness.ToolSpec{ID: tool.ToolID(), ModelName: names[tool.ToolID()], Description: definition.Description,
			Title: definition.DisplayTitle(), Kind: string(ApprovalToolClient), InputSchema: definition.InputSchema,
			OutputSchema: definition.OutputSchema, Annotations: annotations,
			ProgrammaticOnly: tool.ModelAccess() == ToolAccessProgrammatic,
			AlsoProgrammatic: tool.ModelAccess() == ToolAccessBoth}
		switch t := tool.(type) {
		case *FuncTool:
			spec.Run = funcToolRunner(t, toolErrors)
		default:
			spec.Client = true
		}
		specs = append(specs, spec)
	}
	return specs, nil
}

// funcToolRunner runs a FuncTool's function and turns its return into the call's result, by toolErrors.
func funcToolRunner(tool *FuncTool, toolErrors ToolErrors) func(context.Context, harness.ToolInvocation) harness.ToolOutcome {
	return func(ctx context.Context, call harness.ToolInvocation) (outcome harness.ToolOutcome) {
		tc := NewToolCallbackContext(CallbackSession{ID: call.SessionID, TurnID: call.TurnID}, nil, call.ToolCallID, nil)
		defer func() {
			if recovered := recover(); recovered != nil {
				outcome = toolFailure(tool.Name(), fmt.Errorf("panic: %v", recovered), toolErrors)
			}
		}()
		ctx = ContextWithSessionInputs(ctx, deliveredInputs(call.SessionInputs, tool.RequiredInputIDs()))
		value, err := tool.Call(ctx, tc, call.Arguments)
		if err != nil {
			return toolFailure(tool.Name(), err, toolErrors)
		}
		result, err := toToolOutcome(value)
		if err != nil {
			return toolFailure(tool.Name(), err, toolErrors)
		}
		return result
	}
}

// toolFailure is the result of a tool whose function failed: tool_errors "raise" fails the turn.
func toolFailure(name string, err error, toolErrors ToolErrors) harness.ToolOutcome {
	var toolError *ToolError
	if toolErrors == ToolErrorsRaise && !errors.As(err, &toolError) {
		message := fmt.Sprintf("Tool %s raised %s", pyfmt.Repr(name), errorTypeName(err))
		return harness.ToolOutcome{Content: harness.TextContent(message), IsError: true, FailTurn: true,
			Error: &harness.ProtocolError{Code: harness.CodeToolRaised, Message: message}}
	}
	result, convErr := FailedToolResult(err, toolErrors)
	if convErr != nil {
		result, _ = ToolResultError(UnexpectedToolErrorText, nil, nil)
	}
	outcome := toHarnessResult(result)
	outcome.Error = &harness.ProtocolError{Code: harness.CodeToolFailed, Message: result.Content.Text()}
	return outcome
}

// toToolOutcome normalises a tool's return (Python to_provided_tool_result): a ToolResult as is, content blocks as
// the content, a string as its text, any other value as JSON text with that structured content.
func toToolOutcome(value any) (harness.ToolOutcome, error) {
	switch v := value.(type) {
	case ToolResult:
		if err := v.Validate(); err != nil {
			return harness.ToolOutcome{}, err
		}
		return toHarnessResult(v), nil
	case *ToolResult:
		if v == nil {
			break
		}
		return toToolOutcome(*v)
	case ContentBlock:
		return toToolOutcome(ToolResult{Content: ContentBlocks{v}})
	case ContentBlocks:
		return toToolOutcome(ToolResult{Content: v})
	case []ContentBlock:
		return toToolOutcome(ToolResult{Content: ContentBlocks(v)})
	case string:
		structured, _ := json.Marshal(v)
		return harness.ToolOutcome{Content: harness.TextContent(v), StructuredContent: structured}, nil
	}
	structured, err := json.Marshal(value)
	if err != nil {
		return harness.ToolOutcome{}, fmt.Errorf("the tool's result is not JSON: %w", err)
	}
	return harness.ToolOutcome{Content: harness.TextContent(string(structured)), StructuredContent: structured}, nil
}

func toHarnessResult(result ToolResult) harness.ToolOutcome {
	return harness.ToolOutcome{Content: toHarnessContent(result.Content), StructuredContent: result.StructuredContent,
		IsError: result.IsError, Meta: result.Meta}
}

func toHarnessContent(blocks ContentBlocks) harness.Content {
	content := make(harness.Content, 0, len(blocks))
	for _, block := range blocks {
		encoded, err := json.Marshal(block)
		if err == nil {
			content = append(content, encoded)
		}
	}
	return content
}

func fromHarnessContent(content harness.Content) ContentBlocks {
	blocks := make(ContentBlocks, 0, len(content))
	for _, raw := range content {
		block, err := DecodeContentBlock(raw)
		if err == nil {
			blocks = append(blocks, block)
		}
	}
	return blocks
}

func fromHarnessResult(outcome harness.ToolOutcome) ToolResult {
	return ToolResult{Content: fromHarnessContent(outcome.Content), StructuredContent: outcome.StructuredContent,
		IsError: outcome.IsError, Meta: outcome.Meta}
}

// assembleHooks builds the hook points of guardrails then hooks (Python assemble's hook handler).
func assembleHooks(hooks []*Hook) []*harness.HookSpec {
	var specs []*harness.HookSpec
	for _, hook := range hooks {
		spec := &harness.HookSpec{Name: hook.label(), Points: map[string]func(context.Context, harness.HookCall) (harness.HookOutcome, error){}}
		if hook.MatchTools != nil {
			spec.MatchesTool = hook.MatchesTool
		}
		for _, point := range hook.Points() {
			spec.Points[string(point)] = hookPoint(hook, point)
		}
		specs = append(specs, spec)
	}
	return specs
}

func hookPoint(hook *Hook, point HookPoint) func(context.Context, harness.HookCall) (harness.HookOutcome, error) {
	return func(ctx context.Context, call harness.HookCall) (harness.HookOutcome, error) {
		hc := NewHookCallbackContext(CallbackSession{ID: call.SessionID, TurnID: call.TurnID}, nil, call.HookCallID)
		hc.WithMaxIterations(call.MaxIterations)
		ctx = ContextWithSessionInputs(ctx, deliveredInputs(call.SessionInputs, hook.RequiredInputIDs()))
		var result HookResult
		var err error
		switch point {
		case HookPreAgentTurn:
			var contexts []ContextMessage
			for _, c := range call.ContextMessages {
				contexts = append(contexts, ContextMessage{MessageEntry: MessageEntry{Role: RoleContext,
					Content: fromHarnessContent(c)}, Kind: "input"})
			}
			result, err = hook.PreAgentTurn(ctx, hc, PreAgentTurn{TurnID: call.TurnID,
				UserContent: fromHarnessContent(call.UserContent), InputKind: call.InputKind, ContextMessages: contexts})
		case HookPreLlmCall:
			result, err = hook.PreLlmCall(ctx, hc, PreLlmCall{TurnID: call.TurnID})
		case HookPostLlmCall:
			result, err = hook.PostLlmCall(ctx, hc, PostLlmCall{ModelReply: modelReply(call)})
		case HookPostAgentTurn:
			result, err = hook.PostAgentTurn(ctx, hc, PostAgentTurn{ModelReply: modelReply(call)})
		case HookPreToolCall:
			result, err = hook.PreToolCall(ctx, hc, preToolCall(call))
		case HookPostToolCall:
			view := PostToolCall{PreToolCall: preToolCall(call)}
			if call.Result != nil {
				view.ToolResult = fromHarnessResult(*call.Result)
				if call.Result.Error != nil {
					view.Error = &ProtocolError{Message: call.Result.Error.Message, Code: &call.Result.Error.Code}
				}
			}
			result, err = hook.PostToolCall(ctx, hc, view)
		}
		if err != nil {
			return harness.HookOutcome{}, err
		}
		return hookOutcome(hook, point, result)
	}
}

func modelReply(call harness.HookCall) ModelReply {
	reply := ModelReply{TurnID: call.TurnID}
	if call.Reply == nil {
		return reply
	}
	reply.Content = fromHarnessContent(call.Reply.Content)
	reply.Text = call.Reply.Text()
	reply.Reasoning = call.Reply.Reasoning
	reply.FinishReason = FinishReason(call.Reply.FinishReason)
	for _, tc := range call.Reply.ToolCalls {
		arguments := json.RawMessage(tc.Arguments)
		if !json.Valid(arguments) {
			arguments, _ = json.Marshal(tc.Arguments)
		}
		reply.ToolCalls = append(reply.ToolCalls, ToolCall{Name: tc.Name, Arguments: arguments})
	}
	if usage := call.Reply.Usage; usage != nil {
		reply.Usage = &TokenUsage{InputTokens: usage.InputTokens, OutputTokens: usage.OutputTokens,
			TotalTokens: usage.InputTokens + usage.OutputTokens, CachedInputTokens: usage.CacheReadTokens,
			CacheWriteTokens: usage.CacheWriteTokens, ReasoningTokens: usage.ReasoningTokens}
	}
	return reply
}

func preToolCall(call harness.HookCall) PreToolCall {
	var arguments map[string]any
	_ = json.Unmarshal(call.Arguments, &arguments)
	return PreToolCall{TurnID: call.TurnID, ToolName: call.ToolName, ToolID: call.ToolID, ToolCallID: call.ToolCallID,
		Arguments: arguments}
}

// hookOutcome maps a point's result to the harness's, or returns the SdkError of a result the point does not take.
func hookOutcome(hook *Hook, point HookPoint, result HookResult) (harness.HookOutcome, error) {
	text := func(message string) harness.Content { return harness.TextContent(message) }
	switch r := result.(type) {
	case nil:
		return harness.HookOutcome{}, nil
	case HookDecision:
		switch {
		case r.Kind == DecisionSkip && (point == HookPreAgentTurn || point == HookPreLlmCall || point == HookPreToolCall):
			return harness.HookOutcome{Kind: harness.HookSkip, Content: text(r.Message)}, nil
		case r.Kind == DecisionRetry && (point == HookPostLlmCall || point == HookPostAgentTurn):
			return harness.HookOutcome{Kind: harness.HookRetry, Content: text(r.Message)}, nil
		case r.Kind == DecisionReject && (point == HookPostLlmCall || point == HookPostAgentTurn):
			return harness.HookOutcome{Kind: harness.HookReject, Content: text(r.Message)}, nil
		}
	case PreAgentTurnContinue:
		if point == HookPreAgentTurn {
			return harness.HookOutcome{Content: toHarnessContent(r.UserContent)}, nil
		}
	case PreAgentTurnSkip:
		if point == HookPreAgentTurn {
			return harness.HookOutcome{Kind: harness.HookSkip, Content: toHarnessContent(r.Reason)}, nil
		}
	case PreLlmCallContinue:
		if point == HookPreLlmCall {
			return harness.HookOutcome{}, nil
		}
	case PreLlmCallSkip:
		if point == HookPreLlmCall {
			return harness.HookOutcome{Kind: harness.HookSkip, Content: toHarnessContent(r.Reason)}, nil
		}
	case PostLlmCallAccept:
		if point == HookPostLlmCall {
			return acceptOutcome(r.Replace), nil
		}
	case PostLlmCallRetry:
		if point == HookPostLlmCall {
			return harness.HookOutcome{Kind: harness.HookRetry, Content: toHarnessContent(r.Feedback)}, nil
		}
	case PostLlmCallReject:
		if point == HookPostLlmCall {
			return harness.HookOutcome{Kind: harness.HookReject, Content: toHarnessContent(r.Reason)}, nil
		}
	case PostAgentTurnAccept:
		if point == HookPostAgentTurn {
			return acceptOutcome(r.Replace), nil
		}
	case PostAgentTurnRetry:
		if point == HookPostAgentTurn {
			return harness.HookOutcome{Kind: harness.HookRetry, Content: toHarnessContent(r.Feedback)}, nil
		}
	case PostAgentTurnReject:
		if point == HookPostAgentTurn {
			return harness.HookOutcome{Kind: harness.HookReject, Content: toHarnessContent(r.Reason)}, nil
		}
	case PreToolCallContinue:
		if point == HookPreToolCall {
			var arguments json.RawMessage
			if r.EffectiveArguments != nil {
				arguments, _ = json.Marshal(r.EffectiveArguments)
			}
			return harness.HookOutcome{Arguments: arguments}, nil
		}
	case PreToolCallSkip:
		if point == HookPreToolCall {
			return harness.HookOutcome{Kind: harness.HookSkip, Content: toHarnessContent(r.Reason)}, nil
		}
	case PostToolCallContinue:
		if point == HookPostToolCall {
			outcome := toHarnessResult(r.ToolResult)
			return harness.HookOutcome{Result: &outcome}, nil
		}
	}
	return harness.HookOutcome{}, unexpectedHookResult(hook, point, result)
}

func acceptOutcome(replace *ReplaceAssistantContent) harness.HookOutcome {
	if replace == nil {
		return harness.HookOutcome{}
	}
	return harness.HookOutcome{Content: toHarnessContent(replace.Content)}
}

func unexpectedHookResult(hook *Hook, point HookPoint, result HookResult) error {
	returned := strings.TrimPrefix(fmt.Sprintf("%T", result), "agents.")
	if decision, ok := result.(HookDecision); ok {
		returned = fmt.Sprintf("agents.%s(...)", decision.Kind)
	}
	var accepted []string
	switch point {
	case HookPreAgentTurn, HookPreLlmCall, HookPreToolCall:
		accepted = []string{"skip"}
	case HookPostLlmCall, HookPostAgentTurn:
		accepted = []string{"retry", "reject"}
	}
	decisions := "no decision"
	if len(accepted) > 0 {
		decisions = "agents." + strings.Join(accepted, " or agents.")
	}
	return sdkErrorf("Hook %s.%s returned %s, but %s accepts None, its own result type, or %s", hook.label(), point,
		returned, point, decisions)
}

// The agent's harness configuration, for a host that runs the agent outside the local runtime (the worker's
// activities), reached through internal/agentsinternal so that no exported name returns an internal type.
func init() {
	agentsinternal.SubagentLinks = func(transport any, sessionID string) (map[string]agentsinternal.SubagentLink, bool, error) {
		local, ok := transport.(*localTransport)
		if !ok {
			return nil, false, nil
		}
		links, err := local.subagentLinks(sessionID)
		return links, true, err
	}
	agentsinternal.CompileHarness = func(agent any) (*harness.AgentConfig, error) {
		a, ok := agent.(*Agent)
		if !ok || a == nil {
			return nil, sdkErrorf("CompileHarness takes an *agents.Agent, not %T", agent)
		}
		return a.assemble()
	}
	agentsinternal.BindSessionInputs = func(agent any, inputs map[string]json.RawMessage) (map[string]json.RawMessage, error) {
		a, ok := agent.(*Agent)
		if !ok || a == nil {
			return nil, sdkErrorf("BindSessionInputs takes an *agents.Agent, not %T", agent)
		}
		return a.startInputs(StartRequest{SessionInputs: inputs})
	}
}

// telemetryEnabled reports whether SDK telemetry is on (Python AppSettings.telemetry_enabled): unless
// AGENTS_SDK_TELEMETRY_ENABLED turns it off, each model call carries the session's ids.
func telemetryEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("AGENTS_SDK_TELEMETRY_ENABLED"))) {
	case "0", "false", "f", "n", "no", "off":
		return false
	}
	return true
}

// outputTypeName is the name of the response format of an output schema: its title, as Python names it after the
// output model's class, else "output".
func outputTypeName(schema json.RawMessage) string {
	var named struct {
		Title string `json:"title"`
	}
	if json.Unmarshal(schema, &named) == nil && named.Title != "" {
		return named.Title
	}
	return "output"
}
