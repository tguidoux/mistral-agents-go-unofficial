package mistral

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/internal/retry"
)

// RequestOption customizes one request sent by [Client.Do] or [Client.Send].
type RequestOption func(*request)

type request struct {
	method      string
	path        string
	query       url.Values
	header      http.Header
	jsonBody    any
	hasJSONBody bool
	newBody     func() (io.Reader, error)
	contentType string
	accept      string
	timeout     *time.Duration
	maxAttempts int
}

// WithQuery adds a query parameter; repeated calls with the same key add more values.
func WithQuery(key, value string) RequestOption {
	return func(r *request) { r.query.Add(key, value) }
}

// WithQueryValues adds query parameters.
func WithQueryValues(values url.Values) RequestOption {
	return func(r *request) {
		for key, vs := range values {
			for _, v := range vs {
				r.query.Add(key, v)
			}
		}
	}
}

// WithRequestHeader sets a header of this request, overriding the client's headers of the same name.
func WithRequestHeader(key, value string) RequestOption {
	return func(r *request) { r.header.Set(key, value) }
}

// WithAccept sets the Accept header (application/json by default).
func WithAccept(accept string) RequestOption {
	return func(r *request) { r.accept = accept }
}

// WithRawBody sends a non-JSON body. newBody is called once per attempt, so retries resend the whole body.
func WithRawBody(contentType string, newBody func() (io.Reader, error)) RequestOption {
	return func(r *request) {
		r.newBody = newBody
		r.contentType = contentType
		r.hasJSONBody = false
	}
}

// WithRequestTimeout bounds each attempt of this request (Python `timeout_ms`); zero removes the client's.
func WithRequestTimeout(timeout time.Duration) RequestOption {
	return func(r *request) { r.timeout = &timeout }
}

// WithRequestMaxAttempts overrides the client's retry policy attempts for this request; 1 disables retries.
func WithRequestMaxAttempts(attempts int) RequestOption {
	return func(r *request) { r.maxAttempts = attempts }
}

// Do sends a request and decodes a JSON answer into out. body, when not nil, is sent as JSON. out may be nil
// (the answer is discarded), a *[]byte (the raw answer) or any value encoding/json decodes into. path is relative
// to the server URL (for example "/v1/models"), or an absolute URL.
func (c *Client) Do(ctx context.Context, method, path string, body, out any, opts ...RequestOption) error {
	if body != nil {
		opts = append([]RequestOption{func(r *request) { r.jsonBody = body; r.hasJSONBody = true }}, opts...)
	}
	resp, err := c.Send(ctx, method, path, opts...)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return c.transportError(ctx, resp.Request.Method, resp.Request.URL.String(), err)
	}
	return decodeInto(resp.Request.Method, resp.Request.URL.String(), data, out)
}

func decodeInto(method, rawURL string, data []byte, out any) error {
	switch target := out.(type) {
	case nil:
		return nil
	case *[]byte:
		*target = data
		return nil
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil
	}
	if err := json.Unmarshal(data, out); err != nil {
		return &ResponseValidationError{Method: method, URL: rawURL, Body: data, Err: err}
	}
	return nil
}

// ResponseValidationError reports a successful answer whose body does not decode into the expected type
// (Python `ResponseValidationError`).
type ResponseValidationError struct {
	Method string
	URL    string
	Body   []byte
	Err    error
}

func (e *ResponseValidationError) Error() string {
	return fmt.Sprintf("mistral: %s %s: invalid response: %v", e.Method, e.URL, e.Err)
}

// Unwrap returns the decoding error.
func (e *ResponseValidationError) Unwrap() error { return e.Err }

// Send sends a request with retries and returns the successful (2xx) answer, whose body the caller must close.
// Error answers are returned as typed errors ([APIStatusError] and its wrappers).
func (c *Client) Send(ctx context.Context, method, path string, opts ...RequestOption) (*http.Response, error) {
	req := c.newRequest(method, path, opts)
	attempts := c.attempts(req)
	for attempt := 0; ; attempt++ {
		resp, err := c.attempt(ctx, req, c.attemptTimeout(req))
		if err == nil {
			return resp, nil
		}
		delay, retrying := c.retryDelay(ctx, err, attempt, attempts)
		if !retrying {
			return nil, err
		}
		if sleepErr := retry.Sleep(ctx, delay); sleepErr != nil {
			return nil, c.contextError(ctx, req, sleepErr)
		}
	}
}

