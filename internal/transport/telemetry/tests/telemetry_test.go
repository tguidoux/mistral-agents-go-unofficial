package tests

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tguidoux/mistralai-agents-go/agents"
	"github.com/tguidoux/mistralai-agents-go/internal/transport/telemetry"
)

// logRecorder captures the structured lines a logger writes.
type logRecorder struct {
	mu    sync.Mutex
	lines []string
	attrs []map[string]any
}

func (r *logRecorder) build() *slog.Logger {
	return slog.New(slog.NewJSONHandler(writerFunc(func(p []byte) (int, error) {
		var decoded map[string]any
		_ = json.Unmarshal(p, &decoded)
		r.mu.Lock()
		defer r.mu.Unlock()
		message, _ := decoded["msg"].(string)
		r.lines = append(r.lines, message)
		r.attrs = append(r.attrs, decoded)
		return len(p), nil
	}), nil))
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func (r *logRecorder) snapshot() ([]string, []map[string]any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.lines...), append([]map[string]any(nil), r.attrs...)
}

func TestCompletionDoneEventCarriesTheUsageAndLeavesOutWhatIsAbsent(t *testing.T) {
	event := telemetry.CompletionDone{SessionID: "s1", TurnID: "t1", ActionID: "a1", Model: "mistral-small",
		Provider: "mistral", Purpose: "agent", CallType: "stream", Status: telemetry.StatusSuccess, DurationMs: 120,
		InputTokens: 10, OutputTokens: 5, CacheReadTokens: 2, CorrelationID: "c1", CustomerID: "cust"}.Event()
	assert.Equal(t, telemetry.EventCompletionDone, event.Name)
	assert.Equal(t, "s1", event.Properties["session_id"])
	assert.EqualValues(t, 10, event.Properties["input_tokens"])
	assert.EqualValues(t, 2, event.Properties["cache_read_tokens"])
	assert.Equal(t, agents.Version, event.Properties["sdk_version"])
	assert.Equal(t, "c1", event.CorrelationID)
	assert.Equal(t, "cust", event.CustomerID)
	// A property the provider did not report is left out, never sent as a guess.
	_, hasTotal := event.Properties["total_tokens"]
	assert.False(t, hasTotal, "no total when the provider reported none")
	_, hasParent := event.Properties["parent_session_id"]
	assert.False(t, hasParent)
	_, hasError := event.Properties["error_type"]
	assert.False(t, hasError)
}

func TestTurnDoneEventScopesTheSession(t *testing.T) {
	scope := telemetry.TelemetrySessionScope{SessionID: "s1", RootSessionID: "s1", AgentID: "ag", AgentName: "bot",
		ApplicationID: "app", CustomerID: "cust"}
	event := telemetry.TurnDone{Scope: scope, TurnID: "t1", Status: telemetry.StatusError, Cause: "provider",
		Code: "model_rejected", DurationMs: 900, TurnStartedTimestampMs: 1000, SessionBootstrapMs: -1}.Event()
	assert.Equal(t, telemetry.EventTurnDone, event.Name)
	assert.Equal(t, "bot", event.Properties["agent_name"])
	assert.Equal(t, "provider", event.Properties["cause"])
	assert.Equal(t, "model_rejected", event.Properties["code"])
	assert.Equal(t, "cust", event.CustomerID)
	_, hasBootstrap := event.Properties["session_bootstrap_ms"]
	assert.False(t, hasBootstrap, "a Turn the Session was not started with has no bootstrap time")
}

func TestCompactionCorrelationIDIsStableAndScoped(t *testing.T) {
	first := telemetry.CompactionCorrelationID("s1", "c1")
	assert.Equal(t, first, telemetry.CompactionCorrelationID("s1", "c1"), "a retried report sends the same key")
	assert.NotEqual(t, first, telemetry.CompactionCorrelationID("s1", "c2"))
	assert.NotEqual(t, first, telemetry.CompactionCorrelationID("s2", "c1"))
	assert.Len(t, first, 32)
}

