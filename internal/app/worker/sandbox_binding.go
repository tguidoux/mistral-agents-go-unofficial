package worker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/harness"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sandbox"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// How a Session's sandbox reports its provisioning and keeps its files past a loss (Python session_binding:
// SandboxProvisioningProgress attached with sandbox_resource.on_provisioning, and the sandbox_lifecycle_factory's
// durability given to open_sandbox_resource). The harness provisions the sandbox inside the turn activities, so the
// progress notice is published from there, through the worker's event publisher.

// managedSandboxHost is a harness sandbox host whose provisioning a worker can observe.
type managedSandboxHost interface {
	SandboxManager() *sandbox.Manager
}

// sandboxBinding is what OpenSession attaches to a root Session's sandbox.
type sandboxBinding struct {
	progress   *SandboxProvisioningProgress
	durability SandboxDurability
}

// bindSessionSandbox attaches the progress notice and the durability to the sandbox of config, a root Session's
// (Python: a child Session borrows its root's sandbox). It returns config unchanged when the agent has no managed
// sandbox.
func (a *activities) bindSessionSandbox(params sessionworkflow.SessionWorkflowStartInput, config *harness.AgentConfig,
	carried map[string]any) (*sandboxBinding, error) {
	if config == nil || params.ChildSession != nil {
		return nil, nil
	}
	host, ok := config.Sandbox.(managedSandboxHost)
	if !ok {
		return nil, nil
	}
	manager := host.SandboxManager()
	binding := &sandboxBinding{}
	if kind := a.managedSandboxKind(); kind != "" {
		binding.progress = NewSandboxProvisioningProgress(a.noticePublisher(params), kind, func() string { return "" },
			func() int64 { return time.Now().UnixMilli() }, randomID, a.options.RuntimeMetrics)
		manager.Provisioning = &provisioningObserver{progress: binding.progress}
	}
	// The coordinator sees only direct children, so a deeper tree could write while it checkpoints.
	childrenCanSpawn := config.SubagentsEnabled && config.SubagentPolicy.MaxDepth > 1
	if factory := a.sandboxLifecycleFactory(); factory != nil && !childrenCanSpawn {
		durability, err := factory(params, params.Principal, carried, params.SessionID)
		if err != nil {
			return nil, err
		}
		if durability != nil {
			binding.durability = durability
			manager.Durability = durabilityHook{durability}
		}
	}
	return binding, nil
}

// ManagedSandboxKind is the kind of a managed sandbox, "mistral" or "blokhus", or "" for any other (Python
// MistralSandbox's sandbox_kind).
func ManagedSandboxKind(authored agents.Sandbox) string {
	switch authored.(type) {
	case *agents.BlokhusSandbox:
		return "blokhus"
	case *agents.MistralSandbox:
		return "mistral"
	}
	return ""
}

// CheckpointsByDefault reports whether a sandbox restores its latest checkpoint when lost without a worker
// lifecycle factory: a Blokhus sandbox (Python Sandbox._checkpoints_by_default).
func CheckpointsByDefault(authored agents.Sandbox) bool {
	_, ok := authored.(*agents.BlokhusSandbox)
	return ok
}

// managedSandboxKind is the sandbox kind of the agent's managed sandbox ("mistral" or "blokhus"), or "" for any
// other sandbox, whose provisioning shows no notice (Python isinstance(sandbox, contracts.MistralSandbox)).
func (a *activities) managedSandboxKind() string {
	if a.options.Agent == nil {
		return ""
	}
	return ManagedSandboxKind(a.options.Agent.Environment())
}

// sandboxLifecycleFactory is the worker's factory, or the default one: checkpoints for a sandbox that checkpoints
// by default, a Blokhus sandbox (Python _default_sandbox_lifecycle_factory).
func (a *activities) sandboxLifecycleFactory() SandboxLifecycleFactory {
	if a.options.SandboxLifecycleFactory != nil {
		return a.options.SandboxLifecycleFactory
	}
	if a.options.Agent != nil && CheckpointsByDefault(a.options.Agent.Environment()) {
		return CheckpointsFactory
	}
	return nil
}

// noticePublisher publishes a Session's progress notices through the worker's event publisher, projected onto the
// Task Protocol as every event of the Session is (Python LegacyTaskSessionEventPublisher).
func (a *activities) noticePublisher(params sessionworkflow.SessionWorkflowStartInput) NoticePublisher {
	return &eventNoticePublisher{activities: a, sessionID: params.SessionID, sealed: params.ContentEncrypted}
}

