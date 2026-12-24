package tests

import (
	"context"
	"encoding/json"
	"sort"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/worker"
)

// What Python 1.2.1's runtime_metrics recorded for the same calls on an in-memory reader, worker_id and version
// left out (oracle virtualenv, AGENTS_SDK_RUNTIME_METRICS_ENABLED=true).
const runtimeMetricsOracle = `[["agents_platform.agent_runtime.agent_loop.started", "", "Agent loop started.", {"service": "agent_runtime", "agent_engine": "agents_sdk"}, 1], ["agents_platform.agent_runtime.completion_org_tier.resolved", "{resolution}", "Completion band reads from the customer's metadata, by outcome and forwarded band.", {"service": "agent_runtime", "agent_engine": "agents_sdk", "outcome": "resolved", "band": "t3"}, 1], ["agents_platform.agent_runtime.continue_as_new.input_bytes", "By", "Size of a Session's continue-as-new input as the worker's codec sends it to Temporal. outcome=refused: over Temporal's payload limit, so the Session ended failed instead. Not recorded when the worker offloads payloads.", {"service": "agent_runtime", "agent_engine": "agents_sdk", "outcome": "continued"}, [300000, 1, [65536, 131072, 262144, 524288, 1048576, 1572864, 1835008, 2097152, 3145728, 4194304, 8388608]]], ["agents_platform.agent_runtime.continue_as_new.requested", "", "Continue-as-new requested, as history grows or to move to the current build (upgrade).", {"service": "agent_runtime", "agent_engine": "agents_sdk", "upgrade": "true"}, 1], ["agents_platform.agent_runtime.sandbox.create.duration_seconds", "s", "Sandbox creates for a Session, by sandbox, source, outcome, bounded reason and replacement.", {"service": "agent_runtime", "agent_engine": "agents_sdk", "sandbox": "koyeb", "source": "turn", "outcome": "created", "reason": "none", "replacement": "true"}, [3.0, 1, [0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0, 10.0, 30.0, 60.0, 120.0, 300.0, 600.0, 1800.0]]], ["agents_platform.agent_runtime.sandbox.delete_failures", "{delete}", "Sandbox deletes that failed at a Session's end, by sandbox and error: the sandbox stays up until its lifetime ends.", {"service": "agent_runtime", "agent_engine": "agents_sdk", "sandbox": "koyeb", "error_type": "TimeoutError"}, 1], ["agents_platform.agent_runtime.sandbox.exec.duration_seconds", "s", "Sandbox command executions, by sandbox and outcome.", {"service": "agent_runtime", "agent_engine": "agents_sdk", "sandbox": "koyeb", "outcome": "completed"}, [0.2, 1, [0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0, 10.0, 30.0, 60.0, 120.0, 300.0, 600.0, 1800.0]]], ["agents_platform.agent_runtime.sandbox.provisioning.duration_seconds", "s", "Sandboxes provisioned after Session open, on first use or as a replacement, while a sandbox operation waits: by sandbox, outcome, failed stage and replacement.", {"service": "agent_runtime", "agent_engine": "agents_sdk", "sandbox": "koyeb", "outcome": "ready", "stage": "none", "replacement": "false"}, [12.0, 1, [0.05, 0.1, 0.25, 0.5, 1.0, 2.5, 5.0, 10.0, 30.0, 60.0, 120.0, 300.0, 600.0, 1800.0]]], ["agents_platform.agent_runtime.sandbox.replacements", "{replacement}", "Ready sandboxes a Session marked lost for replacement, by sandbox and reason.", {"service": "agent_runtime", "agent_engine": "agents_sdk", "sandbox": "blokhus", "reason": "lost"}, 1], ["agents_platform.agent_runtime.session.bootstrap.duration_seconds", "s", "Time from persisted session creation until the first LLM completion request starts.", {"service": "agent_runtime", "agent_engine": "agents_sdk"}, [1.5, 1, [0.1, 0.25, 0.5, 1.0, 2.5, 5.0, 10.0, 30.0, 60.0, 120.0, 300.0, 600.0, 900.0, 1800.0, 3600.0]]], ["agents_platform.agent_runtime.skill.loads", "{load}", "Skills the skill tool loaded, by where their files came from.", {"service": "agent_runtime", "agent_engine": "agents_sdk", "source": "registry"}, 1], ["agents_platform.agent_runtime.user_org_tier.reads", "{read}", "Reads of a root Session run's user's completion band, by outcome and answered band.", {"service": "agent_runtime", "agent_engine": "agents_sdk", "outcome": "failed", "band": ""}, 1]]`

func collect(t *testing.T, reader *sdkmetric.ManualReader) []any {
	t.Helper()
	var data metricdata.ResourceMetrics
	require.NoError(t, reader.Collect(context.Background(), &data))
	var out []any
	for _, scope := range data.ScopeMetrics {
		assert.Equal(t, "agent_runtime", scope.Scope.Name)
		for _, m := range scope.Metrics {
			switch d := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, p := range d.DataPoints {
					out = append(out, []any{m.Name, m.Unit, m.Description, labels(p.Attributes.ToSlice()), p.Value})
				}
			case metricdata.Histogram[float64]:
				for _, p := range d.DataPoints {
					out = append(out, []any{m.Name, m.Unit, m.Description, labels(p.Attributes.ToSlice()),
						[]any{p.Sum, p.Count, p.Bounds}})
				}
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].([]any)[0].(string) < out[j].([]any)[0].(string) })
	return out
}

