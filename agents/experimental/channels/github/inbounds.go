package github

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels"
)

// The name an inbound marks with before an Agent declares it: only Channels checks such an inbound.
const unboundAgentName = "agent"

// PushesPerHour is the pushes that reach PullRequests' OnPullRequest in one session in an hour, so to one pull
// request by default: the others are dropped (Python PUSHES_PER_HOUR). A push carries no mark, so an agent that
// pushes whenever it hears of a push would otherwise loop. The window slides.
const PushesPerHour = 20

const (
	pushesStateKey = "github.pull_requests.pushes"
	hourSeconds    = float64(3600)
	// markInstructionsKey is the key of the standing instruction to mark: one per agent, however many GitHub
	// built-ins it declares.
	markInstructionsKey = "mistral.channels.github.mark"
)

// githubInbound is what every GitHub built-in has: it drops the events that carry its agent's mark, and tells the
// agent to mark (Python _GitHubInbound).
type githubInbound struct {
	agentName string
}

// subscription is the events of the inbound's webhook that its match selects, less those that carry the agent's
// mark. The mark is checked on top of the match, in a subclass too.
func (g *githubInbound) subscription(base channels.InboundBase) channels.Subscription {
	return channels.Subscription{Webhook: base.Webhook,
		Match: "(" + base.Match + ") && " + NotMarked(AgentMarker(g.agentName))}
}

// instructions: every session of the agent starts with it, whatever started the session.
func (g *githubInbound) instructions() map[string]string {
	return map[string]string{markInstructionsKey: MarkerInstruction(g.agentName)}
}

// send sends a default prompt, with the marker instruction repeated in it.
func (g *githubInbound) send(ctx channels.InboundContext, prompt DefaultPrompt, ok bool) error {
	if !ok {
		return nil
	}
	return ctx.Session().SendMessage(prompt.Prompt+"\n\n"+MarkerInstruction(g.agentName), prompt.Context)
}

// pushAllowed reports whether this push reaches the handler: it counts it in the session's state, at most
// PushesPerHour an hour.
func pushAllowed(ctx channels.InboundContext, now time.Time) bool {
	state := ctx.State()
	var recent []any
	if previous, ok := state[pushesStateKey].([]any); ok {
		for _, t := range previous {
			if seconds, ok := t.(float64); ok && now.Sub(time.Unix(int64(seconds), 0)) < time.Hour {
				recent = append(recent, t)
			}
		}
	}
	if len(recent) >= PushesPerHour {
		state[pushesStateKey] = recent
		return false
	}
	state[pushesStateKey] = append(recent, float64(now.Unix()))
	return true
}

// PullRequests is pull request events from GitHub: one session per pull request by default (Python
// github.PullRequests). It receives the pull_request events the default handler summarizes: a pull request opened,
// reopened, marked as ready for review, pushed to, merged or closed. It receives only the pull requests of the
// repository's owner, members of its organization and collaborators, and those a bot opened. A pull request with
// the agent's mark in its description does not reach it when it is opened, reopened or marked as ready for review.
// At most PushesPerHour pushes reach OnPullRequest in a session in an hour.
type PullRequests struct {
	channels.InboundBase
	githubInbound
	self PullRequestsHandler
	now  func() time.Time
}

// PullRequestsHandler is the handler of a PullRequests inbound: a struct that embeds PullRequests overrides
// OnPullRequest.
type PullRequestsHandler interface {
	OnPullRequest(ctx channels.InboundContext, event PullRequestEvent) error
}

// NewPullRequests returns a PullRequests inbound on webhook (channels.Per(github.PRKey, true) when rule is nil).
func NewPullRequests(webhook channels.Webhook, rule channels.SessionRule, id string) *PullRequests {
	p := &PullRequests{githubInbound: githubInbound{agentName: unboundAgentName}, now: time.Now}
	p.InboundBase = channels.InboundBase{InboundType: "github.pull_requests", Rule: ruleOr(rule, channels.Per(PRKey, true)),
		InboundID: id, Webhook: webhook, Match: pullRequestsMatch}
	p.self = p
	p.InboundBase.Bind(p)
	return p
}

// WithHandler returns the inbound with handler as its handler.
func (p *PullRequests) WithHandler(handler PullRequestsHandler) *PullRequests {
	p.self = handler
	return p
}

