package harness

import (
	"context"
	"log/slog"
	"time"
)

// SandboxHost is the sandbox of a session's agent (Python the SandboxResource the harness provisions): the SDK
// assembles it from the agent's environment, and the runtime stops it when the session ends. The file and shell
// tools the SDK adds to the configuration provision it on their first call, so the runtime itself only needs to
// release it.
type SandboxHost interface {
	// Stop releases the sandbox: the hooks' on_destroy, then the sandbox's own deletion.
	Stop(ctx context.Context) error
}

// SandboxReleaser is a sandbox host a host can free while its Session stays open: the next tool call
// provisions the sandbox again. A SandboxHost may implement it.
type SandboxReleaser interface {
	Release(ctx context.Context) error
}

// ReleaseSandbox frees the Session's sandbox while the Session stays open (Python the sandbox idle point). It
// does nothing when the Session holds no sandbox or its host cannot be freed.
func (rt *Runtime) ReleaseSandbox(sessionID string) error {
	rt.mu.Lock()
	s, err := rt.lookup(sessionID, nil)
	if err != nil {
		rt.mu.Unlock()
		return err
	}
	host := s.sandboxOf()
	rt.mu.Unlock()
	releaser, ok := host.(SandboxReleaser)
	if !ok {
		return nil
	}
	return releaser.Release(context.Background())
}

// sandboxOf returns the sandbox host of a session, or nil.
func (s *session) sandboxOf() SandboxHost {
	if s.cfg == nil {
		return nil
	}
	return s.cfg.Sandbox
}

// releaseSandbox stops the session's sandbox once, when the session ends.
func (rt *Runtime) releaseSandbox(s *session) {
	host := s.sandboxOf()
	if host == nil || s.sandboxReleased {
		return
	}
	s.sandboxReleased = true
	ctx, cancel := context.WithTimeout(context.Background(), sandboxStopTimeout)
	defer cancel()
	if err := host.Stop(ctx); err != nil {
		slog.Warn("Sandbox release failed", "session", s.id, "error", err)
	}
}

// sandboxStopTimeout bounds the release of a sandbox when its session ends.
const sandboxStopTimeout = 2 * time.Minute
