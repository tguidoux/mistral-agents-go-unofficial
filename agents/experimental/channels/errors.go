// Package channels ports vibe_agents.sdk.authoring.channels: the events an agent receives from Slack, GitHub or
// any webhook, the session each reaches, and where a session's events go. The public Python name is
// mistralai.agents.experimental.channels.
//
// An inbound says where its events come from (a webhook and a jmespath match), which session each reaches (a
// session rule) and what the session does with it (its handler). An outbound says what it shows of a session's
// events and how a click on one of its cards answers a callback. Declare them with Channels, which Agent takes
// through agents.WithChannels.
//
// Experimental: a minor release may change this package.
package channels

import (
	"fmt"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
)

// ChannelErrorCode is why a ChannelError was raised: the value of its Code (Python ChannelErrorCode). Code is a
// string: a newer control plane may send a code this list does not have yet.
type ChannelErrorCode = string

// The channel error codes.
const (
	// CodeChannelsDisabled: session-level inbounds are not enabled for this workspace.
	CodeChannelsDisabled ChannelErrorCode = "channels_disabled"
	// CodeChildSession: only a root session can have inbounds: not a subagent's session.
	CodeChildSession ChannelErrorCode = "child_session"
	// CodeSharedWorker: the agent is deployed without code of its own.
	CodeSharedWorker ChannelErrorCode = "shared_worker"
	// CodeBuiltinAgent: a built-in agent cannot have inbounds.
	CodeBuiltinAgent ChannelErrorCode = "builtin_agent"
	// CodeUserIdentity: the agent acts as the session's user.
	CodeUserIdentity ChannelErrorCode = "user_identity"
	// CodeEncryptedSession: an encrypted session cannot have inbounds or outbounds.
	CodeEncryptedSession ChannelErrorCode = "encrypted_session"
	// CodeNoTriggerCreator: the agent was served or deployed with a workspace API key.
	CodeNoTriggerCreator ChannelErrorCode = "no_trigger_creator"
	// CodeWebhookUnusable: the webhook is not a workspace-owned webhook of the agent's workspace.
	CodeWebhookUnusable ChannelErrorCode = "webhook_unusable"
	// CodeSessionCap: the session has as many inbounds as it may.
	CodeSessionCap ChannelErrorCode = "session_cap"
	// CodeAgentCap: the agent's sessions have as many inbounds as they may, all together.
	CodeAgentCap ChannelErrorCode = "agent_cap"
	// CodeRateLimited: the session changed its inbounds too often in the last minute.
	CodeRateLimited ChannelErrorCode = "rate_limited"
	// CodeSessionEnded: the session has ended.
	CodeSessionEnded ChannelErrorCode = "session_ended"
	// CodeWorkerUnsupported: the agent's worker runs an SDK too old for session-level inbounds.
	CodeWorkerUnsupported ChannelErrorCode = "worker_unsupported"
	// CodeTooLarge: the inbound or outbound, or the list a session starts with, is too large.
	CodeTooLarge ChannelErrorCode = "too_large"
	// CodeNonDefaultVersion: the session runs a non-default version of its agent.
	CodeNonDefaultVersion ChannelErrorCode = "non_default_version"
	// CodeRouteTaken: another session, or another callback of this session, holds an open card with this key.
	CodeRouteTaken ChannelErrorCode = "route_taken"
	// CodeUnknownClass: the inbound's or outbound's class is not one the agent's worker knows.
	CodeUnknownClass ChannelErrorCode = "unknown_class"
	// CodeInvalidMatch: the match, or the outbound's interactive, is not a jmespath expression that parses.
	CodeInvalidMatch ChannelErrorCode = "invalid_match"
	// CodeRuleNotSession: the inbound's session rule is not ThisSession.
	CodeRuleNotSession ChannelErrorCode = "rule_not_session"
	// CodeIDConflict: the session has another inbound, or outbound, with this ID.
	CodeIDConflict ChannelErrorCode = "id_conflict"
	// CodeDeclaredID: the agent declares an inbound, or outbound, with this ID.
	CodeDeclaredID ChannelErrorCode = "declared_id"
	// CodeTooManyOutbounds: the session would hold more outbounds than it may, the agent's included.
	CodeTooManyOutbounds ChannelErrorCode = "too_many_outbounds"
	// CodeSessionEnding: the session is ending.
	CodeSessionEnding ChannelErrorCode = "session_ending"
	// CodeNoControlPlane: the worker has no connection to the agents control plane.
	CodeNoControlPlane ChannelErrorCode = "no_control_plane"
	// CodeUnavailable: the control plane could not set up the inbound, or the outbound's card, in time.
	CodeUnavailable ChannelErrorCode = "unavailable"
	// CodeUnsupported: not supported yet, such as outbounds.
	CodeUnsupported ChannelErrorCode = "unsupported"
	// CodeNotInSession: called outside a session's tool or hook, or on a runtime that does not send a session's
	// inbound or outbound calls.
	CodeNotInSession ChannelErrorCode = "not_in_session"
)

