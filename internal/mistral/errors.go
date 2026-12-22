package mistral

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// maxErrorBody bounds how much of an error response is kept.
const maxErrorBody = 1 << 20

// APIStatusError is an HTTP error answer of the Mistral API (Python `mistralai.client.errors.SDKError` /
// `MistralError`). The status-specific errors ([AuthenticationError], [RateLimitError], ...) wrap it, so
// errors.As(err, &statusErr) matches all of them.
type APIStatusError struct {
	StatusCode int
	// Message is the error message the body carries (`message` or `detail`), or the HTTP status text.
	Message string
	Body    []byte
	Header  http.Header
	Method  string
	URL     string
}

func (e *APIStatusError) Error() string {
	return fmt.Sprintf("mistral: %s %s: HTTP %d: %s", e.Method, e.URL, e.StatusCode, e.Message)
}

// BadRequestError is a 400 answer.
type BadRequestError struct{ *APIStatusError }

// Unwrap returns the underlying [APIStatusError].
func (e *BadRequestError) Unwrap() error { return e.APIStatusError }

// AuthenticationError is a 401 answer: the API key is missing or rejected.
type AuthenticationError struct{ *APIStatusError }

// Unwrap returns the underlying [APIStatusError].
func (e *AuthenticationError) Unwrap() error { return e.APIStatusError }

// PermissionDeniedError is a 403 answer.
type PermissionDeniedError struct{ *APIStatusError }

// Unwrap returns the underlying [APIStatusError].
func (e *PermissionDeniedError) Unwrap() error { return e.APIStatusError }

// NotFoundError is a 404 answer.
type NotFoundError struct{ *APIStatusError }

// Unwrap returns the underlying [APIStatusError].
func (e *NotFoundError) Unwrap() error { return e.APIStatusError }

// UnprocessableEntityError is a 422 answer: the request failed validation.
type UnprocessableEntityError struct{ *APIStatusError }

// Unwrap returns the underlying [APIStatusError].
func (e *UnprocessableEntityError) Unwrap() error { return e.APIStatusError }

// RateLimitError is a 429 answer. RetryAfter is the delay the server asked for, zero when it named none.
type RateLimitError struct {
	*APIStatusError
	RetryAfter time.Duration
}

// Unwrap returns the underlying [APIStatusError].
func (e *RateLimitError) Unwrap() error { return e.APIStatusError }

// InternalServerError is a 5xx answer.
type InternalServerError struct{ *APIStatusError }

// Unwrap returns the underlying [APIStatusError].
func (e *InternalServerError) Unwrap() error { return e.APIStatusError }

// APIConnectionError reports a request that got no HTTP answer: DNS, connection or TLS failure, dropped stream.
type APIConnectionError struct {
	Method string
	URL    string
	Err    error
}

func (e *APIConnectionError) Error() string {
	return fmt.Sprintf("mistral: %s %s: connection error: %v", e.Method, e.URL, e.Err)
}

// Unwrap returns the transport error.
func (e *APIConnectionError) Unwrap() error { return e.Err }

// APITimeoutError reports a request or stream that timed out. It wraps an [APIConnectionError], as the Python
// `APITimeoutError` subclasses `APIConnectionError`.
type APITimeoutError struct{ *APIConnectionError }

func (e *APITimeoutError) Error() string {
	return fmt.Sprintf("mistral: %s %s: timed out: %v", e.Method, e.URL, e.Err)
}

// Unwrap returns the underlying [APIConnectionError].
func (e *APITimeoutError) Unwrap() error { return e.APIConnectionError }

// Timeout reports true, so APITimeoutError satisfies net.Error-style checks.
func (e *APITimeoutError) Timeout() bool { return true }

func newTimeoutError(method, url string, err error) *APITimeoutError {
	return &APITimeoutError{&APIConnectionError{Method: method, URL: url, Err: err}}
}

// newStatusError maps an error answer to its typed error.
func newStatusError(method, url string, resp *http.Response, body []byte) error {
	base := &APIStatusError{
		StatusCode: resp.StatusCode,
		Message:    errorMessage(resp.StatusCode, body),
		Body:       body,
		Header:     resp.Header.Clone(),
		Method:     method,
		URL:        url,
	}
	switch code := resp.StatusCode; {
	case code == http.StatusBadRequest:
		return &BadRequestError{base}
	case code == http.StatusUnauthorized:
		return &AuthenticationError{base}
	case code == http.StatusForbidden:
		return &PermissionDeniedError{base}
	case code == http.StatusNotFound:
		return &NotFoundError{base}
	case code == http.StatusUnprocessableEntity:
		return &UnprocessableEntityError{base}
	case code == http.StatusTooManyRequests:
		delay, _ := parseRetryAfter(resp.Header, time.Now())
		return &RateLimitError{APIStatusError: base, RetryAfter: delay}
	case code >= http.StatusInternalServerError:
		return &InternalServerError{base}
	default:
		return base
	}
}

func errorMessage(status int, body []byte) string {
	var payload struct {
		Message any `json:"message"`
		Detail  any `json:"detail"`
		Error   any `json:"error"`
	}
	if json.Unmarshal(body, &payload) == nil {
		for _, field := range []any{payload.Message, payload.Detail, payload.Error} {
			if text := messageText(field); text != "" {
				return text
			}
		}
	}
	if text := strings.TrimSpace(string(body)); text != "" && len(text) <= 512 {
		return text
	}
	if text := http.StatusText(status); text != "" {
		return text
	}
	return "unexpected status"
}

func messageText(value any) string {
	switch v := value.(type) {
	case nil:
		return ""
	case string:
		return v
	case map[string]any:
		if text, ok := v["message"].(string); ok {
			return text
		}
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return ""
	}
	return string(encoded)
}

// parseRetryAfter reads `retry-after-ms`, then `Retry-After` in seconds or as an HTTP date.
func parseRetryAfter(header http.Header, now time.Time) (time.Duration, bool) {
	if raw := strings.TrimSpace(header.Get("Retry-After-Ms")); raw != "" {
		if ms, err := strconv.ParseFloat(raw, 64); err == nil && ms >= 0 {
			return time.Duration(ms * float64(time.Millisecond)), true
		}
	}
	raw := strings.TrimSpace(header.Get("Retry-After"))
	if raw == "" {
		return 0, false
	}
	if seconds, err := strconv.ParseFloat(raw, 64); err == nil {
		if seconds < 0 {
			return 0, false
		}
		return time.Duration(seconds * float64(time.Second)), true
	}
	if at, err := http.ParseTime(raw); err == nil {
		if delay := at.Sub(now); delay > 0 {
			return delay, true
		}
		return 0, true
	}
	return 0, false
}
