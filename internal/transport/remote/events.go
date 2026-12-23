package remote

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/tguidoux/mistralai-agents-go/agents"
	"github.com/tguidoux/mistralai-agents-go/internal/vibehttp"
)

// The Transport seam's event reader (Python remote.py read_events). The seam is pull-based: ReadEvents returns
// the events after a cursor, and Watch says when the session next changed.

// errUndecodableCursor is the control plane's 400 to the history read that sends the caller's cursor.
var errUndecodableCursor = errors.New("the control plane cannot decode the cursor")

// ReadEvents returns the session's events after the cursor after ("" for the start), and whether the session
// has ended. Each event's ID is the transport's own: it names the session and the frame, so a reader can resume
// after it, including inside a frame that yielded several events.
func (t *Transport) ReadEvents(ctx context.Context, sessionID, after string) ([]agents.Event, bool, error) {
	if err := t.requireBound(sessionID); err != nil {
		return nil, false, err
	}
	after, _, err := SplitReconciledEventID(after, sessionID)
	if err != nil {
		return nil, false, err
	}
	cursor, subeventIndex, start, err := DecodeEventID(after, sessionID)
	if err != nil {
		return nil, false, err
	}
	if start {
		cursor = ""
	}
	var out []agents.Event
	// A resume inside a frame yields the rest of that frame first.
	if subeventIndex >= 0 {
		rest, err := t.resumeInsideFrame(ctx, cursor, subeventIndex)
		if err != nil {
			return nil, false, err
		}
		out = append(out, rest...)
	}
	// The reader folds into a projection of its own, aligned with its cursor: the shared read projection may
	// already hold later history, and folding a frame twice would drop its events.
	projection, err := t.projectionUpTo(ctx, cursor)
	if err != nil {
		return nil, false, err
	}
	page, err := t.sessions.ReadSessionEventsHistory(ctx, sessionID, 200, cursor)
	if err != nil {
		var apiErr *vibehttp.APIResponseError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusBadRequest {
			return nil, false, invalidCursor(after, sessionID)
		}
		return nil, false, publicError(err)
	}
	for i := range page.Events {
		observed, err := t.openedFrame(page.Events[i])
		if err != nil {
			return nil, false, err
		}
		items := projection.Apply(observed)
		items = append(items, projection.takePending()...)
		for index, item := range items {
			out = append(out, relayedEvent(sessionID, item, observed.Sequence, index, len(items)))
		}
		// The shared projection remembers what a reader was given, so Watch does not report it as a change.
		t.markRead(observed.Sequence)
	}
	return out, projection.Session().Status == agents.SessionTerminated, nil
}

// resumeInsideFrame is the events of the frame at cursor after its subeventIndex-th, which a resume inside
// that frame reads next.
func (t *Transport) resumeInsideFrame(ctx context.Context, cursor string, subeventIndex int) ([]agents.Event, error) {
	projection, err := t.projectionBefore(ctx, cursor, false)
	if err != nil {
		return nil, err
	}
	page, err := t.sessions.ReadSessionEventsHistory(ctx, t.sessionID, 200, "")
	if err != nil {
		var apiErr *vibehttp.APIResponseError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusBadRequest {
			return nil, errUndecodableCursor
		}
		return nil, publicError(err)
	}
	for i := range page.Events {
		observed, err := t.openedFrame(page.Events[i])
		if err != nil {
			return nil, err
		}
		if observed.Sequence == cursor {
			items := projection.Apply(observed)
			items = append(items, projection.takePending()...)
			if subeventIndex >= len(items)-1 {
				// The last event of a frame carries no sub-index: a cursor inside it names nothing after it.
				return nil, invalidCursor(cursor, t.sessionID)
			}
			var out []agents.Event
			for index := subeventIndex + 1; index < len(items); index++ {
				out = append(out, relayedEvent(t.sessionID, items[index], cursor, index, len(items)))
			}
			return out, nil
		}
		projection.Apply(observed)
		projection.takePending()
	}
	return nil, invalidCursor(cursor, t.sessionID)
}

// projectionUpTo is a projection that folded the retained history up to and including the frame at cursor
// ("" for none), so a read after that cursor folds only what follows (Python _build_stream_projection).
func (t *Transport) projectionUpTo(ctx context.Context, cursor string) (*projection, error) {
	return t.projectionBefore(ctx, cursor, true)
}

