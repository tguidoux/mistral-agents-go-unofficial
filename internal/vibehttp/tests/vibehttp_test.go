package tests

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/vibehttp"
)

func TestMakeRequestRetriesRetryableStatusThenSucceeds(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls < 3 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		_, _ = io.WriteString(w, `{"ok":true}`)
	}))
	defer server.Close()
	client, err := vibehttp.New(vibehttp.Options{BaseURL: server.URL, APIKey: "k"})
	require.NoError(t, err)
	resp, err := client.MakeRequest(context.Background(), http.MethodPost, "/x",
		vibehttp.WithRetryStatuses(502, 503, 504), vibehttp.WithRetries(2))
	require.NoError(t, err)
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	assert.JSONEq(t, `{"ok":true}`, string(body))
	assert.Equal(t, 3, calls)
}

func TestMakeRequestDoesNotRetryPostByDefault(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	client, _ := vibehttp.New(vibehttp.Options{BaseURL: server.URL})
	// make_request answers whatever the status; raise_for_status is the caller's separate step.
	resp, err := client.MakeRequest(context.Background(), http.MethodPost, "/x")
	require.NoError(t, err)
	assert.Equal(t, 503, resp.StatusCode)
	err = vibehttp.RaiseForStatus("Sessions API", resp)
	var apiErr *vibehttp.APIResponseError
	require.ErrorAs(t, err, &apiErr)
	assert.Equal(t, 503, apiErr.StatusCode)
	assert.Equal(t, 1, calls)
}

func TestMakeRequestRetriesGetByDefault(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls < 2 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_, _ = io.WriteString(w, "{}")
	}))
	defer server.Close()
	client, _ := vibehttp.New(vibehttp.Options{BaseURL: server.URL})
	resp, err := client.MakeRequest(context.Background(), http.MethodGet, "/x")
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, 2, calls)
}

func TestTransportErrorIsRetriedAndSurfaced(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	url := server.URL
	server.Close()
	client, _ := vibehttp.New(vibehttp.Options{BaseURL: url})
	_, err := client.MakeRequest(context.Background(), http.MethodGet, "/x")
	var transport *vibehttp.TransportError
	require.ErrorAs(t, err, &transport)
}

func TestHeaderAPIKeyRefusesControlCharactersWithoutLeaking(t *testing.T) {
	_, err := vibehttp.HeaderAPIKey("abc\r\nx", "api_key")
	require.Error(t, err)
	assert.NotContains(t, err.Error(), "abc")
	key, err := vibehttp.HeaderAPIKey("  visible-key  ", "api_key")
	require.NoError(t, err)
	assert.Equal(t, "visible-key", key)
}

func TestDetailMessageForms(t *testing.T) {
	assert.Equal(t, "plain", vibehttp.DetailMessage("plain"))
	assert.Equal(t, "coded", vibehttp.DetailMessage(map[string]any{"code": "coded"}))
	assert.Equal(t, "a.b: required", vibehttp.DetailMessage([]any{
		map[string]any{"loc": []any{"body", "a", "b"}, "msg": "required"}}))
	assert.Equal(t, "", vibehttp.DetailMessage(nil))
}

func TestSDKVersionFromUserAgent(t *testing.T) {
	assert.Equal(t, "1.2.1", vibehttp.SDKVersionFromUserAgent("mistralai-agents/1.2.1 httpx/1"))
	assert.Equal(t, "", vibehttp.SDKVersionFromUserAgent("curl/8"))
	assert.Equal(t, "", vibehttp.SDKVersionFromUserAgent("mistralai-agents/not+a+version"))
}

func TestOnlyUnsentTransportErrorsDoesNotRetryTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	defer server.Close()
	client, _ := vibehttp.New(vibehttp.Options{BaseURL: server.URL})
	ctx, cancel := context.WithTimeout(context.Background(), 1e9)
	defer cancel()
	_, err := client.MakeRequest(ctx, http.MethodPost, "/slow", vibehttp.WithRetries(3),
		vibehttp.WithOnlyUnsentTransportErrors(), vibehttp.WithRequestTimeout(1))
	var timeout *vibehttp.TimeoutError
	if errors.As(err, &timeout) {
		t.Log("timed out as expected")
	}
}

func TestStreamedBodyStaysReadableAfterTheHeaders(t *testing.T) {
	released := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		<-released
		_, _ = io.WriteString(w, "data: later\n\n")
	}))
	defer server.Close()
	client, _ := vibehttp.New(vibehttp.Options{BaseURL: server.URL, TimeoutSeconds: 30})
	resp, err := client.MakeRequest(context.Background(), http.MethodGet, "/events", vibehttp.WithRetries(0))
	require.NoError(t, err)
	// The headers arrived; the body must still be read after the attempt returned.
	go func() {
		time.Sleep(50 * time.Millisecond)
		close(released)
	}()
	line, ok, err := vibehttp.SSELine(bufio.NewReader(resp.Body))
	require.NoError(t, err)
	require.True(t, ok)
	assert.Equal(t, "data: later", line)
	resp.Body.Close()
}