// ClassPath is the registry key of the class.
func (p *PullRequests) ClassPath() string {
	return "mistralai.agents.experimental.channels.github:PullRequests"
}

// Subscription is the events of Webhook that Match selects, less those that carry the agent's mark.
func (p *PullRequests) Subscription() channels.Subscription {
	return p.githubInbound.subscription(p.InboundBase)
}

// Instructions is the standing instruction to mark, for the agent this inbound is bound to.
func (p *PullRequests) Instructions() map[string]string { return p.githubInbound.instructions() }

// ForAgent binds the inbound to the agent named agentName, whose mark it drops.
func (p *PullRequests) ForAgent(agentName string) channels.Inbound {
	copied := *p
	copied.githubInbound.agentName = agentName
	copied.self = &copied
	copied.InboundBase.Bind(&copied)
	return &copied
}

// Receive calls OnPullRequest with the typed event, unless it is a push past PushesPerHour.
func (p *PullRequests) Receive(ctx channels.InboundContext, event channels.InboundEvent) error {
	typed, err := PullRequestEventFromEvent(event)
	if err != nil {
		return err
	}
	if typed.Action == "synchronize" && !pushAllowed(ctx, p.now()) {
		return nil
	}
	return p.self.OnPullRequest(ctx, typed)
}

// OnPullRequest handles one pull request event: sends a prompt, or returns to drop it.
func (p *PullRequests) OnPullRequest(ctx channels.InboundContext, event PullRequestEvent) error {
	prompt, ok := PullRequestPrompt(event)
	return p.send(ctx, prompt, ok)
}

// PullRequestComments is comments and reviews on pull requests: by default, the session of the pull request
// (Python github.PullRequestComments). It receives new comments in a pull request's conversation, new comments on
// its diff, and submitted reviews that approve, request changes or have a summary. A comment never starts a
// session: one on a pull request with no live session is dropped.
type PullRequestComments struct {
	channels.InboundBase
	githubInbound
	self PullRequestCommentsHandler
}

// PullRequestCommentsHandler is the handler of a PullRequestComments inbound.
type PullRequestCommentsHandler interface {
	OnComment(ctx channels.InboundContext, event PullRequestCommentEvent) error
}

// NewPullRequestComments returns a PullRequestComments inbound on webhook (channels.Per(github.PRKey, false) when
// rule is nil).
func NewPullRequestComments(webhook channels.Webhook, rule channels.SessionRule, id string) *PullRequestComments {
	c := &PullRequestComments{githubInbound: githubInbound{agentName: unboundAgentName}}
	c.InboundBase = channels.InboundBase{InboundType: "github.pull_request_comments",
		Rule: ruleOr(rule, channels.Per(PRKey, false)), InboundID: id, Webhook: webhook, Match: pullRequestCommentsMatch}
	c.self = c
	c.InboundBase.Bind(c)
	return c
}

// WithHandler returns the inbound with handler as its handler.
func (c *PullRequestComments) WithHandler(handler PullRequestCommentsHandler) *PullRequestComments {
	c.self = handler
	return c
}

// ClassPath is the registry key of the class.
func (c *PullRequestComments) ClassPath() string {
	return "mistralai.agents.experimental.channels.github:PullRequestComments"
}

// Subscription is the events of Webhook that Match selects, less those that carry the agent's mark.
func (c *PullRequestComments) Subscription() channels.Subscription {
	return c.githubInbound.subscription(c.InboundBase)
}

// Instructions is the standing instruction to mark.
func (c *PullRequestComments) Instructions() map[string]string { return c.githubInbound.instructions() }

// ForAgent binds the inbound to the agent named agentName.
func (c *PullRequestComments) ForAgent(agentName string) channels.Inbound {
	copied := *c
	copied.githubInbound.agentName = agentName
	copied.self = &copied
	copied.InboundBase.Bind(&copied)
	return &copied
}

// Receive calls OnComment with the typed event.
func (c *PullRequestComments) Receive(ctx channels.InboundContext, event channels.InboundEvent) error {
	typed, err := PullRequestCommentEventFromEvent(event)
	if err != nil {
		return err
	}
	return c.self.OnComment(ctx, typed)
}

// OnComment handles one comment or review: sends a prompt, or returns to drop it.
func (c *PullRequestComments) OnComment(ctx channels.InboundContext, event PullRequestCommentEvent) error {
	return c.send(ctx, PullRequestCommentPrompt(event), true)
}

