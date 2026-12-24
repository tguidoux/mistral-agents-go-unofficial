package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/agentsclient"
)

// Talk to an agent turn by turn, for `agents chat` (Python chat.py). open_session opens a Session on the
// project's agent, in this process, or on a served or deployed agent by name; RunTurn drives one turn and
// reports what happens to a ChatOutput. The terminal is the CLI's business; this file only reads the events.

// ChatError is a failure to open or run a chat.
type ChatError struct{ Message string }

func (e *ChatError) Error() string { return e.Message }

// AgentUnreachableError says the named agent cannot take a turn: no agent has that name, or no `agents serve`
// process runs it.
type AgentUnreachableError struct{ Message string }

func (e *AgentUnreachableError) Error() string { return e.Message }

// ApprovalAnswer is what the terminal answers an approval with.
type ApprovalAnswer string

// The approval answers.
const (
	ApprovalOnce    ApprovalAnswer = "once"
	ApprovalSession ApprovalAnswer = "session"
	ApprovalDeny    ApprovalAnswer = "deny"
)

// ChatOutput is what a turn reports to: the reply as it is written, each tool call and its result, and
// approvals, which it answers.
type ChatOutput interface {
	// Reply gets more of the agent's reply, as it is written, then once more for the rest when it is final.
	Reply(text string)
	// ReplyDone says the reply entry is final.
	ReplyDone()
	ToolCall(name string, arguments json.RawMessage)
	// ToolPartialResult gets a running tool's result so far, as text. Each one replaces the last one.
	ToolPartialResult(name, text string)
	ToolResult(name string, err string)
	// AskApproval returns the answer to an approval.
	AskApproval(callback agents.OpenApproval) ApprovalAnswer
	// Notice gets something the user should know that is not part of the reply.
	Notice(message string)
	TurnFailed(message string)
	TurnCancelled(reason string)
}

// OpenSession opens a Session on the named served or deployed agent, or, without a name, on the project at path.
func OpenSession(ctx context.Context, agentName, path string, env Env, loader *Loader) (*agents.Session, *AgentApp, error) {
	if agentName != "" {
		if err := RequireReachable(ctx, agentName, env, nil); err != nil {
			return nil, nil, err
		}
		settings, err := LoadControlPlaneSettings(env)
		if err != nil {
			return nil, nil, &ChatError{Message: err.Error()}
		}
		agent, err := agents.LoadFrom(agents.LoadFromOptions{AgentName: agentName, APIKey: settings.APIKey,
			ServerURL: strings.TrimSuffix(settings.DeployControlPlaneURL, "/v2/agents")})
		if err != nil {
			return nil, nil, &ChatError{Message: fmt.Sprintf("Cannot start a session with %s: %v", agentName, err)}
		}
		session, err := agent.StartSession(ctx)
		if err != nil {
			return nil, nil, &ChatError{Message: fmt.Sprintf("Cannot start a session with %s: %v", agentName, err)}
		}
		return session, nil, nil
	}
	if loader == nil {
		loader = &Loader{}
	}
	app, err := loader.Load(ctx, path)
	if err != nil {
		return nil, nil, err
	}
	var issues []string
	issues = append(issues, ModelKeyIssues(app, env)...)
	issues = append(issues, SandboxDependencyIssues(app, env)...)
	issues = append(issues, SandboxConfigIssues(app, env)...)
	if len(issues) > 0 {
		lines := []string{"This agent cannot run here:"}
		for _, issue := range issues {
			lines = append(lines, "  - "+issue)
		}
		app.Close()
		return nil, nil, &ChatError{Message: strings.Join(lines, "\n")}
	}
	// The project's agent runs in its own process: the chat drives it over the app server's socket. Closing the
	// session stops that process and removes its binary.
	session, err := openProjectSession(ctx, app)
	if err != nil {
		app.Close()
		return nil, nil, &ChatError{Message: fmt.Sprintf("Cannot start a session with %s: %v", app.Name, err)}
	}
	return session, app, nil
}

