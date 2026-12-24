package tests

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	agentstesting "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/transport/socket"
)

type repositoryInput struct {
	Name string `json:"name"`
}

func (repositoryInput) InputID() string { return "repository" }

// The served agent takes a start's sessionInputs and agent, as Python's agents/session/create does.
func TestAppServerStartsASessionWithInputsAndCustomization(t *testing.T) {
	tool, err := agents.NewTool("read_repo", func(ctx context.Context, _ struct{}) (string, error) {
		repo, err := agents.SessionInputValue[repositoryInput](ctx, "tool 'read_repo'")
		return "repo " + repo.Name, err
	}, agents.ToolDescription("Read."), agents.ToolAccess(agents.ToolAccessDirect),
		agents.ToolDepends(agents.Depends[repositoryInput]()))
	require.NoError(t, err)
	base, err := agents.New("mistral-large-latest", agents.WithName("scripted"), agents.WithInstructions("Base."),
		agents.WithTools(tool))
	require.NoError(t, err)
	model := agentstesting.NewScriptedModel(agentstesting.Call("read_repo", nil), agentstesting.Reply("Done."))
	agent, err := base.Override(model)
	require.NoError(t, err)
	path := serveApp(t, agent)
	client := socket.New(path, 10*time.Second)
	ctx := context.Background()

	_, err = client.Call(ctx, socket.CreateSessionMethod, map[string]any{
		"sessionInputs": map[string]any{"repository": map[string]any{"name": "x"}, "zeta": 1, "alpha": 2}})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "the served agent declares no Session input ['alpha', 'zeta']")

	// The socket transport sends both, as Python's create_socket_session does.
	transport := app.NewSocketTransportForTest(path)
	sessionID, _, err := transport.StartSession(ctx, nil, agents.StartRequest{
		SessionInputs: map[string]json.RawMessage{"repository": json.RawMessage(`{"name":"openaws"}`)},
		Agent:         &agents.SessionAgentCustomization{AdditionalInstructions: "Answer in French."}})
	require.NoError(t, err)
	_, _, err = transport.StartTurn(ctx, sessionID, agents.UserText("go"), "", nil)
	require.NoError(t, err)
	require.Eventually(t, func() bool { return model.Used() == 2 }, 10*time.Second, 20*time.Millisecond)
	assert.Contains(t, strings.Join(model.Transcript(0), "\n"), "Base.\n\nAnswer in French.")
	assert.Contains(t, strings.Join(model.Transcript(1), "\n"), "tool: repo openaws")
}
