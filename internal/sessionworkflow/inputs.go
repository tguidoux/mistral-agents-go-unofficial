package sessionworkflow

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// This file mirrors Python mistralai.vibe_agents.session_workflow.{inputs, outputs, toolsets, providers,
// command_ids, identity, correlation}: the start input of a Session Workflow, its output, and the helpers around
// them.

// errValue is the error of a refused wire value (Python ValueError).
var errValue = func(message string) error { return &ValueError{Message: message} }

// ValueError is a refused wire value (Python ValueError).
type ValueError struct{ Message string }

func (e *ValueError) Error() string { return e.Message }

// The limits of the start input (Python inputs.py).
const (
	SessionAdditionalInstructionsMaxLength = 8000
	DefaultConcurrentChildTurnLimit        = 10
	DefaultMaxSubagentDepth                = 2
	ConnectorIDPlaceholder                 = "{connector_id}"
)

// ToolsetInput names a toolset, such as a connector (Python ToolsetInput).
type ToolsetInput struct {
	Type string  `json:"type"`
	ID   *string `json:"id,omitempty"`
	Name *string `json:"name,omitempty"`
}

// Validate refuses a toolset with neither an id nor a name, or both (Python ToolsetInput's model validator).
func (t ToolsetInput) Validate() error {
	if t.ID == nil && t.Name == nil {
		return errValue("Toolset id or name is required.")
	}
	if t.ID != nil && t.Name != nil {
		return errValue("Toolset id and name are mutually exclusive.")
	}
	return nil
}

// ToolsetFromIDOrName reads a connector's id or name (Python ToolsetInput.from_connector_id_or_name).
func ToolsetFromIDOrName(ref string) ToolsetInput {
	if isUUID(ref) {
		return ToolsetInput{Type: "connector", ID: &ref}
	}
	return ToolsetInput{Type: "connector", Name: &ref}
}

// SessionWorkflowSubscription is one routing subscription of a Session (Python SessionWorkflowSubscription).
type SessionWorkflowSubscription struct {
	Provider   string `json:"provider"`
	RoutingKey string `json:"routing_key"`
}

