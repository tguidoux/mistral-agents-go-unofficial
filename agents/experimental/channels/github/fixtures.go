package github

import (
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels"
)

// Mock GitHub events, for testing inbounds without GitHub (Python github.fixtures): PullRequestFixture,
// PullRequestCommentFixture and IssueFixture. Each returns the event as Triggers delivers it: the webhook it came
// from, GitHub's X-GitHub-Event as event_type, a dedup key built the way Mistral's webhook ingest builds it, and a
// full GitHub payload. The payloads start from GitHub's own examples.

//go:embed payloads/*.json
var payloadFS embed.FS

const (
	templateRepository = "Codertocat/Hello-World"
	defaultRepository  = "acme/api"
	defaultAuthor      = "octocat"
)

var pullOrIssueNumber = regexp.MustCompile(`/(pull|pulls|issues)/(\d+)(?:$|[/#?.])`)

// payload is the template name with repository substituted.
func payload(name, repository string) (map[string]any, error) {
	if strings.Count(repository, "/") != 1 || strings.HasPrefix(repository, "/") || strings.HasSuffix(repository, "/") {
		return nil, fmt.Errorf("repository must be an owner and a name, such as 'acme/api', not %q", repository)
	}
	owner, repo, _ := strings.Cut(repository, "/")
	data, err := payloadFS.ReadFile("payloads/" + name + ".json")
	if err != nil {
		return nil, err
	}
	var body map[string]any
	if err := json.Unmarshal([]byte(strings.ReplaceAll(string(data), templateRepository, repository)), &body); err != nil {
		return nil, err
	}
	renameRepositories(body, repository, owner, repo)
	return body, nil
}

// renameRepositories makes every repository object of the payload (the event's, and a pull request's base and head)
// be repository.
func renameRepositories(value any, repository, owner, name string) {
	switch v := value.(type) {
	case map[string]any:
		if v["full_name"] == repository {
			if ownerObject, ok := v["owner"].(map[string]any); ok {
				v["name"] = name
				v["owner"] = user(ownerObject, owner, false)
			}
		}
		for _, item := range v {
			renameRepositories(item, repository, owner, name)
		}
	case []any:
		for _, item := range v {
			renameRepositories(item, repository, owner, name)
		}
	}
}

// user is the template user renamed to login.
func user(template map[string]any, login string, bot bool) map[string]any {
	copied := map[string]any{}
	for field, value := range template {
		copied[field] = value
	}
	old, _ := template["login"].(string)
	for field, value := range copied {
		if s, ok := value.(string); ok {
			copied[field] = strings.ReplaceAll(s, "/"+old, "/"+login)
		}
	}
	copied["login"] = login
	if bot {
		copied["type"] = "Bot"
	} else {
		copied["type"] = "User"
	}
	return copied
}

// renumber makes every URL of the payload that names the pull request or issue old name new instead.
func renumber(value any, old, new int) any {
	switch v := value.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = renumber(item, old, new)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = renumber(item, old, new)
		}
		return out
	case string:
		if strings.HasPrefix(v, "https://") {
			return pullOrIssueNumber.ReplaceAllStringFunc(v, func(m string) string {
				groups := pullOrIssueNumber.FindStringSubmatch(m)
				if groups[2] == fmt.Sprint(old) {
					return strings.Replace(m, "/"+groups[2], "/"+fmt.Sprint(new), 1)
				}
				return m
			})
		}
	}
	return value
}

// event wraps a payload as the webhook event Triggers delivers.
func event(eventType string, body map[string]any, webhook channels.Webhook, dedupKey string, extra map[string]any) (channels.WebhookEvent, error) {
	if extra != nil {
		merged := map[string]any{}
		for k, v := range body {
			merged[k] = v
		}
		for k, v := range extra {
			merged[k] = v
		}
		body = merged
	}
	if dedupKey == "" {
		// The webhook ingest's key: the webhook's source (the App installation), then GitHub's delivery id.
		installation, _ := body["installation"].(map[string]any)
		id := 1.0
		if installation != nil {
			if n, ok := installation["id"].(float64); ok {
				id = n
			}
		}
		dedupKey = fmt.Sprintf("github:installation:%d:event:%s", int(id), randomHex())
	}
	return channels.WebhookFixture(body, webhook, channels.WithProvider("github"),
		channels.WithEventType(eventType), channels.WithDedupKey(dedupKey))
}

// PullRequestFixtureOptions name the fields of a mock pull_request event.
type PullRequestFixtureOptions struct {
	Action            string
	Number            int
	Repository        string
	Title             string
	Body              string
	Author            string
	AuthorAssociation AuthorAssociation
	AuthorIsBot       bool
	Sender            string
	SenderIsBot       bool
	Draft             bool
	Merged            bool
	Webhook           channels.Webhook
	DedupKey          string
	Extra             map[string]any
}

