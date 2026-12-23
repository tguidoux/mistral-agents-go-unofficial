package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

// The subagent tools (Python harness features::subagents::tools): their stable IDs and the names the model calls.
const (
	subagentSpawnID       = "agents.spawn"
	subagentSendID        = "agents.send_message"
	subagentInterruptID   = "agents.interrupt"
	subagentListID        = "agents.list"
	subagentListConfigsID = "agents.list_configs"
	subagentWaitID        = "wait"
)

const maxWaitMillis = 3_600_000

// subagentFunctions are the agents.* functions a program reaches as tools.agents.<function> (Python harness
// features::subagents::tools): spawn, send_message, interrupt, list, and list_configs when named configurations
// exist; a session at the tree's maximum depth has send_message alone.
func (l *loop) subagentFunctions() []*ToolSpec {
	object := func(properties string, required ...string) json.RawMessage {
		req, _ := json.Marshal(required)
		if len(required) == 0 {
			req = []byte("[]")
		}
		return json.RawMessage(`{"type":"object","properties":{` + properties + `},"required":` + string(req) +
			`,"additionalProperties":false}`)
	}
	send := &ToolSpec{ID: subagentSendID, ModelName: "send_message", Kind: "builtin", Description: subagentSendDescription,
		ProgrammaticOnly: true,
		InputSchema:      object(`"agent_path":{"type":"string"},"message":{"type":"string"}`, "agent_path", "message"),
		Run:              l.sendToChild}
	if !l.subagentsOffered() {
		return []*ToolSpec{send}
	}
	tools := []*ToolSpec{
		{ID: subagentSpawnID, ModelName: "spawn", Kind: "builtin", Description: subagentSpawnDescription,
			ProgrammaticOnly: true,
			InputSchema: object(`"name":{"type":"string","description":"One path segment, unique for this Session."},`+
				`"message":{"type":"string","description":"The child's task: its first message."},`+
				`"config_name":{"type":"string","description":"A named configuration of list_configs."},`+
				`"instructions":{"type":"string","description":"Instructions for a child without config_name."}`,
				"name", "message"),
			Run: l.spawn},
		send,
		{ID: subagentInterruptID, ModelName: "interrupt", Kind: "builtin", ProgrammaticOnly: true,
			Description: subagentInterruptDescription, InputSchema: object(`"agent_path":{"type":"string"}`, "agent_path"),
			Run: l.interruptChild},
		{ID: subagentListID, ModelName: "list", Kind: "builtin", Description: subagentListDescription,
			ProgrammaticOnly: true, InputSchema: object(""), Run: l.listChildren},
	}
	if len(l.config.Subagents) > 0 {
		tools = append(tools, &ToolSpec{ID: subagentListConfigsID, ModelName: "list_configs", Kind: "builtin",
			Description: subagentListConfigsDescription, ProgrammaticOnly: true, InputSchema: object(""),
			Run: l.listConfigs})
	}
	return tools
}

// waitTool is the direct wait tool: it returns once new input, such as a child's result, is there to read.
func (l *loop) waitTool() *ToolSpec {
	return &ToolSpec{ID: subagentWaitID, ModelName: subagentWaitID, Kind: "builtin", Description: waitDescription,
		InputSchema: json.RawMessage(waitSchema), Run: l.waitForInput}
}

// jsonOutcome is the result of an agents.* function or of wait: structured content only, which the model reads as
// its JSON (Python).
func jsonOutcome(value any) ToolOutcome {
	encoded, _ := json.Marshal(value)
	return ToolOutcome{Content: Content{}, StructuredContent: encoded}
}

// subagentSuccess is the result of agents.spawn, send_message and interrupt (Python {"type": "success"}).
var subagentSuccess = map[string]any{"type": "success"}

