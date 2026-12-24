package tests

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	patternTool "github.com/tguidoux/mistral-agents-go-unofficial/agents/pattern/tool"
)

// proxyServer is an egress proxy that forwards to origin and counts the requests it saw.
func proxyServer(t *testing.T, origin *httptest.Server) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Host == "" {
			// A request a client sent directly, not through the proxy.
			w.WriteHeader(http.StatusForbidden)
			return
		}
		// The proxy forwards the request as it is, redirects included, so the tool sees them.
		transport := &http.Transport{}
		defer transport.CloseIdleConnections()
		forward, err := http.NewRequest(http.MethodGet, "http://"+r.URL.Host+r.URL.RequestURI(), nil)
		require.NoError(t, err)
		for key, values := range r.Header {
			for _, value := range values {
				forward.Header.Add(key, value)
			}
		}
		response, err := (&http.Client{Transport: transport, CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		}}).Do(forward)
		if err != nil {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		defer response.Body.Close()
		for key, values := range response.Header {
			for _, value := range values {
				w.Header().Add(key, value)
			}
		}
		w.WriteHeader(response.StatusCode)
		_, _ = io.Copy(w, response.Body)
	}))
	t.Cleanup(proxy.Close)
	return proxy, &hits
}

func setProxy(t *testing.T, url string) {
	t.Helper()
	t.Setenv(patternTool.WebFetchEgressProxyEnv, url)
}

// callWebFetch runs the tool as the harness does: a ToolError becomes the failed result the model reads.
func callWebFetch(t *testing.T, arguments string) agents.ToolResult {
	t.Helper()
	tool, err := patternTool.WebFetch()
	require.NoError(t, err)
	value, err := tool.Call(context.Background(), nil, json.RawMessage(arguments))
	if err != nil {
		result, convErr := agents.FailedToolResult(err, agents.ToolErrorsShow)
		require.NoError(t, convErr)
		return result
	}
	encoded, err := json.Marshal(value)
	require.NoError(t, err)
	return agents.ToolResult{Content: agents.ContentBlocks{agents.TextBlock(string(encoded))},
		StructuredContent: encoded}
}

func TestWebFetchConvertsHTMLToMarkdown(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, `<!doctype html><html><head><title>T</title><style>p{}</style></head><body>
			<h1>Title</h1><p>Hello <strong>world</strong> &amp; <a href="/x">link</a></p>
			<ul><li>one</li><li>two</li></ul><script>alert(1)</script>
			<h2>Sub</h2><pre>line
  two</pre></body></html>`)
	}))
	defer origin.Close()
	proxy, hits := proxyServer(t, origin)
	setProxy(t, proxy.URL)

	result := callWebFetch(t, `{"url": "`+origin.URL+`/page"}`)
	assert.False(t, result.IsError)
	assert.Equal(t, int32(1), hits.Load(), "the request goes through the proxy")
	var fetched patternTool.WebFetchResult
	require.NoError(t, json.Unmarshal([]byte(result.Content.Text()), &fetched))
	assert.Equal(t, origin.URL+"/page", fetched.URL)
	assert.Equal(t, "text/html; charset=utf-8", fetched.ContentType)
	assert.False(t, fetched.WasTruncated)
	assert.Contains(t, fetched.Content, "# Title")
	assert.Contains(t, fetched.Content, "Hello **world** & [link](/x)")
	assert.Contains(t, fetched.Content, "- one\n- two")
	assert.Contains(t, fetched.Content, "## Sub")
	assert.Contains(t, fetched.Content, "```\nline\n  two\n```")
	assert.NotContains(t, fetched.Content, "alert(1)")
	assert.NotContains(t, fetched.Content, "p{}")
}

func TestWebFetchNormalizesURLAndTimeout(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = io.WriteString(w, "plain")
	}))
	defer origin.Close()
	proxy, _ := proxyServer(t, origin)
	setProxy(t, proxy.URL)

	result := callWebFetch(t, `{"url": "`+origin.URL+`/x"}`)
	assert.False(t, result.IsError, result.Content.Text())
	assert.Contains(t, result.Content.Text(), `"content":"plain"`)

	for _, arguments := range []string{
		`{"url": "  "}`,
		`{"url": "ftp://example.com/x"}`,
		`{"url": "example.com", "timeout": 0}`,
		`{"url": "example.com", "timeout": 121}`,
	} {
		result := callWebFetch(t, arguments)
		assert.True(t, result.IsError, arguments)
		assert.True(t, strings.HasPrefix(result.Content.Text(), "ValidationError: "), result.Content.Text())
	}
}