func TestInboundEventOutcomeVocabulary(t *testing.T) {
	cases := map[telemetry.InboundEventResult][2]string{
		telemetry.InboundHandled:       {"handled", ""},
		telemetry.InboundDropped:       {"dropped", ""},
		telemetry.InboundEventRefused:  {"refused", "event_refused"},
		telemetry.InboundPromptRefused: {"refused", "prompt_refused"},
		telemetry.InboundStateTooLarge: {"refused", "state_too_large"},
		telemetry.InboundTimeout:       {"failed", "timeout"},
		telemetry.InboundHandlerError:  {"failed", "handler_error"},
	}
	for result, expected := range cases {
		event := telemetry.InboundEventDone{SessionID: "s", AgentName: "a", InboundID: "in", InboundEventID: "digest",
			Result: result}.Event()
		assert.Equal(t, expected[0], event.Properties["outcome"], result)
		if expected[1] == "" {
			assert.NotContains(t, event.Properties, "error_type", result)
		} else {
			assert.Equal(t, expected[1], event.Properties["error_type"], result)
		}
		expectedStatus := telemetry.StatusSuccess
		if expected[1] != "" {
			expectedStatus = telemetry.StatusError
		}
		assert.Equal(t, expectedStatus, event.Properties["status"], result)
		// The dedup key itself is never a property.
		for key := range event.Properties {
			assert.NotEqual(t, "dedup_key", key)
		}
	}
}

func TestTrackerWritesATrackLineWithoutAnExporter(t *testing.T) {
	recorder := &logRecorder{}
	tracker := &telemetry.Tracker{Logger: recorder.build()}
	tracker.Track(context.Background(), telemetry.SessionStarted("s1", "bot"))
	lines, attrs := recorder.snapshot()
	require.Len(t, lines, 1)
	assert.Equal(t, telemetry.EventSessionStarted, lines[0])
	assert.Equal(t, true, attrs[0]["track"])
	properties, ok := attrs[0]["properties"].(map[string]any)
	require.True(t, ok)
	assert.Equal(t, "s1", properties["session_id"])
	assert.Equal(t, "local", properties["session_mode"])
}

func TestTrackerIsSilentWhenTelemetryIsDisabled(t *testing.T) {
	t.Setenv(telemetry.EnabledEnv, "0")
	recorder := &logRecorder{}
	tracker := &telemetry.Tracker{Logger: recorder.build()}
	tracker.Track(context.Background(), telemetry.SessionStarted("s1", "bot"))
	lines, _ := recorder.snapshot()
	assert.Empty(t, lines)
}

func TestTrackerFromEnvKeepsLogLinesForTheGrpcProtocol(t *testing.T) {
	// Python's default protocol is gRPC, which ships no exporter in this SDK: the events stay log lines.
	tracker := telemetry.NewTrackerFromEnv(func(string) string { return "" })
	assert.Nil(t, tracker.Exporter, "no endpoint: log lines")
	tracker = telemetry.NewTrackerFromEnv(func(name string) string {
		if name == telemetry.OTLPExporterEndpointEnv {
			return "https://telemetry.example.com"
		}
		return "grpc"
	})
	assert.Nil(t, tracker.Exporter, "grpc: no exporter in this build")
}

func TestPosterPostsTheWirePayloadAndLogsARefusedStatusOnce(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	var statuses []int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, telemetry.DatalakeEventsPath, r.URL.Path)
		assert.Equal(t, "Bearer tok", r.Header.Get("Authorization"))
		assert.Equal(t, "mistralai-agents/"+agents.Version, r.Header.Get("User-Agent"))
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		bodies = append(bodies, body)
		status := statuses[len(bodies)-1]
		mu.Unlock()
		w.WriteHeader(status)
	}))
	defer server.Close()
	statuses = []int{http.StatusAccepted, http.StatusForbidden, http.StatusForbidden}
	recorder := &logRecorder{}
	poster := telemetry.NewPoster(server.URL, "tok", server.Client())
	poster.Logger = recorder.build()
	event := telemetry.CompletionDone{SessionID: "s1", CustomerID: "cust", ActionID: "a"}.Event()
	require.NoError(t, poster.Post(context.Background(), event))
	var refused *telemetry.RefusedError
	err := poster.Post(context.Background(), event)
	require.ErrorAs(t, err, &refused)
	assert.Equal(t, http.StatusForbidden, refused.StatusCode)
	assert.ErrorIs(t, err, telemetry.ErrTelemetry)
	require.ErrorAs(t, poster.Post(context.Background(), event), &refused)

	mu.Lock()
	require.Len(t, bodies, 3)
	assert.Equal(t, telemetry.EventCompletionDone, bodies[0]["event"])
	properties := bodies[0]["properties"].(map[string]any)
	assert.Equal(t, "cust", properties["customer_id"], "the customer id joins the properties on the wire")
	mu.Unlock()
	_, attrs := recorder.snapshot()
	var refusals int
	for _, attr := range attrs {
		if attr["msg"] == "telemetry.delivery_refused" {
			refusals++
		}
	}
	assert.Equal(t, 1, refusals, "a refused status is logged once per process")
}

