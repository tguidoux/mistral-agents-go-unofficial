package agents

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/pyfmt"
)

// Handles mirror vibe_agents.sdk.client.handles: Session and Turn name a session and one of its turns; binding one
// sends nothing. Their calls go through the session's Transport.

// EventHandler gets each event of a turn while a call waits on it.
type EventHandler func(ctx context.Context, event Event) error

// RunOption sets an optional argument of Agent.Run, StartSession, Session and the waits of their handles.
type RunOption func(*runConfig)

type runConfig struct {
	onApproval     ApprovalHandler
	onSignIn       SignInHandler
	onClientTool   *ClientToolAnswers
	onEvent        EventHandler
	idempotencyKey *string
	timeout        *time.Duration
	outputSchema   json.RawMessage
	after          *string
	runtime        *LocalRuntime
	history        []HistoryImportEntry
	contextText    *string
	// sessionChannels is the inbounds the session starts with (agents/channels.go).
	sessionChannels ChannelsDeclaration
	// sessionInputs and sessionInputKeys are the inputs a new session starts with, and their keys in the order
	// the caller gave them (agents/session_input_start.go).
	sessionInputs    map[string]SessionInput
	sessionInputKeys []string
	// sessionAgent is what the new session changes of the agent.
	sessionAgent *SessionAgentCustomization
	// err is the error of an option that cannot apply, which the call returns before it sends anything.
	err error
}

func newRunConfig(opts []RunOption) *runConfig {
	c := &runConfig{}
	for _, opt := range opts {
		if opt != nil {
			opt(c)
		}
	}
	return c
}

// OnApproval answers each approval of the session and its subagents while a call waits, with AllowApproval,
// DenyApproval or KeepCallbackOpen.
func OnApproval(handler ApprovalHandler) RunOption {
	return func(c *runConfig) { c.onApproval = handler }
}

// OnSignIn answers each sign-in of the session and its subagents while a call waits.
func OnSignIn(handler SignInHandler) RunOption { return func(c *runConfig) { c.onSignIn = handler } }

// OnClientTool answers each client tool call of the session and its subagents while a call waits: its answers
// cover their tools and its Default the others.
func OnClientTool(answers *ClientToolAnswers) RunOption {
	return func(c *runConfig) { c.onClientTool = answers }
}

// OnClientToolFunc answers every client tool call with handler.
func OnClientToolFunc(handler ClientToolHandler) RunOption {
	return func(c *runConfig) {
		c.onClientTool = &ClientToolAnswers{answers: map[string]ClientToolAnswer{}, deflt: handler}
	}
}

// OnEvent calls handler with each event of the turn while the call waits. When the turn has ended, the last event
// is TurnEnded.
func OnEvent(handler EventHandler) RunOption { return func(c *runConfig) { c.onEvent = handler } }

// WithIdempotencyKey makes the call safe to retry: the same key returns what the first call started.
func WithIdempotencyKey(key string) RunOption { return func(c *runConfig) { c.idempotencyKey = &key } }

// WithTimeout bounds how long the call waits for the turn; the turn keeps running after it. Handlers' time counts;
// client-tool code does not.
func WithTimeout(timeout time.Duration) RunOption { return func(c *runConfig) { c.timeout = &timeout } }

// WithOutput makes this call's answer match schema, instead of the agent's output type.
func WithOutput(schema json.RawMessage) RunOption {
	return func(c *runConfig) { c.outputSchema = schema }
}

// WithOutputOf makes this call's answer match T's JSON Schema. T must be a struct, as for WithOutputType: the
// call returns SdkError before it sends anything otherwise.
func WithOutputOf[T any]() RunOption {
	return func(c *runConfig) {
		schema, err := outputSchemaOf[T]()
		if err != nil {
			c.err = err
			return
		}
		c.outputSchema = schema
	}
}

// After makes Turn.Result and the event iterators read after cursor: a record's Cursor, or an event's ID.
func After(cursor string) RunOption { return func(c *runConfig) { c.after = &cursor } }

// AfterState makes Turn.Result and the event iterators read after state's cursor.
func AfterState(state TurnState) RunOption {
	cursor := state.Record().Cursor
	return func(c *runConfig) { c.after = &cursor }
}

// WithRuntime runs the agent's local sessions on runtime instead of DefaultLocalRuntime.
func WithRuntime(runtime *LocalRuntime) RunOption { return func(c *runConfig) { c.runtime = runtime } }

