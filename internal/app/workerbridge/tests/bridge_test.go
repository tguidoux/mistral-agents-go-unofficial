package tests

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents/experimental/channels/slack"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/worker"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/workerbridge"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app/workerrunner"
)

// TestServeRegistersTheAgentBeforeRunningItsWorker checks the registration `agents serve` sends: the agent's
// name, its configuration when asked for, and the readiness the banner prints.
func TestServeRegistersTheAgentBeforeRunningItsWorker(t *testing.T) {
	var body map[string]any
	var mustUnderstand string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, "/agents/register", r.URL.Path)
		mustUnderstand = r.Header.Get("X-Mistral-Must-Understand")
		require.Equal(t, http.MethodPost, r.Method)
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"agent_id":"ag-1","agent_name":"hello","workflow_name":"hello",` +
			`"deployment_name":"dep-1","is_active":true,"is_default":true,"chat_url":"https://chat",` +
			`"channels":{"triggers":[{"inbound_id":"github:issue","trigger_id":"t1","webhook_id":"w1"}]}}`))
	}))
	t.Cleanup(server.Close)

	agent, err := agents.New("mistral-large-4", agents.WithName("hello"), agents.WithInstructions("Be brief"))
	require.NoError(t, err)
	entry := workerbridge.New(workerbridge.Options{Env: app.Env{
		"MISTRAL_API_KEY": "key", "AGENTS_SDK_DEPLOY_CONTROL_PLANE_URL": server.URL}})
	var ready workerrunner.Ready
	// The worker cannot reach a Temporal server here: the registration is what this test checks, and the
	// readiness is reported before the worker starts.
	// The worker cannot reach a Temporal server here: the registration is what this test checks, and the
	// readiness is reported before the worker starts.
	_ = entry.Serve(context.Background(), agent, workerrunner.ServeOptions{SendConfig: true}, func(r workerrunner.Ready) {
		ready = r
	})
	assert.Equal(t, "hello", body["agent_name"])
	assert.Equal(t, "hello", body["workflow_name"])
	// `default` is left out of the body at its default (true), as Python's exclude_if does.
	assert.NotContains(t, body, "default")
	assert.NotContains(t, mustUnderstand, "default")
	harness, _ := body["harness_config"].(map[string]any)
	assert.Equal(t, "mistral-large-4", harness["model_name"])
	assert.Equal(t, "Be brief", harness["instructions"])
	assert.Equal(t, "ag-1", ready.AgentID)
	assert.Equal(t, "dep-1", ready.DeploymentName)
	assert.Equal(t, "https://chat", ready.ChatURL)
	assert.True(t, ready.IsDefault)
	require.Len(t, ready.Triggers, 1)
	assert.Equal(t, "github:issue", ready.Triggers[0].InboundID)
	assert.Equal(t, "t1", *ready.Triggers[0].TriggerID)
}

// TestServeAsNonDefaultMarksTheSetting checks `--no-default`: the body sends default=false and marks it, so a
// control plane that does not know the setting refuses instead of serving a default version.
func TestServeAsNonDefaultMarksTheSetting(t *testing.T) {
	var body map[string]any
	var mustUnderstand string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mustUnderstand = r.Header.Get("X-Mistral-Must-Understand")
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		_, _ = w.Write([]byte(`{"agent_id":"ag-1","agent_name":"hello","workflow_name":"hello","deployment_name":"dep-1"}`))
	}))
	t.Cleanup(server.Close)

	agent, err := agents.New("mistral-large-4", agents.WithName("hello"))
	require.NoError(t, err)
	entry := workerbridge.New(workerbridge.Options{Env: app.Env{
		"MISTRAL_API_KEY": "key", "AGENTS_SDK_DEPLOY_CONTROL_PLANE_URL": server.URL}})
	_ = entry.Serve(context.Background(), agent, workerrunner.ServeOptions{NonDefault: true}, nil)

	assert.Equal(t, false, body["default"])
	assert.Contains(t, mustUnderstand, "default")
}

// TestServeWithoutSendConfigRegistersOnlyTheName checks that --send-config=false sends no configuration.
func TestServeWithoutSendConfigRegistersOnlyTheName(t *testing.T) {
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.NoError(t, json.NewDecoder(r.Body).Decode(&body))
		_, _ = w.Write([]byte(`{"agent_id":"ag-1","agent_name":"hello","workflow_name":"hello","deployment_name":"dep-1"}`))
	}))
	t.Cleanup(server.Close)

	agent, err := agents.New("mistral-large-4", agents.WithName("hello"), agents.WithInstructions("Be brief"))
	require.NoError(t, err)
	entry := workerbridge.New(workerbridge.Options{Env: app.Env{
		"MISTRAL_API_KEY": "key", "AGENTS_SDK_DEPLOY_CONTROL_PLANE_URL": server.URL}})
	_ = entry.Serve(context.Background(), agent, workerrunner.ServeOptions{}, nil)

	assert.NotContains(t, body, "harness_config")
	assert.Equal(t, "hello", body["agent_name"])
}

func TestWorkerOptionsCarryTheAgentsInbounds(t *testing.T) {
	declared, err := channels.New([]channels.Inbound{slack.NewMentions(channels.Webhook{ID: "w"}, nil, "")}, nil)
	require.NoError(t, err)
	agent, err := agents.New("mistral-medium-latest", agents.WithName("bot"), agents.WithChannels(declared))
	require.NoError(t, err)
	var options worker.Options
	require.NoError(t, workerbridge.WithChannels(&options, agent, "bot"))
	require.NotNil(t, options.InboundRouter)
	assert.True(t, options.InboundRouter.HoldsInbound("slack.mentions"))
	assert.False(t, options.InboundRouter.HoldsInbound("other"))
	assert.NotNil(t, options.OutboundSink)
}

func TestWorkerRefusesChannelsWithTheEncryptionKey(t *testing.T) {
	t.Setenv(worker.EncryptionKeyEnv, "000102030405060708090a0b0c0d0e0f")
	declared, err := channels.New([]channels.Inbound{slack.NewMentions(channels.Webhook{ID: "w"}, nil, "")}, nil)
	require.NoError(t, err)
	agent, err := agents.New("mistral-medium-latest", agents.WithName("bot"), agents.WithChannels(declared))
	require.NoError(t, err)
	var options worker.Options
	require.ErrorIs(t, workerbridge.WithChannels(&options, agent, "bot"), worker.ErrEncryptedChannels)
	plain, err := agents.New("mistral-medium-latest", agents.WithName("bot"))
	require.NoError(t, err)
	require.NoError(t, workerbridge.WithChannels(&options, plain, "bot"), "an agent without channels runs encrypted")
}
