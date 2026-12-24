package tests

import (
	"context"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox/mistral"
)

// pythonKoyebMetric is one metric Python 1.2.1's WorkerKoyebSandboxMetrics recorded on an in-memory OTel reader:
// its name, unit, kind, bounds and attributes, worker_id aside.
type pythonKoyebMetric struct {
	name        string
	unit        string
	description string
	histogram   bool
	bounds      []float64
	attrs       map[string]string
}

// The oracle's output for record_readiness("ready", "basic"), record_create("workflow", "failure", "wait_ready",
// "na"), record_create_phase("wait_ready", "completed"), record_exec("", "success", "zero"),
// record_exec_remote_duration("bash"), record_delete("workflow", "already_deleted") and
// record_api_error("exec", "server_5xx").
var pythonKoyebMetrics = []pythonKoyebMetric{
	{"agents_platform.agent_runtime.sandbox.koyeb.readiness.duration_seconds", "s",
		"Wall-clock time for a freshly-created Koyeb sandbox to pass its exec-readiness probe loop, including failed " +
			"attempts and retry sleeps.", true, []float64{0.5, 1.0, 2.5, 5.0, 10.0, 30.0, 60.0, 120.0},
		map[string]string{"outcome": "ready", "probe_kind": "basic"}},
	{"agents_platform.agent_runtime.sandbox.koyeb.create.duration_seconds", "s",
		"End-to-end wall-clock time until a Koyeb sandbox is usable, by lifecycle path and outcome.", true,
		[]float64{1.0, 5.0, 10.0, 30.0, 60.0, 120.0, 300.0, 600.0},
		map[string]string{"failure_phase": "wait_ready", "outcome": "failure", "path": "workflow", "region": "na"}},
	{"agents_platform.agent_runtime.sandbox.koyeb.create.phase_duration_seconds", "s",
		"Wall-clock time of each Koyeb sandbox create phase, to reveal which phase dominates create latency.", true,
		[]float64{0.5, 1.0, 5.0, 10.0, 30.0, 60.0, 120.0, 300.0},
		map[string]string{"outcome": "completed", "phase": "wait_ready"}},
	{"agents_platform.agent_runtime.sandbox.koyeb.exec.duration_seconds", "s",
		"Wall-clock time of a Koyeb sandbox command execution activity, by outcome.", true,
		[]float64{0.1, 0.5, 1.0, 2.5, 5.0, 10.0, 30.0, 60.0, 120.0, 180.0, 300.0, 600.0},
		map[string]string{"operation": "unspecified", "outcome": "success"}},
	{"agents_platform.agent_runtime.sandbox.koyeb.exec.results", "",
		"Koyeb sandbox command executions by outcome and zero/nonzero exit code class.", false, nil,
		map[string]string{"exit_code_class": "zero", "operation": "unspecified", "outcome": "success"}},
	{"agents_platform.agent_runtime.sandbox.koyeb.exec.remote_duration_seconds", "s",
		"Koyeb-reported remote command execution time.", true,
		[]float64{0.1, 0.5, 1.0, 2.5, 5.0, 10.0, 30.0, 60.0, 120.0, 180.0, 300.0, 600.0},
		map[string]string{"operation": "bash"}},
	{"agents_platform.agent_runtime.sandbox.koyeb.delete.duration_seconds", "s",
		"End-to-end wall-clock time of a Koyeb sandbox delete attempt, by lifecycle path and outcome.", true,
		[]float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0, 10.0, 30.0, 60.0},
		map[string]string{"outcome": "already_deleted", "path": "workflow"}},
	{"agents_platform.agent_runtime.sandbox.koyeb.delete.results", "",
		"Koyeb sandbox delete attempts by lifecycle path and outcome.", false, nil,
		map[string]string{"outcome": "already_deleted", "path": "workflow"}},
	{"agents_platform.agent_runtime.sandbox.koyeb.api_errors", "",
		"Classified Koyeb API errors by operation and error kind.", false, nil,
		map[string]string{"error_kind": "server_5xx", "operation": "exec"}},
}