// SessionOutboundsMax is the most outbounds a session holds, the agent's included (Python SESSION_OUTBOUNDS_MAX).
const SessionOutboundsMax = 10

var inboundMessages = map[ChannelErrorCode]string{
	CodeChannelsDisabled:  "Session-level inbounds are not enabled for this workspace.",
	CodeChildSession:      "Only a root session can add inbounds, not a subagent's session.",
	CodeSharedWorker:      "This agent is deployed without code of its own: only an agent deployed with its code can add inbounds.",
	CodeBuiltinAgent:      "A built-in agent cannot add inbounds.",
	CodeUserIdentity:      "This agent acts as the session's user, so it cannot add inbounds: an event would prompt it with that user's credentials. Use run_as='deployment' connectors.",
	CodeEncryptedSession:  "This session's content is encrypted, and an inbound's events would not be: an encrypted session cannot add inbounds.",
	CodeNoTriggerCreator:  "This agent was served or deployed with a workspace API key, so it cannot add inbounds: serve or deploy it with a user API key.",
	CodeWebhookUnusable:   "The inbound's webhook is not a workspace-owned webhook of the agent's workspace: use one of those.",
	CodeSessionCap:        "This session has as many inbounds as it may: remove one before adding another.",
	CodeAgentCap:          "This agent's sessions have as many inbounds as they may: remove one, or end a session, before adding another.",
	CodeRateLimited:       "This session changed its inbounds too often: try again in a minute.",
	CodeSessionEnded:      "The session has ended.",
	CodeWorkerUnsupported: "The agent's worker runs an SDK too old for session-level inbounds: deploy it with a newer SDK.",
	CodeTooLarge:          "The inbound is too large: give it fewer or shorter fields.",
	CodeNonDefaultVersion: "This session runs a non-default version of its agent, and inbounds belong to the version its name resolves to: add the inbound from a session of the default version.",
	CodeRouteTaken:        "Another session, or another callback, holds an open card with this key: give each callback's card its own key.",
	CodeUnknownClass:      "The inbound's class is not one the agent's worker knows: define it at module level, with a type, in a module the agent's code imports.",
	CodeInvalidMatch:      "The inbound's subscription match is not a jmespath expression that parses: quote values with channels.Literal(...).",
	CodeRuleNotSession:    "A session's own inbound takes session=channels.ThisSession(): declare an inbound that starts sessions in Agent(channels=...).",
	CodeIDConflict:        "The session has another inbound with this ID: remove it first, or give this one another id.",
	CodeDeclaredID:        "The agent declares an inbound with this ID, or one with this ID started the session: give this one another id.",
	CodeTooManyOutbounds:  fmt.Sprintf("A session holds at most %d outbounds, the agent's included: remove one before adding another.", SessionOutboundsMax),
	CodeSessionEnding:     "The session is ending: it takes no new inbound.",
	CodeNoControlPlane:    "This worker has no connection to the agents control plane: run the agent with agents serve or agents deploy.",
	CodeUnavailable:       "The inbound could not be set up in time, and was not added: try again later.",
	CodeUnsupported:       "The agents control plane is too old for session-level inbounds.",
	CodeNotInSession:      "Session-level inbounds are not available here: ctx.session.channels works only in a session's tool or hook, while the call runs, on a runtime that supports them.",
}