// eventNoticePublisher sends progress notices as Session events.
type eventNoticePublisher struct {
	activities *activities
	sessionID  string
	// sealed publishes an encrypted Session's notices as sealed Session v1 entries (Python
	// EncryptedSessionV1HarnessEventPublisher, through seal_v1_entry).
	sealed bool
}

func (p *eventNoticePublisher) Publish(ctx context.Context, batch NoticeBatch) error {
	if p.sealed {
		return p.publishSealed(ctx, batch)
	}
	var events []json.RawMessage
	for _, event := range batch.Events {
		if event.Entry == nil {
			// The Task Protocol has no patch: a step shows when the notice completes.
			continue
		}
		encoded, err := json.Marshal(sessionworkflow.WorkflowSessionHistoryEntryEvent{
			Type: sessionworkflow.EventHistoryEntry, Entry: legacyNoticeEntry(*event.Entry)})
		if err != nil {
			return err
		}
		events = append(events, encoded)
	}
	if len(events) == 0 {
		return nil
	}
	return p.activities.PublishEvents(ctx, PublishEventsRequest{SessionID: p.sessionID,
		TaskType: sessionworkflow.SessionEventTaskType, Events: events})
}

// legacyNoticeEntry projects an operation_progress notice onto the Task Protocol's progress row (Python
// notice_to_legacy_task_protocol_payload).
func legacyNoticeEntry(entry NoticeEntry) *sessionworkflow.StateHistoryEntry {
	content := sessionworkflow.ProgressStateContent{Status: entry.Details["status"], Title: entry.Message,
		Content: entry.Details["content"]}
	if code, ok := entry.Details["code"]; ok {
		content.Code = &code
	}
	if content.Status == ProgressCancelled {
		// The Task Protocol's progress row has no cancelled status: a cancelled notice ends as a failure.
		content.Status = ProgressFailure
	}
	row := sessionworkflow.NewStateHistoryEntry(entry.ID, entry.Annotations, sessionworkflow.StateHistoryEntryPayload{
		Type: sessionworkflow.StateProgress, Content: content})
	row.GenerationStatus = entry.GenerationStatus
	return row
}

// provisioningObserver adapts SandboxProvisioningProgress to the sandbox manager's observer.
type provisioningObserver struct {
	progress *SandboxProvisioningProgress
}

func (o *provisioningObserver) ProvisioningStarted(_ context.Context, _ string, identity sandbox.ProvisioningIdentity) {
	o.progress.ProvisioningStarted(identity.Generation)
}

func (o *provisioningObserver) StageStarted(ctx context.Context, stage string) {
	_ = o.progress.StageStarted(ctx, stage)
}

func (o *provisioningObserver) ProvisioningFinished(ctx context.Context, stage string, err error) {
	if err == nil {
		_ = o.progress.ProvisioningFinished(ctx, nil)
		return
	}
	failure := &SandboxProvisioningError{Stage: stage, Retryable: !sandbox.IsRefusal(err), Err: err,
		FailureCode: provisioningFailureCode(stage, err, o.progress.run != nil && o.progress.run.replacement)}
	var refused *sandbox.RefusedError
	if errors.As(err, &refused) {
		failure.Refusal = refused.Message
	}
	_ = o.progress.ProvisioningFinished(ctx, failure)
}

func (o *provisioningObserver) ProvisioningCancelled(ctx context.Context) {
	_ = o.progress.ProvisioningCancelled(ctx)
}

// provisioningFailureCode is the code a Session failed by this provisioning error would report (Python
// classify_session_failure on a SandboxProvisioningError).
func provisioningFailureCode(stage string, err error, replacing bool) string {
	var refused *sandbox.RefusedError
	if errors.As(err, &refused) {
		switch refused.Type {
		case sandbox.RefusalAccessDenied:
			return sessionworkflow.FailureSandboxAccessDenied
		case sandbox.RefusalQuotaExceeded:
			return sessionworkflow.FailureSandboxQuotaExceeded
		case sandbox.RefusalDeploymentFailed:
			return sessionworkflow.FailureSandboxDeploymentFailed
		case sandbox.RefusalCreateRefused:
			return sessionworkflow.FailureSandboxCreateRefused
		case sandbox.RefusalBorrowRefused:
			return sessionworkflow.FailureSandboxBorrowRefused
		}
	}
	if replacing {
		return sessionworkflow.FailureSandboxReplacementFailed
	}
	switch stage {
	case "hooks":
		return sessionworkflow.FailureSandboxHookFailed
	case "workspace":
		return sessionworkflow.FailureSandboxWorkspaceSetupFailed
	}
	return sessionworkflow.FailureSandboxCreateFailed
}