// UnmarshalJSON normalizes the provider name, as Python does.
func (s *SessionWorkflowSubscription) UnmarshalJSON(data []byte) error {
	var raw struct {
		Provider   any    `json:"provider"`
		RoutingKey string `json:"routing_key"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	provider, err := NormalizeProviderName(raw.Provider)
	if err != nil {
		return err
	}
	s.Provider, s.RoutingKey = provider, raw.RoutingKey
	return nil
}

// SessionAgentCustomization is the per-session overrides of an agent's settings (Python SessionAgentCustomization).
// The fields mirror agents.SessionAgentSettingsPatch; the worker applies them to the agent's configuration.
type SessionAgentCustomization struct {
	Model                     *string        `json:"model,omitempty"`
	ReasoningEffort           *string        `json:"reasoning_effort,omitempty"`
	AdditionalInstructions    string         `json:"additional_instructions,omitempty"`
	Instructions              *string        `json:"instructions,omitempty"`
	Temperature               *float64       `json:"temperature,omitempty"`
	MaxIterations             *int           `json:"max_iterations,omitempty"`
	FirstOutputTimeoutSeconds *float64       `json:"first_output_timeout_seconds,omitempty"`
	BashTimeout               map[string]any `json:"bash_timeout,omitempty"`
	Builtins                  map[string]any `json:"builtins,omitempty"`
	Environment               map[string]any `json:"environment,omitempty"`
	AutoCompactThreshold      *int           `json:"auto_compact_threshold,omitempty"`
	Connectors                []any          `json:"connectors,omitempty"`
	Skills                    []any          `json:"skills,omitempty"`
}

// ApplyToInstructions appends the additional instructions to base (Python SessionAgentCustomization.apply_to_instructions).
func (c SessionAgentCustomization) ApplyToInstructions(base string) string {
	if c.AdditionalInstructions == "" {
		return base
	}
	if base == "" {
		return c.AdditionalInstructions
	}
	return base + "\n\n" + c.AdditionalInstructions
}

// IdleStarts is whether a stop holds the turns the agents of the tree start on their own (Python IdleStarts).
type IdleStarts struct {
	HoldAfterStop bool `json:"hold_after_stop"`
}

// SubagentPolicy limits the subagents of one session tree (Python SubagentPolicy).
type SubagentPolicy struct {
	ConcurrentChildTurnLimit int        `json:"concurrent_child_turn_limit"`
	MaxDepth                 int        `json:"max_depth"`
	IdleMessageStarts        string     `json:"idle_message_starts"`
	ExperimentalIdleStarts   IdleStarts `json:"experimental_idle_starts,omitempty"`
}

// DefaultSubagentPolicy is the policy of an agent that has subagents and none (Python's defaults).
func DefaultSubagentPolicy() SubagentPolicy {
	return SubagentPolicy{ConcurrentChildTurnLimit: DefaultConcurrentChildTurnLimit, MaxDepth: DefaultMaxSubagentDepth,
		IdleMessageStarts: "direct_children"}
}

// Validate refuses a policy below its limits (Python SubagentPolicy's field constraints).
func (p SubagentPolicy) Validate() error {
	if p.ConcurrentChildTurnLimit < 1 {
		return errValue("concurrent_child_turn_limit must be at least 1")
	}
	if p.MaxDepth < 1 {
		return errValue("max_depth must be at least 1")
	}
	if p.IdleMessageStarts != "direct_children" && p.IdleMessageStarts != "none" {
		return errValue("idle_message_starts must be 'direct_children' or 'none'")
	}
	return nil
}

// WorkflowUserMessage is a user message in a Workflow input, as untyped blocks (Python WorkflowUserMessage).
type WorkflowUserMessage struct {
	Message         []map[string]any `json:"message"`
	ContextMessages []map[string]any `json:"context_messages,omitempty"`
	Metadata        *CommandMetadata `json:"metadata,omitempty"`
}

// SessionWorkflowInitialTurn is the first user message of a Session (Python SessionWorkflowInitialTurn).
type SessionWorkflowInitialTurn struct {
	WorkflowUserMessage
	TurnID         string  `json:"turn_id"`
	MessageEntryID *string `json:"message_entry_id,omitempty"`
}

// SessionStartIntent is the caller-asserted part of a start (Python SessionStartIntent).
type SessionStartIntent struct {
	Principal                           *Principal                    `json:"principal"`
	InitialCommand                      SessionWorkflowCommand        `json:"initial_command,omitempty"`
	SessionProtocol                     *string                       `json:"session_protocol,omitempty"`
	AppContext                          map[string]any                `json:"app_context,omitempty"`
	ContinuationState                   map[string]any                `json:"continuation_state,omitempty"`
	SessionInputs                       map[string]any                `json:"session_inputs,omitempty"`
	InitialCommandWorkflowIntegrationID *string                       `json:"initial_command_workflow_integration_id,omitempty"`
	InitialSubscriptions                []SessionWorkflowSubscription `json:"initial_subscriptions,omitempty"`
	InactiveTimeoutSeconds              *float64                      `json:"inactive_timeout_seconds,omitempty"`
	Toolsets                            []ToolsetInput                `json:"toolsets,omitempty"`
	RequestedSkills                     []RequestedSkillInput         `json:"requested_skills,omitempty"`
	Agent                               *SessionAgentCustomization    `json:"agent,omitempty"`
	ContentEncrypted                    bool                          `json:"content_encrypted,omitempty"`
	EncryptedSessionInputs              map[string]any                `json:"encrypted_session_inputs,omitempty"`
	EncryptedAdditionalInstructions     map[string]any                `json:"encrypted_additional_instructions,omitempty"`
	EncryptedContinuationState          map[string]any                `json:"encrypted_continuation_state,omitempty"`
}

// SessionWorkflowStartInput is the input of a Session Workflow (Python SessionWorkflowStartInput).
type SessionWorkflowStartInput struct {
	SessionStartIntent
	SessionID             string                      `json:"session_id"`
	ApplicationID         string                      `json:"application_id"`
	ApplicationName       string                      `json:"application_name"`
	AgentID               string                      `json:"agent_id"`
	AgentName             string                      `json:"agent_name"`
	CorrelationID         *string                     `json:"correlation_id,omitempty"`
	CreatedAt             string                      `json:"created_at"`
	ChildSession          map[string]any              `json:"child_session,omitempty"`
	SubagentPolicy        *SubagentPolicy             `json:"subagent_policy,omitempty"`
	IsSessionResurrection bool                        `json:"__is_session_resurrection,omitempty"`
	SharedWorkerAgent     map[string]any              `json:"shared_worker_agent,omitempty"`
	InitialTurn           *SessionWorkflowInitialTurn `json:"initial_turn,omitempty"`
	InboundStart          *InboundSessionStart        `json:"inbound_start,omitempty"`
	Channels              *SessionWorkflowChannels    `json:"channels,omitempty"`
	StartedByAgentID      bool                        `json:"started_by_agent_id,omitempty"`
	ConnectorPageURL      *string                     `json:"connector_page_url,omitempty"`
}

// UnmarshalJSON reads the initial command through its discriminator.
func (in *SessionWorkflowStartInput) UnmarshalJSON(data []byte) error {
	type plain SessionWorkflowStartInput
	var raw struct {
		plain
		InitialCommand json.RawMessage `json:"initial_command"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*in = SessionWorkflowStartInput(raw.plain)
	if len(raw.InitialCommand) > 0 && string(raw.InitialCommand) != "null" {
		command, err := DecodeSessionWorkflowCommand(raw.InitialCommand)
		if err != nil {
			return err
		}
		in.InitialCommand = command
	}
	return nil
}

// MarshalJSON writes the initial command as it came.
func (in SessionWorkflowStartInput) MarshalJSON() ([]byte, error) {
	type plain SessionWorkflowStartInput
	return json.Marshal(struct {
		plain
		InitialCommand SessionWorkflowCommand `json:"initial_command,omitempty"`
	}{plain(in), in.InitialCommand})
}

// The termination reasons of a Session (Python TerminationReason).
const (
	TerminationCompleted = "completed"
	TerminationTimedOut  = "timed_out"
	TerminationStopped   = "stopped"
	TerminationFailed    = "failed"
)

// CanonicalTerminationReasons are the termination reasons a client knows.
var CanonicalTerminationReasons = []string{TerminationCompleted, TerminationTimedOut, TerminationStopped, TerminationFailed}

// The Session limits that can end a stopped Session (Python SessionLimitCause).
const (
	LimitLifetime = "lifetime_limit"
	LimitIdle     = "idle_limit"
)

// The failure codes of a Session (Python WorkflowFailureCode and its kinds).
const (
	FailureSandboxQuotaUnavailable      = "quota_unavailable"
	FailureSandboxCreateFailed          = "sandbox_create_failed"
	FailureSandboxDeploymentFailed      = "sandbox_deployment_failed"
	FailureSandboxCreateRefused         = "sandbox_create_refused"
	FailureSandboxAccessDenied          = "sandbox_access_denied"
	FailureSandboxQuotaExceeded         = "sandbox_quota_exceeded"
	FailureSandboxProvisioningTimedOut  = "sandbox_provisioning_timed_out"
	FailureSandboxLostDuringSetup       = "sandbox_lost_during_setup"
	FailureSandboxBorrowRefused         = "sandbox_borrow_refused"
	FailureSandboxNotLendable           = "sandbox_not_lendable"
	FailureSandboxExpired               = "sandbox_expired"
	FailureSandboxReplacementFailed     = "sandbox_replacement_failed"
	FailureSandboxLost                  = "sandbox_lost"
	FailureSandboxUnavailable           = "sandbox_unavailable"
	FailureSandboxHelperFailed          = "sandbox_helper_failed"
	FailureSandboxSetupFailed           = "sandbox_setup_failed"
	FailureSandboxSetupScriptFailed     = "sandbox_setup_script_failed"
	FailureSandboxHookFailed            = "sandbox_hook_failed"
	FailureSandboxWorkspaceSetupFailed  = "sandbox_workspace_setup_failed"
	FailureSkillProvisioningFailed      = "skill_provisioning_failed"
	FailureSandboxProxySetupFailed      = "sandbox_proxy_setup_failed"
	FailureSandboxProxyRenewalFailed    = "sandbox_proxy_renewal_failed"
	FailureGitHubAuthorizationTimedOut  = "github_authorization_timed_out"
	FailureGitHubAppInstallationMissing = "github_app_installation_missing"
	FailureVCSGitSetupFailed            = "vcs_git_setup_failed"
	FailureVCSGitProxySetupFailed       = "vcs_git_proxy_setup_failed"
	FailureVCSCloneFailed               = "vcs_clone_failed"
	FailureVCSNotConnected              = "vcs_not_connected"
	FailureVCSReconnectRequired         = "vcs_reconnect_required"
	FailureVCSGitIdentitySetupFailed    = "vcs_git_identity_setup_failed"
	FailureWorkspaceSaveFailed          = "workspace_save_failed"
	FailureWorkspaceRestoreFailed       = "workspace_restore_failed"
	FailureInitialMessageTooLarge       = "initial_message_too_large"
	FailureInitialMessageRejected       = "initial_message_rejected"
	FailureInitialTurnUnsupported       = "initial_turn_unsupported"
	FailureSessionInputsUnresolved      = "session_inputs_unresolved"
	FailureStartInputInvalid            = "start_input_invalid"
	FailureModelOverrideUnsupported     = "model_override_unsupported"
	FailureEnvironmentUnsupported       = "environment_unsupported"
	FailureEnvironmentHostBlocked       = "environment_host_blocked"
	FailureChildSessionUnverified       = "child_session_unverified"
	FailureChannelRefused               = "channel_refused"
	FailureConnectorNotFound            = "connector_not_found"
	FailureToolNameCollision            = "tool_name_collision"
	FailureCapabilityRouteUnbound       = "capability_route_unbound"
	FailureTurnFailed                   = "turn_failed"
	FailureJournalCommitFailed          = "journal_commit_failed"
	FailureSessionLimitStopFailed       = "session_limit_stop_failed"
	FailureIncompatibleContinuation     = "incompatible_continuation"
	FailureCallerUnavailable            = "caller_unavailable"
	FailureEventPublishFailed           = "event_publish_failed"
	FailureCleanupFailed                = "cleanup_failed"
	FailureSharedWorkerAgentInvalid     = "shared_worker_agent_invalid"
	FailureSharedWorkerCallerMismatch   = "shared_worker_caller_mismatch"
	FailureInternalError                = "internal_error"
)

// legacyFailureCodes maps the retired wire values to their current code (Python _LEGACY_FAILURE_CODE_WIRE_MAP).
var legacyFailureCodes = map[string]string{
	"github_clone_failed":               FailureVCSCloneFailed,
	"github_git_setup_failed":           FailureVCSGitSetupFailed,
	"github_git_proxy_setup_failed":     FailureVCSGitProxySetupFailed,
	"github_diff_apply_failed":          FailureSandboxSetupFailed,
	"vcs_diff_apply_failed":             FailureSandboxSetupFailed,
	"github_app_installation_timed_out": FailureGitHubAppInstallationMissing,
}

// workflowFailureCodes is the set of codes a Session may fail with.
var workflowFailureCodes = map[string]bool{
	FailureSandboxQuotaUnavailable: true, FailureSandboxCreateFailed: true, FailureSandboxDeploymentFailed: true,
	FailureSandboxCreateRefused: true, FailureSandboxAccessDenied: true, FailureSandboxQuotaExceeded: true,
	FailureSandboxProvisioningTimedOut: true, FailureSandboxLostDuringSetup: true, FailureSandboxBorrowRefused: true,
	FailureSandboxNotLendable: true, FailureSandboxExpired: true, FailureSandboxReplacementFailed: true,
	FailureSandboxLost: true, FailureSandboxUnavailable: true, FailureSandboxHelperFailed: true,
	FailureSandboxSetupFailed: true, FailureSandboxSetupScriptFailed: true, FailureSandboxHookFailed: true,
	FailureSandboxWorkspaceSetupFailed: true, FailureSkillProvisioningFailed: true, FailureSandboxProxySetupFailed: true,
	FailureSandboxProxyRenewalFailed: true, FailureGitHubAuthorizationTimedOut: true,
	FailureGitHubAppInstallationMissing: true, FailureVCSGitSetupFailed: true, FailureVCSGitProxySetupFailed: true,
	FailureVCSCloneFailed: true, FailureVCSNotConnected: true, FailureVCSReconnectRequired: true,
	FailureVCSGitIdentitySetupFailed: true, FailureWorkspaceSaveFailed: true, FailureWorkspaceRestoreFailed: true,
	FailureInitialMessageTooLarge: true, FailureInitialMessageRejected: true, FailureInitialTurnUnsupported: true,
	FailureSessionInputsUnresolved: true, FailureStartInputInvalid: true, FailureModelOverrideUnsupported: true,
	FailureEnvironmentUnsupported: true, FailureEnvironmentHostBlocked: true, FailureChildSessionUnverified: true,
	FailureChannelRefused: true, FailureConnectorNotFound: true, FailureToolNameCollision: true,
	FailureCapabilityRouteUnbound: true, FailureTurnFailed: true, FailureJournalCommitFailed: true,
	FailureSessionLimitStopFailed: true, FailureIncompatibleContinuation: true, FailureCallerUnavailable: true,
	FailureEventPublishFailed: true, FailureCleanupFailed: true, FailureSharedWorkerAgentInvalid: true,
	FailureSharedWorkerCallerMismatch: true, FailureInternalError: true,
}

// ParseSessionWorkflowFailureCode returns the failure code a wire value names, a retired value included (Python
// parse_session_workflow_failure_code).
func ParseSessionWorkflowFailureCode(value string) (string, error) {
	if current, ok := legacyFailureCodes[value]; ok {
		value = current
	}
	if !workflowFailureCodes[value] {
		return "", errValue("unknown session workflow failure code " + value)
	}
	return value, nil
}

// SessionWorkflowOutput is the output of a Session Workflow (Python SessionWorkflowOutput).
type SessionWorkflowOutput struct {
	FinalMessage       *string         `json:"final_message,omitempty"`
	PublicFinalMessage *string         `json:"public_final_message,omitempty"`
	FailureCode        *string         `json:"failure_code,omitempty"`
	ActionsSummary     *string         `json:"actions_summary,omitempty"`
	TerminationReason  *string         `json:"termination_reason,omitempty"`
	EndCause           *string         `json:"end_cause,omitempty"`
	StartRefusal       *ChannelRefusal `json:"start_refusal,omitempty"`
}

// UnmarshalJSON reads the failure code through ParseSessionWorkflowFailureCode.
func (o *SessionWorkflowOutput) UnmarshalJSON(data []byte) error {
	type plain SessionWorkflowOutput
	var raw struct {
		plain
		FailureCode *string `json:"failure_code"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*o = SessionWorkflowOutput(raw.plain)
	if raw.FailureCode != nil {
		code, err := ParseSessionWorkflowFailureCode(*raw.FailureCode)
		if err != nil {
			return err
		}
		o.FailureCode = &code
	}
	return nil
}

// The provider names of session routing (Python providers.py).
var ProviderNames = []string{"github", "linear", "notion", "slack"}

// ConnectorNameToProviderName maps a connector name to its provider (Python CONNECTOR_NAME_TO_PROVIDER_NAME).
var ConnectorNameToProviderName = map[string]string{
	"github_app": "github", "linear": "linear", "notion": "notion", "slack": "slack",
}

// NormalizeProviderName strips and lower-cases a provider name (Python normalize_provider_name).
func NormalizeProviderName(provider any) (string, error) {
	name, ok := provider.(string)
	if !ok {
		return "", errValue("name must be a string")
	}
	normalized := strings.ToLower(strings.TrimSpace(name))
	if normalized == "" {
		return "", errValue("name must not be empty")
	}
	return normalized, nil
}

// RequireProviderName normalizes a provider name and refuses one outside ProviderNames (Python
// require_provider_name).
func RequireProviderName(provider any) (string, error) {
	normalized, err := NormalizeProviderName(provider)
	if err != nil {
		return "", err
	}
	if !slices.Contains(ProviderNames, normalized) {
		return "", errValue(fmt.Sprintf("Unknown provider %q; valid providers: %s", provider,
			strings.Join(sortedCopy(ProviderNames), ", ")))
	}
	return normalized, nil
}

// ProviderNameForConnectorName maps a connector name to its provider (Python provider_name_for_connector_name).
func ProviderNameForConnectorName(connectorName any) (string, error) {
	normalized, err := NormalizeProviderName(connectorName)
	if err != nil {
		return "", err
	}
	provider, ok := ConnectorNameToProviderName[normalized]
	if !ok {
		names := make([]string, 0, len(ConnectorNameToProviderName))
		for name := range ConnectorNameToProviderName {
			names = append(names, name)
		}
		slices.Sort(names)
		return "", errValue(fmt.Sprintf("Unknown connector %q; known connectors: %s", connectorName,
			strings.Join(names, ", ")))
	}
	return provider, nil
}

// isUUID reports whether value is a canonical UUID.
func isUUID(value string) bool {
	if len(value) != 36 || value[8] != '-' || value[13] != '-' || value[18] != '-' || value[23] != '-' {
		return false
	}
	for i, c := range value {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			continue
		}
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// CommandID helpers (Python command_ids.py).

// MessageCommandID names the message an idempotency key sends (Python message_command_id): a UUIDv5 of the
// Session id over "message/send:<key>". The derivation is frozen: changing it would send an in-flight retry twice.
func MessageCommandID(sessionID, idempotencyKey string) string {
	return uuid5Name(sessionID, "message/send:"+idempotencyKey)
}

// InstructionsCommandID names the instructions change an idempotency key sends (Python instructions_command_id).
func InstructionsCommandID(sessionID, idempotencyKey string) string {
	return uuid5Name(sessionID, "instructions:"+idempotencyKey)
}

// SDKCommandIDNamespace is the namespace of sdk_command_id (Python _SDK_COMMAND_ID_NAMESPACE).
var SDKCommandIDNamespace = uuid5URL("mistral-agents-sdk-vibe-agents-commands")

// SDKCommandID names the command an SDK Turn or Session command sends (Python sdk_command_id).
func SDKCommandID(kind, value string) string {
	return uuid5Raw(SDKCommandIDNamespace, kind+":"+value)
}

// uuid5URL is uuid5(NAMESPACE_URL, name).
func uuid5URL(name string) string {
	return uuid5Raw("6ba7b811-9dad-11d1-80b4-00c04fd430c8", name)
}

// uuid5Name is uuid5(UUID(name), value).
func uuid5Name(name, value string) string {
	return uuid5Raw(name, value)
}

// uuid5Raw is the SHA-1 UUIDv5 of value in namespace, which is a UUID.
func uuid5Raw(namespace, value string) string {
	var space [16]byte
	if _, err := hex.Decode(space[:], []byte(strings.ReplaceAll(namespace, "-", ""))); err != nil {
		panic("uuid5: invalid namespace " + namespace)
	}
	sum := sha1.Sum(append(space[:], []byte(value)...))
	sum[6] = sum[6]&0x0f | 0x50
	sum[8] = sum[8]&0x3f | 0x80
	h := hex.EncodeToString(sum[:16])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:32]
}
