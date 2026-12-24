package tests

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	agentstesting "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/transport/socket"
)

// subagentAgent is a scripted agent whose turn spawns the researcher subagent r1 and waits for its answer: a hook
// holds the parent's second model call until the child's turn ends, so that the shared script plays in order.
func subagentAgent(t *testing.T) (*agents.Agent, *atomic.Value) {
	t.Helper()
	researcher, err := agents.NewSubagent("researcher", "Finds facts.", "Research the question.", agents.SubagentOptions{})
	require.NoError(t, err)
	rootID := &atomic.Value{}
	rootID.Store("")
	childDone := make(chan struct{})
	var parentCalls atomic.Int32
	var closed atomic.Bool
	order := &agents.Hook{
		PreLlmCall: func(ctx context.Context, hc *agents.HookCallbackContext, call agents.PreLlmCall) (agents.HookResult, error) {
			if hc.Session().ID == rootID.Load() && parentCalls.Add(1) == 2 {
				<-childDone
			}
			return nil, nil
		},
		PostAgentTurn: func(ctx context.Context, hc *agents.HookCallbackContext, turn agents.PostAgentTurn) (agents.HookResult, error) {
			if hc.Session().ID != rootID.Load() && closed.CompareAndSwap(false, true) {
				close(childDone)
			}
			return nil, nil
		},
	}
	agent, err := agents.New("mistral-large-latest", agents.WithName("scripted"), agents.WithSubagents(researcher),
		agents.WithHooks(order))
	require.NoError(t, err)
	agent, err = agent.Override(agentstesting.NewScriptedModel(
		// The model starts subagents from run_typescript, as in Python: spawn is a programmatic-only function.
		agentstesting.RunTypescript("async function main() {\n  return await tools.agents.spawn({name: 'r1', "+
			"message: 'Find X', config_name: 'researcher'});\n}"),
		agentstesting.Reply("X is 42."),
		agentstesting.Reply("The answer is 42.")))
	require.NoError(t, err)
	return agent, rootID
}

