package worker

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
)

// This file mirrors Python mistralai.vibe_agents.sdk.app.worker.runtime_metrics: the agent-runtime metrics of a
// worker. Names, units, buckets and labels mirror Nuage's AgentRuntimeMetrics so dashboards read both engines alike.
// Every sample is dropped while Workflow code replays (the caller checks), and a failure to record is logged, never
// raised. The samples behind runtimeMetricsEnabled are recorded only on a worker that enables runtime metrics.

// AgentEngine labels this engine's samples (Python AGENT_ENGINE).
const AgentEngine = "agents_sdk"

// RuntimeMetricsEnabledEnv switches the gated metrics on (Python AppSettings.runtime_metrics_enabled).
const RuntimeMetricsEnabledEnv = "AGENTS_SDK_RUNTIME_METRICS_ENABLED"

const (
	metricsMeterName   = "agent_runtime"
	metricsServiceName = "agent_runtime"
	metricsNamespace   = "agents_platform.agent_runtime"
)

var (
	completionLatencyBuckets = []float64{0.1, 0.5, 1.0, 2.5, 5.0, 10.0, 30.0, 60.0, 120.0, 180.0, 300.0, 600.0}
	agentTurnDurationBuckets = append(append([]float64{}, completionLatencyBuckets...), 15*60, 20*60, 30*60, 45*60,
		3600, 90*60, 2*3600, 3*3600, 4*3600)
	sessionBootstrapBuckets = []float64{0.1, 0.25, 0.5, 1.0, 2.5, 5.0, 10.0, 30.0, 60.0, 120.0, 300.0, 600.0, 900.0,
		1800.0, 3600.0}
	agentTurnToolCallsBuckets = []float64{0, 1, 2, 4, 8, 16, 32, 64}
	timeToFirstTokenBuckets   = []float64{0.01, 0.05, 0.1, 0.2, 0.5, 1.0, 2.0, 4.0, 7.0, 10.0, 20.0, 30.0, 60.0, 120.0,
		300.0, 600.0}
	tokensBuckets = []float64{16, 128, 512, 1024, 2048, 4096, 8192, 16384, 32768, 65536, 131072, 262144, 524288,
		1048576, 2097152}
	sessionMCPToolsBuckets    = []float64{0, 1, 2, 4, 8, 16, 32, 64, 128, 256, 512, 1024}
	continueAsNewBytesBuckets = []float64{64 * 1024, 128 * 1024, 256 * 1024, 512 * 1024, 1024 * 1024, 1536 * 1024,
		1792 * 1024, 2 * 1024 * 1024, 3 * 1024 * 1024, 4 * 1024 * 1024, 8 * 1024 * 1024}
	sandboxDurationBuckets = []float64{0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0, 10.0, 30.0, 60.0, 120.0, 300.0, 600.0, 1800.0}
)

// RuntimeMetrics records the worker's agent-runtime metrics on an OpenTelemetry meter.
type RuntimeMetrics struct {
	provider metric.MeterProvider
	meter    metric.Meter
	enabled  func() bool
	logger   *slog.Logger

	mu          sync.Mutex
	counters    map[string]metric.Int64Counter
	histograms  map[string]metric.Float64Histogram
	servedModel map[string]bool
}

// NewRuntimeMetrics records on provider's "agent_runtime" meter, or the global provider's when nil. enabled says
// whether the gated metrics record; nil reads AGENTS_SDK_RUNTIME_METRICS_ENABLED at each sample.
func NewRuntimeMetrics(provider metric.MeterProvider, enabled func() bool) *RuntimeMetrics {
	if provider == nil {
		provider = otel.GetMeterProvider()
	}
	if enabled == nil {
		enabled = func() bool { return UsesTruthyEnv(os.Getenv(RuntimeMetricsEnabledEnv)) }
	}
	return &RuntimeMetrics{provider: provider, meter: provider.Meter(metricsMeterName), enabled: enabled,
		counters: map[string]metric.Int64Counter{}, histograms: map[string]metric.Float64Histogram{},
		servedModel: map[string]bool{}}
}

