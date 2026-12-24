// Command tools gives an agent a tool the model calls to answer.
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/examples/internal/outcome"
)

type weatherIn struct {
	City string `json:"city" jsonschema:"description=The city to look up."`
}

func main() {
	weather, err := agents.NewTool("get_weather", func(ctx context.Context, in weatherIn) (string, error) {
		return "Sunny in " + in.City, nil
	}, agents.ToolDescription("Get the weather of a city."))
	if err != nil {
		log.Fatal(err)
	}
	agent, err := agents.New("mistral-large-4", agents.WithTools(weather))
	if err != nil {
		log.Fatal(err)
	}
	state, err := agent.Run(context.Background(), agents.UserText("What's the weather in Paris?"))
	if err != nil {
		log.Fatal(err)
	}
	if err := outcome.Check(state); err != nil {
		log.Fatal(err)
	}
	if text := state.Record().Text; text != nil {
		fmt.Println(*text)
	}
}