func TestOTelKoyebMetricsMatchPython(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	metrics, err := mistral.NewOTelKoyebMetrics(provider, "1.2.1")
	require.NoError(t, err)
	metrics.RecordReadiness("ready", "basic", 1.5)
	metrics.RecordCreate("workflow", "failure", "wait_ready", "na", 3)
	metrics.RecordCreatePhase("wait_ready", "completed", 2)
	metrics.RecordExec("", "success", "zero", 0.5)
	metrics.RecordExecRemoteDuration("bash", 0.25)
	metrics.RecordDelete("workflow", "already_deleted", 0.1)
	metrics.RecordAPIError("exec", "server_5xx")
	var data metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &data))
	require.Len(t, data.ScopeMetrics, 1)
	assert.Equal(t, "agent_runtime", data.ScopeMetrics[0].Scope.Name)
	got := map[string]metricdata.Metrics{}
	for _, m := range data.ScopeMetrics[0].Metrics {
		got[m.Name] = m
	}
	require.Len(t, got, len(pythonKoyebMetrics))
	for _, want := range pythonKoyebMetrics {
		m, ok := got[want.name]
		require.True(t, ok, want.name)
		assert.Equal(t, want.unit, m.Unit, want.name)
		assert.Equal(t, want.description, m.Description, want.name)
		var attrs attribute.Set
		if want.histogram {
			histogram, ok := m.Data.(metricdata.Histogram[float64])
			require.True(t, ok, "%s is %T", want.name, m.Data)
			require.Len(t, histogram.DataPoints, 1)
			assert.Equal(t, want.bounds, histogram.DataPoints[0].Bounds, want.name)
			attrs = histogram.DataPoints[0].Attributes
		} else {
			sum, ok := m.Data.(metricdata.Sum[int64])
			require.True(t, ok, "%s is %T", want.name, m.Data)
			require.Len(t, sum.DataPoints, 1)
			assert.True(t, sum.IsMonotonic)
			assert.Equal(t, int64(1), sum.DataPoints[0].Value)
			attrs = sum.DataPoints[0].Attributes
		}
		expected := map[string]string{"agent_engine": "agents_sdk", "service": "agent_runtime", "version": "1.2.1"}
		for key, value := range want.attrs {
			expected[key] = value
		}
		actual := map[string]string{}
		for _, kv := range attrs.ToSlice() {
			if kv.Key == "worker_id" {
				assert.Equal(t, attribute.INT64, kv.Value.Type(), "worker_id is the process ID")
				continue
			}
			actual[string(kv.Key)] = kv.Value.Emit()
		}
		assert.Equal(t, expected, actual, want.name)
	}
}

// recordingKoyeb records every Koyeb metric as one line.
type recordingKoyeb struct {
	mu    sync.Mutex
	lines []string
}

func (r *recordingKoyeb) add(parts ...string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lines = append(r.lines, strings.Join(parts, " "))
}

func (r *recordingKoyeb) RecordReadiness(outcome, probeKind string, _ float64) {
	r.add("readiness", outcome, probeKind)
}
func (r *recordingKoyeb) RecordCreate(path, outcome, failurePhase, region string, _ float64) {
	r.add("create", path, outcome, failurePhase, region)
}
func (r *recordingKoyeb) RecordCreatePhase(phase, outcome string, _ float64) {
	r.add("phase", phase, outcome)
}
func (r *recordingKoyeb) RecordExec(operation, outcome, exitCodeClass string, _ float64) {
	r.add("exec", operation, outcome, exitCodeClass)
}
func (r *recordingKoyeb) RecordExecRemoteDuration(operation string, _ float64) {
	r.add("remote", operation)
}
func (r *recordingKoyeb) RecordDelete(path, outcome string, _ float64) {
	r.add("delete", path, outcome)
}
func (r *recordingKoyeb) RecordAPIError(operation, errorKind string) {
	r.add("api_error", operation, errorKind)
}

func (r *recordingKoyeb) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	lines := r.lines
	r.lines = nil
	return lines
}

