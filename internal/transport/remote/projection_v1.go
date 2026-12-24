package remote

import (
	"encoding/json"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionsclient"
)

// The Session v1 read projection (Python projection_v1), as the Transport seam reads it.
//
// It keeps every Turn, not only the latest, because the transport serves a Turn list; and the session it reports
// starts non-terminal even when the product row is already finished, since the event reader stops as soon as the
// session reads terminated. The true product snapshot is kept aside and adopted once the replay is done.
//
// A Turn is listed as soon as the user message that started it is, not only from its own events: the Workflow
// publishes the message, with its Turn id, when the Runtime admits it, before the Runtime publishes turn_started.
// Until the Turn's own events arrive, the projection lists that Turn as running. A Turn whose message
// send_message was refused is not listed: the transport names those Turns.

// relayed is what a frame yields: the SDK event it carries, or the raw payload of one this SDK has no model for.
type relayed struct {
	// Event is the SDK event, when the payload is one this SDK knows.
	Event agents.Event
	// Raw is the payload as it came, for an event this SDK has no model for.
	Raw map[string]any
	// TurnID is the Turn the event is of, or "".
	TurnID string
}

// turnView is a Turn as the stream reports it.
type turnView struct {
	ID                  string
	Status              string
	StartedAfterEventID *string
	TerminatedEventID   *string
	Termination         map[string]any
	CompletedAt         any
}

// projection accumulates a Session v1 /events stream into the SDK's session view.
type projection struct {
	product       *sessionsclient.AgentSessionResponse
	productCursor *string
	rendered      *sessionsclient.RenderedSessionV1
	turns         map[string]turnView
	turnOrder     []string
	lastEmittedAt any
	seen          map[string]bool
	// unstartedTurnID is the Turn a user message named that the stream has not started yet, listed as running.
	unstartedTurnID *string
	refusedTurnIDs  map[string]bool
	pending         []relayed
	snapshot        sessionView
	fallback        sessionView
}

// newProjection starts a projection of the session's events, refusing a session in the legacy task protocol.
// NewProjection starts a projection of the session's events.
func NewProjection(product *sessionsclient.AgentSessionResponse, refusedTurnIDs map[string]bool) (*projection, error) {
	if product.SessionProtocol != sessionsclient.ProtocolSessionV1 {
		return nil, agents.NewLegacySessionError(product.AgentSessionID)
	}
	snapshot := buildSessionFromProduct(product)
	fallback := snapshot
	if fallback.Status == agents.SessionTerminated {
		fallback.Status = agents.SessionRunning
		fallback.Termination = nil
	}
	return &projection{product: product, rendered: sessionsclient.NewRenderedSessionV1(), turns: map[string]turnView{},
		seen: map[string]bool{}, refusedTurnIDs: refusedTurnIDs, snapshot: snapshot, fallback: fallback}, nil
}

func (p *projection) sessionID() string { return p.product.AgentSessionID }

// session is what the stream reported, or a non-terminal view of the product row before that.
func (p *projection) session() sessionView {
	if p.rendered.Session != nil {
		return p.streamSession()
	}
	return p.fallback
}

// streamSession is the session as the stream's last session_* event reports it.
func (p *projection) streamSession() sessionView {
	view := p.fallback
	object := p.rendered.Session
	view.Status = agents.SessionStatus(stringValue(object["status"]))
	if title, ok := object["title"].(string); ok {
		view.Title = &title
	} else if object["title"] == nil {
		view.Title = nil
	}
	if archived, ok := object["archivedAt"].(float64); ok {
		at := time.UnixMilli(int64(archived))
		view.ArchivedAt = &at
	}
	if termination := objectValue(object["termination"]); termination != nil {
		encoded, _ := json.Marshal(termination)
		if decoded, err := agents.DecodeTermination(encoded); err == nil {
			view.Termination = decoded
		}
	}
	return view
}

