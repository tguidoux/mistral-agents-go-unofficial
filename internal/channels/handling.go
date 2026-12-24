// Package channels runs the channel handlers of a session (Python vibe_agents.sdk.authoring.channels.handling,
// channels_local and the worker's inbound_handlers): one inbound's handler on one event, the prompt it sends or the
// drop, and the session state it leaves; and the delivery of that outcome to an in-process session.
//
// RunInboundHandler does no I/O of its own and needs no Temporal: a served or deployed session runs it in one local
// activity per event, and an in-process session calls it as is, then sends the prompt to the session.
package channels

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sort"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels"
)

// InboundHandlerError is raised when a handler broke the handler contract, such as sending two prompts for one
// event (Python InboundHandlerError). Retrying cannot help.
type InboundHandlerError struct{ Message string }

func (e *InboundHandlerError) Error() string { return e.Message }

// InboundOutcome is what a handler did with one event (Python InboundOutcome).
type InboundOutcome struct {
	// Prompt is the prompt the handler sent, which becomes a turn, or "" when it dropped the event.
	Prompt string
	// Context is text the model reads just before the prompt, not as the user's message; "" when the handler sent
	// none.
	Context string
	// State is the session's handler state after the handler returned, or nil when the handler left it unchanged.
	State map[string]any
}

// capturedSession is the session as a handler sees it: SendMessage records the prompt; the host sends it after
// (Python _CapturedSession).
type capturedSession struct {
	prompt, context string
	sent            bool
}

func (c *capturedSession) SendMessage(content string, context ...string) error {
	if blankText(content) {
		return &InboundHandlerError{Message: "ctx.session.send_message() needs a prompt with text; return without " +
			"sending to drop"}
	}
	if c.sent {
		return &InboundHandlerError{Message: "a handler sends at most one prompt per event: send_message was called twice"}
	}
	var contextText string
	if len(context) > 0 && context[0] != "" {
		contextText = context[0]
		if len(contextText) > channels.MessageContextMaxLength {
			return &InboundHandlerError{Message: fmt.Sprintf("ctx.session.send_message(context=...) takes at most %d "+
				"characters, got %d: shorten it before sending", channels.MessageContextMaxLength, len(contextText))}
		}
		// After the check: the limit is on what the handler wrote, which escaping lengthens by a character a tag.
		contextText = escapeContext(contextText)
	}
	c.prompt = content
	c.sent = true
	// A context with no text is none: the Harness refuses a blank context block, which would drop the prompt.
	c.context = contextText
	if blankText(contextText) {
		c.context = ""
	}
	return nil
}

// blankText reports whether text holds nothing but spaces.
func blankText(text string) bool {
	for _, r := range text {
		if r != ' ' && r != '\t' && r != '\n' && r != '\r' {
			return false
		}
	}
	return true
}

// contextClose is every "</Context", in any case.
var contextClose = regexp.MustCompile(`(?i)</(context)`)

// escapeContext escapes every "</Context", in any case, as "<\\/Context": a context cannot close its own block.
func escapeContext(context string) string {
	return contextClose.ReplaceAllString(context, `<\\/$1`)
}

// handlerContext is the InboundContext a handler gets with each event (Python _Context).
type handlerContext struct {
	session       *capturedSession
	state         map[string]any
	startsSession bool
}

func (h *handlerContext) Session() channels.InboundSession { return h.session }
func (h *handlerContext) StartsSession() bool              { return h.startsSession }
func (h *handlerContext) State() channels.InboundState     { return h.state }

// RunInboundHandler runs inbound's handler on the event delivery carries (Python run_inbound_handler). State is the
// session's handler state, as the last handler that returned left it; it is not changed. StartsSession is whether
// this event starts the session for its handlers.
//
// It returns an *InboundHandlerError when the handler sent an empty prompt, a context over the limit, two prompts,
// or left a value in its state that is not JSON, and whatever the handler returned otherwise. The state it changed
// is not kept.
func RunInboundHandler(ctx context.Context, inbound channels.Inbound, delivery channels.InboundEvent,
	state map[string]any, startsSession bool) (InboundOutcome, error) {
	return RunInboundHandlerOnEvent(ctx, inbound, delivery, state, startsSession)
}