// UsesTruthyEnv reads a boolean setting as Pydantic does.
func UsesTruthyEnv(value string) bool {
	truth, err := laxBool([]byte(fmt.Sprintf("%q", strings.TrimSpace(value))))
	return err == nil && truth != nil && *truth
}

// instrument describes one metric.
type instrument struct {
	name, unit, description string
	buckets                 []float64
}

var runtimeInstruments = map[string]instrument{
	"agent_loop.started": {"agent_loop.started", "", "Agent loop started.", nil},
	"continue_as_new.requested": {"continue_as_new.requested", "",
		"Continue-as-new requested, as history grows or to move to the current build (upgrade).", nil},
	"continue_as_new.input_bytes": {"continue_as_new.input_bytes", "By",
		"Size of a Session's continue-as-new input as the worker's codec sends it to Temporal. outcome=refused: over " +
			"Temporal's payload limit, so the Session ended failed instead. Not recorded when the worker offloads payloads.",
		continueAsNewBytesBuckets},
	"agent_turn.duration_seconds": {"agent_turn.duration_seconds", "s", "Agent turn duration in seconds.",
		agentTurnDurationBuckets},
	"agent_turn.tool_calls": {"agent_turn.tool_calls", "{tool_call}", "Tool calls per agent turn.",
		agentTurnToolCallsBuckets},
	"session.bootstrap.duration_seconds": {"session.bootstrap.duration_seconds", "s",
		"Time from persisted session creation until the first LLM completion request starts.", sessionBootstrapBuckets},
	"session.mcp_tools.count": {"session.mcp_tools.count", "{tool}",
		"MCP tools returned while materializing a session tool catalog.", sessionMCPToolsBuckets},
	"skill.loads": {"skill.loads", "{load}", "Skills the skill tool loaded, by where their files came from.", nil},
	"skill.registry_catalog.results": {"skill.registry_catalog.results", "{listing}",
		"Registry skill catalogue listings at Session start, by outcome and bounded reason.", nil},
	"skill.materialization.results": {"skill.materialization.results", "{materialization}",
		"Discovered Registry skill installs on first use, by outcome and bounded reason.", nil},
	"completion_org_tier.resolved": {"completion_org_tier.resolved", "{resolution}",
		"Completion band reads from the customer's metadata, by outcome and forwarded band.", nil},
	"user_org_tier.reads": {"user_org_tier.reads", "{read}",
		"Reads of a root Session run's user's completion band, by outcome and answered band.", nil},
	"sandbox.create.duration_seconds": {"sandbox.create.duration_seconds", "s",
		"Sandbox creates for a Session, by sandbox, source, outcome, bounded reason and replacement.", sandboxDurationBuckets},
	"sandbox.exec.duration_seconds": {"sandbox.exec.duration_seconds", "s",
		"Sandbox command executions, by sandbox and outcome.", sandboxDurationBuckets},
	"sandbox.replacements": {"sandbox.replacements", "{replacement}",
		"Ready sandboxes a Session marked lost for replacement, by sandbox and reason.", nil},
	"sandbox.delete_failures": {"sandbox.delete_failures", "{delete}",
		"Sandbox deletes that failed at a Session's end, by sandbox and error: the sandbox stays up until its lifetime ends.", nil},
	"sandbox.provisioning.duration_seconds": {"sandbox.provisioning.duration_seconds", "s",
		"Sandboxes provisioned after Session open, on first use or as a replacement, while a sandbox operation waits: by " +
			"sandbox, outcome, failed stage and replacement.", sandboxDurationBuckets},
	"tool_call.duration_seconds": {"tool_call.duration_seconds", "s",
		"Tool calls the worker ran, from the Workflow scheduling the call to its result (a client tool's includes the " +
			"wait for the application), one sample per call (at least once: a retried Workflow task can record it " +
			"again), by tool_name (a built-in tool's name, or `provided` for any other tool) and outcome (completed, " +
			"errored, cancelled). Sum _count by outcome for the error rate; histogram_quantile over _bucket for latency.",
		completionLatencyBuckets},
	"llm_completion.duration_seconds": {"llm_completion.duration_seconds", "s",
		"Model attempts, one sample per attempt (an activity retry is another attempt; at least once), by model (the " +
			"id of a model the Mistral provider accepted, or `other` for a fine-tune, another provider's model or an " +
			"attempt the provider rejected with a 4xx other than 429), outcome (completed, completed_close_failed, " +
			"errored, cancelled), stop_reason, error_type (`none` unless the attempt failed) and " +
			"completion_history_mode (off, shadow, on, or unknown from a Harness that does not report it). Sum _count " +
			"by outcome or error_type for failure rates; histogram_quantile over _bucket for latency.",
		completionLatencyBuckets},
	"llm_completion.time_to_first_token_seconds": {"llm_completion.time_to_first_token_seconds", "s",
		"Time from the start of a model attempt until its first streamed item, by model, request_kind and " +
			"completion_history_mode. An attempt that streamed nothing records no sample. histogram_quantile over _bucket.",
		timeToFirstTokenBuckets},
	"llm_completion.prompt_tokens": {"llm_completion.prompt_tokens", "{token}",
		"Prompt tokens per model attempt that reported any, by model; harness_host is always `workflow`. _sum is the " +
			"prompt tokens used; _sum / _count the mean per attempt.", tokensBuckets},
	"llm_completion.cached_prompt_tokens": {"llm_completion.cached_prompt_tokens", "{token}",
		"Prompt tokens the provider served from its cache, per model attempt that reported prompt tokens, by model; " +
			"harness_host is always `workflow`. Divide its _sum by prompt_tokens' _sum for the cache hit ratio.",
		tokensBuckets},
	"llm_completion.completion_tokens": {"llm_completion.completion_tokens", "{token}",
		"Completion tokens per model attempt that reported any, by model; harness_host is always `workflow`. _sum is " +
			"the completion tokens used; _sum / _count the mean per attempt.", tokensBuckets},
	"llm_completion.empty_stop_completions": {"llm_completion.empty_stop_completions", "{completion}",
		"Model calls that ended without visible text or a tool call, by model and request_kind. Sum its rate over " +
			"the labels you need.", nil},
}

