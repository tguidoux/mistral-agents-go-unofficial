package worker

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"go.temporal.io/sdk/activity"
	"go.temporal.io/sdk/temporal"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// This file is the activity side of the listen mailbox (Python listen_mailbox's open_local_session,
// apply_to_local_session, close_local_session and local_turn_running): the in-process Session each mailbox holds
// in the listener's process.

// The mailbox's activity names (Python MAILBOX_*_ACTIVITY_NAME).
const (
	MailboxOpenActivityName  = "agents_sdk_listen_open"
	MailboxApplyActivityName = "agents_sdk_listen_apply"
	MailboxCloseActivityName = "agents_sdk_listen_close"
	MailboxTurnActivityName  = "agents_sdk_listen_turn_running"
	// MailboxStateKey is the key of MailboxState in app_context["continue_as_new"].
	MailboxStateKey = "agents_sdk_listen_mailbox"
	// mailboxNotServedErrorType is the open's error when this process has no opener for the mailbox's workflow.
	mailboxNotServedErrorType = "LISTEN_MAILBOX_NOT_SERVED"
)

// MailboxWorkflowName is the name of the mailbox workflow of the agent registered as agentName, and of its task
// queue (Python mailbox_workflow_name). Never the name of an agent the controller registers.
func MailboxWorkflowName(agentName string) string { return agentName + "_listen" }

// MailboxSession is the in-process Session a mailbox holds (Python the agent's Session handle).
type MailboxSession interface {
	// ID is the Session's id.
	ID() string
	// Admit sends an inbound event's prompt, named after the event, and returns the Turn it started or joined
	// (Python channels_local.admit). It returns *agents.SessionBusyError, *agents.SessionMessageRejectedError or
	// *agents.SessionTerminatedError when the Session did not take it.
	Admit(ctx context.Context, delivery sessionworkflow.InboundEventDelivery, prompt string, context *string) (string, error)
	// TurnRunning reports whether the Turn still runs: not waiting on a callback, and not ended.
	TurnRunning(ctx context.Context, turnID string) (bool, error)
	// Cancel ends the Session.
	Cancel(ctx context.Context) error
}

// SessionOpener opens one in-process Session of the listened agent (Python SessionOpener).
type SessionOpener func(ctx context.Context) (MailboxSession, error)

// AgentSessionOpener opens Sessions of agent with agent.StartSession.
func AgentSessionOpener(agent *agents.Agent) SessionOpener {
	return func(ctx context.Context) (MailboxSession, error) {
		session, err := agent.StartSession(ctx)
		if err != nil {
			return nil, err
		}
		return agentMailboxSession{session}, nil
	}
}

type agentMailboxSession struct{ session *agents.Session }

func (s agentMailboxSession) ID() string { return s.session.ID() }

func (s agentMailboxSession) Admit(ctx context.Context, delivery sessionworkflow.InboundEventDelivery, prompt string,
	context *string) (string, error) {
	key := sessionworkflow.InboundEventKey(delivery.InboundID, delivery.DedupKey)
	opts := []agents.RunOption{agents.WithIdempotencyKey("inbound:" + key)}
	if context != nil {
		opts = append(opts, agents.WithContext(*context))
	}
	turn, err := s.session.SendMessage(ctx, agents.UserText(prompt), opts...)
	if err != nil {
		return "", err
	}
	if turn.ID() == "" {
		return "", agents.NewSdkError(fmt.Sprintf("Session %s took the prompt of an inbound event but named no turn for it",
			s.session.ID()))
	}
	return turn.ID(), nil
}

func (s agentMailboxSession) TurnRunning(ctx context.Context, turnID string) (bool, error) {
	state, err := s.session.Turn(turnID).Get(ctx)
	if err != nil {
		return false, err
	}
	_, running := state.(agents.Running)
	return running, nil
}

func (s agentMailboxSession) Cancel(ctx context.Context) error { return s.session.Cancel(ctx) }

// MailboxOpenInput opens a mailbox's in-process Session (Python MailboxOpenInput).
type MailboxOpenInput struct {
	WorkflowName string `json:"workflow_name"`
	MailboxID    string `json:"mailbox_id"`
	SessionID    string `json:"session_id"`
	// Lost says a prompt was admitted before: the Session missing now was lost with the process that held it.
	Lost bool `json:"lost"`
}

// MailboxApplyInput is one event's prompt for the in-process Session of one mailbox (Python MailboxApplyInput).
type MailboxApplyInput struct {
	MailboxID string                               `json:"mailbox_id"`
	Delivery  sessionworkflow.InboundEventDelivery `json:"delivery"`
	Prompt    string                               `json:"prompt"`
	Context   *string                              `json:"context"`
}

