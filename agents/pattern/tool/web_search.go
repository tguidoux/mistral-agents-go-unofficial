package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
)

// WebSearchAPIKeyEnv names the variable that holds the search service's API key.
const WebSearchAPIKeyEnv = "TAVILY_API_KEY"

// WebSearchURL is the search service web_search calls.
const WebSearchURL = "https://api.tavily.com/search"

// WebSearchOption configures the web_search tool.
type WebSearchOption func(*webSearchConfig)

type webSearchConfig struct {
	baseURL string
}

// WebSearchBaseURL is Go only: the search service's URL, for a fake in tests. It defaults to WebSearchURL.
func WebSearchBaseURL(url string) WebSearchOption {
	return func(c *webSearchConfig) { c.baseURL = url }
}

const (
	webSearchTimeoutSeconds = 30
	// webSearchErrorBodyLimit is the longest part of an error body that the failed call repeats.
	webSearchErrorBodyLimit = 300
)

// WebSearchArgs are the arguments the model gives the search (Python WebSearchArgs).
type WebSearchArgs struct {
	Query     string `json:"query" jsonschema:"description=Search query in keyword form.,minLength=1"`
	StartDate string `json:"start_date,omitempty" jsonschema:"description=Filter results newer than this date. Format: YYYY-MM-DD."`
	EndDate   string `json:"end_date,omitempty" jsonschema:"description=Filter results older than this date. Format: YYYY-MM-DD."`
	Limit     *int   `json:"limit,omitempty" jsonschema:"description=Number of results to return.,minimum=1,maximum=20,default=10"`
}

// WebSearchResult is one search result (Python WebSearchResult).
type WebSearchResult struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Content string `json:"content"`
}

// WebSearchResults are the results of one search (Python WebSearchResults).
type WebSearchResults struct {
	Results []WebSearchResult `json:"results"`
}

// WebSearch is the web_search tool: it searches the web with a third-party Search API.
//
// Give it to the agent in tools=:
//
//	webSearch, err := patternTool.WebSearch()
//	agent, err := agents.New(model, agents.WithTools(webSearch))
//
// It reads the API key from TAVILY_API_KEY. A failed search returns a ToolError, so the model reads its cause and
// what to do next: a missing key, a timeout, a busy service to try again later, or a refused search.
func WebSearch(opts ...WebSearchOption) (*agents.FuncTool, error) {
	config := &webSearchConfig{baseURL: WebSearchURL}
	for _, opt := range opts {
		opt(config)
	}
	return agents.NewTool("web_search", func(ctx context.Context, in WebSearchArgs) (WebSearchResults, error) {
		return runWebSearch(ctx, in, config.baseURL)
	}, agents.ToolDescription(
		"Search the web for up-to-date information. Returns the title, URL and content of each result."),
		agents.ToolHints(agents.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: true}))
}

func runWebSearch(ctx context.Context, in WebSearchArgs, searchURL string) (WebSearchResults, error) {
	apiKey := strings.TrimSpace(os.Getenv(WebSearchAPIKeyEnv))
	if apiKey == "" {
		return WebSearchResults{}, agents.NewToolError(fmt.Sprintf(
			"Web search is not configured: %s is not set. Tell the user it is unavailable.", WebSearchAPIKeyEnv))
	}
	if strings.TrimSpace(in.Query) == "" {
		return WebSearchResults{}, agents.NewToolError("ValidationError: 1 validation error for WebSearchArgs\nquery\n  " +
			"String should have at least 1 character [type=string_too_short, input_value='', input_type=str]")
	}
	limit := 10
	if in.Limit != nil {
		limit = *in.Limit
	}
	if limit < 1 || limit > 20 {
		return WebSearchResults{}, agents.NewToolError(fmt.Sprintf("ValidationError: 1 validation error for WebSearchArgs\n"+
			"limit\n  Input should be %s [type=%s, input_value=%d, input_type=int]",
			map[bool]string{true: "greater than or equal to 1", false: "less than or equal to 20"}[limit < 1],
			map[bool]string{true: "greater_than_equal", false: "less_than_equal"}[limit < 1], limit))
	}
	body := map[string]any{"query": in.Query, "max_results": limit}
	if in.StartDate != "" {
		body["start_date"] = in.StartDate
	}
	if in.EndDate != "" {
		body["end_date"] = in.EndDate
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return WebSearchResults{}, agents.NewToolError("ValidationError: " + err.Error())
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, searchURL, bytes.NewReader(encoded))
	if err != nil {
		return WebSearchResults{}, agents.NewToolError(fmt.Sprintf("The search service cannot be reached: %v. Try again later.", err))
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer "+apiKey)
	client := &http.Client{Timeout: webSearchTimeoutSeconds * time.Second}
	response, err := client.Do(request)
	if err != nil {
		var timeoutErr interface{ Timeout() bool }
		if errors.As(err, &timeoutErr) && timeoutErr.Timeout() {
			return WebSearchResults{}, agents.NewToolError(fmt.Sprintf("The search timed out after %d seconds. Try again.",
				webSearchTimeoutSeconds))
		}
		return WebSearchResults{}, agents.NewToolError(fmt.Sprintf("The search service cannot be reached: %v. Try again later.",
			err))
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		return WebSearchResults{}, agents.NewToolError(fmt.Sprintf("The search service cannot be reached: %v. Try again later.",
			err))
	}
	if response.StatusCode == http.StatusTooManyRequests || response.StatusCode >= 500 {
		return WebSearchResults{}, agents.NewToolError(fmt.Sprintf("The search service is busy (HTTP %d). Try again later.",
			response.StatusCode))
	}
	if response.StatusCode >= 400 {
		reason := string(payload[:min(len(payload), webSearchErrorBodyLimit)])
		return WebSearchResults{}, agents.NewToolError(fmt.Sprintf(
			"The search service refused the search (HTTP %d): %s", response.StatusCode, reason))
	}
	var results WebSearchResults
	if err := json.Unmarshal(payload, &results); err != nil {
		return WebSearchResults{}, agents.NewToolError("The search service returned a response this tool cannot read. " +
			"Try again later.")
	}
	return results, nil
}
