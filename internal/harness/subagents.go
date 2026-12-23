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
	subagentWaitID        = "subagent.wait"
)

const maxWaitSeconds = 3600

func (l *loop) subagentTools() []*ToolSpec {
	object := func(properties string, required ...string) json.RawMessage {
		req, _ := json.Marshal(required)
		if len(required) == 0 {
			req = []byte("[]")
		}
		return json.RawMessage(`{"type":"object","properties":{` + properties + `},"required":` + string(req) +
			`,"additionalProperties":false}`)
	}
	tools := []*ToolSpec{
		{ID: subagentSpawnID, ModelName: "agents_spawn", Kind: "builtin", Description: subagentSpawnDescription,
			InputSchema: object(`"name":{"type":"string","description":"One path segment, unique for this Session."},`+
				`"message":{"type":"string","description":"The child's task: its first message."},`+
				`"config_name":{"type":"string","description":"A named configuration of list_configs."},`+
				`"instructions":{"type":"string","description":"Instructions for a child without config_name."}`,
				"name", "message"),
			Run: l.spawn},
		{ID: subagentSendID, ModelName: "agents_send_message", Kind: "builtin", Description: subagentSendDescription,
			InputSchema: object(`"agent_path":{"type":"string"},"message":{"type":"string"}`, "agent_path", "message"),
			Run:         l.sendToChild},
		{ID: subagentInterruptID, ModelName: "agents_interrupt", Kind: "builtin",
			Description: subagentInterruptDescription, InputSchema: object(`"agent_path":{"type":"string"}`, "agent_path"),
			Run: l.interruptChild},
		{ID: subagentListID, ModelName: "agents_list", Kind: "builtin", Description: subagentListDescription,
			InputSchema: object(""), Run: l.listChildren},
		{ID: subagentWaitID, ModelName: "agent_wait", Kind: "builtin", Description: subagentWaitDescription,
			InputSchema: object(`"agent_paths":{"type":"array","items":{"type":"string"}},` +
				`"timeout_seconds":{"type":"number","minimum":0,"maximum":3600}`),
			Run: l.waitChildren},
	}
	if len(l.config.Subagents) > 0 {
		tools = append(tools, &ToolSpec{ID: subagentListConfigsID, ModelName: "agents_list_configs", Kind: "builtin",
			Description: subagentListConfigsDescription, InputSchema: object(""), Run: l.listConfigs})
	}
	return tools
}

func jsonOutcome(value any) ToolOutcome {
	encoded, _ := json.Marshal(value)
	return ToolOutcome{Content: TextContent(string(encoded)), StructuredContent: encoded}
}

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
	message := fill(subagentHeader, map[string]string{"kind": "message", "sender_agent_path": l.session.path}) +
		fill(subagentCurrentTask, map[string]string{"recipient_agent_path": child.path, "sender_agent_path": l.session.path}) +
		input.Message
	rt.startTurn(child, TextContent(message), nil, "user", nil, "")
	return jsonOutcome(map[string]any{"agent_path": child.path, "session_id": child.id, "status": "running"})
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
	text := fill(subagentHeader, map[string]string{"kind": "message", "sender_agent_path": l.session.path}) + input.Message
	if t := child.activeTurn; t != nil {
		t.steer = append(t.steer, TextContent(text))
		rt.broadcast()
		return jsonOutcome(map[string]any{"agent_path": child.path, "status": "delivered"})
	}
	if child.status == SessionTerminated {
		return ErrorOutcome(CodeSubagentNotFound, fmt.Sprintf("The agent at %q has ended", input.AgentPath))
	}
	rt.startTurn(child, TextContent(text), nil, "user", nil, "")
	return jsonOutcome(map[string]any{"agent_path": child.path, "status": "started"})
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
		return jsonOutcome(map[string]any{"agent_path": child.path, "status": "idle"})
	}
	t.cancel(errInterrupted)
	rt.mu.Unlock()
	<-t.done
	return jsonOutcome(map[string]any{"agent_path": child.path, "status": "interrupted"})
}

