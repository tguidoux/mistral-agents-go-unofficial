package sessionworkflow

// CompletionAttribution is who a Session's model calls are made for (Python CompletionAttribution): the
// metadata a completion request carries, so the Mistral API attributes the call's tokens to its Session, and
// the ObservationContext attributes a worker's completion activity travels with. Every value is a short
// string.
type CompletionAttribution struct {
	// Metadata holds the keys the gateway's usage event joins on: session_id and parent_session_id.
	Metadata map[string]string
	// ObservationAttributes are the Harness ObservationContext's attributes.
	ObservationAttributes map[string]string
}

// completionMetadataKeys are the keys the gateway stores as metadata.* on its usage event.
var completionMetadataKeys = []string{"session_id", "parent_session_id"}

// CompletionAttributionOf builds the attribution of a Session's model calls (Python completion_attribution).
// principal is the attested caller; nil for a Session that runs for no user, or a local one.
func CompletionAttributionOf(sessionID string, principal *Principal, parentSessionID, rootSessionID, agentID,
	applicationID, correlationID string) CompletionAttribution {
	attributes := map[string]string{"session_id": sessionID}
	if principal != nil {
		attributes["customer_id"] = principal.CustomerID
		attributes["organization_id"] = principal.OrganizationID
		attributes["workspace_id"] = principal.WorkspaceID
	}
	optional := map[string]string{
		"parent_session_id": parentSessionID,
		"root_session_id":   rootSessionID,
		"agent_id":          agentID,
		"application_id":    applicationID,
		"correlation_id":    KnownCorrelationID(correlationID),
	}
	if principal != nil {
		optional["user_id"] = principal.UserID
	}
	for key, value := range optional {
		if value != "" {
			attributes[key] = value
		}
	}
	metadata := map[string]string{}
	for _, key := range completionMetadataKeys {
		if value, ok := attributes[key]; ok {
			metadata[key] = value
		}
	}
	return CompletionAttribution{Metadata: metadata, ObservationAttributes: attributes}
}
