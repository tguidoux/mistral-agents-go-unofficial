package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// This file mirrors Python mistralai.vibe_agents.sdk.app.worker.sandbox_lifecycle (optional worker-owned
// durability, independent of provider and Session lifetime) and the Harness SandboxCheckpoints it builds. The
// harness owns provisioning; this is the durability seam it calls, which a worker carries across Continue-As-New.

// The notices a Session's user reads after a sandbox loss (Python harness checkpoints *_NOTICE).
const (
	ReplacingNotice = "Your sandbox ended. Its replacement is restored from your last checkpoint if possible; running " +
		"processes are gone. You will be told what was restored."
	RestoredSavedNotice = "Your sandbox ended and was replaced by one restored from a checkpoint taken after your last " +
		"change: your files are as you left them, but running processes are gone; restart what you need."
	RestoredStaleNotice = "Your sandbox ended and was replaced by one restored from an earlier checkpoint: your most " +
		"recent file changes may be missing, so check them before continuing. Running processes are gone; restart what " +
		"you need."
	EmptyNotice = "Your sandbox ended before any checkpoint was saved and was replaced by an empty one: files you " +
		"created or changed, and running processes, are gone; check before continuing."
	RestoreFailedNotice = "Your sandbox ended, and restoring its last checkpoint failed, so it was replaced by an empty " +
		"one: files you created or changed, and running processes, are gone; check before continuing."
)

// SandboxCheckpointing is a sandbox driver that checkpoints (Python SandboxCheckpointing).
type SandboxCheckpointing interface {
	SandboxID() string
	RestoredFrom() string
	Checkpoint(ctx context.Context, idempotencyKey, sessionID string, changeGeneration int) (string, error)
}

// SandboxPausing is a sandbox driver that pauses to a checkpoint (Python SandboxPausing).
type SandboxPausing interface {
	Pause(ctx context.Context) (string, error)
	Resume(ctx context.Context) error
}

// SandboxDurability is how a Session's sandbox outlives a loss (Python SandboxDurability).
type SandboxDurability interface {
	WorkspaceAttempts() int
	// Activity counts a change of the sandbox's files.
	Activity()
	Expired(providerState map[string]any) bool
	Lost()
	// RestoreFrom is the checkpoint a replacement restores, or "".
	RestoreFrom() string
	// Reattach observes the driver of a sandbox a continued run attached again.
	Reattach(driver any)
	// Provision observes a provisioned sandbox and says what was restored.
	Provision(ctx context.Context, driver any) error
	// Checkpoint saves the sandbox while isIdle holds.
	Checkpoint(ctx context.Context, isIdle func() bool) error
	// BeforeRelease pauses the sandbox before its release, and reports whether it paused it.
	BeforeRelease(ctx context.Context, stillUnused func() bool) (bool, error)
	Notice() string
	NoticeDelivered(notice string)
	Continuation() map[string]any
}

// SandboxLifecycleFactory builds a Session's durability from its start input, its attested caller (nil for none),
// the lifecycle state carried across Continue-As-New, and the chain id (Python SandboxLifecycleFactory). It returns
// nil for a Session without durability.
type SandboxLifecycleFactory func(params sessionworkflow.SessionWorkflowStartInput, principal *sessionworkflow.Principal,
	state map[string]any, chainID string) (SandboxDurability, error)

// CheckpointsFactory is the factory of a worker whose agent runs on a sandbox that checkpoints, as a Blokhus sandbox
// does (Python checkpoints_factory).
func CheckpointsFactory(params sessionworkflow.SessionWorkflowStartInput, _ *sessionworkflow.Principal,
	state map[string]any, _ string) (SandboxDurability, error) {
	return SandboxCheckpointsFromContinuation(state, params.SessionID)
}

// SandboxCheckpoint is one accepted checkpoint (Python SandboxCheckpoint).
type SandboxCheckpoint struct {
	CheckpointID string `json:"checkpoint_id"`
	Generation   int    `json:"generation"`
}

// SandboxCheckpointsState is what SandboxCheckpoints carries (Python SandboxCheckpointsState).
type SandboxCheckpointsState struct {
	Generation int                `json:"generation"`
	Accepted   *SandboxCheckpoint `json:"accepted"`
	// Loss is "saved", "stale" or "empty"; nil before any loss.
	Loss   *string `json:"loss"`
	Notice *string `json:"notice"`
}

// SandboxCheckpoints keeps a sandbox's checkpoints: it saves one while the Session is idle, and restores the last
// one after a loss (Python SandboxCheckpoints).
type SandboxCheckpoints struct {
	State     SandboxCheckpointsState
	sessionID string
	driver    SandboxCheckpointing
	sandboxID string
	// Logger receives the warnings; nil for the default slog logger.
	Logger *slog.Logger
}

// SandboxCheckpointsFromContinuation restores the checkpoints a run carried (Python from_continuation).
func SandboxCheckpointsFromContinuation(continuation map[string]any, sessionID string) (*SandboxCheckpoints, error) {
	checkpoints := &SandboxCheckpoints{sessionID: sessionID}
	if continuation != nil {
		encoded, err := json.Marshal(continuation)
		if err == nil {
			err = json.Unmarshal(encoded, &checkpoints.State)
		}
		if err != nil {
			return nil, fmt.Errorf("the sandbox checkpoints cannot be restored: %w", err)
		}
	}
	return checkpoints, nil
}

func (c *SandboxCheckpoints) logger() *slog.Logger {
	if c.Logger != nil {
		return c.Logger
	}
	return slog.Default()
}

func strPtr(value string) *string { return &value }

// WorkspaceAttempts is 1.
func (c *SandboxCheckpoints) WorkspaceAttempts() int { return 1 }