// projectionBefore is projectionUpTo; with inclusive false it stops before the frame at cursor.
func (t *Transport) projectionBefore(ctx context.Context, cursor string, inclusive bool) (*projection, error) {
	product, err := t.readBoundSession(ctx)
	if err != nil {
		return nil, err
	}
	projection, err := NewProjection(product, t.refusedTurnIDs)
	if err != nil {
		return nil, err
	}
	if cursor == "" {
		return projection, nil
	}
	page, err := t.sessions.ReadSessionEventsHistory(ctx, t.sessionID, 200, "")
	if err != nil {
		var apiErr *vibehttp.APIResponseError
		if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusBadRequest {
			return nil, errUndecodableCursor
		}
		return nil, publicError(err)
	}
	for i := range page.Events {
		observed, err := t.openedFrame(page.Events[i])
		if err != nil {
			return nil, err
		}
		if observed.Sequence == cursor {
			if inclusive {
				projection.Apply(observed)
				projection.takePending()
			}
			return projection, nil
		}
		projection.Apply(observed)
		projection.takePending()
	}
	return projection, nil
}

// Session is the session the stream reports.
func (p *projection) Session() sessionView { return p.state() }

func invalidCursor(cursor, sessionID string) error {
	return agents.NewInvalidCursorError(fmt.Sprintf("after=%s is not an event cursor of session %s: pass a "+
		"cursor this session gave, or after=None", pyRepr(cursor), sessionID), &cursor)
}

// relayedEvent is the SDK event that carries item, with the transport's id. A frame that yields several
// events numbers all but its last with a sub-index.
func relayedEvent(sessionID string, item relayed, sequence string, index, count int) agents.Event {
	id := EncodeEventID(sessionID, sequence, -1)
	if count > 1 && index < count-1 {
		id = EncodeEventID(sessionID, sequence, index)
	}
	header := agents.EventHeader{ID: id, SessionID: sessionID}
	if item.TurnID != "" {
		turnID := item.TurnID
		header.TurnID = &turnID
	}
	return sdkEvent(header, item.Raw)
}

// sdkEvent is the SDK's event for a Session v1 payload. The v1 types the SDK models map to its own names; a
// type it does not model is an UnknownEvent that keeps the payload as it came.
func sdkEvent(header agents.EventHeader, payload map[string]any) agents.Event {
	if payload == nil {
		return agents.UnknownEvent{EventHeader: header, Type: "unknown"}
	}
	kind := stringValue(payload["type"])
	switch kind {
	case "turn_started":
		return agents.TurnStarted{EventHeader: header}
	case "turn_updated":
		status := agents.TurnStatus(stringValue(objectValue(payload["turn"])["status"]))
		return agents.TurnUpdated{EventHeader: header, Status: status}
	case "turn_terminated":
		return agents.TurnEnded{EventHeader: header, State: turnEndedState(payload)}
	case "callback_opened":
		if open := openCallbackOf(objectValue(payload["callback"])); open != nil {
			return agents.CallbackOpened{EventHeader: header, Callback: open}
		}
	case "callback_resolved":
		return agents.CallbackResolved{EventHeader: header, CallbackID: stringValue(payload["callback_id"])}
	case "session_updated":
		session := objectValue(payload["session"])
		updated := agents.SessionUpdated{EventHeader: header, Status: agents.SessionStatus(stringValue(session["status"]))}
		if title, ok := session["title"].(string); ok {
			updated.Title = &title
		}
		return updated
	case "notice":
		return agents.Notice{EventHeader: header, Message: stringValue(payload["message"]),
			Level: agents.NoticeLevel(stringValue(payload["level"]))}
	case "history_entry_added", "history_entry_completed":
		encoded, _ := json.Marshal(payload["entry"])
		if entry, err := agents.DecodeEntry(encoded); err == nil {
			if kind == "history_entry_added" {
				return agents.EntryAdded{EventHeader: header, Entry: entry}
			}
			return agents.EntryCompleted{EventHeader: header, Entry: entry}
		}
	}
	return agents.UnknownEvent{EventHeader: header, Type: kind, Raw: rawMap(payload)}
}

// turnEndedState is the TurnState a turn_terminated payload carries, as the SDK's TurnEnded does.
func turnEndedState(payload map[string]any) agents.TurnState {
	turn := objectValue(payload["turn"])
	view := turnViewOf(turn)
	record := agents.TurnRecord{TurnID: view.ID}
	if view.TerminatedEventID != nil {
		record.Cursor = *view.TerminatedEventID
	}
	termination := objectValue(view.Termination)
	switch stringValue(termination["outcome"]) {
	case "completed":
		completed := agents.Completed{TurnRecord: record}
		if output, ok := termination["output"]; ok && output != nil {
			completed.Output, _ = json.Marshal(output)
		}
		return completed
	case "cancelled":
		cause, _ := termination["cause"].(string)
		return agents.Interrupted{TurnRecord: record, Cause: cause}
	case "failed":
		return agents.Failed{TurnRecord: record, Error: protocolErrorOf(objectValue(termination["error"]))}
	}
	raw, _ := json.Marshal(termination)
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	return agents.UnknownOutcome{TurnRecord: record, Outcome: stringValue(termination["outcome"]), Raw: fields}
}

