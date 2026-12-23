package sessionworkflow

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// This file mirrors Python mistralai.vibe_agents.session_workflow.{inbound, session_inbounds, session_outbounds}:
// the wire of a Session's inbounds and outbounds, and the events and clicks the controller delivers to them.

// The bounds of an inbound id and a dedup key (Python inbound.py).
const (
	InboundIDMaxLength              = 255
	InboundDedupKeyMaxLength        = 512
	InboundRoutingKeyMaxLength      = 512
	SessionInboundFormMaxBytes      = 8 * 1024
	SessionStartInboundsMaxBytes    = 64 * 1024
	SessionInboundsChainIDMaxLength = 255
	SessionInboundsVersionMax       = 2_147_483_647
)

var (
	// InboundIDPattern is the shape of an agent inbound id (Python INBOUND_ID_PATTERN).
	InboundIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:-]*$`)
	// SessionInboundIDPattern also takes the SDK's default "<type>#<hash>" (Python SESSION_INBOUND_ID_PATTERN).
	SessionInboundIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:#-]*$`)
	controlCharacters       = regexp.MustCompile(`[\x00-\x1f\x7f]`)
)

// CheckInboundDedupKey refuses a blank dedup key or one with a control character (Python _refuse_blank_or_control).
func CheckInboundDedupKey(value string) error {
	if strings.TrimSpace(value) == "" {
		return errValue("must not be blank")
	}
	if controlCharacters.MatchString(value) {
		return errValue("must not contain a control character, such as NUL or a newline")
	}
	return nil
}

// InboundSessionStart marks a Session the router started for an inbound event (Python InboundSessionStart).
type InboundSessionStart struct {
	InboundID  string  `json:"inbound_id"`
	RoutingKey *string `json:"routing_key,omitempty"`
	DedupKey   *string `json:"dedup_key,omitempty"`
}

// InboundEventDelivery is the input of the deliver_inbound_event Update (Python InboundEventDelivery).
type InboundEventDelivery struct {
	InboundID string         `json:"inbound_id"`
	EventType *string        `json:"event_type,omitempty"`
	DedupKey  string         `json:"dedup_key"`
	Body      map[string]any `json:"body"`
}

// Validate refuses an inbound id or a dedup key out of shape.
func (d InboundEventDelivery) Validate() error {
	if d.InboundID == "" || len(d.InboundID) > InboundIDMaxLength {
		return errValue("inbound_id must be 1 to 255 characters")
	}
	if len(d.DedupKey) == 0 || len(d.DedupKey) > InboundDedupKeyMaxLength {
		return errValue("dedup_key must be 1 to 512 characters")
	}
	return CheckInboundDedupKey(d.DedupKey)
}

// InboundEventKey is the key a Session deduplicates inbound events by: a digest of (inbound_id, dedup_key)
// (Python inbound_event_key).
func InboundEventKey(inboundID, dedupKey string) string {
	canonical, _ := json.Marshal([]string{inboundID, dedupKey})
	sum := sha256.Sum256(canonical)
	return hex.EncodeToString(sum[:])[:32]
}

// DuplicateIDsError says why channels with these ids cannot be given together, or "" (Python duplicate_ids_error).
func DuplicateIDsError(noun string, ids []string) string {
	counts := map[string]int{}
	for _, id := range ids {
		counts[id]++
	}
	var duplicates []string
	for id, count := range counts {
		if count > 1 {
			duplicates = append(duplicates, id)
		}
	}
	if len(duplicates) == 0 {
		return ""
	}
	slices.Sort(duplicates)
	quoted := make([]string, len(duplicates))
	for i, id := range duplicates {
		quoted[i] = fmt.Sprintf("%q", id)
	}
	return fmt.Sprintf("channels declare the %s ids %s more than once; give each %s its own id", noun,
		strings.Join(quoted, ", "), noun)
}

// DuplicateInboundIDsError is DuplicateIDsError for inbounds (Python duplicate_inbound_ids_error).
func DuplicateInboundIDsError(ids []string) string { return DuplicateIDsError("inbound", ids) }