// PullRequestFixture is a pull_request event (Python github.fixtures.pull_request).
func PullRequestFixture(opts PullRequestFixtureOptions) (channels.WebhookEvent, error) {
	repository := orDefault(opts.Repository, defaultRepository)
	number := orDefaultNumber(opts.Number, 1)
	body, err := payload("pull_request_opened", repository)
	if err != nil {
		return channels.WebhookEvent{}, err
	}
	old := int(numberOf(body["number"]))
	body = renumber(body, old, number).(map[string]any)
	pr, _ := body["pull_request"].(map[string]any)
	body["action"] = orDefault(opts.Action, "opened")
	body["number"] = number
	pr["number"] = number
	pr["title"] = orDefault(opts.Title, "Update the README with new information.")
	pr["body"] = orDefault(opts.Body, "This is a pretty simple change that we need to pull into main.")
	pr["draft"] = opts.Draft
	pr["user"] = user(userTemplate(pr["user"]), orDefault(opts.Author, defaultAuthor), opts.AuthorIsBot)
	pr["author_association"] = string(orDefaultAssociation(opts.AuthorAssociation, AssociationOwner))
	sender := opts.Sender
	senderIsBot := opts.SenderIsBot
	if sender == "" {
		sender = orDefault(opts.Author, defaultAuthor)
		senderIsBot = senderIsBot || opts.AuthorIsBot
	}
	body["sender"] = user(userTemplate(body["sender"]), sender, senderIsBot)
	switch opts.Action {
	case "closed":
		pr["state"] = "closed"
		pr["closed_at"] = pr["updated_at"]
		pr["merged"] = opts.Merged
		if opts.Merged {
			pr["merged_at"] = pr["updated_at"]
			pr["merged_by"] = body["sender"]
		}
	case "synchronize":
		head, _ := pr["head"].(map[string]any)
		body["before"] = strings.Repeat("0", 40)
		body["after"] = head["sha"]
	case "edited":
		body["changes"] = map[string]any{}
	case "labeled", "unlabeled":
		body["label"] = map[string]any{"id": 1, "node_id": "MDU6TGFiZWwx",
			"url": fmt.Sprintf("https://api.github.com/repos/%s/labels/bug", repository), "name": "bug",
			"color": "d73a4a", "default": true, "description": "Something isn't working"}
	case "converted_to_draft":
		pr["draft"] = true
	}
	return event("pull_request", body, opts.Webhook, opts.DedupKey, opts.Extra)
}

// PullRequestCommentFixtureOptions name the fields of a mock comment or review on a pull request.
type PullRequestCommentFixtureOptions struct {
	Kind              PullRequestCommentKind
	Number            int
	Repository        string
	Body              *string
	Author            string
	AuthorAssociation AuthorAssociation
	SenderIsBot       bool
	PullRequestAuthor string
	Path              string
	Line              *int
	ReviewState       ReviewState
	Action            string
	Webhook           channels.Webhook
	DedupKey          string
	Extra             map[string]any
}

// PullRequestCommentFixture is a comment or a review on a pull request (Python
// github.fixtures.pull_request_comment).
func PullRequestCommentFixture(opts PullRequestCommentFixtureOptions) (channels.WebhookEvent, error) {
	repository := orDefault(opts.Repository, defaultRepository)
	kind := orDefault(string(opts.Kind), string(CommentKindComment))
	number := orDefaultNumber(opts.Number, 1)
	var body map[string]any
	var comment map[string]any
	var eventType string
	var err error
	switch PullRequestCommentKind(kind) {
	case CommentKindComment:
		body, err = payload("issue_comment_created", repository)
		if err != nil {
			return channels.WebhookEvent{}, err
		}
		issue, _ := body["issue"].(map[string]any)
		body = renumber(body, int(numberOf(issue["number"])), number).(map[string]any)
		issue, _ = body["issue"].(map[string]any)
		issue["number"] = number
		issue["user"] = user(userTemplate(issue["user"]), orDefault(opts.PullRequestAuthor, defaultAuthor), false)
		issueURL, _ := issue["html_url"].(string)
		prURL := strings.Replace(issueURL, fmt.Sprintf("/issues/%d", number), fmt.Sprintf("/pull/%d", number), 1)
		issue["html_url"] = prURL
		issue["pull_request"] = map[string]any{
			"url": fmt.Sprintf("https://api.github.com/repos/%s/pulls/%d", repository, number), "html_url": prURL,
			"diff_url": prURL + ".diff", "patch_url": prURL + ".patch", "merged_at": nil}
		comment, _ = body["comment"].(map[string]any)
		commentURL, _ := comment["html_url"].(string)
		comment["html_url"] = strings.Replace(commentURL, fmt.Sprintf("/issues/%d", number),
			fmt.Sprintf("/pull/%d", number), 1)
		eventType = "issue_comment"
		body["action"] = orDefault(opts.Action, "created")
	case CommentKindReviewComment:
		body, err = payload("pull_request_review_comment_created", repository)
		if err != nil {
			return channels.WebhookEvent{}, err
		}
		pr, _ := body["pull_request"].(map[string]any)
		body = renumber(body, int(numberOf(pr["number"])), number).(map[string]any)
		pr, _ = body["pull_request"].(map[string]any)
		pr["number"] = number
		pr["user"] = user(userTemplate(pr["user"]), orDefault(opts.PullRequestAuthor, defaultAuthor), false)
		comment, _ = body["comment"].(map[string]any)
		comment["path"] = orDefault(opts.Path, "README.md")
		if opts.Line != nil {
			comment["line"] = *opts.Line
			comment["original_line"] = *opts.Line
		} else {
			comment["line"] = nil
			comment["original_line"] = nil
		}
		eventType = "pull_request_review_comment"
		body["action"] = orDefault(opts.Action, "created")
	case CommentKindReview:
		body, err = payload("pull_request_review_submitted", repository)
		if err != nil {
			return channels.WebhookEvent{}, err
		}
		pr, _ := body["pull_request"].(map[string]any)
		body = renumber(body, int(numberOf(pr["number"])), number).(map[string]any)
		pr, _ = body["pull_request"].(map[string]any)
		pr["number"] = number
		pr["user"] = user(userTemplate(pr["user"]), orDefault(opts.PullRequestAuthor, defaultAuthor), false)
		comment, _ = body["review"].(map[string]any)
		comment["state"] = orDefault(string(opts.ReviewState), string(ReviewCommented))
		eventType = "pull_request_review"
		body["action"] = orDefault(opts.Action, "submitted")
	default:
		return channels.WebhookEvent{}, fmt.Errorf("kind must be 'comment', 'review_comment' or 'review', not %q", kind)
	}
	// GitHub sends an empty comment as "" and a review with no summary as null.
	text := "Looks good to me."
	if opts.Body != nil {
		text = *opts.Body
	}
	if text == "" {
		if PullRequestCommentKind(kind) == CommentKindReview {
			comment["body"] = nil
		} else {
			comment["body"] = ""
		}
	} else {
		comment["body"] = text
	}
	comment["user"] = user(userTemplate(comment["user"]), orDefault(opts.Author, defaultAuthor), opts.SenderIsBot)
	comment["author_association"] = string(orDefaultAssociation(opts.AuthorAssociation, AssociationOwner))
	body["sender"] = user(userTemplate(body["sender"]), orDefault(opts.Author, defaultAuthor), opts.SenderIsBot)
	return event(eventType, body, opts.Webhook, opts.DedupKey, opts.Extra)
}

