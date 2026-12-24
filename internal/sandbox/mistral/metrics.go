package mistral

import (
	"context"
	"errors"
	"os"
	"sync"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox"
)

// KoyebMetrics observes the Koyeb sandbox provider calls, once per attempt (Python
// sandbox/metrics.py KoyebSandboxMetrics). An implementation never panics.
type KoyebMetrics interface {
	// RecordReadiness records the readiness probe loop: outcome "ready" or "exhausted", probe "basic" or "docker".
	RecordReadiness(outcome, probeKind string, durationSeconds float64)
	// RecordCreate records a create: path "workflow", outcome "success" or "failure", the phase it stopped at.
	RecordCreate(path, outcome, failurePhase, region string, durationSeconds float64)
	// RecordCreatePhase records one timed create phase: outcome "completed" or "failed".
	RecordCreatePhase(phase, outcome string, durationSeconds float64)
	// RecordExec records a command: outcome "success", "expired", "transient", "timeout" or "error", exit code class
	// "zero", "nonzero" or "na".
	RecordExec(operation, outcome, exitCodeClass string, durationSeconds float64)
	// RecordExecRemoteDuration records the time the sandbox reported for a command.
	RecordExecRemoteDuration(operation string, durationSeconds float64)
	// RecordDelete records a delete: outcome "success", "already_deleted" or "failed".
	RecordDelete(path, outcome string, durationSeconds float64)
	// RecordAPIError records a classified Koyeb API error: kind "not_found", "server_5xx" or "client_4xx".
	RecordAPIError(operation, errorKind string)
}

// The Koyeb metric label values (Python KoyebCreatePhase, KoyebApiOperation and friends).
const (
	// PathWorkflow is the only lifecycle path.
	PathWorkflow = "workflow"
	// UnspecifiedExecOperation names a command without an operation.
	UnspecifiedExecOperation = "unspecified"

	PhaseNone              = "none"
	PhaseSDKCreate         = "sdk_create"
	PhaseGatewayCheck      = "gateway_check"
	PhaseWaitReady         = "wait_ready"
	PhaseWaitReadyTimeout  = "wait_ready_timeout"
	PhaseWaitReadyError    = "wait_ready_error"
	PhaseReadinessProbe    = "readiness_probe"
	PhaseWorkspace         = "workspace"
	PhaseDockerDaemonStart = "docker_daemon_start"
	PhaseDockerProbe       = "docker_probe"
	PhaseSetupScript       = "setup_script"

	OperationResolveSandbox = "resolve_sandbox"
	OperationExec           = "exec"
	OperationReadFile       = "read_file"
	OperationWriteFiles     = "write_files"
	OperationExtendTTL      = "extend_ttl"
)

// NoopKoyebMetrics records nothing (Python NOOP_KOYEB_SANDBOX_METRICS).
type NoopKoyebMetrics struct{}

func (NoopKoyebMetrics) RecordReadiness(string, string, float64)              {}
func (NoopKoyebMetrics) RecordCreate(string, string, string, string, float64) {}
func (NoopKoyebMetrics) RecordCreatePhase(string, string, float64)            {}
func (NoopKoyebMetrics) RecordExec(string, string, string, float64)           {}
func (NoopKoyebMetrics) RecordExecRemoteDuration(string, float64)             {}
func (NoopKoyebMetrics) RecordDelete(string, string, float64)                 {}
func (NoopKoyebMetrics) RecordAPIError(string, string)                        {}

var _ KoyebMetrics = NoopKoyebMetrics{}

var (
	koyebMetricsMu sync.RWMutex
	koyebMetrics   KoyebMetrics = NoopKoyebMetrics{}
)

// SetKoyebMetrics reports every Koyeb call this process makes to metrics (Python set_koyeb_sandbox_metrics); nil
// records nothing.
func SetKoyebMetrics(metrics KoyebMetrics) {
	if metrics == nil {
		metrics = NoopKoyebMetrics{}
	}
	koyebMetricsMu.Lock()
	koyebMetrics = metrics
	koyebMetricsMu.Unlock()
}

// CurrentKoyebMetrics returns the process's Koyeb metrics (Python koyeb_sandbox_metrics).
func CurrentKoyebMetrics() KoyebMetrics {
	koyebMetricsMu.RLock()
	defer koyebMetricsMu.RUnlock()
	return koyebMetrics
}