// Issues is issue events from GitHub: one session per issue by default (Python github.Issues). It receives the
// issues events the default handler summarizes: an issue opened, reopened or closed. An issue with the agent's mark
// in its description does not reach it when it is opened or reopened.
type Issues struct {
	channels.InboundBase
	githubInbound
	self IssuesHandler
}

// IssuesHandler is the handler of an Issues inbound.
type IssuesHandler interface {
	OnIssue(ctx channels.InboundContext, event IssueEvent) error
}

// NewIssues returns an Issues inbound on webhook (channels.Per(github.IssueKey, true) when rule is nil).
func NewIssues(webhook channels.Webhook, rule channels.SessionRule, id string) *Issues {
	i := &Issues{githubInbound: githubInbound{agentName: unboundAgentName}}
	i.InboundBase = channels.InboundBase{InboundType: "github.issues", Rule: ruleOr(rule, channels.Per(IssueKey, true)),
		InboundID: id, Webhook: webhook, Match: issuesMatch}
	i.self = i
	i.InboundBase.Bind(i)
	return i
}

// WithHandler returns the inbound with handler as its handler.
func (i *Issues) WithHandler(handler IssuesHandler) *Issues {
	i.self = handler
	return i
}

// ClassPath is the registry key of the class.
func (i *Issues) ClassPath() string { return "mistralai.agents.experimental.channels.github:Issues" }

// Subscription is the events of Webhook that Match selects, less those that carry the agent's mark.
func (i *Issues) Subscription() channels.Subscription {
	return i.githubInbound.subscription(i.InboundBase)
}

// Instructions is the standing instruction to mark.
func (i *Issues) Instructions() map[string]string { return i.githubInbound.instructions() }

// ForAgent binds the inbound to the agent named agentName.
func (i *Issues) ForAgent(agentName string) channels.Inbound {
	copied := *i
	copied.githubInbound.agentName = agentName
	copied.self = &copied
	copied.InboundBase.Bind(&copied)
	return &copied
}

// Receive calls OnIssue with the typed event.
func (i *Issues) Receive(ctx channels.InboundContext, event channels.InboundEvent) error {
	typed, err := IssueEventFromEvent(event)
	if err != nil {
		return err
	}
	return i.self.OnIssue(ctx, typed)
}

// OnIssue handles one issue event: sends a prompt, or returns to drop it.
func (i *Issues) OnIssue(ctx channels.InboundContext, event IssueEvent) error {
	prompt, ok := IssuePrompt(event)
	return i.send(ctx, prompt, ok)
}

// The match of each built-in (Python the match class attributes).
const (
	pullRequestsMatch = "event_type == 'pull_request'" +
		" && contains(['opened', 'reopened', 'ready_for_review', 'synchronize', 'closed'], action)" +
		" && (contains(['OWNER', 'MEMBER', 'COLLABORATOR'], pull_request.author_association)" +
		" || pull_request.user.type == 'Bot')"
	// GitHub sends an empty commented review with every comment on the diff: those are left out.
	pullRequestCommentsMatch = "((event_type == 'issue_comment' && action == 'created' && issue.pull_request)" +
		" || (event_type == 'pull_request_review_comment' && action == 'created')" +
		" || (event_type == 'pull_request_review' && action == 'submitted'" +
		" && (review.body || review.state != 'commented')))" +
		" && (contains(['OWNER', 'MEMBER', 'COLLABORATOR'], (comment || review).author_association)" +
		" || (comment || review).user.type == 'Bot')"
	issuesMatch = "event_type == 'issues' && contains(['opened', 'reopened', 'closed'], action)" +
		" && (contains(['OWNER', 'MEMBER', 'COLLABORATOR'], issue.author_association) || issue.user.type == 'Bot')"
)

func ruleOr(rule, fallback channels.SessionRule) channels.SessionRule {
	if rule == nil {
		return fallback
	}
	return rule
}

