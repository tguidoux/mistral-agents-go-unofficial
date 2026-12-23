# Parity suite

A differential test of the Go port against the Python SDK it mirrors (`mistralai-agents` 1.2.1 with
`mistralai-vibe-harness` 0.1.35, the "oracle"). Each scenario runs the same agent definition on both SDKs, against
the same scripted fake Mistral API, and the test compares what each did:

- every request the SDK sent (chat completion bodies: messages, tools with their schemas and descriptions, request
  parameters and metadata; the telemetry events it posted),
- the events the SDK gave to `on_event` / `OnEvent`, in order,
- the final turn records (type, text, output, stop reason, errors, callbacks),
- every error the calls returned.

Generated ids (sessions, turns, tool calls, entries, cursors, UUIDs in text) are replaced by placeholders numbered by
first appearance, so two runs compare equal when they made the same calls in the same order.

## Run it

```bash
parity/run.sh                 # every scenario; creates parity/.venv with uv the first time
parity/run.sh plain_reply     # one scenario
```

`run.sh` creates the oracle venv (`uv venv -p 3.12`, then
`uv pip install mistralai-agents==1.2.1 mistralai-vibe-harness==0.1.35`) and runs
`go test -tags parity ./parity/...`. Without the build tag (plain `go test ./...`, Bazel) the suite is not compiled.
`PARITY_PYTHON=/path/to/python` uses another oracle; `PARITY_SCENARIO=name` runs one scenario.

On a difference, the test prints the first differing lines and writes both traces to
`parity/.work/<scenario>.py.json` and `parity/.work/<scenario>.go.json`: `diff` them.

## Layout

| Path | What |
|------|------|
| `fake_server.py` | The scripted fake Mistral API: records every POST, answers each chat completion with the next step of the scenario's script (text, tool calls, finish reason, usage; `match` / `within` pick a step by the request's content, for subagents). |
| `scenarios/<name>.json` | The script of each scenario. |
| `python/run_scenario.py` | The Python driver: runs a scenario on the oracle, prints the normalized trace. |
| `go/main.go` | The Go driver: the same scenarios on the Go port, the same trace shape. |
| `tests/parity_test.go` | Runs both drivers per scenario (`//go:build parity`) and compares the traces. |

To add a scenario: write its script in `scenarios/`, the same agent and calls in both drivers under the same name.

## Accepted differences

None yet.
