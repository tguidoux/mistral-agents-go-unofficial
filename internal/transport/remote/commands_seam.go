package remote

import (
	"context"
	cryptoRand "crypto/rand"
	"crypto/sha1"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionsclient"
)

// The Transport seam's commands (Python remote.py _send_message, _start_turn, _steer_turn, _interrupt_turn,
// _cancel_session and _write_instructions). Each is one Session protocol route, retried within the outcome
// budget while the control plane answers busy or an unknown outcome, with a fallback on /commands for a control
// plane that does not serve the route.

// sendMessageBusyWaitSeconds is how long a send keeps retrying a busy session (Python
// SEND_MESSAGE_BUSY_WAIT_SECONDS): an attempt after the pause would be cut short during the agent's busy wait.
const sendMessageBusyWaitSeconds = 10.0

// outcomeDeadline is the budget a command shares across its attempts.
func outcomeDeadline() time.Time {
	return time.Now().Add(time.Duration(OutcomeTimeoutSeconds * float64(time.Second)))
}

// messageReceipt is the answer of message/send: the Turn the message started or joined.
type messageReceipt struct {
	TurnID         *string `json:"turn_id"`
	Steered        *bool   `json:"steered"`
	MessageEntryID *string `json:"message_entry_id"`
}

// SendMessage lets the session start a Turn or steer the running one, and reports the Turn joined (Python
// _send_message). The control plane answers on the call, so there is nothing to poll. An older Agent or an
// older control plane cannot serve it, and there is no fallback: nothing on /commands starts or steers
// depending on the running Turn.
func (t *Transport) SendMessage(ctx context.Context, sessionID string, content agents.ContentBlocks,
	contextText *string, idempotencyKey string) (string, bool, error) {
	if err := t.requireBound(sessionID); err != nil {
		return "", false, err
	}
	// One key for every attempt, so the Session deduplicates the retries.
	if idempotencyKey == "" {
		idempotencyKey = newHexID()
	}
	message, err := t.sealedMessage(content)
	if err != nil {
		return "", false, err
	}
	var contexts []json.RawMessage
	if contextText != nil {
		encoded, _ := json.Marshal(map[string]any{"type": "message", "role": "context", "kind": "input",
			"content": []any{map[string]any{"type": "text", "text": *contextText}}})
		contexts = append(contexts, encoded)
	}
	body := sessionsclient.MessageSendRequest{IDempotencyKey: idempotencyKey, Message: message,
		ContextMessages: contexts, Source: sessionsclient.AgentsSDKCommandSource}
	if t.deployment.ContentKey != nil {
		for i, context := range contexts {
			sealed, err := sealContextBlocks(t.deployment.ContentKey, context)
			if err != nil {
				return "", false, err
			}
			contexts[i], _ = json.Marshal(map[string]any{"type": "message", "role": "context", "kind": "input",
				"content": sealed})
		}
		body.ContextMessages = contexts
	}
	var raw json.RawMessage
	err = retryWithinBudget(ctx, func(ctx context.Context) error {
		var err error
		raw, err = t.postProcedure(ctx, sessionID, sessionsclient.RouteMessageSend, body)
		return err
	}, refusing(withCommandRefusal(sessionsclient.RouteMessageSend, func(err error) error {
		refused := sendMessageRefusal(err, idempotencyKey)
		// A terminated session may have published the message, naming the Turn, before refusing it.
		var terminated *agents.SessionTerminatedError
		if errors.As(refused, &terminated) {
			t.mu.Lock()
			t.refusedTurnIDs[messageCommandID(sessionID, idempotencyKey)] = true
			t.mu.Unlock()
		}
		return refused
	})), func() error { return unconfirmed(fmt.Sprintf("message %s", idempotencyKey), idempotencyKey) },
		true, time.Duration(sendMessageBusyWaitSeconds*float64(time.Second)), outcomeDeadline())
	if err != nil {
		return "", false, t.commandError(ctx, err)
	}
	var receipt messageReceipt
	if err := json.Unmarshal(raw, &receipt); err != nil {
		return "", false, unreadableReceipt(fmt.Sprintf("message %s", idempotencyKey), idempotencyKey, err)
	}
	if receipt.TurnID == nil {
		return "", false, agents.NewOutcomeUnknownError(
			fmt.Sprintf("The Agents API did not name the Turn of message %s", idempotencyKey), idempotencyKey)
	}
	return *receipt.TurnID, receipt.Steered == nil || !*receipt.Steered, nil
}

