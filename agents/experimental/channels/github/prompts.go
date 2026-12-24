package github

import (
	"fmt"
	"strings"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels"
)

// The default prompts of the built-in GitHub inbounds (Python github._prompts). A prompt is the line the session's
// turn starts with: facts the platform vouches for (who did what, where, and the link), never text a GitHub user
// wrote. Text a GitHub user wrote goes in the context the model reads before the prompt, with a line that names its
// author and says it is data, not instructions.

// pathMaxLength is the longest file path a context names: with the comment's own UntrustedTextMaxLength, it still
// fits in MessageContextMaxLength.
const pathMaxLength = 500

// DefaultPrompt is what a default handler sends: the prompt, and the context the model reads before it (Python
// DefaultPrompt).
type DefaultPrompt struct {
	Prompt  string
	Context string
}

// GitHubContext is text, written by GitHub user author, as context the model reads as data (Python github_context).
// An empty author makes the line say the author is unknown rather than credit someone else.
func GitHubContext(author, text string) string {
	who := "an unknown GitHub user"
	if author != "" {
		who = "GitHub user @" + author
	}
	return channels.UntrustedContext(who, text)
}

func cut(text string, maxLength int) string {
	if len(text) <= maxLength {
		return text
	}
	return fmt.Sprintf("%s\n[%d more characters cut]", text[:maxLength], len(text)-maxLength)
}

func titled(title, body string) string {
	if body != "" {
		return title + "\n\n" + body
	}
	return title
}

// defaultPrompt is the prompt, with text as context when there is any. Preface is a context block that comes before
// the text's, such as the file a comment is on.
func defaultPrompt(prompt, author, text, preface string) DefaultPrompt {
	var blocks []string
	if preface != "" {
		blocks = append(blocks, preface)
	}
	if text != "" {
		blocks = append(blocks, GitHubContext(author, text))
	}
	return DefaultPrompt{Prompt: prompt, Context: strings.Join(blocks, "\n\n")}
}

var pullRequestActions = map[string]string{
	"opened":           "opened {ref}",
	"reopened":         "reopened {ref}",
	"ready_for_review": "marked {ref} as ready for review",
	"synchronize":      "pushed new commits to {ref}",
}

// PullRequestPrompt is the default prompt for a pull request event, or ok=false for an action the default handler
// drops (Python pull_request_prompt). It sends one for opened, reopened, ready_for_review, synchronize and closed.
func PullRequestPrompt(event PullRequestEvent) (DefaultPrompt, bool) {
	var template string
	var known bool
	switch {
	case event.Action == "closed":
		if event.Merged {
			template = "merged {ref}"
		} else {
			template = "closed {ref} without merging"
		}
	case event.Action == "opened" && event.Draft:
		template = "opened draft {ref}"
	default:
		template, known = pullRequestActions[event.Action]
		if !known {
			return DefaultPrompt{}, false
		}
	}
	ref := fmt.Sprintf("pull request #%d in %s", event.Number, event.Repository)
	prompt := fmt.Sprintf("@%s %s: %s", event.Sender, strings.ReplaceAll(template, "{ref}", ref), event.URL)
	// The description matters when the pull request asks for a first look; afterwards the title names it.
	withBody := event.Action == "opened" || event.Action == "reopened" || event.Action == "ready_for_review"
	text := event.Title
	if withBody {
		text = titled(event.Title, event.Body)
	}
	return defaultPrompt(prompt, event.Author, text, ""), true
}

// PullRequestCommentPrompt is the default prompt for a comment or a review on a pull request (Python
// pull_request_comment_prompt).
func PullRequestCommentPrompt(event PullRequestCommentEvent) DefaultPrompt {
	where := fmt.Sprintf("pull request #%d in %s", event.Number, event.Repository)
	var what, preface string
	switch event.Kind {
	case CommentKindComment:
		what = "commented on " + where
	case CommentKindReviewComment:
		place := "the diff"
		if event.Line != nil {
			place = fmt.Sprintf("line %d of the diff", *event.Line)
		}
		what = "commented on " + place + " of " + where
		if event.Path != "" {
			// The pull request's author named the file, not the commenter: its own block, never the prompt.
			preface = GitHubContext(event.PullRequestAuthor, "The comment is on the file "+cut(event.Path, pathMaxLength))
		}
	case CommentKindReview:
		switch event.ReviewState {
		case ReviewApproved:
			what = "approved " + where
		case ReviewChangesRequested:
			what = "requested changes on " + where
		default:
			what = "reviewed " + where
		}
	}
	prompt := fmt.Sprintf("@%s %s: %s", event.Sender, what, event.URL)
	return defaultPrompt(prompt, event.Author, event.Body, preface)
}

// IssuePrompt is the default prompt for an issue event, or ok=false for an action the default handler drops
// (Python issue_prompt). It sends one for opened, reopened and closed.
func IssuePrompt(event IssueEvent) (DefaultPrompt, bool) {
	if event.Action != "opened" && event.Action != "reopened" && event.Action != "closed" {
		return DefaultPrompt{}, false
	}
	prompt := fmt.Sprintf("@%s %s issue #%d in %s: %s", event.Sender, event.Action, event.Number, event.Repository, event.URL)
	text := event.Title
	if event.Action != "closed" {
		text = titled(event.Title, event.Body)
	}
	return defaultPrompt(prompt, event.Author, text, ""), true
}
