package harness

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"slices"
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

// subagentSchemas are the input and output schemas of the agents.* functions, their members in the Python
// harness's order (Pydantic's declaration order): search_tool_functions prints them as TypeScript, and best_match
// indexes that text.
//
//go:embed subagent_schemas.json
var subagentSchemasJSON []byte

var subagentSchemas = func() map[string]struct{ Input, Output json.RawMessage } {
	var schemas map[string]struct{ Input, Output json.RawMessage }
	if err := json.Unmarshal(subagentSchemasJSON, &schemas); err != nil {
		panic("harness: subagent_schemas.json: " + err.Error())
	}
	return schemas
}()

// subagentFunctions are the agents.* functions a program reaches as tools.agents.<function> (Python harness
// features::subagents::tools): spawn, send_message, interrupt, list, and list_configs when named configurations
// exist; a session at the tree's maximum depth has send_message alone.
func (l *loop) subagentFunctions() []*ToolSpec {
	function := func(id, description string, run func(context.Context, ToolInvocation) ToolOutcome) *ToolSpec {
		name := toolFunction(id)
		schemas := subagentSchemas[name]
		return &ToolSpec{ID: id, ModelName: name, Kind: "builtin", Description: description, ProgrammaticOnly: true,
			InputSchema: schemas.Input, OutputSchema: schemas.Output, Run: run}
	}
	send := function(subagentSendID, subagentSendDescription, l.sendMessage)
	if !l.subagentsOffered() {
		return []*ToolSpec{send}
	}
	tools := []*ToolSpec{
		function(subagentSpawnID, subagentSpawnDescription, l.spawn),
		send,
		function(subagentInterruptID, subagentInterruptDescription, l.interruptChild),
		function(subagentListID, subagentListDescription, l.listChildren),
	}
	if len(l.config.Subagents) > 0 {
		tools = append(tools, function(subagentListConfigsID, subagentListConfigsDescription, l.listConfigs))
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

// The codes of the agents.* functions' errors (Python SessionControlPlaneError).
const (
	codeSubagentNameConflict     = "subagent_name_conflict"
	codeSubagentTypeNotFound     = "subagent_type_not_found"
	codeSubagentDepthLimit       = "subagent_depth_limit"
	codeSubagentConcurrencyLimit = "subagent_concurrency_limit"
	codePolicyRejected           = "policy_rejected"
)

// spawnArguments are agents.spawn's valid arguments.
type spawnArguments struct {
	Name         string
	Message      string
	ConfigName   string // "" for a generic child
	Instructions *string
	// Forked copies the parent's conversation: its latest Turns whole turns, or all of them when Turns is 0.
	Forked bool
	Turns  int
}

// spawn starts a child and sends it its first message (Python ChildSessionController._prepare_spawn).
func (l *loop) spawn(ctx context.Context, call ToolInvocation) ToolOutcome {
	input, invalid := l.parseSpawnArguments(call.Arguments)
	if invalid != nil {
		return *invalid
	}
	rt := l.runtime
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if l.session.childByName(input.Name) != nil {
		return ErrorOutcome(codeSubagentNameConflict, "Agent name "+pyRepr(input.Name)+" is already reserved")
	}
	if !l.subagentsOffered() {
		return ErrorOutcome(codeSubagentDepthLimit, fmt.Sprintf("Subagent depth limit reached: this agent tree "+
			"allows %d levels of subagents below the main agent, and you are on the last one. Do the work yourself.",
			l.maxDepth()))
	}
	var cfg *AgentConfig
	if input.ConfigName == "" {
		generic := *l.config
		if !input.Forked {
			generic.Instructions = *input.Instructions
		}
		generic.KeyedInstructions, generic.KeyedOrder = nil, nil
		cfg = &generic
	} else {
		for _, spec := range l.config.Subagents {
			if spec.Name == input.ConfigName {
				cfg = spec.Config
			}
		}
		if cfg == nil {
			return ErrorOutcome(codeSubagentTypeNotFound, "No agent configuration named "+pyRepr(input.ConfigName)+
				"; use tools.agents.list_configs() to discover available configurations")
		}
	}
	if refusal := l.concurrencyRefusal(); refusal != "" {
		return ErrorOutcome(codeSubagentConcurrencyLimit, refusal)
	}
	child := rt.newSession(cfg, l.session, l.session.path+"/"+input.Name, input.Name, l.session.depth+1)
	child.configName = input.ConfigName
	task := fill(subagentCurrentTask, map[string]string{"recipient_agent_path": child.path,
		"sender_agent_path": l.session.path})
	if input.Forked {
		l.forkConversation(child, input.Turns, call.ToolCallID)
		task = fill(subagentInheritedTask, map[string]string{"source_agent_path": l.session.path,
			"recipient_agent_path": child.path, "sender_agent_path": l.session.path})
	}
	text := input.Message
	if input.Forked && input.Instructions != nil {
		text += "\n\nInstructions for this task:\n" + *input.Instructions
	}
	message := strings.Join([]string{fill(subagentHeader, map[string]string{"kind": "task",
		"sender_agent_path": l.session.path}), task, text}, "\n")
	rt.startTurn(child, TextContent(message), nil, "user", nil, "")
	return jsonOutcome(subagentSuccess)
}

// maxDepth is the tree's maximum depth of subagents below the root.
func (l *loop) maxDepth() int {
	if depth := l.config.SubagentPolicy.MaxDepth; depth > 0 {
		return depth
	}
	return 2
}

// concurrencyRefusal is the error of a spawn the tree's concurrent child turn limit refuses, or "" (Python
// concurrency_limit_message). The caller holds the lock.
func (l *loop) concurrencyRefusal() string {
	limit := l.config.SubagentPolicy.ConcurrentChildTurnLimit
	if limit <= 0 {
		limit = 10
	}
	var active []string
	var collect func(s *session)
	collect = func(s *session) {
		for _, child := range s.children {
			if child.activeTurn != nil {
				active = append(active, child.path)
			}
			collect(child)
		}
	}
	collect(l.session.root())
	if len(active) < limit {
		return ""
	}
	return concurrencyLimitMessage(limit, active, l.session.path)
}

// concurrencyLimitMessage explains a refused spawn: the running child turns, the ones the caller's own chain
// holds, and what to do.
func concurrencyLimitMessage(limit int, active []string, caller string) string {
	const listed = 10
	paths := slices.Sorted(slices.Values(active))
	message := fmt.Sprintf("Subagent limit reached: limit %d, running %d", limit, len(paths))
	if len(paths) > 0 {
		shown := paths[:min(listed, len(paths))]
		more := ""
		if len(paths) > len(shown) {
			more = ", ..."
		}
		message += " (" + strings.Join(shown, ", ") + more + ")."
	} else {
		message += "."
	}
	var ancestors []string
	for _, path := range paths {
		if strings.HasPrefix(caller, path+"/") {
			ancestors = append(ancestors, path)
		}
	}
	own := slices.Contains(paths, caller)
	held := len(ancestors)
	if own {
		held++
	}
	switch {
	case len(ancestors) > 0:
		holders := "they hold"
		if own {
			holders = "with your own turn, they hold"
		}
		message += fmt.Sprintf(" Your ancestors (%s) are running; %s %d of these.", strings.Join(ancestors, ", "),
			holders, held)
	case own:
		message += " Your own turn holds one of these."
	}
	if slices.ContainsFunc(paths, func(path string) bool { return isChildPath(path, caller) }) {
		return message + " Use wait to know when one of your children finishes, or do the work yourself."
	}
	if held >= limit {
		return message + " Your own agent chain holds every slot; do the work yourself."
	}
	return message + " Do the work yourself, or try again later."
}

// isChildPath reports whether path is a direct child of parent.
func isChildPath(path, parent string) bool {
	return strings.HasPrefix(path, parent+"/") && strings.Count(path, "/") == strings.Count(parent, "/")+1
}

// forkConversation copies the parent's conversation into a forked child: all of it, or its latest turns whole
// turns. The spawn's call, still running, gets a result that tells the child so (Python inherited_pending_call).
// The caller holds the lock.
func (l *loop) forkConversation(child *session, turns int, callID string) {
	parent := l.session
	start := parent.compactedAt
	if turns > 0 && turns < len(parent.turns) {
		first := parent.turns[len(parent.turns)-turns].id
		start = max(start, slices.IndexFunc(parent.entries, func(e Entry) bool {
			return e.TurnID != nil && *e.TurnID == first
		}))
	}
	child.compactedAt, child.summary = 0, ""
	if start == parent.compactedAt {
		child.summary, child.previousUsers = parent.summary, slices.Clone(parent.previousUsers)
	}
	for _, entry := range parent.entries[start:] {
		if entry.Kind == programCallKind || (entry.Type == EntryMessage && entry.Role == RoleContext &&
			entry.Kind != resultKind) {
			continue
		}
		copied := entry
		copied.ID, copied.TurnID = l.runtime.idFunc(), nil
		copied.Content = entry.Content.Clone()
		if entry.Type == EntryToolResult && parent.openEntries[entry.ID] {
			copied.Content, copied.StructuredContent = TextContent(subagentInheritedPendingCall), nil
		}
		child.entries = append(child.entries, copied)
	}
}

// parseSpawnArguments checks agents.spawn's arguments as the harness core does: they must match one variant of
// its input schema (a fresh generic child, a forked generic child, or a child from config_name), and the error
// explains the variant the call meant; a generic child must not take a configuration's name.
func (l *loop) parseSpawnArguments(arguments json.RawMessage) (spawnArguments, *ToolOutcome) {
	var input spawnArguments
	root, err := parseJSONNode(arguments)
	if err != nil {
		outcome := ErrorOutcome("invalid_arguments", "Invalid arguments for tools.agents.spawn: "+err.Error())
		return input, &outcome
	}
	root = fromProgram(root)
	if root.kind != jsonObject {
		issue, _ := checkType(&jsonNode{kind: jsonObject, keys: []string{"type"},
			values: []*jsonNode{{kind: jsonString, text: "object"}}}, root, "", "#")
		outcome := invalidArgumentsOutcome("Invalid arguments for tools.agents.spawn: "+issue.text, "agents_spawn", issue)
		return input, &outcome
	}
	problem := spawnProblem(root)
	if problem != "" {
		message := "Invalid arguments for tools.agents.spawn: " + problem
		issue := argumentIssue{SchemaPath: "#/oneOf", Keyword: "oneOf", Params: json.RawMessage("{}"),
			Message: root.compact() + " is not valid under any of the schemas listed in the 'oneOf' keyword"}
		outcome := invalidArgumentsOutcome(message, "agents_spawn", issue)
		return input, &outcome
	}
	input.Name, input.Message = root.get("name").text, root.get("message").text
	if config := root.get("config_name"); config != nil {
		input.ConfigName = config.text
	}
	if instructions := root.get("instructions"); instructions != nil && instructions.kind == jsonString {
		input.Instructions = &instructions.text
	}
	if context := root.get("context"); context != nil && context.kind == jsonObject {
		input.Forked = true
		if turns := context.get("turns"); turns != nil && turns.kind == jsonNumber {
			input.Turns = int(numberValue(turns))
		}
	}
	if input.ConfigName == "" &&
		slices.ContainsFunc(l.config.Subagents, func(spec *SubagentSpec) bool { return spec.Name == input.Name }) {
		outcome := ErrorOutcome("invalid_arguments", "Invalid arguments for tools.agents.spawn: at /name: "+
			quoteJSON(input.Name)+" names an agent configuration, but without `config_name` the child is generic, "+
			"with none of its instructions or tools. Pass that name as `config_name` and omit `instructions`, or "+
			"choose another name for a generic child")
		return input, &outcome
	}
	return input, nil
}

// spawnProblem is why arguments match no variant of agents.spawn's input schema, or "". The phases are the harness
// core's: the arguments' type and the required fields; then each field in the order it was written, against the
// variant config_name and context select; then instructions given to a named child; then the fields the variant does not have; then a generic fresh child
// without instructions.
func spawnProblem(root *jsonNode) string {
	for _, name := range []string{"name", "message"} {
		if root.get(name) == nil {
			return quoteJSON(name) + " is a required property"
		}
	}
	config, context, instructions := root.get("config_name"), root.get("context"), root.get("instructions")
	named := config != nil && config.kind != jsonNull
	// A context that is an object, valid or not, asks for a fork.
	forked := context != nil && context.kind == jsonObject
	for i, key := range root.keys {
		value, path := root.values[i], "at /"+key+": "
		switch key {
		case "name", "message":
			if value.kind != jsonString {
				return path + value.compact() + ` is not of type "string"`
			}
			if value.text == "" {
				return path + `"" is shorter than 1 character`
			}
			if key == "name" && (strings.Contains(value.text, "/") || value.text == "." || value.text == "..") {
				return path + value.compact() + " is not a valid name: use one path segment, without `/`, other " +
					"than `.` or `..`"
			}
		case "config_name":
			if !named {
				continue
			}
			if value.kind != jsonString {
				return path + value.compact() + ` is not of type "string"`
			}
			if value.text == "" {
				return path + `"" is shorter than 1 character`
			}
		case "instructions":
			if named {
				continue
			}
			if value.kind == jsonNull && forked {
				continue
			}
			if value.kind != jsonString {
				if forked {
					return path + value.compact() + ` is not of types "null", "string"`
				}
				return path + value.compact() + ` is not of type "string"`
			}
			if value.text == "" {
				return path + `"" is shorter than 1 character`
			}
		case "context":
			if !validContext(value) {
				return path + value.compact() + ` is not a valid context: use "fresh" or {"mode": "forked", ` +
					`"turns": <positive integer> or "all"}`
			}
		}
	}
	if named && instructions != nil {
		return "at /instructions: a child from `config_name` has that configuration's instructions: omit " +
			"`instructions`"
	}
	allowed := []string{"name", "message", "instructions", "context"}
	if named {
		allowed = []string{"name", "message", "config_name", "context"}
	}
	var unexpected []string
	for _, key := range root.keys {
		if !slices.Contains(allowed, key) && !slices.Contains(unexpected, key) {
			unexpected = append(unexpected, key)
		}
	}
	if len(unexpected) > 0 {
		return unexpectedFields(unexpected, allowed)
	}
	if !named && !forked && instructions == nil {
		return "at /instructions: a child without `config_name` needs `instructions` unless it is forked: it does " +
			"not get yours. Write instructions for the child's task"
	}
	return ""
}

// validContext reports whether a spawn's context is "fresh" or {"mode": "forked", "turns": <1..2^32-1> or "all"}.
func validContext(context *jsonNode) bool {
	if context.kind == jsonString {
		return context.text == "fresh"
	}
	if context.kind != jsonObject || context.get("mode").stringValue() != "forked" {
		return false
	}
	for _, key := range context.keys {
		if key != "mode" && key != "turns" {
			return false
		}
	}
	turns := context.get("turns")
	if turns == nil || turns.stringValue() == "all" {
		return true
	}
	return turns.kind == jsonNumber && isIntegral(turns.text) && compareNumbers(turns.text, "1") >= 0 &&
		compareNumbers(turns.text, "4294967295") <= 0
}

// sendMessage sends a message to another agent of the tree (Python local session manager send_command): a
// running agent reads it in its Turn; an idle one starts a Turn only when the sender may wake it, else the
// message waits for its next Turn.
func (l *loop) sendMessage(ctx context.Context, call ToolInvocation) ToolOutcome {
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
	sender := l.session
	target := resolveAgentPath(sender.path, input.AgentPath)
	if !messagePathAllowed(sender.path, target) {
		return ErrorOutcome(codePolicyRejected, "Messages must target another agent in this Session Tree")
	}
	recipient := sender.root().byPath(target)
	if recipient == nil {
		return ErrorOutcome(CodeSubagentNotFound, "The target is not another accessible agent in this Session Tree")
	}
	text := fill(subagentHeader, map[string]string{"kind": "message", "sender_agent_path": sender.path}) + "\n" +
		input.Message
	if t := recipient.activeTurn; t != nil && !t.ending {
		recipient.notify(sender.path, TextContent(text))
		return jsonOutcome(subagentSuccess)
	}
	if cause := l.idleRecipientCause(recipient); cause != "" {
		recipient.pendingMessages = append(recipient.pendingMessages, TextContent(text))
		return jsonOutcome(queuedMessage{Type: "queued", Reason: "The recipient is idle and " + cause +
			". It reads this message only when its next Turn starts. Do not wait for a reply."})
	}
	if t := recipient.activeTurn; t != nil {
		t.queued = append(t.queued, TextContent(text))
		return jsonOutcome(subagentSuccess)
	}
	rt.startTurn(recipient, TextContent(text), nil, "user", nil, "")
	return jsonOutcome(subagentSuccess)
}

// queuedMessage is send_message's result when the message waits for the recipient's next Turn, its members in
// Python's order.
type queuedMessage struct {
	Type   string `json:"type"`
	Reason string `json:"reason"`
}

// idleRecipientCause is why a message cannot start the idle recipient's Turn, or "" when it can: only a parent
// wakes its child, unless the tree's policy says idle children wait (Python _queued_reason).
func (l *loop) idleRecipientCause(recipient *session) string {
	sender := l.session.path
	switch {
	case isChildPath(recipient.path, sender):
		if l.config.SubagentPolicy.IdleMessageStarts == idleStartsNone {
			return "a parent's message does not start an idle child's Turn in this tree"
		}
		return ""
	case isChildPath(sender, recipient.path):
		return "a child's message does not start an idle parent's Turn in this tree"
	}
	return "only its parent, its direct children when this tree allows it, or the user for /root, can start its Turn"
}

// resolveAgentPath is an agent path relative to the caller made absolute.
func resolveAgentPath(caller, agentPath string) string {
	if strings.HasPrefix(agentPath, "/") {
		return agentPath
	}
	return caller + "/" + agentPath
}

// messagePathAllowed reports whether a message may target the path: another agent's path under /root, without
// empty, "." or ".." segments.
func messagePathAllowed(sender, target string) bool {
	parts := strings.Split(target, "/")
	if target == sender || len(parts) < 2 || parts[0] != "" || parts[1] != "root" {
		return false
	}
	for _, part := range parts[2:] {
		if part == "" || part == "." || part == ".." {
			return false
		}
	}
	return true
}

// byPath finds the agent at path in the session's subtree; the caller holds the lock.
func (s *session) byPath(path string) *session {
	if s.path == path {
		return s
	}
	for _, child := range s.children {
		if strings.HasPrefix(path, child.path) {
			if found := child.byPath(path); found != nil {
				return found
			}
		}
	}
	return nil
}

// interruptChild interrupts a direct child's current Turn, with the reason its Turn records.
func (l *loop) interruptChild(ctx context.Context, call ToolInvocation) ToolOutcome {
	var input struct {
		AgentPath string  `json:"agent_path"`
		Reason    *string `json:"reason"`
	}
	if err := json.Unmarshal(call.Arguments, &input); err != nil {
		return ErrorOutcome(CodeInvalidToolCall, err.Error())
	}
	rt := l.runtime
	rt.mu.Lock()
	var child *session
	parent, name := splitLast(resolveAgentPath(l.session.path, input.AgentPath))
	if parent == l.session.path && name != "" && name != "." && name != ".." {
		child = l.session.childByName(name)
	}
	if child == nil {
		rt.mu.Unlock()
		return ErrorOutcome(CodeSubagentNotFound, "No direct child at agent_path "+pyRepr(input.AgentPath)+
			"; interrupt reaches direct children only")
	}
	t := child.activeTurn
	if t == nil {
		rt.mu.Unlock()
		return ErrorOutcome(CodeSubagentNotRunning, "The child has no active Turn to interrupt")
	}
	reason := msgInterruptRequested
	if input.Reason != nil {
		reason = *input.Reason
	}
	t.interruptReason = reason
	t.cancel(errInterrupted)
	rt.mu.Unlock()
	<-t.done
	// The child's result enters the history before the interrupt's result completes (Python).
	rt.mu.Lock()
	l.addNotifications()
	rt.mu.Unlock()
	return jsonOutcome(subagentSuccess)
}

// pyRepr is a string as Python's repr writes it: single-quoted, or double-quoted when it holds a single quote and
// no double quote.
func pyRepr(s string) string {
	quote := "'"
	if strings.Contains(s, "'") && !strings.Contains(s, `"`) {
		quote = `"`
	}
	var b strings.Builder
	b.WriteString(quote)
	for _, r := range s {
		switch {
		case r == '\\':
			b.WriteString(`\\`)
		case string(r) == quote:
			b.WriteString(`\` + quote)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\x%02x`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteString(quote)
	return b.String()
}

// splitLast splits a path at its last "/" (Python str.rpartition).
func splitLast(path string) (string, string) {
	i := strings.LastIndex(path, "/")
	if i < 0 {
		return "", path
	}
	return path[:i], path[i+1:]
}

// childSummary is one child agents.list gives, its members in Python's order.
type childSummary struct {
	Name        string  `json:"name"`
	ConfigName  *string `json:"config_name"`
	Status      string  `json:"status"`
	PendingTurn bool    `json:"pending_turn"`
	Error       string  `json:"error,omitempty"`
}

// listChildren lists the direct children in creation order: name, configuration (null for a generic child),
// status and whether a turn of it runs.
func (l *loop) listChildren(ctx context.Context, call ToolInvocation) ToolOutcome {
	l.runtime.mu.Lock()
	defer l.runtime.mu.Unlock()
	children := []childSummary{}
	for _, child := range l.session.children {
		summary := childSummary{Name: child.name, Status: "idle"}
		if child.configName != "" {
			summary.ConfigName = &child.configName
		}
		if child.activeTurn != nil {
			summary.Status, summary.PendingTurn = "running", true
		} else if last := child.lastTurn(); last != nil && last.term != nil && last.term.Outcome == OutcomeFailed &&
			last.term.Error != nil {
			summary.Status = "failed"
			summary.Error = "Child Turn failed; Session remains reusable: " + last.term.Error.Message
		}
		children = append(children, summary)
	}
	return jsonOutcome(map[string]any{"agents": children})
}

// configSummary is one configuration agents.list_configs gives, its members in Python's order.
type configSummary struct {
	Name        string `json:"name"`
	Description string `json:"description"`
}

func (l *loop) listConfigs(ctx context.Context, call ToolInvocation) ToolOutcome {
	configs := []configSummary{}
	for _, spec := range l.config.Subagents {
		configs = append(configs, configSummary{Name: spec.Name, Description: spec.Description})
	}
	slices.SortFunc(configs, func(a, b configSummary) int { return strings.Compare(a.Name, b.Name) })
	return jsonOutcome(map[string]any{"configs": configs})
}

// waitForInput waits until input arrives for the model (a child's result or a steering message) or until
// timeout_ms ends (Python wait): the input reaches the model in its context, not in the result.
func (l *loop) waitForInput(ctx context.Context, call ToolInvocation) ToolOutcome {
	var input struct {
		TimeoutMs float64 `json:"timeout_ms"`
	}
	if err := json.Unmarshal(call.Arguments, &input); err != nil {
		return ErrorOutcome(CodeInvalidToolCall, err.Error())
	}
	timeout := int64(min(max(input.TimeoutMs, 1), maxWaitMillis))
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
		childStatus(child, t, text)
	s.notify(child.path, TextContent(note))
}

// notify gives the session another agent's input: it waits for the session's next model call (Python), so a
// running wait returns input_available, and its entry is added when the model reads it, after the call that
// waited. The caller holds the lock.
func (s *session) notify(sender string, content Content) {
	s.notifications = append(s.notifications, notification{path: sender, content: content})
	if active := s.activeTurn; active != nil && !active.ending {
		active.steered++
	}
	s.rt.broadcast()
}

// The stopped reasons of a child's result (harness native strings).
var stoppedReasons = map[string]string{
	StopIterationLimit:      "iteration limit reached before the agent finished",
	StopOutputLimit:         "output limit reached before the agent finished its reply",
	StopRepeatedToolFailure: "the same tool call failed repeatedly before the agent finished",
}

// childStatus is the body of a child's result note (Python agent result messages): completed with its output,
// stopped early, failed with its error, or cancelled with its reason.
func childStatus(child *session, t *turn, text string) string {
	term := t.term
	again := "To let it continue with its history, send a message to " + child.path + "."
	switch term.Outcome {
	case OutcomeCancelled:
		reason := msgInterruptRequested
		switch {
		case t.interruptReason != "":
			reason = t.interruptReason
		case term.Cause != nil && *term.Cause != CauseInterrupted:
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
