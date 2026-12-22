package harness

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// httpStream is the minimal SSE transport of the OpenAI-compatible and Anthropic providers: one POST, retried up to
// 5 times on 408, 429, 5xx and network errors before the first event, honouring Retry-After.
type httpStream struct {
	client      *http.Client
	maxAttempts int
	backoff     time.Duration
}

func (h httpStream) open(ctx context.Context, url string, header http.Header, body any) (*http.Response, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	client := h.client
	if client == nil {
		client = http.DefaultClient
	}
	attempts := h.maxAttempts
	if attempts <= 0 {
		attempts = 5
	}
	backoff := h.backoff
	if backoff <= 0 {
		backoff = 500 * time.Millisecond
	}
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		req.Header = header.Clone()
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "text/event-stream")
		resp, err := client.Do(req)
		var failure *CompletionError
		delay := backoff << attempt
		switch {
		case err != nil:
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			failure = &CompletionError{Kind: FailureProvider, Message: err.Error(), Retryable: true, Err: err}
		case resp.StatusCode >= 200 && resp.StatusCode < 300:
			return resp, nil
		default:
			data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			retryable := resp.StatusCode == 408 || resp.StatusCode == 429 || resp.StatusCode >= 500
			kind := FailureProvider
			if resp.StatusCode == 400 && containsAny(strings.ToLower(string(data)), "context", "too long", "maximum") {
				kind = FailureContextOverflow
			}
			failure = &CompletionError{Kind: kind, StatusCode: resp.StatusCode, Retryable: retryable,
				Message: fmt.Sprintf("HTTP %d from %s: %s", resp.StatusCode, url, strings.TrimSpace(string(data)))}
			if after, ok := parseRetryAfter(resp.Header.Get("Retry-After")); ok {
				delay = after
			}
		}
		if !failure.Retryable || attempt+1 >= attempts {
			return nil, failure
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func parseRetryAfter(value string) (time.Duration, bool) {
	if value == "" {
		return 0, false
	}
	if seconds, err := strconv.ParseFloat(value, 64); err == nil && seconds >= 0 {
		return time.Duration(seconds * float64(time.Second)), true
	}
	if when, err := http.ParseTime(value); err == nil {
		return time.Until(when), true
	}
	return 0, false
}

// sseEvents yields the data of each server-sent event of body.
func sseEvents(body io.Reader, yield func(event string, data []byte) bool) error {
	reader := bufio.NewReaderSize(body, 64*1024)
	var data bytes.Buffer
	event := ""
	for {
		line, err := reader.ReadBytes('\n')
		trimmed := bytes.TrimRight(line, "\r\n")
		if len(trimmed) == 0 && len(line) > 0 {
			if data.Len() > 0 {
				if !yield(event, bytes.Clone(data.Bytes())) {
					return nil
				}
			}
			data.Reset()
			event = ""
		} else if bytes.HasPrefix(trimmed, []byte("data:")) {
			if data.Len() > 0 {
				data.WriteByte('\n')
			}
			data.Write(bytes.TrimPrefix(bytes.TrimPrefix(trimmed, []byte("data:")), []byte(" ")))
		} else if bytes.HasPrefix(trimmed, []byte("event:")) {
			event = strings.TrimSpace(string(bytes.TrimPrefix(trimmed, []byte("event:"))))
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				if data.Len() > 0 {
					yield(event, data.Bytes())
				}
				return nil
			}
			return err
		}
	}
}

func containsAny(text string, needles ...string) bool {
	for _, needle := range needles {
		if strings.Contains(text, needle) {
			return true
		}
	}
	return false
}
