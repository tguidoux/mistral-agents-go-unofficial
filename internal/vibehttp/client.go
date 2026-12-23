package vibehttp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Client is the HTTP client the SDK's API clients build on (Python _InternalHTTPClient). apiKey authenticates
// every request; extraHeaders are sent on every request.
type Client struct {
	baseURL    string
	headers    http.Header
	httpClient *http.Client
	timeout    time.Duration
}

// Options are the arguments of New.
type Options struct {
	// BaseURL is the API root the paths are joined to.
	BaseURL string
	// APIKey authenticates every request; empty sends no Authorization header.
	APIKey string
	// ExtraHeaders are sent on every request; an "Authorization" replaces the API key's.
	ExtraHeaders http.Header
	// HTTPClient is the client requests go through; nil for a new one.
	HTTPClient *http.Client
	// TimeoutSeconds bounds each attempt; 0 for 30 seconds, at least 1 second.
	TimeoutSeconds float64
}

// New returns a client, or the error of a malformed API key.
func New(options Options) (*Client, error) {
	key := ""
	if options.APIKey != "" {
		var err error
		key, err = HeaderAPIKey(options.APIKey, "The API key")
		if err != nil {
			return nil, err
		}
	}
	headers := http.Header{}
	for name, values := range options.ExtraHeaders {
		for _, value := range values {
			headers.Add(name, value)
		}
	}
	if key != "" && headers.Get("Authorization") == "" {
		headers.Set("Authorization", "Bearer "+key)
	}
	seconds := defaultTimeoutSeconds
	if options.TimeoutSeconds > 0 {
		seconds = math.Max(1, math.Ceil(options.TimeoutSeconds))
	}
	httpClient := options.HTTPClient
	if httpClient == nil {
		httpClient = &http.Client{}
	}
	return &Client{baseURL: strings.TrimRight(options.BaseURL, "/"), headers: headers, httpClient: httpClient,
		timeout: time.Duration(seconds * float64(time.Second))}, nil
}

// BaseURL is the API root, without a trailing slash.
func (c *Client) BaseURL() string { return c.baseURL }

// Close releases the client's idle connections.
func (c *Client) Close() { c.httpClient.CloseIdleConnections() }

// RequestOption customizes one request.
type RequestOption func(*request)

type request struct {
	method          string
	headers         http.Header
	retries         *int
	retryStatuses   []int
	ignoreStatuses  []int
	onlyUnsent      bool
	body            io.Reader
	contentType     string
	contentLength   int64
	followRedirects bool
	timeout         *time.Duration
}

// WithHeaders sets headers of this request, replacing the client's of the same names.
func WithHeaders(headers http.Header) RequestOption {
	return func(r *request) {
		for name, values := range headers {
			r.headers[name] = append([]string(nil), values...)
		}
	}
}

// WithHeader sets one header of this request.
func WithHeader(name, value string) RequestOption {
	return func(r *request) { r.headers.Set(name, value) }
}

// WithRetries overrides the number of retries of this request.
func WithRetries(retries int) RequestOption {
	return func(r *request) { r.retries = &retries }
}

// WithRetryStatuses retries only these statuses.
func WithRetryStatuses(statuses ...int) RequestOption {
	return func(r *request) { r.retryStatuses = statuses }
}

// WithIgnoreStatuses makes these statuses answer without an error.
func WithIgnoreStatuses(statuses ...int) RequestOption {
	return func(r *request) { r.ignoreStatuses = statuses }
}

// WithOnlyUnsentTransportErrors retries only transport errors raised before the request was written.
func WithOnlyUnsentTransportErrors() RequestOption {
	return func(r *request) { r.onlyUnsent = true }
}

// WithBody sends a raw body with its content type and length.
func WithBody(body io.Reader, contentType string, contentLength int64) RequestOption {
	return func(r *request) { r.body, r.contentType, r.contentLength = body, contentType, contentLength }
}

// WithJSON sends value as a JSON body.
func WithJSON(value any) RequestOption {
	encoded, err := json.Marshal(value)
	return func(r *request) {
		if err != nil {
			r.body = failedReader{err}
			return
		}
		r.body = strings.NewReader(string(encoded))
		r.contentType = "application/json"
		r.contentLength = int64(len(encoded))
	}
}

// WithRequestTimeout bounds each attempt of this request.
func WithRequestTimeout(timeout time.Duration) RequestOption {
	return func(r *request) { r.timeout = &timeout }
}

// WithNoRedirects refuses to follow a redirect answer.
func WithNoRedirects() RequestOption {
	return func(r *request) { r.followRedirects = false }
}

type failedReader struct{ err error }

func (f failedReader) Read([]byte) (int, error) { return 0, f.err }

// Response is an answer; the caller closes Body.
type Response struct {
	*http.Response
}