func TestRuntimeMetricsMatchPython(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	provider := sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader))
	metrics := worker.NewRuntimeMetrics(provider, func() bool { return true })
	metrics.RecordAgentLoopStarted()
	metrics.RecordContinueAsNewRequested(true)
	metrics.RecordContinueAsNewInput(300000, "continued")
	metrics.RecordSessionBootstrap(1.5)
	metrics.RecordCompletionOrgTier("resolved", "t3")
	metrics.RecordUserOrgTierRead("failed", "")
	metrics.RecordSandboxProvisioning("koyeb", "ready", "none", false, 12.0)
	metrics.RecordSandboxReplacement("blokhus", "lost")
	metrics.RecordSandboxDeleteFailure("koyeb", "TimeoutError")
	metrics.RecordSandboxCreate("koyeb", "turn", "created", "none", true, 3.0)
	metrics.RecordSandboxExec("koyeb", "completed", 0.2)
	metrics.RecordSkillLoad("registry")
	got, err := json.Marshal(collect(t, reader))
	require.NoError(t, err)
	assert.JSONEq(t, runtimeMetricsOracle, string(got))
}

func TestRuntimeMetricsGatedSamplesNeedTheSwitch(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	metrics := worker.NewRuntimeMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)), func() bool { return false })
	metrics.RecordCompletionOrgTier("resolved", "t3")
	metrics.RecordAgentLoopStarted()
	out := collect(t, reader)
	require.Len(t, out, 1, "only the ungated metric records")
	assert.Equal(t, "agents_platform.agent_runtime.agent_loop.started", out[0].([]any)[0])
}

// The labels Python 1.2.1 gave the same inputs: ["mistral-large", "other", "other", "rate_limited", "unavailable",
// "rejected", "unknown", "unknown", "agents_sdk"].
func TestRuntimeMetricLabelsMatchPython(t *testing.T) {
	assert.Equal(t, []string{"mistral-large", "other", "other", "rate_limited", "unavailable", "rejected", "unknown",
		"unknown", "agents_sdk"}, []string{worker.ModelLabel("mistral", "mistral-large"), worker.ModelLabel("mistral", "ft:abc"),
		worker.ModelLabel("openai", "gpt"), worker.ProviderStatus(429), worker.ProviderStatus(503), worker.ProviderStatus(404),
		worker.ProviderStatus(0), worker.ProviderStatus(302), worker.AgentEngine})
	assert.Equal(t, "completion_provider_rate_limited", worker.ErrorTypeLabel("completion_provider", 429))
	assert.Equal(t, "completion_timeout", worker.ErrorTypeLabel("completion_timeout", 0))
	assert.Equal(t, "other", worker.ErrorTypeLabel("weird", 0))
	assert.Equal(t, "none", worker.ErrorTypeLabel("", 0))
}

func TestWorkflowRuntimeMetricsTimesTheTurnItDrives(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	metrics := worker.NewRuntimeMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)), func() bool { return true })
	now := int64(1000)
	owed := true
	run := &worker.WorkflowRuntimeMetrics{Metrics: metrics, NowUnixMs: func() int64 { return now },
		SessionCreatedAtUnixMs: func() int64 { return 500 }, TurnsToDrive: func() []string { return []string{"t1"} },
		ActiveTurnID: func() string { return "" }, BootstrapOwed: func() bool { return owed },
		Measured: func(string) { owed = false }}
	run.RunStarted(true)
	run.TurnSeen("t1")
	run.ToolCalls.ToolStarted("t1", "a1")
	run.ToolCalls.ToolStarted("t1", "a1")
	run.ToolCalls.ToolStarted("t1", "a2")
	now = 4000
	run.TurnFinished("t1", "completed")
	out := collect(t, reader)
	byName := map[string][]any{}
	for _, row := range out {
		byName[row.([]any)[0].(string)] = row.([]any)
	}
	turn := byName["agents_platform.agent_runtime.agent_turn.duration_seconds"][4].([]any)
	assert.Equal(t, 3.0, turn[0])
	tools := byName["agents_platform.agent_runtime.agent_turn.tool_calls"][4].([]any)
	assert.Equal(t, 2.0, tools[0], "a tool call counts once per action")
	bootstrap := byName["agents_platform.agent_runtime.session.bootstrap.duration_seconds"][4].([]any)
	assert.Equal(t, 0.5, bootstrap[0])
}

func labels(kvs []attribute.KeyValue) map[string]any {
	out := map[string]any{}
	for _, kv := range kvs {
		key := string(kv.Key)
		if key == "worker_id" || key == "version" {
			continue
		}
		out[key] = kv.Value.Emit()
	}
	return out
}
