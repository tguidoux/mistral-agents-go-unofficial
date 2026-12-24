package tests

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/worker"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

func TestSessionCompletionsCallTheGatewayAsTheCaller(t *testing.T) {
	var mu sync.Mutex
	var seen []http.Header
	gateway := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Clone())
		mu.Unlock()
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"id":"x","model":"m","choices":[{"index":0,"delta":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`+"\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer gateway.Close()
	reads := 0
	reader := &worker.CompletionHeadersReader{Read: func(_ context.Context, customerID, userID string) (map[string]string, error) {
		mu.Lock()
		defer mu.Unlock()
		reads++
		return map[string]string{"x-internal-org-tier": fmt.Sprintf("t%d", reads)}, nil
	}}
	env := map[string]string{worker.UseIdentityHeadersEnv: "true", worker.CompletionGatewayAPIBaseEnv: gateway.URL + "/v1"}

	agent, err := agents.New("mistral-small-latest", agents.WithBuiltins(*agents.BuiltinsNone()))
	require.NoError(t, err)
	reader2 := sdkmetric.NewManualReader()
	metrics := worker.NewRuntimeMetrics(sdkmetric.NewMeterProvider(sdkmetric.WithReader(reader2)), func() bool { return true })
	opts := worker.WithCompletionIdentityForTest(worker.Options{Agent: agent, IdleTimeoutSeconds: 3600, RuntimeMetrics: metrics},
		func(name string) string { return env[name] }, reader)
	testEnv := newEnv(t, opts)
	testEnv.RegisterDelayedCallback(func() {
		testEnv.SignalWorkflow("submit_command", &sessionworkflow.SystemCommand{Type: "system", Action: "stop"})
	}, time.Second)
	start := startInput(agent, "hi")
	start.Principal = &sessionworkflow.Principal{CustomerID: "cust", OrganizationID: "org", WorkspaceID: "ws", UserID: "user"}
	testEnv.ExecuteWorkflow(testSessionWorkflow, start)
	require.NoError(t, testEnv.GetWorkflowError())

	// The attempt is labelled with the call's real provider and the history mode the harness ran it with.
	attempt := metricNames(t, reader2)["agents_platform.agent_runtime.llm_completion.duration_seconds"][0].(map[string]any)
	assert.Equal(t, "mistral-small-latest", attempt["model"], "a Mistral model keeps its label")
	assert.Equal(t, "off", attempt["completion_history_mode"])

	mu.Lock()
	defer mu.Unlock()
	// The harness test TestMistralProviderReadsItsHeadersBeforeEachCall proves a read per call.
	require.Len(t, seen, 1, "the Turn's model call went to the gateway")
	assert.Equal(t, 1, reads, "the customer's flags are read for the call")
	headers := seen[0]
	assert.Empty(t, headers.Get("Authorization"), "the identity headers are the only credential")
	assert.Equal(t, "cust", headers.Get("x-consumer-custom-id"))
	assert.Equal(t, "user", headers.Get("x-user-id"))
	assert.Equal(t, "vibe", headers.Get("x-internal-key-scope"))
	assert.Equal(t, "t1", headers.Get("x-internal-org-tier"), "the call carries the flags read for it")
}
