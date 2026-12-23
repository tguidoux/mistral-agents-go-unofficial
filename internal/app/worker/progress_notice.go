package worker

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
)

// This file mirrors Python mistralai.vibe_agents.sdk.app.worker.progress_notice: one operation_progress notice, what
// a client shows as a progress card for one operation.

// The statuses of a progress notice (Python ProgressStatus).
const (
	ProgressStarted   = "started"
	ProgressProgress  = "progress"
	ProgressSuccess   = "success"
	ProgressFailure   = "failure"
	ProgressCancelled = "cancelled"
)

// HookProgressPhase is the phase of a Hook's progress card (Python HOOK_PROGRESS_PHASE).
const HookProgressPhase = "hook"

// NoticeEntry is the notice history entry a progress notice publishes (Python harness NoticeHistoryEntry), in the
// Session v1 wire's camelCase.
type NoticeEntry struct {
	ID               string            `json:"id"`
	Index            int               `json:"index"`
	TurnID           *string           `json:"turnId,omitempty"`
	GenerationStatus string            `json:"generationStatus"`
	CreatedAt        int64             `json:"createdAt"`
	UpdatedAt        int64             `json:"updatedAt"`
	Annotations      map[string]any    `json:"annotations"`
	Type             string            `json:"type"`
	Level            string            `json:"level"`
	NoticeKind       string            `json:"noticeKind"`
	Message          string            `json:"message"`
	Details          map[string]string `json:"details,omitempty"`
}

// JSONPatchAdd is one JSON Patch add operation.
type JSONPatchAdd struct {
	Op    string `json:"op"`
	Path  string `json:"path"`
	Value any    `json:"value"`
}

// NoticeEvent is one event a progress notice publishes: history_entry_added, history_entry_patched or
// history_entry_completed (Python HistoryEntry*Event).
type NoticeEvent struct {
	Type       string         `json:"type"`
	Entry      *NoticeEntry   `json:"entry,omitempty"`
	EntryID    string         `json:"entryId,omitempty"`
	EntryIndex *int           `json:"entryIndex,omitempty"`
	Patches    []JSONPatchAdd `json:"patches,omitempty"`
}

// NoticeBatch is one batch of Session events (Python SessionEventBatch).
type NoticeBatch struct {
	BatchID   string        `json:"batch_id"`
	EmittedAt int64         `json:"emitted_at"`
	Events    []NoticeEvent `json:"events"`
}

// NoticePublisher publishes one batch of a Session's events (Python SessionEventPublisher).
type NoticePublisher interface {
	Publish(ctx context.Context, batch NoticeBatch) error
}

// ProgressNotice is a notice opened once, changed at each step, and completed once with its outcome (Python
// ProgressNotice). Every change carries the whole details. Best effort: a failed send is logged and never fails the
// operation; the notice then sends nothing more. A cancel still propagates.
type ProgressNotice struct {
	publisher NoticePublisher
	sending   sync.Mutex
	phase     string
	now       func() int64
	entry     NoticeEntry
	details   map[string]string
	batches   int
	opened    bool
	completed bool
	broken    bool
	// Logger receives the failed sends; nil for the default slog logger.
	Logger *slog.Logger
}

// NewProgressNotice returns a notice not shown yet; turnID "" for none.
func NewProgressNotice(publisher NoticePublisher, noticeID, phase, title, turnID string, nowUnixMs func() int64) *ProgressNotice {
	now := nowUnixMs()
	entry := NoticeEntry{ID: noticeID, GenerationStatus: "generating", CreatedAt: now, UpdatedAt: now,
		Annotations: map[string]any{}, Type: "notice", Level: "info", NoticeKind: "operation_progress", Message: title}
	if turnID != "" {
		entry.TurnID = &turnID
	}
	return &ProgressNotice{publisher: publisher, phase: phase, now: nowUnixMs, entry: entry}
}

// ID is the notice's id.
func (n *ProgressNotice) ID() string { return n.entry.ID }

// Opened reports whether the notice is shown.
func (n *ProgressNotice) Opened() bool { return n.opened }

