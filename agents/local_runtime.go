package agents

import (
	"context"
	"math"
	"sync"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// LocalRuntime is the in-process host of local sessions (Python agents.local_runtime / LocalRuntime). Agents that
// name no runtime use the process's default one, DefaultLocalRuntime. Close ends every session of the runtime:
// running turns, subagents and their tools.
type LocalRuntime struct {
	mu        sync.Mutex
	options   LocalRuntimeOptions
	runtime   *harness.Runtime
	transport *localTransport
	telemetry sessionTelemetry
}

// LocalRuntimeOptions are the arguments of NewLocalRuntime.
type LocalRuntimeOptions struct {
	// ProgramTimeoutSeconds is the time budget of each run_typescript program; 0 for 60 seconds. An agent's
	// program_timeout_seconds (agents.WithProgramTimeout) overrides it.
	ProgramTimeoutSeconds float64
	// JournalDir saves each root session in <JournalDir>/<session id>/session.json, so that a later runtime with
	// the same directory continues it with agent.Session(id). Experimental.
	JournalDir string
	// Journals saves each root session where it says, instead of JournalDir. Experimental.
	Journals JournalFactory
	// EventLogDir appends each event of every session as one JSON line to <EventLogDir>/<session id>/events.jsonl.
	// Experimental.
	EventLogDir string
	// ApprovalTimeoutSeconds bounds how long an open approval or client tool call waits; 0 for an hour.
	ApprovalTimeoutSeconds float64
}

// Journal saves one root session tree, so that a later runtime continues it (Python SessionJournal). Experimental.
type Journal interface {
	// Load returns the saved state, or nil when nothing is saved.
	Load() ([]byte, error)
	// Save replaces the saved state.
	Save(state []byte) error
}

// JournalFactory returns the journal of a root session, by its ID. Experimental.
type JournalFactory func(sessionID string) (Journal, error)

// harnessJournals adapts f to the runtime's journals; a Journal is the runtime's own interface.
func (f JournalFactory) harnessJournals() harness.JournalFactory {
	if f == nil {
		return nil
	}
	return func(sessionID string) (harness.Journal, error) { return f(sessionID) }
}

// The program time budget limits (Python local._program_policy).
const (
	defaultProgramTimeoutSeconds = 60
	maxProgramTimeoutSeconds     = 14400
)

// NewLocalRuntime returns a local runtime, or the SdkError Python raises for the same arguments.
func NewLocalRuntime(options LocalRuntimeOptions) (*LocalRuntime, error) {
	if options.ProgramTimeoutSeconds != 0 {
		seconds := options.ProgramTimeoutSeconds
		if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds <= 0 || seconds > maxProgramTimeoutSeconds {
			return nil, NewSdkError("program_timeout_seconds must be greater than 0 and at most 14400")
		}
	}
	if options.JournalDir != "" || options.Journals != nil {
		warnExperimental("journal_factory=")
	}
	if options.EventLogDir != "" {
		warnExperimental("event_log_directory=")
	}
	return &LocalRuntime{options: options}, nil
}

var (
	defaultRuntimeMu sync.Mutex
	defaultRuntime   *LocalRuntime
)

// DefaultLocalRuntime is the process's local runtime: the one agents use unless WithRuntime names another.
func DefaultLocalRuntime() *LocalRuntime {
	defaultRuntimeMu.Lock()
	defer defaultRuntimeMu.Unlock()
	if defaultRuntime == nil {
		defaultRuntime = &LocalRuntime{}
	}
	return defaultRuntime
}

// harness starts the runtime at its first use.
func (r *LocalRuntime) harness() *harness.Runtime {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.runtime == nil {
		journals := r.options.Journals.harnessJournals()
		if journals == nil && r.options.JournalDir != "" {
			journals = harness.FileJournalsIn(r.options.JournalDir)
		}
		r.runtime = harness.NewRuntime(harness.RuntimeOptions{Journals: journals, EventLogDir: r.options.EventLogDir,
			ApprovalTimeout: seconds(r.options.ApprovalTimeoutSeconds),
			ProgramTimeout:  seconds(r.options.ProgramTimeoutSeconds)})
	}
	return r.runtime
}

func (r *LocalRuntime) localTransport() *localTransport {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.transport == nil {
		r.transport = newLocalTransport(r)
	}
	return r.transport
}

// Transport is the runtime's transport, for handles.
func (r *LocalRuntime) Transport() Transport { return r.localTransport() }

// ProgramTimeoutSeconds is the time budget of each run_typescript program of the runtime: 60 seconds unless set.
func (r *LocalRuntime) ProgramTimeoutSeconds() float64 {
	if r.options.ProgramTimeoutSeconds > 0 {
		return r.options.ProgramTimeoutSeconds
	}
	return defaultProgramTimeoutSeconds
}

// ListSessions lists the sessions of this runtime, newest first. Before the runtime starts, it lists none.
func (r *LocalRuntime) ListSessions(ctx context.Context, params ListSessionsParams) ([]SessionInfo, error) {
	r.mu.Lock()
	started := r.runtime != nil
	r.mu.Unlock()
	if err := checkListParams(params); err != nil {
		return nil, err
	}
	if !started {
		if id := scopeSessionID(params); id != "" {
			return nil, NewLocalSessionNotFoundError(id, "it is not a session of this local runtime")
		}
		return nil, nil
	}
	return r.localTransport().ListSessions(ctx, params)
}

// Close ends every session of the runtime. The next local call starts a new runtime: Close frees the sessions,
// and a call on one of them then returns SessionTerminatedError, unless a journal continues it.
func (r *LocalRuntime) Close() {
	r.mu.Lock()
	runtime := r.runtime
	r.runtime, r.transport = nil, nil
	r.mu.Unlock()
	if runtime != nil {
		runtime.Close()
	}
	r.telemetry.drain()
}

func checkListParams(params ListSessionsParams) error {
	switch params.Scope {
	case "", ScopeRoots:
		if params.Root != "" || params.Parent != "" {
			return NewSdkError("scope='roots' takes neither root nor parent")
		}
	case ScopeChildren:
		if params.Parent == "" || params.Root != "" {
			return NewSdkError("scope='children' needs parent, and takes no root")
		}
	case ScopeTree:
		if params.Root == "" || params.Parent != "" {
			return NewSdkError("scope='tree' needs root, and takes no parent")
		}
	default:
		return sdkErrorf("scope must be 'roots', 'children' or 'tree', not %s", pyfmt.Repr(string(params.Scope)))
	}
	if params.Limit < 0 {
		return NewSdkError("limit must be greater than 0")
	}
	return nil
}

func scopeSessionID(params ListSessionsParams) string {
	switch params.Scope {
	case ScopeChildren:
		return params.Parent
	case ScopeTree:
		return params.Root
	}
	return ""
}

// ListSessions lists the sessions of the process's local runtime, newest first (Python agents.list_sessions with
// no client).
func ListSessions(ctx context.Context, params ListSessionsParams) ([]SessionInfo, error) {
	return DefaultLocalRuntime().ListSessions(ctx, params)
}
