package tests

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sort"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.temporal.io/sdk/temporal"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/worker"
)

// What Python 1.2.1's customer_metadata printed for the same inputs (oracle virtualenv).
const customerHeadersOracle = `[[{}, {"x-internal-capture-training-data-vibe": "true"}, {"x-internal-capture-training-data-vibe": "false"}], [{"x-internal-org-is-internal": "false", "x-internal-org-is-no-log": "true"}, {"x-internal-capture-training-data-vibe": "true"}, {"x-internal-capture-training-data-vibe": "false"}], [{"x-internal-capture-training-data-opt-in": "true", "x-internal-capture-training-data-opt-out": "false", "x-internal-org-is-internal": "true", "x-internal-org-is-labs-enabled": "false", "x-internal-org-is-observability-disabled": "true", "x-internal-org-is-no-log": "false"}, {"x-internal-capture-training-data-vibe": "true"}, {"x-internal-capture-training-data-vibe": "false"}], [{"x-internal-capture-training-data-opt-out": "true", "x-internal-org-is-no-log": "true"}, {"x-internal-capture-training-data-vibe": "false"}], {"x-internal-org-tier": "t3"}, {"x-internal-org-tier": "t5"}, {"x-internal-org-tier": "t3"}, {"x-internal-org-tier": "pending"}, {}, {}, {"a": "b"}, {}]`

func b(value bool) *bool { return &value }

func TestCustomerHeadersAndBandsMatchPython(t *testing.T) {
	var out []any
	for _, m := range []worker.CustomerMetadata{{}, {NoLog: b(true), Internal: b(false)},
		{CaptureTrainingDataOptIn: b(true), CaptureTrainingDataOptOut: b(false), Internal: b(true), IsLabsEnabled: b(false),
			IsObservabilityDisabled: b(true), NoLog: b(false)}} {
		out = append(out, []any{m.CustomerHeaders(), m.VibeTrainingHeader(false), m.VibeTrainingHeader(true)})
	}
	out = append(out, []any{worker.UnknownCustomer.CustomerHeaders(), worker.UnknownCustomer.VibeTrainingHeader(false)})
	for _, c := range []struct {
		headers map[string]string
		band    string
	}{{map[string]string{}, "t3"}, {map[string]string{"x-internal-org-tier": "t5"}, "t3"},
		{map[string]string{"x-internal-org-tier": "t1"}, "t3"}, {map[string]string{"x-internal-org-tier": "pending"}, "t7"},
		{map[string]string{}, "godmode"}, {map[string]string{}, ""}, {map[string]string{"a": "b"}, "pending"},
		{map[string]string{}, "free"}} {
		out = append(out, worker.WithHigherBand(c.headers, c.band))
	}
	got, err := json.Marshal(out)
	require.NoError(t, err)
	assert.JSONEq(t, customerHeadersOracle, string(got))
}

// What Python 1.2.1's fetch_customer_completion_headers did against the same fake identity service: its answer, and
// the paths it read with their x-internal-service header (oracle virtualenv, .scratch/albe_oracle.py).
const albeOracle = `[["missing_no_user", "ok", {}, [["/internal/customer-metadata/c1", "agents-worker"]]], ["missing_with_user", "ok", {"x-internal-capture-training-data-vibe": "true"}, [["/internal/customer-metadata/c1", "agents-worker"], ["/internal/customer-user-metadata/c1/u1", "agents-worker"]]], ["full", "ok", {"x-internal-org-is-internal": "false", "x-internal-org-is-no-log": "true", "x-internal-capture-training-data-vibe": "false", "x-internal-org-tier": "t3"}, [["/internal/customer-metadata/c1", "agents-worker"], ["/internal/customer-user-metadata/c1/u1", "agents-worker"]]], ["unknown_tier", "ok", {}, [["/internal/customer-metadata/c1", "agents-worker"]]], ["no_tier_user_404", "ok", {"x-internal-capture-training-data-vibe": "false"}, [["/internal/customer-metadata/c1", "agents-worker"], ["/internal/customer-user-metadata/c1/u1", "agents-worker"]]], ["client_error", "non_retryable", null, [["/internal/customer-metadata/c1", "agents-worker"]]], ["server_error", "raised", null, [["/internal/customer-metadata/c1", "agents-worker"], ["/internal/customer-metadata/c1", "agents-worker"], ["/internal/customer-metadata/c1", "agents-worker"]]], ["rate_limited", "raised", null, [["/internal/customer-metadata/c1", "agents-worker"], ["/internal/customer-metadata/c1", "agents-worker"], ["/internal/customer-metadata/c1", "agents-worker"]]], ["user_fails", "ok", {"x-internal-capture-training-data-vibe": "false", "x-internal-org-tier": "free"}, [["/internal/customer-metadata/c1", "agents-worker"], ["/internal/customer-user-metadata/c1/u1", "agents-worker"]]], ["bad_no_log", "non_retryable", null, [["/internal/customer-metadata/c1", "agents-worker"]]], ["lax_bool", "ok", {"x-internal-org-is-internal": "true"}, [["/internal/customer-metadata/c1", "agents-worker"]]]]`

