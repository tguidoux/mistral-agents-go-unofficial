package worker

// This file mirrors Python mistralai.vibe_agents.sdk.app.worker.session_limits: the Session lifetime and idle
// limits, and the sandbox idle point, enforced by the Session Workflow itself. Temporal's execution timeout only
// backs these limits up: a Session must end through its own terminal path, which publishes its state, settles
// open callbacks and tells its parent.

import "time"

// SessionClockEvent is what the limit clock reports (Python SessionClockEvent): a limit cause, or SandboxIdle.
type SessionClockEvent string

// SandboxIdle is reported once per idle period, when the Session has been idle long enough to free its sandbox
// (Python SANDBOX_IDLE).
const SandboxIdle SessionClockEvent = "sandbox_idle"

// SessionLimitClock tracks when the Session became idle and reports the first limit or sandbox idle point it
// reaches (Python SessionLimitClock). It is deterministic state: the Workflow owns it and only the Workflow
// goroutine touches it.
type SessionLimitClock struct {
	// LifetimeDeadlineUnixMs is when the Session reaches its maximum lifetime; fixed at its first run.
	LifetimeDeadlineUnixMs int64
	// IdleLimitMs is how long the Session may stay idle.
	IdleLimitMs int64
	// SandboxReleaseAfterIdleMs is how long the Session stays idle before it frees its sandbox; 0 never frees it.
	SandboxReleaseAfterIdleMs int64
	// IdleSinceUnixMs is when the Session became idle, or nil while it is busy. Carried across Continue-As-New,
	// so a new run does not restart an idle Session's clock.
	IdleSinceUnixMs *int64
	// SandboxIdleHandled says the caller already acted on this idle period's sandbox idle point; the next idle
	// period has one again.
	SandboxIdleHandled bool
	// FreeSinceUnixMs is since when the Session is idle and nothing uses its sandbox, or nil. Carried like the
	// idle start: an upgrade at each release would otherwise restart it and keep the sandbox until the idle limit.
	FreeSinceUnixMs *int64
}

// SessionIsIdle reports whether the Session waits only on others (Python session_is_idle): no Turn runs, or every
// unfinished action of the running Turn waits for the user or the app to answer its callback. One action still
// running, such as a model call or a tool, keeps the Session busy.
func SessionIsIdle(turnRunning bool, unfinishedActionIDs, waitingActionIDs map[string]bool) bool {
	if !turnRunning {
		return true
	}
	if len(unfinishedActionIDs) == 0 {
		return false
	}
	for id := range unfinishedActionIDs {
		if !waitingActionIDs[id] {
			return false
		}
	}
	return true
}

// SessionWasBusy counts the Session busy since the clock last looked: work it could not see while the caller
// waited (Python session_was_busy).
func (c *SessionLimitClock) SessionWasBusy() {
	c.IdleSinceUnixMs = nil
	c.FreeSinceUnixMs = nil
	c.SandboxIdleHandled = false
}

// SandboxIdleHandled marks this idle period's sandbox idle point as acted on.
func (c *SessionLimitClock) SandboxIdleActed() { c.SandboxIdleHandled = true }

// Next reports the first limit or sandbox idle point the Session reaches at now, and when to look again
// (Python wait_for_limit). idle says whether the Session is idle now and sandboxUnused whether nothing uses its
// sandbox, such as a Turn waiting on a callback or an open child Session. stoppedBy is a limit stop that arrived
// from outside, such as from a parent that ended at its limit, or "".
//
// The returned event is "" when no limit is reached; the duration is how long the caller may wait before it asks
// again, and 0 when it should ask again at once.
func (c *SessionLimitClock) Next(now int64, idle, sandboxUnused bool, stoppedBy string) (SessionClockEvent, time.Duration) {
	if stoppedBy != "" {
		return SessionClockEvent(stoppedBy), 0
	}
	free := idle && sandboxUnused
	if !idle {
		c.IdleSinceUnixMs = nil
		c.SandboxIdleHandled = false
	} else if c.IdleSinceUnixMs == nil {
		c.IdleSinceUnixMs = &now
	}
	if !free || c.SandboxReleaseAfterIdleMs <= 0 {
		c.FreeSinceUnixMs = nil
	} else if c.FreeSinceUnixMs == nil {
		c.FreeSinceUnixMs = &now
	}
	if now >= c.LifetimeDeadlineUnixMs {
		return "lifetime_limit", 0
	}
	deadline := c.LifetimeDeadlineUnixMs
	if c.IdleSinceUnixMs != nil {
		idleDeadline := *c.IdleSinceUnixMs + c.IdleLimitMs
		if now >= idleDeadline {
			return "idle_limit", 0
		}
		deadline = min(deadline, idleDeadline)
	}
	if c.SandboxReleaseAfterIdleMs > 0 && c.FreeSinceUnixMs != nil && !c.SandboxIdleHandled {
		// Counted from when the sandbox became unused, so work that just ended, such as a Turn that waited on a
		// callback, gets a whole period, and its idle checkpoint, before the free.
		releaseDeadline := *c.FreeSinceUnixMs + c.SandboxReleaseAfterIdleMs
		if now >= releaseDeadline {
			return SandboxIdle, 0
		}
		deadline = min(deadline, releaseDeadline)
	}
	return "", time.Duration(max(deadline-now, 0)) * time.Millisecond
}