// RunInboundHandlerOnEvent runs the handler on an event already parsed (Python run_inbound_handler_on_event).
func RunInboundHandlerOnEvent(ctx context.Context, inbound channels.Inbound, event channels.InboundEvent,
	state map[string]any, startsSession bool) (InboundOutcome, error) {
	before := state
	if before == nil {
		before = map[string]any{}
	}
	// The handler works on a copy, so a handler that raises leaves the session's state as it was.
	working := cloneJSON(before)
	session := &capturedSession{}
	if err := inbound.Receive(&handlerContext{session: session, state: working, startsSession: startsSession},
		event); err != nil {
		if ctx.Err() != nil {
			return InboundOutcome{}, ctx.Err()
		}
		return InboundOutcome{}, err
	}
	// ctx.state checks what is set in it, but not what is added to a list or a dict it holds.
	if problem := jsonProblem(working); problem != "" {
		return InboundOutcome{}, &InboundHandlerError{Message: fmt.Sprintf("ctx.state holds a value that is not JSON "+
			"(%s): it takes str, int, finite float, bool, None, and lists and dicts of them", problem)}
	}
	// Compared as JSON: 1, 1.0 and true are told apart.
	changed := canonical(working) != canonical(before)
	outcome := InboundOutcome{Prompt: session.prompt, Context: session.context}
	if changed {
		outcome.State = working
	}
	return outcome, nil
}

// jsonProblem is why value is not JSON a session can keep as it is, or "" when it is.
func jsonProblem(value any) string {
	var problem string
	walkJSON(value, func(p string) { problem = p })
	return problem
}

func walkJSON(value any, report func(string)) {
	switch v := value.(type) {
	case nil, bool, string:
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			report("a NaN or infinite float")
		}
	case int:
	case map[string]any:
		for _, item := range v {
			walkJSON(item, report)
		}
	case []any:
		for _, item := range v {
			walkJSON(item, report)
		}
	default:
		report(fmt.Sprintf("a %T", value))
	}
}

// canonical is the JSON of value with its object keys sorted, to compare two states.
func canonical(value any) string {
	data, _ := json.Marshal(sortKeys(value))
	return string(data)
}

// sortKeys returns value with every object's keys sorted, so two equal states marshal alike.
func sortKeys(value any) any {
	switch v := value.(type) {
	case map[string]any:
		keys := make([]string, 0, len(v))
		for key := range v {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		ordered := make(map[string]any, len(v))
		for _, key := range keys {
			ordered[key] = sortKeys(v[key])
		}
		return ordered
	case []any:
		for i, item := range v {
			v[i] = sortKeys(item)
		}
	}
	return value
}

// cloneJSON deep-copies a JSON value.
func cloneJSON(value map[string]any) map[string]any {
	data, _ := json.Marshal(value)
	var cloned map[string]any
	_ = json.Unmarshal(data, &cloned)
	return cloned
}

// The limits of a served session's handler, as the worker runs it (Python inbound_handlers).
const (
	// InboundHandlerTimeout is how long each attempt of a handler may run.
	InboundHandlerTimeout = 20 * time.Second
	// InboundHandlerAttempts is how many attempts a handler gets.
	InboundHandlerAttempts = 3
)

// RunHandler runs the inbound's handler on one event, as a served agent's handler activity does (Python
// channels_local.run_handler): up to InboundHandlerAttempts attempts of InboundHandlerTimeout each, with no wait
// between them. A refused event, one whose handler broke the handler contract, is not retried.
func RunHandler(ctx context.Context, inbound channels.Inbound, delivery channels.InboundEvent, state map[string]any,
	startsSession bool) (InboundOutcome, error) {
	return RunHandlerWithTimeout(ctx, inbound, delivery, state, startsSession, InboundHandlerTimeout)
}

// RunHandlerWithTimeout is RunHandler with a timeout per attempt.
func RunHandlerWithTimeout(ctx context.Context, inbound channels.Inbound, delivery channels.InboundEvent,
	state map[string]any, startsSession bool, timeout time.Duration) (InboundOutcome, error) {
	attempt := 1
	for {
		attemptCtx, cancel := context.WithTimeout(ctx, timeout)
		outcome, err := RunInboundHandlerOnEvent(attemptCtx, inbound, delivery, state, startsSession)
		cancel()
		if err == nil {
			// A served agent's activity returns the outcome as JSON: one it cannot encode fails the attempt.
			if _, err := json.Marshal(outcome); err != nil {
				return InboundOutcome{}, err
			}
			return outcome, nil
		}
		var refused *InboundHandlerError
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) && ctx.Err() != nil {
			// The caller was cancelled, or the whole call outlasted its own deadline: not the handler's error.
			return InboundOutcome{}, err
		}
		if errorsAs(err, &refused) || attempt >= InboundHandlerAttempts {
			if attempt >= InboundHandlerAttempts && !errorsAs(err, &refused) {
				err = fmt.Errorf("%w (the handler failed on each of its %d attempts, of %g seconds each, as a served "+
					"agent runs it)", err, InboundHandlerAttempts, timeout.Seconds())
			}
			return InboundOutcome{}, err
		}
		attempt++
	}
}