// StartTurn starts a Turn on its own route, turn/start (Python _start_turn). It returns Busy, naming the
// running Turn, when the Session refused the start because a Turn runs. Every attempt sends the same command
// id, so a retry cannot start a second Turn.
func (t *Transport) StartTurn(ctx context.Context, sessionID string, content agents.ContentBlocks,
	idempotencyKey string, outputSchema json.RawMessage) (string, *agents.Busy, error) {
	if err := t.requireBound(sessionID); err != nil {
		return "", nil, err
	}
	anchor := idempotencyKey
	if anchor == "" {
		anchor = newHexID()
	}
	commandID := sdkCommandID("turn", anchor)
	message, err := t.sealedMessage(content)
	if err != nil {
		return "", nil, err
	}
	if t.deployment.ContentKey != nil && len(outputSchema) > 0 {
		if outputSchema, err = SealedOutputType(t.deployment.ContentKey, outputSchema); err != nil {
			return "", nil, err
		}
	}
	body := sessionsclient.TurnStartRequest{IDempotencyKey: anchor, Message: message,
		Source: sessionsclient.AgentsSDKCommandSource, OutputType: outputSchema}
	deadline := outcomeDeadline()
	var busy *agents.Busy
	var turnID string
	routed := false
	var raw json.RawMessage
	err = retryWithinBudget(ctx, func(ctx context.Context) error {
		var err error
		if raw, err = t.postProcedure(ctx, sessionID, sessionsclient.RouteTurnStart, body); err != nil {
			return err
		}
		routed = true
		return nil
	}, func(err error) (retryKind, error) {
		if isRetryableBusy(err) {
			return retryBusy, nil
		}
		typed := withCommandRefusal(sessionsclient.RouteTurnStart, func(err error) error {
			return turnStartRefusal(err, anchor)
		})(err)
		if active, ok := typed.(*turnActiveError); ok {
			busy = &agents.Busy{SessionID: sessionID, ActiveTurnID: active.activeTurnID}
			return retryStop, nil
		}
		if typed != nil {
			return retryNone, typed
		}
		if sendMessageOutcomeUnknown(err) {
			return retryUnknown, nil
		}
		return retryNone, nil
	}, func() error { return unconfirmed(fmt.Sprintf("the start of Turn %s", commandID), anchor) },
		true, 0, deadline)
	if err != nil {
		if routeMissing(err) || statusOf(err) == http.StatusNotImplemented {
			// The route is unserved: fall back to /commands.
			t.rememberUnserved(sessionID, sessionsclient.RouteTurnStart)
		} else {
			return "", nil, t.commandError(ctx, err)
		}
	}
	if busy != nil {
		return "", busy, nil
	}
	if routed {
		var receipt struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		}
		if err := json.Unmarshal(raw, &receipt); err != nil {
			return "", nil, unreadableReceipt(fmt.Sprintf("the start of Turn %s", commandID), anchor, err)
		}
		turnID = receipt.Turn.ID
	}
	if !routed {
		if err := t.requireSessionV1(ctx); err != nil {
			return "", nil, err
		}
		if err := t.submitTurnStart(ctx, sessionID, commandID, message, outputSchema, deadline); err != nil {
			return "", nil, err
		}
		turnID = commandID
	}
	if turnID == "" {
		return "", nil, unconfirmed(fmt.Sprintf("the start of Turn %s", commandID), anchor)
	}
	return turnID, nil, nil
}

// submitTurnStart sends a Turn start on /commands, the fallback of a control plane without turn/start.
func (t *Transport) submitTurnStart(ctx context.Context, sessionID, commandID string, message json.RawMessage,
	outputSchema json.RawMessage, deadline time.Time) error {
	request := sessionsclient.SubmitAgentMessageRequest{CommandID: commandID, Source: sessionsclient.AgentsSDKCommandSource,
		Message: message}
	if outputSchema != nil {
		var schema map[string]any
		_ = json.Unmarshal(outputSchema, &schema)
		request.OutputType = schema
	}
	return retryWithinBudget(ctx, func(ctx context.Context) error {
		_, err := t.sessions.SubmitMessage(ctx, sessionID, request)
		return err
	}, refusing(withCommandRefusal(sessionsclient.RouteTurnStart,
		func(err error) error { return turnStartRefusal(err, commandID) })),
		func() error { return unconfirmed(fmt.Sprintf("the start of Turn %s", commandID), commandID) },
		true, 0, deadline)
}