type albeAnswer struct {
	status int
	body   any
}

func TestFetchCustomerCompletionHeadersMatchesPython(t *testing.T) {
	const c, u = "/internal/customer-metadata/c1", "/internal/customer-user-metadata/c1/u1"
	cases := []struct {
		name    string
		answers map[string]albeAnswer
		user    string
	}{
		{"missing_no_user", nil, ""},
		{"missing_with_user", nil, "u1"},
		{"full", map[string]albeAnswer{c: {200, map[string]any{"no_log": true, "tier": "t3", "capture_training_data_vibe": true,
			"internal": false, "extra": 1}}, u: {200, map[string]any{"capture_training_data_vibe": false}}}, "u1"},
		{"unknown_tier", map[string]albeAnswer{c: {200, map[string]any{"tier": "t99"}}}, ""},
		{"no_tier_user_404", map[string]albeAnswer{c: {200, map[string]any{"capture_training_data_vibe": false}}}, "u1"},
		{"client_error", map[string]albeAnswer{c: {400, map[string]any{"detail": "x"}}}, ""},
		{"server_error", map[string]albeAnswer{c: {500, map[string]any{"detail": "x"}}}, ""},
		{"rate_limited", map[string]albeAnswer{c: {429, map[string]any{}}}, ""},
		{"user_fails", map[string]albeAnswer{c: {200, map[string]any{"tier": "free"}}, u: {500, map[string]any{}}}, "u1"},
		{"bad_no_log", map[string]albeAnswer{c: {200, map[string]any{"no_log": "yes"}}}, ""},
		{"lax_bool", map[string]albeAnswer{c: {200, map[string]any{"internal": "true", "no_log": nil}}}, ""},
	}
	var out []any
	for _, tc := range cases {
		var mu sync.Mutex
		var seen [][]string
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			seen = append(seen, []string{r.URL.Path, r.Header.Get("x-internal-service")})
			mu.Unlock()
			answer, ok := tc.answers[r.URL.Path]
			if !ok {
				answer = albeAnswer{status: 404}
			}
			w.Header().Set("content-type", "application/json")
			w.WriteHeader(answer.status)
			if answer.body != nil {
				_ = json.NewEncoder(w).Encode(answer.body)
			}
		}))
		settings := worker.AlbeSettings{APIURL: server.URL + "/", InternalServiceName: "agents-worker"}
		headers, err := worker.ReadCustomerCompletionHeaders(context.Background(), settings, "c1", tc.user)
		server.Close()
		sort.Slice(seen, func(i, j int) bool { return seen[i][0] < seen[j][0] })
		var app *temporal.ApplicationError
		switch {
		case err == nil:
			out = append(out, []any{tc.name, "ok", headers, seen})
		case errors.As(err, &app) && app.NonRetryable():
			out = append(out, []any{tc.name, "non_retryable", nil, seen})
		default:
			out = append(out, []any{tc.name, "raised", nil, seen})
		}
	}
	got, err := json.Marshal(out)
	require.NoError(t, err)
	assert.JSONEq(t, albeOracle, string(got))
}

func TestFetchRefusesAWorkerWithoutAServiceName(t *testing.T) {
	_, err := worker.FetchCustomerCompletionHeaders(context.Background(), worker.AlbeSettings{APIURL: "http://x"}, "c", "")
	require.Error(t, err)
	assert.Equal(t, worker.AlbeInternalServiceNameMissing, err.Error())
}

func TestCompletionHeadersReaderTakesAFreshPrefetchOnce(t *testing.T) {
	var mu sync.Mutex
	reads := 0
	reader := &worker.CompletionHeadersReader{Read: func(context.Context, string, string) (map[string]string, error) {
		mu.Lock()
		defer mu.Unlock()
		reads++
		return map[string]string{"n": string(rune('0' + reads))}, nil
	}}
	reader.Prefetch("c", "u")
	first, err := reader.Headers(context.Background(), "c", "u")
	require.NoError(t, err)
	assert.Equal(t, "1", first["n"], "the first call takes the prefetched read")
	second, err := reader.Headers(context.Background(), "c", "u")
	require.NoError(t, err)
	assert.Equal(t, "2", second["n"], "no read serves two calls")
	reader.Prefetch("c", "u")
	other, err := reader.Headers(context.Background(), "c", "other-user")
	require.NoError(t, err)
	assert.NotEqual(t, "", other["n"], "another user reads afresh")
}
