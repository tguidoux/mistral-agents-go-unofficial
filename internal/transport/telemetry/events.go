// Package telemetry is the SDK's datalake telemetry (Python mistralai.vibe_agents.sdk.transport.telemetry and
// datalake): the events a local or deployed Session reports, and how they leave the process.
//
// An event goes to the OTLP log exporter at DATALAKE_OTEL_EXPORTER_OTLP_ENDPOINT when that is set, and otherwise
// as a structured log line marked track=true, which the host's log pipeline ships to the datalake. A worker that
// holds a Mistral bearer token can also post events to the Agents API's /v1/datalake/events route. Delivery is
// always best effort: a lost event is never retried, and nothing here may fail a Session.
package telemetry

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/tguidoux/mistralai-agents-go/agents"
)

// The event names (Python _TelemetryEventName).
const (
	EventSessionStarted        = "agents.session_started"
	EventAgentRegistrationDone = "agents.agent_registration.done"
	EventCompletionDone        = "agents.completion.done"
	EventTurnDone              = "agents.turn.done"
	EventCompactionDone        = "agents.compaction.done"
	EventInboundEventDone      = "agents.inbound_event.done"
)

// The delivery settings (Python telemetry.py's constants).
const (
	// DatalakeEventsPath is the Agents API route events are posted to.
	DatalakeEventsPath = "/v1/datalake/events"
	// DeliveryTimeout bounds one post.
	DeliveryTimeout = 5 * time.Second
	// RegistrationFailureDeliveryTimeout bounds the post of a failed registration: the CLI exits right after it.
	RegistrationFailureDeliveryTimeout = 2 * time.Second
	// MaxQueuedUsageEvents is how many usage events may wait; past it, a further event is dropped.
	MaxQueuedUsageEvents = 256
	// UsageDeliveryConsumers is how many goroutines send queued usage events over the shared client.
	UsageDeliveryConsumers = 4
	// UsageDrainTimeout bounds the drain when the last worker stops.
	UsageDrainTimeout = 5 * time.Second
)

// The environment variables (Python datalake.py and config.TelemetrySettings).
const (
	// OTLPExporterEndpointEnv is the OTLP exporter's endpoint; empty sends events as log lines.
	OTLPExporterEndpointEnv = "DATALAKE_OTEL_EXPORTER_OTLP_ENDPOINT"
	// OTLPExporterProtocolEnv is "http" or "grpc"; the default, "grpc", needs an exporter this SDK does not ship,
	// so the events then stay log lines, as in Python.
	OTLPExporterProtocolEnv = "DATALAKE_OTEL_EXPORTER_OTLP_PROTOCOL"
	// OTLPLogLevelEnv is the level events are exported at.
	OTLPLogLevelEnv = "DATALAKE_OTEL_LOG_LEVEL"
	// ConsoleTeeEnv also writes exported events as log lines, without track.
	ConsoleTeeEnv = "DATALAKE_CONSOLE_TEE"
	// EnabledEnv turns every SDK telemetry off; tests and CI set it.
	EnabledEnv = "AGENTS_SDK_TELEMETRY_ENABLED"
	// ServerURLEnv is the root the datalake route is posted to; empty for the Mistral API root.
	ServerURLEnv = "AGENTS_SDK_TELEMETRY_SERVER_URL"
)

// CompletionStatus is how a model attempt or a Turn ended (Python CompletionStatus).
type CompletionStatus = string

// The completion statuses.
const (
	StatusSuccess   CompletionStatus = "success"
	StatusError     CompletionStatus = "error"
	StatusCancelled CompletionStatus = "cancelled"
)

// InboundEventResult is what became of one inbound event (Python InboundEventResult).
type InboundEventResult = string

// The inbound event results.
const (
	InboundHandled       InboundEventResult = "handled"
	InboundDropped       InboundEventResult = "dropped"
	InboundEventRefused  InboundEventResult = "event_refused"
	InboundPromptRefused InboundEventResult = "prompt_refused"
	InboundStateTooLarge InboundEventResult = "state_too_large"
	InboundTimeout       InboundEventResult = "timeout"
	InboundHandlerError  InboundEventResult = "handler_error"
)

// RegistrationErrorType is the category of a failed agent registration (Python RegistrationErrorType).
type RegistrationErrorType = string

// The registration error types.
const (
	RegistrationConflict       RegistrationErrorType = "conflict"
	RegistrationInvalidRequest RegistrationErrorType = "invalid_request"
	RegistrationServerError    RegistrationErrorType = "server_error"
	RegistrationHTTPError      RegistrationErrorType = "http_error"
	RegistrationNetworkError   RegistrationErrorType = "network_error"
	RegistrationUnknownError   RegistrationErrorType = "unknown_error"
)