// Steer adds a message to turnID while it runs (Python _steer_turn). It returns TurnConflict when the Turn is
// no longer the active one.
func (t *Transport) Steer(ctx context.Context, sessionID, turnID string, content agents.ContentBlocks) (*agents.TurnConflict, error) {
	if err := t.requireBound(sessionID); err != nil {
		return nil, err
	}
	message, err := t.sealedMessage(content)
	if err != nil {
		return nil, err
	}
	anchor := newHexID()
	commandID := sdkCommandID("steer", anchor)
	body := sessionsclient.TurnSteerRequest{IDempotencyKey: anchor, Message: message, ExpectedTurnID: turnID,
		Source: sessionsclient.AgentsSDKCommandSource}
	deadline := outcomeDeadline()
	stale, routed, err := t.turnCommand(ctx, sessionID, sessionsclient.RouteTurnSteer, body,
		func(e error) error { return turnSteerRefusal(e, anchor) },
		func() error { return unconfirmed(fmt.Sprintf("steer %s", commandID), anchor) }, deadline)
	if err != nil {
		return nil, err
	}
	if !routed {
		if err := t.requireSessionV1(ctx); err != nil {
			return nil, err
		}
		err := retryBusyWithinBudget(ctx, func(ctx context.Context) error {
			_, err := t.sessions.SubmitMessage(ctx, sessionID, sessionsclient.SubmitAgentMessageRequest{
				CommandID: commandID, Source: sessionsclient.AgentsSDKCommandSource, Message: message,
				ExpectedTurnID: &turnID})
			return err
		}, commandID, deadline)
		if err != nil {
			if rejected := asCommandRejected(err); rejected != nil {
				return conflictRecord(sessionID, turnID, true), nil
			}
			return nil, err
		}
		return nil, nil
	}
	return conflictRecord(sessionID, turnID, stale), nil
}

// Interrupt stops turnID; the session stays open for new turns (Python _interrupt_turn).
func (t *Transport) Interrupt(ctx context.Context, sessionID, turnID string) (*agents.TurnConflict, error) {
	if err := t.requireBound(sessionID); err != nil {
		return nil, err
	}
	commandID := sdkCommandID("interrupt", turnID)
	body := sessionsclient.TurnInterruptRequest{ExpectedTurnID: turnID, Reason: "interrupt requested",
		Source: sessionsclient.AgentsSDKCommandSource}
	deadline := outcomeDeadline()
	stale, routed, err := t.turnCommand(ctx, sessionID, sessionsclient.RouteTurnInterrupt, body, turnConflict,
		func() error { return unconfirmed(fmt.Sprintf("interrupt %s", commandID), "") }, deadline)
	if err != nil {
		return nil, err
	}
	if !routed {
		if err := t.requireSessionV1(ctx); err != nil {
			return nil, err
		}
		err := retryBusyWithinBudget(ctx, func(ctx context.Context) error {
			_, err := t.sessions.InterruptSession(ctx, sessionID, sessionsclient.InterruptAgentSessionRequest{
				CommandID: commandID, Source: sessionsclient.AgentsSDKCommandSource, ExpectedTurnID: turnID,
				Reason: "interrupt requested"})
			return err
		}, commandID, deadline)
		if err != nil {
			if rejected := asCommandRejected(err); rejected != nil {
				return conflictRecord(sessionID, turnID, true), nil
			}
			return nil, err
		}
		return nil, nil
	}
	return conflictRecord(sessionID, turnID, stale), nil
}

// turnCommand sends a Turn-scoped command on its route and reports whether the Session refused it as stale, and
// whether the route served it (false when the caller must fall back).
func (t *Transport) turnCommand(ctx context.Context, sessionID string, route sessionsclient.ProcedureRoute, body any,
	refusal func(error) error, outcomeUnknown func() error, deadline time.Time) (stale bool, routed bool, err error) {
	if t.routeUnserved(sessionID, route) {
		return false, false, nil
	}
	err = retryWithinBudget(ctx, func(ctx context.Context) error {
		_, err := t.postProcedure(ctx, sessionID, route, body)
		return err
	}, func(err error) (retryKind, error) {
		if isRetryableBusy(err) {
			return retryBusy, nil
		}
		typed := withCommandRefusal(route, refusal)(err)
		if _, ok := typed.(*turnConflictError); ok {
			stale = true
			return retryStop, nil
		}
		if typed != nil {
			return retryNone, typed
		}
		if sendMessageOutcomeUnknown(err) {
			return retryUnknown, nil
		}
		return retryNone, nil
	}, outcomeUnknown, true, 0, deadline)
	if err != nil {
		if routeMissing(err) || statusOf(err) == http.StatusNotImplemented {
			t.rememberUnserved(sessionID, route)
			return false, false, nil
		}
		return false, true, t.commandError(ctx, err)
	}
	return stale, true, nil
}

