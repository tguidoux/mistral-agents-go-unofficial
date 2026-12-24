package harness

import (
	"context"
	"encoding/json"
	"time"
)

// AgentConfig is what the loop runs: the SDK assembles it from an authored agent (Python
// vibe_agents.sdk.assembly.assemble). Every field the agent leaves unset holds its default here.
type AgentConfig struct {
	// Name is the agent's name.
	Name string
	// Model is the model the agent declares.
	Model string
	// Provider answers the model calls.
	Provider CompletionProvider
	// CompactionProvider and CompactionModel write the compaction summaries; nil and "" use Provider and Model.
	CompactionProvider CompletionProvider
	CompactionModel    string

	// Instructions are the agent's instructions, appended to the default system prompt.
	Instructions string
	// KeyedInstructions are the keyed instructions a root session starts with, in KeyedOrder.
	KeyedInstructions map[string]string
	KeyedOrder        []string

	Tools     []*ToolSpec
	Hooks     []*HookSpec
	Subagents []*SubagentSpec
	// SubagentsEnabled offers the agents.* tools; it needs Subagents or GenericSubagents.
	SubagentsEnabled bool
	// GenericSubagents lets the model spawn a child without a config name, which runs this configuration.
	GenericSubagents bool
	SubagentPolicy   SubagentPolicy

	// PermissionMode is "auto", "ask" or "deny"; Policy decides the calls in "auto" mode, nil allows every call.
	PermissionMode string
	Policy         *Policy

	// MaxIterations is 0 for no limit.
	MaxIterations int
	// MaxIdenticalToolFailures is 0 for no limit.
	MaxIdenticalToolFailures int
	// AutoCompactThreshold is the input tokens of a model call at which the loop compacts; 0 for the default.
	AutoCompactThreshold int
	// OutputType is the format every turn's final answer takes, or nil.
	OutputType *OutputType
	// OutputRetries is how many times the loop asks again for an answer that does not validate.
	OutputRetries int

	ReasoningEffort *string
	Temperature     *float64

	// FirstOutputTimeout and StreamIdleTimeout bound one model call; zero for the defaults.
	FirstOutputTimeout time.Duration
	StreamIdleTimeout  time.Duration

	// Fingerprint names the configuration's tools, hooks and sandbox: a journal of another one is refused.
	Fingerprint string

	// Sandbox is the session's sandbox, which the runtime releases when the session ends; nil when the agent has
	// none. The file and shell tools provision it on their first call.
	Sandbox SandboxHost
	// Programmatic turns programmatic tool calling on: the model reaches a programmatic tool through run_typescript,
	// as tools.<namespace>.<name>, and a direct one through a tool call. Off, every tool is a direct call.
	Programmatic bool
	// ProgramSleep exposes tools.self.sleep to programs.
	ProgramSleep bool
	// ProgramTimeout bounds one run_typescript program; zero for the runtime's default.
	ProgramTimeout time.Duration
	// CompletionMetadata puts the session's ids and the call type on each model call's metadata (Python
	// _completion_metadata, on while telemetry is enabled).
	CompletionMetadata bool

	// Sources are the MCP servers, connectors and skills the session reaches at run time, or nil.
	Sources Sources
}

// The defaults of the Agent docstring.
const (
	DefaultFirstOutputTimeout   = 720 * time.Second
	DefaultStreamIdleTimeout    = 300 * time.Second
	DefaultAutoCompactThreshold = 200_000
	DefaultApprovalTimeout      = time.Hour
)

// ToolSpec is one tool the model can call.
type ToolSpec struct {
	// ID is the tool's stable ID, "<namespace>.<name>".
	ID string
	// ModelName is the name the model calls; it defaults to the part of ID after its last dot.
	ModelName   string
	Description string
	Title       string
	// Kind is "builtin" or "client" (the approval's tool kind).
	Kind         string
	InputSchema  json.RawMessage
	OutputSchema json.RawMessage
	Annotations  json.RawMessage
	// Client marks a client tool: its calls open a callback the caller answers.
	Client bool
	// ProgrammaticOnly keeps the tool out of the model's tool list: with programmatic tool calling on, the model
	// reaches it only inside run_typescript, as tools.<namespace>.<name>.
	ProgrammaticOnly bool
	// AlsoProgrammatic makes a direct tool reachable inside run_typescript too (model access "both").
	AlsoProgrammatic bool
	// Run runs the tool in-process; nil for a client tool.
	Run func(ctx context.Context, call ToolInvocation) ToolOutcome
}

