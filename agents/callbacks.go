package agents

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// Callback contexts mirror vibe_agents.sdk.authoring.contracts (CallbackSession, CallbackContext,
// HookCallbackContext, ToolCallbackContext). The runtime builds them; their constructors are for it and for tests.

// CallbackSession names the session and turn a callback runs in.
type CallbackSession struct {
	ID     string
	TurnID string
}

// String is the session ID.
func (s CallbackSession) String() string { return s.ID }

// CallbackContext is what every callback gets: its session and the session's sandbox.
type CallbackContext struct {
	session       CallbackSession
	sandbox       HookSandbox
	agentSettings func() (AgentSettings, error)
}

// NewCallbackContext returns a callback context; sandbox may be nil when the session has none.
func NewCallbackContext(session CallbackSession, sandbox HookSandbox) *CallbackContext {
	return &CallbackContext{session: session, sandbox: sandbox}
}

// Session is the session the callback runs in.
func (c *CallbackContext) Session() CallbackSession { return c.session }

// Sandbox is the session's sandbox, or nil when the session has none.
func (c *CallbackContext) Sandbox() HookSandbox { return c.sandbox }

// AgentSettings returns the settings of the agent that runs the session.
func (c *CallbackContext) AgentSettings() (AgentSettings, error) {
	if c.agentSettings == nil {
		return AgentSettings{}, NewAgentsError("agent_settings() needs the ctx of a tool or a hook that runs in a Session")
	}
	return c.agentSettings()
}

// WithAgentSettings sets how AgentSettings reads the settings, for the runtime.
func (c *CallbackContext) WithAgentSettings(read func() (AgentSettings, error)) {
	c.agentSettings = read
}

// HookCallbackContext is what a hook point gets.
type HookCallbackContext struct {
	CallbackContext
	hookCallID    string
	maxIterations int
	mu            sync.Mutex
	outputs       map[string]int
}

// NewHookCallbackContext returns a hook's context; hookCallID is empty outside a hook call the runtime tracks.
func NewHookCallbackContext(session CallbackSession, sandbox HookSandbox, hookCallID string) *HookCallbackContext {
	return &HookCallbackContext{CallbackContext: *NewCallbackContext(session, sandbox), hookCallID: hookCallID,
		outputs: map[string]int{}}
}

// MaxIterations is the agent's max_iterations, or 0 for no limit (Python HookCallbackContext._max_iterations).
func (c *HookCallbackContext) MaxIterations() int { return c.maxIterations }

// WithMaxIterations sets the agent's max_iterations, for the runtime.
func (c *HookCallbackContext) WithMaxIterations(n int) { c.maxIterations = n }