// RequireReachable fails now on a name that matches nothing, or a served agent whose worker is stopped.
func RequireReachable(ctx context.Context, agentName string, env Env, httpClient *http.Client) error {
	settings, err := LoadControlPlaneSettings(env)
	if err != nil {
		return &ChatError{Message: err.Error()}
	}
	client, err := agentsclient.New(settings.DeployControlPlaneURL, settings.APIKey, httpClient)
	if err != nil {
		return &ChatError{Message: err.Error()}
	}
	defer client.Close()
	agent, err := client.GetAgentByName(ctx, agentName)
	if err != nil {
		var apiErr *agentsclient.APIError
		if errors.As(err, &apiErr) {
			if apiErr.StatusCode == http.StatusNotFound {
				return &AgentUnreachableError{Message: fmt.Sprintf("No agent named %s in this workspace. See your agents "+
					"with `agents list`.", agentName)}
			}
			return &ChatError{Message: fmt.Sprintf("Failed to look up agent %s (HTTP %d)", agentName, apiErr.StatusCode)}
		}
		return &ChatError{Message: fmt.Sprintf("Failed to look up agent %s: %v", agentName, err)}
	}
	if !agent.Managed && !agent.IsActive {
		return &AgentUnreachableError{Message: fmt.Sprintf("Agent %s is served, but no `agents serve` process is running "+
			"it. Start it with `agents serve`.", agentName)}
	}
	return nil
}

// openProjectSession starts the project's binary as an app server and opens a Session on it.
func openProjectSession(ctx context.Context, app *AgentApp) (*agents.Session, error) {
	socketPath, stopServer, err := StartProjectServer(ctx, app)
	if err != nil {
		return nil, err
	}
	stop := func() {
		stopServer()
		app.Close()
	}
	transport := newSocketTransport(socketPath, stop)
	sessionID, _, err := transport.StartSession(ctx, nil, agents.StartRequest{})
	if err != nil {
		stop()
		return nil, err
	}
	session, err := agents.BindSession(transport, sessionID)
	if err != nil {
		stop()
		return nil, err
	}
	return session, nil
}

// RunTurn sends text as one turn, reports it to output until the turn ends, and returns whether it completed.
func RunTurn(ctx context.Context, session *agents.Session, text string, output ChatOutput) (bool, error) {
	turn, busy, err := session.StartTurn(ctx, agents.UserText(text))
	if err != nil {
		return false, err
	}
	if busy != nil {
		return false, agents.NewSessionBusyError("A Turn is already running", 0)
	}
	stream := &replyStream{output: output}
	defer stream.close()
	for event, err := range turn.Events(ctx) {
		if err != nil {
			return false, err
		}
		switch e := event.(type) {
		case agents.EntryAdded:
			stream.added(e.Entry)
		case agents.EntryCompleted:
			stream.completed(e.Entry)
		case agents.TextDelta:
			// The reply as it streams: each delta appends to the entry it belongs to.
			stream.delta(e.EntryID, e.Text)
		case agents.CallbackOpened:
			stream.close()
			if approval, ok := e.Callback.(agents.OpenApproval); ok {
				answer := output.AskApproval(approval)
				var reply any
				switch answer {
				case ApprovalOnce:
					reply = agents.AllowApproval{Scope: agents.ApprovalScopeOnce}
				case ApprovalSession:
					reply = agents.AllowApproval{Scope: agents.ApprovalScopeSession}
				default:
					reply = agents.DenyApproval{}
				}
				if _, err := turn.Answer(ctx, approval.Header().ID, reply); err != nil {
					return false, err
				}
			} else {
				// Client tools, user input and the like need the application that defines them; a terminal
				// cannot stand in for it. Refusing at once lets the turn go on.
				output.Notice(fmt.Sprintf("The agent asked for a %s callback, which `agents chat` cannot answer; refused.",
					e.Callback.Header().Kind))
				_, _ = turn.Answer(ctx, e.Callback.Header().ID, agents.ToolResult{IsError: true,
					Content: agents.ContentBlocks{agents.TextBlock("agents chat cannot answer this callback")}})
			}
		case agents.CallbackResolved:
			stream.close()
		case agents.Notice:
			if e.Level != agents.NoticeInfo {
				stream.close()
				output.Notice(fmt.Sprintf("%s: %s", strings.ToUpper(string(e.Level[:1]))+string(e.Level[1:]), TerminalSafe(e.Message)))
			}
		case agents.TurnEnded:
			stream.close()
			switch state := e.State.(type) {
			case agents.Completed:
				return true, nil
			case agents.Failed:
				output.TurnFailed(TerminalSafe(state.Error.Message))
			case agents.Interrupted:
				output.TurnCancelled(state.Cause)
			default:
				output.Notice(fmt.Sprintf("The turn ended: %s", TerminalSafe(fmt.Sprintf("%v", state.Record().TurnID))))
			}
			return false, nil
		}
	}
	return false, &ChatError{Message: fmt.Sprintf("The session's events ended before its turn %s did.", turn.ID())}
}