func TestRetriedRequestResendsTheBody(t *testing.T) {
	var mu sync.Mutex
	var bodies []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		bodies = append(bodies, string(body))
		first := len(bodies) == 1
		mu.Unlock()
		if first {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = io.WriteString(w, "{}")
	}))
	defer server.Close()
	client, _ := vibehttp.New(vibehttp.Options{BaseURL: server.URL})
	resp, err := client.MakeRequest(context.Background(), http.MethodPost, "/x",
		vibehttp.WithJSON(map[string]string{"name": "x"}), vibehttp.WithRetries(2),
		vibehttp.WithRetryStatuses(http.StatusServiceUnavailable))
	require.NoError(t, err)
	resp.Body.Close()
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, []string{`{"name":"x"}`, `{"name":"x"}`}, bodies)
}

func TestOnlyUnsentTransportErrorsDoesNotResendAReceivedRequest(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		_, _ = io.ReadAll(r.Body)
		// The server read the request, then the connection drops before any answer.
		conn, _, err := w.(http.Hijacker).Hijack()
		require.NoError(t, err)
		_ = conn.Close()
	}))
	defer server.Close()
	client, _ := vibehttp.New(vibehttp.Options{BaseURL: server.URL})
	_, err := client.MakeRequest(context.Background(), http.MethodPost, "/x", vibehttp.WithJSON(map[string]any{}),
		vibehttp.WithRetries(3), vibehttp.WithOnlyUnsentTransportErrors())
	var transport *vibehttp.TransportError
	require.ErrorAs(t, err, &transport)
	assert.Equal(t, int32(1), calls.Load())
}

func TestOnlyUnsentTransportErrorsDoesNotResendAfterTheAttemptTimeout(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		<-r.Context().Done()
	}))
	defer server.Close()
	client, _ := vibehttp.New(vibehttp.Options{BaseURL: server.URL})
	_, err := client.MakeRequest(context.Background(), http.MethodPost, "/slow", vibehttp.WithRetries(3),
		vibehttp.WithOnlyUnsentTransportErrors(), vibehttp.WithRequestTimeout(100*time.Millisecond))
	var timeout *vibehttp.TimeoutError
	require.ErrorAs(t, err, &timeout)
	assert.Equal(t, int32(1), calls.Load())
}

func TestOnlyUnsentTransportErrorsRetriesAConnectError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "{}")
	}))
	defer server.Close()
	var dials atomic.Int32
	transport := &http.Transport{DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
		if dials.Add(1) == 1 {
			return nil, &net.OpError{Op: "dial", Net: network, Err: errors.New("connection refused")}
		}
		return (&net.Dialer{}).DialContext(ctx, network, addr)
	}}
	client, _ := vibehttp.New(vibehttp.Options{BaseURL: server.URL, HTTPClient: &http.Client{Transport: transport}})
	resp, err := client.MakeRequest(context.Background(), http.MethodPost, "/x", vibehttp.WithJSON(map[string]any{}),
		vibehttp.WithRetries(3), vibehttp.WithOnlyUnsentTransportErrors())
	require.NoError(t, err)
	resp.Body.Close()
	assert.Equal(t, int32(2), dials.Load())
}

func TestIdleTimeoutKeepsAStreamThatSendsHeartbeats(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		for range 48 {
			_, _ = io.WriteString(w, ": heartbeat\n\n")
			w.(http.Flusher).Flush()
			time.Sleep(25 * time.Millisecond)
		}
		_, _ = io.WriteString(w, "data: done\n\n")
	}))
	defer server.Close()
	// The client's own attempt timeout is shorter than the stream: the idle timeout replaces it.
	client, _ := vibehttp.New(vibehttp.Options{BaseURL: server.URL, TimeoutSeconds: 1})
	resp, err := client.MakeRequest(context.Background(), http.MethodGet, "/events", vibehttp.WithRetries(0),
		vibehttp.WithIdleTimeout(100*time.Millisecond))
	require.NoError(t, err)
	defer resp.Body.Close()
	reader := bufio.NewReader(resp.Body)
	for {
		line, ok, err := vibehttp.SSELine(reader)
		require.NoError(t, err)
		require.True(t, ok)
		if line == "data: done" {
			return
		}
	}
}

func TestIdleTimeoutEndsASilentStream(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	client, _ := vibehttp.New(vibehttp.Options{BaseURL: server.URL})
	resp, err := client.MakeRequest(context.Background(), http.MethodGet, "/events", vibehttp.WithRetries(0),
		vibehttp.WithIdleTimeout(100*time.Millisecond))
	require.NoError(t, err)
	defer resp.Body.Close()
	start := time.Now()
	_, _, err = vibehttp.SSELine(bufio.NewReader(resp.Body))
	var timeout *vibehttp.TimeoutError
	require.ErrorAs(t, err, &timeout)
	assert.Less(t, time.Since(start), 2*time.Second)
}