func TestDeliverPrefersTheExporterThenThePosterThenTheLog(t *testing.T) {
	t.Setenv(telemetry.EnabledEnv, "1")
	event := telemetry.SessionStarted("s", "a")
	// A poster with a token posts; one without falls back to the tracker's log line.
	var posted int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		posted++
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()
	recorder := &logRecorder{}
	tracker := &telemetry.Tracker{Logger: recorder.build()}
	telemetry.Deliver(context.Background(), tracker, telemetry.NewPoster(server.URL, "tok", server.Client()), event)
	assert.Equal(t, 1, posted)
	lines, _ := recorder.snapshot()
	assert.Empty(t, lines, "a posted event is not also logged")
	telemetry.Deliver(context.Background(), tracker, telemetry.NewPoster(server.URL, "", server.Client()), event)
	assert.Equal(t, 1, posted, "no token: nothing is posted")
	lines, _ = recorder.snapshot()
	assert.Len(t, lines, 1, "the event is logged instead")
}

func TestUsageDeliverySendsWhatItTookAndDrains(t *testing.T) {
	t.Setenv(telemetry.EnabledEnv, "1")
	recorder := &logRecorder{}
	tracker := &telemetry.Tracker{Logger: recorder.build()}
	delivery := telemetry.NewUsageDelivery(tracker, nil)
	// A blocked consumer makes the queue fill, so the bound is what decides what is kept.
	for i := 0; i < telemetry.MaxQueuedUsageEvents+50; i++ {
		delivery.Submit(telemetry.SessionStarted("s", "a"))
	}
	delivery.Drain()
	lines, _ := recorder.snapshot()
	assert.Greater(t, len(lines), 0, "the events the queue kept are sent")
	assert.Less(t, len(lines), telemetry.MaxQueuedUsageEvents+50, "a full queue drops the rest")
}

func TestAgentRegistrationFailedClassifiesTheError(t *testing.T) {
	cases := []struct {
		err   error
		kind  telemetry.RegistrationErrorType
		code  int
		sends bool
	}{
		{statusError(409), telemetry.RegistrationConflict, 409, true},
		{statusError(400), telemetry.RegistrationInvalidRequest, 400, true},
		{statusError(503), telemetry.RegistrationServerError, 503, true},
		{statusError(418), telemetry.RegistrationHTTPError, 418, true},
		{statusError(401), "", 401, false},
		{errors.New("boom"), telemetry.RegistrationUnknownError, 0, true},
	}
	for _, c := range cases {
		event, ok := telemetry.AgentRegistrationFailed(c.err, "bot", "bot", telemetry.HostingSelfHosted)
		assert.Equal(t, c.sends, ok, c.err)
		if !ok {
			continue
		}
		assert.Equal(t, c.kind, event.Properties["error_type"], c.err)
		assert.Equal(t, telemetry.HostingSelfHosted, event.Properties["worker_hosting"])
		if c.code != 0 {
			assert.Equal(t, c.code, event.Properties["http_status_code"])
		}
		assert.NotContains(t, event.Properties, "message", "the control plane's message is never sent")
	}
}

type statusError int

func (s statusError) Error() string   { return "status error" }
func (s statusError) StatusCode() int { return int(s) }

func TestServerURLReadsTheSettingThenTheMistralRoot(t *testing.T) {
	assert.Equal(t, "https://dl.example.com", telemetry.ServerURLIn(func(name string) string {
		if name == telemetry.ServerURLEnv {
			return "https://dl.example.com/"
		}
		return ""
	}))
	assert.Equal(t, "https://api.mistral.ai", telemetry.ServerURLIn(func(string) string { return "" }))
	assert.Equal(t, "https://eu.example.com", telemetry.ServerURLIn(func(name string) string {
		if name == "MISTRAL_API_URL" {
			return "https://eu.example.com/"
		}
		return ""
	}))
}
