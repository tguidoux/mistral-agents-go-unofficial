package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/worker"
	"go.temporal.io/sdk/workflow"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// Options configure a worker (Python run_worker / serve's arguments and the AGENTS_SDK_* settings).
type Options struct {
	// Agent is the agent the worker serves. A shared worker (SharedWorker) leaves it nil and compiles the agent
	// each Session's start input names.
	Agent *agents.Agent
	// WorkflowName overrides the agent's name as the Workflow type; "" for the agent's name.
	WorkflowName string
	// DeploymentName is the deployment the worker serves under; "" for the agent's name.
	DeploymentName string
	// TemporalAddress is the Temporal frontend's host:port; "" for "localhost:7233".
	TemporalAddress string
	// Namespace is the Temporal namespace; "" for "default".
	Namespace string
	// TaskQueue is the queue the worker polls; "" for the deployment name.
	TaskQueue string
	// APIKey authenticates the calls to the Agents API (the Sessions control plane); "" for MISTRAL_API_KEY.
	APIKey string
	// AgentsAPIURL is the root of the Agents API, such as https://api.mistral.ai/v2/agents; "" for the Agents API
	// behind the Temporal address's environment, which a managed deployment always receives.
	AgentsAPIURL string
	// Identity is the worker's identity; "" for a generated one.
	Identity string
	// SharedWorker runs the shared worker, which serves the data-only agent each Session's start input names
	// (Python run_shared_worker).
	SharedWorker bool
	// LifetimeLimitSeconds bounds a Session's lifetime; 0 for 24 hours.
	LifetimeLimitSeconds float64
	// IdleTimeoutSeconds bounds a Session's inactivity between inputs; 0 for 30 minutes.
	IdleTimeoutSeconds float64
	// SandboxReleaseAfterIdleSeconds frees a root Session's sandbox after that idle time; 0 never frees it.
	SandboxReleaseAfterIdleSeconds float64
	// LimitGraceSeconds is how long a stop at a limit waits for the Session to end; 0 for 30 seconds.
	LimitGraceSeconds float64
	// CallbackTimeoutSeconds bounds an open callback; 0 for an hour.
	CallbackTimeoutSeconds float64
	// TurnTimeoutSeconds bounds one turn activity; 0 for 30 minutes.
	TurnTimeoutSeconds float64
	// MaxHistoryUpdates is the number of accepted Updates after which the Workflow continues as new; 0 for 1800.
	MaxHistoryUpdates int
	// TurnDriver drives a Session's turns; nil for the harness driver, which runs the agent in-process.
	TurnDriver TurnDriver
	// ControlPlane calls the Sessions API on the Workflow's behalf; nil for the HTTP control plane.
	ControlPlane ControlPlane
	// EventPublisher publishes a Session's events; nil for the control plane's publisher.
	EventPublisher EventPublisher
	// Telemetry observes the worker's turns; nil for none.
	Telemetry Telemetry
	// SendsUserTrainingChoice makes each model call of a Session with a user carry that user's training-data
	// consent, read before the call, and a root Session read its user's own band from the Agents API (Python
	// sends_user_training_choice). Off, the worker reads neither. It applies with AGENTS_SDK_USE_IDENTITY_HEADERS.
	SendsUserTrainingChoice bool
	// ComplianceHeaders are the headers a Session's completions start with beside its caller's identity (Python
	// compliance_headers); nil for none, or, on a shared worker, the ones Albe records for the caller.
	ComplianceHeaders func(ctx context.Context, principal sessionworkflow.Principal) (map[string]string, error)
	// SandboxLifecycleFactory builds a root Session's sandbox durability (Python sandbox_lifecycle_factory); nil for
	// the default, checkpoints for a Blokhus sandbox and none for any other.
	SandboxLifecycleFactory SandboxLifecycleFactory
	// RuntimeMetrics records the worker's agent-runtime metrics; nil for the global meter provider, gated by
	// AGENTS_SDK_RUNTIME_METRICS_ENABLED.
	RuntimeMetrics *RuntimeMetrics
	// CompileSharedAgent builds the harness configuration of the agent a shared worker's start input names from its
	// settings (Python _compile_shared_worker_agent). Required of a shared worker.
	CompileSharedAgent func(ctx context.Context, settings map[string]any) (*harness.AgentConfig, error)
	// InboundRouter runs the handlers of the agent's inbounds on the events the Session receives (Python
	// inbound_handlers). The channels package adapts to it; nil drops every inbound event.
	InboundRouter InboundRouter
	// OutboundSink receives a Session's events for its outbounds (Python session_outbounds). The channels package
	// adapts to it; nil sends them nowhere.
	OutboundSink OutboundSink
	// TemporalOptions are passed to the Temporal worker as given.
	TemporalOptions worker.Options
	// ClientOptions are passed to the Temporal client as given.
	ClientOptions client.Options
	// OnReady is called once the worker polls its task queue.
	OnReady func(Ready)
	// Logger receives the worker's logs; nil for the default slog logger.
	Logger *slog.Logger

	// getenv and completionHeaders replace the environment and the Albe reads; for tests.
	getenv            func(string) string
	completionHeaders *CompletionHeadersReader
}

