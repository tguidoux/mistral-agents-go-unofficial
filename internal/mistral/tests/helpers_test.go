package mistral_test

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/mistral"
)

// newTestClient starts handler and returns a client pointed at it with fast retries.
func newTestClient(t *testing.T, handler http.HandlerFunc, opts ...mistral.Option) *mistral.Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	policy := mistral.DefaultRetryPolicy()
	policy.InitialBackoff = time.Millisecond
	policy.MaxBackoff = 5 * time.Millisecond
	base := []mistral.Option{
		mistral.WithServerURL(server.URL),
		mistral.WithAPIKey("test-key"),
		mistral.WithRetryPolicy(policy),
	}
	client, err := mistral.New(append(base, opts...)...)
	require.NoError(t, err)
	return client
}