// The names, units, buckets and attributes of the Python worker's Koyeb instruments
// (vibe_agents.sdk.app.worker.runtime_metrics _build_koyeb_instruments).
const (
	meterName      = "agent_runtime"
	serviceName    = "agent_runtime"
	agentEngine    = "agents_sdk"
	koyebNamespace = "agents_platform.agent_runtime.sandbox.koyeb"
)

var (
	completionLatencyBuckets = []float64{0.1, 0.5, 1.0, 2.5, 5.0, 10.0, 30.0, 60.0, 120.0, 180.0, 300.0, 600.0}
	readinessBuckets         = []float64{0.5, 1.0, 2.5, 5.0, 10.0, 30.0, 60.0, 120.0}
	createBuckets            = []float64{1.0, 5.0, 10.0, 30.0, 60.0, 120.0, 300.0, 600.0}
	createPhaseBuckets       = []float64{0.5, 1.0, 5.0, 10.0, 30.0, 60.0, 120.0, 300.0}
	latencyBuckets           = []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0, 10.0, 30.0, 60.0}
)

// OTelKoyebMetrics records the Koyeb metrics on an OpenTelemetry meter, with the instruments and attributes the
// Python worker records (WorkerKoyebSandboxMetrics).
type OTelKoyebMetrics struct {
	version string
	pid     int

	readiness      metric.Float64Histogram
	create         metric.Float64Histogram
	createPhase    metric.Float64Histogram
	execDuration   metric.Float64Histogram
	execRemote     metric.Float64Histogram
	execResults    metric.Int64Counter
	deleteDuration metric.Float64Histogram
	deleteResults  metric.Int64Counter
	apiErrors      metric.Int64Counter
}

// NewOTelKoyebMetrics returns the Koyeb metrics on provider's "agent_runtime" meter, or on the global provider
// when it is nil. version is the SDK version every sample carries.
func NewOTelKoyebMetrics(provider metric.MeterProvider, version string) (*OTelKoyebMetrics, error) {
	if provider == nil {
		provider = otel.GetMeterProvider()
	}
	meter := provider.Meter(meterName)
	m := &OTelKoyebMetrics{version: version, pid: os.Getpid()}
	histogram := func(name, description string, buckets []float64) metric.Float64Histogram {
		h, err := meter.Float64Histogram(koyebNamespace+name, metric.WithUnit("s"), metric.WithDescription(description),
			metric.WithExplicitBucketBoundaries(buckets...))
		if err != nil {
			return nil
		}
		return h
	}
	counter := func(name, description string) metric.Int64Counter {
		c, err := meter.Int64Counter(koyebNamespace+name, metric.WithDescription(description))
		if err != nil {
			return nil
		}
		return c
	}
	m.readiness = histogram(".readiness.duration_seconds", "Wall-clock time for a freshly-created Koyeb sandbox to "+
		"pass its exec-readiness probe loop, including failed attempts and retry sleeps.", readinessBuckets)
	m.create = histogram(".create.duration_seconds", "End-to-end wall-clock time until a Koyeb sandbox is usable, by "+
		"lifecycle path and outcome.", createBuckets)
	m.createPhase = histogram(".create.phase_duration_seconds", "Wall-clock time of each Koyeb sandbox create phase, "+
		"to reveal which phase dominates create latency.", createPhaseBuckets)
	m.execDuration = histogram(".exec.duration_seconds", "Wall-clock time of a Koyeb sandbox command execution "+
		"activity, by outcome.", completionLatencyBuckets)
	m.execRemote = histogram(".exec.remote_duration_seconds", "Koyeb-reported remote command execution time.",
		completionLatencyBuckets)
	m.execResults = counter(".exec.results", "Koyeb sandbox command executions by outcome and zero/nonzero exit "+
		"code class.")
	m.deleteDuration = histogram(".delete.duration_seconds", "End-to-end wall-clock time of a Koyeb sandbox delete "+
		"attempt, by lifecycle path and outcome.", latencyBuckets)
	m.deleteResults = counter(".delete.results", "Koyeb sandbox delete attempts by lifecycle path and outcome.")
	m.apiErrors = counter(".api_errors", "Classified Koyeb API errors by operation and error kind.")
	for _, instrument := range []any{m.readiness, m.create, m.createPhase, m.execDuration, m.execRemote,
		m.execResults, m.deleteDuration, m.deleteResults, m.apiErrors} {
		if instrument == nil {
			return nil, errors.New("the Koyeb sandbox metrics could not create their instruments")
		}
	}
	return m, nil
}