// Ready is what a caller can show once the worker polls and the agent is routable (Python ServeReady).
type Ready struct {
	AgentName      string
	DeploymentName string
	TaskQueue      string
	WorkerIdentity string
}

// The defaults of the limits (Python config.AppSettings).
const (
	DefaultLifetimeLimitSeconds = 24 * 60 * 60
	DefaultIdleTimeoutSeconds   = 30 * 60
	DefaultLimitGraceSeconds    = 30
	DefaultMaxHistoryUpdates    = 1800
	defaultTemporalAddress      = "localhost:7233"
	defaultNamespace            = "default"
	defaultTurnTimeout          = 30 * time.Minute
	// ContinuationPayloadLimitBytes is the largest Continue-As-New input Temporal takes (Python
	// CONTINUATION_PAYLOAD_LIMIT_BYTES).
	ContinuationPayloadLimitBytes = 2*1024*1024 - 64*1024
)

// ErrWorker is the base of the worker's errors.
var ErrWorker = errors.New("worker error")

// OptionsError is an invalid Options value (Python SdkError / PreflightError).
type OptionsError struct{ Message string }

func (e *OptionsError) Error() string { return e.Message }
func (e *OptionsError) Unwrap() error { return ErrWorker }

// Validate refuses an Options value the worker cannot run with.
func (o Options) Validate() error {
	if !o.SharedWorker && o.Agent == nil {
		return &OptionsError{Message: "A worker needs an agent, or SharedWorker"}
	}
	if o.SharedWorker && o.Agent != nil {
		return &OptionsError{Message: "A shared worker takes no agent: it serves the agent each Session names"}
	}
	if o.WorkflowName != "" && o.SharedWorker {
		return &OptionsError{Message: "A shared worker's Workflow name is fixed: leave WorkflowName unset"}
	}
	if o.SharedWorker && o.CompileSharedAgent == nil {
		return &OptionsError{Message: "A shared worker needs CompileSharedAgent to build the agent its start input names"}
	}
	if o.TurnTimeoutSeconds < 0 || o.LifetimeLimitSeconds < 0 || o.IdleTimeoutSeconds < 0 ||
		o.LimitGraceSeconds < 0 || o.SandboxReleaseAfterIdleSeconds < 0 || o.CallbackTimeoutSeconds < 0 {
		return &OptionsError{Message: "A worker's limits and timeouts must not be negative"}
	}
	if o.MaxHistoryUpdates < 0 {
		return &OptionsError{Message: "max_history_updates must not be negative"}
	}
	if o.APIKey != "" && strings.ContainsAny(o.APIKey, " \t\r\n") {
		return &OptionsError{Message: "The worker credential must not contain whitespace"}
	}
	if o.AgentsAPIURL != "" {
		parsed, err := url.Parse(o.AgentsAPIURL)
		if err != nil || parsed.Scheme == "" || parsed.Host == "" {
			return &OptionsError{Message: "The Agents API URL must be an absolute URL"}
		}
	}
	return nil
}

// workflowName is the Workflow type the worker registers.
func (o Options) workflowName() string {
	if o.SharedWorker {
		return SharedWorkerWorkflowName
	}
	if o.WorkflowName != "" {
		return o.WorkflowName
	}
	return o.Agent.Name()
}

// deploymentName is the name the worker serves under.
func (o Options) deploymentName() string {
	if o.DeploymentName != "" {
		return o.DeploymentName
	}
	return o.workflowName()
}

// AgentName is the name of the agent the worker serves, or "" for a shared worker.
func (o Options) AgentName() string {
	if o.Agent != nil {
		return o.Agent.Name()
	}
	return ""
}

// taskQueue is the queue the worker polls.
func (o Options) taskQueue() string {
	if o.TaskQueue != "" {
		return o.TaskQueue
	}
	return o.deploymentName()
}

// lifetimeLimit is the Session lifetime limit.
func (o Options) lifetimeLimit() time.Duration {
	if o.LifetimeLimitSeconds > 0 {
		return time.Duration(o.LifetimeLimitSeconds * float64(time.Second))
	}
	return DefaultLifetimeLimitSeconds * time.Second
}

// idleLimit is the Session idle limit.
func (o Options) idleLimit() time.Duration {
	if o.IdleTimeoutSeconds > 0 {
		return time.Duration(o.IdleTimeoutSeconds * float64(time.Second))
	}
	return DefaultIdleTimeoutSeconds * time.Second
}

// limitGrace is the grace a stop at a limit gets.
func (o Options) limitGrace() time.Duration {
	if o.LimitGraceSeconds > 0 {
		return time.Duration(o.LimitGraceSeconds * float64(time.Second))
	}
	return DefaultLimitGraceSeconds * time.Second
}

