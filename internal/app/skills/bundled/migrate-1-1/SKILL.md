---
name: migrate-1-1
description: Upgrade a Go program that uses the Mistral Agents SDK for Go from an earlier 1.x release to 1.2.1 or later. Use when the user asks to migrate, upgrade or fix deprecation warnings of the Agents SDK for Go.
---

# Migrate a Go program to Agents SDK 1.2.1 or later

You upgrade the user's Go program to `github.com/tguidoux/mistral-agents-go-unofficial` 1.2.1 or later. Keep its
behaviour. Change only what the SDK change needs.

Rules:

- Work on a branch. Commit after each section, so the user can review each one.
- Never drop a feature in silence. When an old name has no 1.2.1 equivalent, leave the code as close as you
  can, add a `// TODO(migrate-1.1)` comment, and list it in your report.
- Use only the new names in the code you write. A deprecated name still works in 1.2.1, but a later release
  removes it.
- The Go names are listed in `docs/python-mapping.md` of the SDK's repository: each public Python name has a Go
  counterpart there.

## 1. Update the dependency

```bash
go get github.com/tguidoux/mistral-agents-go-unofficial@v1.2.1
go mod tidy
```

## 2. Build and run the agent through the CLI

A project's `main.go` builds its agent and hands it to `agents.Serve`, which the `agents` CLI drives:

```go
import (
    "context"

    "github.com/tguidoux/mistral-agents-go-unofficial/agents"
    _ "github.com/tguidoux/mistral-agents-go-unofficial/agents/serve"
)

func main() {
    agent, err := agents.New("mistral-large-latest", agents.WithName("my-agent"))
    if err != nil {
        log.Fatal(err)
    }
    if err := agents.Serve(context.Background(), agent); err != nil {
        log.Fatal(err)
    }
}
```

Then `agents info`, `agents chat`, `agents serve` and `agents deploy` run it from the project's folder.

## 3. Check the names the release changed

- `agents.New(model, options...)` takes the Python keyword arguments as functional options: `WithName`,
  `WithInstructions`, `WithTools`, `WithEnvironment`, `WithConnectors`, `WithSkills`, `WithHooks`.
- A tool is `agents.NewTool(name, func(ctx context.Context, in In) (Out, error), options...)`; the input JSON
  Schema is generated from `In`'s struct tags.
- A turn's record is a value, never an error: `agents.RunAs[T]` decodes a completed turn's output as `T`.
- Sessions run on an `agents.Transport`: the local runtime in this process, or the remote transport of a
  deployed agent. Import `agents/remote` to register the remote one.

## 4. Verify

Run `go vet ./...` and `go test ./...`. An agent test uses `agents/testing.ScriptedModel`, so it runs without
a model or a network.
