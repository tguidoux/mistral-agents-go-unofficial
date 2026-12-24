package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/vibehttp"
)

// This file mirrors Python mistralai.vibe_agents.sdk.transport.datalake (track / atrack, the OTLP branch and the
// log branch) and the delivery half of telemetry.py (_deliver, _post, _UsageDelivery).

// ErrTelemetry is the base of the telemetry errors. Delivery itself never returns one: they name a setup the
// caller asked about.
var ErrTelemetry = errors.New("telemetry error")

// LogExporter exports datalake events as OTLP log records (Python the OTLP LoggingHandler).
type LogExporter interface {
	// Emit sends one event.
	Emit(event Event) error
	// Flush sends what is buffered, waiting up to the context's deadline.
	Flush(ctx context.Context) error
	// Close releases the exporter.
	Close() error
}

// Tracker routes each event to the process's sink (Python datalake.track / atrack): the OTLP log exporter when
// one is configured, else a structured log line marked track=true, which the host's log pipeline ships to the
// datalake. With ConsoleTee, an exported event is also written as a log line without track, so the datalake does
// not ingest it twice.
type Tracker struct {
	// Exporter is the OTLP log exporter; nil sends the events as log lines.
	Exporter LogExporter
	// ConsoleTee repeats an exported event as a log line without track.
	ConsoleTee bool
	// Logger receives the log lines; nil for the default slog logger.
	Logger *slog.Logger
}

// NewTracker reads the DATALAKE_* settings once (Python is_otel_enabled): an OTLP exporter at
// DATALAKE_OTEL_EXPORTER_OTLP_ENDPOINT over the DATALAKE_OTEL_EXPORTER_OTLP_PROTOCOL protocol, and
// DATALAKE_CONSOLE_TEE. An exporter that cannot be built leaves the events as log lines.
func NewTracker() *Tracker { return NewTrackerIn(nil) }

// NewTrackerFromEnv is NewTracker on a given environment reader.
func NewTrackerFromEnv(getenv func(string) string) *Tracker { return NewTrackerIn(getenv) }

// NewTrackerIn builds the tracker from the environment getenv reads, or the process's when nil.
func NewTrackerIn(getenv func(string) string) *Tracker {
	if getenv == nil {
		getenv = envGet
	}
	consoleTee := isTrue(getenv(ConsoleTeeEnv))
	endpoint := strings.TrimSpace(getenv(OTLPExporterEndpointEnv))
	if endpoint == "" {
		return &Tracker{ConsoleTee: consoleTee}
	}
	exporter, err := NewOTLPLogExporter(getenv(OTLPExporterProtocolEnv), endpoint, parseLogLevel(getenv(OTLPLogLevelEnv)))
	if err != nil {
		slog.Default().Warn("The OTLP log exporter could not be configured; datalake events stay log lines",
			"error", err.Error())
		return &Tracker{ConsoleTee: consoleTee}
	}
	return &Tracker{Exporter: exporter, ConsoleTee: consoleTee}
}

// envGet reads the process's environment.
var _ = agents.Version

// envGet reads the process's environment.
var envGet = os.Getenv

// Track sends one event (Python track / atrack). It never raises: a failure is logged as telemetry.emit_failed.
func (t *Tracker) Track(ctx context.Context, event Event) {
	defer func() {
		if recovered := recover(); recovered != nil {
			t.logger().Warn(telemetryEmitFailed, "telemetry_event", event.Name, "panic", recovered)
		}
	}()
	if t == nil || !Enabled() {
		return
	}
	if t.Exporter != nil {
		if err := t.Exporter.Emit(event); err != nil {
			t.logger().Warn(telemetryEmitFailed, "telemetry_event", event.Name, "error", err.Error())
			return
		}
		if t.ConsoleTee {
			t.logger().Log(ctx, slog.LevelInfo, event.Name, logLine(event)...)
		}
		return
	}
	t.logger().Log(ctx, slog.LevelInfo, event.Name, logLine(event)...)
}

// Flush sends what the exporter buffered, when one is configured.
func (t *Tracker) Flush(ctx context.Context) error {
	if t == nil || t.Exporter == nil {
		return nil
	}
	return t.Exporter.Flush(ctx)
}

// Close releases the exporter, when one is configured.
func (t *Tracker) Close() error {
	if t == nil || t.Exporter == nil {
		return nil
	}
	return t.Exporter.Close()
}

// logger is the tracker's logger.
func (t *Tracker) logger() *slog.Logger {
	if t.Logger != nil {
		return t.Logger
	}
	return slog.Default()
}

// telemetryEmitFailed is logged when an event could not be sent (Python telemetry.emit_failed).
const telemetryEmitFailed = "telemetry.emit_failed"

// telemetryDeliveryRefused is logged the first time a status outside 2xx refuses a post (Python
// telemetry.delivery_refused).
const telemetryDeliveryRefused = "telemetry.delivery_refused"

// parseLogLevel reads DATALAKE_OTEL_LOG_LEVEL.
func parseLogLevel(value string) slog.Level {
	switch strings.ToUpper(strings.TrimSpace(value)) {
	case "DEBUG":
		return slog.LevelDebug
	case "WARN", "WARNING":
		return slog.LevelWarn
	case "ERROR":
		return slog.LevelError
	}
	return slog.LevelInfo
}

