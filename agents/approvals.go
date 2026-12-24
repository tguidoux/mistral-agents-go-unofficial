package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// UnknownValue is a value of an open set, such as a status or a level, that this SDK version does not know. Go
// keeps such values in their string fields; compare a field with the constants of its type to tell.
type UnknownValue string

// String returns the value's text.
func (u UnknownValue) String() string { return string(u) }

// KeepCallbackOpen is what a callback handler returns to keep the callback open, for someone to answer later.
// Return it from an approval, sign-in or client tool handler: nothing is sent, and the waiting call returns
// Blocked on the callback.
type KeepCallbackOpen struct{}

// ApprovalResponse is what an approval handler returns: AllowApproval, DenyApproval or KeepCallbackOpen.
type ApprovalResponse interface{ approvalResponse() }

// ApprovalAnswer is an answer to an approval: AllowApproval or DenyApproval.
type ApprovalAnswer interface {
	ApprovalResponse
	// Decision is "allow" or "deny".
	Decision() string
}

// ApprovalScope is how far an approval reaches: "once", or "session" for the same call with the same input for
// the rest of the session.
type ApprovalScope string

// The approval scopes.
const (
	ApprovalScopeOnce    ApprovalScope = "once"
	ApprovalScopeSession ApprovalScope = "session"
)

// AllowApproval allows the call. An empty Scope is "once".
type AllowApproval struct {
	Scope ApprovalScope
}

// DenyApproval denies the call, with an optional reason the model reads.
type DenyApproval struct {
	Reason *string
}

func (AllowApproval) approvalResponse()    {}
func (DenyApproval) approvalResponse()     {}
func (KeepCallbackOpen) approvalResponse() {}

// Decision is "allow".
func (AllowApproval) Decision() string { return "allow" }

// Decision is "deny".
func (DenyApproval) Decision() string { return "deny" }

// Validate refuses a scope other than "once" or "session".
func (a AllowApproval) Validate() error {
	if a.Scope != "" && a.Scope != ApprovalScopeOnce && a.Scope != ApprovalScopeSession {
		return sdkErrorf("AllowApproval scope must be 'once' or 'session', not %s", pyfmt.Repr(string(a.Scope)))
	}
	return nil
}

// Validate refuses a blank reason.
func (d DenyApproval) Validate() error {
	if d.Reason != nil && strings.TrimSpace(*d.Reason) == "" {
		return NewSdkError("A deny reason must not be blank; leave it out to deny without one.")
	}
	return nil
}

// MarshalJSON writes {"decision": "allow", "scope": ...}.
func (a AllowApproval) MarshalJSON() ([]byte, error) {
	scope := a.Scope
	if scope == "" {
		scope = ApprovalScopeOnce
	}
	return json.Marshal(struct {
		Decision string        `json:"decision"`
		Scope    ApprovalScope `json:"scope"`
	}{"allow", scope})
}

// MarshalJSON writes {"decision": "deny", "reason": ...}.
func (d DenyApproval) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Decision string  `json:"decision"`
		Reason   *string `json:"reason,omitempty"`
	}{"deny", d.Reason})
}

// DecodeApprovalAnswer reads an approval answer by its "decision".
func DecodeApprovalAnswer(data []byte) (ApprovalAnswer, error) {
	var answer struct {
		Decision string        `json:"decision"`
		Scope    ApprovalScope `json:"scope"`
		Reason   *string       `json:"reason"`
	}
	if err := json.Unmarshal(data, &answer); err != nil {
		return nil, err
	}
	switch answer.Decision {
	case "allow":
		allow := AllowApproval{Scope: answer.Scope}
		return allow, allow.Validate()
	case "deny":
		deny := DenyApproval{Reason: answer.Reason}
		return deny, deny.Validate()
	}
	return nil, sdkErrorf("approval decision must be 'allow' or 'deny', not %s", pyfmt.Repr(answer.Decision))
}

// ApprovalToolKind is where an approved tool comes from: "builtin", "client", "mcp", "connector" or "plugin".
type ApprovalToolKind string