// durabilityHook adapts a SandboxDurability to the sandbox manager's.
type durabilityHook struct{ durability SandboxDurability }

func (h durabilityHook) Lost()               { h.durability.Lost() }
func (h durabilityHook) RestoreFrom() string { return h.durability.RestoreFrom() }
func (h durabilityHook) Provision(ctx context.Context, runtime sandbox.Runtime) error {
	return h.durability.Provision(ctx, checkpointingDriver(runtime))
}

// checkpointingDriver is the driver SandboxCheckpoints observes: a runtime that checkpoints, with its sandbox id and
// the checkpoint it started from read from its state.
func checkpointingDriver(runtime sandbox.Runtime) any {
	checkpointer, ok := runtime.(interface {
		Checkpoint(ctx context.Context, idempotencyKey, sessionID string, changeGeneration int) (string, error)
		State() map[string]json.RawMessage
	})
	if !ok {
		return runtime
	}
	driver := &stateCheckpointing{runtime: checkpointer}
	if pausing, ok := runtime.(SandboxPausing); ok {
		return &pausingCheckpointing{stateCheckpointing: driver, pausing: pausing}
	}
	return driver
}

type stateCheckpointing struct {
	runtime interface {
		Checkpoint(ctx context.Context, idempotencyKey, sessionID string, changeGeneration int) (string, error)
		State() map[string]json.RawMessage
	}
}

func (d *stateCheckpointing) SandboxID() string {
	return sandbox.State(d.runtime.State()).String("sandbox_id")
}

func (d *stateCheckpointing) RestoredFrom() string { return sandbox.RestoredFrom(d.runtime.State()) }

func (d *stateCheckpointing) Checkpoint(ctx context.Context, idempotencyKey, sessionID string, changeGeneration int) (string, error) {
	return d.runtime.Checkpoint(ctx, idempotencyKey, sessionID, changeGeneration)
}

type pausingCheckpointing struct {
	*stateCheckpointing
	pausing SandboxPausing
}

func (d *pausingCheckpointing) Pause(ctx context.Context) (string, error) {
	return d.pausing.Pause(ctx)
}
func (d *pausingCheckpointing) Resume(ctx context.Context) error { return d.pausing.Resume(ctx) }

func randomID() string {
	raw := make([]byte, 16)
	_, _ = rand.Read(raw)
	raw[6] = raw[6]&0x0f | 0x40
	raw[8] = raw[8]&0x3f | 0x80
	encoded := hex.EncodeToString(raw)
	return encoded[0:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:]
}

// publishSealed publishes the notice's added and completed entries as sealed Session v1 states. A patch of an
// encrypted Session is not sent on its own: the completed entry carries the last step.
func (p *eventNoticePublisher) publishSealed(ctx context.Context, batch NoticeBatch) error {
	var events []json.RawMessage
	for _, event := range batch.Events {
		if event.Entry == nil {
			continue
		}
		entry := event.Entry
		plain := map[string]any{"id": entry.ID, "generation_status": entry.GenerationStatus, "created_at": entry.CreatedAt,
			"updated_at": entry.UpdatedAt, "annotations": entry.Annotations, "type": "notice", "level": entry.Level,
			"notice_kind": entry.NoticeKind, "message": entry.Message, "details": entry.Details}
		sealedEntry := map[string]any{"id": entry.ID, "generation_status": entry.GenerationStatus,
			"created_at": entry.CreatedAt, "updated_at": entry.UpdatedAt, "type": "encrypted", "entry_type": "notice"}
		if entry.TurnID != nil {
			plain["turn_id"], sealedEntry["turn_id"] = *entry.TurnID, *entry.TurnID
		}
		value, err := SealForCodec(plain)
		if err != nil {
			return err
		}
		sealedEntry["encrypted"] = value
		encoded, err := json.Marshal(map[string]any{"session_id": p.sessionID, "root_session_id": p.sessionID,
			"entry": sealedEntry})
		if err != nil {
			return err
		}
		events = append(events, encoded)
	}
	if len(events) == 0 {
		return nil
	}
	return p.activities.PublishEvents(ctx, PublishEventsRequest{SessionID: p.sessionID,
		TaskType: sessionworkflow.SessionV1EventTaskType, Events: events})
}
