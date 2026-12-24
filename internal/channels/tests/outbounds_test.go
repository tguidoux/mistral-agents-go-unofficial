package tests

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels/github"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels/slack"
	script "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
	hubchannels "github.com/tguidoux/mistral-agents-go-unofficial/internal/channels"
)

// fakeSlack records what an outbound posts.
type fakeSlack struct {
	mu      sync.Mutex
	posted  []slackPost
	updated []string
}

type slackPost struct {
	channel, threadTS, text string
	blocks                  []any
}

func (f *fakeSlack) PostMessage(_ context.Context, _, channel, threadTS, text string, blocks []any) (slack.SlackPost, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.posted = append(f.posted, slackPost{channel, threadTS, text, blocks})
	return slack.SlackPost{Channel: channel, TS: "1700000009.000009"}, nil
}

func (f *fakeSlack) UpdateMessage(_ context.Context, _, channel, ts, text string, blocks []any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.updated = append(f.updated, channel+":"+ts+" "+text)
	return nil
}

// fakeGitHub records the comments an outbound posts.
type fakeGitHub struct {
	mu       sync.Mutex
	comments []string
}

func (f *fakeGitHub) CreateComment(_ context.Context, _ string, _ string, _ int, body string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.comments = append(f.comments, body)
	return "https://github.com/acme/api/issues/1#comment-1", nil
}

// runSession runs a scripted session and routes its events to set.
func runSession(t *testing.T, agent *agents.Agent, set *hubchannels.OutboundSet, steps ...script.Step) *agents.Session {
	t.Helper()
	model := script.NewScriptedModel(steps...)
	overridden, err := agent.Override(model)
	require.NoError(t, err)
	runtime, err := agents.NewLocalRuntime(agents.LocalRuntimeOptions{})
	require.NoError(t, err)
	t.Cleanup(runtime.Close)
	overridden = overridden.OnRuntime(runtime)
	ctx := context.Background()
	session, err := overridden.StartSession(ctx)
	require.NoError(t, err)
	_, _, err = session.Run(ctx, agents.UserText("hi"))
	require.NoError(t, err)
	for event, err := range session.Events(ctx) {
		require.NoError(t, err)
		require.NoError(t, set.Dispatch(ctx, event))
		if _, ended := event.(agents.TurnEnded); ended {
			break
		}
	}
	return session
}

func TestSlackThreadPostsTheModelsMessages(t *testing.T) {
	api := &fakeSlack{}
	thread := slack.NewThread("C1", "1700000001.000001", "xoxb-test", slack.WithSlackAPI(api))
	agent, err := agents.New("mistral-medium-latest")
	require.NoError(t, err)
	set := hubchannels.NewOutboundSet("s1", []channels.Outbound{thread})
	runSession(t, agent, set, script.Reply("Deployed."))
	require.Len(t, api.posted, 1)
	assert.Equal(t, "C1", api.posted[0].channel)
	assert.Equal(t, "1700000001.000001", api.posted[0].threadTS)
	assert.Equal(t, "Deployed.", api.posted[0].text)
}

func TestSlackThreadPostsACardAndAClickAnswersIt(t *testing.T) {
	api := &fakeSlack{}
	thread := slack.NewThread("C1", "", "xoxb-test", slack.WithSlackAPI(api), slack.WithAllowedUsers("U1"))
	set := hubchannels.NewOutboundSet("s1", []channels.Outbound{thread})
	// An approval opens: the outbound posts a card for it.
	callback := agents.OpenApproval{CallbackHeader: agents.CallbackHeader{ID: "cb1", SessionID: "s1", TurnID: "t1",
		Kind: "approval"}, Request: agents.ApprovalRequest{Title: "Run bash"}}
	opened := agents.CallbackOpened{EventHeader: agents.EventHeader{ID: "e1", SessionID: "s1"}, Callback: callback}
	require.NoError(t, set.Dispatch(context.Background(), opened))
	require.Len(t, api.posted, 1)
	assert.Contains(t, api.posted[0].text, "Approval requested: Run bash")
	require.Len(t, api.posted[0].blocks, 2)

	// A click on Allow from a user who is allowed answers the approval.
	click := channels.CallbackEvent{EventType: "block_actions", DedupKey: "d1", Body: map[string]any{
		"type": "block_actions", "user": map[string]any{"id": "U1"},
		"actions":   []any{map[string]any{"value": "allow"}},
		"container": map[string]any{"channel_id": "C1", "message_ts": "1700000009.000009"}}}
	assert.True(t, hubchannels.InteractiveClick(thread, click))
	key, err := hubchannels.InteractiveKey(thread, click)
	require.NoError(t, err)
	assert.Equal(t, "C1:1700000009.000009", key)
	answer, err := set.Answer(context.Background(), callback, click)
	require.NoError(t, err)
	assert.Equal(t, "allow", answer.Decision())

	// A click from anyone else is ignored.
	stranger := click
	stranger.Body = map[string]any{"type": "block_actions", "user": map[string]any{"id": "U2"},
		"actions": []any{map[string]any{"value": "allow"}}}
	answer, err = set.Answer(context.Background(), callback, stranger)
	require.NoError(t, err)
	assert.Nil(t, answer)

	// Once answered, the card is updated.
	set.SetCallbackOutcome("cb1", "answered")
	resolved := agents.CallbackResolved{EventHeader: agents.EventHeader{ID: "e2", SessionID: "s1"}, CallbackID: "cb1"}
	require.NoError(t, set.Dispatch(context.Background(), resolved))
	require.Len(t, api.updated, 1)
	assert.Equal(t, "C1:1700000009.000009 Approval answered.", api.updated[0])
}