// The controller procedures a Session Workflow sends its inbounds and outbounds with (Python *_PROCEDURE).
const (
	PutSessionInboundsProcedure        = "put_session_inbounds"
	PutSessionOutboundsProcedure       = "put_session_outbounds"
	PutCallbackRouteProcedure          = "put_callback_route"
	CloseCallbackRouteProcedure        = "close_callback_route"
	ReadSessionHistoryProcedure        = "read_session_history"
	ReadUserOrgTierProcedure           = "read_user_org_tier"
	VerifyChildSessionProcedure        = "verify_child_session"
	WakeSessionEventsProcedure         = "wake_session_events"
	WakeSessionEventsAtRunEndProcedure = "wake_session_events_at_run_end"
)

// The refusal codes of the controller (Python ChannelRefusalCode).
const (
	RefusalChannelsDisabled  = "channels_disabled"
	RefusalChildSession      = "child_session"
	RefusalSharedWorker      = "shared_worker"
	RefusalBuiltinAgent      = "builtin_agent"
	RefusalUserIdentity      = "user_identity"
	RefusalEncryptedSession  = "encrypted_session"
	RefusalNoTriggerCreator  = "no_trigger_creator"
	RefusalWebhookUnusable   = "webhook_unusable"
	RefusalSessionCap        = "session_cap"
	RefusalAgentCap          = "agent_cap"
	RefusalRateLimited       = "rate_limited"
	RefusalSessionEnded      = "session_ended"
	RefusalWorkerUnsupported = "worker_unsupported"
	RefusalTooLarge          = "too_large"
	RefusalNonDefaultVersion = "non_default_version"
	RefusalRouteTaken        = "route_taken"
)

// The refusal codes of the Session Workflow itself (Python WorkflowChannelRefusalCode).
const (
	RefusalUnknownClass     = "unknown_class"
	RefusalInvalidMatch     = "invalid_match"
	RefusalRuleNotSession   = "rule_not_session"
	RefusalIDConflict       = "id_conflict"
	RefusalDeclaredID       = "declared_id"
	RefusalSessionEnding    = "session_ending"
	RefusalNoControlPlane   = "no_control_plane"
	RefusalUnavailable      = "unavailable"
	RefusalUnsupported      = "unsupported"
	RefusalTooManyOutbounds = "too_many_outbounds"
)

// ChannelRefusal says why the controller or the Session refused a change to its inbounds or outbounds (Python
// ChannelRefusal).
type ChannelRefusal struct {
	Code       string  `json:"code"`
	Message    string  `json:"message"`
	InboundID  *string `json:"inbound_id,omitempty"`
	OutboundID *string `json:"outbound_id,omitempty"`
}

// ClassWorkerForm is the shape every class worker form shares (Python ClassWorkerForm): a class, as a key of the
// worker's registry, and its fields. Untrusted: the worker finds the class in its registry only.
type ClassWorkerForm struct {
	Kind      string         `json:"kind"`
	ClassPath string         `json:"class_path"`
	Fields    map[string]any `json:"fields"`
}

// ClassInbound is the worker form of an inbound (Python ClassInbound).
type ClassInbound = ClassWorkerForm

// ClassOutbound is the worker form of an outbound (Python ClassOutbound).
type ClassOutbound = ClassWorkerForm

// SessionScopedRuleInput is the rule of a Session's own inbound: every event goes to the Session that holds it
// (Python SessionScopedRuleInput).
type SessionScopedRuleInput struct {
	Rule string `json:"rule"`
}

// SessionInboundInput is one inbound of a Session as the controller keeps it (Python SessionInboundInput).
type SessionInboundInput struct {
	ID        string                 `json:"id"`
	WebhookID string                 `json:"webhook_id"`
	Match     string                 `json:"match"`
	Session   SessionScopedRuleInput `json:"session"`
}

// Validate refuses an id out of shape or a duplicate, as the controller does.
func (i SessionInboundInput) Validate() error {
	if i.ID == "" || len(i.ID) > InboundIDMaxLength || !SessionInboundIDPattern.MatchString(i.ID) {
		return errValue("id must be 1 to 255 characters of [A-Za-z0-9_.:#-], starting with a letter or a digit")
	}
	return nil
}

