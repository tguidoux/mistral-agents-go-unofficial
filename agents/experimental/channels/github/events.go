// Package github ports the built-in GitHub inbounds (Python
// mistralai.agents.experimental.channels.github): pull requests, the comments and reviews on them, and issues.
//
// Declare them with a webhook your repository, organization or GitHub App sends its events to. Both reach one
// session per pull request: PRKey names it. PullRequests starts it; a comment only continues it. They receive only
// the events of the repository's owner, members and collaborators, and of bots: on a public repository, anyone
// else's never reach the agent. What the agent writes ends with its hidden mark, AgentMarker, and never comes back
// to it.
package github

import (
	"fmt"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels"
)

// PullRequestCommentKind is which kind of comment: one in the conversation, one on a line of the diff, or a
// submitted review (Python PullRequestCommentKind).
type PullRequestCommentKind string

// The comment kinds.
const (
	CommentKindComment       PullRequestCommentKind = "comment"
	CommentKindReviewComment PullRequestCommentKind = "review_comment"
	CommentKindReview        PullRequestCommentKind = "review"
)

// ReviewState is the state of a pull request review, as GitHub's webhook spells it (Python ReviewState).
type ReviewState string

// The review states.
const (
	ReviewApproved         ReviewState = "approved"
	ReviewChangesRequested ReviewState = "changes_requested"
	ReviewCommented        ReviewState = "commented"
	ReviewDismissed        ReviewState = "dismissed"
)

// IssueState is whether an issue is open or closed (Python IssueState).
type IssueState string

// The issue states.
const (
	IssueOpen   IssueState = "open"
	IssueClosed IssueState = "closed"
)

// AuthorAssociation is how the author is related to the repository, as GitHub's author_association spells it
// (Python AuthorAssociation).
type AuthorAssociation string

// The author associations.
const (
	AssociationOwner                AuthorAssociation = "OWNER"
	AssociationMember               AuthorAssociation = "MEMBER"
	AssociationCollaborator         AuthorAssociation = "COLLABORATOR"
	AssociationContributor          AuthorAssociation = "CONTRIBUTOR"
	AssociationFirstTimeContributor AuthorAssociation = "FIRST_TIME_CONTRIBUTOR"
	AssociationFirstTimer           AuthorAssociation = "FIRST_TIMER"
	AssociationMannequin            AuthorAssociation = "MANNEQUIN"
	AssociationNone                 AuthorAssociation = "NONE"
)

var knownAssociations = map[string]bool{"OWNER": true, "MEMBER": true, "COLLABORATOR": true, "CONTRIBUTOR": true,
	"FIRST_TIME_CONTRIBUTOR": true, "FIRST_TIMER": true, "MANNEQUIN": true, "NONE": true}
var knownReviewStates = map[string]bool{"approved": true, "changes_requested": true, "commented": true, "dismissed": true}
var knownIssueStates = map[string]bool{"open": true, "closed": true}

// GitHubEvent is what every GitHub event a built-in receives has (Python _GitHubEvent).
type GitHubEvent struct {
	// Action is GitHub's action, such as "opened" or "created".
	Action string
	// Repository is the repository's full name, such as "acme/api".
	Repository string
	// Sender is the login of the account that caused the event, such as "octocat" or "dependabot[bot]".
	Sender string
	// SenderIsBot is whether that account is a bot (a GitHub App).
	SenderIsBot bool
	// DedupKey is the same for every delivery of this GitHub event.
	DedupKey string
	// Raw is GitHub's payload, as the webhook received it.
	Raw map[string]any
}

// PullRequestEvent is a pull_request event: a pull request was opened, pushed to, closed, labelled, and so on
// (Python PullRequestEvent).
type PullRequestEvent struct {
	GitHubEvent
	// Number is the pull request's number.
	Number int
	// URL is the pull request's page, such as "https://github.com/acme/api/pull/42".
	URL string
	// Title is the title, as its author wrote it.
	Title string
	// Body is the description, as its author wrote it; "" when it is empty.
	Body string
	// Author is the login of the pull request's author; "" when the payload names none.
	Author string
	// AuthorAssociation is how the pull request's author is related to the repository; "" for a value GitHub adds
	// later. The built-in's match lets only OWNER, MEMBER, COLLABORATOR and bots through.
	AuthorAssociation AuthorAssociation
	// Draft is whether the pull request is a draft.
	Draft bool
	// Merged is whether it is merged: with a "closed" action, whether it was merged rather than closed.
	Merged bool
}

