# Examples

Each directory is a `main` package you can run with a Mistral API key:

```bash
export MISTRAL_API_KEY="<your-key>"
go run ./examples/hello-world
go run ./examples/tools
go run ./examples/structured-output
```

| Example | What it shows |
|---------|---------------|
| `hello-world` | One turn: `agents.New` and `agent.Run` |
| `tools` | A tool the model calls, with its schema built from a Go struct |
| `structured-output` | `agents.RunAs[T]`: the answer decoded into a struct |

When a turn does not end with an answer, each example exits with the reason: the failure's message and code, the
interruption's cause, or the stop reason (`examples/internal/outcome`).

`examples/tests` runs the same code against `agents/testing.ScriptedModel`, without a model or network.