func init() {
	channels.RegisterInbound("mistralai.agents.experimental.channels.github:PullRequests", func(fields map[string]json.RawMessage, agentName string) (channels.Inbound, error) {
		return rebuildPullRequests(fields, agentName)
	})
	channels.RegisterInbound("mistralai.agents.experimental.channels.github:PullRequestComments", func(fields map[string]json.RawMessage, agentName string) (channels.Inbound, error) {
		return rebuildPullRequestComments(fields, agentName)
	})
	channels.RegisterInbound("mistralai.agents.experimental.channels.github:Issues", func(fields map[string]json.RawMessage, agentName string) (channels.Inbound, error) {
		return rebuildIssues(fields, agentName)
	})
}

// The rebuild factories: a session's own inbound is stored as its class and fields, and built again from them, bound
// to the agent the worker serves.

func rebuildPullRequests(fields map[string]json.RawMessage, agentName string) (channels.Inbound, error) {
	base, err := baseFromFields(fields, pullRequestsMatch)
	if err != nil {
		return nil, err
	}
	p := &PullRequests{githubInbound: githubInbound{agentName: agentName}, now: time.Now}
	p.InboundBase = base
	p.self = p
	p.InboundBase.Bind(p)
	return p, nil
}

func rebuildPullRequestComments(fields map[string]json.RawMessage, agentName string) (channels.Inbound, error) {
	base, err := baseFromFields(fields, pullRequestCommentsMatch)
	if err != nil {
		return nil, err
	}
	c := &PullRequestComments{githubInbound: githubInbound{agentName: agentName}}
	c.InboundBase = base
	c.self = c
	c.InboundBase.Bind(c)
	return c, nil
}

func rebuildIssues(fields map[string]json.RawMessage, agentName string) (channels.Inbound, error) {
	base, err := baseFromFields(fields, issuesMatch)
	if err != nil {
		return nil, err
	}
	i := &Issues{githubInbound: githubInbound{agentName: agentName}}
	i.InboundBase = base
	i.self = i
	i.InboundBase.Bind(i)
	return i, nil
}

// baseFromFields reads the base's fields back, with the class's own match.
func baseFromFields(fields map[string]json.RawMessage, match string) (channels.InboundBase, error) {
	base := channels.InboundBase{Match: match}
	if raw, ok := fields["webhook"]; ok {
		var webhook struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(raw, &webhook); err != nil {
			return base, err
		}
		base.Webhook = channels.Webhook{ID: webhook.ID}
	}
	if raw, ok := fields["session"]; ok {
		rule, err := ruleFromFields(raw)
		if err != nil {
			return base, err
		}
		base.Rule = rule
	}
	if raw, ok := fields["id"]; ok {
		if err := json.Unmarshal(raw, &base.InboundID); err != nil {
			return base, err
		}
	}
	base.InboundType = typeOfMatch(match)
	return base, nil
}

// typeOfMatch is the inbound type whose match is match.
func typeOfMatch(match string) string {
	switch match {
	case pullRequestsMatch:
		return "github.pull_requests"
	case pullRequestCommentsMatch:
		return "github.pull_request_comments"
	case issuesMatch:
		return "github.issues"
	}
	return ""
}

// ruleFromFields reads a session rule as Python's model dumps it.
func ruleFromFields(raw json.RawMessage) (channels.SessionRule, error) {
	var tagged struct {
		Rule string `json:"rule"`
		Key  struct {
			Expression string `json:"expression"`
		} `json:"key"`
		Create *bool `json:"create"`
	}
	if err := json.Unmarshal(raw, &tagged); err != nil {
		return nil, err
	}
	switch tagged.Rule {
	case "per":
		create := tagged.Create == nil || *tagged.Create
		return channels.Per(channels.Key{Expression: tagged.Key.Expression}, create), nil
	case "new_session":
		return channels.NewSessionRule(), nil
	case "session":
		return channels.ThisSessionRule(), nil
	}
	return nil, fmt.Errorf("unknown session rule %q", tagged.Rule)
}

// SetNow sets the clock the push cap reads; the zero value is time.Now. For tests.
func (p *PullRequests) SetNow(now func() time.Time) {
	if now != nil {
		p.now = now
	}
}

// AgentName is the agent whose mark this inbound drops.
func (p *PullRequests) AgentName() string { return p.githubInbound.agentName }

// AgentName is the agent whose mark this inbound drops.
func (c *PullRequestComments) AgentName() string { return c.githubInbound.agentName }

// AgentName is the agent whose mark this inbound drops.
func (i *Issues) AgentName() string { return i.githubInbound.agentName }