func (r *RuntimeMetrics) log() *slog.Logger {
	if r.logger != nil {
		return r.logger
	}
	return slog.Default()
}

// attributes are the labels every sample carries, then extra (Python _attributes).
func runtimeAttributes(extra ...string) []attribute.KeyValue {
	attrs := []attribute.KeyValue{attribute.String("service", metricsServiceName), attribute.String("version", agents.Version),
		attribute.Int("worker_id", os.Getpid()), attribute.String("agent_engine", AgentEngine)}
	for i := 0; i+1 < len(extra); i += 2 {
		attrs = append(attrs, attribute.String(extra[i], extra[i+1]))
	}
	return attrs
}

func (r *RuntimeMetrics) counter(key string) (metric.Int64Counter, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if counter, ok := r.counters[key]; ok {
		return counter, nil
	}
	spec := runtimeInstruments[key]
	options := []metric.Int64CounterOption{metric.WithDescription(spec.description)}
	if spec.unit != "" {
		options = append(options, metric.WithUnit(spec.unit))
	}
	counter, err := r.meter.Int64Counter(metricsNamespace+"."+spec.name, options...)
	if err == nil {
		r.counters[key] = counter
	}
	return counter, err
}

func (r *RuntimeMetrics) histogram(key string) (metric.Float64Histogram, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if histogram, ok := r.histograms[key]; ok {
		return histogram, nil
	}
	spec := runtimeInstruments[key]
	options := []metric.Float64HistogramOption{metric.WithDescription(spec.description),
		metric.WithExplicitBucketBoundaries(spec.buckets...)}
	if spec.unit != "" {
		options = append(options, metric.WithUnit(spec.unit))
	}
	histogram, err := r.meter.Float64Histogram(metricsNamespace+"."+spec.name, options...)
	if err == nil {
		r.histograms[key] = histogram
	}
	return histogram, err
}

func (r *RuntimeMetrics) add(key string, gated bool, attrs []attribute.KeyValue) {
	if r == nil || gated && !r.enabled() {
		return
	}
	counter, err := r.counter(key)
	if err != nil {
		r.log().Warn("Failed to record agent runtime metric", "metric", key, "error_type", fmt.Sprintf("%T", err))
		return
	}
	counter.Add(context.Background(), 1, metric.WithAttributes(attrs...))
}

