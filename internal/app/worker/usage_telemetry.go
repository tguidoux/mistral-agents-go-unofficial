package worker

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/transport/telemetry"
)

// This file mirrors Python mistralai.vibe_agents.sdk.app.worker.usage_telemetry: the per-Session model token
// usage the worker reports to the datalake, and the Studio GenAI spans of its Turns.
//
// Two paths attribute a model call's tokens to a Session: the completion request's metadata, which the gateway
// reads, and the agents.completion.done event the worker emits with the usage the harness measured, for every
// provider. Delivery runs in the background, so no datalake request sits on a Turn.

// UsageTelemetry reports a worker's Sessions to the datalake and traces them for Studio. It implements Telemetry.
type UsageTelemetry struct {
	// Tracker is the datalake sink; nil for the process's, read from the DATALAKE_* settings.
	Tracker *telemetry.Tracker
	// Poster posts events to the datalake route when no OTLP exporter is set; nil for none.
	Poster *telemetry.Poster
	// Tracer traces Turns and model calls for Studio; nil traces nothing.
	Tracer *telemetry.StudioTracer
	// Logger receives the worker's telemetry logs; nil for the default slog logger.
	Logger *slog.Logger

	mu       sync.Mutex
	delivery *telemetry.UsageDelivery
	scopes   map[string]telemetry.TelemetrySessionScope
	turns    map[string]turnTrace
	opened   map[string]time.Time
	// correlations is the correlation id of each open Session.
	correlations map[string]string
}

type turnTrace struct {
	span    telemetry.TurnSpan
	started time.Time
}

// NewUsageTelemetry returns the telemetry of a worker serving on opts. It starts the usage delivery, which
// Drain stops when the worker stops.
func NewUsageTelemetry(tracker *telemetry.Tracker, poster *telemetry.Poster, tracer *telemetry.StudioTracer) *UsageTelemetry {
	if tracker == nil {
		tracker = telemetry.NewTracker()
	}
	return &UsageTelemetry{Tracker: tracker, Poster: poster, Tracer: tracer,
		scopes: map[string]telemetry.TelemetrySessionScope{}, turns: map[string]turnTrace{},
		opened: map[string]time.Time{}, correlations: map[string]string{}}
}

// Start begins the background delivery of usage events (Python worker_usage_telemetry's entry).
func (u *UsageTelemetry) Start() {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.delivery == nil {
		u.delivery = telemetry.NewUsageDelivery(u.Tracker, u.Poster)
	}
}

// Drain sends the queued usage events for a few seconds, then drops the rest (Python drain_background_deliveries).
func (u *UsageTelemetry) Drain() {
	u.mu.Lock()
	delivery := u.delivery
	u.delivery = nil
	u.mu.Unlock()
	if delivery != nil {
		delivery.Drain()
	}
}

// ObserveModelCall is the harness's model-call observer: one agents.completion.done per model attempt.
func (u *UsageTelemetry) ObserveModelCall(call harness.ModelCall) {
	u.mu.Lock()
	scope, ok := u.scopes[call.SessionID]
	delivery := u.delivery
	u.mu.Unlock()
	if !ok || delivery == nil {
		// Not a Session this worker attributed, or nothing to send it: there is nothing to aggregate it under.
		return
	}
	event := telemetry.CompletionDone{SessionID: scope.SessionID, ParentSessionID: scope.ParentSessionID,
		AgentID: scope.AgentID, TurnID: call.TurnID, ActionID: call.ActionID, Model: call.Model, Provider: "harness",
		Purpose: call.Purpose, CallType: "stream", Status: call.Status, ErrorType: call.ErrorType,
		DurationMs: call.Duration.Milliseconds(), CorrelationID: u.correlationOf(call.SessionID), CustomerID: scope.CustomerID,
		WorkspaceID: scope.WorkspaceID, UserID: scope.UserID}
	if call.Usage != nil {
		event.InputTokens = call.Usage.InputTokens
		event.OutputTokens = call.Usage.OutputTokens
		event.CacheReadTokens = call.Usage.CacheReadTokens
		event.CacheWriteTokens = call.Usage.CacheWriteTokens
		event.ReasoningTokens = call.Usage.ReasoningTokens
	}
	delivery.Submit(event.Event())
}

// correlationOf is the correlation id the Session's events are sent with.
func (u *UsageTelemetry) correlationOf(sessionID string) string {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.correlations[sessionID]
}