// PullRequestCommentEvent is a comment or a review on a pull request (Python PullRequestCommentEvent). Kind says
// which.
type PullRequestCommentEvent struct {
	GitHubEvent
	// Kind is "comment", "review_comment" or "review".
	Kind PullRequestCommentKind
	// Number is the pull request's number.
	Number int
	// PullRequestURL is the pull request's page.
	PullRequestURL string
	// URL is the comment's or the review's page.
	URL string
	// Body is the comment or the review's summary, as its author wrote it; "" when it is empty.
	Body string
	// Author is the login of the comment's or the review's author; "" when the payload names none.
	Author string
	// AuthorAssociation is how the author is related to the repository; "" for a value GitHub adds later.
	AuthorAssociation AuthorAssociation
	// PullRequestAuthor is the login of the pull request's author; "" when the payload names none. The author chose
	// the names of the pull request's files, such as Path.
	PullRequestAuthor string
	// Path is, for a review_comment, the file it is on, as the pull request's author named it.
	Path string
	// Line is, for a review_comment, the line it is on, when it is on one; nil otherwise.
	Line *int
	// ReviewState is, for a review, its verdict; "" for a state GitHub adds later.
	ReviewState ReviewState
}

// IssueEvent is an issues event: an issue was opened, closed, labelled, and so on (Python IssueEvent).
type IssueEvent struct {
	GitHubEvent
	// Number is the issue's number.
	Number int
	// URL is the issue's page, such as "https://github.com/acme/api/issues/7".
	URL string
	// Title is the title, as its author wrote it.
	Title string
	// Body is the description, as its author wrote it; "" when it is empty.
	Body string
	// Author is the login of the issue's author; "" when the payload names none.
	Author string
	// AuthorAssociation is how the issue's author is related to the repository; "" for a value GitHub adds later.
	AuthorAssociation AuthorAssociation
	// State is "open" or "closed"; "" when the payload names none, or for a state GitHub adds later.
	State IssueState
}

// PullRequestEventFromEvent is the typed event of a pull_request delivery (Python PullRequestEvent.from_event).
// It returns an error when the body is not a pull_request payload.
func PullRequestEventFromEvent(event channels.InboundEvent) (PullRequestEvent, error) {
	pullRequest, err := payloadObject(event.Body, "pull_request")
	if err != nil {
		return PullRequestEvent{}, err
	}
	common, err := commonFields(event, event.Body["action"], event.Body)
	if err != nil {
		return PullRequestEvent{}, err
	}
	return PullRequestEvent{
		GitHubEvent:       common,
		Number:            int(number(pullRequest["number"])),
		URL:               stringField(pullRequest, "html_url"),
		Title:             stringField(pullRequest, "title"),
		Body:              stringField(pullRequest, "body"),
		Author:            login(pullRequest["user"]),
		AuthorAssociation: knownAssociation(pullRequest["author_association"]),
		Draft:             pullRequest["draft"] == true,
		Merged:            pullRequest["merged"] == true,
	}, nil
}

