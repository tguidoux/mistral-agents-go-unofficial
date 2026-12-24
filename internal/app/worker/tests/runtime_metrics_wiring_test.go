package tests

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.temporal.io/sdk/client"

	agentstesting "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/worker"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox/mistral"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

func metricNames(t *testing.T, reader *sdkmetric.ManualReader) map[string][]any {
	t.Helper()
	names := map[string][]any{}
	for _, sample := range collect(t, reader) {
		row := sample.([]any)
		names[row[0].(string)] = append(names[row[0].(string)], row[3])
	}
	return names
}

func TestWorkerStartObservesKoyebSandboxes(t *testing.T) {
	t.Cleanup(func() { mistral.SetKoyebMetrics(nil) })
	mistral.SetKoyebMetrics(nil)
	reader := sdkmetric.NewManualReader()
	enabled := false
	metrics := worker.NewRuntimeMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)), func() bool { return enabled })
	lazy, err := client.NewLazyClient(client.Options{HostPort: "127.0.0.1:1"})
	require.NoError(t, err)
	agent, _ := scriptedAgent(t)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_ = worker.RunWithClientForTest(ctx, lazy, worker.Options{Agent: agent, RuntimeMetrics: metrics})

	koyeb := mistral.CurrentKoyebMetrics()
	koyeb.RecordAPIError(mistral.OperationExec, "server_5xx")
	assert.Empty(t, collect(t, reader), "the Koyeb samples follow the runtime metrics switch")
	enabled = true
	koyeb.RecordAPIError(mistral.OperationExec, "server_5xx")
	assert.Contains(t, metricNames(t, reader), "agents_platform.agent_runtime.sandbox.koyeb.api_errors")
}

func TestHarnessModelAttemptsReachTheRuntimeMetrics(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	metrics := worker.NewRuntimeMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)), func() bool { return true })
	agent, _ := scriptedAgent(t, agentstesting.Reply("Hello!"))
	env := newEnv(t, worker.Options{Agent: agent, IdleTimeoutSeconds: 3600, RuntimeMetrics: metrics})
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow("submit_command", &sessionworkflow.SystemCommand{Type: "system", Action: "stop"})
	}, time.Second)
	env.ExecuteWorkflow(testSessionWorkflow, startInput(agent, "hi"))
	require.NoError(t, env.GetWorkflowError())

	names := metricNames(t, reader)
	require.Contains(t, names, "agents_platform.agent_runtime.llm_completion.duration_seconds")
	attrs := names["agents_platform.agent_runtime.llm_completion.duration_seconds"][0].(map[string]any)
	assert.Equal(t, "completed", attrs["outcome"])
	assert.Equal(t, "stop", attrs["stop_reason"])
	assert.Equal(t, "none", attrs["error_type"])
	assert.Contains(t, names, "agents_platform.agent_runtime.llm_completion.time_to_first_token_seconds")
}

func TestSessionWorkflowOwnsItsRunMetrics(t *testing.T) {
	reader := sdkmetric.NewManualReader()
	metrics := worker.NewRuntimeMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader)), func() bool { return true })
	agent, _ := scriptedAgent(t, agentstesting.Reply("Hello!"))
	env := newEnv(t, worker.Options{Agent: agent, IdleTimeoutSeconds: 3600, RuntimeMetrics: metrics})
	env.RegisterDelayedCallback(func() {
		env.SignalWorkflow("submit_command", &sessionworkflow.SystemCommand{Type: "system", Action: "stop"})
	}, time.Second)
	env.ExecuteWorkflow(testSessionWorkflow, startInput(agent, "hi"))
	require.NoError(t, env.GetWorkflowError())

	names := metricNames(t, reader)
	assert.Contains(t, names, "agents_platform.agent_runtime.agent_loop.started", "RunStarted")
	assert.Contains(t, names, "agents_platform.agent_runtime.session.bootstrap.duration_seconds",
		"the first Turn measures the Session's bootstrap")
	require.Contains(t, names, "agents_platform.agent_runtime.agent_turn.duration_seconds", "TurnSeen + TurnFinished")
	assert.Equal(t, "completed", names["agents_platform.agent_runtime.agent_turn.duration_seconds"][0].(map[string]any)["outcome"])
	assert.Contains(t, names, "agents_platform.agent_runtime.agent_turn.tool_calls")
}
