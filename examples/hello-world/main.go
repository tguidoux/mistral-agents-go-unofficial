// Command hello-world runs one turn of an agent and prints its answer.
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	"github.com/tguidoux/mistral-agents-go-unofficial/examples/internal/outcome"
)

func main() {
	agent, err := agents.New("mistral-large-4")
	if err != nil {
		log.Fatal(err)
	}
	state, err := agent.Run(context.Background(), agents.UserText("Say hello"))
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