func (r *RuntimeMetrics) record(key string, gated bool, value float64, attrs []attribute.KeyValue) {
	if r == nil || gated && !r.enabled() {
		return
	}
	histogram, err := r.histogram(key)
	if err != nil {
		r.log().Warn("Failed to record agent runtime metric", "metric", key, "error_type", fmt.Sprintf("%T", err))
		return
	}
	histogram.Record(context.Background(), value, metric.WithAttributes(attrs...))
}

func boolLabel(value bool) string {
	if value {
		return "true"
	}
	return "false"
}

// RecordAgentLoopStarted counts a Session run's agent loop (Python record_agent_loop_started).
func (r *RuntimeMetrics) RecordAgentLoopStarted() {
	r.add("agent_loop.started", false, runtimeAttributes())
}

// RecordContinueAsNewRequested counts a Continue-As-New (Python record_continue_as_new_requested).
func (r *RuntimeMetrics) RecordContinueAsNewRequested(upgrade bool) {
	r.add("continue_as_new.requested", false, runtimeAttributes("upgrade", boolLabel(upgrade)))
}

// RecordContinueAsNewInput records a continue-as-new input's size; outcome is "continued" or "refused" (Python
// record_continue_as_new_input).
func (r *RuntimeMetrics) RecordContinueAsNewInput(encodedBytes int, outcome string) {
	r.record("continue_as_new.input_bytes", true, float64(encodedBytes), runtimeAttributes("outcome", outcome))
}

// RecordSessionBootstrap records the time to a Session's first completion (Python record_session_bootstrap).
func (r *RuntimeMetrics) RecordSessionBootstrap(seconds float64) {
	r.record("session.bootstrap.duration_seconds", false, seconds, runtimeAttributes())
}

// RecordCompletionOrgTier counts a completion band resolution (Python record_completion_org_tier).
func (r *RuntimeMetrics) RecordCompletionOrgTier(outcome, band string) {
	r.add("completion_org_tier.resolved", true, runtimeAttributes("outcome", outcome, "band", band))
}

// RecordUserOrgTierRead counts a read of a user's band (Python record_user_org_tier_read).
func (r *RuntimeMetrics) RecordUserOrgTierRead(outcome, band string) {
	r.add("user_org_tier.reads", true, runtimeAttributes("outcome", outcome, "band", band))
}

// RecordSkillLoad counts a skill load (Python WorkerSkillMetrics.record_skill_load).
func (r *RuntimeMetrics) RecordSkillLoad(source string) {
	r.add("skill.loads", true, runtimeAttributes("source", source))
}

// RecordSkillRegistryCatalog counts a catalogue listing (Python record_skill_registry_catalog).
func (r *RuntimeMetrics) RecordSkillRegistryCatalog(outcome, reason string) {
	r.add("skill.registry_catalog.results", true, runtimeAttributes("outcome", outcome, "reason", reason))
}

// RecordSkillMaterialization counts a skill install (Python record_skill_materialization).
func (r *RuntimeMetrics) RecordSkillMaterialization(outcome, reason string) {
	r.add("skill.materialization.results", true, runtimeAttributes("outcome", outcome, "reason", reason))
}

// RecordSandboxCreate records a sandbox create (Python WorkerSandboxMetrics.record_sandbox_create).
func (r *RuntimeMetrics) RecordSandboxCreate(sandbox, source, outcome, reason string, replacement bool, seconds float64) {
	r.record("sandbox.create.duration_seconds", true, seconds, runtimeAttributes("sandbox", sandbox, "source", source,
		"outcome", outcome, "reason", reason, "replacement", boolLabel(replacement)))
}

// RecordSandboxExec records a sandbox command (Python WorkerSandboxMetrics.record_sandbox_exec).
func (r *RuntimeMetrics) RecordSandboxExec(sandbox, outcome string, seconds float64) {
	r.record("sandbox.exec.duration_seconds", true, seconds, runtimeAttributes("sandbox", sandbox, "outcome", outcome))
}

