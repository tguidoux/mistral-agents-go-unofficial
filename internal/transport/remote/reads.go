package remote

import (
	"context"

	"github.com/tguidoux/mistralai-agents-go/agents"
)

// The Transport seam's reads. Each advances a projection of the Session v1 stream from the retained history,
// then answers from it (Python remote.py _read_current_projection and _advance_projection).

// readCurrentProjection advances the transport's shared read projection. Session reads and History and Turn
// pages share it, so a caller that reads the same session repeatedly fetches only the history retained since
// its last read instead of replaying it from the beginning every time.
func (t *Transport) readCurrentProjection(ctx context.Context) (*projection, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.readProjection == nil {
		product, err := t.readBoundSession(ctx)
		if err != nil {
			return nil, err
		}
		projection, err := NewProjection(product, t.refusedTurnIDs)
		if err != nil {
			return nil, err
		}
		t.readProjection = projection
	}
	if err := t.advanceProjection(ctx, t.readProjection); err != nil {
		return nil, err
	}
	return t.readProjection, nil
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
		for _, observed := range page.Events {
			projection.Apply(&observed)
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
