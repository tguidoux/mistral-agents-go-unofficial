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
)

// recordingOutput is a ChatOutput that keeps what a turn reported.
type recordingOutput struct {
	reply       strings.Builder
	toolCalls   []string
	toolResults []string
	notices     []string
	failed      []string
	cancelled   []string
}

func (o *recordingOutput) Reply(text string) { o.reply.WriteString(text) }
func (o *recordingOutput) ReplyDone()        { o.reply.WriteString("\n") }
func (o *recordingOutput) ToolCall(name string, _ json.RawMessage) {
	o.toolCalls = append(o.toolCalls, name)
}
func (o *recordingOutput) ToolPartialResult(string, string) {}
func (o *recordingOutput) ToolResult(name, errText string) {
	o.toolResults = append(o.toolResults, name+" "+errText)
}
func (o *recordingOutput) AskApproval(agents.OpenApproval) app.ApprovalAnswer {
	return app.ApprovalDeny
}
func (o *recordingOutput) Notice(message string)       { o.notices = append(o.notices, message) }
func (o *recordingOutput) TurnFailed(message string)   { o.failed = append(o.failed, message) }
func (o *recordingOutput) TurnCancelled(reason string) { o.cancelled = append(o.cancelled, reason) }

// TestRunTurnReportsTheReplyOfAProjectAgent runs a turn on an agent served over the socket, as `agents chat`
// does with a project's own process.
func TestRunTurnReportsTheReplyOfAProjectAgent(t *testing.T) {
	agent := scriptedAgent(t, agentstesting.Reply("Sunny in Paris."))
	path := serveApp(t, agent)
	transport := newSocketTransportForTest(path)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	sessionID, _, err := transport.StartSession(ctx, nil, startRequest())
	require.NoError(t, err)
	session, err := bindSession(transport, sessionID)
	require.NoError(t, err)
	output := &recordingOutput{}
	completed, err := app.RunTurn(ctx, session, "Weather in Paris?", output)
	require.NoError(t, err)
	assert.True(t, completed)
	assert.Equal(t, "Sunny in Paris.\n", output.reply.String())
}

// TestRunTurnReportsAToolCallAndItsResult runs a turn that calls a tool.
func TestRunTurnReportsAToolCallAndItsResult(t *testing.T) {
	tool, err := newTool()
	require.NoError(t, err)
	agent, err := newAgentWithTool(tool)
	require.NoError(t, err)
	overridden, err := agent.Override(agentstesting.NewScriptedModel(
		agentstesting.RunTypescript("async function main() { const r = await tools.client.get_weather({city: 'Paris'}); return r; }"),
		agentstesting.Reply("Sunny.")))
	require.NoError(t, err)
	path := serveApp(t, overridden)
	transport := newSocketTransportForTest(path)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	sessionID, _, err := transport.StartSession(ctx, nil, startRequest())
	require.NoError(t, err)
	session, err := bindSession(transport, sessionID)
	require.NoError(t, err)
	output := &recordingOutput{}
	completed, err := app.RunTurn(ctx, session, "Weather?", output)
	require.NoError(t, err)
	assert.True(t, completed)
	// The tool runs inside the program: the chat reports the call the program made and its result (Python).
	assert.Equal(t, []string{"get_weather"}, output.toolCalls)
	assert.NotEmpty(t, output.toolResults)
	assert.Equal(t, "Sunny.\n", output.reply.String())
}