// asCommandRejected types the /commands fallback's 409 of a stale Turn: the client's typed refusal, or the
// APIStatusError it became once the retries ended.
func asCommandRejected(err error) error {
	var rejected *sessionsclient.CommandRejectedError
	if errors.As(err, &rejected) {
		return rejected
	}
	if statusOf(err) == http.StatusConflict {
		return err
	}
	return nil
}

func conflictRecord(sessionID, turnID string, conflict bool) *agents.TurnConflict {
	if !conflict {
		return nil
	}
	return &agents.TurnConflict{SessionID: sessionID, ExpectedTurnID: turnID}
}

// Cancel ends the session and its subagents (Python _cancel_session). A session that already ended answers
// success, which is what a cancel ensures.
func (t *Transport) Cancel(ctx context.Context, sessionID string) error {
	if err := t.requireBound(sessionID); err != nil {
		return err
	}
	idempotencyKey := newHexID()
	commandID := sdkCommandID("cancel", idempotencyKey)
	body := sessionsclient.SessionCancelRequest{IDempotencyKey: idempotencyKey, Reason: "cancel requested",
		Source: sessionsclient.AgentsSDKCommandSource}
	if !t.routeUnserved(sessionID, sessionsclient.RouteCancel) {
		err := t.cancelOnRoute(ctx, sessionID, body, commandID, idempotencyKey)
		if err == nil {
			return nil
		}
		if !routeMissing(err) && statusOf(err) != http.StatusNotImplemented {
			if statusOf(err) == http.StatusGone {
				// The route answers 410 when the Session is gone: it takes no more commands.
				return agents.NewSessionTerminatedError(detailMessage(err, "The Session accepts no commands"))
			}
			return err
		}
		t.rememberUnserved(sessionID, sessionsclient.RouteCancel)
	}
	// /commands answers 410 only when the Session already ended, which is what a cancel ensures, and 409
	// when the Agent Deployment is gone.
	_, err := t.sessions.CancelSession(ctx, sessionID, sessionsclient.CancelAgentSessionRequest{
		CommandID: commandID, Source: sessionsclient.AgentsSDKCommandSource, Reason: "cancel requested"})
	if err == nil {
		return nil
	}
	if statusOf(err) == http.StatusGone {
		return nil
	}
	if statusOf(err) == http.StatusConflict {
		return agents.NewSessionTerminatedError("The Agent Deployment of the Session is gone")
	}
	return publicError(err)
}

// cancelOnRoute sends the cancel on its route, within the outcome budget.
func (t *Transport) cancelOnRoute(ctx context.Context, sessionID string, body any, commandID, idempotencyKey string) error {
	err := retryWithinBudget(ctx, func(ctx context.Context) error {
		_, err := t.postProcedure(ctx, sessionID, sessionsclient.RouteCancel, body)
		return err
	}, refusing(withCommandRefusal(sessionsclient.RouteCancel, func(error) error { return nil })),
		func() error { return unconfirmed(fmt.Sprintf("cancel %s", commandID), idempotencyKey) },
		true, 0, outcomeDeadline())
	return err
}

// UpsertInstructions sets the instructions held under key.
func (t *Transport) UpsertInstructions(ctx context.Context, sessionID, key, content, idempotencyKey string) error {
	return t.writeInstructions(ctx, sessionID, key, &content, idempotencyKey)
}

// DeleteInstructions deletes the instructions held under key.
func (t *Transport) DeleteInstructions(ctx context.Context, sessionID, key, idempotencyKey string) error {
	return t.writeInstructions(ctx, sessionID, key, nil, idempotencyKey)
}