// ReportStartupNotices reports the warnings and errors the Session recorded while it started, before any turn.
func ReportStartupNotices(ctx context.Context, session *agents.Session, output ChatOutput) {
	entries, err := session.History(ctx)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if notice, ok := entry.(agents.MessageEntry); ok && notice.Role == agents.RoleSystem {
			output.Notice(TerminalSafe(notice.Text()))
		}
	}
}

// replyStream prints each assistant message once, as it grows, whichever way the Session reports the growth.
type replyStream struct {
	output    ChatOutput
	printed   map[string]string
	open      string
	toolNames map[string]string
	finished  map[string]bool
}

// added shows a new entry; an assistant message opens with its first delta's text (as in Python), and that delta
// follows, so only its deltas and its completion print it.
func (s *replyStream) added(entry agents.Entry) {
	if message, ok := entry.(agents.MessageEntry); ok && message.Role == agents.RoleAssistant {
		return
	}
	s.completed(entry)
}

func (s *replyStream) completed(entry agents.Entry) {
	if s.finished == nil {
		s.finished = map[string]bool{}
	}
	if s.finished[entry.EntryID()] {
		return
	}
	s.finished[entry.EntryID()] = true
	switch e := entry.(type) {
	case agents.MessageEntry:
		if e.Role != agents.RoleAssistant {
			return
		}
		s.show(e.ID, e.Text())
		s.endReply()
	case agents.ToolCallEntry:
		s.endReply()
		name := strings.TrimPrefix(e.Name, "client.")
		if s.toolNames == nil {
			s.toolNames = map[string]string{}
		}
		s.toolNames[e.ToolCallID] = name
		s.output.ToolCall(name, e.Arguments)
	case agents.ToolResultEntry:
		s.endReply()
		name := strings.TrimPrefix(deref(e.Name), "client.")
		if shown, ok := s.toolNames[e.ToolCallID]; ok {
			name = shown
		}
		errText := ""
		if e.IsError {
			errText = TerminalSafe(e.Content.Text())
		}
		s.output.ToolResult(name, errText)
	}
}

// delta appends streamed text to the entry it belongs to.
func (s *replyStream) delta(id, text string) {
	if s.printed == nil {
		s.printed = map[string]string{}
	}
	if s.open != "" && s.open != id {
		s.endReply()
	}
	s.open = id
	s.output.Reply(TerminalSafeKeepNewlines(text))
	s.printed[id] += text
}

func (s *replyStream) show(id, text string) {
	if s.printed == nil {
		s.printed = map[string]string{}
	}
	if s.open != "" && s.open != id {
		s.endReply()
	}
	printed := s.printed[id]
	s.printed[id] = printed
	if text == printed {
		return
	}
	if !strings.HasPrefix(text, printed) {
		// The entry was rewritten: end that line and print the corrected text in full.
		if s.open == id {
			s.endReply()
		}
		printed = ""
	}
	s.open = id
	s.output.Reply(TerminalSafeKeepNewlines(text[len(printed):]))
	s.printed[id] = text
}

func (s *replyStream) endReply() {
	if s.open != "" {
		s.open = ""
		s.output.ReplyDone()
	}
}

func (s *replyStream) close() { s.endReply() }
