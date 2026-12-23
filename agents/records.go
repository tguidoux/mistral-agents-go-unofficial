package agents

import (
	"encoding/json"
	"fmt"
	"time"
)

// Records mirror vibe_agents.sdk.client.records: what a turn, a callback answer or a session read returns. They are
// values, never errors. On the wire a TurnState carries its "type", an OpenCallback its "kind" and a Termination
// its "outcome"; a value this SDK version does not know decodes into the union's Unknown* type.

// ToolCall is one tool call the model made during a turn. Name is the tool's full ID, such as
// "client.get_weather".
type ToolCall struct {
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// TurnRecord holds the fields every TurnState has.
type TurnRecord struct {
	SessionID string `json:"session_id"`
	TurnID    string `json:"turn_id"`
	// Cursor is the position in the session's events up to which the record reads, to wait after it.
	Cursor string `json:"cursor"`
	// Text is the turn's last assistant text so far, or nil.
	Text *string `json:"text"`
}

// TurnState is the state of a turn: Running, Blocked, Completed, Interrupted, Failed, or UnknownOutcome for an
// outcome added after this SDK version.
type TurnState interface {
	// Record returns the fields every state has.
	Record() TurnRecord
	turnState()
}

// Running is a turn that is still running.
type Running struct{ TurnRecord }

// Blocked is a turn that waits on callbacks: approvals, sign-ins or client tool calls.
type Blocked struct {
	TurnRecord
	Callbacks []OpenCallback `json:"callbacks"`
}

// InvalidOutput is a final answer that does not validate against the turn's output type. Raw is the answer's text
// as a JSON string, as Python's raw is the text.
type InvalidOutput struct {
	Raw   json.RawMessage `json:"raw"`
	Error string          `json:"error"`
}

// StopReason is why a completed turn stopped early: "iteration_limit", "skipped", "rejected", "output_limit" or
// "repeated_tool_failure". Another value is one this SDK version does not know.
type StopReason string

// The stop reasons.
const (
	StopIterationLimit      StopReason = "iteration_limit"
	StopSkipped             StopReason = "skipped"
	StopRejected            StopReason = "rejected"
	StopOutputLimit         StopReason = "output_limit"
	StopRepeatedToolFailure StopReason = "repeated_tool_failure"
)

// Completed is a turn that ended with an answer. Python's Completed[T] holds a typed output; Go keeps the JSON
// output and decodes it with CompletedOutput.
type Completed struct {
	TurnRecord
	// Output is the final answer as JSON, or nil when the turn ended early or the answer did not validate.
	Output json.RawMessage `json:"output,omitempty"`
	// InvalidOutput is set when the answer does not validate against the output type.
	InvalidOutput *InvalidOutput `json:"invalid_output,omitempty"`
	// StopReason is nil when the turn answered normally.
	StopReason *StopReason `json:"stop_reason,omitempty"`
	ToolCalls  []ToolCall  `json:"tool_calls,omitempty"`
}

// CompletedOutput decodes the turn's output as T. It returns an error when the output is invalid or missing.
func CompletedOutput[T any](c Completed) (T, error) {
	var value T
	if c.InvalidOutput != nil {
		return value, sdkErrorf("the output of turn %s is not valid: %s", c.TurnID, c.InvalidOutput.Error)
	}
	if len(c.Output) == 0 || string(c.Output) == "null" {
		return value, sdkErrorf("turn %s has no output", c.TurnID)
	}
	if err := json.Unmarshal(c.Output, &value); err != nil {
		return value, sdkErrorf("the output of turn %s does not decode as %T: %v", c.TurnID, value, err)
	}
	return value, nil
}

// Interrupted is a turn that was interrupted, with why.
type Interrupted struct {
	TurnRecord
	Cause string `json:"cause"`
}

// Failed is a turn that failed.
type Failed struct {
	TurnRecord
	Error ProtocolError `json:"error"`
}

// UnknownOutcome is a turn whose outcome this SDK version does not know.
type UnknownOutcome struct {
	TurnRecord
	Outcome string                     `json:"-"`
	Raw     map[string]json.RawMessage `json:"-"`
}

func (r TurnRecord) Record() TurnRecord { return r }

func (Running) turnState()        {}
func (Blocked) turnState()        {}
func (Completed) turnState()      {}
func (Interrupted) turnState()    {}
func (Failed) turnState()         {}
func (UnknownOutcome) turnState() {}

// MarshalJSON writes the state with its "type".
func (s Running) MarshalJSON() ([]byte, error) { return marshalTagged("type", "running", s.TurnRecord) }

// MarshalJSON writes the state with its "type".
func (s Blocked) MarshalJSON() ([]byte, error) {
	type plain Blocked
	if s.Callbacks == nil {
		s.Callbacks = []OpenCallback{}
	}
	return marshalTagged("type", "blocked", plain(s))
}

// MarshalJSON writes the state with its "type".
func (s Completed) MarshalJSON() ([]byte, error) {
	type plain Completed
	return marshalTagged("type", "completed", plain(s))
}

// MarshalJSON writes the state with its "type".
func (s Interrupted) MarshalJSON() ([]byte, error) {
	type plain Interrupted
	return marshalTagged("type", "interrupted", plain(s))
}

// MarshalJSON writes the state with its "type".
func (s Failed) MarshalJSON() ([]byte, error) {
	type plain Failed
	return marshalTagged("type", "failed", plain(s))
}

// MarshalJSON writes back the object the state was read from.
func (s UnknownOutcome) MarshalJSON() ([]byte, error) {
	return marshalUnknown("type", s.Outcome, s.Raw)
}

// UnmarshalJSON reads the callbacks by their kind.
func (s *Blocked) UnmarshalJSON(data []byte) error {
	type plain struct {
		TurnRecord
		Callbacks json.RawMessage `json:"callbacks"`
	}
	var decoded plain
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	callbacks, err := decodeList(decoded.Callbacks, DecodeOpenCallback)
	if err != nil {
		return err
	}
	*s = Blocked{TurnRecord: decoded.TurnRecord, Callbacks: callbacks}
	return nil
}

// DecodeTurnState reads a turn state by its "type".
func DecodeTurnState(data []byte) (TurnState, error) {
	tag, _, err := readTag(data, "type")
	if err != nil {
		return nil, err
	}
	switch tag {
	case "running":
		state, err := decodeAs[Running](data)
		return deref(state, err)
	case "blocked":
		state, err := decodeAs[Blocked](data)
		return deref(state, err)
	case "completed":
		state, err := decodeAs[Completed](data)
		return deref(state, err)
	case "interrupted":
		state, err := decodeAs[Interrupted](data)
		return deref(state, err)
	case "failed":
		state, err := decodeAs[Failed](data)
		return deref(state, err)
	}
	record, err := decodeAs[TurnRecord](data)
	if err != nil {
		return nil, err
	}
	raw, err := rawObject(data)
	if err != nil {
		return nil, err
	}
	delete(raw, "type")
	return UnknownOutcome{TurnRecord: *record, Outcome: tag, Raw: raw}, nil
}

func deref[T TurnState](value *T, err error) (TurnState, error) {
	if err != nil {
		return nil, err
	}
	return *value, nil
}

// CallbackHeader holds the fields every OpenCallback has.
type CallbackHeader struct {
	ID        string  `json:"id"`
	SessionID string  `json:"session_id"`
	TurnID    string  `json:"turn_id"`
	Kind      string  `json:"kind"`
	Title     *string `json:"title"`
}

// OpenCallback is a callback that waits for an answer: OpenApproval, OpenSignIn, OpenClientToolCall, or
// UnknownOpenCallback for a kind this SDK version does not know.
type OpenCallback interface {
	// Header returns the fields every callback has.
	Header() CallbackHeader
	openCallback()
}

// The callback kinds.
const (
	CallbackKindApproval   = "approval"
	CallbackKindSignIn     = "sign_in"
	CallbackKindClientTool = "client_tool"
)

// OpenApproval is an approval that waits for AllowApproval or DenyApproval.
type OpenApproval struct {
	CallbackHeader
	Request ApprovalRequest `json:"request"`
}

// OpenSignIn is a sign-in that waits for a SignInAnswer.
type OpenSignIn struct {
	CallbackHeader
	Requests []SignInRequest `json:"requests"`
}

// OpenClientToolCall is a client tool call that waits for the tool's result.
type OpenClientToolCall struct {
	CallbackHeader
	Call ClientToolCall `json:"call"`
}

// UnknownOpenCallback is a callback whose kind this SDK version does not know.
type UnknownOpenCallback struct {
	CallbackHeader
	Raw map[string]json.RawMessage `json:"-"`
}

func (h CallbackHeader) Header() CallbackHeader { return h }

func (OpenApproval) openCallback()        {}
func (OpenSignIn) openCallback()          {}
func (OpenClientToolCall) openCallback()  {}
func (UnknownOpenCallback) openCallback() {}

// MarshalJSON writes back the object the callback was read from, with its header.
func (c UnknownOpenCallback) MarshalJSON() ([]byte, error) {
	fields := unknownObject(c.Raw).clone()
	header, err := json.Marshal(c.CallbackHeader)
	if err != nil {
		return nil, err
	}
	headerFields, err := rawObject(header)
	if err != nil {
		return nil, err
	}
	for key, value := range headerFields {
		fields[key] = value
	}
	return json.Marshal(fields)
}

// DecodeOpenCallback reads a callback by its "kind".
func DecodeOpenCallback(data []byte) (OpenCallback, error) {
	tag, _, err := readTag(data, "kind")
	if err != nil {
		return nil, err
	}
	switch tag {
	case CallbackKindApproval:
		callback, err := decodeAs[OpenApproval](data)
		if err != nil {
			return nil, err
		}
		return *callback, nil
	case CallbackKindSignIn:
		callback, err := decodeAs[OpenSignIn](data)
		if err != nil {
			return nil, err
		}
		return *callback, nil
	case CallbackKindClientTool:
		callback, err := decodeAs[OpenClientToolCall](data)
		if err != nil {
			return nil, err
		}
		return *callback, nil
	}
	header, err := decodeAs[CallbackHeader](data)
	if err != nil {
		return nil, err
	}
	raw, err := rawObject(data)
	if err != nil {
		return nil, err
	}
	return UnknownOpenCallback{CallbackHeader: *header, Raw: raw}, nil
}

// Busy is a session that runs another turn, so the request with an idempotency key did not start one.
type Busy struct {
	SessionID    string `json:"session_id"`
	ActiveTurnID string `json:"active_turn_id"`
}

// TurnConflict is a request for a turn that is not the session's active turn.
type TurnConflict struct {
	SessionID      string  `json:"session_id"`
	ExpectedTurnID string  `json:"expected_turn_id"`
	ActiveTurnID   *string `json:"active_turn_id"`
}

// AnswerOutcome is what answering a callback returns: Answered, AlreadySettled or NotFound.
type AnswerOutcome interface{ answerOutcome() }

// Answered is a callback the answer settled.
type Answered struct {
	SessionID  string `json:"session_id"`
	CallbackID string `json:"callback_id"`
	// Answer is the approval answer that applied, or nil for another callback.
	Answer ApprovalAnswer `json:"-"`
}

// AlreadySettled is a callback another answer, or its timeout, settled first.
type AlreadySettled struct {
	SessionID  string `json:"session_id"`
	CallbackID string `json:"callback_id"`
}

// NotFound is a callback ID that names no callback of the session.
type NotFound struct {
	SessionID  string `json:"session_id"`
	CallbackID string `json:"callback_id"`
}

func (Answered) answerOutcome()       {}
func (AlreadySettled) answerOutcome() {}
func (NotFound) answerOutcome()       {}

// Termination is how a session ended: CompletedTermination, CancelledTermination, FailedTermination, or
// UnknownTermination for an outcome this SDK version does not know.
type Termination interface{ termination() }

// CompletedTermination is a session that completed.
type CompletedTermination struct {
	StopReason *StopReason `json:"stop_reason,omitempty"`
}

// CancelledTermination is a session that was cancelled.
type CancelledTermination struct {
	Cause *string `json:"cause,omitempty"`
}

// FailedTermination is a session that failed.
type FailedTermination struct {
	Error ProtocolError `json:"error"`
}

// UnknownTermination is a session ended in a way this SDK version does not know.
type UnknownTermination struct {
	Outcome string
	Raw     map[string]json.RawMessage
}

func (CompletedTermination) termination() {}
func (CancelledTermination) termination() {}
func (FailedTermination) termination()    {}
func (UnknownTermination) termination()   {}

// MarshalJSON writes the termination with its "outcome".
func (t CompletedTermination) MarshalJSON() ([]byte, error) {
	type plain CompletedTermination
	return marshalTagged("outcome", "completed", plain(t))
}

// MarshalJSON writes the termination with its "outcome".
func (t CancelledTermination) MarshalJSON() ([]byte, error) {
	type plain CancelledTermination
	return marshalTagged("outcome", "cancelled", plain(t))
}

// MarshalJSON writes the termination with its "outcome".
func (t FailedTermination) MarshalJSON() ([]byte, error) {
	type plain FailedTermination
	return marshalTagged("outcome", "failed", plain(t))
}

// MarshalJSON writes back the object the termination was read from.
func (t UnknownTermination) MarshalJSON() ([]byte, error) {
	return marshalUnknown("outcome", t.Outcome, t.Raw)
}

// DecodeTermination reads a termination by its "outcome".
func DecodeTermination(data []byte) (Termination, error) {
	tag, _, err := readTag(data, "outcome")
	if err != nil {
		return nil, err
	}
	switch tag {
	case "completed":
		value, err := decodeAs[CompletedTermination](data)
		if err != nil {
			return nil, err
		}
		return *value, nil
	case "cancelled":
		value, err := decodeAs[CancelledTermination](data)
		if err != nil {
			return nil, err
		}
		return *value, nil
	case "failed":
		value, err := decodeAs[FailedTermination](data)
		if err != nil {
			return nil, err
		}
		return *value, nil
	}
	raw, err := rawObject(data)
	if err != nil {
		return nil, err
	}
	delete(raw, "outcome")
	return UnknownTermination{Outcome: tag, Raw: raw}, nil
}

// SessionStatus is "running", "waiting" or "terminated"; another value is one this SDK version does not know.
type SessionStatus string

// The session statuses.
const (
	SessionRunning    SessionStatus = "running"
	SessionWaiting    SessionStatus = "waiting"
	SessionTerminated SessionStatus = "terminated"
)

// SessionInfo describes a session, as a listing or a read gives it.
type SessionInfo struct {
	ID          string        `json:"id"`
	ParentID    *string       `json:"parent_id"`
	RootID      string        `json:"root_id"`
	Title       *string       `json:"title"`
	Status      SessionStatus `json:"status"`
	CreatedAt   time.Time     `json:"created_at"`
	UpdatedAt   time.Time     `json:"updated_at"`
	ArchivedAt  *time.Time    `json:"archived_at"`
	Termination Termination   `json:"termination"`
}

// UnmarshalJSON reads the termination by its outcome.
func (s *SessionInfo) UnmarshalJSON(data []byte) error {
	type plain SessionInfo
	var decoded struct {
		plain
		Termination json.RawMessage `json:"termination"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil {
		return err
	}
	*s = SessionInfo(decoded.plain)
	if len(decoded.Termination) > 0 && string(decoded.Termination) != "null" {
		termination, err := DecodeTermination(decoded.Termination)
		if err != nil {
			return fmt.Errorf("termination: %w", err)
		}
		s.Termination = termination
	}
	return nil
}