func (l *loop) spawn(ctx context.Context, call ToolInvocation) ToolOutcome {
	var input struct {
		Name         string  `json:"name"`
		Message      string  `json:"message"`
		ConfigName   *string `json:"config_name"`
		Instructions *string `json:"instructions"`
	}
	if err := json.Unmarshal(call.Arguments, &input); err != nil {
		return ErrorOutcome(CodeInvalidToolCall, err.Error())
	}
	if input.Name == "" || strings.ContainsAny(input.Name, "/ ") || input.Name == "." || input.Name == ".." {
		return ErrorOutcome(CodeInvalidToolCall, "name must be one path segment")
	}
	if strings.TrimSpace(input.Message) == "" {
		return ErrorOutcome(CodeInvalidToolCall, "message must not be blank")
	}
	var cfg *AgentConfig
	if input.ConfigName != nil && *input.ConfigName != "" {
		for _, spec := range l.config.Subagents {
			if spec.Name == *input.ConfigName {
				cfg = spec.Config
			}
		}
		if cfg == nil {
			return ErrorOutcome(CodeInvalidToolCall, fmt.Sprintf("No agent configuration named %q: call "+
				"agents_list_configs for the names", *input.ConfigName))
		}
	} else {
		if !l.config.GenericSubagents {
			return ErrorOutcome(CodeInvalidToolCall, "config_name is required: name one of agents_list_configs")
		}
		generic := *l.config
		generic.Instructions = ""
		if input.Instructions != nil {
			generic.Instructions = *input.Instructions
		}
		generic.KeyedInstructions, generic.KeyedOrder = nil, nil
		cfg = &generic
	}
	rt := l.runtime
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if l.session.childByName(input.Name) != nil {
		return ErrorOutcome(CodeInvalidToolCall, fmt.Sprintf("A child named %q exists: child names are permanent; "+
			"use agents_send_message to reuse it", input.Name))
	}
	limit := l.config.SubagentPolicy.ConcurrentChildTurnLimit
	if limit <= 0 {
		limit = 10
	}
	if l.session.root().runningChildTurns() >= limit {
		return ErrorOutcome(ErrChildLimit, fmt.Sprintf("The session tree already runs %d child turns, its limit: "+
			"wait for a child before you start another", limit))
	}
	child := rt.newSession(cfg, l.session, l.session.path+"/"+input.Name, input.Name, l.session.depth+1)
	if input.ConfigName != nil {
		child.configName = *input.ConfigName
	}
	message := strings.Join([]string{
		fill(subagentHeader, map[string]string{"kind": "task", "sender_agent_path": l.session.path}),
		fill(subagentCurrentTask, map[string]string{"recipient_agent_path": child.path, "sender_agent_path": l.session.path}),
		input.Message}, "\n")
	rt.startTurn(child, TextContent(message), nil, "user", nil, "")
	return jsonOutcome(subagentSuccess)
}

// resolveChild finds a direct child by its name or absolute path; the caller holds the lock.
func (l *loop) resolveChild(path string) *session {
	name := strings.TrimPrefix(path, l.session.path+"/")
	if strings.Contains(name, "/") {
		return nil
	}
	return l.session.childByName(name)
}

func (l *loop) sendToChild(ctx context.Context, call ToolInvocation) ToolOutcome {
	var input struct {
		AgentPath string `json:"agent_path"`
		Message   string `json:"message"`
	}
	if err := json.Unmarshal(call.Arguments, &input); err != nil {
		return ErrorOutcome(CodeInvalidToolCall, err.Error())
	}
	rt := l.runtime
	rt.mu.Lock()
	defer rt.mu.Unlock()
	child := l.resolveChild(input.AgentPath)
	if child == nil {
		return ErrorOutcome(CodeSubagentNotFound, fmt.Sprintf("No agent at %q", input.AgentPath))
	}
	text := fill(subagentHeader, map[string]string{"kind": "message", "sender_agent_path": l.session.path}) + "\n" +
		input.Message
	if t := child.activeTurn; t != nil {
		child.steerTurn(t, TextContent(text))
		return jsonOutcome(subagentSuccess)
	}
	if child.status == SessionTerminated {
		return ErrorOutcome(CodeSubagentNotFound, fmt.Sprintf("The agent at %q has ended", input.AgentPath))
	}
	rt.startTurn(child, TextContent(text), nil, "user", nil, "")
	return jsonOutcome(subagentSuccess)
}

func (l *loop) interruptChild(ctx context.Context, call ToolInvocation) ToolOutcome {
	var input struct {
		AgentPath string `json:"agent_path"`
	}
	if err := json.Unmarshal(call.Arguments, &input); err != nil {
		return ErrorOutcome(CodeInvalidToolCall, err.Error())
	}
	rt := l.runtime
	rt.mu.Lock()
	child := l.resolveChild(input.AgentPath)
	if child == nil {
		rt.mu.Unlock()
		return ErrorOutcome(CodeSubagentNotFound, fmt.Sprintf("No direct child at %q", input.AgentPath))
	}
	t := child.activeTurn
	if t == nil {
		rt.mu.Unlock()
		return ErrorOutcome(CodeSubagentNotRunning, "The child has no active Turn to interrupt")
	}
	t.cancel(errInterrupted)
	rt.mu.Unlock()
	<-t.done
	return jsonOutcome(subagentSuccess)
}

func (l *loop) listChildren(ctx context.Context, call ToolInvocation) ToolOutcome {
	l.runtime.mu.Lock()
	defer l.runtime.mu.Unlock()
	// Python: each child's name, its config's name (null for a generic child), its status and whether a turn of
	// it runs or waits to.
	children := []map[string]any{}
	for _, child := range l.session.children {
		status, pending := "idle", false
		if child.activeTurn != nil {
			status, pending = "running", true
		}
		var configName any
		if child.configName != "" {
			configName = child.configName
		}
		children = append(children, map[string]any{"name": child.name, "config_name": configName, "status": status,
			"pending_turn": pending})
	}
	return jsonOutcome(map[string]any{"agents": children})
}

