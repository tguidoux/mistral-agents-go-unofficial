package tests

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	patternTool "github.com/tguidoux/mistral-agents-go-unofficial/agents/pattern/tool"
)

func callWebSearch(t *testing.T, baseURL, arguments string) agents.ToolResult {
	t.Helper()
	tool, err := patternTool.WebSearch(patternTool.WebSearchBaseURL(baseURL))
	require.NoError(t, err)
	value, err := tool.Call(context.Background(), nil, json.RawMessage(arguments))
	if err != nil {
		result, convErr := agents.FailedToolResult(err, agents.ToolErrorsShow)
		require.NoError(t, convErr)
		return result
	}
	encoded, err := json.Marshal(value)
	require.NoError(t, err)
	return agents.ToolResult{Content: agents.ContentBlocks{agents.TextBlock(string(encoded))}, StructuredContent: encoded}
}

func TestWebSearchPostsQueryAndLimit(t *testing.T) {
	var received map[string]any
	var authorization string
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization = r.Header.Get("Authorization")
		body, _ := io.ReadAll(r.Body)
		require.NoError(t, json.Unmarshal(body, &received))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"results":[{"title":"T","url":"https://a","content":"c"}]}`)
	}))
	defer service.Close()
	tool, err := patternTool.WebSearch(patternTool.WebSearchBaseURL(service.URL))
	require.NoError(t, err)
	t.Setenv(patternTool.WebSearchAPIKeyEnv, " key ")

	value, err := tool.Call(context.Background(), nil, json.RawMessage(
		`{"query":"openaws","start_date":"2026-01-01","limit":3}`))
	require.NoError(t, err)
	assert.Equal(t, "Bearer key", authorization)
	assert.Equal(t, "openaws", received["query"])
	assert.Equal(t, float64(3), received["max_results"])
	assert.Equal(t, "2026-01-01", received["start_date"])
	assert.NotContains(t, received, "end_date", "an absent date is not sent")
	results, ok := value.(patternTool.WebSearchResults)
	require.True(t, ok, "%T", value)
	assert.Equal(t, []patternTool.WebSearchResult{{Title: "T", URL: "https://a", Content: "c"}}, results.Results)
}

func TestWebSearchDefaultsLimit(t *testing.T) {
	var received map[string]any
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &received)
		_, _ = io.WriteString(w, `{"results":[]}`)
	}))
	defer service.Close()
	tool, err := patternTool.WebSearch(patternTool.WebSearchBaseURL(service.URL))
	require.NoError(t, err)
	t.Setenv(patternTool.WebSearchAPIKeyEnv, "k")
	_, err = tool.Call(context.Background(), nil, json.RawMessage(`{"query":"x"}`))
	require.NoError(t, err)
	assert.Equal(t, float64(10), received["max_results"])
}

func TestWebSearchErrors(t *testing.T) {
	// Every call goes to a fake service: no test reaches the real one.
	fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer fake.Close()
	t.Setenv(patternTool.WebSearchAPIKeyEnv, "")
	result := callWebSearch(t, fake.URL, `{"query":"x"}`)
	assert.True(t, result.IsError)
	assert.Contains(t, result.Content.Text(), "Web search is not configured: TAVILY_API_KEY is not set")

	t.Setenv(patternTool.WebSearchAPIKeyEnv, "k")
	for _, arguments := range []string{`{"query":""}`, `{"query":"x","limit":0}`, `{"query":"x","limit":21}`} {
		result := callWebSearch(t, fake.URL, arguments)
		assert.True(t, result.IsError, arguments)
		assert.Contains(t, result.Content.Text(), "ValidationError", arguments)
	}

	statuses := map[int]string{
		http.StatusTooManyRequests: "The search service is busy (HTTP 429). Try again later.",
		http.StatusBadGateway:      "The search service is busy (HTTP 502). Try again later.",
		http.StatusUnauthorized:    "The search service refused the search (HTTP 401): nope",
	}
	for status, message := range statuses {
		service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = io.WriteString(w, "nope")
		}))
		tool, err := patternTool.WebSearch(patternTool.WebSearchBaseURL(service.URL))
		require.NoError(t, err)
		_, err = tool.Call(context.Background(), nil, json.RawMessage(`{"query":"x"}`))
		require.Error(t, err)
		var toolError *agents.ToolError
		require.ErrorAs(t, err, &toolError)
		assert.Contains(t, toolError.Message, message)
		service.Close()
	}

	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "not json")
	}))
	defer service.Close()
	tool, err := patternTool.WebSearch(patternTool.WebSearchBaseURL(service.URL))
	require.NoError(t, err)
	_, err = tool.Call(context.Background(), nil, json.RawMessage(`{"query":"x"}`))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "cannot read")
	assert.True(t, strings.Contains(err.Error(), "Try again later"))
}
