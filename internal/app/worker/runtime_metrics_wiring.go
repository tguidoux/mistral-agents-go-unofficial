package worker

import (
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox/mistral"
)

// observeKoyebSandboxes records the Koyeb calls this worker process makes on the runtime metrics' provider, gated
// like every runtime metric (Python observe_koyeb_sandboxes, run at worker start).
func observeKoyebSandboxes(metrics *RuntimeMetrics) {
	koyeb, err := mistral.NewOTelKoyebMetrics(metrics.provider, agents.Version)
	if err != nil {
		metrics.log().Warn("Failed to set up the Koyeb sandbox metrics", "error", err)
		return
	}
	mistral.SetKoyebMetrics(gatedKoyebMetrics{metrics: koyeb, enabled: metrics.enabled})
}

// gatedKoyebMetrics records only while the worker enables runtime metrics (Python _record_koyeb).
type gatedKoyebMetrics struct {
	metrics mistral.KoyebMetrics
	enabled func() bool
}

func (g gatedKoyebMetrics) RecordReadiness(outcome, probeKind string, durationSeconds float64) {
	if g.enabled() {
		g.metrics.RecordReadiness(outcome, probeKind, durationSeconds)
	}
}

func (g gatedKoyebMetrics) RecordCreate(path, outcome, failurePhase, region string, durationSeconds float64) {
	if g.enabled() {
		g.metrics.RecordCreate(path, outcome, failurePhase, region, durationSeconds)
	}
}

func (g gatedKoyebMetrics) RecordCreatePhase(phase, outcome string, durationSeconds float64) {
	if g.enabled() {
		g.metrics.RecordCreatePhase(phase, outcome, durationSeconds)
	}
}

func (g gatedKoyebMetrics) RecordExec(operation, outcome, exitCodeClass string, durationSeconds float64) {
	if g.enabled() {
		g.metrics.RecordExec(operation, outcome, exitCodeClass, durationSeconds)
	}
}

func (g gatedKoyebMetrics) RecordExecRemoteDuration(operation string, durationSeconds float64) {
	if g.enabled() {
		g.metrics.RecordExecRemoteDuration(operation, durationSeconds)
	}
}

func (g gatedKoyebMetrics) RecordDelete(path, outcome string, durationSeconds float64) {
	if g.enabled() {
		g.metrics.RecordDelete(path, outcome, durationSeconds)
	}
}

func (g gatedKoyebMetrics) RecordAPIError(operation, errorKind string) {
	if g.enabled() {
		g.metrics.RecordAPIError(operation, errorKind)
	}
}

// ObserveModelCall records one harness model attempt, and an empty reply, on the runtime metrics (Python
// _RuntimeMetricsSink, added by observe_model_attempts): the provider is the call's completion config type, and a
// provider that names none (a test's scripted model) labels its model "other".
func (r *RuntimeMetrics) ObserveModelCall(call harness.ModelCall) {
	if r == nil {
		return
	}
	attempt := ModelAttempt{Provider: call.Provider, Model: call.Model, Purpose: call.Purpose,
		StopReason: call.StopReason, StatusCode: call.StatusCode, DurationSeconds: call.Duration.Seconds(),
		HistoryMode: call.HistoryMode}
	switch call.Status {
	case "success":
		attempt.Outcome = "completed"
	case "cancelled":
		attempt.Outcome = "cancelled"
	default:
		attempt.Outcome = "failed"
	}
	if call.ErrorType != "" {
		attempt.ErrorType = "completion_" + call.ErrorType
	}
	if call.TimeToFirstToken != nil {
		seconds := call.TimeToFirstToken.Seconds()
		attempt.TimeToFirstToken = &seconds
	}
	if call.Usage != nil {
		attempt.InputTokens, attempt.CacheReadTokens = int(call.Usage.InputTokens), int(call.Usage.CacheReadTokens)
		attempt.OutputTokens = int(call.Usage.OutputTokens)
	}
	r.RecordModelAttempt(attempt)
	if call.EmptyReply {
		r.RecordEmptyStopCompletion(attempt.Provider, call.Model, call.Purpose)
	}
}

// modelCallObservers runs every observer on each model attempt.
func modelCallObservers(observers ...func(harness.ModelCall)) func(harness.ModelCall) {
	return func(call harness.ModelCall) {
		for _, observe := range observers {
			observe(call)
		}
	}
}