// WorkerHosting says who operates the worker (Python WorkerHosting).
type WorkerHosting = string

// The worker hostings.
const (
	HostingSelfHosted WorkerHosting = "self_hosted"
	HostingManaged    WorkerHosting = "managed"
)

// Event is one datalake event: a name, its properties and the envelope ids (Python _TelemetryEvent). A property
// is a string, a bool or an integer.
type Event struct {
	Name          string
	Properties    map[string]any
	CorrelationID string
	CustomerID    string
	WorkspaceID   string
	UserID        string
}

// payload is the wire form of an event posted to the datalake route (Python _DatalakeEventPayload).
type payload struct {
	Event         string         `json:"event"`
	Properties    map[string]any `json:"properties"`
	CorrelationID string         `json:"correlation_id,omitempty"`
}

// wirePayload is the event as the datalake route takes it: the customer id joins the properties (Python _post).
func (e Event) wirePayload() payload {
	properties := make(map[string]any, len(e.Properties)+1)
	for key, value := range e.Properties {
		properties[key] = value
	}
	if e.CustomerID != "" {
		properties["customer_id"] = e.CustomerID
	}
	return payload{Event: e.Name, Properties: properties, CorrelationID: e.CorrelationID}
}

// SessionStarted is the event of a local Session that opened (Python _TelemetryEvent.session_started).
func SessionStarted(sessionID, agentName string) Event {
	return Event{Name: EventSessionStarted, Properties: map[string]any{"session_id": sessionID, "agent_name": agentName,
		"session_mode": "local", "sdk_version": agents.Version}}
}

// CompletionDone is one model attempt of a deployed Session and the tokens it consumed (Python CompletionDone).
//
// It is the source of truth for per-Session token usage, but not for billing: the tokens are what the harness
// measured, and a lost or dropped event is never retried.
type CompletionDone struct {
	SessionID        string
	ParentSessionID  string
	AgentID          string
	TurnID           string
	ActionID         string
	Model            string
	Provider         string
	Purpose          string
	CallType         string
	Status           CompletionStatus
	ErrorType        string
	DurationMs       int64
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	ReasoningTokens  int64
	// TotalTokens is 0 when the provider reported no total; readers sum the parts instead of trusting a guess.
	TotalTokens   int64
	CorrelationID string
	CustomerID    string
	WorkspaceID   string
	UserID        string
}

// Event turns the completion into its datalake event (Python CompletionDone.to_event).
func (c CompletionDone) Event() Event {
	properties := map[string]any{"session_id": c.SessionID, "action_id": c.ActionID, "model": c.Model,
		"provider": c.Provider, "purpose": c.Purpose, "call_type": c.CallType, "status": c.Status,
		"duration_ms": c.DurationMs, "input_tokens": c.InputTokens, "output_tokens": c.OutputTokens,
		"cache_read_tokens": c.CacheReadTokens, "cache_write_tokens": c.CacheWriteTokens,
		"reasoning_tokens": c.ReasoningTokens, "sdk_version": agents.Version}
	putOptional(properties, "parent_session_id", c.ParentSessionID)
	putOptional(properties, "agent_id", c.AgentID)
	putOptional(properties, "turn_id", c.TurnID)
	putOptional(properties, "error_type", c.ErrorType)
	if c.TotalTokens > 0 {
		properties["total_tokens"] = c.TotalTokens
	}
	return Event{Name: EventCompletionDone, Properties: properties, CorrelationID: c.CorrelationID,
		CustomerID: c.CustomerID, WorkspaceID: c.WorkspaceID, UserID: c.UserID}
}

// TelemetrySessionScope is the deployed Session an event from its Workflow code is about, its agent and the caller
// it runs for (Python TelemetrySessionScope).
type TelemetrySessionScope struct {
	SessionID       string
	ParentSessionID string
	RootSessionID   string
	AgentID         string
	AgentName       string
	ApplicationID   string
	CustomerID      string
	WorkspaceID     string
	UserID          string
}

// Event is the event with this Session's properties and envelope ids; a property that is empty is left out
// (Python TelemetrySessionScope.event).
func (s TelemetrySessionScope) Event(name string, properties map[string]any, correlationID string) Event {
	scoped := map[string]any{"session_id": s.SessionID, "agent_name": s.AgentName, "sdk_version": agents.Version}
	putOptional(scoped, "parent_session_id", s.ParentSessionID)
	putOptional(scoped, "root_session_id", s.RootSessionID)
	putOptional(scoped, "agent_id", s.AgentID)
	putOptional(scoped, "application_id", s.ApplicationID)
	for key, value := range properties {
		scoped[key] = value
	}
	return Event{Name: name, Properties: scoped, CorrelationID: correlationID, CustomerID: s.CustomerID,
		WorkspaceID: s.WorkspaceID, UserID: s.UserID}
}