// WithHistory seeds a new session's history (StartSession only).
func WithHistory(entries ...HistoryImportEntry) RunOption {
	return func(c *runConfig) { c.history = append(c.history, entries...) }
}

// WithContext sends text as context the model reads next to the message (SendMessage only), as an inbound handler
// sends it.
func WithContext(text string) RunOption { return func(c *runConfig) { c.contextText = &text } }

// checkIdempotencyKey refuses a key the control plane refuses: 1 to 256 characters after stripping.
func checkIdempotencyKey(key *string) (string, error) {
	if key == nil {
		return "", nil
	}
	stripped := strings.TrimSpace(*key)
	if n := utf8.RuneCountInString(stripped); n < 1 || n > 256 {
		return "", NewSdkError("invalid idempotency_key; expected 1 to 256 characters")
	}
	return stripped, nil
}

// checkedMessage returns the blocks of a message, refusing an empty one.
func checkedMessage(content []ContentBlock) (ContentBlocks, error) {
	if len(content) == 0 {
		return nil, NewSdkError(emptyMessage)
	}
	return CheckUserContent(content)
}

// Session is a session, named by its ID. Get one with Agent.StartSession, or bind a stored ID with
// Agent.Session. Its waits answer callbacks with the handlers it was bound with.
type Session struct {
	id        string
	agent     *Agent
	transport Transport
	config    *runConfig
	opened    bool
	// closer releases the transport's connections when the session closes, when it owns them.
	closer interface{ Close() }
}

// ID is the session's ID.
func (s *Session) ID() string { return s.id }

// String names the session.
func (s *Session) String() string { return fmt.Sprintf("Session(id=%s)", pyfmt.Repr(s.id)) }

// Turn returns the handle of a turn of this session. It sends nothing.
func (s *Session) Turn(turnID string) *Turn { return &Turn{session: s, id: turnID} }

func (s *Session) open(ctx context.Context) error {
	if s.opened {
		return nil
	}
	if err := s.transport.Open(ctx, s.agent, s.id); err != nil {
		return err
	}
	s.opened = true
	return nil
}

// SendMessage sends a message: the session starts a turn, or adds it to the running one. Turn.Started says which.
func (s *Session) SendMessage(ctx context.Context, content []ContentBlock, opts ...RunOption) (*Turn, error) {
	config := newRunConfig(opts)
	message, err := checkedMessage(content)
	if err != nil {
		return nil, err
	}
	key, err := checkIdempotencyKey(config.idempotencyKey)
	if err != nil {
		return nil, err
	}
	if err := s.open(ctx); err != nil {
		return nil, err
	}
	turnID, started, err := s.transport.SendMessage(ctx, s.id, message, config.contextText, key)
	if err != nil {
		return nil, err
	}
	return &Turn{session: s, id: turnID, started: &started}, nil
}

var instructionsKeyPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)

func checkInstructions(key string, content *string) error {
	var issues []string
	switch {
	case key == "":
		issues = append(issues, "key: String should have at least 1 character")
	case len(key) > 128:
		issues = append(issues, "key: String should have at most 128 characters")
	case !instructionsKeyPattern.MatchString(key):
		issues = append(issues, "key: String should match pattern '^[A-Za-z0-9._:-]+$'")
	case strings.HasPrefix(strings.ToLower(key), "core.") || strings.HasPrefix(strings.ToLower(key), "core:"):
		issues = append(issues, "key: Value error, instructions keys starting with 'core.' or 'core:', in any "+
			"letter case, are reserved for the harness")
	}
	if content != nil && strings.TrimSpace(*content) == "" {
		issues = append(issues, "content: String should match pattern '\\S'")
	}
	if len(issues) > 0 {
		return NewSdkError("invalid instructions: " + strings.Join(issues, "; "))
	}
	return nil
}

// UpsertInstructions sets the instructions held under key, replacing any text it held. The model reads the change
// at its next call; when key held text, it reads that the earlier text no longer applies.
func (s *Session) UpsertInstructions(ctx context.Context, key, content string, opts ...RunOption) error {
	config := newRunConfig(opts)
	if err := checkInstructions(key, &content); err != nil {
		return err
	}
	idempotencyKey, err := checkIdempotencyKey(config.idempotencyKey)
	if err != nil {
		return err
	}
	if err := s.open(ctx); err != nil {
		return err
	}
	return s.transport.UpsertInstructions(ctx, s.id, key, content, idempotencyKey)
}