// attributes are the attributes of every sample, then extra (Python runtime_metrics._attributes).
func (m *OTelKoyebMetrics) attributes(extra ...attribute.KeyValue) metric.MeasurementOption {
	attrs := append([]attribute.KeyValue{
		attribute.String("service", serviceName),
		attribute.String("version", m.version),
		attribute.Int("worker_id", m.pid),
		attribute.String("agent_engine", agentEngine),
	}, extra...)
	return metric.WithAttributes(attrs...)
}

func execOperation(operation string) string {
	if operation == "" {
		return UnspecifiedExecOperation
	}
	return operation
}

func (m *OTelKoyebMetrics) RecordReadiness(outcome, probeKind string, durationSeconds float64) {
	m.readiness.Record(context.Background(), durationSeconds, m.attributes(attribute.String("outcome", outcome),
		attribute.String("probe_kind", probeKind)))
}

func (m *OTelKoyebMetrics) RecordCreate(path, outcome, failurePhase, region string, durationSeconds float64) {
	m.create.Record(context.Background(), durationSeconds, m.attributes(attribute.String("path", path),
		attribute.String("outcome", outcome), attribute.String("failure_phase", failurePhase),
		attribute.String("region", region)))
}

func (m *OTelKoyebMetrics) RecordCreatePhase(phase, outcome string, durationSeconds float64) {
	m.createPhase.Record(context.Background(), durationSeconds, m.attributes(attribute.String("phase", phase),
		attribute.String("outcome", outcome)))
}

func (m *OTelKoyebMetrics) RecordExec(operation, outcome, exitCodeClass string, durationSeconds float64) {
	outcomeAttr := attribute.String("outcome", outcome)
	operationAttr := attribute.String("operation", execOperation(operation))
	m.execDuration.Record(context.Background(), durationSeconds, m.attributes(outcomeAttr, operationAttr))
	m.execResults.Add(context.Background(), 1, m.attributes(outcomeAttr, operationAttr,
		attribute.String("exit_code_class", exitCodeClass)))
}

func (m *OTelKoyebMetrics) RecordExecRemoteDuration(operation string, durationSeconds float64) {
	m.execRemote.Record(context.Background(), durationSeconds,
		m.attributes(attribute.String("operation", execOperation(operation))))
}

func (m *OTelKoyebMetrics) RecordDelete(path, outcome string, durationSeconds float64) {
	attrs := m.attributes(attribute.String("path", path), attribute.String("outcome", outcome))
	m.deleteDuration.Record(context.Background(), durationSeconds, attrs)
	m.deleteResults.Add(context.Background(), 1, attrs)
}

func (m *OTelKoyebMetrics) RecordAPIError(operation, errorKind string) {
	m.apiErrors.Add(context.Background(), 1, m.attributes(attribute.String("operation", operation),
		attribute.String("error_kind", errorKind)))
}

var _ KoyebMetrics = (*OTelKoyebMetrics)(nil)

// apiErrorKind classifies a failed Koyeb call (Python _koyeb_api_error_kind): "" when it is not an API error.
func apiErrorKind(err error) string {
	if sandbox.IsLost(err) {
		return "not_found"
	}
	var status *APIError
	if !errors.As(err, &status) || status.StatusCode < 400 {
		return ""
	}
	switch {
	case status.StatusCode == 404:
		return "not_found"
	case status.StatusCode >= 500:
		return "server_5xx"
	}
	return "client_4xx"
}

// execFailureOutcome is the exec outcome of a failed command (Python _koyeb_exec_failure_outcome).
func execFailureOutcome(err error) string {
	if sandbox.IsLost(err) {
		return "expired"
	}
	if errors.Is(err, context.DeadlineExceeded) || isTimeout(err) {
		return "timeout"
	}
	var status *APIError
	if errors.As(err, &status) && status.StatusCode >= 500 {
		return "transient"
	}
	return "error"
}

func isTimeout(err error) bool {
	var timeout interface{ Timeout() bool }
	return errors.As(err, &timeout) && timeout.Timeout()
}

func exitCodeClass(code int) string {
	if code == 0 {
		return "zero"
	}
	return "nonzero"
}