func (c *Client) newRequest(method, path string, opts []RequestOption) *request {
	req := &request{method: method, path: path, query: url.Values{}, header: http.Header{}, accept: "application/json"}
	for _, opt := range opts {
		opt(req)
	}
	return req
}

func (c *Client) attempts(req *request) int {
	if req.maxAttempts > 0 {
		return req.maxAttempts
	}
	return c.retry.MaxAttempts
}

func (c *Client) attemptTimeout(req *request) time.Duration {
	if req.timeout != nil {
		return *req.timeout
	}
	return c.timeout
}

// retryDelay says whether the failed attempt number attempt (from 0) is sent again, and after which delay.
func (c *Client) retryDelay(ctx context.Context, err error, attempt, attempts int) (time.Duration, bool) {
	if attempt+1 >= attempts || ctx.Err() != nil {
		return 0, false
	}
	var statusErr *APIStatusError
	if errors.As(err, &statusErr) {
		if !c.retry.retriesStatus(statusErr.StatusCode) {
			return 0, false
		}
		return c.retry.delay(attempt, statusErr.Header)
	}
	var connErr *APIConnectionError
	if errors.As(err, &connErr) && c.retry.RetryConnectionErrors {
		return c.retry.delay(attempt, nil)
	}
	return 0, false
}

func (c *Client) resolveURL(req *request) (*url.URL, error) {
	ref, err := url.Parse(req.path)
	if err != nil {
		return nil, fmt.Errorf("mistral: invalid request path %q: %w", req.path, err)
	}
	var target url.URL
	if ref.IsAbs() {
		target = *ref
	} else {
		target = *c.baseURL
		target.Path = strings.TrimRight(c.baseURL.Path, "/") + "/" + strings.TrimLeft(ref.Path, "/")
		if ref.RawPath != "" {
			target.RawPath = strings.TrimRight(c.baseURL.EscapedPath(), "/") + "/" + strings.TrimLeft(ref.RawPath, "/")
		} else {
			target.RawPath = ""
		}
		target.RawQuery = ref.RawQuery
	}
	if len(req.query) > 0 {
		query := target.Query()
		for key, values := range req.query {
			for _, v := range values {
				query.Add(key, v)
			}
		}
		target.RawQuery = query.Encode()
	}
	return &target, nil
}