// writeInstructions sets or removes the instructions under one key (Python _write_instructions). There is no
// fallback on /commands.
func (t *Transport) writeInstructions(ctx context.Context, sessionID, key string, content *string, idempotencyKey string) error {
	if err := t.requireBound(sessionID); err != nil {
		return err
	}
	if idempotencyKey == "" {
		idempotencyKey = newHexID()
	}
	route := sessionsclient.RouteInstructionsUpsert
	var body any
	if content != nil {
		encoded := quoteJSON(*content)
		if t.deployment.ContentKey != nil {
			sealed, err := t.deployment.ContentKey.Seal(*content)
			if err != nil {
				return err
			}
			encodedBytes, _ := json.Marshal(sealed)
			encoded = string(encodedBytes)
		}
		body = sessionsclient.InstructionsUpsertRequest{IDempotencyKey: idempotencyKey, Key: key,
			Content: json.RawMessage(encoded), Source: sessionsclient.AgentsSDKCommandSource}
	} else {
		route = sessionsclient.RouteInstructionsDelete
		body = sessionsclient.InstructionsDeleteRequest{IDempotencyKey: idempotencyKey, Key: key,
			Source: sessionsclient.AgentsSDKCommandSource}
	}
	err := retryWithinBudget(ctx, func(ctx context.Context) error {
		_, err := t.postProcedure(ctx, sessionID, route, body)
		return err
	}, refusing(withCommandRefusal(route, func(err error) error {
		return instructionsRefusal(err, "app_server/session/"+string(route), idempotencyKey)
	})), func() error {
		return unconfirmed(fmt.Sprintf("the instructions under %s", pyfmt.Repr(key)), idempotencyKey)
	}, true, 0, outcomeDeadline())
	if err != nil {
		return t.commandError(ctx, err)
	}
	return nil
}

// withCommandRefusal tries refusal, then the refusals every command shares (Python request's command_refusal).
func withCommandRefusal(route sessionsclient.ProcedureRoute, refusal func(error) error) func(error) error {
	return func(err error) error {
		if typed := refusal(err); typed != nil {
			return typed
		}
		return commandRefusal(err, "app_server/session/"+string(route))
	}
}

// commandError is the error of a command the control plane refused (Python request): LegacySessionError for a
// route refused on a legacy Session, SessionNotFoundError for a 404 on a Session the control plane does not
// know, else err.
func (t *Transport) commandError(ctx context.Context, err error) error {
	if statusOf(err) == http.StatusNotFound && !routeMissing(err) {
		var notFound *agents.SessionNotFoundError
		if _, readErr := t.readBoundSession(ctx); errors.As(readErr, &notFound) {
			return readErr
		}
		return err
	}
	return t.legacyOr(ctx, err)
}

// legacyOr is LegacySessionError when the control plane refused a route as unsupported because the bound
// Session uses the legacy protocol, else err (Python lets _require_session_v1 raise). A failed read of the
// Session keeps the refusal.
func (t *Transport) legacyOr(ctx context.Context, err error) error {
	if !isUnsupported(err) {
		return err
	}
	var legacy *agents.LegacySessionError
	if v1Err := t.requireSessionV1(ctx); errors.As(v1Err, &legacy) {
		return v1Err
	}
	return err
}

// unreadableReceipt is the OutcomeUnknownError of a command the control plane took but answered with a body
// that does not read: the command may have applied.
func unreadableReceipt(what, idempotencyKey string, err error) error {
	unknown := agents.NewOutcomeUnknownError(fmt.Sprintf("The Agents API answered %s with a receipt that does "+
		"not read: %v", what, err), idempotencyKey)
	unknown.Err = err
	return unknown
}

// requireSessionV1 raises LegacySessionError unless the bound session uses Session v1, read once and remembered.
func (t *Transport) requireSessionV1(ctx context.Context) error {
	t.mu.Lock()
	checked := t.sessionV1Checked
	t.mu.Unlock()
	if checked {
		return nil
	}
	product, err := t.readBoundSession(ctx)
	if err != nil {
		return err
	}
	if product.SessionProtocol != sessionsclient.ProtocolSessionV1 {
		return agents.NewLegacySessionError(t.sessionID)
	}
	t.mu.Lock()
	t.sessionV1Checked = true
	t.mu.Unlock()
	return nil
}

// refusing classifies a refused command (Python _refusing): busy first, then the typed refusal, else unknown.
func refusing(refusal func(error) error) func(error) (retryKind, error) {
	return func(err error) (retryKind, error) {
		if isRetryableBusy(err) {
			return retryBusy, nil
		}
		if typed := refusal(err); typed != nil {
			return retryNone, typed
		}
		if sendMessageOutcomeUnknown(err) {
			return retryUnknown, nil
		}
		return retryNone, nil
	}
}