// RecordSandboxReplacement counts a sandbox marked lost (Python record_sandbox_replacement).
func (r *RuntimeMetrics) RecordSandboxReplacement(sandbox, reason string) {
	r.add("sandbox.replacements", true, runtimeAttributes("sandbox", sandbox, "reason", reason))
}

// RecordSandboxDeleteFailure counts a failed sandbox delete (Python record_sandbox_delete_failure).
func (r *RuntimeMetrics) RecordSandboxDeleteFailure(sandbox, errorType string) {
	r.add("sandbox.delete_failures", true, runtimeAttributes("sandbox", sandbox, "error_type", errorType))
}

// RecordSandboxProvisioning records a provisioning run (Python record_sandbox_provisioning).
func (r *RuntimeMetrics) RecordSandboxProvisioning(sandbox, outcome, stage string, replacement bool, seconds float64) {
	r.record("sandbox.provisioning.duration_seconds", true, seconds, runtimeAttributes("sandbox", sandbox,
		"outcome", outcome, "stage", stage, "replacement", boolLabel(replacement)))
}

// RecordAgentTurn records a Turn's duration and tool calls; failureCode labels only the duration (Python
// record_agent_turn).
func (r *RuntimeMetrics) RecordAgentTurn(outcome string, seconds float64, toolCalls int, failureCode string) {
	durationAttrs := runtimeAttributes("outcome", outcome)
	if failureCode != "" {
		durationAttrs = runtimeAttributes("outcome", outcome, "failure_code", failureCode)
	}
	r.record("agent_turn.duration_seconds", false, seconds, durationAttrs)
	r.record("agent_turn.tool_calls", false, float64(toolCalls), runtimeAttributes("outcome", outcome))
}

// RecordSessionMCPTools records the MCP tools a new Session listed (Python record_session_mcp_tools).
func (r *RuntimeMetrics) RecordSessionMCPTools(count int) {
	r.record("session.mcp_tools.count", false, float64(count), runtimeAttributes())
}

// RecordToolCall records a finished tool call; builtin says the Harness or the SDK names the tool (Python
// record_tool_call). outcome is "completed", "errored" or "cancelled".
func (r *RuntimeMetrics) RecordToolCall(toolName string, builtin bool, outcome string, seconds float64) {
	if !builtin {
		toolName = "provided"
	}
	r.record("tool_call.duration_seconds", true, seconds, runtimeAttributes("tool_name", toolName, "outcome", outcome))
}

// ModelAttempt is one finished model attempt (Python ModelAttemptFinished).
type ModelAttempt struct {
	Provider, Model, Purpose string
	// Outcome is "completed", "completed_close_failed", "failed" or "cancelled".
	Outcome    string
	StopReason string
	// ErrorType is the failure's code, or "" when the attempt did not fail.
	ErrorType string
	// StatusCode is the provider's HTTP status of a provider failure, or 0.
	StatusCode int
	// HistoryMode is the completion history mode, or "" when the Harness does not report it.
	HistoryMode      string
	DurationSeconds  float64
	TimeToFirstToken *float64
	InputTokens      int
	CacheReadTokens  int
	OutputTokens     int
}

// The error types the Harness lists, kept as they are (Python _LISTED_ERROR_TYPES).
var listedErrorTypes = map[string]bool{"completion_billing_denied": true, "completion_close_failed": true,
	"completion_context_overflow": true, "completion_credential_unavailable": true, "completion_execution_failed": true,
	"completion_incomplete": true, "completion_output_type_unsupported": true, "completion_provider": true,
	"completion_timeout": true}

// ModelLabel is a model's label: its id for a Mistral model, "other" for a fine-tune or another provider's (Python
// _model_label).
func ModelLabel(provider, model string) string {
	if provider == "mistral" && !strings.HasPrefix(model, "ft:") {
		return model
	}
	return "other"
}

// ProviderStatus labels a provider failure's HTTP status (Python _provider_status).
func ProviderStatus(status int) string {
	switch {
	case status == 429:
		return "rate_limited"
	case status >= 500 && status <= 599:
		return "unavailable"
	case status >= 400 && status <= 499:
		return "rejected"
	}
	return "unknown"
}

