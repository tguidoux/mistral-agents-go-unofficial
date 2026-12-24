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
	"strings"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/mistral"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/retry"
)

// httpStream is the minimal SSE transport of the OpenAI-compatible and Anthropic providers: one POST, retried up to
// 5 times on 408, 429, 5xx and network errors before the first event, with the Mistral client's delays: a
// jittered backoff, or the server's Retry-After up to 60 seconds (a longer one returns the failure at once).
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
	policy := mistral.DefaultRetryPolicy()
	if h.backoff > 0 {
		policy.InitialBackoff = h.backoff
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
		var answered http.Header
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
			answered = resp.Header
		}
		if !failure.Retryable || attempt+1 >= attempts {
			return nil, failure
		}
		// The harness providers share the Mistral client's backoff (mistral.RetryPolicy.Delay).
		delay, ok := policy.Delay(attempt, answered)
		if !ok {
			return nil, failure
		}
		if err := retry.Sleep(ctx, delay); err != nil {
			return nil, err
		}
	}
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