// NextOutputKey returns the idempotency key of the hook's next output of kind ("progress" or "notice"), or false
// outside a tracked hook call. For the runtime.
func (c *HookCallbackContext) NextOutputKey(kind string) (string, bool) {
	if c.hookCallID == "" {
		return "", false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.outputs[kind]++
	return fmt.Sprintf("%s:%d", c.hookCallID, c.outputs[kind]), true
}

const localCallback = "local"

// ToolCallbackContext is what a tool that takes a context gets for each call.
type ToolCallbackContext struct {
	CallbackContext
	toolCallID       string
	updateResult     func(ctx context.Context, partial ToolResult) error
	clientToolAnswer bool
}

// NewToolCallbackContext returns a tool's context; updateResult reports a partial result, or is nil.
func NewToolCallbackContext(session CallbackSession, sandbox HookSandbox, toolCallID string,
	updateResult func(ctx context.Context, partial ToolResult) error) *ToolCallbackContext {
	return &ToolCallbackContext{CallbackContext: *NewCallbackContext(session, sandbox), toolCallID: toolCallID,
		updateResult: updateResult}
}

// NewClientToolAnswerContext returns the context of a client tool's answer, which has no running call to update.
func NewClientToolAnswerContext(session CallbackSession, toolCallID string) *ToolCallbackContext {
	return &ToolCallbackContext{CallbackContext: *NewCallbackContext(session, nil), toolCallID: toolCallID,
		clientToolAnswer: true}
}

// LocalToolCallbackContext is the context of a tool called directly, outside a session.
func LocalToolCallbackContext() *ToolCallbackContext {
	return NewToolCallbackContext(CallbackSession{ID: localCallback, TurnID: localCallback}, nil, localCallback, nil)
}

// ToolCallID is the ID of the call.
func (c *ToolCallbackContext) ToolCallID() string { return c.toolCallID }

// UpdateResult shows a partial result of the running call. A partial result cannot be an error.
func (c *ToolCallbackContext) UpdateResult(ctx context.Context, result ToolResult) error {
	if c.clientToolAnswer {
		return NewAgentsError("A client tool's answer has no running call whose result it could update: return the answer.")
	}
	if result.IsError {
		return NewSdkError("A partial result cannot be an error: raise or return the error when the tool ends.")
	}
	if c.updateResult == nil {
		return nil
	}
	return c.updateResult(ctx, result)
}

// HookDecisionKind is "skip", "retry" or "reject".
type HookDecisionKind string

// The hook decisions.
const (
	DecisionSkip   HookDecisionKind = "skip"
	DecisionRetry  HookDecisionKind = "retry"
	DecisionReject HookDecisionKind = "reject"
)

// HookDecision stops what a hook point guards, with a message: Skip, Retry or Reject build it.
type HookDecision struct {
	Kind    HookDecisionKind
	Message string
}

// Skip skips what the hook point guards: the turn, the model call or the tool call. The model reads reason.
func Skip(reason string) HookDecision { return HookDecision{Kind: DecisionSkip, Message: reason} }

// Retry asks the model to answer again, with feedback.
func Retry(feedback string) HookDecision { return HookDecision{Kind: DecisionRetry, Message: feedback} }

// Reject rejects the model's answer, and ends the turn with reason.
func Reject(reason string) HookDecision { return HookDecision{Kind: DecisionReject, Message: reason} }

// FinishReason is why a model call stopped: "stop", "tool_call", "length", "content_filter" or "other".
type FinishReason string

// PreAgentTurn is what pre_agent_turn gets: the turn's input.
type PreAgentTurn struct {
	TurnID      string
	UserContent ContentBlocks
	// InputKind is "user", or "context" for a turn that context input started.
	InputKind       string
	ContextMessages []ContextMessage
}

// PreLlmCall is what pre_llm_call gets.
type PreLlmCall struct {
	TurnID string
}

// ModelReply is the model's answer, as post_llm_call and post_agent_turn get it.
type ModelReply struct {
	TurnID       string
	Content      ContentBlocks
	Text         string
	ToolCalls    []ToolCall
	Reasoning    string
	FinishReason FinishReason
	Usage        *TokenUsage
}

// PostLlmCall is what post_llm_call gets: one model answer.
type PostLlmCall struct{ ModelReply }

// PostAgentTurn is what post_agent_turn gets: the turn's final answer.
type PostAgentTurn struct{ ModelReply }

// PreToolCall is what pre_tool_call gets: the call about to run.
type PreToolCall struct {
	TurnID   string
	ToolName string
	// ToolID is the tool's stable ID, such as "client.refund".
	ToolID     string
	ToolCallID string
	Arguments  map[string]any
}

// PostToolCall is what post_tool_call gets: the call and its result.
type PostToolCall struct {
	PreToolCall
	ToolResult ToolResult
	// Error is the error of a failed call, or nil.
	Error *ProtocolError
}

// HookResult is what a hook point returns. Each point takes nil (continue unchanged), a HookDecision, or its own
// result types:
//
//   - pre_agent_turn: PreAgentTurnContinue, PreAgentTurnSkip
//   - pre_llm_call: PreLlmCallContinue, PreLlmCallSkip
//   - post_llm_call: PostLlmCallAccept, PostLlmCallRetry, PostLlmCallReject
//   - post_agent_turn: PostAgentTurnAccept, PostAgentTurnRetry, PostAgentTurnReject
//   - pre_tool_call: PreToolCallContinue, PreToolCallSkip
//   - post_tool_call: PostToolCallContinue
type HookResult interface{ hookResult() }

// ReplaceAssistantContent accepts the model's answer with other content.
type ReplaceAssistantContent struct {
	Content ContentBlocks
}

// PreAgentTurnContinue runs the turn with UserContent.
type PreAgentTurnContinue struct{ UserContent ContentBlocks }

// PreAgentTurnSkip skips the turn; the model reads Reason.
type PreAgentTurnSkip struct{ Reason ContentBlocks }

// PreLlmCallContinue runs the model call.
type PreLlmCallContinue struct{}

// PreLlmCallSkip skips the model call.
type PreLlmCallSkip struct{ Reason ContentBlocks }

// PostLlmCallAccept accepts the answer, or replaces its content when Replace is set.
type PostLlmCallAccept struct{ Replace *ReplaceAssistantContent }

// PostLlmCallRetry asks the model again with Feedback.
type PostLlmCallRetry struct{ Feedback ContentBlocks }

// PostLlmCallReject rejects the answer with Reason.
type PostLlmCallReject struct{ Reason ContentBlocks }

// PostAgentTurnAccept accepts the final answer, or replaces its content when Replace is set.
type PostAgentTurnAccept struct{ Replace *ReplaceAssistantContent }

// PostAgentTurnRetry asks the model again with Feedback.
type PostAgentTurnRetry struct{ Feedback ContentBlocks }

// PostAgentTurnReject rejects the final answer with Reason.
type PostAgentTurnReject struct{ Reason ContentBlocks }

// PreToolCallContinue runs the call with EffectiveArguments.
type PreToolCallContinue struct{ EffectiveArguments map[string]any }

// PreToolCallSkip skips the call; the model reads Reason.
type PreToolCallSkip struct{ Reason ContentBlocks }

// PostToolCallContinue gives the model ToolResult.
type PostToolCallContinue struct{ ToolResult ToolResult }

func (HookDecision) hookResult()         {}
func (PreAgentTurnContinue) hookResult() {}
func (PreAgentTurnSkip) hookResult()     {}
func (PreLlmCallContinue) hookResult()   {}
func (PreLlmCallSkip) hookResult()       {}
func (PostLlmCallAccept) hookResult()    {}
func (PostLlmCallRetry) hookResult()     {}
func (PostLlmCallReject) hookResult()    {}
func (PostAgentTurnAccept) hookResult()  {}
func (PostAgentTurnRetry) hookResult()   {}
func (PostAgentTurnReject) hookResult()  {}
func (PreToolCallContinue) hookResult()  {}
func (PreToolCallSkip) hookResult()      {}
func (PostToolCallContinue) hookResult() {}

// HookPoint names a point where a hook runs.
type HookPoint string

// The hook points.
const (
	HookPreAgentTurn  HookPoint = "pre_agent_turn"
	HookPostAgentTurn HookPoint = "post_agent_turn"
	HookPreLlmCall    HookPoint = "pre_llm_call"
	HookPostLlmCall   HookPoint = "post_llm_call"
	HookPreToolCall   HookPoint = "pre_tool_call"
	HookPostToolCall  HookPoint = "post_tool_call"
)

// HookPoints are every hook point, in the order Python lists them.
var HookPoints = []HookPoint{HookPreAgentTurn, HookPostAgentTurn, HookPreLlmCall, HookPostLlmCall, HookPreToolCall,
	HookPostToolCall}

// Hook runs code at the points of the agent's loop. Python subclasses agents.Hook and overrides methods; Go sets the
// function of each point it uses. A nil function continues unchanged.
type Hook struct {
	// Name names the hook in errors and logs; it defaults to "Hook".
	Name string

	PreAgentTurn  func(ctx context.Context, hc *HookCallbackContext, request PreAgentTurn) (HookResult, error)
	PostAgentTurn func(ctx context.Context, hc *HookCallbackContext, result PostAgentTurn) (HookResult, error)
	PreLlmCall    func(ctx context.Context, hc *HookCallbackContext, invocation PreLlmCall) (HookResult, error)
	PostLlmCall   func(ctx context.Context, hc *HookCallbackContext, invocation PostLlmCall) (HookResult, error)
	PreToolCall   func(ctx context.Context, hc *HookCallbackContext, call PreToolCall) (HookResult, error)
	PostToolCall  func(ctx context.Context, hc *HookCallbackContext, result PostToolCall) (HookResult, error)

	// Tools are tools the hook adds to the agent.
	Tools []Tool
	// MatchTools narrows pre_tool_call and post_tool_call to these tool IDs, or "<namespace>.*". Experimental.
	MatchTools []string
	// Depends are the session inputs the hook's functions read with SessionInputValue (Python declares them as
	// Depends parameters of each method; Go declares them once for every point the hook sets).
	Depends []SessionInputDeclaration
}

// RequiredInputIDs are the IDs of the session inputs the hook depends on, once each.
func (h *Hook) RequiredInputIDs() []string {
	var ids []string
	for _, input := range h.Depends {
		if !slices.Contains(ids, input.InputID) {
			ids = append(ids, input.InputID)
		}
	}
	return ids
}

func (h *Hook) label() string {
	if h.Name != "" {
		return h.Name
	}
	return "Hook"
}

// Points returns the hook points the hook sets.
func (h *Hook) Points() []HookPoint {
	var points []HookPoint
	for _, point := range []struct {
		point HookPoint
		set   bool
	}{
		{HookPreAgentTurn, h.PreAgentTurn != nil},
		{HookPostAgentTurn, h.PostAgentTurn != nil},
		{HookPreLlmCall, h.PreLlmCall != nil},
		{HookPostLlmCall, h.PostLlmCall != nil},
		{HookPreToolCall, h.PreToolCall != nil},
		{HookPostToolCall, h.PostToolCall != nil},
	} {
		if point.set {
			points = append(points, point.point)
		}
	}
	return points
}

// MatchesTool reports whether the hook's tool-call points run for toolID.
func (h *Hook) MatchesTool(toolID string) bool {
	if h.MatchTools == nil {
		return true
	}
	for _, entry := range h.MatchTools {
		if entry == toolID || (len(entry) > 2 && entry[len(entry)-2:] == ".*" && len(toolID) > len(entry)-1 &&
			toolID[:len(entry)-1] == entry[:len(entry)-1]) {
			return true
		}
	}
	return false
}

// validate checks the hook as Python's Harness and Subagent do; owner is "Harness hook", "Harness guardrail" or
// "Subagent 'name' hook".
func (h *Hook) validate(owner string) error {
	label := owner + " " + h.label()
	if h.MatchTools != nil {
		if _, err := checkedMatchTools(h.MatchTools, "Hook "+h.label()); err != nil {
			return err
		}
		warnExperimental("match_tools=")
		if h.PreToolCall == nil && h.PostToolCall == nil {
			return sdkErrorf("%s sets match_tools but overrides neither pre_tool_call nor post_tool_call, the only "+
				"points it narrows", label)
		}
	}
	for _, tool := range h.Tools {
		if tool == nil {
			return sdkErrorf("%s tools must not hold nil", label)
		}
	}
	return nil
}

func checkedMatchTools(value []string, owner string) ([]string, error) {
	label := owner + " match_tools"
	if len(value) == 0 {
		return nil, sdkErrorf("%s is empty, so the hook would never run at a tool call: pass None for every call", label)
	}
	for _, entry := range value {
		namespace, name, found := cutDot(entry)
		if !found || namespace == "" || name == "" {
			return nil, sdkErrorf("%s names %s, which is not a tool ID: a tool ID is `<namespace>.<name>`, as "+
				"PreToolCall.tool_id gives it, such as %s for your own tool", label, pyfmt.Repr(entry), pyfmt.Repr("client."+entry))
		}
		if !isProgrammaticIdentifier(namespace) {
			return nil, sdkErrorf("%s names %s: a namespace holds letters, digits, _ and $ and starts with no digit, "+
				"as PreToolCall.tool_id gives it, such as 'my_server.*' for an MCP server named 'my-server' and "+
				"'_1password.*' for one named '1password'", label, pyfmt.Repr(entry))
		}
		parts := []string{name}
		if namespace == "builtin" {
			parts = splitDots(name)
		}
		if name != "*" && !allIdentifiers(parts) {
			if containsRune(name, '*') {
				return nil, sdkErrorf("%s names %s: give an exact tool ID or a whole namespace such as 'github.*'",
					label, pyfmt.Repr(entry))
			}
			return nil, sdkErrorf("%s names %s: a tool name holds letters, digits, _ and $ and starts with no digit, "+
				"as PreToolCall.tool_id gives it, such as 'my_server.fetch_data' for an MCP tool named 'fetch.data'",
				label, pyfmt.Repr(entry))
		}
	}
	unique := slices.Compact(slices.Sorted(slices.Values(value)))
	if len(unique) != len(value) {
		return nil, sdkErrorf("%s names a tool twice: %s", label, pyfmt.ListRepr(value))
	}
	return slices.Clone(value), nil
}