// ErrorTypeLabel labels an attempt's error type (Python _error_type_label).
func ErrorTypeLabel(errorType string, status int) string {
	switch {
	case errorType == "":
		return "none"
	case errorType == "completion_provider":
		return "completion_provider_" + ProviderStatus(status)
	case listedErrorTypes[errorType]:
		return errorType
	}
	return "other"
}

// RecordModelAttempt records one model attempt (Python record_model_attempt).
func (r *RuntimeMetrics) RecordModelAttempt(attempt ModelAttempt) {
	if r == nil || !r.enabled() {
		return
	}
	label := ModelLabel(attempt.Provider, attempt.Model)
	errorType := ErrorTypeLabel(attempt.ErrorType, attempt.StatusCode)
	r.mu.Lock()
	if errorType == "completion_provider_rejected" {
		// A rejected attempt keeps its model's label only when this worker served that model before.
		if !r.servedModel[label] {
			label = "other"
		}
	} else {
		r.servedModel[label] = true
	}
	r.mu.Unlock()
	mode := attempt.HistoryMode
	if mode == "" {
		mode = "unknown"
	}
	outcome := attempt.Outcome
	if outcome == "failed" {
		outcome = "errored"
	}
	r.record("llm_completion.duration_seconds", true, attempt.DurationSeconds, runtimeAttributes("model", label,
		"outcome", outcome, "stop_reason", attempt.StopReason, "error_type", errorType, "completion_history_mode", mode))
	if attempt.TimeToFirstToken != nil {
		r.record("llm_completion.time_to_first_token_seconds", true, *attempt.TimeToFirstToken,
			runtimeAttributes("model", label, "request_kind", attempt.Purpose, "completion_history_mode", mode))
	}
	tokenAttrs := runtimeAttributes("model", label, "harness_host", "workflow")
	if attempt.InputTokens > 0 {
		r.record("llm_completion.prompt_tokens", true, float64(attempt.InputTokens), tokenAttrs)
		r.record("llm_completion.cached_prompt_tokens", true, float64(attempt.CacheReadTokens), tokenAttrs)
	}
	if attempt.OutputTokens > 0 {
		r.record("llm_completion.completion_tokens", true, float64(attempt.OutputTokens), tokenAttrs)
	}
}

// RecordEmptyStopCompletion counts a model call that ended with nothing usable (Python
// record_empty_stop_completion).
func (r *RuntimeMetrics) RecordEmptyStopCompletion(provider, model, purpose string) {
	r.add("llm_completion.empty_stop_completions", true, runtimeAttributes("model", ModelLabel(provider, model),
		"request_kind", purpose))
}

// TurnToolCalls counts each tracked Turn's dispatched tool calls, once per action (Python TurnToolCalls).
type TurnToolCalls struct{ actions map[string]map[string]bool }

// ToolStarted counts a tool call of a tracked Turn.
func (c *TurnToolCalls) ToolStarted(turnID, actionID string) {
	if ids, ok := c.actions[turnID]; ok {
		ids[actionID] = true
	}
}

// Track starts counting a Turn's tool calls.
func (c *TurnToolCalls) Track(turnID string) {
	if c.actions == nil {
		c.actions = map[string]map[string]bool{}
	}
	if _, ok := c.actions[turnID]; !ok {
		c.actions[turnID] = map[string]bool{}
	}
}

// Retain keeps the counts of turnIDs only.
func (c *TurnToolCalls) Retain(turnIDs map[string]int64) {
	for turnID := range c.actions {
		if _, ok := turnIDs[turnID]; !ok {
			delete(c.actions, turnID)
		}
	}
}

// Take returns and forgets a Turn's count.
func (c *TurnToolCalls) Take(turnID string) int {
	count := len(c.actions[turnID])
	delete(c.actions, turnID)
	return count
}

// Clear forgets every count.
func (c *TurnToolCalls) Clear() { clear(c.actions) }