// Activity counts a change.
func (c *SandboxCheckpoints) Activity() { c.State.Generation++ }

func (c *SandboxCheckpoints) accept(checkpoint SandboxCheckpoint) {
	c.State.Accepted = &checkpoint
	c.State.Loss = nil
}

// Expired is false: a checkpointed sandbox never expires here.
func (c *SandboxCheckpoints) Expired(map[string]any) bool { return false }

// Lost records a loss: saved when the last checkpoint holds every change, stale when it does not, empty without one.
func (c *SandboxCheckpoints) Lost() {
	accepted := c.State.Accepted
	if accepted == nil {
		c.State.Loss, c.State.Notice = strPtr("empty"), strPtr(EmptyNotice)
	} else {
		loss := "stale"
		if accepted.Generation >= c.State.Generation {
			loss = "saved"
		}
		c.State.Loss, c.State.Notice = &loss, strPtr(ReplacingNotice)
	}
	c.sandboxID = ""
}

// RestoreFrom is the checkpoint a replacement restores after a loss, or "".
func (c *SandboxCheckpoints) RestoreFrom() string {
	if c.State.Loss != nil && c.State.Accepted != nil {
		return c.State.Accepted.CheckpointID
	}
	return ""
}

// Reattach observes the driver of a reattached sandbox.
func (c *SandboxCheckpoints) Reattach(driver any) { c.observe(driver) }

// Provision observes a provisioned sandbox and says what a replacement restored.
func (c *SandboxCheckpoints) Provision(_ context.Context, driver any) error {
	c.observe(driver)
	loss, accepted := c.State.Loss, c.State.Accepted
	if loss == nil || accepted == nil {
		return nil
	}
	if c.driver != nil && c.driver.RestoredFrom() == accepted.CheckpointID {
		if *loss == "saved" {
			c.State.Notice = strPtr(RestoredSavedNotice)
		} else {
			c.State.Notice = strPtr(RestoredStaleNotice)
		}
		return nil
	}
	c.logger().Warn("sandbox_checkpoint_not_restored", "session_id", c.sessionID, "checkpoint_id", accepted.CheckpointID)
	c.State.Accepted = nil
	c.State.Notice = strPtr(RestoreFailedNotice)
	return nil
}

func (c *SandboxCheckpoints) observe(driver any) {
	c.driver, _ = driver.(SandboxCheckpointing)
	c.sandboxID = ""
	if c.driver != nil {
		c.sandboxID = c.driver.SandboxID()
	}
}

func (c *SandboxCheckpoints) boundDriver() SandboxCheckpointing {
	if c.driver == nil || c.sandboxID == "" || c.driver.SandboxID() != c.sandboxID {
		return nil
	}
	return c.driver
}

// Checkpoint saves the sandbox while it is idle and changed since the last checkpoint. A failure is logged; only a
// cancel is returned.
func (c *SandboxCheckpoints) Checkpoint(ctx context.Context, isIdle func() bool) error {
	driver, sandboxID, generation, accepted := c.boundDriver(), c.sandboxID, c.State.Generation, c.State.Accepted
	if driver == nil || !isIdle() || accepted != nil && accepted.Generation >= generation {
		return nil
	}
	checkpointID, err := driver.Checkpoint(ctx, fmt.Sprintf("%s-c%d", sandboxID, generation), c.sessionID, generation)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return err
		}
		c.logger().Warn("sandbox_checkpoint_failed", "session_id", c.sessionID, "error_type", fmt.Sprintf("%T", err))
		return nil
	}
	accepted = c.State.Accepted
	if c.sandboxID == sandboxID && (accepted == nil || accepted.Generation < generation) {
		c.accept(SandboxCheckpoint{CheckpointID: checkpointID, Generation: generation})
	}
	return nil
}

// BeforeRelease pauses a sandbox that pauses, keeping its checkpoint, and resumes it when it is used again meanwhile.
func (c *SandboxCheckpoints) BeforeRelease(ctx context.Context, stillUnused func() bool) (bool, error) {
	bound, sandboxID := c.boundDriver(), c.sandboxID
	pausing, ok := bound.(SandboxPausing)
	if bound == nil || !ok {
		return false, nil
	}
	generation := c.State.Generation
	checkpointID, err := pausing.Pause(ctx)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return false, err
		}
		c.logger().Warn("sandbox_idle_pause_failed", "session_id", c.sessionID, "error_type", fmt.Sprintf("%T", err))
		return true, nil
	}
	if c.sandboxID == sandboxID {
		c.accept(SandboxCheckpoint{CheckpointID: checkpointID, Generation: generation})
	}
	if !stillUnused() {
		if err := pausing.Resume(ctx); err != nil {
			if errors.Is(err, context.Canceled) {
				return true, err
			}
			c.logger().Warn("sandbox_resume_failed", "session_id", c.sessionID, "error_type", fmt.Sprintf("%T", err))
		}
	}
	return true, nil
}

// Notice is the notice the Session's user is owed, or "".
func (c *SandboxCheckpoints) Notice() string {
	if c.State.Notice == nil {
		return ""
	}
	return *c.State.Notice
}

// NoticeDelivered forgets a notice once delivered.
func (c *SandboxCheckpoints) NoticeDelivered(notice string) {
	if c.State.Notice != nil && *c.State.Notice == notice {
		c.State.Notice = nil
	}
}

// Continuation is what a run carries across Continue-As-New.
func (c *SandboxCheckpoints) Continuation() map[string]any {
	encoded, _ := json.Marshal(c.State)
	var out map[string]any
	_ = json.Unmarshal(encoded, &out)
	return out
}

var _ SandboxDurability = (*SandboxCheckpoints)(nil)
