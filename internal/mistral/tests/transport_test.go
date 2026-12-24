package mistral_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/mistral"
)

func TestRetriesOn429And503HonouringRetryAfter(t *testing.T) {
	var calls atomic.Int32
	var gaps []time.Duration
	last := time.Now()
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		now := time.Now()
		gaps = append(gaps, now.Sub(last))
		last = now
		switch calls.Add(1) {
		case 1:
			w.Header().Set("Retry-After", "0.05")
			w.WriteHeader(http.StatusTooManyRequests)
		case 2:
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			fmt.Fprint(w, `{"object":"list","data":[{"id":"m1","capabilities":{"completion_chat":true}}]}`)
		}
	})
	list, err := client.ListModels(context.Background())
	require.NoError(t, err)
	assert.Equal(t, int32(3), calls.Load())
	assert.GreaterOrEqual(t, gaps[1], 50*time.Millisecond)
	assert.Equal(t, "m1", list.Data[0].ID)
	assert.Equal(t, 32768, list.Data[0].ContextWindow())
}

func TestGivesUpAfterMaxAttempts(t *testing.T) {
	var calls atomic.Int32
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	})
	_, err := client.ListModels(context.Background())
	var serverErr *mistral.InternalServerError
	require.ErrorAs(t, err, &serverErr)
	assert.Equal(t, int32(5), calls.Load())
}

func TestNoRetryOn400(t *testing.T) {
	var calls atomic.Int32
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"message":"bad model"}`)
	})
	_, err := client.Complete(context.Background(), mistral.ChatCompletionRequest{Model: "nope"})
	var badRequest *mistral.BadRequestError
	require.ErrorAs(t, err, &badRequest)
	assert.Equal(t, "bad model", badRequest.Message)
	assert.Equal(t, int32(1), calls.Load())
}

func TestErrorTypeMapping(t *testing.T) {
	cases := []struct {
		status int
		check  func(t *testing.T, err error)
	}{
		{http.StatusUnauthorized, func(t *testing.T, err error) {
			var target *mistral.AuthenticationError
			assert.ErrorAs(t, err, &target)
		}},
		{http.StatusForbidden, func(t *testing.T, err error) {
			var target *mistral.PermissionDeniedError
			assert.ErrorAs(t, err, &target)
		}},
		{http.StatusNotFound, func(t *testing.T, err error) {
			var target *mistral.NotFoundError
			assert.ErrorAs(t, err, &target)
		}},
		{http.StatusUnprocessableEntity, func(t *testing.T, err error) {
			var target *mistral.UnprocessableEntityError
			assert.ErrorAs(t, err, &target)
		}},
		{http.StatusTooManyRequests, func(t *testing.T, err error) {
			var target *mistral.RateLimitError
			require.ErrorAs(t, err, &target)
			assert.Equal(t, 7*time.Second, target.RetryAfter)
		}},
		{http.StatusInternalServerError, func(t *testing.T, err error) {
			var target *mistral.InternalServerError
			assert.ErrorAs(t, err, &target)
		}},
		{http.StatusConflict, func(t *testing.T, err error) {
			var target *mistral.APIStatusError
			require.ErrorAs(t, err, &target)
			assert.Equal(t, "already exists", target.Message)
		}},
	}
	for _, tc := range cases {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Retry-After", "7")
				w.Header().Set("X-Request-Id", "req-1")
				w.WriteHeader(tc.status)
				fmt.Fprint(w, `{"detail":"already exists"}`)
			}, mistral.WithMaxAttempts(1))
			_, err := client.RetrieveModel(context.Background(), "m")
			require.Error(t, err)
			tc.check(t, err)
			var status *mistral.APIStatusError
			require.ErrorAs(t, err, &status)
			assert.Equal(t, tc.status, status.StatusCode)
			assert.Equal(t, "req-1", status.Header.Get("X-Request-Id"))
			assert.JSONEq(t, `{"detail":"already exists"}`, string(status.Body))
		})
	}
}

func TestConnectionErrorIsRetriedThenReported(t *testing.T) {
	client, err := mistral.New(
		mistral.WithServerURL("http://127.0.0.1:1"),
		mistral.WithAPIKey("k"),
		mistral.WithRetryPolicy(mistral.RetryPolicy{MaxAttempts: 2, InitialBackoff: time.Millisecond, RetryConnectionErrors: true}),
	)
	require.NoError(t, err)
	_, err = client.ListModels(context.Background())
	var connErr *mistral.APIConnectionError
	require.ErrorAs(t, err, &connErr)
}

func TestAttemptTimeoutIsAPITimeoutError(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}, mistral.WithTimeout(20*time.Millisecond), mistral.WithMaxAttempts(1))
	_, err := client.ListModels(context.Background())
	var timeoutErr *mistral.APITimeoutError
	require.ErrorAs(t, err, &timeoutErr)
}

func TestContextCancellationStopsRetries(t *testing.T) {
	var calls atomic.Int32
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "30")
		w.WriteHeader(http.StatusTooManyRequests)
	})
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := client.ListModels(ctx)
	require.Error(t, err)
	assert.Less(t, time.Since(start), 5*time.Second)
	assert.Equal(t, int32(1), calls.Load())
	assert.True(t, errors.Is(err, context.DeadlineExceeded))
}

func TestCanceledContextIsReturned(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Error("no request expected")
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := client.ListModels(ctx)
	assert.ErrorIs(t, err, context.Canceled)
}

func TestDoWithQueryAndRawOutput(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v1/datalake/events", r.URL.Path)
		assert.Equal(t, []string{"a", "b"}, r.URL.Query()["x"])
		assert.Equal(t, "v", r.Header.Get("X-Extra"))
		fmt.Fprint(w, `raw`)
	})
	var out []byte
	err := client.Do(context.Background(), http.MethodPost, "/v1/datalake/events", map[string]int{"n": 1}, &out,
		mistral.WithQuery("x", "a"), mistral.WithQuery("x", "b"), mistral.WithRequestHeader("X-Extra", "v"))
	require.NoError(t, err)
	assert.Equal(t, "raw", string(out))
}

func TestDefaultsFromEnvironment(t *testing.T) {
	t.Setenv("MISTRAL_API_KEY", "env-key")
	t.Setenv("MISTRAL_API_URL", "")
	t.Setenv("MISTRAL_SERVER_URL", "https://example.test/v1/")
	client, err := mistral.New()
	require.NoError(t, err)
	assert.Equal(t, "https://example.test", client.ServerURL())
	key, err := client.APIKey(context.Background())
	require.NoError(t, err)
	assert.Equal(t, "env-key", key)

	t.Setenv("MISTRAL_SERVER_URL", "")
	client, err = mistral.New(mistral.WithAPIKey(""))
	require.NoError(t, err)
	assert.Equal(t, mistral.DefaultServerURL, client.ServerURL())
}

func TestEmptyAPIKeySendsNoAuthorization(t *testing.T) {
	client := newTestClient(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Get("Authorization"))
		assert.Equal(t, "gw", r.Header.Get("X-Identity"))
		fmt.Fprint(w, `{"data":[]}`)
	}, mistral.WithAPIKey(""), mistral.WithHeaders(http.Header{"X-Identity": {"gw"}}))
	_, err := client.ListModels(context.Background())
	require.NoError(t, err)
}