// MakeRequest sends a request with the SDK's retries and returns the answer, whatever its status. An error is
// returned only when the request could not be sent, or the retries are spent on a transport error.
func (c *Client) MakeRequest(ctx context.Context, method, path string, opts ...RequestOption) (*Response, error) {
	req := &request{method: method, headers: http.Header{}, followRedirects: true}
	for _, opt := range opts {
		opt(req)
	}
	attempts, retryStatuses := c.attempts(req)
	for attempt := 0; ; attempt++ {
		resp, err := c.attempt(ctx, req, path)
		if err != nil {
			if attempt+1 >= attempts || !retryTransportError(err, req.onlyUnsent) || ctx.Err() != nil {
				return nil, err
			}
		} else if !contains(req.ignoreStatuses, resp.StatusCode) &&
			(contains(retryStatuses, resp.StatusCode) && attempt+1 < attempts) {
			drain(resp.Body)
			resp.Body.Close()
		} else {
			return resp, nil
		}
		if err := sleepBeforeRetry(ctx, attempt); err != nil {
			return nil, err
		}
	}
}

func (c *Client) attempts(req *request) (int, []int) {
	if req.retries != nil {
		return max(*req.retries, 0) + 1, req.retryStatuses
	}
	if req.method == http.MethodGet {
		if len(req.retryStatuses) > 0 {
			return defaultGetRetries + 1, req.retryStatuses
		}
		return defaultGetRetries + 1, defaultGetRetryStatuses
	}
	return 1, req.retryStatuses
}

func contains(values []int, value int) bool {
	for _, v := range values {
		if v == value {
			return true
		}
	}
	return false
}

func (c *Client) attempt(ctx context.Context, req *request, path string) (*Response, error) {
	target := path
	if !strings.HasPrefix(path, "http://") && !strings.HasPrefix(path, "https://") {
		target = c.baseURL + path
	}
	if _, err := url.Parse(target); err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, req.method, target, req.body)
	if err != nil {
		return nil, err
	}
	httpReq.Header = c.requestHeaders(req)
	if req.contentType != "" {
		httpReq.Header.Set("Content-Type", req.contentType)
	}
	if req.contentLength > 0 {
		httpReq.ContentLength = req.contentLength
	}
	client := c.httpClient
	if !req.followRedirects {
		copied := *client
		copied.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		client = &copied
	}
	timeout := c.timeout
	if req.timeout != nil {
		timeout = *req.timeout
	}
	// The attempt's timeout bounds the whole exchange, the body included: its context stays live until the
	// body is closed, so a streamed answer is not cut off when the headers arrive.
	var cancel context.CancelFunc
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, timeout)
		httpReq = httpReq.WithContext(ctx)
	}
	resp, err := client.Do(httpReq)
	if err != nil {
		if cancel != nil {
			cancel()
		}
		return nil, transportError(ctx, err)
	}
	resp.Body = &cancelOnClose{ReadCloser: resp.Body, cancel: cancel}
	return &Response{Response: resp}, nil
}

func (c *Client) requestHeaders(req *request) http.Header {
	headers := ClientHeaders()
	for name, values := range c.headers {
		headers[name] = append([]string(nil), values...)
	}
	for name, values := range req.headers {
		headers[name] = append([]string(nil), values...)
	}
	return headers
}

// transportError maps a failed send: the caller's own deadline stays a context error, a timeout is a
// TimeoutError, anything else a TransportError.
func transportError(ctx context.Context, err error) error {
	if ctx.Err() != nil && !errors.Is(ctx.Err(), context.Canceled) {
		return ctx.Err()
	}
	var netErr interface{ Timeout() bool }
	if errors.As(err, &netErr) && netErr.Timeout() {
		return &TimeoutError{Err: err}
	}
	return &TransportError{Err: err}
}

func drain(body io.ReadCloser) {
	_, _ = io.Copy(io.Discard, io.LimitReader(body, maxErrorBodyBytes))
}

func sleepBeforeRetry(ctx context.Context, attempt int) error {
	base := retryBackoffSeconds * math.Pow(2, float64(attempt))
	delay := math.Min(base+rand.Float64()*retryBackoffSeconds, maxRetryDelaySeconds)
	timer := time.NewTimer(time.Duration(delay * float64(time.Second)))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// retryTransportError reports whether a transport error is sent again.
func retryTransportError(err error, onlyUnsent bool) bool {
	if onlyUnsent {
		// A read or write timeout, or a reset while the response is in flight, can follow a server that
		// already committed, so a caller that must not resend one leaves those out.
		var timeout *TimeoutError
		return !errors.As(err, &timeout)
	}
	return true
}

// TransportError is a request that got no HTTP answer (Python httpx.TransportError).
type TransportError struct {
	Err error
}

func (e *TransportError) Error() string { return fmt.Sprintf("transport error: %v", e.Err) }

// Unwrap returns the cause.
func (e *TransportError) Unwrap() error { return e.Err }

// TimeoutError is a request that timed out (Python httpx.TimeoutException).
type TimeoutError struct {
	Err error
}

func (e *TimeoutError) Error() string { return fmt.Sprintf("request timed out: %v", e.Err) }

// Unwrap returns the cause.
func (e *TimeoutError) Unwrap() error { return e.Err }

// Timeout reports true, as a net.Error that timed out does.
func (e *TimeoutError) Timeout() bool { return true }

// cancelOnClose releases the attempt's timeout context when the body is closed.
type cancelOnClose struct {
	io.ReadCloser
	cancel context.CancelFunc
	once   sync.Once
}

func (b *cancelOnClose) Close() error {
	err := b.ReadCloser.Close()
	if b.cancel != nil {
		b.once.Do(b.cancel)
	}
	return err
}