func (l *loop) listChildren(ctx context.Context, call ToolInvocation) ToolOutcome {
	l.runtime.mu.Lock()
	defer l.runtime.mu.Unlock()
	children := []map[string]any{}
	for _, child := range l.session.children {
		status := "idle"
		if child.activeTurn != nil {
			status = "running"
		}
		children = append(children, map[string]any{"agent_path": child.path, "status": status})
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

// waitChildren waits until the named children, or every running child, ended their turns, and returns their
// results.
func (l *loop) waitChildren(ctx context.Context, call ToolInvocation) ToolOutcome {
	var input struct {
		AgentPaths     []string `json:"agent_paths"`
		TimeoutSeconds *float64 `json:"timeout_seconds"`
	}
	if err := json.Unmarshal(call.Arguments, &input); err != nil {
		return ErrorOutcome(CodeInvalidToolCall, err.Error())
	}
	timeout := float64(maxWaitSeconds)
	if input.TimeoutSeconds != nil {
		timeout = min(*input.TimeoutSeconds, maxWaitSeconds)
	}
	deadline := time.NewTimer(time.Duration(timeout * float64(time.Second)))
	defer deadline.Stop()
	rt := l.runtime
	rt.mu.Lock()
	var children []*session
	if len(input.AgentPaths) == 0 {
		for _, child := range l.session.children {
			if child.activeTurn != nil || child.childResultPending(l.session) {
				children = append(children, child)
			}
		}
	} else {
		for _, path := range input.AgentPaths {
			child := l.resolveChild(path)
			if child == nil {
				rt.mu.Unlock()
				return ErrorOutcome(CodeSubagentNotFound, fmt.Sprintf("No direct child at %q", path))
			}
			children = append(children, child)
		}
	}
	rt.mu.Unlock()
	for {
		rt.mu.Lock()
		running := false
		for _, child := range children {
			if child.activeTurn != nil {
				running = true
			}
		}
		changed := rt.changed
		if !running {
			results := []map[string]any{}
			for _, child := range children {
				results = append(results, map[string]any{"agent_path": child.path, "status": "idle",
					"result": l.session.childResults[child.path]})
				l.session.dropNotification(child.path)
			}
			rt.mu.Unlock()
			return jsonOutcome(map[string]any{"results": results})
		}
		rt.mu.Unlock()
		select {
		case <-ctx.Done():
			return ErrorOutcome(CodeToolCallCancelled, "The turn ended before the wait did.")
		case <-deadline.C:
			rt.mu.Lock()
			results := []map[string]any{}
			for _, child := range children {
				status := "idle"
				if child.activeTurn != nil {
					status = "running"
				}
				results = append(results, map[string]any{"agent_path": child.path, "status": status,
					"result": l.session.childResults[child.path]})
			}
			rt.mu.Unlock()
			return jsonOutcome(map[string]any{"results": results, "timed_out": true})
		case <-changed:
		}
	}
}

// childResult records the end of a child's turn: the parent's model reads it at its next call. The caller holds
// the lock.
func (s *session) childResult(child *session, t *turn) {
	entries := child.visibleEntries(t.id)
	text, _ := TurnText(t.term, entries)
	switch t.term.Outcome {
	case OutcomeCancelled:
		text = "The agent's turn was interrupted." + suffix(text)
	case OutcomeFailed:
		text = "The agent's turn failed: " + t.term.Error.Message
	}
	s.childResults[child.path] = text
	note := fill(subagentHeader, map[string]string{"kind": "result", "sender_agent_path": child.path}) + text
	s.notifications = append(s.notifications, notification{path: child.path, content: TextContent(note)})
	s.rt.broadcast()
}

func suffix(text string) string {
	if text == "" {
		return ""
	}
	return " Its last text: " + text
}

func (s *session) dropNotification(path string) {
	s.notifications = slices.DeleteFunc(s.notifications, func(note notification) bool { return note.path == path })
}

func (s *session) childResultPending(parent *session) bool {
	return slices.ContainsFunc(parent.notifications, func(note notification) bool { return note.path == s.path })
}
