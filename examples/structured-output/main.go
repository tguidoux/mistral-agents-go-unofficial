// Command structured-output runs a turn whose answer must match a struct.
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/tguidoux/mistralai-agents-go/agents"
)

type person struct {
	Name string `json:"name" jsonschema:"description=The person's full name."`
	Age  int    `json:"age" jsonschema:"description=The person's age in years.,minimum=0"`
}

func main() {
	agent, err := agents.New("mistral-large-4")
	if err != nil {
		log.Fatal(err)
	}
	who, _, err := agents.RunAs[person](context.Background(), agent, agents.UserText("Ada Lovelace, in a struct."))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%+v\n", who)
}