// turnTimeout bounds one turn activity.
func (o Options) turnTimeout() time.Duration {
	if o.TurnTimeoutSeconds > 0 {
		return time.Duration(o.TurnTimeoutSeconds * float64(time.Second))
	}
	return defaultTurnTimeout
}

// maxHistoryUpdates is the number of accepted Updates after which the Workflow continues as new.
func (o Options) maxHistoryUpdates() int {
	if o.MaxHistoryUpdates > 0 {
		return o.MaxHistoryUpdates
	}
	return DefaultMaxHistoryUpdates
}

// Run starts the worker and serves until ctx is done (Python run_worker / serve). It registers the Session
// Workflow and its activities on the task queue, calls OnReady once the worker polls, and stops cleanly on
// cancellation.
func Run(ctx context.Context, opts Options) error {
	if err := opts.Validate(); err != nil {
		return err
	}
	clientOptions := opts.ClientOptions
	if clientOptions.HostPort == "" {
		clientOptions.HostPort = orDefault(opts.TemporalAddress, defaultTemporalAddress)
	}
	if clientOptions.Namespace == "" {
		clientOptions.Namespace = orDefault(opts.Namespace, defaultNamespace)
	}
	if clientOptions.Identity == "" {
		clientOptions.Identity = opts.Identity
	}
	key, err := WorkerContentKey(opts.getenv)
	if err != nil {
		return err
	}
	if key != nil {
		// The codec seals with the key the worker opens with (Python use_worker_payload_encryption).
		if clientOptions.DataConverter != nil {
			return &OptionsError{Message: "AGENTS_SDK_ENCRYPTION_KEY sets the Temporal payload codec, which " +
				"ClientOptions.DataConverter already sets: unset one of them"}
		}
		clientOptions.DataConverter = NewSealingDataConverter(key)
	}
	temporalClient, err := client.DialContext(ctx, clientOptions)
	if err != nil {
		return fmt.Errorf("%w: dial Temporal: %w", ErrWorker, err)
	}
	defer temporalClient.Close()
	return runWithClient(ctx, temporalClient, opts)
}

func orDefault(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}

// ActivityRegistrar registers one activity under an external name: a Temporal worker or a test environment.
type ActivityRegistrar interface {
	RegisterActivityWithOptions(a any, options activity.RegisterOptions)
}

// RegisterActivities registers the worker's activities on a registry under their wire names.
func RegisterActivities(registry ActivityRegistrar, a *activities) {
	// Each activity that carries a Session's content has a sealed form, which an encrypted Session calls (Python
	// with_sealed_activities); the sandbox ones carry ids only. A worker with the key refuses their plain form.
	key, _ := WorkerContentKey(a.options.getenv)
	refusePlain := key != nil
	registerSealable(registry, activityOpenSession, a.OpenSession, refusePlain)
	registerSealable(registry, activityStartTurn, a.StartTurn, refusePlain)
	registerSealable(registry, activityPollTurn, a.PollTurn, refusePlain)
	registerSealable(registry, activityDeliverCommand, a.DeliverCommand, refusePlain)
	registerSealable(registry, activityPublishEvents, a.PublishEvents, refusePlain)
	registerSealable(registry, activityControlPlane, a.ControlPlane, refusePlain)
	registerSealable(registry, activityCloseSession, a.CloseSession, refusePlain)
	registerSealable(registry, activitySandboxLifecycle, a.SandboxLifecycle, refusePlain)
	registry.RegisterActivityWithOptions(a.ReleaseSandbox, activity.RegisterOptions{Name: activityReleaseSandbox})
	registry.RegisterActivityWithOptions(a.CheckpointSandbox, activity.RegisterOptions{Name: activityCheckpointSandbox})
}

// runWithClient serves on an existing client, so tests can use the test framework's client.
func runWithClient(ctx context.Context, temporalClient client.Client, opts Options) error {
	if usage, ok := opts.Telemetry.(*UsageTelemetry); ok {
		usage.Start()
		defer usage.Drain()
	}
	if opts.RuntimeMetrics == nil {
		opts.RuntimeMetrics = NewRuntimeMetrics(nil, nil)
	}
	observeKoyebSandboxes(opts.RuntimeMetrics)
	activities := newActivities(opts)
	w := worker.New(temporalClient, opts.taskQueue(), opts.TemporalOptions)
	w.RegisterWorkflowWithOptions(sessionWorkflow, workflow.RegisterOptions{Name: opts.workflowName()})
	RegisterActivities(w, activities)
	if err := w.Start(); err != nil {
		return fmt.Errorf("%w: start worker: %w", ErrWorker, err)
	}
	if opts.OnReady != nil {
		opts.OnReady(Ready{AgentName: opts.workflowName(), DeploymentName: opts.deploymentName(),
			TaskQueue: opts.taskQueue(), WorkerIdentity: opts.Identity})
	}
	<-ctx.Done()
	w.Stop()
	return nil
}
