package worker

import (
	"context"
	"errors"
)

// This file mirrors Python mistralai.vibe_agents.sdk.app.worker.sandbox_access: the private connection from a
// capability activity (a Hook, a sandbox tool, a stdio MCP server) to its Session's sandbox. The sandbox resource is
// the harness's; this is the access logic over it.

// SandboxNeededErrorType is the activity error of a Hook that used a sandbox that does not exist yet: the Workflow
// creates it, then runs the Hook again (Python SANDBOX_NEEDED_ERROR_TYPE).
const SandboxNeededErrorType = "AgentsSdkHookSandboxNeeded"

// ErrSandboxNeeded is what a deferred sandbox's port returns on first use (Python SandboxNeeded).
var ErrSandboxNeeded = errors.New("the hook used a sandbox that does not exist yet")

// SandboxResource is the Session's sandbox as the harness holds it (Python SandboxResource).
type SandboxResource interface {
	// EnsureReady provisions a sandbox when none is ready.
	EnsureReady(ctx context.Context) error
	// CurrentGeneration is the generation of the sandbox that exists now; 0 for none.
	CurrentGeneration() int
	// MarkLost marks a generation lost, so the next use replaces it.
	MarkLost(generation int)
	// ReplacesOnLoss says the resource replaces a lost sandbox, rather than its owner (a borrowed sandbox).
	ReplacesOnLoss() bool
	// Workspace is the sandbox's workspace directory, or "".
	Workspace() string
}

// SandboxConnection is a capability activity's connection to one generation of the sandbox (Python
// CapabilitySandbox): the provider's state, read by the caller's connect func.
type SandboxConnection struct {
	// Type is the connection's kind: "koyeb", "blokhus", "local_docker" or "deferred".
	Type       string
	Generation int
	// ProviderState is the provider's continuation state of that generation.
	ProviderState map[string]any
	// Workspace is the workspace of a deferred connection.
	Workspace            string
	PropagateSandboxLoss bool
}

// Deferred reports whether the sandbox does not exist yet.
func (c SandboxConnection) Deferred() bool { return c.Type == "deferred" }

// SandboxPreparationError is a failure to prepare a generation's commands (Python
// WorkflowSandboxCommandPreparationError): a Hook then gets no connection.
type SandboxPreparationError struct{ Err error }

func (e *SandboxPreparationError) Error() string {
	return "the sandbox commands could not be prepared: " + e.Err.Error()
}
func (e *SandboxPreparationError) Unwrap() error { return e.Err }

// SessionSandboxAccess is one Session's sandbox: the resource decides whether it owns replacement (Python
// SessionSandboxAccess).
type SessionSandboxAccess struct {
	resource SandboxResource
	// prepare prepares a generation before a connection is handed out; nil prepares nothing.
	prepare func(ctx context.Context) error
	// connection builds the connection of the current generation (Python from_workflow_sandbox).
	connection func(generation int, propagateLoss bool) (SandboxConnection, error)
	// isLost reports whether err is a sandbox loss (Python is_sandbox_lost_error).
	isLost func(err error) bool
}

// NewSessionSandboxAccess returns the access over resource.
func NewSessionSandboxAccess(resource SandboxResource, prepare func(ctx context.Context) error,
	connection func(generation int, propagateLoss bool) (SandboxConnection, error), isLost func(err error) bool) *SessionSandboxAccess {
	if isLost == nil {
		isLost = func(error) bool { return false }
	}
	return &SessionSandboxAccess{resource: resource, prepare: prepare, connection: connection, isLost: isLost}
}

// Connect connects to the current generation, provisioning one when none is ready. For sandbox tools only.
func (a *SessionSandboxAccess) Connect(ctx context.Context) (SandboxConnection, error) {
	for {
		if err := a.resource.EnsureReady(ctx); err != nil {
			return SandboxConnection{}, err
		}
		generation := a.resource.CurrentGeneration()
		if generation == 0 {
			return SandboxConnection{}, errors.New("MistralSandbox has no active connection state")
		}
		if err := a.prepareGeneration(ctx, generation); err != nil {
			return SandboxConnection{}, err
		}
		// A concurrent operation can replace the sandbox while preparation yields.
		if a.resource.CurrentGeneration() == generation {
			return a.connect()
		}
	}
}

// ConnectExisting connects to the sandbox that exists now, never provisioning one: a Hook's connection. ok is false
// when none exists, when it is lost while the connection is prepared, or when preparing it failed.
func (a *SessionSandboxAccess) ConnectExisting(ctx context.Context) (connection SandboxConnection, ok bool, err error) {
	for {
		generation := a.resource.CurrentGeneration()
		if generation == 0 {
			return SandboxConnection{}, false, nil
		}
		if err := a.prepareGeneration(ctx, generation); err != nil {
			var preparation *SandboxPreparationError
			if errors.As(err, &preparation) {
				return SandboxConnection{}, false, nil
			}
			if !a.isLost(err) {
				return SandboxConnection{}, false, err
			}
			// Connect to a replacement a concurrent operation made ready, else to none.
			if current := a.resource.CurrentGeneration(); current == 0 || current == generation {
				return SandboxConnection{}, false, nil
			}
			continue
		}
		if a.resource.CurrentGeneration() == generation {
			connection, err := a.connect()
			return connection, err == nil, err
		}
	}
}

func (a *SessionSandboxAccess) prepareGeneration(ctx context.Context, generation int) error {
	if a.prepare == nil {
		return nil
	}
	err := a.prepare(ctx)
	if err != nil && a.isLost(err) {
		a.resource.MarkLost(generation)
	}
	return err
}

func (a *SessionSandboxAccess) connect() (SandboxConnection, error) {
	return a.connection(a.resource.CurrentGeneration(), a.resource.ReplacesOnLoss())
}

// Deferred is the connection a Hook gets while no sandbox exists.
func (a *SessionSandboxAccess) Deferred() (SandboxConnection, error) {
	workspace := a.resource.Workspace()
	if workspace == "" {
		return SandboxConnection{}, errors.New("MistralSandbox has no workspace")
	}
	return SandboxConnection{Type: "deferred", Workspace: workspace}, nil
}

// MarkLost marks the connection's generation lost.
func (a *SessionSandboxAccess) MarkLost(connection SandboxConnection) {
	a.resource.MarkLost(connection.Generation)
}
