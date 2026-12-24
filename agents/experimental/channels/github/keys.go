package github

import "github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels"

// Named session keys for GitHub events (Python github.keys): channels.Per(github.PRKey) and
// channels.Per(github.IssueKey). The routing table of an agent is shared by all its inbounds, so the keys of two
// inbounds that must reach one session give the same string.

// PRKey is the pull request's URL, such as "https://github.com/acme/api/pull/42": one session per pull request. It
// gives the same value for pull_request, pull_request_review and pull_request_review_comment events, and for
// issue_comment events on a pull request. An issue comment on a plain issue has no value, so it reaches no session.
var PRKey = channels.KeyOf("pull_request.html_url || issue.pull_request.html_url")

// IssueKey is the issue's URL, such as "https://github.com/acme/api/issues/7": one session per issue.
var IssueKey = channels.KeyOf("issue.html_url")
