package sessionsclient

import "encoding/json"

// The bodies of the Session protocol routes, POST /sessions/{id}/<procedure> (Python api_models_v1): the Harness
// params without session_id, which the path carries.

// ProcedureRoute is a Session protocol route.
type ProcedureRoute string

// The Session protocol routes.
const (
	RouteMessageSend        ProcedureRoute = "message/send"
	RouteInstructionsUpsert ProcedureRoute = "instructions/upsert"
	RouteInstructionsDelete ProcedureRoute = "instructions/delete"
	RouteTurnStart          ProcedureRoute = "turn/start"
	RouteTurnSteer          ProcedureRoute = "turn/steer"
	RouteTurnInterrupt      ProcedureRoute = "turn/interrupt"
	RouteCancel             ProcedureRoute = "cancel"
	RouteCallbackResult     ProcedureRoute = "callback/result"
)

// MessageSendRequest is the body of message/send: it starts a Turn or steers the running one.
type MessageSendRequest struct {
	IDempotencyKey  string            `json:"idempotency_key"`
	Message         json.RawMessage   `json:"message"`
	ContextMessages []json.RawMessage `json:"context_messages,omitempty"`
	MessageEntryID  *string           `json:"message_entry_id,omitempty"`
	Source          string            `json:"source"`
	OutputType      json.RawMessage   `json:"output_type,omitempty"`
}

// TurnStartRequest is the body of turn/start.
type TurnStartRequest struct {
	IDempotencyKey  string            `json:"idempotency_key"`
	Message         json.RawMessage   `json:"message"`
	ContextMessages []json.RawMessage `json:"context_messages,omitempty"`
	MessageEntryID  *string           `json:"message_entry_id,omitempty"`
	Source          string            `json:"source"`
	OutputType      json.RawMessage   `json:"output_type,omitempty"`
}

// TurnSteerRequest is the body of turn/steer.
type TurnSteerRequest struct {
	IDempotencyKey  string            `json:"idempotency_key"`
	Message         json.RawMessage   `json:"message,omitempty"`
	ContextMessages []json.RawMessage `json:"context_messages,omitempty"`
	ExpectedTurnID  string            `json:"expected_turn_id"`
	Source          string            `json:"source"`
}

// TurnInterruptRequest is the body of turn/interrupt.
type TurnInterruptRequest struct {
	ExpectedTurnID string `json:"expected_turn_id"`
	Reason         string `json:"reason"`
	Source         string `json:"source"`
}

// SessionCancelRequest is the body of cancel.
type SessionCancelRequest struct {
	IDempotencyKey string `json:"idempotency_key"`
	Reason         string `json:"reason"`
	Source         string `json:"source"`
}

// InstructionsUpsertRequest is the body of instructions/upsert.
type InstructionsUpsertRequest struct {
	IDempotencyKey string          `json:"idempotency_key"`
	Key            string          `json:"key"`
	Content        json.RawMessage `json:"content"`
	Source         string          `json:"source"`
}

// InstructionsDeleteRequest is the body of instructions/delete.
type InstructionsDeleteRequest struct {
	IDempotencyKey string `json:"idempotency_key"`
	Key            string `json:"key"`
	Source         string `json:"source"`
}

// CallbackResultRequest is the body of callback/result.
type CallbackResultRequest struct {
	Result json.RawMessage `json:"result"`
}

// TreeCallback is one callback of a callbacks tree: the callback, and the session of the tree it belongs to.
type TreeCallback struct {
	SessionID string          `json:"session_id"`
	Callback  json.RawMessage `json:"callback"`
}

// SessionCallbacksResponse is the body of GET /sessions/{id}/callbacks and of each /callbacks/stream frame.
type SessionCallbacksResponse struct {
	Callbacks []TreeCallback `json:"callbacks"`
}

// UnmarshalJSON leaves out each callback this SDK cannot read, so that it does not fail the others.
func (r *SessionCallbacksResponse) UnmarshalJSON(data []byte) error {
	var decoded struct {
		Callbacks []json.RawMessage `json:"callbacks"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	r.Callbacks = nil
	for _, raw := range decoded.Callbacks {
		var item TreeCallback
		if json.Unmarshal(raw, &item) == nil && item.Callback != nil {
			r.Callbacks = append(r.Callbacks, item)
		}
	}
	return nil
}