// The approval tool kinds.
const (
	ApprovalToolBuiltin   ApprovalToolKind = "builtin"
	ApprovalToolClient    ApprovalToolKind = "client"
	ApprovalToolMCP       ApprovalToolKind = "mcp"
	ApprovalToolConnector ApprovalToolKind = "connector"
	ApprovalToolPlugin    ApprovalToolKind = "plugin"
)

// ApprovalTool is the tool an approval asks about.
type ApprovalTool struct {
	// ID is the tool's stable ID, such as "client.refund".
	ID   string           `json:"id"`
	Name string           `json:"name"`
	Kind ApprovalToolKind `json:"kind"`
	// Description, InputSchema and OutputSchema are as the tool declares them, when known.
	Description  *string         `json:"description,omitempty"`
	InputSchema  json.RawMessage `json:"input_schema,omitempty"`
	OutputSchema json.RawMessage `json:"output_schema,omitempty"`
	// Definition is the declaration of the agent's own tool: a Tool, or a *ToolDefinition for another tool.
	Definition  any             `json:"-"`
	Annotations ToolAnnotations `json:"annotations"`
}

// ApprovalRequest is what an approval asks: may the agent call this tool with this input?
type ApprovalRequest struct {
	Tool ApprovalTool `json:"tool"`
	// Hook is the hook that asked, or nil when the permission policy did.
	Hook  *string         `json:"hook,omitempty"`
	Title string          `json:"title"`
	Input json.RawMessage `json:"input,omitempty"`
}

// ApprovalCallbackContext is the context an approval handler gets.
type ApprovalCallbackContext struct {
	CallbackContext
	callbackID string
}

// NewApprovalCallbackContext returns the context of an approval handler, for the runtime.
func NewApprovalCallbackContext(session CallbackSession, callbackID string) *ApprovalCallbackContext {
	return &ApprovalCallbackContext{CallbackContext: *NewCallbackContext(session, nil), callbackID: callbackID}
}

// CallbackID is the ID of the approval.
func (c *ApprovalCallbackContext) CallbackID() string { return c.callbackID }

// ApprovalHandler answers each approval of a session and its subagents with AllowApproval or DenyApproval, or
// leaves it open with KeepCallbackOpen. Returning an error makes the waiting call return it.
type ApprovalHandler func(ctx context.Context, cc *ApprovalCallbackContext, request ApprovalRequest) (ApprovalResponse, error)

// SignInSource is what a sign-in connects: "connector" or "mcp".
type SignInSource string

// The sign-in sources.
const (
	SignInSourceConnector SignInSource = "connector"
	SignInSourceMCP       SignInSource = "mcp"
)

// SignInMode is "connect" for a first sign-in and "reconnect" for an expired one.
type SignInMode string

// The sign-in modes.
const (
	SignInConnect   SignInMode = "connect"
	SignInReconnect SignInMode = "reconnect"
)

// SignInRequest is one source a sign-in asks the user to connect.
type SignInRequest struct {
	Source SignInSource `json:"source"`
	ID     string       `json:"id"`
	Name   string       `json:"name"`
	// Mode is empty for "connect".
	Mode SignInMode `json:"mode,omitempty"`
}

// SignInAnswer names each source the user connected or denied.
type SignInAnswer struct {
	Connected []string `json:"connected"`
	Denied    []string `json:"denied"`
}

// NewSignInAnswer returns an answer, or an error when a source is in both lists.
func NewSignInAnswer(connected, denied []string) (SignInAnswer, error) {
	var both []string
	for _, id := range connected {
		if slices.Contains(denied, id) && !slices.Contains(both, id) {
			both = append(both, id)
		}
	}
	if len(both) > 0 {
		slices.Sort(both)
		return SignInAnswer{}, sdkErrorf("A sign-in answer has each source in one list at most, not %s in both",
			pyfmt.ListRepr(both))
	}
	return SignInAnswer{Connected: slices.Clone(connected), Denied: slices.Clone(denied)}, nil
}

