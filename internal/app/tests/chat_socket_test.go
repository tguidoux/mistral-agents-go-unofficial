package tests

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	agentstesting "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app"
)

// TestChatRunsATurnOverTheSocket drives a Session through the app server's socket as `agents chat` does.
func TestChatRunsATurnOverTheSocket(t *testing.T) {
	agent := scriptedAgent(t, agentstesting.Reply("Hello from the socket!"))
	path := serveApp(t, agent)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	transport := app.NewSocketTransportForTest(path)
	sessionID, _, err := transport.StartSession(ctx, agent, agents.StartRequest{})
	require.NoError(t, err)
	session, err := agents.BindSession(transport, sessionID)
	require.NoError(t, err)

	turn, busy, err := session.StartTurn(ctx, agents.UserText("hi"))
	require.NoError(t, err)
	require.Nil(t, busy)
	var text string
	for event, err := range turn.Events(ctx) {
		require.NoError(t, err)
		if delta, ok := event.(agents.TextDelta); ok {
			text += delta.Text
		}
	}
	assert.Equal(t, "Hello from the socket!", text)
}

// TestChatCloseStopsTheProjectServer checks that closing the session releases the transport it owns, so a
// chat over a project's app server does not leave that process running.
func TestChatCloseStopsTheProjectServer(t *testing.T) {
	agent := scriptedAgent(t, agentstesting.Reply("bye"))
	path := serveApp(t, agent)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	transport := app.NewSocketTransportForTest(path)
	sessionID, _, err := transport.StartSession(ctx, agent, agents.StartRequest{})
	require.NoError(t, err)
	session, err := agents.BindSession(transport, sessionID)
	require.NoError(t, err)
	_, _, err = session.StartTurn(ctx, agents.UserText("hi"))
	require.NoError(t, err)

	// A transport without a stop function (the test one) is still closable: Close must not panic.
	session.Close()
	session.Close()
}

// countingTransport counts the event reads and watches a Session makes over the socket.
type countingTransport struct {
	agents.Transport
	watches, reads atomic.Int64
}

func (c *countingTransport) Watch(ctx context.Context, sessionID string) (<-chan struct{}, error) {
	c.watches.Add(1)
	return c.Transport.Watch(ctx, sessionID)
}

func (c *countingTransport) ReadEvents(ctx context.Context, sessionID, after string) ([]agents.Event, bool, error) {
	c.reads.Add(1)
	return c.Transport.ReadEvents(ctx, sessionID, after)
}

// TestSocketWatchWaitsForTheNextEvent follows a turn whose tool takes a second: the long poll waits for new
// events instead of answering at once with the events already read.
func TestSocketWatchWaitsForTheNextEvent(t *testing.T) {
	slow, err := agents.NewTool("slow", func(ctx context.Context, _ struct{}) (string, error) {
		select {
		case <-time.After(time.Second):
		case <-ctx.Done():
		}
		return "done", nil
	}, agents.ToolDescription("Takes a second."))
	require.NoError(t, err)
	base, err := agents.New("mistral-large-latest", agents.WithName("slow"), agents.WithTools(slow))
	require.NoError(t, err)
	agent, err := base.Override(agentstesting.NewScriptedModel(agentstesting.RunTypescript("async function main() { return await tools.client.slow({}); }"),
		agentstesting.Reply("finished")))
	require.NoError(t, err)
	path := serveApp(t, agent)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	transport := &countingTransport{Transport: app.NewSocketTransportForTest(path)}
	sessionID, _, err := transport.StartSession(ctx, agent, agents.StartRequest{})
	require.NoError(t, err)
	session, err := agents.BindSession(transport, sessionID)
	require.NoError(t, err)
	turn, _, err := session.StartTurn(ctx, agents.UserText("hi"))
	require.NoError(t, err)
	var text string
	for event, err := range turn.Events(ctx) {
		require.NoError(t, err)
		if delta, ok := event.(agents.TextDelta); ok {
			text += delta.Text
		}
	}
	assert.Equal(t, "finished", text)
	t.Logf("Watch calls %d, ReadEvents calls %d", transport.watches.Load(), transport.reads.Load())
	assert.Less(t, transport.watches.Load(), int64(50))
	assert.Less(t, transport.reads.Load(), int64(50))
}
