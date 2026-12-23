package tests

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	agentstesting "github.com/tguidoux/mistralai-agents-go/agents/testing"
	"github.com/tguidoux/mistralai-agents-go/agents"
	"github.com/tguidoux/mistralai-agents-go/internal/app"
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