// SessionInboundPutEntry is an entry of a put_session_inbounds request (Python SessionInboundPutEntry).
type SessionInboundPutEntry struct {
	SessionInboundInput
	Form map[string]any `json:"form,omitempty"`
}

// StoredSessionInbound is one inbound of a Session as its Workflow keeps it (Python StoredSessionInbound).
type StoredSessionInbound struct {
	Inbound ClassInbound        `json:"inbound"`
	Entry   SessionInboundInput `json:"entry"`
}

// SessionWorkflowChannels is the channels of a Session Workflow's start input (Python SessionWorkflowChannels).
type SessionWorkflowChannels struct {
	Inbounds  []ClassInbound   `json:"inbounds"`
	Outbounds []map[string]any `json:"outbounds,omitempty"`
}

// NoSessionChannels reports whether a start's channels give no inbound and keep the agent's outbounds (Python
// no_session_channels).
func NoSessionChannels(channels *SessionWorkflowChannels) bool {
	return channels == nil || (len(channels.Inbounds) == 0 && channels.Outbounds == nil)
}

// PutSessionInboundsRequest is the put_session_inbounds procedure's request (Python PutSessionInboundsRequest).
type PutSessionInboundsRequest struct {
	SessionID      string                   `json:"session_id"`
	ChainID        string                   `json:"chain_id"`
	Version        int                      `json:"version"`
	Inbounds       []SessionInboundPutEntry `json:"inbounds"`
	OriginReleased bool                     `json:"origin_released"`
}

// Validate refuses a duplicate inbound id (Python PutSessionInboundsRequest's field validator).
func (r PutSessionInboundsRequest) Validate() error {
	ids := make([]string, len(r.Inbounds))
	for i, entry := range r.Inbounds {
		ids[i] = entry.ID
	}
	if problem := DuplicateInboundIDsError(ids); problem != "" {
		return errValue(problem)
	}
	return nil
}

// The outcomes of a put (Python PutSessionInboundsOutcome / PutSessionOutboundsOutcome).
const (
	PutOutcomeAccepted = "accepted"
	PutOutcomeRefused  = "refused"
	PutOutcomeStale    = "stale"
)

// PutSessionInboundsResult is the put_session_inbounds procedure's answer (Python PutSessionInboundsResult).
type PutSessionInboundsResult struct {
	Outcome        string          `json:"outcome"`
	Refusal        *ChannelRefusal `json:"refusal,omitempty"`
	CurrentVersion *int            `json:"current_version,omitempty"`
}

// RemoveSessionInboundInput is the input of the remove_session_inbound Update (Python RemoveSessionInboundInput).
type RemoveSessionInboundInput struct {
	InboundID string `json:"inbound_id"`
}

// AddSessionInboundResult is the result of the add_session_inbound Update (Python AddSessionInboundResult).
type AddSessionInboundResult struct {
	InboundID *string         `json:"inbound_id,omitempty"`
	Refusal   *ChannelRefusal `json:"refusal,omitempty"`
}

// RemoveSessionInboundResult is the result of the remove_session_inbound Update (Python RemoveSessionInboundResult).
type RemoveSessionInboundResult struct {
	Removed *bool           `json:"removed,omitempty"`
	Refusal *ChannelRefusal `json:"refusal,omitempty"`
}

// The bounds of the outbounds (Python session_outbounds.py).
const (
	SessionOutboundsMax           = 10
	OutboundIDMaxLength           = InboundIDMaxLength
	SessionOutboundFormMaxBytes   = 8 * 1024
	SessionStartOutboundsMaxBytes = 64 * 1024
	SessionOriginMaxBytes         = 8 * 1024
	CallbackRouteKeyMaxLength     = InboundRoutingKeyMaxLength
	CallbackCardStateMaxBytes     = 4 * 1024
)