// PullRequestCommentEventFromEvent is the typed event of an issue_comment, pull_request_review_comment or
// pull_request_review delivery (Python PullRequestCommentEvent.from_event).
func PullRequestCommentEventFromEvent(event channels.InboundEvent) (PullRequestCommentEvent, error) {
	body := event.Body
	switch event.EventType {
	case "issue_comment":
		issue, err := payloadObject(body, "issue")
		if err != nil {
			return PullRequestCommentEvent{}, err
		}
		comment, err := payloadObject(body, "comment")
		if err != nil {
			return PullRequestCommentEvent{}, err
		}
		common, err := commonFields(event, body["action"], body)
		if err != nil {
			return PullRequestCommentEvent{}, err
		}
		prURL := stringField(issue, "html_url")
		if pr, ok := issue["pull_request"].(map[string]any); ok {
			if u := stringField(pr, "html_url"); u != "" {
				prURL = u
			}
		}
		return PullRequestCommentEvent{
			GitHubEvent: common, Kind: CommentKindComment, Number: int(number(issue["number"])),
			PullRequestURL: prURL, URL: stringField(comment, "html_url"), Body: stringField(comment, "body"),
			Author: login(comment["user"]), AuthorAssociation: knownAssociation(comment["author_association"]),
			PullRequestAuthor: login(issue["user"]),
		}, nil
	case "pull_request_review_comment":
		pullRequest, err := payloadObject(body, "pull_request")
		if err != nil {
			return PullRequestCommentEvent{}, err
		}
		comment, err := payloadObject(body, "comment")
		if err != nil {
			return PullRequestCommentEvent{}, err
		}
		common, err := commonFields(event, body["action"], body)
		if err != nil {
			return PullRequestCommentEvent{}, err
		}
		typed := PullRequestCommentEvent{
			GitHubEvent: common, Kind: CommentKindReviewComment, Number: int(number(pullRequest["number"])),
			PullRequestURL: stringField(pullRequest, "html_url"), URL: stringField(comment, "html_url"),
			Body: stringField(comment, "body"), Author: login(comment["user"]),
			AuthorAssociation: knownAssociation(comment["author_association"]), PullRequestAuthor: login(pullRequest["user"]),
			Path: stringField(comment, "path"),
		}
		if line, ok := comment["line"]; ok && line != nil {
			l := int(number(line))
			typed.Line = &l
		}
		return typed, nil
	case "pull_request_review":
		pullRequest, err := payloadObject(body, "pull_request")
		if err != nil {
			return PullRequestCommentEvent{}, err
		}
		review, err := payloadObject(body, "review")
		if err != nil {
			return PullRequestCommentEvent{}, err
		}
		common, err := commonFields(event, body["action"], body)
		if err != nil {
			return PullRequestCommentEvent{}, err
		}
		return PullRequestCommentEvent{
			GitHubEvent: common, Kind: CommentKindReview, Number: int(number(pullRequest["number"])),
			PullRequestURL: stringField(pullRequest, "html_url"), URL: stringField(review, "html_url"),
			Body: stringField(review, "body"), Author: login(review["user"]),
			AuthorAssociation: knownAssociation(review["author_association"]), PullRequestAuthor: login(pullRequest["user"]),
			ReviewState: ReviewState(knownValue(review["state"], knownReviewStates)),
		}, nil
	}
	return PullRequestCommentEvent{}, fmt.Errorf("not a comment or a review on a pull request: event type %q", event.EventType)
}

// IssueEventFromEvent is the typed event of an issues delivery (Python IssueEvent.from_event).
func IssueEventFromEvent(event channels.InboundEvent) (IssueEvent, error) {
	issue, err := payloadObject(event.Body, "issue")
	if err != nil {
		return IssueEvent{}, err
	}
	common, err := commonFields(event, event.Body["action"], event.Body)
	if err != nil {
		return IssueEvent{}, err
	}
	return IssueEvent{
		GitHubEvent:       common,
		Number:            int(number(issue["number"])),
		URL:               stringField(issue, "html_url"),
		Title:             stringField(issue, "title"),
		Body:              stringField(issue, "body"),
		Author:            login(issue["user"]),
		AuthorAssociation: knownAssociation(issue["author_association"]),
		State:             IssueState(knownValue(issue["state"], knownIssueStates)),
	}, nil
}

// commonFields is what every typed GitHub event shares.
func commonFields(event channels.InboundEvent, action any, body map[string]any) (GitHubEvent, error) {
	repository, _ := body["repository"].(map[string]any)
	sender, _ := body["sender"].(map[string]any)
	if sender == nil {
		return GitHubEvent{}, fmt.Errorf("the GitHub event has no sender")
	}
	return GitHubEvent{
		Action:      stringOf(action),
		Repository:  stringField(repository, "full_name"),
		Sender:      stringField(sender, "login"),
		SenderIsBot: sender["type"] == "Bot",
		DedupKey:    event.DedupKey,
		Raw:         event.Body,
	}, nil
}

// payloadObject is the object at key, or an error when the body is not of the event's type.
func payloadObject(body map[string]any, key string) (map[string]any, error) {
	object, ok := body[key].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("the GitHub payload has no %s object", key)
	}
	return object, nil
}

func stringOf(value any) string {
	s, _ := value.(string)
	return s
}

func stringField(object map[string]any, key string) string { return stringOf(object[key]) }

// number is a payload number, as JSON decodes it (float64) or as a fixture sets it (int).
func number(value any) float64 {
	switch n := value.(type) {
	case float64:
		return n
	case int:
		return float64(n)
	}
	return 0
}

// login is the login of a user the payload may leave out or name without one.
func login(user any) string {
	u, _ := user.(map[string]any)
	return stringField(u, "login")
}

func knownAssociation(value any) AuthorAssociation {
	return AuthorAssociation(knownValue(value, knownAssociations))
}

// knownValue is value when it is one of known, or "" for a value GitHub adds later.
func knownValue(value any, known map[string]bool) string {
	s := stringOf(value)
	if known[s] {
		return s
	}
	return ""
}
