package telemetry

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
)

// This file is the OpenTelemetry side of the SDK's telemetry: the OTLP log exporter the datalake events go
// through (Python datalake.py's OTLP branch), and the Studio GenAI tracer of a worker's Sessions (Python
// sdk.app.worker.studio_tracing and the Observability SDK's GenAI spans).

// otlpLogExporter sends datalake events as OTLP log records over HTTP (Python the OTLP LoggingHandler on the
// "mistralai.vibe_agents.telemetry.otel" logger).
type otlpLogExporter struct {
	provider *sdklog.LoggerProvider
	logger   log.Logger
}

// NewOTLPLogExporter returns an OTLP log exporter at endpoint (Python is_otel_enabled's OTLP branch). Protocol is
// "http" or "grpc", in any case. Over gRPC the endpoint is given as it is, and the connection is insecure only for a
// loopback host, as Python's GrpcLogExporter(endpoint=..., insecure=loopback). Over HTTP, an endpoint with no scheme
// gets https://, and the logs go to its /v1/logs.
func NewOTLPLogExporter(protocol, endpoint string, _ slog.Level) (LogExporter, error) {
	var exporter sdklog.Exporter
	var err error
	switch strings.ToLower(strings.TrimSpace(protocol)) {
	case "grpc", "":
		exporter, err = newGRPCLogExporter(endpoint)
	case "http":
		target := strings.TrimSpace(endpoint)
		if !strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://") {
			target = "https://" + target
		}
		exporter, err = otlploghttp.New(context.Background(),
			otlploghttp.WithEndpointURL(strings.TrimRight(target, "/")+"/v1/logs"))
	default:
		return nil, fmt.Errorf("Invalid OTLP protocol: %s", strings.ToLower(protocol))
	}
	if err != nil {
		return nil, err
	}
	provider := sdklog.NewLoggerProvider(sdklog.WithProcessor(sdklog.NewBatchProcessor(exporter)),
		sdklog.WithResource(resource.Default()))
	return &otlpLogExporter{provider: provider, logger: provider.Logger(otelLoggerName)}, nil
}

// newGRPCLogExporter is Python's GrpcLogExporter(endpoint=endpoint, insecure=loopback): an endpoint with a scheme is
// a URL, any other a host:port.
func newGRPCLogExporter(endpoint string) (sdklog.Exporter, error) {
	target := strings.TrimSpace(endpoint)
	options := []otlploggrpc.Option{}
	if strings.Contains(target, "://") {
		options = append(options, otlploggrpc.WithEndpointURL(target))
	} else {
		options = append(options, otlploggrpc.WithEndpoint(target))
	}
	if GRPCEndpointIsLoopback(target) {
		options = append(options, otlploggrpc.WithInsecure())
	}
	return otlploggrpc.New(context.Background(), options...)
}

