package remote

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionsclient"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/vibehttp"
)

// The Transport seam's reads. Each advances a projection of the Session v1 stream from the retained history,
// then answers from it (Python remote.py _read_current_projection and _advance_projection).

// readCurrentProjection advances the transport's shared read projection. Session reads and History and Turn
// pages share it, so a caller that reads the same session repeatedly fetches only the history retained since
// its last read instead of replaying it from the beginning every time.
func (t *Transport) readCurrentProjection(ctx context.Context) (*projection, error) {
	t.mu.Lock()
	projection := t.readProjection
	t.mu.Unlock()
	if projection == nil {
		// The product row is read before the lock is taken: reading it takes the lock itself.
		product, err := t.readBoundSession(ctx)
		if err != nil {
			return nil, err
		}
		projection, err = NewProjection(product, t.refusedTurnIDs)
		if err != nil {
			return nil, err
		}
		t.mu.Lock()
		if t.readProjection == nil {
			t.readProjection = projection
		} else {
			projection = t.readProjection
		}
		t.mu.Unlock()
	}
	if err := t.advanceProjection(ctx, projection); err != nil {
		return nil, err
	}
	return projection, nil
}

// advanceProjection reads each page of the retained history after the projection's cursor and folds it.
func (t *Transport) advanceProjection(ctx context.Context, projection *projection) error {
	projection.dropRefusedTurn()
	cursor := ""
	if projection.productCursor != nil {
		cursor = *projection.productCursor
	}
	for {
		page, err := t.sessions.ReadSessionEventsHistory(ctx, projection.sessionID(), 200, cursor)
		if err != nil {
			return publicError(err)
		}
		for i := range page.Events {
			observed, err := t.openedFrame(page.Events[i])
			if err != nil {
				return err
			}
			projection.Apply(observed)
			projection.takePending()
		}
		if page.NextCursor == nil {
			return nil
		}
		cursor = *page.NextCursor
	}
}

// ReadTurn reads a turn's state now.
func (t *Transport) ReadTurn(ctx context.Context, sessionID, turnID string) (agents.TurnState, error) {
	if err := t.requireBound(sessionID); err != nil {
		return nil, err
	}
	projection, err := t.readCurrentProjection(ctx)
	if err != nil {
		return nil, err
	}
	view, ok := projection.turns[turnID]
	if !ok {
		return nil, agents.NewTurnNotFoundError(sessionID, turnID)
	}
	return turnStateOf(sessionID, view, projection), nil
}

// History reads the session's history entries.
func (t *Transport) History(ctx context.Context, sessionID string) ([]agents.Entry, error) {
	if err := t.requireBound(sessionID); err != nil {
		return nil, err
	}
	projection, err := t.readCurrentProjection(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]agents.Entry, 0, len(projection.rendered.Entries))
	for _, entry := range projection.rendered.Entries {
		encoded, err := json.Marshal(entry)
		if err != nil {
			return nil, agents.NewSdkError(err.Error())
		}
		decoded, err := agents.DecodeEntry(encoded)
		if err != nil {
			// An entry this SDK cannot read is left out rather than failing the others.
			continue
		}
		out = append(out, decoded)
	}
	return out, nil
}

// LastTurn is the ID of the session's newest turn, or "".
func (t *Transport) LastTurn(ctx context.Context, sessionID string) (string, error) {
	projection, err := t.readCurrentProjection(ctx)
	if err != nil {
		return "", err
	}
	if len(projection.turnOrder) == 0 {
		return "", nil
	}
	return projection.turnOrder[len(projection.turnOrder)-1], nil
}

// Subagents returns the direct subagents of the session (Python _list_subagents).
func (t *Transport) Subagents(ctx context.Context, sessionID string) ([]agents.SessionInfo, error) {
	if err := t.requireBound(sessionID); err != nil {
		return nil, err
	}
	page, err := t.sessions.ListSessions(ctx, sessionsclient.DirectChildrenScope(sessionID), true, 200, "")
	if err != nil {
		return nil, publicError(err)
	}
	out := make([]agents.SessionInfo, 0, len(page.Items))
	for _, item := range page.Items {
		out = append(out, sessionInfoOf(buildSessionFromProduct(&item)))
	}
	return out, nil
}

// catalogPageSize is the control plane's largest page.
const catalogPageSize = 200

// ListSessions lists the sessions the control plane reaches, newest first, reading pages as needed (Python
// listing._deployed_sessions and _iterate).
func (t *Transport) ListSessions(ctx context.Context, params agents.ListSessionsParams) ([]agents.SessionInfo, error) {
	var scope sessionsclient.Scope
	switch params.Scope {
	case agents.ScopeChildren:
		scope = sessionsclient.DirectChildrenScope(params.Parent)
	case agents.ScopeTree:
		scope = sessionsclient.TreeScope(params.Root)
	default:
		scope = sessionsclient.RootsScope()
	}
	scopedID := params.Root
	if scopedID == "" {
		scopedID = params.Parent
	}
	var out []agents.SessionInfo
	cursor := ""
	for {
		page, err := t.sessions.ListSessions(ctx, scope, false, catalogPageSize, cursor)
		if err != nil {
			var apiErr *vibehttp.APIResponseError
			if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound && scopedID != "" {
				// The control plane answers 404 for a root or a parent that the API key cannot read.
				return nil, agents.NewSessionNotFoundError(scopedID, "")
			}
			return nil, publicError(err)
		}
		for _, item := range page.Items {
			info := sessionInfoOf(buildSessionFromProduct(&item))
			if params.Status != "" && info.Status != params.Status {
				continue
			}
			out = append(out, info)
			if params.Limit > 0 && len(out) >= params.Limit {
				return out, nil
			}
		}
		if page.NextCursor == nil {
			return out, nil
		}
		cursor = *page.NextCursor
	}
}

// openedFrame is one retained frame with its sealed parts opened, when this handle has the key of encrypted
// Sessions (Python _opened).
func (t *Transport) openedFrame(observed sessionsclient.ObservedControllerEventResponse) (*sessionsclient.ObservedControllerEventResponse, error) {
	if t.deployment.ContentKey == nil || observed.Event == nil {
		return &observed, nil
	}
	opened, err := OpenedFrame(t.deployment.ContentKey, observed.Event)
	if err != nil {
		return nil, err
	}
	observed.Event = opened
	return &observed, nil
}

// Rename sets the session's title; nil clears it (Python app_server/catalog/rename). An encrypted Session
// takes no title: it would be stored in clear.
func (t *Transport) Rename(ctx context.Context, sessionID string, title *string) error {
	if err := t.requireBound(sessionID); err != nil {
		return err
	}
	if title != nil && t.deployment.ContentKey != nil {
		return &agents.SessionEncryptionMismatchError{AgentsError: agents.AgentsError{Message: "Encrypted sessions take no title: it would be stored in clear"}}
	}
	_, err := t.sessions.RenameSession(ctx, sessionID, title)
	return publicError(err)
}

// Archive archives or unarchives the session (Python app_server/catalog/archive).
func (t *Transport) Archive(ctx context.Context, sessionID string, archived bool) error {
	if err := t.requireBound(sessionID); err != nil {
		return err
	}
	_, err := t.sessions.ArchiveSession(ctx, sessionID, archived)
	return publicError(err)
}