func TestWebFetchRefusesWithoutProxy(t *testing.T) {
	setProxy(t, "")
	result := callWebFetch(t, `{"url": "https://example.com"}`)
	assert.True(t, result.IsError)
	assert.Contains(t, result.Content.Text(), "Web fetch is not configured: AGENTS_SDK_WEB_FETCH_EGRESS_PROXY_URL is not set")

	setProxy(t, "://not a url")
	result = callWebFetch(t, `{"url": "https://example.com"}`)
	assert.True(t, result.IsError)
	assert.Contains(t, result.Content.Text(), "is not a valid proxy URL")
}

func TestWebFetchHTTPErrors(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/gone":
			w.WriteHeader(http.StatusNotFound)
		case "/busy":
			w.WriteHeader(http.StatusTooManyRequests)
		case "/down":
			w.WriteHeader(http.StatusBadGateway)
		case "/refused":
			w.WriteHeader(http.StatusForbidden)
		case "/pdf":
			w.Header().Set("Content-Type", "application/pdf")
			_, _ = io.WriteString(w, "%PDF-1.4")
		case "/binary":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte{0, 1, 2, 3})
		case "/encoding":
			w.Header().Set("Content-Type", "text/plain")
			w.Header().Set("Content-Encoding", "br")
			_, _ = io.WriteString(w, "x")
		case "/redirect":
			http.Redirect(w, r, "/redirect", http.StatusFound)
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer origin.Close()
	proxy, _ := proxyServer(t, origin)
	setProxy(t, proxy.URL)

	cases := map[string]string{
		"/gone":     "the page does not exist (HTTP 404). Try another URL.",
		"/busy":     "the site is busy (HTTP 429). Try again later.",
		"/down":     "the site is busy (HTTP 502). Try again later.",
		"/refused":  "the request was refused (HTTP 403).",
		"/pdf":      "its content type 'application/pdf' is not supported",
		"/binary":   "its content is binary, not text",
		"/encoding": "the site sent the content encoding 'br'",
		"/redirect": "more than 3 redirects.",
	}
	for path, message := range cases {
		result := callWebFetch(t, `{"url": "`+origin.URL+path+`"}`)
		assert.True(t, result.IsError, path)
		assert.Contains(t, result.Content.Text(), message, path)
	}
}

func TestWebFetchGzipAndTruncation(t *testing.T) {
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		switch r.URL.Path {
		case "/gzip":
			w.Header().Set("Content-Encoding", "gzip")
			writer := gzip.NewWriter(w)
			_, _ = io.WriteString(writer, "compressed text")
			_ = writer.Close()
		case "/truncated":
			w.Header().Set("Content-Encoding", "gzip")
			writer := gzip.NewWriter(w)
			_, _ = io.WriteString(writer, strings.Repeat("a", 200_000))
			_ = writer.Close()
		case "/big":
			_, _ = io.WriteString(w, strings.Repeat("é", 70_000))
		}
	}))
	defer origin.Close()
	proxy, _ := proxyServer(t, origin)
	setProxy(t, proxy.URL)

	result := callWebFetch(t, `{"url": "`+origin.URL+`/gzip"}`)
	assert.False(t, result.IsError, result.Content.Text())
	assert.Contains(t, result.Content.Text(), `"content":"compressed text"`)

	result = callWebFetch(t, `{"url": "`+origin.URL+`/truncated"}`)
	assert.False(t, result.IsError, result.Content.Text())
	var fetched patternTool.WebFetchResult
	require.NoError(t, json.Unmarshal([]byte(result.Content.Text()), &fetched))
	assert.True(t, fetched.WasTruncated)
	assert.True(t, strings.HasSuffix(fetched.Content, "\n\n[Content truncated due to size limit]"))
	assert.Len(t, []rune(fetched.Content), 120_000+len([]rune("\n\n[Content truncated due to size limit]")))
}