// GRPCEndpointIsLoopback reports whether the endpoint's host is localhost or a loopback address (Python the
// loopback check of is_otel_enabled).
func GRPCEndpointIsLoopback(endpoint string) bool {
	target := strings.TrimSpace(endpoint)
	if !strings.Contains(target, "://") {
		target = "//" + target
	}
	parsed, err := url.Parse(target)
	if err != nil {
		return false
	}
	host := strings.ToLower(strings.TrimRight(parsed.Hostname(), "."))
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// otelLoggerName names the logger the datalake's OTLP handler sits on (Python _OTEL_LOGGER_NAME).
const otelLoggerName = "mistralai.vibe_agents.telemetry.otel"

// Emit sends one event as one log record: its name is the body, its properties and envelope ids are attributes
// (Python the LoggingHandler's record.extra).
func (e *otlpLogExporter) Emit(event Event) error {
	attrs := make([]attribute.KeyValue, 0, len(event.Properties)+4)
	attrs = append(attrs, attribute.String("event.name", event.Name))
	for key, value := range event.Properties {
		attrs = append(attrs, attribute.String(key, logValue(value)))
	}
	if event.CustomerID != "" {
		attrs = append(attrs, attribute.String(logKeyCustomerID, event.CustomerID))
	}
	if event.CorrelationID != "" {
		attrs = append(attrs, attribute.String(logKeyCorrelationID, event.CorrelationID))
	}
	if event.WorkspaceID != "" {
		attrs = append(attrs, attribute.String(logKeyWorkspaceID, event.WorkspaceID))
	}
	if event.UserID != "" {
		attrs = append(attrs, attribute.String(logKeyUserID, event.UserID))
	}
	var record log.Record
	record.SetBody(attribute.StringValue(event.Name))
	record.SetTimestamp(time.Now())
	record.SetSeverity(log.SeverityInfo)
	record.AddAttributes(attrs...)
	e.logger.Emit(context.Background(), record)
	return nil
}

// Flush sends what is buffered.
func (e *otlpLogExporter) Flush(ctx context.Context) error { return e.provider.ForceFlush(ctx) }

// Close releases the exporter.
func (e *otlpLogExporter) Close() error { return e.provider.Shutdown(context.Background()) }

// logValue renders a property for a log line or an OTLP attribute (Python json.dumps of a Mapping, else the value).
func logValue(value any) string {
	switch v := value.(type) {
	case string:
		return v
	case bool:
		return strconv.FormatBool(v)
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		return strconv.FormatFloat(v, 'g', -1, 64)
	}
	encoded, _ := json.Marshal(value)
	return string(encoded)
}

// StudioTracer is the Studio GenAI tracer of a worker (Python configure_studio_genai_tracing): an isolated tracer
// provider that carries only GenAI operations, never made global, exporting spans over OTLP HTTP. Operational
// spans stay on whatever provider the embedding application configured.
type StudioTracer struct {
	provider *sdktrace.TracerProvider
	tracer   trace.Tracer
	// IncludeContent says whether spans carry prompt and response content.
	IncludeContent bool
}

// StudioTracerOptions configure a Studio tracer.
type StudioTracerOptions struct {
	// Endpoint is the OTLP trace endpoint; "" uses OTEL_EXPORTER_OTLP_TRACES_ENDPOINT, else the exporter's default.
	Endpoint string
	// Headers ride on every export, such as the service account's bearer.
	Headers map[string]string
	// ServiceName is the resource's service.name; "" for "mistralai-agents".
	ServiceName string
	// RunMode is "serve" or "run_worker" (Python StudioRunMode), recorded as mistral.agents.run_mode.
	RunMode string
	// DeploymentLocation is recorded as mistral.agents.deployment_location.
	DeploymentLocation string
	// IncludeContent says whether spans carry prompt and response content.
	IncludeContent bool
	// Insecure exports over an unencrypted connection, for a loopback endpoint.
	Insecure bool
}

// The Studio resource attributes (Python RUN_MODE_ATTRIBUTE and DEPLOYMENT_LOCATION_ATTRIBUTE).
const (
	RunModeAttribute            = "mistral.agents.run_mode"
	DeploymentLocationAttribute = "mistral.agents.deployment_location"
	// ManagedAgentServiceName is the service.name of a managed agent's Studio telemetry.
	ManagedAgentServiceName = "mistralai-agents"
)

// NewStudioTracer builds the tracer and its exporter. A failure returns an error: the worker then runs untraced.
func NewStudioTracer(options StudioTracerOptions) (*StudioTracer, error) {
	opts := []otlptracehttp.Option{
		otlptracehttp.WithHeaders(options.Headers),
	}
	if options.Endpoint != "" {
		opts = append(opts, otlptracehttp.WithEndpointURL(options.Endpoint))
	}
	if options.Insecure {
		opts = append(opts, otlptracehttp.WithInsecure())
	}
	exporter, err := otlptracehttp.New(context.Background(), opts...)
	if err != nil {
		return nil, err
	}
	serviceName := options.ServiceName
	if serviceName == "" {
		serviceName = ManagedAgentServiceName
	}
	attrs := []attribute.KeyValue{attribute.String("service.name", serviceName),
		attribute.String("service.version", agents.Version)}
	if options.RunMode != "" {
		attrs = append(attrs, attribute.String(RunModeAttribute, options.RunMode))
	}
	if options.DeploymentLocation != "" {
		attrs = append(attrs, attribute.String(DeploymentLocationAttribute, options.DeploymentLocation))
	}
	provider := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exporter),
		// Studio spans parent on the operational turn span, which an upstream ratio decision may drop: always
		// sample so they are never lost.
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
		sdktrace.WithResource(resource.NewWithAttributes("https://opentelemetry.io/schemas/1.26.0", attrs...)),
	)
	return &StudioTracer{provider: provider, tracer: provider.Tracer("mistralai-agents"), IncludeContent: options.IncludeContent}, nil
}