// SessionOutboundsError says why a put of outbounds_count own outbounds and these declared ids is refused, or ""
// (Python session_outbounds_error).
func SessionOutboundsError(outboundsCount int, declaredIDs []string) string {
	if outboundsCount > 0 && declaredIDs == nil {
		return "a session with outbounds of its own must set declared_outbound_ids: the ids of the agent's declared " +
			"outbounds it still holds, [] for none"
	}
	if outboundsCount+len(declaredIDs) > SessionOutboundsMax {
		return fmt.Sprintf("a session holds at most %d outbounds, the agent's included", SessionOutboundsMax)
	}
	return ""
}

// InteractiveInput is the interactive entry of an outbound whose class sets interactive (Python InteractiveInput).
type InteractiveInput struct {
	WebhookID string `json:"webhook_id"`
	Match     string `json:"match"`
	Key       string `json:"key"`
}

// PutSessionOutboundsRequest is the put_session_outbounds procedure's request (Python PutSessionOutboundsRequest).
type PutSessionOutboundsRequest struct {
	SessionID           string          `json:"session_id"`
	ChainID             string          `json:"chain_id"`
	Version             int             `json:"version"`
	Outbounds           []ClassOutbound `json:"outbounds"`
	DeclaredOutboundIDs []string        `json:"declared_outbound_ids,omitempty"`
	Origin              map[string]any  `json:"origin,omitempty"`
}

// Validate refuses a duplicate declared id or more outbounds than a Session holds (Python
// PutSessionOutboundsRequest's validators).
func (r PutSessionOutboundsRequest) Validate() error {
	if problem := DuplicateIDsError("outbound", r.DeclaredOutboundIDs); problem != "" {
		return errValue(problem)
	}
	if problem := SessionOutboundsError(len(r.Outbounds), r.DeclaredOutboundIDs); problem != "" {
		return errValue(problem)
	}
	return nil
}

// PutSessionOutboundsResult is the put_session_outbounds procedure's answer (Python PutSessionOutboundsResult).
type PutSessionOutboundsResult struct {
	Outcome        string          `json:"outcome"`
	Refusal        *ChannelRefusal `json:"refusal,omitempty"`
	CurrentVersion *int            `json:"current_version,omitempty"`
}

// The outcomes of a put_callback_route (Python PutCallbackRouteOutcome).
const (
	RouteOutcomeAccepted = "accepted"
	RouteOutcomeRefused  = "refused"
	RouteOutcomeClosed   = "closed"
)

// PutCallbackRouteRequest is the put_callback_route procedure's request (Python PutCallbackRouteRequest).
type PutCallbackRouteRequest struct {
	SessionID   string           `json:"session_id"`
	Interactive InteractiveInput `json:"interactive"`
	RouteKey    string           `json:"route_key"`
	CallbackID  string           `json:"callback_id"`
	OutboundID  string           `json:"outbound_id"`
}

// PutCallbackRouteResult is the put_callback_route procedure's answer (Python PutCallbackRouteResult).
type PutCallbackRouteResult struct {
	Outcome string          `json:"outcome"`
	Refusal *ChannelRefusal `json:"refusal,omitempty"`
}

// CloseCallbackRouteRequest is the close_callback_route procedure's request (Python CloseCallbackRouteRequest).
type CloseCallbackRouteRequest struct {
	SessionID  string `json:"session_id"`
	CallbackID string `json:"callback_id"`
}

// CloseCallbackRouteResult is the close_callback_route procedure's answer (Python CloseCallbackRouteResult).
type CloseCallbackRouteResult struct {
	Closed int `json:"closed"`
}

// CallbackEventDelivery is the input of the deliver_callback_event Update (Python CallbackEventDelivery).
type CallbackEventDelivery struct {
	CallbackID string         `json:"callback_id"`
	OutboundID string         `json:"outbound_id"`
	EventType  *string        `json:"event_type,omitempty"`
	DedupKey   string         `json:"dedup_key"`
	Body       map[string]any `json:"body"`
}

// AddSessionOutboundResult is the result of the add_session_outbound Update (Python AddSessionOutboundResult).
type AddSessionOutboundResult struct {
	OutboundID *string         `json:"outbound_id,omitempty"`
	Refusal    *ChannelRefusal `json:"refusal,omitempty"`
}

// RemoveSessionOutboundInput is the input of the remove_session_outbound Update (Python RemoveSessionOutboundInput).
type RemoveSessionOutboundInput struct {
	OutboundID string `json:"outbound_id"`
}