// TurnDone is one Turn of a deployed Session and how long it was active, from admission to its committed end
// (Python TurnDone). One event per Turn, also when it spans a Continue-As-New; readers deduplicate on
// (session_id, turn_id).
type TurnDone struct {
	Scope                  TelemetrySessionScope
	TurnID                 string
	Status                 CompletionStatus
	Cause                  string
	Code                   string
	DurationMs             int64
	TurnStartedTimestampMs int64
	// SessionBootstrapMs is set only on the Turn a Session was started with; -1 leaves it out.
	SessionBootstrapMs int64
	CorrelationID      string
}

// Event turns the Turn into its datalake event (Python TurnDone.to_event).
func (t TurnDone) Event() Event {
	properties := map[string]any{"turn_id": t.TurnID, "status": t.Status, "cause": t.Cause, "duration_ms": t.DurationMs,
		"turn_started_timestamp_ms": t.TurnStartedTimestampMs}
	if t.SessionBootstrapMs >= 0 {
		properties["session_bootstrap_ms"] = t.SessionBootstrapMs
	}
	putOptional(properties, "code", t.Code)
	return t.Scope.Event(EventTurnDone, properties, t.CorrelationID)
}

// CompactionDone is one automatic compaction of a deployed Session's context (Python CompactionDone).
type CompactionDone struct {
	Scope               TelemetrySessionScope
	TurnID              string
	CompactionID        string
	Status              CompletionStatus
	Code                string
	Reason              string
	CompactionThreshold int
}

// Event turns the compaction into its datalake event. Its correlation id is derived from the Session and the
// compaction on a namespace of its own, so a retried Workflow task that reports it again sends the same key
// (Python CompactionDone.to_event).
func (c CompactionDone) Event() Event {
	properties := map[string]any{"turn_id": c.TurnID, "compaction_id": c.CompactionID, "status": c.Status,
		"compaction_threshold": c.CompactionThreshold}
	putOptional(properties, "code", c.Code)
	putOptional(properties, "reason", c.Reason)
	return c.Scope.Event(EventCompactionDone, properties, CompactionCorrelationID(c.Scope.SessionID, c.CompactionID))
}

// CompactionCorrelationID is the correlation id of a compaction event: a digest of the Session and the compaction.
func CompactionCorrelationID(sessionID, compactionID string) string {
	sum := sha256.Sum256([]byte(compactionNamespace + "\x00" + sessionID + "/" + compactionID))
	return hex.EncodeToString(sum[:16])
}

// compactionNamespace stands for Python's uuid5 namespace "mistral.ai/agents/compaction-done/v1".
const compactionNamespace = "mistral.ai/agents/compaction-done/v1"

// InboundEventDone is what became of one event of the agent's inbounds that a Session handled (Python
// InboundEventDone). It never carries the event's body, kind, dedup key, the prompt or the handler's error.
type InboundEventDone struct {
	SessionID     string
	AgentID       string
	AgentName     string
	ApplicationID string
	InboundID     string
	// InboundEventID is the digest the Session dedups the event by: the dedup key itself is never sent.
	InboundEventID  string
	IsSessionOpener bool
	Result          InboundEventResult
	TurnID          string
	CorrelationID   string
	CustomerID      string
	WorkspaceID     string
	UserID          string
}

// Event turns the inbound event into its datalake event (Python InboundEventDone.to_event).
func (i InboundEventDone) Event() Event {
	outcome, errorType := inboundEventOutcome(i.Result)
	status := StatusSuccess
	if errorType != "" {
		status = StatusError
	}
	properties := map[string]any{"session_id": i.SessionID, "agent_name": i.AgentName, "inbound_id": i.InboundID,
		"inbound_event_id": i.InboundEventID, "is_session_opener": i.IsSessionOpener, "outcome": outcome,
		"status": status, "sdk_version": agents.Version}
	putOptional(properties, "agent_id", i.AgentID)
	putOptional(properties, "application_id", i.ApplicationID)
	putOptional(properties, "error_type", errorType)
	putOptional(properties, "turn_id", i.TurnID)
	return Event{Name: EventInboundEventDone, Properties: properties, CorrelationID: i.CorrelationID,
		CustomerID: i.CustomerID, WorkspaceID: i.WorkspaceID, UserID: i.UserID}
}

// inboundEventOutcome maps a result onto its outcome and, for an error, its error type (Python
// _inbound_event_outcome).
func inboundEventOutcome(result InboundEventResult) (string, string) {
	switch result {
	case InboundHandled, InboundDropped:
		return result, ""
	case InboundEventRefused, InboundPromptRefused, InboundStateTooLarge:
		return "refused", result
	case InboundTimeout, InboundHandlerError:
		return "failed", result
	}
	return "failed", result
}

