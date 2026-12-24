package tests

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	agentstesting "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/transport/socket"
)

// socketPath is a short Unix socket path: macOS limits its length, so it is made in the working directory.
func socketPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(".", "sock")
	require.NoError(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "s.sock")
}

// serveApp serves agent on a Unix socket until the test ends, and returns the socket's path.
func serveApp(t *testing.T, agent *agents.Agent) string {
	t.Helper()
	path := socketPath(t)
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan app.AppServerReady, 1)
	failed := make(chan error, 1)
	go func() {
		if err := app.ServeApp(ctx, agent, path, "", func(r app.AppServerReady) { ready <- r }); err != nil && ctx.Err() == nil {
			failed <- err
		}
	}()
	select {
	case r := <-ready:
		require.True(t, r.Ready)
		assert.Equal(t, path, r.Socket)
	case err := <-failed:
		t.Fatalf("the app server failed: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("the app server did not report ready")
	}
	t.Cleanup(cancel)
	return path
}

// scriptedAgent is an agent whose model answers from a script, so a session runs without a network.
func scriptedAgent(t *testing.T, steps ...agentstesting.Step) *agents.Agent {
	t.Helper()
	agent, err := agents.New("mistral-large-latest", agents.WithName("scripted"))
	require.NoError(t, err)
	overridden, err := agent.Override(agentstesting.NewScriptedModel(steps...))
	require.NoError(t, err)
	return overridden
}

func TestAppServerServesASessionOverTheSocket(t *testing.T) {
	agent := scriptedAgent(t, agentstesting.Reply("Hello!"))
	path := serveApp(t, agent)
	client := socket.New(path, 10*time.Second)
	ctx := context.Background()

	// The server advertises the procedures it serves.
	info, err := client.Call(ctx, socket.InfoMethod, map[string]any{})
	require.NoError(t, err)
	var infoReply struct {
		ServerInfo   map[string]string `json:"serverInfo"`
		Capabilities map[string]struct {
			Procedures []string `json:"procedures"`
		} `json:"capabilities"`
	}
	require.NoError(t, json.Unmarshal(info, &infoReply))
	assert.Equal(t, agents.Version, infoReply.ServerInfo["version"])
	assert.Contains(t, infoReply.Capabilities["app_server/session"].Procedures, "app_server/session/turn/start")

	// A session is created, then a turn runs in it and the reply is read back.
	created, err := client.Call(ctx, socket.CreateSessionMethod, map[string]any{})
	require.NoError(t, err)
	sessionID := socket.CreatedSessionID(created)
	require.NotEmpty(t, sessionID)
	_, err = client.Call(ctx, "app_server/session/message/send", map[string]any{"sessionId": sessionID,
		"content": []map[string]any{{"type": "text", "text": "hi"}}})
	require.NoError(t, err)
	require.Eventually(t, func() bool {
		result, err := client.Call(ctx, socket.EventsReadMethod, map[string]any{"sessionId": sessionID, "waitSeconds": 0})
		if err != nil {
			return false
		}
		var read struct {
			Batch struct {
				Events []map[string]any `json:"events"`
			} `json:"batch"`
		}
		if json.Unmarshal(result, &read) != nil {
			return false
		}
		for _, event := range read.Batch.Events {
			if event["type"] == "turn_ended" {
				return true
			}
		}
		return false
	}, 10*time.Second, 100*time.Millisecond, "the turn ends")

	// The session's history holds the reply.
	history, err := client.Call(ctx, "app_server/session/history/list", map[string]any{"sessionId": sessionID})
	require.NoError(t, err)
	assert.Contains(t, string(history), "Hello!")

	// An unknown method is refused as such.
	_, err = client.Call(ctx, "app_server/session/nope", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no method 'app_server/session/nope' (-32601)")
}

func TestAppServerRefusesAProcedureOfAnotherHost(t *testing.T) {
	path := serveApp(t, scriptedAgent(t))
	_, err := socket.New(path, 0).Call(context.Background(), "app_server/session/start", nil)
	require.Error(t, err)
	var unsupported *agents.UnsupportedSessionProcedureError
	require.ErrorAs(t, err, &unsupported)
	assert.Equal(t, "agents-app-server", unsupported.Backend)
}

func TestAppServerAnswersTheSessionErrorsByName(t *testing.T) {
	agent := scriptedAgent(t, agentstesting.Reply("ok"))
	path := serveApp(t, agent)
	client := socket.New(path, 10*time.Second)
	ctx := context.Background()
	_, err := client.Call(ctx, socket.CreateSessionMethod, map[string]any{})
	require.NoError(t, err)
	// A turn on an unknown session is refused as a server error that names the Session API error.
	_, err = client.Call(ctx, "app_server/session/turn/start", map[string]any{"sessionId": "no-such-session",
		"content": []map[string]any{{"type": "text", "text": "hi"}}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "Session no-such-session was not found")
}

func TestAppServerReplacesAStaleSocket(t *testing.T) {
	path := socketPath(t)
	// A stale socket file, left by a server that is gone.
	listener, err := listenUnix(path)
	require.NoError(t, err)
	_ = listener.Close()
	agent := scriptedAgent(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan app.AppServerReady, 1)
	failed := make(chan error, 1)
	go func() {
		if err := app.ServeApp(ctx, agent, path, "", func(r app.AppServerReady) { ready <- r }); err != nil && ctx.Err() == nil {
			failed <- err
		}
	}()
	select {
	case <-ready:
	case err := <-failed:
		t.Fatalf("the app server failed: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("the app server did not replace the stale socket")
	}
	_, err = socket.New(path, 5*time.Second).Call(context.Background(), socket.InfoMethod, nil)
	require.NoError(t, err)
}

func TestAppServerRefusesAPathThatIsNotASocket(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not-a-socket")
	require.NoError(t, os.WriteFile(path, []byte("x"), 0o644))
	err := app.ServeApp(context.Background(), scriptedAgent(t), path, "", nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "is not a Unix socket")
}

func TestAppServerSocketIsPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix permissions")
	}
	path := serveApp(t, scriptedAgent(t))
	info, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, os.FileMode(0o600), info.Mode().Perm())
}
