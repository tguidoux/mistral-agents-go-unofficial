package sandbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"
)

// Hook is code that runs when the sandbox is created and when the session closes (Python contracts.SandboxHook).
type Hook interface {
	OnCreate(ctx context.Context, sandbox *HookSandbox) error
	OnDestroy(ctx context.Context, sandbox *HookSandbox) error
}

// HookFuncs is a Hook of functions; a nil function does nothing.
type HookFuncs struct {
	Create  func(ctx context.Context, sandbox *HookSandbox) error
	Destroy func(ctx context.Context, sandbox *HookSandbox) error
}

// OnCreate runs Create.
func (h HookFuncs) OnCreate(ctx context.Context, sandbox *HookSandbox) error {
	if h.Create == nil {
		return nil
	}
	return h.Create(ctx, sandbox)
}

// OnDestroy runs Destroy.
func (h HookFuncs) OnDestroy(ctx context.Context, sandbox *HookSandbox) error {
	if h.Destroy == nil {
		return nil
	}
	return h.Destroy(ctx, sandbox)
}

// Manager owns one session's sandbox: it provisions it (create, then the hooks' on_create), runs commands and files
// through it, and destroys it (the hooks' on_destroy, then delete). It is the Go SandboxResource of the harness.
type Manager struct {
	// Factory builds the session's runtime; it is called once per generation.
	Factory func() Runtime
	Hooks   []Hook
	// Metrics observes creates and executions; nil records nothing.
	Metrics Metrics
	// Now makes durations deterministic in tests.
	Now func() time.Time
	// Session is told when the Session starts using the sandbox and when it ends, or nil (Python the custom
	// sandbox's on_session_start and on_session_end).
	Session SessionLifecycle
	// Provisioning observes each provisioning run and its stages, or nil (Python SandboxResource.on_provisioning).
	Provisioning ProvisioningObserver
	// Durability keeps the sandbox past a loss, or nil (Python SandboxResource's durability): told of each loss and
	// release, it names the checkpoint a replacement starts from and observes each provisioned sandbox.
	Durability Durability

	mu      sync.Mutex
	runtime Runtime
	// generation counts the sandboxes this manager started.
	generation int
	// lost records that the sandbox is gone and the next call provisions a replacement.
	lost bool
	// stopped records that Stop ran.
	stopped bool
	// sessionStarted records that Session.SessionStart ran.
	sessionStarted bool
}

// SessionLifecycle is told when a Session starts using its sandbox and when it ends (Python SandboxHostPort
// on_session_start and on_session_end): once each, the end only after a start.
type SessionLifecycle interface {
	SessionStart(ctx context.Context) error
	SessionEnd(ctx context.Context) error
}

// ProvisioningObserver observes the provisioning of a sandbox (Python SandboxProvisioningObserver). Stages are
// "create", "workspace" and "hooks". It is called with the manager's lock held and never fails provisioning.
type ProvisioningObserver interface {
	ProvisioningStarted(ctx context.Context, kind string, identity ProvisioningIdentity)
	StageStarted(ctx context.Context, stage string)
	// ProvisioningFinished ends a run: err nil for a ready sandbox, else the error and the stage it failed at.
	ProvisioningFinished(ctx context.Context, stage string, err error)
	ProvisioningCancelled(ctx context.Context)
}

// Durability is how a sandbox outlives a loss (the provisioning part of Python SandboxDurability).
type Durability interface {
	// Lost records that the sandbox is gone, lost or released.
	Lost()
	// RestoreFrom is the checkpoint a replacement starts from, or "".
	RestoreFrom() string
	// Provision observes a provisioned sandbox and says what it restored.
	Provision(ctx context.Context, runtime Runtime) error
}

// CheckpointStarter is a runtime that starts from a checkpoint (Python SandboxCheckpointing.create_from_checkpoint).
type CheckpointStarter interface {
	StartFromCheckpoint(ctx context.Context, identity ProvisioningIdentity, checkpointID string) error
}

// Metrics observes sandbox creates and executions (Python SandboxMetrics). An implementation never panics.
type Metrics interface {
	RecordSandboxCreate(kind, source, outcome, reason string, replacement bool, durationSeconds float64)
	RecordSandboxExec(kind string, outcome string, durationSeconds float64)
}

// Kind is the sandbox kind of the managed drivers' metrics: "mistral" or "blokhus".
type noopMetrics struct{}

func (noopMetrics) RecordSandboxCreate(string, string, string, string, bool, float64) {}
func (noopMetrics) RecordSandboxExec(string, string, float64)                         {}

// NewManager returns a manager that provisions the runtime Factory builds, running hooks around it.
func NewManager(factory func() Runtime, hooks []Hook) *Manager {
	return &Manager{Factory: factory, Hooks: hooks, Metrics: noopMetrics{}}
}

// Runtime returns the session's sandbox, provisioning it when needed. It returns a *LostError when the provider
// confirmed the sandbox gone and the replacement failed too.
func (m *Manager) Runtime(ctx context.Context) (Runtime, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.runtimeLocked(ctx)
}

