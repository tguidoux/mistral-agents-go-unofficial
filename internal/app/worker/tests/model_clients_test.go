package tests

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/worker"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/sessionworkflow"
)

// What Python 1.2.1's SessionCompletionIdentity.for_caller and completion_gateway_server_url gave for the same
// inputs (oracle virtualenv).
const modelClientsOracle = `[{"headers": {"x-internal-key-scope": "vibe", "x-internal-org-tier": "free", "x-consumer-custom-id": "11111111-1111-1111-1111-111111111111", "x-organization-id": "22222222-2222-2222-2222-222222222222", "x-workspace-id": "33333333-3333-3333-3333-333333333333", "x-user-id": "44444444-4444-4444-4444-444444444444", "x-internal-correlation-id": "corr-1", "x-c": "1"}, "customer_id": "11111111-1111-1111-1111-111111111111", "vibe_training_user": "44444444-4444-4444-4444-444444444444"}, {"headers": {"x-internal-key-scope": "vibe", "x-internal-org-tier": "free", "x-consumer-custom-id": "11111111-1111-1111-1111-111111111111", "x-organization-id": "22222222-2222-2222-2222-222222222222", "x-workspace-id": "33333333-3333-3333-3333-333333333333", "x-user-id": "44444444-4444-4444-4444-444444444444"}, "customer_id": "11111111-1111-1111-1111-111111111111", "vibe_training_user": null}, {"headers": {"x-internal-key-scope": "vibe", "x-internal-org-tier": "t2", "x-consumer-custom-id": "11111111-1111-1111-1111-111111111111", "x-organization-id": "22222222-2222-2222-2222-222222222222", "x-workspace-id": "33333333-3333-3333-3333-333333333333"}, "customer_id": "11111111-1111-1111-1111-111111111111", "vibe_training_user": null}, ["https://api.mistral.ai", "http://gw:8080", "gateway", null, "https://x.y"]]`

func TestCompletionIdentityMatchesPython(t *testing.T) {
	withUser := sessionworkflow.Principal{CustomerID: "11111111-1111-1111-1111-111111111111",
		OrganizationID: "22222222-2222-2222-2222-222222222222", WorkspaceID: "33333333-3333-3333-3333-333333333333",
		UserID: "44444444-4444-4444-4444-444444444444"}
	noUser := withUser
	noUser.UserID = ""
	var out []any
	for _, identity := range []*worker.SessionCompletionIdentity{
		worker.CompletionIdentityForCaller(withUser, true, "corr-1", map[string]string{"x-c": "1"}),
		worker.CompletionIdentityForCaller(withUser, false, "unknown", nil),
		worker.CompletionIdentityForCaller(noUser, true, "", map[string]string{"x-internal-org-tier": "t2"}),
	} {
		out = append(out, identity)
	}
	var urls []any
	for _, base := range []string{"https://api.mistral.ai/v1", "http://gw:8080/a/b?x=1", "gateway", "", "https://x.y/"} {
		if server := worker.CompletionGatewayServerURL(base); server != "" {
			urls = append(urls, server)
		} else {
			urls = append(urls, nil)
		}
	}
	out = append(out, urls)
	got, err := json.Marshal(out)
	require.NoError(t, err)
	assert.JSONEq(t, modelClientsOracle, string(got))
}

func TestCompletionIdentityCallHeadersReadTheCustomersFlagsEachCall(t *testing.T) {
	identity := worker.CompletionIdentityForCaller(sessionworkflow.Principal{CustomerID: "c", UserID: "u"}, true, "", nil)
	var asked []string
	identity.WithReader(&worker.CompletionHeadersReader{Read: func(_ context.Context, customer, user string) (map[string]string, error) {
		asked = append(asked, customer+"/"+user)
		return map[string]string{"x-internal-org-is-no-log": "true", "x-internal-org-tier": "t4"}, nil
	}})
	headers, err := identity.CallHeaders(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "true", headers.Get("x-internal-org-is-no-log"))
	assert.Equal(t, "t4", headers.Get("x-internal-org-tier"), "the customer's band replaces the lowest one")
	_, err = identity.CallHeaders(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"c/u", "c/u"}, asked)
	encoded, err := json.Marshal(identity)
	require.NoError(t, err)
	var decoded worker.SessionCompletionIdentity
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	assert.Equal(t, identity.Headers, decoded.Headers)
}

func TestUsesIdentityHeadersReadsEitherName(t *testing.T) {
	env := func(values map[string]string) func(string) string { return func(k string) string { return values[k] } }
	assert.False(t, worker.UsesIdentityHeaders(env(nil)))
	assert.True(t, worker.UsesIdentityHeaders(env(map[string]string{"MISTRAL_USE_IDENTITY_HEADERS": "true"})))
	assert.False(t, worker.UsesIdentityHeaders(env(map[string]string{"AGENTS_SDK_USE_IDENTITY_HEADERS": "0",
		"MISTRAL_USE_IDENTITY_HEADERS": "true"})))
}
