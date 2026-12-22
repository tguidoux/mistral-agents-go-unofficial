package harness

// TurnText is a turn's text (Python transport.results.turn_text): the text of its output, else its latest assistant
// text, else "" and false. entries are the turn's own entries, oldest first. A completed turn's text is its last
// reply's only: a turn whose last reply came after a tool step without text has none.
func TurnText(term *Termination, entries []Entry) (string, bool) {
	if term != nil && len(term.Output) > 0 && term.Outcome != OutcomeFailed {
		if text := term.Output.Text(); text != "" {
			return text, true
		}
	}
	if term != nil && term.Outcome == OutcomeCompleted && term.StopReason != nil {
		switch *term.StopReason {
		case StopSkipped, StopRejected, StopOutputLimit:
			return "", false
		}
	}
	completedTurn := term != nil && term.Outcome == OutcomeCompleted
	for i := len(entries) - 1; i >= 0; i-- {
		entry := entries[i]
		if completedTurn && (entry.Type == EntryToolCall || entry.Type == EntryToolResult) {
			return "", false
		}
		if entry.Type == EntryMessage && entry.Role == RoleAssistant {
			text := entry.Content.Text()
			if text != "" || completedTurn {
				return text, text != ""
			}
		}
	}
	return "", false
}

// TurnToolCalls are a turn's own tool call entries, in history order, without the calls that never ran.
func TurnToolCalls(entries []Entry) []Entry {
	cancelled := map[string]bool{}
	for _, entry := range entries {
		if entry.Type == EntryToolResult && entry.Error != nil && entry.Error.Code == CodeToolCallCancelled {
			cancelled[entry.ToolCallID] = true
		}
	}
	var calls []Entry
	for _, entry := range entries {
		if entry.Type == EntryToolCall && !cancelled[entry.ToolCallID] {
			calls = append(calls, entry)
		}
	}
	return calls
}
