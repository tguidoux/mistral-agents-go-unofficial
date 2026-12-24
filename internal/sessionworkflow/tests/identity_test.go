package tests

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

func TestCompletionAttributionNamesTheSessionAndItsCaller(t *testing.T) {
	principal := &sessionworkflow.Principal{CustomerID: "c1", OrganizationID: "o1", WorkspaceID: "w1", UserID: "u1"}
	attribution := sessionworkflow.CompletionAttributionOf("s1", principal, "p1", "r1", "a1", "app1", "corr-1")
	// The gateway's usage event joins on the session ids only.
	assert.Equal(t, map[string]string{"session_id": "s1", "parent_session_id": "p1"}, attribution.Metadata)
	attrs := attribution.ObservationAttributes
	assert.Equal(t, "s1", attrs["session_id"])
	assert.Equal(t, "c1", attrs["customer_id"])
	assert.Equal(t, "o1", attrs["organization_id"])
	assert.Equal(t, "w1", attrs["workspace_id"])
	assert.Equal(t, "u1", attrs["user_id"])
	assert.Equal(t, "r1", attrs["root_session_id"])
	assert.Equal(t, "a1", attrs["agent_id"])
	assert.Equal(t, "app1", attrs["application_id"])
	assert.Equal(t, "corr-1", attrs["correlation_id"])
}

func TestCompletionAttributionOfALocalSessionHasNoCaller(t *testing.T) {
	attribution := sessionworkflow.CompletionAttributionOf("s1", nil, "", "", "", "", "unknown")
	assert.Equal(t, map[string]string{"session_id": "s1"}, attribution.Metadata)
	assert.Equal(t, map[string]string{"session_id": "s1"}, attribution.ObservationAttributes,
		"an unknown correlation id is left out")
}

func TestKnownCorrelationID(t *testing.T) {
	assert.Equal(t, "", sessionworkflow.KnownCorrelationID("unknown"))
	assert.Equal(t, "abc", sessionworkflow.KnownCorrelationID("abc"))
	assert.Equal(t, "", sessionworkflow.KnownCorrelationID(""))
}