func (l *loop) listConfigs(ctx context.Context, call ToolInvocation) ToolOutcome {
	configs := []map[string]any{}
	specs := slices.Clone(l.config.Subagents)
	sort.Slice(specs, func(i, j int) bool { return specs[i].Name < specs[j].Name })
	for _, spec := range specs {
		configs = append(configs, map[string]any{"name": spec.Name, "description": spec.Description})
	}
	return jsonOutcome(map[string]any{"configs": configs})
}

// waitForInput waits until input arrives for the model (a child's result or a steering message) or until
// timeout_ms ends (Python wait): the input reaches the model in its context, not in the result.
func (l *loop) waitForInput(ctx context.Context, call ToolInvocation) ToolOutcome {
	var input struct {
		TimeoutMs int64 `json:"timeout_ms"`
	}
	if err := json.Unmarshal(call.Arguments, &input); err != nil {
		return ErrorOutcome(CodeInvalidToolCall, err.Error())
	}
	timeout := min(max(input.TimeoutMs, 1), maxWaitMillis)
	deadline := time.NewTimer(time.Duration(timeout) * time.Millisecond)
	defer deadline.Stop()
	rt := l.runtime
	for {
		rt.mu.Lock()
		available := len(l.session.notifications) > 0 || l.turn.steered > 0
		if available {
			// The input the wait returns for enters the history before the wait's result completes (Python).
			l.addNotifications()
		}
		changed := rt.changed
		rt.mu.Unlock()
		if available {
			return jsonOutcome(map[string]any{"reason": "input_available"})
		}
		select {
		case <-ctx.Done():
			return ErrorOutcome(CodeToolCallCancelled, "The turn ended before the wait did.")
		case <-deadline.C:
			return jsonOutcome(map[string]any{"reason": "timeout"})
		case <-changed:
		}
	}
}

// childResult records the end of a child's turn: the parent's model reads it at its next call. The caller holds
// the lock.
func (s *session) childResult(child *session, t *turn) {
	entries := child.visibleEntries(t.id)
	text, _ := TurnText(t.term, entries)
	s.childResults[child.path] = text
	note := fill(subagentHeader, map[string]string{"kind": "result", "sender_agent_path": child.path}) + "\n" +
		childStatus(child, t.term, text)
	// The result waits for the parent's next model call (Python): a running wait returns input_available, and the
	// result entry is added when the model reads it, after the call that waited.
	s.notifications = append(s.notifications, notification{path: child.path, content: TextContent(note)})
	if active := s.activeTurn; active != nil && !active.ending {
		active.steered++
	}
	s.rt.broadcast()
}

func (s *session) dropNotification(path string) {
	s.notifications = slices.DeleteFunc(s.notifications, func(note notification) bool { return note.path == path })
}

func (s *session) childResultPending(parent *session) bool {
	return slices.ContainsFunc(parent.notifications, func(note notification) bool { return note.path == s.path })
}

// The stopped reasons of a child's result (harness native strings).
var stoppedReasons = map[string]string{
	StopIterationLimit:      "iteration limit reached before the agent finished",
	StopOutputLimit:         "output limit reached before the agent finished its reply",
	StopRepeatedToolFailure: "the same tool call failed repeatedly before the agent finished",
}

// childStatus is the body of a child's result note (Python agent result messages): completed with its output,
// stopped early, failed with its error, or cancelled with its reason.
func childStatus(child *session, term *Termination, text string) string {
	again := "To let it continue with its history, send a message to " + child.path + "."
	switch term.Outcome {
	case OutcomeCancelled:
		reason := msgInterruptRequested
		if term.Cause != nil && *term.Cause != CauseInterrupted {
			reason = *term.Cause
		}
		return "Status: cancelled\nReason: " + reason + "\n" + again
	case OutcomeFailed:
		status := "Status: failed"
		if term.Error != nil {
			status += "\nError: " + term.Error.Message + "\nCode: " + term.Error.Code
			if len(term.Error.Details) > 0 && string(term.Error.Details) != "null" {
				status += "\nDetails: " + CanonicalJSON(term.Error.Details)
			}
		}
		return status
	}
	if term.StopReason != nil {
		if reason, ok := stoppedReasons[*term.StopReason]; ok {
			status := "Status: stopped, " + reason
			if text != "" {
				status += "\nPartial output: " + text
			}
			return status + "\n" + again
		}
	}
	return "Status: completed\nOutput: " + text
}