// activeTurnID is the live Turn, searched newest first because that is where it almost always is.
func (p *projection) activeTurnID() *string {
	for i := len(p.turnOrder) - 1; i >= 0; i-- {
		if p.turns[p.turnOrder[i]].Status != "terminated" {
			id := p.turnOrder[i]
			return &id
		}
	}
	return nil
}

// hasSeen reports whether apply already took the frame at sequence.
func (p *projection) hasSeen(sequence string) bool { return p.seen[sequence] }

// apply folds one product frame and returns what it yields.
// Apply folds one product frame and returns what it yields.
func (p *projection) Apply(observed *sessionsclient.ObservedControllerEventResponse) []relayed {
	sequence := observed.Sequence
	if p.seen[sequence] {
		p.productCursor = &sequence
		return nil
	}
	p.seen[sequence] = true
	previous := p.productCursor
	p.productCursor = &sequence
	parsed, legacy := sessionsclient.ParseSessionV1Event(observed.Event)
	if parsed == nil {
		// A frame this SDK cannot parse is dropped rather than raised on: each event stands alone. A legacy
		// task-protocol frame is skipped quietly.
		if !legacy {
			p.rendered.InvalidFrameCount++
		}
		return nil
	}
	p.rendered.ApplyParsed(parsed)
	p.lastEmittedAt = parsed["emittedAt"]
	payload := objectValue(parsed["payload"])
	kind := stringValue(payload["type"])
	switch kind {
	case "history_entry_added":
		p.listTurnOfUserMessage(objectValue(payload["entry"]))
	case "session_updated":
		if stringValue(objectValue(payload["session"])["status"]) == "terminated" {
			// The control plane appends one when an ended Session is renamed or archived. The transport relays
			// each Turn termination, then the event, under the frame's sequence.
			terminated := p.terminateLiveTurns(p.streamSession(), func(index int) string {
				return EncodeEventID(p.sessionID(), sequence, index)
			})
			if len(terminated) > 0 {
				p.pending = append(p.pending, terminated...)
				p.pending = append(p.pending, relayed{Raw: payload})
				return nil
			}
		}
	case "turn_started", "turn_updated", "turn_terminated":
		turn := objectValue(payload["turn"])
		id := stringValue(turn["id"])
		if p.unstartedTurnID != nil && id == *p.unstartedTurnID {
			p.unstartedTurnID = nil
		} else if kind == "turn_started" {
			p.dropUnstartedTurn()
		}
		view := p.withStart(kind, turn, previous)
		if kind == "turn_terminated" {
			// The Turn ended at this frame: the transport relays its event under this id. A repeated
			// termination keeps the first id.
			end := p.turns[id].TerminatedEventID
			if end == nil {
				encoded := EncodeEventID(p.sessionID(), sequence, -1)
				end = &encoded
			}
			view.TerminatedEventID = end
		}
		p.setTurn(view)
		return []relayed{{Raw: withTurn(payload, view), TurnID: id}}
	}
	return []relayed{{Raw: payload}}
}

// withStart is the Turn with its start position: the frame before its start, kept by its updates.
func (p *projection) withStart(kind string, turn map[string]any, previous *string) turnView {
	view := turnViewOf(turn)
	if view.StartedAfterEventID != nil {
		return view
	}
	if kind == "turn_started" {
		start := EmptyCursorOf(p.sessionID())
		if previous != nil {
			start = EncodeEventID(p.sessionID(), *previous, -1)
		}
		view.StartedAfterEventID = &start
		return view
	}
	if known, ok := p.turns[view.ID]; ok {
		view.StartedAfterEventID = known.StartedAfterEventID
	}
	return view
}

// setTurn adds or replaces a Turn, keeping the order it first arrived in.
func (p *projection) setTurn(view turnView) {
	if _, ok := p.turns[view.ID]; !ok {
		p.turnOrder = append(p.turnOrder, view.ID)
	}
	p.turns[view.ID] = view
}

