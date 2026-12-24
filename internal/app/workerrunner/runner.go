// Package workerrunner is the seam between the `agents` CLI and the Temporal worker (Python sdk.app.worker): the
// CLI's hidden `run-worker` and `run-shared-worker` commands, and `agents serve`, call the worker's entry point
// through it. The worker package (internal/app/worker) provides `Run(ctx, Options)`; a build that links the two
// registers it here with Register. Until one is registered, the commands say the worker is not available.
package workerrunner

import (
	"context"
	"errors"
	"sync"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
)

// ErrNotAvailable says no worker entry point is registered in this build.
var ErrNotAvailable = errors.New("the Temporal worker is not available in this build")

// Entry is the worker's entry point: what `agents run-worker`, `agents run-shared-worker` and `agents serve`
// run. Each method blocks until ctx is done and returns nil on a normal stop.
type Entry interface {
	// RunWorker runs the agent's worker only, without registering it.
	RunWorker(ctx context.Context, agent *agents.Agent) error
	// RunSharedWorker runs the platform's shared worker.
	RunSharedWorker(ctx context.Context) error
	// Serve registers the agent in its workspace and runs its worker until stopped. onReady reports the
	// deployment it serves on.
	Serve(ctx context.Context, agent *agents.Agent, options ServeOptions, onReady func(Ready)) error
}

// ServeOptions are what `agents serve` passes the worker.
type ServeOptions struct {
	// Name overrides the agent's defined name.
	Name string
	// SendConfig sends the agent's configuration to Mistral, as `agents deploy` does.
	SendConfig bool
	// AllowUnsupportedSettings are the settings the control plane may drop for this run.
	AllowUnsupportedSettings []string
	// NonDefault publishes a version the agent name does not resolve to.
	NonDefault bool
}

// Ready is what a serving worker reports once it is registered.
type Ready struct {
	AgentName          string
	AgentID            string
	DeploymentName     string
	ChatURL            string
	DebugURL           string
	IsDefault          bool
	Triggers           []Trigger
	DeclaredInboundIDs []string
}

// Trigger is the trigger the control plane keeps for one inbound of the agent.
type Trigger struct {
	InboundID  string
	TriggerID  *string
	WebhookURL *string
}

var (
	mu    sync.Mutex
	entry Entry
)

// Register registers the worker's entry point. The worker package does this in its init.
func Register(e Entry) {
	mu.Lock()
	defer mu.Unlock()
	entry = e
}

// RunWorker runs the agent's worker, or ErrNotAvailable when none is registered.
func RunWorker(ctx context.Context, agent *agents.Agent) error {
	mu.Lock()
	e := entry
	mu.Unlock()
	if e == nil {
		return ErrNotAvailable
	}
	return e.RunWorker(ctx, agent)
}

// RunSharedWorker runs the platform's shared worker, or ErrNotAvailable when none is registered.
func RunSharedWorker(ctx context.Context) error {
	mu.Lock()
	e := entry
	mu.Unlock()
	if e == nil {
		return ErrNotAvailable
	}
	return e.RunSharedWorker(ctx)
}

// Serve registers the agent and runs its worker, or ErrNotAvailable when none is registered.
func Serve(ctx context.Context, agent *agents.Agent, options ServeOptions, onReady func(Ready)) error {
	mu.Lock()
	e := entry
	mu.Unlock()
	if e == nil {
		return ErrNotAvailable
	}
	return e.Serve(ctx, agent, options, onReady)
}

// Available reports whether a worker entry point is registered.
func Available() bool {
	mu.Lock()
	defer mu.Unlock()
	return entry != nil
}
