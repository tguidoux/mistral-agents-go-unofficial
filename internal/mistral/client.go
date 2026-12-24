// Package mistral is a dependency-free, typed HTTP client for the Mistral APIs the SDK calls.
//
// It replaces the Python `mistralai.client.Mistral` client that `mistralai-agents` depends on: chat completions
// (`client.chat.complete_async`, streaming), files, OCR (`client.ocr.process_async`), models
// (`client.models.list`), connectors (`client.beta.connectors.*` and `/v1/connectors/bootstrap`) and skills
// (`client.beta.skills.get_async`). Other packages reuse [Client.Do] and [Client.Send] for the endpoints they own
// (workflows, apps, logs, datalake), so every request gets the same authentication, headers, retries and errors.
package mistral

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	// DefaultServerURL is the public Mistral API root (Python `SERVERS[SERVER_GLOBAL]`).
	DefaultServerURL = "https://api.mistral.ai"
	// DefaultUserAgent is sent when no [WithUserAgent] option is given.
	DefaultUserAgent = "mistral-agents-go-unofficial"

	// EnvAPIKey names the variable the default API key is read from.
	EnvAPIKey = "MISTRAL_API_KEY"
	// EnvAPIURL names the variable the default server URL is read from first.
	EnvAPIURL = "MISTRAL_API_URL"
	// EnvServerURL names the deprecated alias of [EnvAPIURL].
	EnvServerURL = "MISTRAL_SERVER_URL"
)

// APIKeyFunc returns the API key of one request. An empty key sends no Authorization header, for callers whose
// credentials are carried by other headers (the Python client's `api_key=lambda: None`).
type APIKeyFunc func(ctx context.Context) (string, error)

// Client calls the Mistral REST API. It is safe for concurrent use.
type Client struct {
	apiKey             APIKeyFunc
	baseURL            *url.URL
	httpClient         *http.Client
	userAgent          string
	headers            http.Header
	retry              RetryPolicy
	timeout            time.Duration
	firstOutputTimeout time.Duration
	streamIdleTimeout  time.Duration
}

// Option configures a [Client].
type Option func(*clientConfig)

type clientConfig struct {
	apiKey             *string
	apiKeyFunc         APIKeyFunc
	serverURL          *string
	httpClient         *http.Client
	userAgent          string
	headers            http.Header
	retry              RetryPolicy
	timeout            time.Duration
	firstOutputTimeout time.Duration
	streamIdleTimeout  time.Duration
}

// WithAPIKey sets the API key, overriding MISTRAL_API_KEY. An empty key sends no Authorization header.
func WithAPIKey(key string) Option {
	return func(c *clientConfig) { c.apiKey = &key; c.apiKeyFunc = nil }
}

// WithAPIKeyFunc resolves the API key on every request.
func WithAPIKeyFunc(fn APIKeyFunc) Option {
	return func(c *clientConfig) { c.apiKeyFunc = fn; c.apiKey = nil }
}

// WithServerURL sets the API root (for example https://api.mistral.ai), overriding MISTRAL_API_URL and
// MISTRAL_SERVER_URL.
func WithServerURL(serverURL string) Option {
	return func(c *clientConfig) { c.serverURL = &serverURL }
}

// WithHTTPClient sets the HTTP client requests go through. Its Transport carries proxies and request hooks.
func WithHTTPClient(client *http.Client) Option {
	return func(c *clientConfig) { c.httpClient = client }
}

// WithUserAgent sets the User-Agent header.
func WithUserAgent(userAgent string) Option {
	return func(c *clientConfig) { c.userAgent = userAgent }
}

// WithHeader adds a header sent with every request. Per-request headers override it.
func WithHeader(key, value string) Option {
	return func(c *clientConfig) { c.headers.Add(key, value) }
}

// WithHeaders adds caller headers sent with every request, such as identity headers of a completion gateway.
func WithHeaders(headers http.Header) Option {
	return func(c *clientConfig) {
		for key, values := range headers {
			for _, value := range values {
				c.headers.Add(key, value)
			}
		}
	}
}

