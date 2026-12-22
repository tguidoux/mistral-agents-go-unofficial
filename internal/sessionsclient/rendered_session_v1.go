package sessionsclient

import (
	"encoding/json"
	"sort"
	"strings"
)

// The client-side reconstruction of a Session v1 session from its /events stream (Python rendered_session_v1).
// Session v1 delivers whole history entries: history_entry_added carries the entry, history_entry_completed its
// final form, and history_entry_patched refines one entry in place. Turn, session and callback lifecycle arrive
// as their own events. A frame that does not parse is skipped, so a server that emits new event types never
// breaks an older client.

// Callback is an open callback the client can answer, such as an approval or a question to the user.
type Callback struct {
	ID string
	// Name is the callback kind: "approval", "user_input", "client_tool", ...
	Name   string
	Prompt string
	Input  map[string]any
}

// BlockingCallbackKinds are the callback kinds whose open callback leaves the session waiting on a client answer.
var BlockingCallbackKinds = map[string]bool{"approval": true, "user_input": true, "client_tool": true, "auth": true}

// legacyFrameTypes are the frames of the legacy task protocol, which the stream of a v1 session still carries.
var legacyFrameTypes = map[string]bool{"history_update": true, "callback_call": true, "task_result": true}

// sidecarEntryTypes are the history entries the harness also emits outside a turn.
var sidecarEntryTypes = map[string]bool{"checkpoint": true, "notice": true}

func stringValue(value any) string {
	text, _ := value.(string)
	return text
}

func objectValue(value any) map[string]any {
	object, _ := value.(map[string]any)
	return object
}

// callbackPrompt is the text a callback shows the user.
func callbackPrompt(callback map[string]any) string {
	if callback["kind"] == "approval" {
		return stringValue(callback["title"])
	}
	blocks, _ := callback["message"].([]any)
	var text strings.Builder
	for _, block := range blocks {
		object := objectValue(block)
		if object["type"] == "text" {
			text.WriteString(stringValue(object["text"]))
		}
	}
	return text.String()
}

// CallbackFromV1 adapts a canonical session callback to the client-facing Callback. It returns nil when the ID
// is not a UUID: the callback-result route only accepts UUIDs, so another ID is not answerable by this client.
func CallbackFromV1(callback map[string]any) *Callback {
	id := stringValue(callback["id"])
	if !isUUID(id) {
		return nil
	}
	return &Callback{ID: id, Name: stringValue(callback["kind"]), Prompt: callbackPrompt(callback), Input: callback}
}

// isUUID reports whether s reads as a UUID.
func isUUID(s string) bool {
	if len(s) != 36 || s[8] != '-' || s[13] != '-' || s[18] != '-' || s[23] != '-' {
		return false
	}
	for i, r := range s {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			continue
		}
		if !(r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
			return false
		}
	}
	return true
}

// ParseSessionV1Event parses one /events frame payload; it returns nil when the frame is not a valid v1 event,
// and legacy true when the frame is one of the legacy task protocol, which is skipped quietly and does not
// count as invalid.
func ParseSessionV1Event(event map[string]any) (parsed map[string]any, legacy bool) {
	frameType, _ := event["type"].(string)
	if legacyFrameTypes[frameType] {
		return nil, true
	}
	if event["type"] == nil {
		return nil, false
	}
	if payload := objectValue(event["payload"]); payload != nil {
		if payload["type"] == nil || !validPayload(payload) {
			return nil, false
		}
	}
	return event, false
}

// validPayload reports whether a payload carries the fields its type needs, so a malformed frame is skipped.
func validPayload(payload map[string]any) bool {
	switch stringValue(payload["type"]) {
	case "history_entry_added", "history_entry_completed":
		return payload["entry"] != nil
	case "history_entry_patched":
		return payload["entry_id"] != nil
	case "turn_started", "turn_updated", "turn_terminated":
		return payload["turn"] != nil
	case "session_updated", "session_terminated":
		return payload["session"] != nil
	case "callback_opened":
		return payload["callback"] != nil
	case "callback_resolved":
		return payload["callback_id"] != nil
	}
	return true
}

// RenderedSessionV1 accumulates canonical Session v1 events into a readable session view.
type RenderedSessionV1 struct {
	Entries             []map[string]any
	Session             map[string]any
	LatestTurn          map[string]any
	ActiveCallbacks     map[string]map[string]any
	ResolvedCallbackIDs map[string]bool
	Notices             []string
	Errors              []map[string]any
	UnknownEventCount   int
	InvalidFrameCount   int
	// lastFrame is the frame Apply last folded, and what it parsed to.
	lastFrame  map[string]any
	lastParsed map[string]any
	handedBack bool
}

// NewRenderedSessionV1 returns an empty rendered session.
func NewRenderedSessionV1() *RenderedSessionV1 {
	return &RenderedSessionV1{ActiveCallbacks: map[string]map[string]any{}, ResolvedCallbackIDs: map[string]bool{}}
}

// IsTerminated reports whether the stream reported the session terminated.
func (r *RenderedSessionV1) IsTerminated() bool {
	return r.Session != nil && stringValue(r.Session["status"]) == "terminated"
}

// IsBlockedOnCallback reports whether an open callback blocks the session, answerable by this client or not.
func (r *RenderedSessionV1) IsBlockedOnCallback() bool {
	for _, callback := range r.ActiveCallbacks {
		if BlockingCallbackKinds[stringValue(callback["kind"])] {
			return true
		}
	}
	return false
}