func (m *Manager) runtimeLocked(ctx context.Context) (Runtime, error) {
	if m.stopped {
		return nil, &UnavailableError{Message: "The session has ended: its sandbox is gone"}
	}
	if m.runtime != nil && !m.lost {
		return m.runtime, nil
	}
	if m.Session != nil && !m.sessionStarted {
		if err := m.Session.SessionStart(ctx); err != nil {
			return nil, err
		}
		m.sessionStarted = true
	}
	identity := FirstIdentity
	if m.generation > 0 {
		identity = ProvisioningIdentity{Generation: m.generation + 1, Attempt: 1}
	}
	runtime, err := m.provisionLocked(ctx, identity)
	if err != nil {
		return nil, err
	}
	m.runtime = runtime
	m.lost = false
	return runtime, nil
}

// provisionLocked creates the sandbox and runs the hooks; the caller holds the lock.
func (m *Manager) provisionLocked(ctx context.Context, identity ProvisioningIdentity) (Runtime, error) {
	m.generation = identity.Generation
	started := m.now()
	runtime := m.Factory()
	observer := m.Provisioning
	if observer != nil {
		observer.ProvisioningStarted(ctx, m.kind(runtime), identity)
	}
	stage := "create"
	fail := func(err error) (Runtime, error) {
		if observer != nil {
			if errors.Is(err, context.Canceled) {
				observer.ProvisioningCancelled(ctx)
			} else {
				observer.ProvisioningFinished(ctx, stage, err)
			}
		}
		return nil, err
	}
	if observer != nil {
		observer.StageStarted(ctx, stage)
	}
	if err := m.start(ctx, runtime, identity); err != nil {
		if !errors.Is(err, context.Canceled) {
			m.Metrics.RecordSandboxCreate(m.kind(runtime), "unknown", "failure", CreateFailureReason(err),
				identity.Generation > 1, m.since(started))
		}
		return fail(err)
	}
	m.Metrics.RecordSandboxCreate(m.kind(runtime), "fresh", "success", "none", identity.Generation > 1,
		m.since(started))
	if m.Durability != nil {
		stage = "workspace"
		if observer != nil {
			observer.StageStarted(ctx, stage)
		}
		if err := m.Durability.Provision(ctx, runtime); err != nil {
			_ = runtime.Stop(ctx)
			return fail(err)
		}
	}
	if len(m.Hooks) > 0 {
		stage = "hooks"
		if observer != nil {
			observer.StageStarted(ctx, stage)
		}
	}
	for _, hook := range m.Hooks {
		if err := hook.OnCreate(ctx, NewHookSandbox(runtime)); err != nil {
			_ = runtime.Stop(ctx)
			return fail(fmt.Errorf("sandbox hook on_create: %w", err))
		}
	}
	if observer != nil {
		observer.ProvisioningFinished(ctx, "", nil)
	}
	return runtime, nil
}

// start creates the sandbox, from the durability's checkpoint when it names one and the runtime can.
func (m *Manager) start(ctx context.Context, runtime Runtime, identity ProvisioningIdentity) error {
	if m.Durability != nil {
		if checkpointID := m.Durability.RestoreFrom(); checkpointID != "" {
			if starter, ok := runtime.(CheckpointStarter); ok {
				return starter.StartFromCheckpoint(ctx, identity, checkpointID)
			}
		}
	}
	return runtime.Start(ctx, identity)
}

// markLostLocked records that the sandbox is gone; the caller holds the lock.
func (m *Manager) markLostLocked() {
	if !m.lost && m.Durability != nil {
		m.Durability.Lost()
	}
	m.lost = true
}

func (m *Manager) kind(runtime Runtime) string {
	if typed, ok := runtime.(interface{ Kind() string }); ok {
		return typed.Kind()
	}
	return "local"
}

