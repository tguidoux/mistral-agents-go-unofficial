package harness

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"strings"
)

// Sources are the capability sources of a configuration that the session reaches at run time (Python the harness's
// capability plugins: MCP servers, Mistral connectors and skills). The SDK builds them from the agent's mcps,
// connectors and skills; the loop asks them, at the start of each turn, what changed, and reads their tools each
// time it lists the tools.
type Sources interface {
	// Prepare lists the session's sources again where needed, at the start of a turn (Python the materialization a
	// session runs at its start, and again for the failed sources on each user message). An error fails the turn.
	Prepare(ctx context.Context, sessionID string) (SourcesUpdate, error)
	// Tools are the session's source tools placed with the agent's own tools: MCP and connector tools.
	Tools(sessionID string) []*ToolSpec
	// TrailingTools are the session's source tools placed after every other tool: request_sign_in,
	// list_unauthenticated_sources and skill.
	TrailingTools(sessionID string) []*ToolSpec
	// Prompt is what the sources add to the session's system prompt.
	Prompt(sessionID string) SourcesPrompt
}

// SourcesUpdate is what a turn start tells the session about its sources.
type SourcesUpdate struct {
	// AtStart marks the session's first preparation: its notices name no turn (Python the start's notices).
	AtStart bool
	// Notices are the notices to publish for the user.
	Notices []SourceNotice
	// Context are the context messages the model reads with the turn's user message.
	Context []SourceContext
}

// SourceNotice is a notice about a source the session cannot use (Python CapabilitySourceNotice).
type SourceNotice struct {
	Message string
	// Details names the source: {"source_id": ..., "reason": ...} or a connector's status.
	Details map[string]any
}

// SourceContext is a context message about one source.
type SourceContext struct {
	SourceID string
	Text     string
}

// SourcesPrompt is what the sources add to the system prompt: the skills.
type SourcesPrompt struct {
	// Lead replaces the discovery lead that opens the system prompt.
	Lead string
	// Section is a section placed before the current time section.
	Section string
	// AfterInstructions follows the agent's instructions.
	AfterInstructions string
}

// SignInOpener opens a sign-in callback for a tool call and waits for its answer; false when nobody answered:
// timedOut tells a timeout from a turn that ended.
type SignInOpener func(ctx context.Context, requests []SignInRequest) (answer CallbackAnswer, ok bool, timedOut bool)

// sourceContextKind is the kind of the context entries the sources add.
const sourceContextKind = "capability_source"

// prepareSources publishes what the sources report at the start of a turn; it returns the turn's termination when
// the sources fail it.
func (l *loop) prepareSources(ctx context.Context) *Termination {
	sources := l.config.Sources
	if sources == nil {
		return nil
	}
	update, err := sources.Prepare(ctx, l.session.id)
	if err != nil {
		if ctx.Err() != nil {
			return interrupted(ctx)
		}
		return failed(CodeToolFailed, err.Error(), false)
	}
	l.lock()
	defer l.unlock()
	turnID := l.turn.idPtr()
	noticeTurn := turnID
	if update.AtStart {
		noticeTurn = nil
	}
	for _, notice := range update.Notices {
		l.session.emit(noticeTurn, EventNotice, map[string]any{"message": notice.Message, "level": "warning",
			"source": nil, "details": notice.Details})
	}
	// The sources' context comes before the turn's input, which the turn's start already added (Python prepares the
	// sources before it adds the user message).
	at := l.turnStart()
	for _, context := range update.Context {
		source := context.SourceID
		entry := Entry{ID: l.runtime.idFunc(), TurnID: turnID, Type: EntryMessage, Role: RoleContext,
			Kind: sourceContextKind, Source: &source, Content: TextContent(context.Text)}
		l.session.entries = slices.Insert(l.session.entries, at, entry)
		at++
		l.session.emit(entry.TurnID, EventEntryAdded, map[string]any{"entry": entry})
		l.session.emit(entry.TurnID, EventEntryCompleted, map[string]any{"entry": entry})
	}
	return nil
}

// turnStart is the index of the turn's first entry, or the end of the history; the caller holds the lock.
func (l *loop) turnStart() int {
	for i, entry := range l.session.entries {
		if entry.TurnID != nil && *entry.TurnID == l.turn.id {
			return i
		}
	}
	return len(l.session.entries)
}

// configTools are the agent's own tools, then the tools its sources give the session.
func (l *loop) configTools() []*ToolSpec {
	if l.config.Sources == nil {
		return l.config.Tools
	}
	return append(append([]*ToolSpec(nil), l.config.Tools...), l.config.Sources.Tools(l.session.id)...)
}

// trailingSourceTools are the source tools listed after every other tool.
func (l *loop) trailingSourceTools() []*ToolSpec {
	if l.config.Sources == nil {
		return nil
	}
	return l.config.Sources.TrailingTools(l.session.id)
}

// signInOpener opens the sign-ins of one tool call.
func (l *loop) signInOpener(toolCallID string) SignInOpener {
	return func(ctx context.Context, requests []SignInRequest) (CallbackAnswer, bool, bool) {
		answer, ok := l.openCallback(ctx, Callback{Kind: CallbackSignIn, Requests: requests}, toolCallID)
		return answer, ok, !ok && ctx.Err() == nil
	}
}

// The system prompt's markers the sources' additions are placed against.
const (
	sourcesDiscoveryLead = "Discover additional tools with `search_tool_functions`, and call them using `run_typescript`."
	currentTimeHeading   = "## Current time"
	toolGroupsHeading    = "### Searchable connector groups"
	directToolsHeading   = "Here are tools that are NOT available in `run_typescript`"
)

// withSourcesPrompt places what the sources add in the system prompt: the lead first, the section before the
// current time section, and the rest after the agent's instructions, before the searchable groups.
func (l *loop) withSourcesPrompt(system string) string {
	if l.config.Sources == nil {
		return system
	}
	prompt := l.config.Sources.Prompt(l.session.id)
	if prompt.Lead != "" {
		if strings.HasPrefix(system, sourcesDiscoveryLead) {
			system = prompt.Lead + strings.TrimPrefix(system, sourcesDiscoveryLead)
		} else {
			system = prompt.Lead + "\n\n" + system
		}
	}
	if prompt.Section != "" {
		system = insertBefore(system, prompt.Section, currentTimeHeading)
	}
	if prompt.AfterInstructions != "" {
		system = insertBefore(system, prompt.AfterInstructions, toolGroupsHeading, directToolsHeading)
	}
	return system
}

// insertBefore inserts part as its own paragraph before the first marker found, or at the end.
func insertBefore(system, part string, markers ...string) string {
	for _, marker := range markers {
		if i := strings.Index(system, "\n\n"+marker); i >= 0 {
			return system[:i] + "\n\n" + part + system[i:]
		}
	}
	return system + "\n\n" + part
}

// contextEndTag matches the "</" of a closing context tag, which a context note escapes (Python
// _escape_context_end_tag).
var contextEndTag = regexp.MustCompile(`(?i)</(context)`)

// SourceToolResult is the result of a source tool that the model reads as text and a program reads as value.
func SourceToolResult(text string, value any) ToolOutcome {
	outcome := ToolOutcome{Content: TextContent(text)}
	if value != nil {
		if encoded, err := json.Marshal(value); err == nil {
			outcome.StructuredContent = encoded
		}
	}
	return outcome
}