// TestKoyebDriverRecordsMetrics checks the calls the driver makes, in Python koyeb.py's order.
func TestKoyebDriverRecordsMetrics(t *testing.T) {
	k := newKoyeb(t)
	recorder := &recordingKoyeb{}
	s := mistral.New(mistral.Definition{Image: "test/image", InstanceType: "small", Region: "fra", NamePrefix: "test",
		TTLSeconds: 600, SetupScript: "true"}, mistral.Settings{Token: "tok", Host: k.server.URL})
	s.HTTP = k.server.Client()
	s.KoyebMetrics = recorder
	fakeClock(s)
	require.NoError(t, s.Start(context.Background(), sandbox.FirstIdentity))
	assert.Equal(t, []string{"phase sdk_create completed", "phase wait_ready completed", "readiness ready basic",
		"create workflow success none fra"}, recorder.take())
	require.NoError(t, s.RunSetupScript(context.Background()))
	assert.Equal(t, []string{"phase setup_script completed"}, recorder.take())

	_, err := s.Execute(context.Background(), sandbox.ExecuteRequest{Command: "exit 7", OperationName: "bash",
		TimeoutSeconds: 10})
	require.NoError(t, err)
	assert.Equal(t, []string{"remote bash", "exec bash success nonzero"}, recorder.take())

	// The executor drops the connection while the sandbox still exists: an error, not an API error.
	k.mu.Lock()
	k.exec = func(string) (string, int) { panic(http.ErrAbortHandler) }
	k.mu.Unlock()
	_, err = s.Execute(context.Background(), sandbox.ExecuteRequest{Command: "x", TimeoutSeconds: 10})
	require.Error(t, err)
	assert.Equal(t, []string{"exec  error na"}, recorder.take())

	require.NoError(t, s.Stop(context.Background()))
	assert.Equal(t, []string{"delete workflow success"}, recorder.take())
}

// TestKoyebDeleteOfAGoneSandbox records already_deleted and succeeds.
func TestKoyebDeleteOfAGoneSandbox(t *testing.T) {
	k := newKoyeb(t)
	recorder := &recordingKoyeb{}
	s := newSandbox(t, k)
	s.KoyebMetrics = recorder
	k.mux.HandleFunc("DELETE /v1/apps/app-1", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"code":"not_found","message":"app not found"}`))
	})
	require.NoError(t, s.Stop(context.Background()))
	assert.Equal(t, []string{"delete workflow already_deleted"}, recorder.take())
}

// TestKoyebReadinessExhausted records the exhausted probe loop and the failed create's phase.
func TestKoyebReadinessExhausted(t *testing.T) {
	k := newKoyeb(t)
	k.exec = func(string) (string, int) { return "nope\n", 0 }
	recorder := &recordingKoyeb{}
	s := mistral.New(mistral.Definition{Image: "test/image", InstanceType: "small", Region: "fra", NamePrefix: "test",
		TTLSeconds: 600, ReadinessMaxRetries: 2}, mistral.Settings{Token: "tok", Host: k.server.URL})
	s.HTTP = k.server.Client()
	s.KoyebMetrics = recorder
	fakeClock(s)
	err := s.Start(context.Background(), sandbox.FirstIdentity)
	require.EqualError(t, err, "MistralSandbox readiness probe failed")
	assert.Equal(t, []string{"phase sdk_create completed", "phase wait_ready completed", "readiness exhausted basic",
		"delete workflow success", "create workflow failure readiness_probe fra"}, recorder.take())
}

// TestKoyebUnresolvableGatewayIsRefused stops a self-hosted create whose gateway does not resolve, at gateway_check.
func TestKoyebUnresolvableGatewayIsRefused(t *testing.T) {
	k := newKoyeb(t)
	t.Setenv("KOYEB_SANDBOX_GATEWAY_URL", "http://sandbox-gateway")
	lookup := mistral.LookupHost
	mistral.LookupHost = func(context.Context, string) ([]string, error) {
		return nil, &net.DNSError{Err: "no such host", Name: "sandbox-gateway", IsNotFound: true}
	}
	defer func() { mistral.LookupHost = lookup }()
	recorder := &recordingKoyeb{}
	s := mistral.New(mistral.Definition{Image: "test/image", InstanceType: "small", Region: "fra", NamePrefix: "test",
		TTLSeconds: 600}, mistral.Settings{Token: "tok", Host: k.server.URL, SelfHosted: true})
	s.HTTP = k.server.Client()
	s.KoyebMetrics = recorder
	fakeClock(s)
	err := s.Start(context.Background(), sandbox.FirstIdentity)
	var refused *sandbox.RefusedError
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, sandbox.RefusalCreateRefused, refused.Type)
	assert.Equal(t, "MistralSandbox cannot reach its sandbox gateway http://sandbox-gateway: sandbox-gateway does not "+
		"resolve where this agent runs. A self-hosted install may serve its default gateway only inside its cluster. "+
		"Set AGENTS_SDK_MISTRAL_SANDBOX_GATEWAY_URL in the agent's environment to the install's public sandbox "+
		"gateway, such as https://sandboxes.<domain>, then restart the agent.", refused.Message)
	assert.Equal(t, []string{"phase sdk_create completed", "delete workflow success",
		"create workflow failure gateway_check fra"}, recorder.take())
}