func TestAppServerListsTheSubagentsOfASession(t *testing.T) {
	agent, rootID := subagentAgent(t)
	path := serveApp(t, agent)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	transport := app.NewSocketTransportForTest(path)
	sessionID, _, err := transport.StartSession(ctx, agent, agents.StartRequest{})
	require.NoError(t, err)
	rootID.Store(sessionID)
	session, err := agents.BindSession(transport, sessionID)
	require.NoError(t, err)
	_, _, err = session.Run(ctx, agents.UserText("What is X?"))
	require.NoError(t, err)

	// The raw procedure answers the harness's SubagentsListResponse.
	client := socket.New(path, 10*time.Second)
	raw, err := client.Call(ctx, app.SubagentsListMethod, map[string]any{"parentSessionId": sessionID})
	require.NoError(t, err)
	var page struct {
		Items []struct {
			Session    map[string]json.RawMessage `json:"session"`
			Name       string                     `json:"name"`
			ConfigName *string                    `json:"configName"`
			AgentPath  string                     `json:"agentPath"`
		} `json:"items"`
		NextCursor     *string `json:"nextCursor"`
		PreviousCursor *string `json:"previousCursor"`
	}
	require.NoError(t, json.Unmarshal(raw, &page))
	assert.Contains(t, string(raw), `"previousCursor":null`)
	require.Len(t, page.Items, 1)
	child := page.Items[0]
	assert.Equal(t, "r1", child.Name)
	require.NotNil(t, child.ConfigName)
	assert.Equal(t, "researcher", *child.ConfigName)
	assert.Equal(t, "/root/r1", child.AgentPath)
	assert.JSONEq(t, `"`+sessionID+`"`, string(child.Session["parentSessionId"]))
	assert.JSONEq(t, `"`+sessionID+`"`, string(child.Session["rootSessionId"]))
	for _, key := range []string{"id", "title", "preview", "status", "termination", "createdAt", "updatedAt", "archivedAt"} {
		assert.Contains(t, child.Session, key)
	}
	var createdAt int64
	require.NoError(t, json.Unmarshal(child.Session["createdAt"], &createdAt), "createdAt is in Unix milliseconds")
	assert.Nil(t, page.NextCursor)

	// The socket transport reads it, and so do the Session handles.
	infos, err := transport.Subagents(ctx, sessionID)
	require.NoError(t, err)
	require.Len(t, infos, 1)
	assert.Equal(t, sessionID, *infos[0].ParentID)
	assert.Equal(t, sessionID, infos[0].RootID)
	children, err := session.Subagents(ctx)
	require.NoError(t, err)
	require.Len(t, children, 1)
	assert.Equal(t, infos[0].ID, children[0].ID())

	// The parent's children are its catalog's direct_children.
	listed, err := transport.ListSessions(ctx, agents.ListSessionsParams{Scope: agents.ScopeChildren, Parent: sessionID})
	require.NoError(t, err)
	require.Len(t, listed, 1)
	assert.Equal(t, infos[0].ID, listed[0].ID)
	tree, err := transport.ListSessions(ctx, agents.ListSessionsParams{Scope: agents.ScopeTree, Root: sessionID})
	require.NoError(t, err)
	assert.Len(t, tree, 2)

	// A tree is listed from its root only.
	_, err = client.Call(ctx, app.CatalogListMethod, map[string]any{"scope": map[string]any{"type": "tree",
		"rootSessionId": infos[0].ID}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Tree scope requires a root Session")
}

func TestAppServerPagesTheCatalogNewestFirst(t *testing.T) {
	agent := scriptedAgent(t)
	path := serveApp(t, agent)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	transport := app.NewSocketTransportForTest(path)
	var ids []string
	for range 3 {
		id, _, err := transport.StartSession(ctx, agent, agents.StartRequest{})
		require.NoError(t, err)
		ids = append(ids, id)
	}
	client := socket.New(path, 10*time.Second)
	read := func(params map[string]any) ([]string, *string) {
		t.Helper()
		raw, err := client.Call(ctx, app.CatalogListMethod, params)
		require.NoError(t, err)
		var page struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
			NextCursor *string `json:"nextCursor"`
		}
		require.NoError(t, json.Unmarshal(raw, &page))
		var got []string
		for _, item := range page.Items {
			got = append(got, item.ID)
		}
		return got, page.NextCursor
	}
	first, cursor := read(map[string]any{"page": map[string]any{"limit": 2}})
	assert.Equal(t, []string{ids[2], ids[1]}, first)
	require.NotNil(t, cursor)
	second, next := read(map[string]any{"page": map[string]any{"limit": 2, "cursor": *cursor}})
	assert.Equal(t, []string{ids[0]}, second)
	assert.Nil(t, next)

	// A cursor belongs to its listing.
	_, err := client.Call(ctx, app.CatalogListMethod, map[string]any{"includeArchived": true,
		"page": map[string]any{"cursor": *cursor}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Session listing cursor belongs to another listing")
	_, err = client.Call(ctx, app.CatalogListMethod, map[string]any{"page": map[string]any{"limit": 0}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "(-32602)")

	// The socket transport reads every page, and applies the limit.
	all, err := transport.ListSessions(ctx, agents.ListSessionsParams{})
	require.NoError(t, err)
	require.Len(t, all, 3)
	assert.Equal(t, ids[2], all[0].ID)
	limited, err := transport.ListSessions(ctx, agents.ListSessionsParams{Limit: 2})
	require.NoError(t, err)
	assert.Len(t, limited, 2)
	running, err := transport.ListSessions(ctx, agents.ListSessionsParams{Status: agents.SessionRunning})
	require.NoError(t, err)
	assert.Empty(t, running)

	// An unknown parent is refused.
	_, err = transport.Subagents(ctx, "00000000-0000-0000-0000-000000000000")
	require.Error(t, err)
	assert.Contains(t, err.Error(), "was not found")
}

func TestAppServerAdvertisesTheListingProcedures(t *testing.T) {
	path := serveApp(t, scriptedAgent(t))
	info, err := socket.New(path, 5*time.Second).Call(context.Background(), socket.InfoMethod, map[string]any{})
	require.NoError(t, err)
	var reply struct {
		Capabilities map[string]struct {
			Version    int      `json:"version"`
			Procedures []string `json:"procedures"`
		} `json:"capabilities"`
	}
	require.NoError(t, json.Unmarshal(info, &reply))
	assert.Equal(t, []string{app.SubagentsListMethod}, reply.Capabilities["app_server/subagents"].Procedures)
	assert.Equal(t, []string{app.CatalogListMethod}, reply.Capabilities["app_server/catalog"].Procedures)
	assert.Equal(t, 1, reply.Capabilities["app_server/catalog"].Version)
}