// DeleteInstructions deletes the instructions held under key: the model reads that they no longer apply. A key
// that holds none changes nothing.
func (s *Session) DeleteInstructions(ctx context.Context, key string, opts ...RunOption) error {
	config := newRunConfig(opts)
	if err := checkInstructions(key, nil); err != nil {
		return err
	}
	idempotencyKey, err := checkIdempotencyKey(config.idempotencyKey)
	if err != nil {
		return err
	}
	if err := s.open(ctx); err != nil {
		return err
	}
	return s.transport.DeleteInstructions(ctx, s.id, key, idempotencyKey)
}

// StartTurn starts a new turn. It returns Busy, with the running turn, when one is active. The same idempotency
// key returns the turn that key started.
func (s *Session) StartTurn(ctx context.Context, content []ContentBlock, opts ...RunOption) (*Turn, *Busy, error) {
	config := newRunConfig(opts)
	return s.startTurn(ctx, content, config)
}

func (s *Session) startTurn(ctx context.Context, content []ContentBlock, config *runConfig) (*Turn, *Busy, error) {
	if config.err != nil {
		return nil, nil, config.err
	}
	message, err := checkedMessage(content)
	if err != nil {
		return nil, nil, err
	}
	key, err := checkIdempotencyKey(config.idempotencyKey)
	if err != nil {
		return nil, nil, err
	}
	if err := s.open(ctx); err != nil {
		return nil, nil, err
	}
	turnID, busy, err := s.transport.StartTurn(ctx, s.id, message, key, config.outputSchema)
	if err != nil || busy != nil {
		return nil, busy, err
	}
	started := true
	return &Turn{session: s, id: turnID, started: &started}, nil, nil
}

// Run starts a turn and waits for it to end, or to wait on a callback, and returns its record. It returns Busy
// when another turn is active. Leaving the wait does not stop the turn.
func (s *Session) Run(ctx context.Context, content []ContentBlock, opts ...RunOption) (TurnState, *Busy, error) {
	config := s.merged(opts)
	turn, busy, err := s.startTurn(ctx, content, config)
	if err != nil || busy != nil {
		return nil, busy, err
	}
	state, err := turn.wait(ctx, config)
	return state, nil, err
}

// merged is the session's handlers overlaid with opts.
func (s *Session) merged(opts []RunOption) *runConfig {
	config := newRunConfig(opts)
	if s.config != nil {
		if config.onApproval == nil {
			config.onApproval = s.config.onApproval
		}
		if config.onSignIn == nil {
			config.onSignIn = s.config.onSignIn
		}
		if config.onClientTool == nil {
			config.onClientTool = s.config.onClientTool
		}
	}
	return config
}

// Events yields the session's events after the After option's cursor, or from its start. It follows the session
// until the session ends or ctx is done; each TurnEnded carries its record.
func (s *Session) Events(ctx context.Context, opts ...RunOption) iter.Seq2[Event, error] {
	config := newRunConfig(opts)
	return func(yield func(Event, error) bool) {
		if err := s.open(ctx); err != nil {
			yield(nil, err)
			return
		}
		cursor := ""
		if config.after != nil {
			cursor = *config.after
		}
		// Each pass watches on its own context, so the watch of a pass the reader left ends with it.
		var watch passWatch
		defer watch.stop()
		for {
			changed, err := s.transport.Watch(watch.next(ctx), s.id)
			if err != nil {
				yield(nil, err)
				return
			}
			events, ended, err := s.transport.ReadEvents(ctx, s.id, cursor)
			if err != nil {
				yield(nil, err)
				return
			}
			for _, event := range events {
				cursor = event.Header().ID
				if !yield(event, nil) {
					return
				}
			}
			if ended && len(events) == 0 {
				return
			}
			select {
			case <-ctx.Done():
				yield(nil, ctx.Err())
				return
			case <-changed:
			}
		}
	}
}

// Cancel ends the session and its subagents: running turns are interrupted, and the session takes no new command.
// A session that already ended is left as it is. A subagent cannot be cancelled on its own.
func (s *Session) Cancel(ctx context.Context) error {
	if err := s.open(ctx); err != nil {
		return err
	}
	return s.transport.Cancel(ctx, s.id)
}

// Close releases what the session's transport owns, such as the app server of a project the CLI runs. The
// session cannot be used afterwards; a transport that owns nothing makes it a no-op.
func (s *Session) Close() {
	if s.closer != nil {
		s.closer.Close()
	}
}