// Watch returns a channel closed at the session's next change: the control plane's event stream sends a
// frame, or the stream ends. It is the server's signal, not a timer. A dropped stream is reopened within the
// reconnect budget (StreamReconnectBudgetSeconds, or SetReconnectBudget); when reconnecting fails for that
// long, the channel closes and the next Watch returns RemoteStreamLostError, as the event iterator raises it.
func (t *Transport) Watch(ctx context.Context, sessionID string) (<-chan struct{}, error) {
	if err := t.requireBound(sessionID); err != nil {
		return nil, err
	}
	t.mu.Lock()
	lost := t.streamLost
	t.streamLost = nil
	t.mu.Unlock()
	if lost != nil {
		return nil, lost
	}
	cursor := ""
	t.mu.Lock()
	if t.readProjection != nil && t.readProjection.productCursor != nil {
		cursor = *t.readProjection.productCursor
	}
	t.mu.Unlock()
	changed := make(chan struct{})
	go func() {
		defer close(changed)
		if err := t.watchStream(ctx, sessionID, cursor); err != nil {
			t.mu.Lock()
			if t.streamLost == nil {
				t.streamLost = err
			}
			t.mu.Unlock()
		}
	}()
	return changed, nil
}

// SetReconnectBudget bounds how long a dropped event stream is reconnected.
func (t *Transport) SetReconnectBudget(budget time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.reconnectBudget = &budget
}

func (t *Transport) reconnectBudgetSeconds() float64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.reconnectBudget != nil {
		return t.reconnectBudget.Seconds()
	}
	if t.deployment.ReconnectBudgetSeconds > 0 {
		return t.deployment.ReconnectBudgetSeconds
	}
	return StreamReconnectBudgetSeconds
}

// watchStream follows the event stream after cursor until a frame the reader was not given arrives, the
// session ends, or ctx is done. It returns the lost-stream error when reconnecting fails within the budget.
func (t *Transport) watchStream(ctx context.Context, sessionID, cursor string) error {
	budget := time.Duration(t.reconnectBudgetSeconds() * float64(time.Second))
	delay := time.Duration(streamReconnectInitialSeconds * float64(time.Second))
	var lostSince *time.Time
	var lastErr error
	for {
		if err := ctx.Err(); err != nil {
			return nil
		}
		lost := lostSince != nil
		attemptCtx := ctx
		cancel := func() {}
		if lost {
			attemptCtx, cancel = context.WithDeadline(ctx, lostSince.Add(budget))
		}
		err := t.followStream(attemptCtx, sessionID, cursor)
		if err == nil {
			cancel()
			return nil
		}
		cancel()
		if attemptCtx.Err() != nil && ctx.Err() == nil && !lost {
			// The caller's context ended the attempt: nothing to report.
			return nil
		}
		if !isTransientReadFailure(err) && attemptCtx.Err() == nil {
			return publicError(err)
		}
		if attemptCtx.Err() != nil && ctx.Err() != nil {
			return nil
		}
		now := time.Now()
		if lostSince == nil {
			lostSince = &now
		}
		lastErr = err
		remaining := lostSince.Add(budget).Sub(now)
		if remaining <= 0 {
			return agents.NewRemoteStreamLostError(sessionID, nil, fmt.Sprintf(
				"reconnecting failed for %.0f seconds, last error: %v", now.Sub(*lostSince).Seconds(), lastErr))
		}
		if err := sleepContext(ctx, min(delay, remaining)); err != nil {
			return nil
		}
		delay = min(time.Duration(delay.Seconds()*2*float64(time.Second)),
			time.Duration(streamReconnectMaxSeconds*float64(time.Second)))
	}
}

// followStream opens the event stream after cursor and returns nil at the first frame the reader was not
// given, when the session ended, or when the stream ended cleanly.
func (t *Transport) followStream(ctx context.Context, sessionID, cursor string) error {
	next, closeStream, err := t.sessions.StreamSessionEvents(ctx, sessionID, cursor, nil, nil)
	if err != nil {
		return err
	}
	defer closeStream()
	for {
		frame, ok, err := next()
		if err != nil {
			return &vibehttp.TransportError{Err: err}
		}
		if !ok {
			// The server closed the stream: it ends with the session, else the caller reconnects.
			product, err := t.readBoundSession(ctx)
			if err != nil {
				return err
			}
			if product.HasEnded() {
				return nil
			}
			return &vibehttp.TransportError{Err: errors.New("the event stream ended")}
		}
		if frame != nil && !t.hasRead(frame.Sequence) {
			return nil
		}
	}
}

// hasRead reports whether a reader was already given the frame at sequence.
func (t *Transport) hasRead(sequence string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.readSeen[sequence]
}

// markRead remembers that a reader was given the frame at sequence.
func (t *Transport) markRead(sequence string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.readSeen == nil {
		t.readSeen = map[string]bool{}
	}
	t.readSeen[sequence] = true
}
