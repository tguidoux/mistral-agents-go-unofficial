package github

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels"
)

// defaultClient bounds a call when the caller's context has no deadline, so a provider that stops answering cannot
// hang a delivery.
var defaultClient = &http.Client{Timeout: 30 * time.Second}

// The GitHub outbound (Python channels.Outbound, applied to a pull request or an issue conversation): posts the
// model's messages as comments, each ending with the agent's mark so that they do not come back to it as events.
// Its cards take no clicks: GitHub has no buttons, so the class is not interactive and an approval is only shown.

// GitHubAPI is the GitHub API an outbound posts with. The zero value uses api.github.com over net/http; a test
// passes a fake.
type GitHubAPI interface {
	// CreateComment posts a comment on an issue or a pull request conversation, and returns its URL.
	CreateComment(ctx context.Context, token, repository string, number int, body string) (string, error)
}

// HTTPGitHubAPI is the GitHub API over net/http.
type HTTPGitHubAPI struct {
	// BaseURL is the API's root; the zero value is https://api.github.com.
	BaseURL string
	// Client is the HTTP client; the zero value uses a client with a 30-second timeout.
	Client *http.Client
}

// CreateComment posts to repos/{repository}/issues/{number}/comments.
func (a *HTTPGitHubAPI) CreateComment(ctx context.Context, token, repository string, number int, body string) (string, error) {
	base := a.BaseURL
	if base == "" {
		base = "https://api.github.com"
	}
	client := a.Client
	if client == nil {
		client = defaultClient
	}
	data, err := json.Marshal(map[string]any{"body": body})
	if err != nil {
		return "", err
	}
	url := fmt.Sprintf("%s/repos/%s/issues/%d/comments", base, repository, number)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/vnd.github+json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("GitHub returned HTTP %d", resp.StatusCode)
	}
	var comment struct {
		HTMLURL string `json:"html_url"`
	}
	if err := json.Unmarshal(payload, &comment); err != nil {
		return "", err
	}
	return comment.HTMLURL, nil
}

// Comments posts a session's messages as comments on a pull request's or an issue's conversation (Python
// channels.Outbound on a GitHub conversation). Each comment ends with the agent's mark.
type Comments struct {
	channels.OutboundBase
	// Repository is the repository's full name, such as "acme/api".
	Repository string
	// Number is the pull request's or the issue's number.
	Number int
	// Token is the token the outbound posts with. Name a secret, never put a credential in a field.
	Token string
	// API posts the comments; the zero value uses the GitHub API.
	API GitHubAPI
	// AgentName is the agent whose mark ends each comment.
	AgentName string
}

// NewComments returns a Comments outbound on repository's pull request or issue number, posting with token.
func NewComments(repository string, number int, token string, opts ...CommentsOption) *Comments {
	c := &Comments{Repository: repository, Number: number, Token: token}
	c.OutboundType = "github.comments"
	for _, opt := range opts {
		opt(c)
	}
	return c
}

// CommentsOption configures a Comments outbound.
type CommentsOption func(*Comments)

// WithGitHubAPI sets the GitHub API the outbound posts with.
func WithGitHubAPI(api GitHubAPI) CommentsOption { return func(c *Comments) { c.API = api } }

// WithAgentName sets the agent whose mark ends each comment.
func WithAgentName(name string) CommentsOption { return func(c *Comments) { c.AgentName = name } }

// ClassPath is the registry key of the class.
func (c *Comments) ClassPath() string {
	return "mistralai.agents.experimental.channels.github:Comments"
}

// Fields adds the outbound's own fields to the base's.
func (c *Comments) Fields() (map[string]json.RawMessage, error) {
	fields := map[string]json.RawMessage{}
	put := func(name string, value any) error {
		encoded, err := json.Marshal(value)
		if err != nil {
			return err
		}
		fields[name] = encoded
		return nil
	}
	if c.OutboundID != "" {
		if err := put("id", c.OutboundID); err != nil {
			return nil, err
		}
	}
	for name, value := range map[string]any{"repository": c.Repository, "number": c.Number, "token": c.Token,
		"agent_name": c.AgentName} {
		if err := put(name, value); err != nil {
			return nil, err
		}
	}
	return fields, nil
}

// OnMessage posts the model's message as a comment ending with the agent's mark.
func (c *Comments) OnMessage(ctx channels.OutboundContext, message agents.MessageEntry) error {
	if message.Role != agents.RoleAssistant {
		return nil
	}
	body := message.Text() + "\n" + AgentMarker(c.AgentName)
	_, err := c.api().CreateComment(context.Background(), c.Token, c.Repository, c.Number, body)
	return err
}

func (c *Comments) api() GitHubAPI {
	if c.API != nil {
		return c.API
	}
	return &HTTPGitHubAPI{}
}

func init() {
	channels.RegisterOutbound("mistralai.agents.experimental.channels.github:Comments", rebuildComments)
}

func rebuildComments(fields map[string]json.RawMessage) (channels.Outbound, error) {
	c := NewComments("", 0, "")
	for name, target := range map[string]any{"id": &c.OutboundID, "repository": &c.Repository, "token": &c.Token,
		"agent_name": &c.AgentName} {
		if raw, ok := fields[name]; ok {
			if err := json.Unmarshal(raw, target); err != nil {
				return nil, err
			}
		}
	}
	if raw, ok := fields["number"]; ok {
		if err := json.Unmarshal(raw, &c.Number); err != nil {
			return nil, err
		}
	}
	return c, nil
}
