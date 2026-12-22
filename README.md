# Mistral Managed Agents for Go

Build an agent in Go. Try it on your laptop, with the same model as the Python
[`mistralai-agents`](https://pypi.org/project/mistralai-agents/) SDK (1.2.1), whose API this module mirrors.

An agent is a model and its instructions, plus the tools, sandboxes, connectors, skills and subagents it can use. In
this version the agent runs in your process: deploying it (`agents serve`, `agents deploy`) comes in a later release.

## Install

You need Go 1.26 or later, and a Mistral API key from [Studio](https://console.mistral.ai/api-keys).

```bash
go get github.com/tguidoux/mistralai-agents-go
export MISTRAL_API_KEY="<your-key>"
```

## Hello world

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/tguidoux/mistralai-agents-go/agents"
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
	if text := state.Record().Text; text != nil {
		fmt.Println(*text)
	}
}
```

`agent.Run` sends one message and returns the result when the agent has answered.

## Tools

```go
type weatherIn struct {
	City string `json:"city"`
}

weather, _ := agents.NewTool("get_weather", func(ctx context.Context, in weatherIn) (string, error) {
	return "Sunny in " + in.City, nil
}, agents.ToolDescription("Get the weather of a city."))

agent, _ := agents.New("mistral-large-4", agents.WithTools(weather))
```

## Test without a model

`agents/testing` scripts the model's answers, so a test runs without network:

```go
import script "github.com/tguidoux/mistralai-agents-go/agents/testing"

model := script.NewScriptedModel(
	script.Call("get_weather", map[string]any{"city": "Paris"}),
	script.Reply("Sunny."),
)
overridden, _ := agent.Override(model)
state, _ := overridden.Run(ctx, agents.UserText("Weather in Paris?"))
// state.(agents.Completed).ToolCalls[0].Name == "client.get_weather"
_ = model.AssertConsumed()
```

## Learn more

- [Documentation](https://docs.mistral.ai/studio/agents/overview) (Python; the Go names are in
  [docs/python-mapping.md](docs/python-mapping.md))
- [docs/porting.md](docs/porting.md): how the Go port follows the Python SDK.

## Feedback

Ask questions and report bugs on the [Mistral AI Discord](https://discord.gg/mistralai). Never paste an API key in a
report.
