package github

import (
	"regexp"
	"strings"
)

// The mark an agent ends what it writes on GitHub with, so that its own writing does not come back to it
// (Python marker.py). GitHub sends a webhook for everything written on a repository, the agent's own comments
// included, and nothing in it says which account is the agent's: the agent comments as the user whose GitHub
// connector it uses. So the agent ends each comment, review and description it writes with a hidden mark, an HTML
// comment with its name that GitHub does not show, and the built-ins drop the events that carry it.

var unsafeName = regexp.MustCompile(`[^A-Za-z0-9_.-]+`)

// AgentMarker is the hidden mark the agent named agentName ends what it writes on GitHub with (Python
// agent_marker). The built-in GitHub inbounds drop a comment or a review that contains it, and a pull request or an
// issue opened with it in its description. Each agent has its own: an agent still receives what other agents write.
func AgentMarker(agentName string) string {
	return "<!-- mistral-agent:" + unsafeName.ReplaceAllString(agentName, "-") + " -->"
}

// MarkerInstruction is the instruction that tells the agent named agentName to end what it writes on GitHub with
// its mark (Python marker_instruction). Every session of an agent that declares a GitHub built-in starts with it,
// among the agent's keyed instructions, and the built-ins' default handlers repeat it in each prompt they send.
func MarkerInstruction(agentName string) string {
	return "End every comment and review you write on GitHub, and the description of every pull request or issue you" +
		" open, with this hidden mark, on a line of its own, so that what you write does not come back to you as a" +
		" new event. Never add it to text someone else wrote.\n" + AgentMarker(agentName)
}

// NotMarked is the jmespath condition that an event carries no marker: in a comment's or a review's body, or in the
// description of a pull request or an issue being opened, reopened or marked as ready for review (Python
// not_marked). Only on those actions for a pull request or an issue: the later events of one the agent opened, such
// as a push or a merge, still reach it.
func NotMarked(marker string) string {
	text := "((comment || review).body" +
		" || (contains(['opened', 'reopened', 'ready_for_review'], action) && (pull_request || issue).body) || '')"
	return "!contains(" + text + ", '" + marker + "')"
}

// marked reports whether text carries the marker, as the jmespath condition does.
func marked(text, marker string) bool { return strings.Contains(text, marker) }