// Poster posts events to the Agents API's datalake route with a bearer token (Python telemetry._post). A status
// outside 2xx is logged once per status per process; the body is never logged.
type Poster struct {
	// ServerURL is the root the route is posted to.
	ServerURL string
	// BearerToken authenticates each post; empty posts unauthenticated.
	BearerToken string
	// HTTPClient is the client posts go through; nil for a client with the delivery timeout.
	HTTPClient *http.Client
	// Logger receives the refusals; nil for the default slog logger.
	Logger *slog.Logger

	mu     sync.Mutex
	logged map[int]bool
	owned  *http.Client
}

// NewPoster returns a poster at serverURL.
func NewPoster(serverURL, bearerToken string, httpClient *http.Client) *Poster {
	if httpClient == nil {
		httpClient = &http.Client{Timeout: DeliveryTimeout}
	}
	return &Poster{ServerURL: strings.TrimRight(serverURL, "/"), BearerToken: bearerToken, HTTPClient: httpClient,
		logged: map[int]bool{}}
}

// Post sends one event. It never retries and never switches sinks after an attempt: the event may already be
// ingested (Python _deliver).
func (p *Poster) Post(ctx context.Context, event Event) error {
	encoded, err := json.Marshal(event.wirePayload())
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.ServerURL+DatalakeEventsPath, bytes.NewReader(encoded))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", vibehttp.UserAgent)
	if p.BearerToken != "" {
		req.Header.Set("Authorization", "Bearer "+p.BearerToken)
	}
	resp, err := p.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	p.logRefused(resp.StatusCode)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return &RefusedError{StatusCode: resp.StatusCode}
	}
	return nil
}

// logRefused logs a status outside 2xx the first time this process sees it (Python _log_refused_delivery).
func (p *Poster) logRefused(status int) {
	if status >= 200 && status < 300 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.logged[status] {
		return
	}
	p.logged[status] = true
	logger := p.Logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.Warn(telemetryDeliveryRefused, "status_code", status, "endpoint", p.ServerURL+DatalakeEventsPath)
}

// Close releases the client the poster owns.
func (p *Poster) Close() {
	if p.owned != nil {
		p.owned.CloseIdleConnections()
	}
}

// RefusedError says the datalake route answered outside 2xx.
type RefusedError struct{ StatusCode int }

func (e *RefusedError) Error() string {
	return "the datalake refused the event with HTTP " + http.StatusText(e.StatusCode)
}
func (e *RefusedError) Unwrap() error { return ErrTelemetry }

// Deliver sends one event the way the process is configured to (Python _deliver): over OTLP when an exporter is
// set, else to the datalake route with the bearer token when there is one, else as a log line. It is best effort:
// a failure is dropped.
func Deliver(ctx context.Context, tracker *Tracker, poster *Poster, event Event) {
	if !Enabled() {
		return
	}
	if tracker != nil && tracker.Exporter != nil {
		tracker.Track(ctx, event)
		return
	}
	if poster != nil && poster.BearerToken != "" {
		if err := poster.Post(ctx, event); err != nil {
			var refused *RefusedError
			if !errors.As(err, &refused) {
				// The post may have failed before it was sent: the log line still ships the event.
				if tracker != nil {
					tracker.Track(ctx, event)
				}
			}
			return
		}
		return
	}
	if tracker != nil {
		tracker.Track(ctx, event)
	}
}

// UsageDelivery is the worker's bounded queue of usage events and the consumers that send them (Python
// _UsageDelivery). Delivery is not activity work: it has no result, needs no retry, and losing it loses one
// analytics row, so a model call only enqueues and the consumers send outside the activity.
type UsageDelivery struct {
	tracker *Tracker
	poster  *Poster
	queue   chan Event
	wg      sync.WaitGroup
	mu      sync.Mutex
	closed  bool
	// dropped counts the events a full or closed queue refused.
	dropped atomic.Int64
}

// NewUsageDelivery returns a delivery with its consumers running. Every call must be matched by Drain when the
// worker stops.
func NewUsageDelivery(tracker *Tracker, poster *Poster) *UsageDelivery {
	d := &UsageDelivery{tracker: tracker, poster: poster, queue: make(chan Event, MaxQueuedUsageEvents)}
	for range UsageDeliveryConsumers {
		d.wg.Add(1)
		go d.consume()
	}
	return d
}

// Submit queues one event without waiting; a full queue, or a drained delivery, drops it.
func (d *UsageDelivery) Submit(event Event) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		d.dropped.Add(1)
		return
	}
	select {
	case d.queue <- event:
	default:
		d.dropped.Add(1)
	}
}

// DroppedEvents is how many events the queue refused.
func (d *UsageDelivery) DroppedEvents() int64 { return d.dropped.Load() }

// Drain sends the queued events for up to UsageDrainTimeout, then stops the consumers and drops what is left.
// It is safe to call more than once.
func (d *UsageDelivery) Drain() {
	d.mu.Lock()
	if d.closed {
		d.mu.Unlock()
		return
	}
	d.closed = true
	close(d.queue)
	d.mu.Unlock()
	done := make(chan struct{})
	go func() {
		d.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(UsageDrainTimeout):
	}
}

func (d *UsageDelivery) consume() {
	defer d.wg.Done()
	for event := range d.queue {
		Deliver(context.Background(), d.tracker, d.poster, event)
	}
}