// WorkflowRuntimeMetrics owns one Workflow run's agent-runtime metrics (Python WorkflowRuntimeMetrics): the
// Session driver only forwards lifecycle events. Its clock is the Workflow's, so a replay measures alike; the caller
// drops every call while Workflow code replays.
type WorkflowRuntimeMetrics struct {
	Metrics *RuntimeMetrics
	// NowUnixMs is the Workflow's clock.
	NowUnixMs func() int64
	// SessionCreatedAtUnixMs is when the Session was created.
	SessionCreatedAtUnixMs func() int64
	// TurnsToDrive are the Turns the run drives, the head first.
	TurnsToDrive func() []string
	// ActiveTurnID is the Turn that runs, or "".
	ActiveTurnID func() string
	// BootstrapOwed reports whether the Session's bootstrap is still to be measured; Measured marks it measured.
	BootstrapOwed func() bool
	Measured      func(turnID string)
	ToolCalls     TurnToolCalls

	enabled, running bool
	runStartedUnixMs int64
	driveStarted     map[string]int64
}

// RunStarted starts the run (Python run_started).
func (w *WorkflowRuntimeMetrics) RunStarted(enabled bool) {
	w.enabled, w.running = enabled, true
	w.runStartedUnixMs = w.NowUnixMs()
	w.driveStarted = map[string]int64{}
	if enabled {
		w.Metrics.RecordAgentLoopStarted()
	}
}

func (w *WorkflowRuntimeMetrics) owed() bool { return w.BootstrapOwed != nil && w.BootstrapOwed() }

// TurnSeen starts timing the Turn the run drives next (Python turn_seen).
func (w *WorkflowRuntimeMetrics) TurnSeen(turnID string) {
	if !w.running || !(w.enabled || w.owed()) {
		return
	}
	drive := w.TurnsToDrive()
	if _, ok := w.driveStarted[turnID]; ok || len(drive) == 0 || drive[0] != turnID {
		return
	}
	now := w.NowUnixMs()
	if w.enabled {
		for tracked := range w.driveStarted {
			if !containsString(drive, tracked) {
				delete(w.driveStarted, tracked)
			}
		}
		w.driveStarted[turnID] = now
		w.ToolCalls.Retain(w.driveStarted)
		w.ToolCalls.Track(turnID)
	}
	if w.owed() {
		duration := max(now-w.SessionCreatedAtUnixMs(), 0)
		if w.Measured != nil {
			w.Measured(turnID)
		}
		if w.enabled {
			w.Metrics.RecordSessionBootstrap(float64(duration) / 1000)
		}
	}
}

// TurnFinished records a Turn's outcome: "completed", "errored", "cancelled" or "continued_as_new" (Python
// turn_finished).
func (w *WorkflowRuntimeMetrics) TurnFinished(turnID, outcome string) {
	if !w.enabled {
		return
	}
	seconds, tools := w.segment(turnID)
	w.Metrics.RecordAgentTurn(outcome, seconds, tools, "")
}

// RunEnded records any Turn still driving when the run ends without finishing it (Python run_ended).
func (w *WorkflowRuntimeMetrics) RunEnded(failed bool, failureCode string) {
	for turnID := range w.driveStarted {
		seconds, tools := w.segment(turnID)
		if failed {
			w.Metrics.RecordAgentTurn("errored", seconds, tools, failureCode)
		} else {
			w.Metrics.RecordAgentTurn("cancelled", seconds, tools, "")
		}
	}
}

// ContinuationRequested records the run's end by Continue-As-New (Python continuation_requested).
func (w *WorkflowRuntimeMetrics) ContinuationRequested(upgrade bool) {
	w.running = false
	if !w.enabled {
		return
	}
	w.Metrics.RecordContinueAsNewRequested(upgrade)
	if active := w.ActiveTurnID(); active != "" {
		seconds, tools := w.segment(active)
		w.Metrics.RecordAgentTurn("continued_as_new", seconds, tools, "")
	}
	w.enabled = false
	clear(w.driveStarted)
	w.ToolCalls.Clear()
}

func (w *WorkflowRuntimeMetrics) segment(turnID string) (float64, int) {
	started, ok := w.driveStarted[turnID]
	if !ok {
		started = w.runStartedUnixMs
	}
	delete(w.driveStarted, turnID)
	return float64(max(w.NowUnixMs()-started, 0)) / 1000, w.ToolCalls.Take(turnID)
}

func containsString(values []string, value string) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}