// IssueFixtureOptions name the fields of a mock issues event.
type IssueFixtureOptions struct {
	Action            string
	Number            int
	Repository        string
	Title             string
	Body              string
	Author            string
	AuthorAssociation AuthorAssociation
	AuthorIsBot       bool
	Sender            string
	SenderIsBot       bool
	Webhook           channels.Webhook
	DedupKey          string
	Extra             map[string]any
}

// IssueFixture is an issues event (Python github.fixtures.issue).
func IssueFixture(opts IssueFixtureOptions) (channels.WebhookEvent, error) {
	repository := orDefault(opts.Repository, defaultRepository)
	body, err := payload("issues_opened", repository)
	if err != nil {
		return channels.WebhookEvent{}, err
	}
	issue, _ := body["issue"].(map[string]any)
	number := orDefaultNumber(opts.Number, 1)
	body = renumber(body, int(numberOf(issue["number"])), number).(map[string]any)
	issue, _ = body["issue"].(map[string]any)
	body["action"] = orDefault(opts.Action, "opened")
	issue["number"] = number
	issue["title"] = orDefault(opts.Title, "Spelling error in the README file")
	issue["body"] = orDefault(opts.Body, "It looks like you accidentally spelled 'commit' with two 't's.")
	issue["user"] = user(userTemplate(issue["user"]), orDefault(opts.Author, defaultAuthor), opts.AuthorIsBot)
	issue["author_association"] = string(orDefaultAssociation(opts.AuthorAssociation, AssociationOwner))
	sender := opts.Sender
	senderIsBot := opts.SenderIsBot
	if sender == "" {
		sender = orDefault(opts.Author, defaultAuthor)
		senderIsBot = senderIsBot || opts.AuthorIsBot
	}
	body["sender"] = user(userTemplate(body["sender"]), sender, senderIsBot)
	if opts.Action == "closed" {
		issue["state"] = "closed"
		issue["closed_at"] = issue["updated_at"]
	}
	return event("issues", body, opts.Webhook, opts.DedupKey, opts.Extra)
}

// orDefaultNumber is value, or the default when it is zero.
func orDefaultNumber(value, fallback int) int {
	if value == 0 {
		return fallback
	}
	return value
}

// numberOf is a payload number, as JSON decodes it (float64) or as a fixture sets it (int).
func numberOf(value any) float64 {
	switch n := value.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	}
	return 0
}

func orDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

func orDefaultAssociation(value, fallback AuthorAssociation) AuthorAssociation {
	if value == "" {
		return fallback
	}
	return value
}

func userTemplate(value any) map[string]any {
	u, _ := value.(map[string]any)
	return u
}

// randomHex is a new random identifier, for a fixture's default dedup key.
func randomHex() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "00000000000000000000000000000000"
	}
	return hex.EncodeToString(buf)
}