// The results of an apply (Python MailboxApplyResult.result).
const (
	ApplyAdmitted = "admitted"
	ApplyRefused  = "refused"
	ApplyBusy     = "busy"
	ApplyEnded    = "ended"
	ApplyUnopened = "unopened"
)

// MailboxApplyResult is what the in-process Session did with the prompt (Python MailboxApplyResult).
type MailboxApplyResult struct {
	Result string  `json:"result"`
	TurnID *string `json:"turn_id"`
	Detail *string `json:"detail"`
}

// MailboxCloseInput closes a mailbox's in-process Session (Python MailboxCloseInput).
type MailboxCloseInput struct {
	MailboxID string `json:"mailbox_id"`
}

// MailboxTurnInput reads a Turn of a mailbox's in-process Session (Python MailboxTurnInput).
type MailboxTurnInput struct {
	MailboxID string `json:"mailbox_id"`
	TurnID    string `json:"turn_id"`
}

// held is the in-process Session of one mailbox, and the lock its activities take in turn (Python _Held).
type held struct {
	lock    chan struct{}
	session MailboxSession
}

func (h *held) acquire(ctx context.Context) error {
	select {
	case h.lock <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *held) release() { <-h.lock }

// MailboxHost holds what the mailbox activities of one listening process read (Python the module's _openers and
// _held): how to open a Session of each mailbox workflow, its inbound handlers, and the Sessions it holds.
type MailboxHost struct {
	mu       sync.Mutex
	openers  map[string]SessionOpener
	handlers map[string]InboundHandlers
	held     map[string]*held
	// abandoned counts the opens still running after their activity was cancelled.
	abandoned sync.WaitGroup
	// Logger receives the host's logs; nil for the default slog logger.
	Logger *slog.Logger
	// EventPublisher publishes the mailbox's Session events; nil publishes none.
	EventPublisher EventPublisher
}

// NewMailboxHost returns an empty host.
func NewMailboxHost() *MailboxHost {
	return &MailboxHost{openers: map[string]SessionOpener{}, handlers: map[string]InboundHandlers{},
		held: map[string]*held{}}
}

func (h *MailboxHost) logger() *slog.Logger {
	if h.Logger != nil {
		return h.Logger
	}
	return slog.Default()
}

// Register keeps the opener and the inbound handlers of the mailbox workflow workflowName.
func (h *MailboxHost) Register(workflowName string, opener SessionOpener, handlers InboundHandlers) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.openers[workflowName] = opener
	h.handlers[workflowName] = handlers
}

func (h *MailboxHost) heldFor(mailboxID string, create bool) *held {
	h.mu.Lock()
	defer h.mu.Unlock()
	entry := h.held[mailboxID]
	if entry == nil && create {
		entry = &held{lock: make(chan struct{}, 1)}
		h.held[mailboxID] = entry
	}
	return entry
}

// RunInboundHandler runs the handler of the event's inbound (Python run_inbound_handler_activity).
func (h *MailboxHost) RunInboundHandler(ctx context.Context, request InboundHandlerRequest) (InboundHandlerOutcome, error) {
	h.mu.Lock()
	handlers := h.handlers[request.WorkflowName]
	h.mu.Unlock()
	return runInboundHandler(ctx, handlers, request)
}

// OpenLocalSession opens the mailbox's in-process Session, unless this process holds one already (Python
// open_local_session). A cancel ends the activity at once; an open cancelled midway runs to its end and its
// Session is cancelled, since no mailbox holds it.
func (h *MailboxHost) OpenLocalSession(ctx context.Context, request MailboxOpenInput) error {
	entry := h.heldFor(request.MailboxID, true)
	stop := heartbeatWhileRunning(ctx)
	defer stop()
	if err := entry.acquire(ctx); err != nil {
		return err
	}
	defer entry.release()
	if entry.session != nil {
		return nil
	}
	h.mu.Lock()
	opener := h.openers[request.WorkflowName]
	h.mu.Unlock()
	if opener == nil {
		return temporal.NewApplicationErrorWithOptions(fmt.Sprintf("This worker serves no mailbox workflow '%s'",
			request.WorkflowName), mailboxNotServedErrorType, temporal.ApplicationErrorOptions{NonRetryable: true})
	}
	type opened struct {
		session MailboxSession
		err     error
	}
	done := make(chan opened, 1)
	h.abandoned.Add(1)
	go func() {
		defer h.abandoned.Done()
		session, err := opener(context.WithoutCancel(ctx))
		done <- opened{session, err}
	}()
	select {
	case result := <-done:
		if result.err != nil {
			return result.err
		}
		entry.session = result.session
	case <-ctx.Done():
		go func() {
			if result := <-done; result.err == nil && result.session != nil {
				_ = result.session.Cancel(context.Background())
			}
		}()
		return ctx.Err()
	}
	if request.Lost {
		h.logger().Warn("listen_local_session_reopened", "mailbox_session_id", request.SessionID,
			"session_id", entry.session.ID(),
			"detail", "the earlier conversation was lost with the process that held it; the handlers' state is kept")
	} else {
		h.logger().Info("listen_local_session_opened", "mailbox_session_id", request.SessionID,
			"session_id", entry.session.ID())
	}
	return nil
}

