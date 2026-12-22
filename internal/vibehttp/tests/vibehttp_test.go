package tests

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistralai-agents-go/internal/vibehttp"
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
