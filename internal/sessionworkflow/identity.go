// Package sessionworkflow ports the wire types the Agents SDK Workflow and the remote transport share (Python
// mistralai.vibe_agents.session_workflow): the caller identity, the correlation ids, the private annotations
// and the completion attribution of a Session's model calls.
package sessionworkflow

import (
	"regexp"
)

// Principal is the Workflow caller identity (Python Principal): the attested caller of a Session. A Session
// that runs for no user, or a local one, has none. UserID is optional: some workspace-level workflows are not
// tied to a user, such as scheduled or system-triggered runs.
type Principal struct {
	CustomerID     string
	OrganizationID string
	WorkspaceID    string
	UserID         string
}

// The private metadata shared by the Agents SDK Workflow and the remote transport (Python annotation_keys).
const (
	// HarnessTurnIDAnnotation names the Harness Turn an entry or a command belongs to.
	HarnessTurnIDAnnotation = "x-mistral-harness-turn-id"
	// HarnessToolKindAnnotation names where a tool comes from.
	HarnessToolKindAnnotation = "x-mistral-harness-tool-kind"
	// HarnessCommandOutcomeState is the state of a command's outcome.
	HarnessCommandOutcomeState = "x-mistral-harness-command-outcome"
)

// unknownCorrelationID is the value a caller sends when it knows no correlation id.
const unknownCorrelationID = "unknown"

// KnownCorrelationID is correlationID, or "" for the "unknown" placeholder (Python known_correlation_id).
func KnownCorrelationID(correlationID string) string {
	if correlationID == unknownCorrelationID {
		return ""
	}
	return correlationID
}

// correlationIDPattern is the shape of a correlation id the gateway accepts.
var correlationIDPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{1,128}$`)
