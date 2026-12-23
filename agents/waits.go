package agents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Waits mirror vibe_agents.sdk.client.turn_waits and approvals: a wait follows the turn's events, answers its
// callbacks with the handlers it has, and returns the turn's record when the turn ends, when it waits on a callback
// no handler answers, or at the deadline.

// wait waits for the turn under config.
func (t *Turn) wait(ctx context.Context, config *runConfig) (TurnState, error) {
	s := t.session
	if err := s.open(ctx); err != nil {
		return nil, err
	}
	var deadline time.Time
	if config.timeout != nil {
		deadline = time.Now().Add(*config.timeout)
	}
	after := ""
	if config.after != nil {
		if _, err := localPosition(s.id, *config.after); err != nil {
			return nil, err
		}
		after = *config.after
	}
	// The wait reads the events after `after` (or all, keeping this turn's): a callback opened among them counts.
	cursor := after
	counted := map[string]bool{}
	kept := map[string]bool{}
	answered := map[string]bool{}
	// A cursor names a position in the turn: the turn is taken to run there (Python active_turn_at).
	owner := turnEvents{}
	if after != "" {
		owner.active = t.id
	}
	// Each pass watches on its own context, so the watch of a pass the wait left ends with it.
	var watch passWatch
	defer watch.stop()
	for {
		changed, err := s.transport.Watch(watch.next(ctx), s.id)
		if err != nil {
			return nil, err
		}
		deliver := func() error {
			events, _, err := s.transport.ReadEvents(ctx, s.id, cursor)
			if err != nil {
				return err
			}
			for _, event := range events {
				cursor = event.Header().ID
				if opened, ok := event.(CallbackOpened); ok {
					counted[opened.Callback.Header().ID] = true
				}
				for _, owned := range owner.take(event, t.id) {
					if config.onEvent != nil {
						if err := config.onEvent(ctx, owned); err != nil {
							return err
						}
					}
				}
			}
			return nil
		}
		if err := deliver(); err != nil {
			return nil, err
		}
		state, err := s.transport.ReadTurn(ctx, s.id, t.id)
		if err != nil {
			return nil, err
		}
		switch current := state.(type) {
		case Running:
		case Blocked:
			progressed, err := t.answerCallbacks(ctx, config, current.Callbacks, kept, answered, &deadline)
			if err != nil {
				return nil, err
			}
			if progressed {
				continue
			}
			for _, callback := range current.Callbacks {
				id := callback.Header().ID
				subagent := callback.Header().SessionID != s.id
				if after == "" || counted[id] || subagent {
					return current, nil
				}
			}
		default:
			if err := deliver(); err != nil {
				return nil, err
			}
			return state, nil
		}
		var timer *time.Timer
		var expired <-chan time.Time
		if !deadline.IsZero() {
			remaining := time.Until(deadline)
			if remaining <= 0 {
				return state, nil
			}
			timer = time.NewTimer(remaining)
			expired = timer.C
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-expired:
			return s.transport.ReadTurn(ctx, s.id, t.id)
		case <-changed:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

// answerCallbacks answers the open callbacks a handler covers. It reports whether it answered one. A handler that
// fails returns its error: the callback stays open and the turn keeps running.
func (t *Turn) answerCallbacks(ctx context.Context, config *runConfig, callbacks []OpenCallback, kept,
	answered map[string]bool, deadline *time.Time) (bool, error) {
	progressed := false
	for _, callback := range callbacks {
		header := callback.Header()
		if kept[header.ID] || answered[header.ID] {
			continue
		}
		var answer any
		var err error
		switch cb := callback.(type) {
		case OpenApproval:
			if config.onApproval == nil {
				continue
			}
			answer, err = t.approve(ctx, config.onApproval, cb)
		case OpenSignIn:
			if config.onSignIn == nil {
				continue
			}
			answer, err = signIn(ctx, config.onSignIn, cb)
		case OpenClientToolCall:
			if config.onClientTool == nil {
				continue
			}
			started := time.Now()
			var handled bool
			answer, handled, err = t.answerClientTool(ctx, config.onClientTool, cb)
			if !deadline.IsZero() {
				// Client-tool code does not count against the wait's timeout.
				*deadline = deadline.Add(time.Since(started))
			}
			if !handled {
				continue
			}
		default:
			continue
		}
		if err != nil {
			return false, err
		}
		if _, ok := answer.(KeepCallbackOpen); ok {
			kept[header.ID] = true
			continue
		}
		answered[header.ID] = true
		target := &Turn{session: &Session{id: header.SessionID, transport: t.session.transport, opened: true},
			id: header.TurnID}
		if _, err := target.session.transport.Answer(ctx, header.SessionID, header.ID, answer); err != nil {
			if _, ok := callback.(OpenClientToolCall); ok {
				return false, NewClientToolAnswerError(header.ID, header.SessionID, header.TurnID, err)
			}
			return false, err
		}
		progressed = true
	}
	return progressed, nil
}

func stillOpen(kind string, cb CallbackHeader, err error) error {
	return fmt.Errorf("%w (%s %s of session %s, turn %s, is still open)", err, kind, cb.ID, cb.SessionID, cb.TurnID)
}

func (t *Turn) approve(ctx context.Context, handler ApprovalHandler, cb OpenApproval) (any, error) {
	cc := NewApprovalCallbackContext(CallbackSession{ID: cb.SessionID, TurnID: cb.TurnID}, cb.ID)
	response, err := handler(ctx, cc, cb.Request)
	if err != nil {
		return nil, stillOpen("Approval", cb.CallbackHeader, err)
	}
	switch answer := response.(type) {
	case AllowApproval:
		if answer.Scope == ApprovalScopeSession && cb.Request.Hook != nil {
			return nil, stillOpen("Approval", cb.CallbackHeader, NewSdkError("a hook's approval cannot be allowed "+
				"for the whole session"))
		}
		return answer, answer.Validate()
	case DenyApproval:
		return answer, answer.Validate()
	case KeepCallbackOpen:
		return answer, nil
	}
	return nil, stillOpen("Approval", cb.CallbackHeader, sdkErrorf("An approval handler returns "+
		"agents.AllowApproval, agents.DenyApproval, or agents.KeepCallbackOpen() to keep the approval open, not %s",
		describedValue(response)))
}

func describedValue(value any) string {
	if value == nil {
		return "None"
	}
	return fmt.Sprintf("%T", value)
}

func signIn(ctx context.Context, handler SignInHandler, cb OpenSignIn) (any, error) {
	response, err := handler(ctx, cb)
	if err != nil {
		return nil, stillOpen("Sign-in", cb.CallbackHeader, err)
	}
	switch answer := response.(type) {
	case SignInAnswer:
		if err := answer.CheckAnswers(cb.ID, cb.Requests); err != nil {
			return nil, stillOpen("Sign-in", cb.CallbackHeader, err)
		}
		return answer, nil
	case KeepCallbackOpen:
		return answer, nil
	}
	return nil, stillOpen("Sign-in", cb.CallbackHeader, sdkErrorf("A sign-in handler returns SignInAnswer, or "+
		"agents.KeepCallbackOpen() to keep the sign-in open, not %s", describedValue(response)))
}

// answerClientTool runs the answer of a client tool call. It reports false when no answer covers the tool. An
// answer that fails follows the agent's tool_errors: the model reads that the call failed, or, with "raise", the
// wait returns the error and the call stays open.
func (t *Turn) answerClientTool(ctx context.Context, answers *ClientToolAnswers, cb OpenClientToolCall) (any, bool, error) {
	arguments, _ := json.Marshal(cb.Call.Arguments)
	tc := NewClientToolAnswerContext(CallbackSession{ID: cb.SessionID, TurnID: cb.TurnID}, cb.ID)
	var result any
	var err error
	if answer, ok := answers.Answer(cb.Call.Name); ok {
		result, err = answer.Call(ctx, tc, arguments)
	} else if handler := answers.Default(); handler != nil {
		result, err = handler(ctx, cb.Call)
	} else {
		return nil, false, nil
	}
	if err == nil {
		return result, true, nil
	}
	toolErrors := DefaultToolErrors
	if agent := t.session.agent; agent != nil {
		toolErrors = agent.toolErrors
	}
	var toolError *ToolError
	if toolErrors == ToolErrorsRaise && !errors.As(err, &toolError) {
		return nil, true, err
	}
	failed, convErr := FailedToolResult(err, toolErrors)
	if convErr != nil {
		return nil, true, convErr
	}
	return failed, true, nil
}

// turnEvents tells which events of the session's log are a turn's (Python client.events.follow): its own, the ones
// that name no turn while it runs, such as SessionUpdated, and the ones that named no turn while none ran, which
// come at its start when it is the next turn.
type turnEvents struct {
	active string
	held   []Event
}

// take returns the events of turn the log gives with event, in order.
func (w *turnEvents) take(event Event, turn string) []Event {
	owner := w.active
	if id := event.Header().TurnID; id != nil {
		owner = *id
	}
	if owner == "" {
		w.held = append(w.held, event)
		return nil
	}
	// The first event a turn owns tells which turn the held events belong to.
	var out []Event
	if owner == turn {
		out = append(out, w.held...)
	}
	w.held = nil
	if _, started := event.(TurnStarted); started {
		w.active = owner
	}
	if _, ended := event.(TurnEnded); ended && owner == w.active {
		w.active = ""
	}
	if owner == turn {
		out = append(out, event)
	}
	return out
}
