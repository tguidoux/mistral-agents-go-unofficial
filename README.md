# Mistral Managed Agents for Go (unofficial)

Build an agent in Go. Try it on your laptop, with the same model as the Python
[`mistralai-agents`](https://pypi.org/project/mistralai-agents/) SDK (1.2.1), whose API this module mirrors.

> [!IMPORTANT]
> This is an **unofficial, community port**. It is not made, endorsed or supported by Mistral AI. For the official
> SDK, use the Python [`mistralai-agents`](https://pypi.org/project/mistralai-agents/) package. Report issues with this
> module here, not to Mistral AI. "Mistral" and "Mistral AI" are trademarks of Mistral AI.

An agent is a model and its instructions, plus the tools, sandboxes, connectors, skills and subagents it can use. Run it
in your process, chat with it from the `agents` CLI, serve it on your machine, or deploy it.

## Install

You need Go 1.26 or later, and a Mistral API key from [Studio](https://console.mistral.ai/api-keys).

```bash
go get github.com/tguidoux/mistral-agents-go-unofficial@latest
go mod tidy
export MISTRAL_API_KEY="<your-key>"
```

Versions follow the Python SDK's: `v1.2.1` of this module mirrors `mistralai-agents` 1.2.1. A fix of the Go port
itself is released as the next patch (`v1.2.2` is the 1.2.1 port with Go-only fixes); `agents.Version` names the
mirrored Python version and `agents.ModuleVersion` this module's.

## Hello world

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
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

A tool is a Go function. Its input struct becomes the JSON schema the model reads:

```go
type weatherIn struct {
	City string `json:"city" jsonschema:"description=The city to look up."`
}

weather, _ := agents.NewTool("get_weather", func(ctx context.Context, in weatherIn) (string, error) {
	return "Sunny in " + in.City, nil
}, agents.ToolDescription("Get the weather of a city."))

agent, _ := agents.New("mistral-large-4", agents.WithTools(weather))
```

By default the model calls a tool from a `run_typescript` program, so one program can chain several calls. A
program defines an `async function main()`, which the sandbox runs; it reaches a tool as
`tools.<namespace>.<name>(...)`, or `tools.client.<name>(...)` for a tool with no namespace. To offer a tool as a
plain tool call instead, declare it `direct`:

```go
weather, _ := agents.NewTool("get_weather", func(ctx context.Context, in weatherIn) (string, error) {
	return "Sunny in " + in.City, nil
}, agents.ToolDescription("Get the weather of a city."), agents.ToolAccess(agents.ToolAccessDirect))
```

## Test without a model

`agents/testing` scripts the model's answers, so a test runs without network:

```go
import script "github.com/tguidoux/mistral-agents-go-unofficial/agents/testing"

model := script.NewScriptedModel(
	script.RunTypescript(`async function main() {
  return await tools.client.get_weather({"city": "Paris"});
}`),
	script.Reply("Sunny."),
)
overridden, _ := agent.Override(model)
state, _ := overridden.Run(ctx, agents.UserText("Weather in Paris?"))
_ = model.AssertConsumed()
```

## The `agents` CLI

The CLI runs the agent a Go project exposes. End the project's `main.go` with `agents.Serve`, which hands the agent to
the CLI (import `agents/serve` for its side effect):

```go
import (
	"context"
	"log"

	"github.com/tguidoux/mistral-agents-go-unofficial/agents"
	_ "github.com/tguidoux/mistral-agents-go-unofficial/agents/serve" // serves the agent to the agents CLI
)

func main() {
	agent, err := agents.New("mistral-large-4", agents.WithName("weather"))
	if err != nil {
		log.Fatal(err)
	}
	if err := agents.Serve(context.Background(), agent); err != nil {
		log.Fatal(err)
	}
}
```

Install the CLI and create a project that already follows this layout:

```bash
go install github.com/tguidoux/mistral-agents-go-unofficial/cmd/agents@latest
agents init weather      # a Go module, main.go, Dockerfile, .env and a first commit
cd weather
```

| Command | What it does |
|---------|--------------|
| `agents init [NAME]` | Create a project that `agents deploy` deploys in one step: `go.mod`, `main.go`, `Dockerfile`, `.env`, a git repository with a first commit. Asks for the model and the API key. |
| `agents info [PATH]` | Build the project, read what its agent declares, and show any problem found in it. |
| `agents chat [NAME]` | Talk to the project's agent in this process, or to a served or deployed agent by name. `-m` sends one message and exits. |
| `agents serve [PATH]` | Run the agent on your machine, register it in your workspace, and print a link to trigger it. |
| `agents deploy [PATH]` | Deploy the agent with Studio: the platform builds the commit you pushed. |
| `agents list` | List this workspace's agents and whether they are running. |
| `agents logs NAME` | Print a deployed agent's logs (`-f` to follow, `--level`, `--json`). |
| `agents shutdown [NAME]` | Shut an agent down permanently (`--agent-id` for one version). |
| `agents app-server [PATH]` | Experimental: serve the agent's Sessions as JSON-RPC on a Unix socket, for another local process. |
| `agents skills add migrate-1.1` | Install a skill the SDK ships for your coding agent. |

Every command takes `--env-file .env` to read a project's `.env` first, as `uv run --env-file` does for a Python
project. The settings are the `AGENTS_SDK_*` and `MISTRAL_*` environment variables of the Python SDK.

## Learn more

- [Documentation](https://docs.mistral.ai/studio/agents/overview) (Python; the Go names are in
  [docs/python-mapping.md](docs/python-mapping.md))
- [docs/porting.md](docs/porting.md): how the Go port follows the Python SDK.

## Feedback

This is an unofficial Go port: ask questions and report bugs in this repository's
[issues](https://github.com/tguidoux/mistral-agents-go-unofficial/issues), not to Mistral. Report security problems
privately as described in [SECURITY.md](SECURITY.md). Never paste an API key in a report.

See [CONTRIBUTING.md](CONTRIBUTING.md) to build, test and send a change.