// SessionOpened records the Session's scope and starts its Studio trace. driverSessionID is the id the driver
// runs the Session under, which its model calls and Turns name; sessionID is the Session's own id, the one the
// datalake aggregates under.
func (u *UsageTelemetry) SessionOpened(ctx context.Context, session SessionTelemetry) {
	publicID := session.PublicSessionID
	if publicID == "" {
		publicID = session.SessionID
	}
	scope := telemetry.TelemetrySessionScope{SessionID: publicID, AgentID: session.AgentID,
		AgentName: session.AgentName, ApplicationID: session.ApplicationID, CustomerID: customerOf(session.Principal),
		WorkspaceID: workspaceOf(session.Principal), UserID: userOf(session.Principal)}
	u.mu.Lock()
	u.scopes[session.SessionID] = scope
	u.opened[session.SessionID] = time.Now()
	u.correlations[session.SessionID] = session.CorrelationID
	u.mu.Unlock()
	_ = ctx
}

// TurnStarted starts the Turn's Studio span.
func (u *UsageTelemetry) TurnStarted(ctx context.Context, turn TurnTelemetry) {
	started := time.Now()
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.Tracer == nil {
		// No Studio tracer: the Turn is still timed, for its agents.turn.done event.
		u.turns[turnKey(turn.SessionID, turn.TurnID)] = turnTrace{started: started}
		return
	}
	_, span := u.Tracer.StartTurn(ctx, turn.SessionID, turn.TurnID, turn.AgentName)
	u.turns[turnKey(turn.SessionID, turn.TurnID)] = turnTrace{span: span, started: started}
}

// TurnFinished reports the Turn to the datalake and ends its Studio span.
func (u *UsageTelemetry) TurnFinished(ctx context.Context, turn TurnTelemetry, result TurnResult) {
	u.mu.Lock()
	scope := u.scopes[turn.SessionID]
	trace, traced := u.turns[turnKey(turn.SessionID, turn.TurnID)]
	delete(u.turns, turnKey(turn.SessionID, turn.TurnID))
	delivery := u.delivery
	opened := u.opened[turn.SessionID]
	u.mu.Unlock()
	status, cause, code := turnOutcome(result.Termination)
	if traced {
		trace.span.End(status, cause)
	}
	if delivery == nil {
		return
	}
	// The Turn a Session was started with reports how long opening the Session took; a later Turn does not.
	bootstrap := int64(-1)
	if !opened.IsZero() && !trace.started.IsZero() {
		bootstrap = trace.started.Sub(opened).Milliseconds()
		delete(u.opened, turn.SessionID)
	}
	event := telemetry.TurnDone{Scope: scope, TurnID: turn.TurnID, Status: status, Cause: cause, Code: code,
		DurationMs: time.Since(trace.started).Milliseconds(), TurnStartedTimestampMs: trace.started.UnixMilli(),
		SessionBootstrapMs: bootstrap, CorrelationID: u.correlationOf(turn.SessionID)}
	delivery.Submit(event.Event())
}

// SessionEnded ends the Session's Studio trace.
func (u *UsageTelemetry) SessionEnded(ctx context.Context, session SessionTelemetry, _ sessionworkflow.SessionWorkflowOutput) {
	u.mu.Lock()
	delete(u.scopes, session.SessionID)
	delete(u.opened, session.SessionID)
	delete(u.correlations, session.SessionID)
	u.mu.Unlock()
}

// turnOutcome maps a Turn's termination onto the event's status, cause and code (Python _turn_status, _turn_cause).
func turnOutcome(termination *harness.Termination) (string, string, string) {
	if termination == nil {
		return telemetry.StatusSuccess, "", ""
	}
	switch termination.Outcome {
	case harness.OutcomeCancelled:
		return telemetry.StatusCancelled, "cancelled", ""
	case harness.OutcomeFailed:
		cause := "internal"
		if termination.Cause != nil {
			cause = releasedTurnCause(*termination.Cause)
		}
		code := ""
		if termination.Error != nil {
			code = termination.Error.Code
		}
		return telemetry.StatusError, cause, code
	}
	return telemetry.StatusSuccess, "", ""
}

// releasedTurnCause keeps the causes agents.turn.done was released with, so datalake queries read one vocabulary
// (Python _RELEASED_TURN_CAUSES).
func releasedTurnCause(cause string) string {
	switch cause {
	case "model_unavailable", "model_rejected":
		return "provider"
	case "context_overflow", "hook_contract", "runtime_error":
		return "internal"
	}
	return cause
}

func turnKey(sessionID, turnID string) string { return sessionID + "/" + turnID }

func customerOf(principal *sessionworkflow.Principal) string {
	if principal == nil {
		return ""
	}
	return principal.CustomerID
}

func workspaceOf(principal *sessionworkflow.Principal) string {
	if principal == nil {
		return ""
	}
	return principal.WorkspaceID
}

func userOf(principal *sessionworkflow.Principal) string {
	if principal == nil {
		return ""
	}
	return principal.UserID
}

// SetLoggerForTest gives the telemetry's tracker a logger; for tests.
func (u *UsageTelemetry) SetLoggerForTest(logger *slog.Logger) { u.Tracker.Logger = logger }

// Compile-time check that the telemetry implements the worker's seam.
var _ Telemetry = (*UsageTelemetry)(nil)