// errorsAs is errors.As for a single target type.
func errorsAs(err error, target **InboundHandlerError) bool {
	for err != nil {
		if handler, ok := err.(*InboundHandlerError); ok {
			*target = handler
			return true
		}
		err = unwrap(err)
	}
	return false
}

func unwrap(err error) error {
	type unwrapper interface{ Unwrap() error }
	u, ok := err.(unwrapper)
	if !ok {
		return nil
	}
	return u.Unwrap()
}

// MaxValueBytes is the most JSON a session saves one value in (Python assembly.stateful.MAX_VALUE_BYTES).
const MaxValueBytes = 64 * 1024

// TooLarge is why a session cannot save the state the handler left or take its prompt, or "" when it can (Python
// channels_local.too_large).
func TooLarge(outcome InboundOutcome) string {
	if outcome.State != nil {
		stateSize := len(canonical(outcome.State))
		if stateSize > MaxValueBytes {
			return fmt.Sprintf("the handler left a ctx.state of %d bytes, over the %d bytes a session saves: a served "+
				"agent drops the event", stateSize, MaxValueBytes)
		}
	}
	if outcome.Prompt == "" {
		return ""
	}
	size := len(canonical(outcome.Prompt))
	if outcome.Context != "" {
		size += len(canonical(outcome.Context))
	}
	if size > PendingIntakeBytes {
		return fmt.Sprintf("the handler sent a prompt of %d bytes, over the %d bytes a session takes in one message: "+
			"a served agent drops the event", size, PendingIntakeBytes)
	}
	return ""
}

// PendingIntakeBytes is the most a session takes in one message (Python DEFAULT_SESSION_INTAKE_LIMITS.pending_bytes).
const PendingIntakeBytes = 1024 * 1024

// Applied is what Apply did with an outcome: the turn its prompt started or joined, or why it dropped the event
// (Python channels_local.Applied).
type Applied struct {
	// Turn is the turn the prompt started or joined, or nil when the event was dropped.
	Turn *agents.Turn
	// Detail is why the event was dropped, when the session could not take the handler's state or prompt.
	Detail string
}

// Admit sends an inbound event's prompt to the session, which starts a turn or joins the running one (Python
// channels_local.admit). It returns once the session took the prompt, without waiting for the turn. The message is
// named after the event, so a second send of the same event's prompt returns the same turn.
func Admit(ctx context.Context, session *agents.Session, inboundID, dedupKey, prompt, context string) (*agents.Turn, error) {
	key := "inbound:" + InboundEventKey(inboundID, dedupKey)
	opts := []agents.RunOption{agents.WithIdempotencyKey(key)}
	if context != "" {
		opts = append(opts, agents.WithContext(context))
	}
	turn, err := session.SendMessage(ctx, agents.UserText(prompt), opts...)
	if err != nil {
		return nil, err
	}
	return turn, nil
}

// InboundEventKey is the key a session deduplicates inbound events by: a digest of (inboundID, dedupKey), as
// Python's inbound_event_key writes it (32 hex characters).
func InboundEventKey(inboundID, dedupKey string) string {
	canonical := fmt.Sprintf("[%q,%q]", inboundID, dedupKey)
	return sha256Hex([]byte(canonical))[:32]
}

// Apply applies a handler's outcome to the session: saves its state, and admits its prompt (Python
// channels_local.apply). An outcome whose state or prompt the session cannot take drops the event, and the session
// keeps the state it had. A handler that sent no prompt drops the event, and the session keeps the state it left.
func Apply(ctx context.Context, session *agents.Session, inboundID, dedupKey string, outcome InboundOutcome,
	state map[string]any) (Applied, map[string]any, error) {
	before := state
	detail := TooLarge(outcome)
	keepsState := detail == "" || outcome.Prompt == ""
	if outcome.State != nil && keepsState {
		state = outcome.State
	}
	if detail != "" || outcome.Prompt == "" {
		return Applied{Detail: detail}, state, nil
	}
	turn, err := Admit(ctx, session, inboundID, dedupKey, outcome.Prompt, outcome.Context)
	if err != nil {
		// As the worker gives the event back: its next delivery runs the handler from the state it had.
		return Applied{}, before, err
	}
	return Applied{Turn: turn}, state, nil
}

// sha256Hex is the hex SHA-256 of data.
func sha256Hex(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
