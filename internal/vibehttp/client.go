package vibehttp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/tguidoux/mistralai-agents-go/internal/retry"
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
	method         string
	headers        http.Header
	retries        *int
	retryStatuses  []int
	ignoreStatuses []int
	onlyUnsent     bool
	// bodyBytes is a body every attempt sends again; body is a stream only the first attempt can send.
	bodyBytes       []byte
	body            io.Reader
	bodyErr         error
	contentType     string
	contentLength   int64
	followRedirects bool
	timeout         *time.Duration
	idleTimeout     time.Duration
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

// WithBody sends a raw body with its content type and length. A body that cannot be read twice is sent by one
// attempt only, whatever the retries.
func WithBody(body io.Reader, contentType string, contentLength int64) RequestOption {
	return func(r *request) { r.body, r.contentType, r.contentLength = body, contentType, contentLength }
}

// WithJSON sends value as a JSON body, again on each attempt.
func WithJSON(value any) RequestOption {
	encoded, err := json.Marshal(value)
	return func(r *request) {
		if err != nil {
			r.bodyErr = err
			return
		}
		r.bodyBytes = encoded
		r.contentType = "application/json"
		r.contentLength = int64(len(encoded))
	}
}

// WithRequestTimeout bounds each attempt of this request.
func WithRequestTimeout(timeout time.Duration) RequestOption {
	return func(r *request) { r.timeout = &timeout }
}

// WithIdleTimeout bounds the wait for each next byte of the answer instead of the whole exchange (httpx's read
// timeout), so a stream that keeps sending, heartbeats included, stays open. A silent one fails with a
// TimeoutError.
func WithIdleTimeout(idle time.Duration) RequestOption {
	return func(r *request) { r.idleTimeout = idle }
}

// WithNoRedirects refuses to follow a redirect answer.
func WithNoRedirects() RequestOption {
	return func(r *request) { r.followRedirects = false }
}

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
	if req.bodyErr != nil {
		return nil, req.bodyErr
	}
	attempts, retryStatuses := c.attempts(req)
	if req.body != nil {
		// A stream is drained by the first attempt.
		attempts = 1
	}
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
	body := req.body
	if req.bodyBytes != nil {
		body = bytes.NewReader(req.bodyBytes)
	}
	parent := ctx
	// Whether the attempt got a connection: an error before it means nothing was sent.
	var gotConn atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { gotConn.Store(true) }})
	httpReq, err := http.NewRequestWithContext(ctx, req.method, target, body)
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
	if req.idleTimeout > 0 {
		return c.idleAttempt(parent, client, httpReq, req.idleTimeout, &gotConn)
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
		expired := errors.Is(ctx.Err(), context.DeadlineExceeded)
		if cancel != nil {
			cancel()
		}
		return nil, transportError(parent, err, expired, gotConn.Load())
	}
	resp.Body = &cancelOnClose{ReadCloser: resp.Body, cancel: cancel}
	return &Response{Response: resp}, nil
}

// idleAttempt sends a request whose answer is bounded by the wait for each next byte, the headers' included.
func (c *Client) idleAttempt(parent context.Context, client *http.Client, httpReq *http.Request, idle time.Duration,
	gotConn *atomic.Bool) (*Response, error) {
	ctx, cancel := context.WithCancel(httpReq.Context())
	body := &idleBody{idle: idle, cancel: cancel}
	body.timer = time.AfterFunc(idle, func() {
		body.expired.Store(true)
		cancel()
	})
	resp, err := client.Do(httpReq.WithContext(ctx))
	if err != nil {
		body.timer.Stop()
		cancel()
		return nil, transportError(parent, err, body.expired.Load(), gotConn.Load())
	}
	body.timer.Reset(idle)
	body.ReadCloser = resp.Body
	resp.Body = body
	return &Response{Response: resp}, nil
}

// idleBody fails a read with a TimeoutError once the answer sent nothing for idle.
type idleBody struct {
	io.ReadCloser
	idle    time.Duration
	timer   *time.Timer
	expired atomic.Bool
	cancel  context.CancelFunc
}

func (b *idleBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if n > 0 && !b.expired.Load() {
		b.timer.Reset(b.idle)
	}
	if err != nil && err != io.EOF && b.expired.Load() {
		return n, &TimeoutError{Err: fmt.Errorf("the answer sent nothing for %s: %w", b.idle, err)}
	}
	return n, err
}

func (b *idleBody) Close() error {
	b.timer.Stop()
	err := b.ReadCloser.Close()
	b.cancel()
	return err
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

// transportError maps a failed send: the caller's own deadline stays a context error, the attempt's own timeout
// or a network timeout is a TimeoutError, anything else a TransportError. unsent says the attempt failed before
// it had a connection, so nothing reached the server.
func transportError(ctx context.Context, err error, attemptExpired, gotConn bool) error {
	if ctx.Err() != nil && !errors.Is(ctx.Err(), context.Canceled) {
		return ctx.Err()
	}
	unsent := !gotConn || isDialError(err)
	var netErr interface{ Timeout() bool }
	if attemptExpired || errors.As(err, &netErr) && netErr.Timeout() {
		return &TimeoutError{Err: err, unsent: unsent}
	}
	return &TransportError{Err: err, unsent: unsent}
}

// isDialError reports whether err is a failed connect.
func isDialError(err error) bool {
	var opErr *net.OpError
	return errors.As(err, &opErr) && opErr.Op == "dial"
}

func drain(body io.ReadCloser) {
	_, _ = io.Copy(io.Discard, io.LimitReader(body, maxErrorBodyBytes))
}

// sleepBeforeRetry waits an exponential backoff plus jitter, as Python vibe_agents._http's
// HttpClient._sleep_before_retry.
func sleepBeforeRetry(ctx context.Context, attempt int) error {
	base := retryBackoffSeconds * math.Pow(2, float64(attempt))
	delay := math.Min(base+rand.Float64()*retryBackoffSeconds, maxRetryDelaySeconds)
	return retry.Sleep(ctx, time.Duration(delay*float64(time.Second)))
}

// retryTransportError reports whether a transport error is sent again.
func retryTransportError(err error, onlyUnsent bool) bool {
	if !onlyUnsent {
		return true
	}
	// Only an error raised before the request had a connection, as a failed connect (Python ConnectError,
	// ConnectTimeout, PoolTimeout): a read or write timeout, or a reset while the response is in flight, can
	// follow a server that already committed.
	var timeout *TimeoutError
	if errors.As(err, &timeout) {
		return timeout.unsent
	}
	var transport *TransportError
	return errors.As(err, &transport) && transport.unsent
}

// TransportError is a request that got no HTTP answer (Python httpx.TransportError).
type TransportError struct {
	Err    error
	unsent bool
}

func (e *TransportError) Error() string { return fmt.Sprintf("transport error: %v", e.Err) }

// Unwrap returns the cause.
func (e *TransportError) Unwrap() error { return e.Err }

// TimeoutError is a request that timed out (Python httpx.TimeoutException).
type TimeoutError struct {
	Err    error
	unsent bool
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