// CreatedAt is when the notice was made.
func (n *ProgressNotice) CreatedAt() int64 { return n.entry.CreatedAt }

// Open shows the notice, at its first step; code "" for none.
func (n *ProgressNotice) Open(ctx context.Context, content, code string) error {
	if n.opened {
		return fmt.Errorf("Progress notice %s is already open", n.ID())
	}
	n.opened = true
	n.details = n.stepDetails(ProgressStarted, content, code)
	n.entry.Details = n.details
	entry := n.entry
	return n.send(ctx, NoticeEvent{Type: "history_entry_added", Entry: &entry})
}

// Step shows the operation's next step. It does nothing once the notice is completed.
func (n *ProgressNotice) Step(ctx context.Context, content, code string) error {
	if !n.opened || n.completed {
		return nil
	}
	n.details = n.stepDetails(ProgressProgress, content, code)
	updatedAt := n.now()
	n.entry.Details, n.entry.UpdatedAt = n.details, updatedAt
	index := n.entry.Index
	return n.send(ctx, NoticeEvent{Type: "history_entry_patched", EntryID: n.entry.ID, EntryIndex: &index,
		Patches: []JSONPatchAdd{{Op: "add", Path: "/details", Value: n.details},
			{Op: "add", Path: "/updatedAt", Value: updatedAt}}})
}

// Complete ends the notice with the operation's outcome, once. With content "", it keeps the step it ended at.
// failureCode is the code a failed Session would report for the error; "" for none.
func (n *ProgressNotice) Complete(ctx context.Context, status, content, code, failureCode string) error {
	if !n.opened || n.completed {
		return nil
	}
	n.completed = true
	if n.broken {
		return nil
	}
	var details map[string]string
	if content == "" {
		details = make(map[string]string, len(n.details)+1)
		for key, value := range n.details {
			details[key] = value
		}
		details["status"] = status
	} else {
		details = n.stepDetails(status, content, code)
	}
	if failureCode != "" {
		details["failure_code"] = failureCode
	}
	n.entry.GenerationStatus = "complete"
	n.entry.UpdatedAt = n.now()
	n.entry.Level = "info"
	if status == ProgressFailure {
		n.entry.Level = "error"
	}
	n.entry.Details = details
	entry := n.entry
	if err := n.send(ctx, NoticeEvent{Type: "history_entry_completed", Entry: &entry}); err != nil {
		// A cancelled send completed nothing: whoever handles the cancel completes the notice again.
		n.completed = false
		return err
	}
	return nil
}

func (n *ProgressNotice) stepDetails(status, content, code string) map[string]string {
	details := map[string]string{"phase": n.phase, "status": status, "content": content}
	// A client that localizes the code reads an empty one as broken, so a step without one has none.
	if code != "" {
		details["code"] = code
	}
	return details
}

// send publishes one event, one at a time. Only a cancel is returned; any other failure breaks the notice.
func (n *ProgressNotice) send(ctx context.Context, event NoticeEvent) error {
	n.sending.Lock()
	defer n.sending.Unlock()
	if n.broken {
		return nil
	}
	batch := NoticeBatch{BatchID: fmt.Sprintf("%s:%d", n.entry.ID, n.batches), EmittedAt: n.now(),
		Events: []NoticeEvent{event}}
	n.batches++
	if err := n.publisher.Publish(ctx, batch); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		n.broken = true
		logger := n.Logger
		if logger == nil {
			logger = slog.Default()
		}
		logger.Warn("Progress notice publication failed", "entry_id", n.entry.ID, "error_type", fmt.Sprintf("%T", err))
	}
	return nil
}

// HookProgressCard is the progress card of a Hook running in an activity (Python hook_progress_card). Its id comes
// from key, so a retried activity shows the same card; turnID "" for a Hook called outside a Turn.
func HookProgressCard(publisher NoticePublisher, key, title, turnID string, nowUnixMs func() int64) *ProgressNotice {
	return NewProgressNotice(publisher, "progress:"+HookProgressPhase+":"+key, HookProgressPhase, title, turnID, nowUnixMs)
}
