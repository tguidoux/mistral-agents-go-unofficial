package sandbox

import (
	"context"
	"fmt"
	"sync"
	"time"
)

// HostProcesses keeps the background processes of a sandbox that runs real commands on the host or in a container:
// each process is a real OS process, started in its own session so a turn's end does not stop it.
type HostProcesses struct {
	mu      sync.Mutex
	next    int
	process map[string]*hostProcess
	// Start starts a command and returns its process; the sandbox's driver provides it.
	Start func(ctx context.Context, command string, cwd string, env map[string]string) (*HostProcess, error)
}

// HostProcess is one background process.
type HostProcess struct {
	ID     string
	Done   chan struct{}
	Stdout *lockedBuffer
	Stderr *lockedBuffer
	// ExitCode is set once Done is closed.
	ExitCode int
	// Stop ends the process.
	Stop func()
}

// LockedBuffer is a buffer safe for concurrent writes, read while its process runs.
type LockedBuffer = lockedBuffer

type lockedBuffer struct {
	mu  sync.Mutex
	buf []byte
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.buf)+len(p) > 10*1024*1024 {
		p = p[:max(0, 10*1024*1024-len(b.buf))]
	}
	b.buf = append(b.buf, p...)
	return len(p), nil
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.buf)
}

// NewHostProcesses returns an empty process registry.
func NewHostProcesses() *HostProcesses {
	return &HostProcesses{process: map[string]*hostProcess{}}
}

type hostProcess struct {
	status ProcessStatus
	done   chan struct{}
	stop   func()
	// live are the buffers the process writes to while it runs.
	live *HostProcess
	// read counts the bytes already returned to the caller.
	read int
	// settled says the final status is recorded; cond wakes the readers waiting for it.
	settled bool
	cond    *sync.Cond
}

// SupportsBackgroundProcesses is true.
func (*HostProcesses) SupportsBackgroundProcesses() bool { return true }

// StartProcess starts command in the background.
func (p *HostProcesses) StartProcess(ctx context.Context, command, cwd string, env map[string]string) (string, error) {
	if p.Start == nil {
		return "", fmt.Errorf("this sandbox cannot start background processes")
	}
	started, err := p.Start(ctx, command, cwd, env)
	if err != nil {
		return "", err
	}
	p.mu.Lock()
	p.next++
	id := fmt.Sprintf("proc-%d", p.next)
	entry := &hostProcess{status: ProcessStatus{ID: id, Running: true}, done: started.Done,
		stop: started.Stop, live: started}
	entry.cond = sync.NewCond(&p.mu)
	p.process[id] = entry
	p.mu.Unlock()
	go func() {
		<-started.Done
		p.mu.Lock()
		defer p.mu.Unlock()
		entry := p.process[id]
		if entry != nil {
			entry.status.Running = false
			code := started.ExitCode
			entry.status.ExitCode = &code
			entry.status.Stdout = started.Stdout.String()
			entry.status.Stderr = started.Stderr.String()
			entry.settled = true
			entry.cond.Broadcast()
		}
	}()
	return id, nil
}

// ProcessOutput returns what the process wrote, waiting up to wait for it to end.
func (p *HostProcesses) ProcessOutput(ctx context.Context, id string, wait time.Duration) (ProcessStatus, error) {
	entry, err := p.entry(id)
	if err != nil {
		return ProcessStatus{}, err
	}
	if wait > 0 {
		if err := waitEnded(ctx, entry, wait); err != nil {
			return ProcessStatus{}, err
		}
	}
	return p.currentStatus(entry), nil
}

// ProcessWait waits for the process to end, or for wait.
func (p *HostProcesses) ProcessWait(ctx context.Context, id string, wait time.Duration) (ProcessStatus, error) {
	entry, err := p.entry(id)
	if err != nil {
		return ProcessStatus{}, err
	}
	if err := waitEnded(ctx, entry, wait); err != nil {
		return ProcessStatus{}, err
	}
	return p.currentStatus(entry), nil
}

// waitEnded waits for the process to end, for wait (no limit when zero), or for ctx.
func waitEnded(ctx context.Context, entry *hostProcess, wait time.Duration) error {
	var timeout <-chan time.Time
	if wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		timeout = timer.C
	}
	select {
	case <-entry.done:
	case <-timeout:
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

// currentStatus is the process's status: the final one once it ended, else its output so far.
func (p *HostProcesses) currentStatus(entry *hostProcess) ProcessStatus {
	ended := false
	select {
	case <-entry.done:
		ended = true
	default:
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	// done closes before the final status is recorded: wait for it rather than report a running process.
	for ended && !entry.settled {
		entry.cond.Wait()
	}
	status := entry.status
	if status.Running {
		status.Stdout, status.Stderr, entry.read = liveOutput(entry)
	}
	return status
}

// StopProcess ends the process.
func (p *HostProcesses) StopProcess(ctx context.Context, id string) error {
	entry, err := p.entry(id)
	if err != nil {
		return err
	}
	if entry.stop != nil {
		entry.stop()
	}
	return nil
}

// DisposeProcess forgets a process that ended.
func (p *HostProcesses) DisposeProcess(ctx context.Context, id string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	entry, ok := p.process[id]
	if !ok {
		return fmt.Errorf("no background process %s", id)
	}
	if entry.status.Running {
		return fmt.Errorf("background process %s is still running: stop it first", id)
	}
	delete(p.process, id)
	return nil
}

func (p *HostProcesses) entry(id string) (*hostProcess, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	entry, ok := p.process[id]
	if !ok {
		return nil, fmt.Errorf("no background process %s", id)
	}
	return entry, nil
}

// liveOutput returns what the process wrote since the last read.
func liveOutput(entry *hostProcess) (string, string, int) {
	if entry.live == nil {
		return "", "", entry.read
	}
	combined := entry.live.Stdout.String() + entry.live.Stderr.String()
	if len(combined) <= entry.read {
		return "", "", entry.read
	}
	fresh := combined[entry.read:]
	return fresh, "", len(combined)
}
