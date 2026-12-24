package tests

import (
	"context"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/internal/app"
)

// The chat tests reach the app package's socket transport through its test seams.

func newSocketTransportForTest(path string) agents.Transport {
	return app.NewSocketTransportForTest(path)
}

func startRequest() agents.StartRequest { return agents.StartRequest{} }

func bindSession(transport agents.Transport, sessionID string) (*agents.Session, error) {
	return agents.BindSession(transport, sessionID)
}

func newTool() (agents.Tool, error) {
	return agents.NewTool("get_weather", func(ctx context.Context, in struct {
		City string `json:"city"`
	}) (string, error) {
		return "sunny in " + in.City, nil
	}, agents.ToolDescription("Weather for a city."))
}

func newAgentWithTool(tool agents.Tool) (*agents.Agent, error) {
	return agents.New("mistral-large-latest", agents.WithName("tooled"), agents.WithTools(tool))
}

var _ = context.Background