// RemoveSessionOutboundResult is the result of the remove_session_outbound Update (Python RemoveSessionOutboundResult).
type RemoveSessionOutboundResult struct {
	Removed *bool           `json:"removed,omitempty"`
	Refusal *ChannelRefusal `json:"refusal,omitempty"`
}

// SetSessionOutboundsInput is the input of the set_session_outbounds Update (Python SetSessionOutboundsInput).
type SetSessionOutboundsInput struct {
	Outbounds []ClassOutbound `json:"outbounds"`
}

// SetSessionOutboundsResult is the result of the set_session_outbounds Update (Python SetSessionOutboundsResult).
type SetSessionOutboundsResult struct {
	OutboundIDs []string        `json:"outbound_ids,omitempty"`
	Refusal     *ChannelRefusal `json:"refusal,omitempty"`
}

// SessionOutboundListing is one outbound of the Session as the list_session_outbounds query gives it (Python
// SessionOutboundListing).
type SessionOutboundListing struct {
	OutboundID string         `json:"outbound_id"`
	Outbound   map[string]any `json:"outbound"`
}

// ReadSessionHistoryRequest is the read_session_history procedure's request (Python ReadSessionHistoryRequest).
type ReadSessionHistoryRequest struct {
	SessionID string `json:"session_id"`
}

// ContinuationEntry is a stored history entry as a revived run reads it (Python ContinuationEntry).
type ContinuationEntry struct {
	Annotations map[string]any `json:"annotations"`
}

// SessionHistoryChannels is what the controller stores of a Session's channels (Python SessionHistoryChannels).
type SessionHistoryChannels struct {
	Inbounds            []map[string]any `json:"inbounds"`
	Outbounds           []map[string]any `json:"outbounds"`
	DeclaredOutboundIDs []string         `json:"declared_outbound_ids,omitempty"`
	Origin              map[string]any   `json:"origin,omitempty"`
}

// ReadSessionHistoryResult is the read_session_history procedure's answer (Python ReadSessionHistoryResult).
type ReadSessionHistoryResult struct {
	Messages            []map[string]any        `json:"messages"`
	ContinuationEntries []ContinuationEntry     `json:"continuation_entries"`
	DroppedEntryCount   int                     `json:"dropped_entry_count"`
	Channels            *SessionHistoryChannels `json:"channels,omitempty"`
}

// VerifyChildSessionRequest is the verify_child_session procedure's request (Python VerifyChildSessionRequest).
type VerifyChildSessionRequest struct {
	SessionID       string `json:"session_id"`
	RootSessionID   string `json:"root_session_id"`
	ParentSessionID string `json:"parent_session_id"`
	AgentPath       string `json:"agent_path"`
}

// The verdicts of a child verification (Python ChildSessionVerdict).
const (
	ChildVerdictOK       = "ok"
	ChildVerdictNoRow    = "no_row"
	ChildVerdictMismatch = "mismatch"
)

// VerifyChildSessionResult is the verify_child_session procedure's answer (Python VerifyChildSessionResult).
type VerifyChildSessionResult struct {
	Verdict string `json:"verdict"`
}

// WakeSessionEventsRequest is the wake_session_events procedure's request (Python WakeSessionEventsRequest).
type WakeSessionEventsRequest struct {
	SessionID string `json:"session_id"`
	TurnID    string `json:"turn_id"`
}

// WakeSessionEventsAtRunEndRequest is the wake_session_events_at_run_end procedure's request (Python
// WakeSessionEventsAtRunEndRequest).
type WakeSessionEventsAtRunEndRequest struct {
	SessionID string `json:"session_id"`
}

// ReadUserOrgTierRequest is the read_user_org_tier procedure's request (Python ReadUserOrgTierRequest).
type ReadUserOrgTierRequest struct {
	SessionID string `json:"session_id"`
}

// ReadUserOrgTierResult is the read_user_org_tier procedure's answer (Python ReadUserOrgTierResult).
type ReadUserOrgTierResult struct {
	OrgTier *string `json:"org_tier,omitempty"`
}