// listTurnOfUserMessage lists the Turn a user message started as running until the stream starts it.
func (p *projection) listTurnOfUserMessage(entry map[string]any) {
	if stringValue(entry["type"]) != "message" || stringValue(entry["role"]) != "user" {
		return
	}
	turnID := stringValue(entry["turn_id"])
	if turnID == "" {
		return
	}
	if _, listed := p.turns[turnID]; listed || p.refusedTurnIDs[turnID] {
		// A message that joins a Turn the stream already reported changes nothing.
		return
	}
	p.dropUnstartedTurn()
	p.setTurn(turnView{ID: turnID, Status: "running"})
	p.unstartedTurnID = &turnID
}

// dropRefusedTurn stops listing the unstarted Turn if the transport has since learned its message was refused.
func (p *projection) dropRefusedTurn() {
	if p.unstartedTurnID != nil && p.refusedTurnIDs[*p.unstartedTurnID] {
		p.dropUnstartedTurn()
	}
}

// dropUnstartedTurn stops listing the unstarted Turn: it will never start.
func (p *projection) dropUnstartedTurn() {
	if p.unstartedTurnID == nil {
		return
	}
	delete(p.turns, *p.unstartedTurnID)
	for i, id := range p.turnOrder {
		if id == *p.unstartedTurnID {
			p.turnOrder = append(p.turnOrder[:i], p.turnOrder[i+1:]...)
			break
		}
	}
	p.unstartedTurnID = nil
}

// takePending is what the last frame yielded beyond what apply returned.
func (p *projection) takePending() []relayed {
	pending := p.pending
	p.pending = nil
	return pending
}

// terminateLiveTurns ends every live Turn, started or not, with the termination of the ended session.
func (p *projection) terminateLiveTurns(session sessionView, eventID func(int) string) []relayed {
	p.dropRefusedTurn()
	var out []relayed
	for _, id := range p.turnOrder {
		turn := p.turns[id]
		if turn.Status == "terminated" {
			continue
		}
		turn.Status = "terminated"
		turn.CompletedAt = session.UpdatedAt
		turn.Termination = terminationObject(session.Termination)
		encoded := eventID(len(out))
		turn.TerminatedEventID = &encoded
		p.turns[id] = turn
		out = append(out, relayed{Raw: map[string]any{"type": "turn_terminated", "turn": turnObject(turn)},
			TurnID: id})
	}
	p.unstartedTurnID = nil
	return out
}

// adoptTerminalProduct terminates the session from a freshly read product row.
func (p *projection) adoptTerminalProduct(product *sessionsclient.AgentSessionResponse) []relayed {
	p.snapshot = buildSessionFromProduct(product)
	return p.reconcileProductSnapshot()
}

// reconcileProductSnapshot adopts a terminal product row the stream never reported.
func (p *projection) reconcileProductSnapshot() []relayed {
	if !p.closedBy(p.snapshot) {
		return nil
	}
	p.rendered.Session = sessionObject(p.snapshot)
	return p.terminateLiveTurns(p.snapshot, p.reconciledEventID)
}

// stateWithProduct is the read state, closed by a terminal product row the stream has not reported. It leaves
// the projection as the stream built it.
func (p *projection) stateWithProduct(product *sessionsclient.AgentSessionResponse) (sessionView, []relayed) {
	snapshot := buildSessionFromProduct(product)
	if !p.closedBy(snapshot) {
		return p.state(), nil
	}
	closed := p.clone()
	terminated := closed.terminateLiveTurns(snapshot, closed.reconciledEventID)
	return closed.state(), terminated
}

// state is the session as a read reports it: running while an unstarted Turn is listed.
func (p *projection) state() sessionView {
	view := p.session()
	if p.unstartedTurnID != nil && view.Status == agents.SessionWaiting {
		// The stream reports the Session running once the Turn starts; the read lists it now.
		view.Status = agents.SessionRunning
	}
	return view
}

