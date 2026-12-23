package worker

import (
	"sync/atomic"
	"time"

	"go.temporal.io/sdk/workflow"

	"github.com/tguidoux/mistralai-agents-go/internal/harness"
	"github.com/tguidoux/mistralai-agents-go/internal/sessionworkflow"
)

// The run's agent-runtime metrics (Python WorkflowSessionBinding.runtime_metrics), on the Workflow's clock. The
// worker's RuntimeMetrics is process state, so the Workflow reads it from the activities it registered; a Workflow
// registered without them records nothing.

// processRuntimeMetrics is the RuntimeMetrics the worker process records on, or nil (Python's process-wide
// instruments).
var processRuntimeMetrics atomic.Pointer[RuntimeMetrics]

func workflowRuntimeMetricsOf() *RuntimeMetrics { return processRuntimeMetrics.Load() }

// newRunMetrics builds the run's metrics; every call it makes is dropped while Workflow code replays.
func (serve *sessionServe) newRunMetrics(ctx workflow.Context) *WorkflowRuntimeMetrics {
	metrics := workflowRuntimeMetricsOf()
	if metrics == nil {
		return nil
	}
	createdAt := workflow.Now(ctx).UnixMilli()
	if parsed, err := time.Parse(time.RFC3339Nano, serve.params.CreatedAt); err == nil {
		createdAt = parsed.UnixMilli()
	}
	owed := serve.state.carried == nil && startsWithTurn(serve.params)
	return &WorkflowRuntimeMetrics{Metrics: metrics,
		NowUnixMs:              func() int64 { return workflow.Now(ctx).UnixMilli() },
		SessionCreatedAtUnixMs: func() int64 { return createdAt },
		TurnsToDrive: func() []string {
			if active := serve.state.binding; active != nil && active.activeTurn != "" {
				return []string{active.activeTurn}
			}
			return nil
		},
		ActiveTurnID: func() string {
			if active := serve.state.binding; active != nil {
				return active.activeTurn
			}
			return ""
		},
		BootstrapOwed: func() bool { return owed },
		Measured:      func(string) { owed = false }}
}

// startsWithTurn says the start input starts a Turn (Python starts_with_turn).
func startsWithTurn(params sessionworkflow.SessionWorkflowStartInput) bool {
	if params.InitialTurn != nil {
		return true
	}
	_, ok := params.InitialCommand.(*sessionworkflow.MessageCommand)
	return ok
}

// recording says the run's metrics record now: not while Workflow code replays.
func (serve *sessionServe) recording(ctx workflow.Context) bool {
	return serve.metrics != nil && !workflow.IsReplaying(ctx)
}

func (serve *sessionServe) metricsRunStarted(ctx workflow.Context) {
	if serve.recording(ctx) {
		serve.metrics.RunStarted(serve.metrics.Metrics.enabled())
	}
}

func (serve *sessionServe) metricsTurnSeen(ctx workflow.Context, turnID string) {
	if serve.recording(ctx) {
		serve.metrics.TurnSeen(turnID)
	}
}

func (serve *sessionServe) metricsTurnFinished(ctx workflow.Context, turnID string, termination *harness.Termination) {
	if serve.recording(ctx) {
		serve.metrics.TurnFinished(turnID, runtimeTurnOutcome(termination))
	}
}

func (serve *sessionServe) metricsToolStarted(ctx workflow.Context, event harness.Event) {
	if !serve.recording(ctx) || event.TurnID == nil || event.Type != harness.EventEntryAdded {
		return
	}
	if entry, ok := event.Fields["entry"].(harness.Entry); ok && entry.Type == harness.EntryToolCall {
		serve.metrics.ToolCalls.ToolStarted(*event.TurnID, entry.ID)
	}
}

func (serve *sessionServe) metricsContinuationRequested(ctx workflow.Context) {
	if serve.recording(ctx) {
		serve.metrics.ContinuationRequested(false)
	}
}

func (serve *sessionServe) metricsRunEnded(ctx workflow.Context, failure *sessionFailure) {
	if !serve.recording(ctx) {
		return
	}
	if failure != nil {
		serve.metrics.RunEnded(true, failure.Code)
		return
	}
	serve.metrics.RunEnded(false, "")
}

// runtimeTurnOutcome labels a Turn's end (Python turn_outcome).
func runtimeTurnOutcome(termination *harness.Termination) string {
	if termination == nil {
		return "completed"
	}
	switch termination.Outcome {
	case harness.OutcomeFailed:
		return "errored"
	case harness.OutcomeCancelled:
		return "cancelled"
	}
	return "completed"
}
