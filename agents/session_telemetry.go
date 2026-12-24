package agents

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/vibehttp"
)

// sessionTelemetry delivers the agents.session_started event of a local root session (Python transport.telemetry
// LocalSessionTelemetry): in the background, so the session never waits for it, and drained when the runtime
// closes. internal/transport/telemetry, the datalake package of the worker, imports this package, so this is its
// own small copy of Python _deliver for the one event a local session sends.
type sessionTelemetry struct {
	mu      sync.Mutex
	pending sync.WaitGroup
	client  *http.Client
}

const (
	sessionStartedEvent       = "agents.session_started"
	datalakeEventsPath        = "/v1/datalake/events"
	sessionTelemetryTimeout   = 5 * time.Second
	telemetryServerURLEnv     = "AGENTS_SDK_TELEMETRY_SERVER_URL"
	datalakeOTLPEndpointEnv   = "DATALAKE_OTEL_EXPORTER_OTLP_ENDPOINT"
	serviceAccountTokenEnv    = "MISTRAL_SA_TOKEN_PATH"
	mistralAPIKeyEnv          = "MISTRAL_API_KEY"
	defaultMistralAPIRootURL  = "https://api.mistral.ai"
	sessionTelemetryLogMarker = "track"
)

// started delivers the event of a session that opened, unless telemetry is off.
func (t *sessionTelemetry) started(sessionID, agentName string) {
	if !telemetryEnabled() {
		return
	}
	properties := map[string]any{"session_id": sessionID, "agent_name": agentName, "session_mode": "local",
		"sdk_version": Version}
	t.pending.Add(1)
	go func() {
		defer t.pending.Done()
		defer func() { _ = recover() }()
		t.deliver(properties)
	}()
}

// deliver posts the event to the datalake route with the process's bearer token (Python _deliver). With an OTLP
// endpoint configured, or without a token, the event is a structured log line marked track=true, which the host's
// log pipeline ships (Python atrack's log branch; this copy has no OTLP exporter).
func (t *sessionTelemetry) deliver(properties map[string]any) {
	token := bearerToken()
	if strings.TrimSpace(os.Getenv(datalakeOTLPEndpointEnv)) != "" || token == "" {
		slog.Default().Info(sessionStartedEvent, sessionTelemetryLogMarker, true, "properties", properties)
		return
	}
	body, err := json.Marshal(map[string]any{"event": sessionStartedEvent, "properties": properties})
	if err != nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), sessionTelemetryTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, telemetryServerURL()+datalakeEventsPath,
		bytes.NewReader(body))
	if err != nil {
		return
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("User-Agent", vibehttp.UserAgent)
	t.mu.Lock()
	if t.client == nil {
		t.client = &http.Client{Timeout: sessionTelemetryTimeout}
	}
	client := t.client
	t.mu.Unlock()
	response, err := client.Do(request)
	if err != nil {
		return
	}
	defer response.Body.Close()
	_, _ = io.Copy(io.Discard, response.Body)
}

// drain waits for the deliveries under way (Python LocalSessionTelemetry.close).
func (t *sessionTelemetry) drain() { t.pending.Wait() }

// bearerToken is the process's Mistral bearer token (Python get_token_provider): the service account token file
// at MISTRAL_SA_TOKEN_PATH, else MISTRAL_API_KEY; "" for none.
func bearerToken() string {
	if path := strings.TrimSpace(os.Getenv(serviceAccountTokenEnv)); path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(data))
	}
	return strings.TrimSpace(os.Getenv(mistralAPIKeyEnv))
}

// telemetryServerURL is the root the datalake route is posted to (Python TelemetrySettings.telemetry_server_url):
// AGENTS_SDK_TELEMETRY_SERVER_URL, else the Mistral API root.
func telemetryServerURL() string {
	for _, name := range []string{telemetryServerURLEnv, "MISTRAL_API_URL", "MISTRAL_SERVER_URL"} {
		if value := strings.TrimSpace(os.Getenv(name)); value != "" {
			return strings.TrimRight(value, "/")
		}
	}
	return defaultMistralAPIRootURL
}