// ActiveTurnID is the live Turn, or "".
func (p *projection) ActiveTurnID() string {
	if id := p.activeTurnID(); id != nil {
		return *id
	}
	return ""
}

// InvalidFrameCount is how many frames the SDK could not read.
func (p *projection) InvalidFrameCount() int { return p.rendered.InvalidFrameCount }

// Status is the session's status as a read reports it.
func (p *projection) Status() agents.SessionStatus { return p.state().Status }

// closedBy reports whether a terminal snapshot closes a session the stream has not reported terminated.
func (p *projection) closedBy(snapshot sessionView) bool {
	if snapshot.Status != agents.SessionTerminated {
		return false
	}
	return p.rendered.Session == nil || stringValue(p.rendered.Session["status"]) != "terminated"
}

// reconciledEventID is the id the transport relays the index-th Turn termination of a terminal product row under.
func (p *projection) reconciledEventID(index int) string {
	if p.productCursor == nil {
		return ""
	}
	return EncodeReconciledEventID(p.sessionID(), *p.productCursor, index)
}

// clone copies the projection's Turn table, so a read does not change what the stream builds.
func (p *projection) clone() *projection {
	copied := *p
	copied.turns = make(map[string]turnView, len(p.turns))
	for id, turn := range p.turns {
		copied.turns[id] = turn
	}
	copied.turnOrder = append([]string(nil), p.turnOrder...)
	return &copied
}

// turnViewOf reads a Turn of a turn_* event.
func turnViewOf(turn map[string]any) turnView {
	view := turnView{ID: stringValue(turn["id"]), Status: stringValue(turn["status"]),
		Termination: objectValue(turn["termination"]), CompletedAt: turn["completedAt"]}
	if start, ok := turn["startedAfterEventId"].(string); ok {
		view.StartedAfterEventID = &start
	}
	if end, ok := turn["terminatedEventId"].(string); ok {
		view.TerminatedEventID = &end
	}
	return view
}

// turnObject is a Turn as the wire carries it.
func turnObject(view turnView) map[string]any {
	object := map[string]any{"id": view.ID, "status": view.Status}
	if view.StartedAfterEventID != nil {
		object["startedAfterEventId"] = *view.StartedAfterEventID
	}
	if view.TerminatedEventID != nil {
		object["terminatedEventId"] = *view.TerminatedEventID
	}
	if view.Termination != nil {
		object["termination"] = view.Termination
	}
	if view.CompletedAt != nil {
		object["completedAt"] = view.CompletedAt
	}
	return object
}

// withTurn is a turn_* payload carrying view.
func withTurn(payload map[string]any, view turnView) map[string]any {
	out := make(map[string]any, len(payload))
	for key, value := range payload {
		out[key] = value
	}
	out["turn"] = turnObject(view)
	return out
}

// terminationObject is a termination as the wire carries it.
func terminationObject(termination agents.Termination) map[string]any {
	if termination == nil {
		return map[string]any{"outcome": "cancelled", "reason": "Remote Session terminated without reporting the Turn"}
	}
	encoded, _ := json.Marshal(termination)
	var object map[string]any
	_ = json.Unmarshal(encoded, &object)
	return object
}

// sessionObject is a session view as the wire carries it.
func sessionObject(view sessionView) map[string]any {
	object := map[string]any{"id": view.ID, "rootId": view.RootID, "status": string(view.Status),
		"createdAt": view.CreatedAt.UnixMilli(), "updatedAt": view.UpdatedAt.UnixMilli()}
	if view.ParentID != nil {
		object["parentId"] = *view.ParentID
	}
	if view.Title != nil {
		object["title"] = *view.Title
	}
	if view.Termination != nil {
		object["termination"] = terminationObject(view.Termination)
	}
	return object
}

func stringValue(value any) string {
	text, _ := value.(string)
	return text
}

func objectValue(value any) map[string]any {
	object, _ := value.(map[string]any)
	return object
}

func stringValueOf(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