// ApplyToLocalSession sends an event's prompt to the mailbox's in-process Session (Python apply_to_local_session).
func (h *MailboxHost) ApplyToLocalSession(ctx context.Context, request MailboxApplyInput) (MailboxApplyResult, error) {
	entry := h.heldFor(request.MailboxID, false)
	if entry == nil {
		return MailboxApplyResult{Result: ApplyUnopened}, nil
	}
	if err := entry.acquire(ctx); err != nil {
		return MailboxApplyResult{}, err
	}
	defer entry.release()
	if entry.session == nil {
		return MailboxApplyResult{Result: ApplyUnopened}, nil
	}
	turnID, err := entry.session.Admit(ctx, request.Delivery, request.Prompt, request.Context)
	var busy *agents.SessionBusyError
	var rejected *agents.SessionMessageRejectedError
	var terminated *agents.SessionTerminatedError
	switch {
	case err == nil:
		return MailboxApplyResult{Result: ApplyAdmitted, TurnID: &turnID}, nil
	case errors.As(err, &busy):
		return MailboxApplyResult{Result: ApplyBusy}, nil
	case errors.As(err, &rejected):
		detail := "the session refused the prompt: " + rejected.Error()
		return MailboxApplyResult{Result: ApplyRefused, Detail: &detail}, nil
	case errors.As(err, &terminated):
		// Ended in this process, not by the mailbox, which cancels it only once it ends itself.
		entry.session = nil
		return MailboxApplyResult{Result: ApplyEnded}, nil
	}
	return MailboxApplyResult{}, err
}

// CloseLocalSession cancels the in-process Session of an ending mailbox, if this process holds one (Python
// close_local_session). The Session stays held when its cancel fails.
func (h *MailboxHost) CloseLocalSession(ctx context.Context, request MailboxCloseInput) error {
	entry := h.heldFor(request.MailboxID, false)
	if entry == nil {
		return nil
	}
	if err := entry.acquire(ctx); err != nil {
		return err
	}
	if entry.session != nil {
		if err := entry.session.Cancel(ctx); err != nil {
			entry.release()
			return err
		}
	}
	entry.release()
	h.mu.Lock()
	delete(h.held, request.MailboxID)
	h.mu.Unlock()
	return nil
}

// LocalTurnRunning reports whether the in-process Session still runs the Turn; nil when its state cannot be read
// (Python local_turn_running).
func (h *MailboxHost) LocalTurnRunning(ctx context.Context, request MailboxTurnInput) (*bool, error) {
	entry := h.heldFor(request.MailboxID, false)
	no := false
	if entry == nil || entry.session == nil {
		return &no, nil
	}
	running, err := entry.session.TurnRunning(ctx, request.TurnID)
	if err != nil {
		h.logger().Warn("listen_turn_state_unread", "turn_id", request.TurnID, "error_type", fmt.Sprintf("%T", err),
			"error_message", err.Error())
		return nil, nil
	}
	return &running, nil
}

// HeldSessions is the number of mailboxes whose in-process Session this process holds.
func (h *MailboxHost) HeldSessions() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	count := 0
	for _, entry := range h.held {
		if entry.session != nil {
			count++
		}
	}
	return count
}

// RegisterMailboxActivities registers the mailbox activities of host on a registry (Python MAILBOX_ACTIVITIES).
func RegisterMailboxActivities(registry ActivityRegistrar, host *MailboxHost) {
	registry.RegisterActivityWithOptions(host.RunInboundHandler, activity.RegisterOptions{Name: InboundHandlerActivityName})
	registry.RegisterActivityWithOptions(host.OpenLocalSession, activity.RegisterOptions{Name: MailboxOpenActivityName})
	registry.RegisterActivityWithOptions(host.ApplyToLocalSession, activity.RegisterOptions{Name: MailboxApplyActivityName})
	registry.RegisterActivityWithOptions(host.CloseLocalSession, activity.RegisterOptions{Name: MailboxCloseActivityName})
	registry.RegisterActivityWithOptions(host.LocalTurnRunning, activity.RegisterOptions{Name: MailboxTurnActivityName})
}

// heartbeatWhileRunning heartbeats the activity every few seconds until stop is called (Python
// heartbeat_while_running). Outside an activity it does nothing.
func heartbeatWhileRunning(ctx context.Context) (stop func()) {
	if !activity.IsActivity(ctx) {
		return func() {}
	}
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(5 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				activity.RecordHeartbeat(ctx)
			}
		}
	}()
	return func() { close(done) }
}