// The messages of the codes an outbound call shares with the inbound ones, in its own words.
var outboundMessages = map[ChannelErrorCode]string{
	CodeChannelsDisabled:  "Session-level outbounds are not enabled for this workspace.",
	CodeChildSession:      "Only a root session can change its outbounds, not a subagent's session.",
	CodeSharedWorker:      "This agent is deployed without code of its own: only an agent deployed with its code can have outbounds.",
	CodeBuiltinAgent:      "A built-in agent cannot have outbounds.",
	CodeUserIdentity:      "This agent acts as the session's user, so it cannot add an interactive outbound: anyone who sees its cards could approve a tool that runs with that user's credentials. Add one without interactive, or use run_as='deployment' connectors.",
	CodeEncryptedSession:  "This session's content is encrypted, and what an outbound posts would not be: an encrypted session cannot add outbounds.",
	CodeWebhookUnusable:   "The outbound's webhook is not a workspace-owned webhook of the agent's workspace: use one of those.",
	CodeRateLimited:       "This session changed its outbounds too often: try again in a minute.",
	CodeWorkerUnsupported: "The agent's worker runs an SDK too old for session-level outbounds: deploy it with a newer SDK.",
	CodeInvalidMatch:      "The outbound's interactive match or key is not a jmespath expression that parses: quote values with channels.Literal(...).",
	CodeUnavailable:       "The outbound's card could not be recorded in time: try again later.",
	CodeUnsupported:       "The agents control plane is too old for session-level outbounds.",
	CodeTooLarge:          "The outbound is too large: give it fewer or shorter fields.",
	CodeUnknownClass:      "The outbound's class is not one the agent's worker knows: define it at module level, with a type, in a module the agent's code imports.",
	CodeIDConflict:        "The session has another outbound with this ID: remove it first, or give this one another id.",
	CodeDeclaredID:        "The agent declares an outbound with this ID: give this one another id.",
	CodeSessionEnding:     "The session is ending: it takes no new outbound.",
	CodeNotInSession:      "Session-level outbounds are not available here: ctx.session.channels.outbounds works only in a tool or hook of its own session, while the call runs, on a runtime that supports them.",
}

// ChannelError is raised when a session could not add, list, remove or replace one of its inbounds or outbounds,
// or start with them (Python ChannelError). The SDK raises one of its two kinds: *InboundError about inbounds and
// *OutboundError about outbounds; errors.As with **ChannelError catches both. Raised in a tool, it is a ToolError:
// the model reads its message, which says what to do, whatever Agent(tool_errors=...) says.
type ChannelError struct {
	agents.AgentsError
	// Code is why: a ChannelErrorCode value, kept as a string so that a newer code is kept as is.
	Code string
	// InboundID is the ID of the inbound it is about, or "".
	InboundID string
}

// Error implements error.
func (e *ChannelError) Error() string { return e.Message }

// Unwrap lets errors.As find the ToolError a ChannelError also is.
func (e *ChannelError) Unwrap() error { return &agents.ToolError{Message: e.Message} }

// Is reports whether target is the agents base error or a ToolError.
func (e *ChannelError) Is(target error) bool {
	_, isTool := target.(*agents.ToolError)
	return target == agents.ErrAgents || isTool
}

// ToolResult is the result the model reads for the error, as a ToolError's.
func (e *ChannelError) ToolResult() (agents.ToolResult, error) {
	return agents.ToolResultError(e.Message, nil, nil)
}

// NewChannelError returns a ChannelError of code, with the code's own message when message is empty.
func NewChannelError(code, message string) *ChannelError {
	return &ChannelError{AgentsError: agents.AgentsError{Message: messageOrDefault(message, inboundMessages, code, "inbound")}}
}

// NewInboundError returns an InboundError of code (Python InboundError(code, message, inbound_id=)).
func NewInboundError(code, message string, inboundID string) *InboundError {
	return &InboundError{ChannelError: &ChannelError{AgentsError: agents.AgentsError{
		Message: messageOrDefault(message, inboundMessages, code, "inbound")}, Code: code, InboundID: inboundID}}
}

// NewOutboundError returns an OutboundError of code (Python OutboundError(code, message, outbound_id=)).
func NewOutboundError(code, message string, outboundID string) *OutboundError {
	return &OutboundError{ChannelError: &ChannelError{AgentsError: agents.AgentsError{
		Message: messageOrDefault(message, outboundMessages, code, "outbound")}, Code: code}, OutboundID: outboundID}
}

func messageOrDefault(message string, messages map[ChannelErrorCode]string, code, noun string) string {
	if message != "" {
		return message
	}
	if text, ok := messages[code]; ok {
		return text
	}
	if noun == "outbound" {
		if text, ok := inboundMessages[code]; ok {
			return text
		}
	}
	return fmt.Sprintf("The %s was refused (%s).", noun, code)
}

// InboundError is raised when a session could not add, list or remove one of its inbounds, or start with them.
type InboundError struct{ *ChannelError }

// Unwrap lets errors.As find the ChannelError.
func (e *InboundError) Unwrap() error { return e.ChannelError }

// OutboundError is raised when a session could not add, list, remove or replace its outbounds, or an agent could
// not declare them.
type OutboundError struct {
	*ChannelError
	// OutboundID is the ID of the outbound it is about, or "".
	OutboundID string
}

// Unwrap lets errors.As find the ChannelError.
func (e *OutboundError) Unwrap() error { return e.ChannelError }
