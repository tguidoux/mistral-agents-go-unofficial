package agents

import (
	"encoding/json"
	"slices"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// ChannelsDeclaration is what Agent(channels=) takes: the inbounds and outbounds an agent declares. The
// experimental.channels.Channels type implements it; agents names it by interface so that the channels package can
// keep using agents' error and record types.
type ChannelsDeclaration interface {
	// InboundInputs compiles the declared inbounds as the registration sends them, refusing a session's own rule
	// and a duplicate id.
	InboundInputs() ([]InboundInput, error)
	// OutboundForms builds each declared outbound's worker form, so a class the worker cannot rebuild, or a form too
	// large, fails where the outbounds are declared.
	OutboundForms() ([]OutboundForm, error)
	// InteractiveOutboundIDs is the ids of the declared outbounds whose cards take clicks.
	InteractiveOutboundIDs() ([]string, error)
	// InboundCount is how many inbounds the agent declares.
	InboundCount() int
	// OutboundCount is how many outbounds the agent declares.
	OutboundCount() int
	// InboundForms compiles the inbounds a session starts with, each a session's own inbound of a registered class.
	InboundForms() ([]InboundForm, error)
	// InstructionsFor is the standing instructions every session of the agent named agentName starts with, by key.
	InstructionsFor(agentName string) map[string]string
}

// InboundInput is the registration entry of one declared inbound.
type InboundInput struct {
	ID        string          `json:"id"`
	WebhookID string          `json:"webhook_id"`
	Match     string          `json:"match"`
	Session   json.RawMessage `json:"session"`
}

// OutboundForm is what a session stores of an outbound: its class path and fields.
type OutboundForm struct {
	ClassPath string                     `json:"class_path"`
	Fields    map[string]json.RawMessage `json:"fields"`
}

// The channels= argument of Agent (Python vibe_agents.sdk.authoring.agent.Agent channels=): the events the agent
// receives from webhooks, as experimental.channels.Channels(inbounds=[...]). agents serve and agents deploy register
// the inbounds; the platform then starts or continues a session for each event, as the agent's service account, and
// the inbound's handler turns the event into a prompt or drops it. An agent run in-process receives no event, but
// for the sessions of a channels testing hub.

// WithChannels sets the agent's channels. Experimental: a minor release may change it.
func WithChannels(declared ChannelsDeclaration) Option {
	return func(c *agentConfig) error {
		if declared == nil {
			return NewSdkError("Agent channels= takes an experimental.channels.Channels, not None")
		}
		c.agent.declaredChannels = declared
		return nil
	}
}

// Channels is the channels the agent declares (Python Agent._channels), or nil.
func (a *Agent) Channels() ChannelsDeclaration { return a.declaredChannels }

// userIdentityRemedy is what to do for an agent that acts as the session's user (Python _USER_IDENTITY_REMEDY).
const userIdentityRemedy = "Give each connector run_as='deployment', in the agent and its subagents, name the " +
	"connectors and skills you need instead of all_connectors() and all_registry_skills(), and drop the features " +
	"that need a user."

// userIdentityFeatures is what in this agent tree borrows the session user's identity, named as the author wrote it
// (Python contracts.user_identity_features). Empty when nothing does.
func (a *Agent) userIdentityFeatures() []string {
	var features []string
	if a.hasHarness {
		if connectorsActForUser(a.connectors, a.connectorDiscovery) {
			features = append(features, "connectors with run_as='auto' or all_connectors()")
		}
		if a.skillDiscovery != nil {
			features = append(features, "all_registry_skills()")
		}
		if a.fileUploads {
			features = append(features, "Agent(file_uploads=True)")
		}
		if toolsActForUser(a.tools) {
			features = append(features, "a tool that calls Mistral as the session user, such as "+
				"experimental.pattern.tool.analyze_image")
		}
		if sandboxBorrowsUser(a.sandbox) {
			features = append(features, "a sandbox GitHub, Mistral API or Sandbox Proxy admin binding")
		}
		if blokhus, ok := a.sandbox.(*BlokhusSandbox); ok && len(blokhus.Volumes) > 0 {
			features = append(features, "an experimental.BlokhusSandbox with volumes")
		}
	}
	pending := slices.Clone(a.subagents)
	for len(pending) > 0 {
		layer := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		connectors, _ := layer.Connectors()
		if connectorsActForUser(connectors, layer.connectorDiscovery) {
			features = append(features, "a subagent's connectors with run_as='auto' or all_connectors()")
			break
		}
		tools, _ := layer.Tools()
		if toolsActForUser(tools) {
			features = append(features, "a subagent's tool that calls Mistral as the session user")
			break
		}
		children, _ := layer.Subagents()
		pending = append(pending, children...)
	}
	return features
}

// connectorsActForUser reports whether the connectors act as the session user: discovery does, and so does a
// non-empty list whose every slot is run_as='auto' (Python _connectors_act_for_user).
func connectorsActForUser(connectors []*Connector, discovery *AllConnectors) bool {
	if discovery != nil {
		return true
	}
	if len(connectors) == 0 {
		return false
	}
	for _, connector := range connectors {
		if connector.RunAs != ConnectorRunAsAuto {
			return false
		}
	}
	return true
}

// toolsActForUser reports whether a Mistral-owned tool among tools calls Mistral as the session user (Python
// _tools_act_for_user). Go marks such a tool with ActsForUser.
func toolsActForUser(tools []Tool) bool {
	for _, tool := range tools {
		if marker, ok := tool.(interface{ ActsForUser() bool }); ok && marker.ActsForUser() {
			return true
		}
	}
	return false
}

// sandboxBorrowsUser reports whether the sandbox's header bindings borrow the session user's identity: a GitHub,
// Mistral API or Sandbox Proxy admin binding on any sandbox, or any HeaderBinding on a MistralSandbox.
func sandboxBorrowsUser(sandbox Sandbox) bool {
	_, mistral := sandbox.(*MistralSandbox)
	for _, binding := range sandbox.HeaderBindings() {
		switch binding.(type) {
		case GitHubBinding, MistralApiBinding, WorkspaceHeaderBindings:
			return true
		case *GitHubBinding, *MistralApiBinding, *WorkspaceHeaderBindings:
			return true
		case HeaderBinding, *HeaderBinding:
			if mistral {
				return true
			}
		}
	}
	return false
}

// checkChannels runs the checks Agent() makes of channels= (Python _check_agent_inbounds, _check_agent_outbounds,
// refuse_inbounds_for_user_identity and refuse_interactive_outbounds_for_user_identity).
func (a *Agent) checkChannels() error {
	declared := a.declaredChannels
	if declared == nil {
		return nil
	}
	warnExperimental("channels=")
	if declared.InboundCount() > 0 {
		// Refuse a session's own rule in an agent's inbounds, and compile them, so a duplicate id fails here.
		if _, err := declared.InboundInputs(); err != nil {
			return err
		}
		if features := a.userIdentityFeatures(); len(features) > 0 {
			return sdkErrorf("Agent %s declares inbounds, but it acts as the session's user through %s, and a session "+
				"an inbound starts runs as the agent's service account, with no user. %s", pyfmt.Repr(a.name),
				joinFeatures(features), userIdentityRemedy)
		}
	}
	if declared.OutboundCount() > 0 {
		// Build each outbound's worker form, so a class the worker cannot rebuild, or a form too large, fails here.
		if _, err := declared.OutboundForms(); err != nil {
			return NewSdkError(err.Error())
		}
		interactive, err := declared.InteractiveOutboundIDs()
		if err != nil {
			return NewSdkError(err.Error())
		}
		for i, id := range interactive {
			interactive[i] = pyfmt.Repr(id)
		}
		if len(interactive) > 0 {
			if features := a.userIdentityFeatures(); len(features) > 0 {
				return sdkErrorf("Agent %s declares the interactive outbound(s) %s, but it acts as the session's user "+
					"through %s: anyone who sees their cards could approve a tool that runs with that user's "+
					"credentials. Declare outbounds without interactive, or: %s", pyfmt.Repr(a.name),
					joinQuoted(interactive), joinFeatures(features), userIdentityRemedy)
			}
		}
		// Outbounds are declared and checked, but no runtime sends a session's events to them yet.
		return NewOutboundUnsupportedError("Outbounds are not supported yet: this SDK checks them, but does not send a " +
			"session's events to them. Declare the agent without outbounds for now.")
	}
	return nil
}

func joinFeatures(features []string) string {
	out := ""
	for i, feature := range features {
		if i > 0 {
			out += "; "
		}
		out += feature
	}
	return out
}

func joinQuoted(values []string) string {
	out := ""
	for i, value := range values {
		if i > 0 {
			out += ", "
		}
		out += value
	}
	return out
}

// OutboundUnsupportedError is the OutboundError of code "unsupported" Agent(channels=outbounds) raises: this SDK
// checks the outbounds, but does not send a session's events to them yet. It is an agents error and a ToolError,
// as every ChannelError is.
type OutboundUnsupportedError struct {
	AgentsError
	// Code is the channel error code, "unsupported".
	Code string
}

// NewOutboundUnsupportedError returns the OutboundError of code "unsupported" with message.
func NewOutboundUnsupportedError(message string) *OutboundUnsupportedError {
	return &OutboundUnsupportedError{AgentsError: AgentsError{Message: message}, Code: "unsupported"}
}

// Unwrap lets errors.As find the ToolError a ChannelError also is.
func (e *OutboundUnsupportedError) Unwrap() error { return &ToolError{Message: e.Message} }

// Is reports whether target is the agents base error or a ToolError.
func (e *OutboundUnsupportedError) Is(target error) bool {
	_, isTool := target.(*ToolError)
	return target == ErrAgents || isTool
}

// SessionChannels is the channels a session starts with: the inbounds it holds from its start, as if a tool had
// added each (Python Agent.start_session(channels=...)). Each inbound's rule must be ThisSession. A local session
// gets their events only when it is a session of the agent of a channels testing hub. Outbounds are refused as
// unsupported: a session cannot start with outbounds of its own yet.
type SessionChannels struct {
	// Forms are the inbounds as the start carries them, each a session's own inbound of a registered class.
	Forms []InboundForm
}

// InboundForm is what a session stores of one of its own inbounds.
type InboundForm struct {
	ClassPath string                     `json:"class_path"`
	Fields    map[string]json.RawMessage `json:"fields"`
}

// WithSessionChannels starts the session holding the inbounds of declared (Python start_session(channels=...)).
// Experimental.
func WithSessionChannels(declared ChannelsDeclaration) RunOption {
	return func(c *runConfig) { c.sessionChannels = declared }
}

// SessionChannelsOf compiles the channels a session starts with, or nil for none. It is what a host applies to the
// session it starts; the local runtime holds them only for a testing hub's sessions.
func SessionChannelsOf(declared ChannelsDeclaration) (*SessionChannels, error) {
	if declared == nil {
		return nil, nil
	}
	warnExperimental("channels=")
	if declared.OutboundCount() > 0 {
		return nil, NewOutboundUnsupportedError("A session cannot start with outbounds of its own yet.")
	}
	forms, err := declared.InboundForms()
	if err != nil {
		return nil, err
	}
	out := &SessionChannels{Forms: make([]InboundForm, 0, len(forms))}
	for _, form := range forms {
		out.Forms = append(out.Forms, InboundForm(form))
	}
	return out, nil
}