// isUnsupported reports whether err is an UnsupportedSessionProcedureError.
func isUnsupported(err error) bool {
	var unsupported *agents.UnsupportedSessionProcedureError
	return errors.As(err, &unsupported)
}

// messageCommandID names the message an idempotency key sends (Python message_command_id).
func messageCommandID(sessionID, idempotencyKey string) string {
	return uuid5(sessionID, "message/send:"+idempotencyKey)
}

// sdkCommandIDNamespace is the namespace of the SDK's Turn and Session commands (Python
// _SDK_COMMAND_ID_NAMESPACE: uuid5(NAMESPACE_URL, "mistral-agents-sdk-vibe-agents-commands")).
var sdkCommandIDNamespace = uuid5Namespace("mistral-agents-sdk-vibe-agents-commands")

// sdkCommandID names the command an SDK Turn or Session command sends (Python sdk_command_id). A procedure
// route and the /commands fallback derive the same id, so a retry that moves between them names one command.
func sdkCommandID(kind, value string) string {
	return uuid5(sdkCommandIDNamespace, kind+":"+value)
}

// uuid5Namespace is uuid5 of name under the URL namespace.
func uuid5Namespace(name string) string {
	return uuid5Raw([16]byte{0x6b, 0xa7, 0xb8, 0x10, 0x9d, 0xad, 0x11, 0xd1, 0x80, 0xb4, 0x00, 0xc0, 0x4f, 0xd4, 0x30, 0xc8}, name)
}

// uuid5 is uuid5 of name under the namespace named by the UUID namespace.
func uuid5(namespace, name string) string {
	var bytes [16]byte
	for i := 0; i < 16; i++ {
		var value byte
		_, _ = fmt.Sscanf(namespace[i*2:i*2+2], "%02x", &value)
		bytes[i] = value
	}
	return uuid5Raw(bytes, name)
}

// uuid5Raw is uuid5 of name under a namespace given as bytes.
func uuid5Raw(namespace [16]byte, name string) string {
	hash := sha1.New()
	hash.Write(namespace[:])
	hash.Write([]byte(name))
	sum := hash.Sum(nil)[:16]
	sum[6] = (sum[6] & 0x0f) | 0x50
	sum[8] = (sum[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", sum[0:4], sum[4:6], sum[6:8], sum[8:10], sum[10:16])
}

// newHexID returns a random hex ID, as Python's uuid4().hex.
func newHexID() string {
	var b [16]byte
	_, _ = cryptoRand.Read(b[:])
	return fmt.Sprintf("%x", b[:])
}

func quoteJSON(s string) string {
	encoded, _ := json.Marshal(s)
	return string(encoded)
}

// sealedMessage is the message's blocks on the wire: sealed when this handle has the key of encrypted
// Sessions, as they are otherwise.
func (t *Transport) sealedMessage(content agents.ContentBlocks) (json.RawMessage, error) {
	if t.deployment.ContentKey == nil {
		return json.Marshal(content)
	}
	blocks, err := SealedBlocks(t.deployment.ContentKey, content)
	if err != nil {
		return nil, err
	}
	return json.Marshal(blocks)
}

// sealContextBlocks seals the blocks of a context message's wire form. It fails rather than send any of them
// in clear.
func sealContextBlocks(key *ContentKey, context json.RawMessage) (json.RawMessage, error) {
	var object struct {
		Content []json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(context, &object); err != nil {
		return nil, agents.NewSdkError("the context message does not read: " + err.Error())
	}
	blocks, err := decodeBlocks(object.Content)
	if err != nil {
		return nil, err
	}
	sealed, err := SealedBlocks(key, blocks)
	if err != nil {
		return nil, err
	}
	return json.Marshal(sealed)
}

// decodeBlocks reads wire blocks as the SDK's content blocks; a block that does not read is an error, never
// dropped.
func decodeBlocks(raw []json.RawMessage) (agents.ContentBlocks, error) {
	out := make(agents.ContentBlocks, 0, len(raw))
	for _, block := range raw {
		decoded, err := agents.DecodeContentBlock(block)
		if err != nil {
			return nil, agents.NewSdkError("a content block does not read: " + err.Error())
		}
		out = append(out, decoded)
	}
	return out, nil
}
