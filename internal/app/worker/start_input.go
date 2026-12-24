package worker

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/agentsinternal"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// This file mirrors Python mistralai.vibe_agents.sdk.app.worker.start_input and session_settings: what a Session
// Workflow takes from its start input, how it refuses one, and the agent a Session tree's settings run.
//
// Anyone allowed to start the Workflow writes the whole start input. Reading it is one step that either returns
// what the Session runs with or refuses the input. A refusal answers its caller with a failure code; the reason
// stays in the worker's log and only as fixed text, never as values the caller wrote.

// StartInputRefusal is a start input the worker refuses, with a fixed reason that never quotes the input (Python
// StartInputRefusal).
type StartInputRefusal struct {
	Message string
	Code    string
}

func (e *StartInputRefusal) Error() string { return e.Message }
func (e *StartInputRefusal) Unwrap() error { return ErrWorker }

// StartInput is what a Session runs with, once its start input is accepted (Python StartInput).
type StartInput struct {
	// Config is the agent configuration the Session runs, with the start input's customization applied.
	Config *harness.AgentConfig
	// Child reports whether the Session is a subagent's.
	Child bool
	// SessionV1 reports whether the Session speaks the Session v1 protocol.
	SessionV1 bool
	// SubagentPolicy is the Session tree's policy, or nil when the Session runs no subagents.
	SubagentPolicy *sessionworkflow.SubagentPolicy
	// SessionInputs are what the Session's tools and hooks read, by input ID, with an empty value for each
	// optional input the start left out.
	SessionInputs map[string]json.RawMessage
}

// ReadStartInput accepts the start input against the worker's own agent, or returns a *StartInputRefusal
// (Python read_start_input). bound says whether the worker holds a Session control plane, which only a worker
// that serves subagents does.
func ReadStartInput(params sessionworkflow.SessionWorkflowStartInput, agent *agents.Agent, bound bool) (*StartInput, error) {
	if len(params.EncryptedSessionInputs) > 0 || len(params.EncryptedAdditionalInstructions) > 0 {
		// Sealed start values need an encrypted Session, which this worker does not open: anywhere else they
		// would run unread.
		return nil, &StartInputRefusal{Message: "Sealed start values need an encrypted Session",
			Code: sessionworkflow.FailureStartInputInvalid}
	}
	child := params.ChildSession != nil
	policy := sessionSubagentPolicy(params, agent, bound)
	if child && (policy == nil || !bound) {
		return nil, &StartInputRefusal{Message: "Child Session requires the configured Session-control-plane binding",
			Code: sessionworkflow.FailureStartInputInvalid}
	}
	sessionV1 := IsSessionV1(params)
	if !sessionV1 && (policy != nil || child) {
		// Legacy Task Protocol history has no shape for agent context messages.
		return nil, &StartInputRefusal{Message: "Subagents run only on Session v1; a legacy-protocol Session cannot run them",
			Code: sessionworkflow.FailureStartInputInvalid}
	}
	customized, err := customizedAgent(agent, params.Agent)
	if err != nil {
		// The agent refused a setting, such as a model override its completion provider cannot take.
		return nil, &StartInputRefusal{Message: "This agent does not support a model or reasoning_effort override for its completion provider",
			Code: sessionworkflow.FailureModelOverrideUnsupported}
	}
	config, err := CompileAgent(customized)
	if err != nil {
		return nil, &StartInputRefusal{Message: "The start input's agent settings do not apply to this agent",
			Code: sessionworkflow.FailureStartInputInvalid}
	}
	if params.Agent != nil {
		config.Instructions = params.Agent.ApplyToInstructions(config.Instructions)
	}
	// Checked before the Session opens: a Session missing a declared input can never run (Python
	// _bind_declared_session_inputs).
	inputs, err := bindSessionInputs(customized, params.SessionInputs)
	if err != nil {
		return nil, &StartInputRefusal{Message: err.Error(), Code: sessionworkflow.FailureSessionInputsUnresolved}
	}
	return &StartInput{Config: config, Child: child, SessionV1: sessionV1, SubagentPolicy: policy,
		SessionInputs: inputs}, nil
}