func (m *Manager) since(started time.Time) float64 {
	return m.now().Sub(started).Seconds()
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

// Execute runs a command, provisioning the sandbox when needed.
func (m *Manager) Execute(ctx context.Context, request ExecuteRequest) (ExecuteResult, error) {
	m.mu.Lock()
	runtime, err := m.runtimeLocked(ctx)
	m.mu.Unlock()
	if err != nil {
		return ExecuteResult{}, err
	}
	result, err := runtime.Execute(ctx, request)
	if err != nil && IsLost(err) {
		m.mu.Lock()
		m.markLostLocked()
		m.mu.Unlock()
	}
	return result, err
}

// ReadFile reads a file, provisioning the sandbox when needed.
func (m *Manager) ReadFile(ctx context.Context, request ReadFileRequest) (ReadFileResult, error) {
	m.mu.Lock()
	runtime, err := m.runtimeLocked(ctx)
	m.mu.Unlock()
	if err != nil {
		return ReadFileResult{}, err
	}
	result, err := runtime.ReadFile(ctx, request)
	if err != nil && IsLost(err) {
		m.mu.Lock()
		m.markLostLocked()
		m.mu.Unlock()
	}
	return result, err
}

// WriteFiles writes files, provisioning the sandbox when needed.
func (m *Manager) WriteFiles(ctx context.Context, request WriteFilesRequest) (WriteFilesResult, error) {
	m.mu.Lock()
	runtime, err := m.runtimeLocked(ctx)
	m.mu.Unlock()
	if err != nil {
		return WriteFilesResult{}, err
	}
	result, err := runtime.WriteFiles(ctx, request)
	if err != nil && IsLost(err) {
		m.mu.Lock()
		m.markLostLocked()
		m.mu.Unlock()
	}
	return result, err
}

// WorkspaceOf is the sandbox's workspace, provisioning the sandbox when needed.
func (m *Manager) WorkspaceOf(ctx context.Context) (string, error) {
	runtime, err := m.Runtime(ctx)
	if err != nil {
		return "", err
	}
	return runtime.Workspace(), nil
}

// Stop runs the hooks' on_destroy, then deletes the sandbox. A hook that fails does not stop the others.
func (m *Manager) Stop(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.stopped = true
	var sessionErr error
	if m.sessionStarted {
		m.sessionStarted = false
		sessionErr = m.Session.SessionEnd(ctx)
	}
	if m.runtime == nil {
		return sessionErr
	}
	runtime := m.runtime
	m.runtime = nil
	for i := len(m.Hooks) - 1; i >= 0; i-- {
		if err := m.Hooks[i].OnDestroy(ctx, NewHookSandbox(runtime)); err != nil {
			slog.Warn("Sandbox hook on_destroy failed", "error", err)
		}
	}
	if err := runtime.Stop(ctx); err != nil {
		if sessionErr == nil {
			return err
		}
		return fmt.Errorf("%w (sandbox delete failed: %v)", sessionErr, err)
	}
	return sessionErr
}

// Release stops the sandbox's current runtime and lets the next use provision a new one, unlike Stop, which
// ends the sandbox for good. It is how a host frees an idle Session's sandbox while the Session stays open.
func (m *Manager) Release(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.stopped || m.runtime == nil {
		return nil
	}
	runtime := m.runtime
	m.runtime = nil
	m.lost = false
	m.generation++
	if m.Durability != nil {
		m.Durability.Lost()
	}
	for i := len(m.Hooks) - 1; i >= 0; i-- {
		if err := m.Hooks[i].OnDestroy(ctx, NewHookSandbox(runtime)); err != nil {
			slog.Warn("Sandbox hook on_destroy failed", "error", err)
		}
	}
	return runtime.Stop(ctx)
}

// Native returns the file tools the runtime runs itself, provisioning the sandbox when needed, or nil when the
// runtime has none (the generic tools then read and write through it).
func (m *Manager) Native(ctx context.Context) NativeFileTools {
	runtime, err := m.Runtime(ctx)
	if err != nil {
		return nil
	}
	native, ok := runtime.(NativeFileTools)
	if !ok {
		return nil
	}
	return native
}

// SupportsBackgroundProcesses reports whether the model may keep commands running in the sandbox.
func (m *Manager) SupportsBackgroundProcesses() bool {
	m.mu.Lock()
	runtime := m.runtime
	m.mu.Unlock()
	if runtime == nil {
		// The sandbox is not created yet: a factory that builds a process holder serves them.
		return true
	}
	holder, ok := runtime.(BackgroundProcesses)
	return ok && holder.SupportsBackgroundProcesses()
}

// StartProcess starts a background process, provisioning the sandbox when needed.
func (m *Manager) StartProcess(ctx context.Context, command, cwd string, env map[string]string) (string, error) {
	holder, err := m.processes(ctx)
	if err != nil {
		return "", err
	}
	return holder.StartProcess(ctx, command, cwd, env)
}

// ProcessOutput returns what a background process wrote.
func (m *Manager) ProcessOutput(ctx context.Context, id string, wait time.Duration) (ProcessStatus, error) {
	holder, err := m.processes(ctx)
	if err != nil {
		return ProcessStatus{}, err
	}
	return holder.ProcessOutput(ctx, id, wait)
}

// ProcessWait waits for a background process to end.
func (m *Manager) ProcessWait(ctx context.Context, id string, wait time.Duration) (ProcessStatus, error) {
	holder, err := m.processes(ctx)
	if err != nil {
		return ProcessStatus{}, err
	}
	return holder.ProcessWait(ctx, id, wait)
}

// StopProcess ends a background process.
func (m *Manager) StopProcess(ctx context.Context, id string) error {
	holder, err := m.processes(ctx)
	if err != nil {
		return err
	}
	return holder.StopProcess(ctx, id)
}

// DisposeProcess forgets a background process that ended.
func (m *Manager) DisposeProcess(ctx context.Context, id string) error {
	holder, err := m.processes(ctx)
	if err != nil {
		return err
	}
	return holder.DisposeProcess(ctx, id)
}

func (m *Manager) processes(ctx context.Context) (BackgroundProcesses, error) {
	runtime, err := m.Runtime(ctx)
	if err != nil {
		return nil, err
	}
	holder, ok := runtime.(BackgroundProcesses)
	if !ok {
		return nil, &UnavailableError{Message: "This sandbox cannot keep commands running in the background"}
	}
	return holder, nil
}