// ToolInvocation is one call the loop makes.
type ToolInvocation struct {
	SessionID  string
	TurnID     string
	ToolCallID string
	Arguments  json.RawMessage
	// UpdateResult records an interim result of a long call; it may be nil.
	UpdateResult func(ToolOutcome)
	// OpenSignIn opens a sign-in for the call and waits for its answer; it may be nil.
	OpenSignIn SignInOpener
	// SessionInputs are the session tree's inputs by input ID, as the session's starter gave them.
	SessionInputs map[string]json.RawMessage
}

// ToolOutcome is the result of a call.
type ToolOutcome struct {
	Content           Content                    `json:"content"`
	StructuredContent json.RawMessage            `json:"structured_content,omitempty"`
	IsError           bool                       `json:"is_error"`
	Meta              map[string]json.RawMessage `json:"meta,omitempty"`
	// Error is the protocol error of a call that did not run or failed.
	Error *ProtocolError `json:"error,omitempty"`
	// FailTurn fails the turn with Error (tool_errors="raise").
	FailTurn bool `json:"-"`
	// StopReason ends the turn as Completed, with this reason, once every call of the reply has run: a program's
	// tool call that reached max_identical_tool_failures.
	StopReason string `json:"-"`
	// InnerFailureKey is the failure key of the last tool that failed inside a program that then succeeded:
	// the streak continues with it instead of ending on the program's success.
	InnerFailureKey string `json:"-"`
}

// ErrorOutcome is a failed call that the model reads as text.
func ErrorOutcome(code, message string) ToolOutcome {
	return ToolOutcome{Content: TextContent(message), IsError: true, Error: &ProtocolError{Code: code, Message: message}}
}

// The hook points.
const (
	PointPreAgentTurn  = "pre_agent_turn"
	PointPostAgentTurn = "post_agent_turn"
	PointPreLlmCall    = "pre_llm_call"
	PointPostLlmCall   = "post_llm_call"
	PointPreToolCall   = "pre_tool_call"
	PointPostToolCall  = "post_tool_call"
)

// The hook outcome kinds.
const (
	HookContinue = ""
	HookSkip     = "skip"
	HookRetry    = "retry"
	HookReject   = "reject"
)

// HookCall is what a hook point gets.
type HookCall struct {
	Point      string
	SessionID  string
	TurnID     string
	HookCallID string
	// SessionInputs are the session tree's inputs by input ID, as the session's starter gave them.
	SessionInputs map[string]json.RawMessage
	// MaxIterations is the agent's max_iterations, or 0 for no limit.
	MaxIterations int
	// UserContent, InputKind and ContextMessages are pre_agent_turn's input.
	UserContent     Content
	InputKind       string
	ContextMessages []Content
	// Reply is the model's answer at post_llm_call and post_agent_turn.
	Reply *Reply
	// Tool call fields of pre_tool_call and post_tool_call.
	ToolID     string
	ToolName   string
	ToolCallID string
	Arguments  json.RawMessage
	Result     *ToolOutcome
}

// HookOutcome is what a hook point returns. Kind "" continues: with Content, pre_agent_turn runs with that user
// content and post_* accept the reply with that content; with Arguments pre_tool_call runs the call with them; with
// Result post_tool_call gives the model that result. Skip, Retry and Reject carry their message in Content.
type HookOutcome struct {
	Kind      string
	Content   Content
	Arguments json.RawMessage
	Result    *ToolOutcome
}

// HookSpec is one hook: a function per point it sets.
type HookSpec struct {
	Name   string
	Points map[string]func(ctx context.Context, call HookCall) (HookOutcome, error)
	// MatchesTool narrows the tool-call points to some tools; nil matches every tool.
	MatchesTool func(toolID string) bool
}

// SubagentSpec is a named configuration the model can start a child from.
type SubagentSpec struct {
	Name        string
	Description string
	Config      *AgentConfig
}

// SubagentPolicy limits a session tree's subagents.
type SubagentPolicy struct {
	ConcurrentChildTurnLimit int
	MaxDepth                 int
	// IdleMessageStarts is "direct_children" (a parent's message starts an idle child's turn; the default) or
	// "none" (the message waits for the child's next turn).
	IdleMessageStarts string
}

// idleStartsNone is the IdleMessageStarts under which a parent's message does not start an idle child's turn.
const idleStartsNone = "none"

// The permission decisions.
const (
	DecisionAllow = "allow"
	DecisionDeny  = "deny"
	DecisionAsk   = "ask"
)

// Policy decides each call by its tool and arguments (Python PermissionPolicy).
type Policy struct {
	Default string
	Rules   []PolicyRule
}

// PolicyRule decides the calls of the tools it matches.
type PolicyRule struct {
	Tools     []string
	Decision  string
	Allowlist []string
	Denylist  []string
	Sensitive []string
}