// bindSessionInputs checks the start's inputs against the agent's declarations and returns what its tools and
// hooks read.
func bindSessionInputs(agent *agents.Agent, values map[string]any) (map[string]json.RawMessage, error) {
	inputs := make(map[string]json.RawMessage, len(values))
	for inputID, value := range values {
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, err
		}
		inputs[inputID] = encoded
	}
	return agentsinternal.BindSessionInputs(agent, inputs)
}

// IsSessionV1 reports whether the Session speaks the Session v1 protocol (Python is_session_v1). It is fixed at
// creation and carried across Continue-As-New, so the shape never changes mid-Session.
func IsSessionV1(params sessionworkflow.SessionWorkflowStartInput) bool {
	return params.SessionProtocol != nil && *params.SessionProtocol == "session_v1"
}

// customizedAgent is the agent with the start input's customization applied (Python
// with_session_agent_customization): the model, reasoning effort, instructions, limits and timeouts a Session
// may change. A customization that names nothing returns the agent as it is.
func customizedAgent(agent *agents.Agent, customization *sessionworkflow.SessionAgentCustomization) (*agents.Agent, error) {
	if customization == nil || agent == nil {
		return agent, nil
	}
	var opts []agents.Option

	if customization.ReasoningEffort != nil {
		opts = append(opts, agents.WithReasoningEffort(agents.ReasoningEffort(*customization.ReasoningEffort)))
	}
	if customization.Instructions != nil {
		opts = append(opts, agents.WithInstructions(*customization.Instructions))
	}
	if customization.MaxIterations != nil {
		opts = append(opts, agents.WithMaxIterations(*customization.MaxIterations))
	}
	if customization.Temperature != nil {
		opts = append(opts, agents.WithTemperature(*customization.Temperature))
	}
	if customization.FirstOutputTimeoutSeconds != nil {
		opts = append(opts, agents.WithFirstOutputTimeout(*customization.FirstOutputTimeoutSeconds))
	}
	if customization.AutoCompactThreshold != nil {
		opts = append(opts, agents.WithAutoCompactThreshold(*customization.AutoCompactThreshold))
	}
	if customization.Model != nil && *customization.Model != agent.Model() {
		// The model is not an option: it is what the agent is built around, so a Session that changes it
		// rebuilds the agent on that model.
		rebuilt, err := agent.WithModel(*customization.Model, opts...)
		return rebuilt, err
	}
	if len(opts) == 0 {
		return agent, nil
	}
	return agent.With(opts...)
}

// sessionSubagentPolicy is the Session's subagent policy: its start input's, else the agent's own (Python
// session_subagent_policy). Without a Session control plane the Session runs without subagents.
func sessionSubagentPolicy(params sessionworkflow.SessionWorkflowStartInput, agent *agents.Agent, bound bool) *sessionworkflow.SubagentPolicy {
	if !bound {
		return nil
	}
	if params.SubagentPolicy != nil {
		policy := *params.SubagentPolicy
		return &policy
	}
	if agent == nil || agent.SubagentPolicy() == nil {
		return nil
	}
	own := *agent.SubagentPolicy()
	return &sessionworkflow.SubagentPolicy{ConcurrentChildTurnLimit: own.ConcurrentChildTurnLimit,
		MaxDepth: own.MaxDepth, IdleMessageStarts: string(own.IdleMessageStarts)}
}

// RejectStartInput is the answer to a refused start input: a failure code, with the reason for the worker's log
// (Python reject_start_input). The log never quotes the input's values: only a StartInputRefusal's fixed message
// is written.
func RejectStartInput(params sessionworkflow.SessionWorkflowStartInput, err error) (string, string) {
	var refusal *StartInputRefusal
	if errors.As(err, &refusal) {
		return refusal.Code, fmt.Sprintf("session_start_input_rejected session_id=%s reason=%q", params.SessionID, refusal.Message)
	}
	return sessionworkflow.FailureStartInputInvalid, fmt.Sprintf("session_start_input_rejected session_id=%s", params.SessionID)
}