// AgentRegistrationFailed is the event of an `agents serve` or `agents deploy` that could not register the agent
// (Python agent_registration_failed). Only the outcome category and the HTTP status are sent, never the control
// plane's message.
func AgentRegistrationFailed(err error, agentName, workflowName string, hosting WorkerHosting) (Event, bool) {
	errorType, status := registrationErrorType(err)
	if errorType == "" {
		// The event would be sent with the key the control plane just rejected.
		return Event{}, false
	}
	properties := map[string]any{"status": StatusError, "error_type": errorType, "worker_hosting": hosting,
		"agent_name": agentName, "workflow_name": workflowName, "sdk_version": agents.Version}
	if status != 0 {
		properties["http_status_code"] = status
	}
	return Event{Name: EventAgentRegistrationDone, Properties: properties}, true
}

// APIStatusError is an error that carries the HTTP status of a refused answer, as the Agents API client's does.
type APIStatusError interface {
	error
	StatusCode() int
}

// registrationErrorType classifies a registration failure (Python _registration_error_type).
func registrationErrorType(err error) (RegistrationErrorType, int) {
	var status APIStatusError
	if errors.As(err, &status) {
		code := status.StatusCode()
		switch {
		case code == http.StatusUnauthorized:
			return "", code
		case code == http.StatusConflict:
			return RegistrationConflict, code
		case code == http.StatusBadRequest || code == http.StatusUnprocessableEntity:
			return RegistrationInvalidRequest, code
		case code >= http.StatusInternalServerError:
			return RegistrationServerError, code
		}
		return RegistrationHTTPError, code
	}
	var network *url.Error
	if errors.As(err, &network) {
		return RegistrationNetworkError, 0
	}
	return RegistrationUnknownError, 0
}

func putOptional(properties map[string]any, key, value string) {
	if value != "" {
		properties[key] = value
	}
}

// Enabled reports whether this process may send SDK telemetry at all (Python telemetry_enabled). It reads
// AGENTS_SDK_TELEMETRY_ENABLED; unset, or "1", "true", "yes" or "on", sends it.
func Enabled() bool { return EnabledIn(os.Getenv) }

// EnabledIn is Enabled on a given environment reader.
func EnabledIn(getenv func(string) string) bool {
	return !isFalse(getenv(EnabledEnv))
}

// ServerURL is the root the datalake route is posted to: AGENTS_SDK_TELEMETRY_SERVER_URL, else the Mistral API
// root (Python TelemetrySettings.telemetry_server_url).
func ServerURL() string { return ServerURLIn(os.Getenv) }

// ServerURLIn is ServerURL on a given environment reader.
func ServerURLIn(getenv func(string) string) string {
	if value := strings.TrimSpace(getenv(ServerURLEnv)); value != "" {
		return strings.TrimRight(value, "/")
	}
	return mistralAPIRoot(getenv)
}

func isFalse(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "0", "false", "no", "off":
		return true
	}
	return false
}

func isTrue(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
}

// mistralAPIRoot is the Mistral API root (Python config.mistral_api_root): MISTRAL_API_URL, else the public API.
func mistralAPIRoot(getenv func(string) string) string {
	for _, name := range []string{"MISTRAL_API_URL", "MISTRAL_SERVER_URL"} {
		if value := strings.TrimSpace(getenv(name)); value != "" {
			return strings.TrimRight(value, "/")
		}
	}
	return "https://api.mistral.ai"
}

// The log line's keys, kept apart so the sinks agree on them.
const (
	logKeyTrack         = "track"
	logKeyProperties    = "properties"
	logKeyCorrelationID = "correlation_id"
	logKeyWorkspaceID   = "workspace_id"
	logKeyUserID        = "user_id"
	logKeyCustomerID    = "customer_id"
)

// logLine is the structured log line of an event (Python datalake._export's log branch): track, the properties
// and the envelope ids.
func logLine(event Event) []any {
	properties := make(map[string]any, len(event.Properties)+1)
	for key, value := range event.Properties {
		properties[key] = value
	}
	if event.CustomerID != "" {
		properties[logKeyCustomerID] = event.CustomerID
	}
	line := []any{logKeyTrack, true, logKeyProperties, properties}
	if event.CorrelationID != "" {
		line = append(line, logKeyCorrelationID, event.CorrelationID)
	}
	if event.WorkspaceID != "" {
		line = append(line, logKeyWorkspaceID, event.WorkspaceID)
	}
	if event.UserID != "" {
		line = append(line, logKeyUserID, event.UserID)
	}
	return line
}