func TestGitHubCommentsEndWithTheMark(t *testing.T) {
	api := &fakeGitHub{}
	comments := github.NewComments("acme/api", 42, "ghp_test", github.WithGitHubAPI(api), github.WithAgentName("reviewer"))
	agent, err := agents.New("mistral-medium-latest")
	require.NoError(t, err)
	set := hubchannels.NewOutboundSet("s1", []channels.Outbound{comments})
	runSession(t, agent, set, script.Reply("Looks good."))
	require.Len(t, api.comments, 1)
	assert.True(t, strings.HasSuffix(api.comments[0], github.AgentMarker("reviewer")))
	assert.Nil(t, comments.Interactive(), "GitHub comments take no clicks")
}

func TestHTTPSlackClientPostsToTheAPI(t *testing.T) {
	var gotPath, gotAuth string
	var gotBody map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		data, _ := io.ReadAll(r.Body)
		json.Unmarshal(data, &gotBody)
		io.WriteString(w, `{"ok":true,"channel":"C1","ts":"1.2"}`)
	}))
	defer server.Close()
	api := &slack.HTTPSlackAPI{BaseURL: server.URL + "/api"}
	post, err := api.PostMessage(context.Background(), "xoxb-1", "C1", "1.0", "hello", nil)
	require.NoError(t, err)
	assert.Equal(t, "/api/chat.postMessage", gotPath)
	assert.Equal(t, "Bearer xoxb-1", gotAuth)
	assert.Equal(t, "C1", gotBody["channel"])
	assert.Equal(t, "1.0", gotBody["thread_ts"])
	assert.Equal(t, slack.SlackPost{Channel: "C1", TS: "1.2"}, post)
}

func TestHTTPGitHubClientPostsToTheAPI(t *testing.T) {
	var gotPath, gotAuth string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		io.WriteString(w, `{"html_url":"https://github.com/acme/api/issues/1#comment-1"}`)
	}))
	defer server.Close()
	api := &github.HTTPGitHubAPI{BaseURL: server.URL}
	url, err := api.CreateComment(context.Background(), "ghp_1", "acme/api", 1, "hi")
	require.NoError(t, err)
	assert.Equal(t, "/repos/acme/api/issues/1/comments", gotPath)
	assert.Equal(t, "Bearer ghp_1", gotAuth)
	assert.Equal(t, "https://github.com/acme/api/issues/1#comment-1", url)
}

func TestOutboundWorkerFormsRoundTrip(t *testing.T) {
	thread := slack.NewThread("C1", "1.0", "xoxb-1")
	form, err := channels.OutboundWorkerForm(thread)
	require.NoError(t, err)
	assert.Equal(t, "mistralai.agents.experimental.channels.slack:Thread", form.ClassPath)
	channels.FreezeRegistry()
	rebuilt, err := channels.RebuildOutbound(form)
	require.NoError(t, err)
	assert.Equal(t, "C1", rebuilt.(*slack.Thread).Channel)
	id, err := channels.SessionOutboundID(thread)
	require.NoError(t, err)
	assert.Regexp(t, `^slack\.thread#[0-9a-f]{8}$`, id)
}