// CheckAnswers checks that answer names each source the sign-in asks for, and no other.
func (a SignInAnswer) CheckAnswers(callbackID string, requests []SignInRequest) error {
	asked := make([]string, 0, len(requests))
	for _, request := range requests {
		if !slices.Contains(asked, request.ID) {
			asked = append(asked, request.ID)
		}
	}
	slices.Sort(asked)
	var unknown, leftOut []string
	for _, id := range append(slices.Clone(a.Connected), a.Denied...) {
		if !slices.Contains(asked, id) && !slices.Contains(unknown, id) {
			unknown = append(unknown, id)
		}
	}
	for _, id := range asked {
		if !slices.Contains(a.Connected, id) && !slices.Contains(a.Denied, id) {
			leftOut = append(leftOut, id)
		}
	}
	slices.Sort(unknown)
	if len(unknown) > 0 {
		return sdkErrorf("Sign-in %s asks for %s: the answer names %s, which it does not ask for",
			callbackID, pyfmt.ListRepr(asked), pyfmt.ListRepr(unknown))
	}
	if len(leftOut) > 0 {
		return sdkErrorf("Sign-in %s asks for %s: the answer leaves out %s; name each source in connected or denied",
			callbackID, pyfmt.ListRepr(asked), pyfmt.ListRepr(leftOut))
	}
	return nil
}

// SignInResponse is what a sign-in handler returns: SignInAnswer or KeepCallbackOpen.
type SignInResponse interface{ signInResponse() }

func (SignInAnswer) signInResponse()     {}
func (KeepCallbackOpen) signInResponse() {}

// SignInHandler answers each connector sign-in of a session and its subagents.
type SignInHandler func(ctx context.Context, signIn OpenSignIn) (SignInResponse, error)

// ClientToolCall is a call of a client tool, which the caller answers.
type ClientToolCall struct {
	// Name is the tool's ID, such as "client.lookup".
	Name      string                     `json:"name"`
	Arguments map[string]json.RawMessage `json:"arguments"`
}

// ClientToolHandler answers a client tool call that no ClientToolAnswer covers. It returns the tool's result, a
// ToolResult, or KeepCallbackOpen.
type ClientToolHandler func(ctx context.Context, call ClientToolCall) (any, error)

// ClientToolAnswers answers the client tool calls of a session: each answer covers its tool, and Default the
// others.
type ClientToolAnswers struct {
	answers map[string]ClientToolAnswer
	order   []string
	deflt   ClientToolHandler
}

// NewClientToolAnswers returns the answers; defaultHandler may be nil. Two answers to the same tool are refused.
func NewClientToolAnswers(defaultHandler ClientToolHandler, answers ...ClientToolAnswer) (*ClientToolAnswers, error) {
	byID := make(map[string]ClientToolAnswer, len(answers))
	order := make([]string, 0, len(answers))
	for _, answer := range answers {
		if answer.tool == nil {
			return nil, NewSdkError("ClientToolAnswers takes the answers that <tool>.Answer(function) returns, got an empty answer")
		}
		id := answer.tool.ToolID()
		if _, ok := byID[id]; ok {
			return nil, sdkErrorf("ClientToolAnswers answers %s twice", pyfmt.Repr(id))
		}
		byID[id] = answer
		order = append(order, id)
	}
	return &ClientToolAnswers{answers: byID, order: order, deflt: defaultHandler}, nil
}

// Answer returns the answer to the tool with ID toolID.
func (c *ClientToolAnswers) Answer(toolID string) (ClientToolAnswer, bool) {
	answer, ok := c.answers[toolID]
	return answer, ok
}

// ToolIDs are the IDs of the answered tools, in the order given.
func (c *ClientToolAnswers) ToolIDs() []string { return slices.Clone(c.order) }

// Default is the handler of the other calls, or nil.
func (c *ClientToolAnswers) Default() ClientToolHandler { return c.deflt }

// String names the answered tools, as the Python repr.
func (c *ClientToolAnswers) String() string {
	return fmt.Sprintf("ClientToolAnswers(%s, default=%v)", strings.Join(c.order, ", "), c.deflt != nil)
}