// StartTurn starts the span of one Turn (Python the GenAI "turn" operation).
func (t *StudioTracer) StartTurn(ctx context.Context, sessionID, turnID, agentName string) (context.Context, TurnSpan) {
	ctx, span := t.tracer.Start(ctx, "agents.turn", trace.WithAttributes(
		attribute.String("genai.session.id", sessionID), attribute.String("genai.turn.id", turnID),
		attribute.String("genai.agent.name", agentName)))
	return ctx, TurnSpan{span: span, tracer: t}
}

// TurnSpan is the span of a running Turn.
type TurnSpan struct {
	span   trace.Span
	tracer *StudioTracer
}

// End ends the Turn's span with how it ended. A zero TurnSpan, from a tracer that is not configured, ends
// nothing.
func (s TurnSpan) End(status, cause string) {
	if s.span == nil {
		return
	}
	s.span.SetAttributes(attribute.String("genai.turn.status", status), attribute.String("genai.turn.cause", cause))
	s.span.End()
}

// ModelCall records one model call of the Turn as a child span (Python the GenAI "model" operation). Content is
// recorded only when the tracer includes it.
func (s TurnSpan) ModelCall(ctx context.Context, model string, duration time.Duration, usage *Usage, err error) {
	if s.tracer == nil {
		return
	}
	_, span := s.tracer.tracer.Start(ctx, "agents.model", trace.WithAttributes(attribute.String("genai.model", model)))
	span.SetAttributes(attribute.Int64("genai.duration_ms", duration.Milliseconds()))
	if usage != nil {
		span.SetAttributes(attribute.Int64("genai.usage.input_tokens", usage.InputTokens),
			attribute.Int64("genai.usage.output_tokens", usage.OutputTokens))
	}
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
	}
	span.End()
}

// Usage is the token usage a model call reported, as the tracer records it.
type Usage struct {
	InputTokens  int64
	OutputTokens int64
}

// Shutdown flushes and releases the provider, waiting up to timeout; what is not exported by then is dropped
// (Python shutdown_studio_genai_tracing).
func (t *StudioTracer) Shutdown(timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return t.provider.Shutdown(ctx)
}

// ForceFlush sends what is buffered.
func (t *StudioTracer) ForceFlush(ctx context.Context) error { return t.provider.ForceFlush(ctx) }

// tracerOnce guards the process's Studio tracer, which a host configures once.
var (
	studioMu     sync.Mutex
	studioTracer *StudioTracer
)

// ConfigureStudio installs the process's Studio tracer, replacing the last one (Python
// configure_studio_genai_tracing). A nil tracer removes it.
func ConfigureStudio(tracer *StudioTracer) {
	studioMu.Lock()
	defer studioMu.Unlock()
	studioTracer = tracer
}

// Studio is the process's Studio tracer, or nil when none is configured.
func Studio() *StudioTracer {
	studioMu.Lock()
	defer studioMu.Unlock()
	return studioTracer
}

// ShutdownStudio flushes and releases the tracer this package configured, and forgets it. A no-op when none is
// configured, so an unconditional worker-exit call never tears down one the embedding application owns.
func ShutdownStudio(timeout time.Duration) error {
	studioMu.Lock()
	tracer := studioTracer
	studioTracer = nil
	studioMu.Unlock()
	if tracer == nil {
		return nil
	}
	return tracer.Shutdown(timeout)
}