// BlockingCallback is the first open callback this client can both see and answer, if any.
func (r *RenderedSessionV1) BlockingCallback() *Callback {
	ids := make([]string, 0, len(r.ActiveCallbacks))
	for id := range r.ActiveCallbacks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		callback := r.ActiveCallbacks[id]
		if !BlockingCallbackKinds[stringValue(callback["kind"])] {
			continue
		}
		if answerable := CallbackFromV1(callback); answerable != nil {
			return answerable
		}
	}
	return nil
}

// WaitingForInput reports whether the agent has handed control back and is waiting on the user.
func (r *RenderedSessionV1) WaitingForInput() bool {
	if r.IsTerminated() {
		return false
	}
	if r.IsBlockedOnCallback() {
		return true
	}
	return r.handedBack
}

// ResolveCallback forgets a callback the client has answered.
func (r *RenderedSessionV1) ResolveCallback(callbackID string) {
	delete(r.ActiveCallbacks, callbackID)
}

// HoldsEntry reports whether the stream delivered this history entry, so a patch to it can apply.
func (r *RenderedSessionV1) HoldsEntry(entryID string) bool {
	for _, entry := range r.Entries {
		if stringValue(entry["id"]) == entryID {
			return true
		}
	}
	return false
}

// CallbackFromEvent returns the actionable callback a callback_opened event carries, if any.
func (r *RenderedSessionV1) CallbackFromEvent(event map[string]any) *Callback {
	parsed := r.lastParsed
	if r.lastFrame == nil || !sameFrame(r.lastFrame, event) {
		parsed, _ = ParseSessionV1Event(event)
	}
	if parsed == nil {
		return nil
	}
	payload := objectValue(parsed["payload"])
	if stringValue(payload["type"]) != "callback_opened" {
		return nil
	}
	return CallbackFromV1(objectValue(payload["callback"]))
}

// Apply folds one public session event (the inner event of an /events frame).
func (r *RenderedSessionV1) Apply(event map[string]any) {
	parsed, legacy := ParseSessionV1Event(event)
	r.lastFrame, r.lastParsed = event, parsed
	if parsed == nil {
		if !legacy {
			r.InvalidFrameCount++
		}
		return
	}
	r.ApplyParsed(parsed)
}

// ApplyParsed folds an already-parsed frame.
func (r *RenderedSessionV1) ApplyParsed(parsed map[string]any) {
	payload := objectValue(parsed["payload"])
	kind := stringValue(payload["type"])
	switch kind {
	case "history_entry_added":
		// The first frame of a new turn, ahead of turn_started. Checkpoints and notices are excluded: the
		// harness emits them between turns too, so they would clear the latch on a session still waiting.
		entry := objectValue(payload["entry"])
		if !sidecarEntryTypes[stringValue(entry["type"])] {
			r.handedBack = false
		}
		r.upsertEntry(entry)
	case "history_entry_completed":
		r.upsertEntry(objectValue(payload["entry"]))
	case "history_entry_patched":
		if !r.patchEntry(stringValue(payload["entry_id"]), payload["patches"]) {
			r.InvalidFrameCount++
		}
	case "turn_started":
		r.LatestTurn = objectValue(payload["turn"])
		r.handedBack = false
	case "turn_updated":
		r.LatestTurn = objectValue(payload["turn"])
	case "turn_terminated":
		r.LatestTurn = objectValue(payload["turn"])
		r.handedBack = true
	case "session_updated":
		r.Session = objectValue(payload["session"])
		r.handedBack = stringValue(objectValue(payload["session"])["status"]) == "waiting"
	case "session_terminated":
		r.Session = objectValue(payload["session"])
	case "callback_opened":
		callback := objectValue(payload["callback"])
		r.ActiveCallbacks[stringValue(callback["id"])] = callback
	case "callback_resolved":
		id := stringValue(payload["callback_id"])
		delete(r.ActiveCallbacks, id)
		r.ResolvedCallbackIDs[id] = true
	case "notice":
		r.Notices = append(r.Notices, stringValue(payload["message"]))
	case "error":
		r.Errors = append(r.Errors, objectValue(payload["error"]))
	default:
		r.UnknownEventCount++
	}
}

// upsertEntry adds or replaces an entry, keeping the list ordered by the projector's dense index.
func (r *RenderedSessionV1) upsertEntry(entry map[string]any) {
	if entry == nil {
		return
	}
	id := stringValue(entry["id"])
	for position, existing := range r.Entries {
		if stringValue(existing["id"]) == id {
			r.Entries[position] = entry
			return
		}
	}
	index, _ := entry["index"].(float64)
	position := sort.Search(len(r.Entries), func(i int) bool {
		other, _ := r.Entries[i]["index"].(float64)
		return other > index
	})
	r.Entries = append(r.Entries, nil)
	copy(r.Entries[position+1:], r.Entries[position:])
	r.Entries[position] = entry
}

// patchEntry applies patches to the entry entryID in place.
func (r *RenderedSessionV1) patchEntry(entryID string, patches any) bool {
	list, _ := patches.([]any)
	for position, existing := range r.Entries {
		if stringValue(existing["id"]) != entryID {
			continue
		}
		document, _ := json.Marshal(existing)
		var decoded map[string]any
		if json.Unmarshal(document, &decoded) != nil {
			return false
		}
		for _, patch := range list {
			if !ApplyPatch(decoded, objectValue(patch)) {
				return false
			}
		}
		r.Entries[position] = decoded
		return true
	}
	return false
}

// sameFrame reports whether two frames are the same object, as Python's `is` does: the fold keeps the frame it
// last took, so the driver asking about that same frame does not parse it twice.
func sameFrame(a, b map[string]any) bool {
	if len(a) != len(b) {
		return false
	}
	encodedA, _ := json.Marshal(a)
	encodedB, _ := json.Marshal(b)
	return string(encodedA) == string(encodedB)
}