// Subagents returns the handles of the session's direct subagents, newest first. A subagent's handle reads, and
// its turns take Interrupt; its commands return UnsupportedSessionProcedureError.
func (s *Session) Subagents(ctx context.Context) ([]*Session, error) {
	if err := s.open(ctx); err != nil {
		return nil, err
	}
	infos, err := s.transport.Subagents(ctx, s.id)
	if err != nil {
		return nil, err
	}
	children := make([]*Session, 0, len(infos))
	for _, info := range infos {
		children = append(children, &Session{id: info.ID, transport: s.transport, config: s.config, opened: true})
	}
	return children, nil
}

// Info reads the session's description.
func (s *Session) Info(ctx context.Context) (SessionInfo, error) {
	if err := s.open(ctx); err != nil {
		return SessionInfo{}, err
	}
	return s.transport.SessionInfo(ctx, s.id)
}

// History reads the session's history entries.
func (s *Session) History(ctx context.Context) ([]Entry, error) {
	if err := s.open(ctx); err != nil {
		return nil, err
	}
	return s.transport.History(ctx, s.id)
}

// Turn is a turn of a session, named by its ID. Binding one with Session.Turn sends nothing.
type Turn struct {
	session *Session
	id      string
	started *bool
}

// ID is the turn's ID.
func (t *Turn) ID() string { return t.id }

// Session is the turn's session.
func (t *Turn) Session() *Session { return t.session }

// Started is true for a turn a send started, false for a running turn a send joined, and nil for a handle that did
// not come from a send.
func (t *Turn) Started() *bool { return t.started }

// String names the turn.
func (t *Turn) String() string {
	return fmt.Sprintf("Turn(session_id=%s, id=%s)", pyfmt.Repr(t.session.id), pyfmt.Repr(t.id))
}

// Get reads the turn's state now: Running, Blocked, or the record of how it ended. It never waits.
func (t *Turn) Get(ctx context.Context) (TurnState, error) {
	if err := t.session.open(ctx); err != nil {
		return nil, err
	}
	return t.session.transport.ReadTurn(ctx, t.session.id, t.id)
}

// Result waits for the turn to end, or to wait on a callback opened after the After option's cursor, and returns
// its record. At the WithTimeout deadline it returns the record at that moment.
func (t *Turn) Result(ctx context.Context, opts ...RunOption) (TurnState, error) {
	return t.wait(ctx, t.session.merged(opts))
}

// Events yields the turn's events after the After option's cursor, or from its start, up to its TurnEnded.
func (t *Turn) Events(ctx context.Context, opts ...RunOption) iter.Seq2[Event, error] {
	config := newRunConfig(opts)
	return func(yield func(Event, error) bool) {
		cursor := ""
		if config.after != nil {
			cursor = *config.after
		}
		for event, err := range t.session.Events(ctx, After(cursor)) {
			if err != nil {
				yield(nil, err)
				return
			}
			turnID := event.Header().TurnID
			if turnID == nil || *turnID != t.id {
				continue
			}
			if !yield(event, nil) {
				return
			}
			if _, ok := event.(TurnEnded); ok {
				return
			}
		}
	}
}

// Steer adds a message to this turn while it runs. It returns TurnConflict when the turn is no longer active.
func (t *Turn) Steer(ctx context.Context, content []ContentBlock) (*TurnConflict, error) {
	message, err := checkedMessage(content)
	if err != nil {
		return nil, err
	}
	if err := t.session.open(ctx); err != nil {
		return nil, err
	}
	return t.session.transport.Steer(ctx, t.session.id, t.id, message)
}

// Answer answers any open callback of this turn's session or of its subagents, by its ID: AllowApproval or
// DenyApproval, a SignInAnswer, or a client tool's result.
func (t *Turn) Answer(ctx context.Context, callbackID string, answer any) (AnswerOutcome, error) {
	if err := RefuseKeepOpen(answer); err != nil {
		return nil, err
	}
	callbackID, err := CanonicalCallbackID(callbackID)
	if err != nil {
		return nil, err
	}
	if err := t.session.open(ctx); err != nil {
		return nil, err
	}
	return t.session.transport.Answer(ctx, t.session.id, callbackID, answer)
}

// Interrupt stops this turn; the session stays open for new turns. It returns TurnConflict when the turn is no
// longer active.
func (t *Turn) Interrupt(ctx context.Context) (*TurnConflict, error) {
	if err := t.session.open(ctx); err != nil {
		return nil, err
	}
	return t.session.transport.Interrupt(ctx, t.session.id, t.id)
}

// Transport is the transport the session's calls go through: the local runtime's, or the remote one of a
// deployed agent. It lets the experimental session protocol client send the procedures the handles do not.
func (s *Session) Transport() Transport { return s.transport }