// WithRetryPolicy replaces the retry policy ([DefaultRetryPolicy] by default).
func WithRetryPolicy(policy RetryPolicy) Option {
	return func(c *clientConfig) { c.retry = policy }
}

// WithMaxAttempts sets how many times a request is sent at most; 1 disables retries.
func WithMaxAttempts(attempts int) Option {
	return func(c *clientConfig) { c.retry.MaxAttempts = attempts }
}

// WithTimeout bounds each attempt of a non-streaming request, body included (Python `timeout_ms`).
// Zero means no limit besides the context.
func WithTimeout(timeout time.Duration) Option {
	return func(c *clientConfig) { c.timeout = timeout }
}

// WithFirstOutputTimeout bounds the time a streaming completion may take to send its first event.
func WithFirstOutputTimeout(timeout time.Duration) Option {
	return func(c *clientConfig) { c.firstOutputTimeout = timeout }
}

// WithStreamIdleTimeout bounds the gap between two events of a streaming completion.
func WithStreamIdleTimeout(timeout time.Duration) Option {
	return func(c *clientConfig) { c.streamIdleTimeout = timeout }
}

// New builds a client. Without options it reads MISTRAL_API_KEY and MISTRAL_API_URL (or MISTRAL_SERVER_URL),
// and falls back to [DefaultServerURL].
func New(opts ...Option) (*Client, error) {
	cfg := clientConfig{headers: http.Header{}, retry: DefaultRetryPolicy()}
	for _, opt := range opts {
		opt(&cfg)
	}

	serverURL, err := resolveServerURL(cfg.serverURL)
	if err != nil {
		return nil, err
	}
	apiKey := cfg.apiKeyFunc
	if apiKey == nil {
		key := os.Getenv(EnvAPIKey)
		if cfg.apiKey != nil {
			key = *cfg.apiKey
		}
		apiKey = func(context.Context) (string, error) { return key, nil }
	}
	httpClient := cfg.httpClient
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	userAgent := cfg.userAgent
	if userAgent == "" {
		userAgent = DefaultUserAgent
	}
	if cfg.retry.MaxAttempts < 1 {
		cfg.retry.MaxAttempts = 1
	}
	return &Client{
		apiKey:             apiKey,
		baseURL:            serverURL,
		httpClient:         httpClient,
		userAgent:          userAgent,
		headers:            cfg.headers,
		retry:              cfg.retry,
		timeout:            cfg.timeout,
		firstOutputTimeout: cfg.firstOutputTimeout,
		streamIdleTimeout:  cfg.streamIdleTimeout,
	}, nil
}

func resolveServerURL(explicit *string) (*url.URL, error) {
	raw := DefaultServerURL
	if explicit != nil && strings.TrimSpace(*explicit) != "" {
		raw = strings.TrimSpace(*explicit)
	} else if fromEnv := envServerURL(); fromEnv != "" {
		// MISTRAL_SERVER_URL often names the /v1 root; request paths carry /v1 themselves.
		raw = strings.TrimSuffix(strings.TrimRight(fromEnv, "/"), "/v1")
	}
	parsed, err := url.Parse(strings.TrimRight(raw, "/"))
	if err != nil {
		return nil, fmt.Errorf("mistral: invalid server URL %q: %w", raw, err)
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return nil, fmt.Errorf("mistral: invalid server URL %q: scheme must be http or https", raw)
	}
	if parsed.Host == "" {
		return nil, errors.New("mistral: invalid server URL: missing host")
	}
	return parsed, nil
}

func envServerURL() string {
	for _, name := range []string{EnvAPIURL, EnvServerURL} {
		if value := strings.TrimSpace(os.Getenv(name)); value != "" {
			return value
		}
	}
	return ""
}

// ServerURL returns the API root the client sends requests to, without a trailing slash.
func (c *Client) ServerURL() string { return c.baseURL.String() }

// HTTPClient returns the HTTP client requests go through.
func (c *Client) HTTPClient() *http.Client { return c.httpClient }

// APIKey resolves the API key requests are sent with; empty when none is configured.
func (c *Client) APIKey(ctx context.Context) (string, error) { return c.apiKey(ctx) }