// attempt sends the request once. The answer's body stays bound to the attempt timeout until it is closed.
func (c *Client) attempt(ctx context.Context, req *request, timeout time.Duration) (*http.Response, error) {
	target, err := c.resolveURL(req)
	if err != nil {
		return nil, err
	}
	rawURL := target.String()

	attemptCtx, cancel := context.WithCancelCause(ctx)
	var timer *time.Timer
	if timeout > 0 {
		timer = time.AfterFunc(timeout, func() { cancel(errAttemptTimeout) })
	}
	release := func() {
		if timer != nil {
			timer.Stop()
		}
		cancel(nil)
	}

	httpReq, err := c.buildHTTPRequest(attemptCtx, req, rawURL)
	if err != nil {
		release()
		return nil, err
	}
	resp, err := c.httpClient.Do(httpReq)
	if err != nil {
		release()
		return nil, c.attemptError(ctx, attemptCtx, req.method, rawURL, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
		resp.Body.Close()
		release()
		if readErr != nil && len(body) == 0 {
			return nil, c.attemptError(ctx, attemptCtx, req.method, rawURL, readErr)
		}
		return nil, newStatusError(req.method, rawURL, resp, body)
	}
	resp.Body = &releasingBody{ReadCloser: resp.Body, release: release, mapErr: func(err error) error {
		return c.attemptError(ctx, attemptCtx, req.method, rawURL, err)
	}}
	return resp, nil
}

func (c *Client) buildHTTPRequest(ctx context.Context, req *request, rawURL string) (*http.Request, error) {
	var body io.Reader
	contentType := req.contentType
	switch {
	case req.newBody != nil:
		reader, err := req.newBody()
		if err != nil {
			return nil, fmt.Errorf("mistral: build request body: %w", err)
		}
		body = reader
	case req.hasJSONBody:
		encoded, err := json.Marshal(req.jsonBody)
		if err != nil {
			return nil, fmt.Errorf("mistral: encode request body: %w", err)
		}
		body = bytes.NewReader(encoded)
		contentType = "application/json"
	}
	httpReq, err := http.NewRequestWithContext(ctx, req.method, rawURL, body)
	if err != nil {
		return nil, fmt.Errorf("mistral: build request: %w", err)
	}
	for key, values := range c.headers {
		httpReq.Header[key] = append([]string(nil), values...)
	}
	for key, values := range req.header {
		httpReq.Header[key] = append([]string(nil), values...)
	}
	if httpReq.Header.Get("User-Agent") == "" {
		httpReq.Header.Set("User-Agent", c.userAgent)
	}
	if req.accept != "" && httpReq.Header.Get("Accept") == "" {
		httpReq.Header.Set("Accept", req.accept)
	}
	if contentType != "" {
		httpReq.Header.Set("Content-Type", contentType)
	}
	if httpReq.Header.Get("Authorization") == "" {
		key, err := c.apiKey(ctx)
		if err != nil {
			return nil, fmt.Errorf("mistral: resolve API key: %w", err)
		}
		if key != "" {
			httpReq.Header.Set("Authorization", "Bearer "+key)
		}
	}
	return httpReq, nil
}

var (
	errAttemptTimeout     = errors.New("request timed out")
	errFirstOutputTimeout = errors.New("no output before the first-output timeout")
	errStreamIdleTimeout  = errors.New("no output within the stream idle timeout")
)

// attemptError maps a transport error of one attempt: the caller's own cancellation stays a context error,
// attempt and stream timeouts become an [APITimeoutError], anything else an [APIConnectionError].
func (c *Client) attemptError(parent, attemptCtx context.Context, method, rawURL string, err error) error {
	if parent.Err() != nil {
		if errors.Is(parent.Err(), context.DeadlineExceeded) {
			return newTimeoutError(method, rawURL, parent.Err())
		}
		return fmt.Errorf("mistral: %s %s: %w", method, rawURL, parent.Err())
	}
	if cause := context.Cause(attemptCtx); cause != nil && attemptCtx.Err() != nil {
		return newTimeoutError(method, rawURL, cause)
	}
	var netErr interface{ Timeout() bool }
	if errors.As(err, &netErr) && netErr.Timeout() {
		return newTimeoutError(method, rawURL, err)
	}
	return &APIConnectionError{Method: method, URL: rawURL, Err: err}
}

// transportError maps an error reading an answer body; the body reader has already mapped its own errors.
func (c *Client) transportError(ctx context.Context, method, rawURL string, err error) error {
	var connErr *APIConnectionError
	if errors.As(err, &connErr) || ctx.Err() != nil {
		return err
	}
	return c.attemptError(ctx, ctx, method, rawURL, err)
}

func (c *Client) contextError(ctx context.Context, req *request, err error) error {
	target, _ := c.resolveURL(req)
	rawURL := req.path
	if target != nil {
		rawURL = target.String()
	}
	return c.attemptError(ctx, ctx, req.method, rawURL, err)
}

// releasingBody releases the attempt's timer and context once the body is closed, and maps read errors.
type releasingBody struct {
	io.ReadCloser
	release func()
	mapErr  func(error) error
	closed  bool
}

func (b *releasingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil && err != io.EOF {
		return n, b.mapErr(err)
	}
	return n, err
}

func (b *releasingBody) Close() error {
	err := b.ReadCloser.Close()
	if !b.closed {
		b.closed = true
		b.release()
	}
	return err
}
