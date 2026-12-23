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
first appearance, so two runs compare equal when they made the same calls in the same order. What only timing
decides is ordered first: the telemetry posts (sent in the background by both SDKs) lead the request list, and the
model calls are grouped by session (the root's, then each child's), each session's own order kept.

Both drivers define the same agent: the Go driver's input types carry the names and titles Pydantic derives from the
Python functions (`GetWeatherArgs`, `title=City`, the output model `Answer`), and its failing tool returns a
`RuntimeError`, so both SDKs send and report the same schemas and type names.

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
| `fake_server.py` | The scripted fake Mistral API: records every POST, answers each chat completion with the next step of the scenario's script (text, text in `chunks`, tool calls, finish reason, usage, `delay`; `match` / `within` pick a step by the request's content, for subagents). |
| `scenarios/<name>.json` | The script of each scenario. |
| `python/run_scenario.py` | The Python driver: runs a scenario on the oracle, prints the normalized trace. |
| `go/main.go` | The Go driver: the same scenarios on the Go port, the same trace shape. |
| `tests/parity_test.go` | Runs both drivers per scenario (`//go:build parity`) and compares the traces. |

To add a scenario: write its script in `scenarios/`, the same agent and calls in both drivers under the same name.

## Accepted differences

The test skips a scenario listed in `knownDifferences` (`tests/parity_test.go`) while it differs, and fails once it
matches, so that the entry is removed. The comparison also masks one field, below.

| Where | Python | Go | Why |
|-------|--------|----|-----|
| `run_typescript_tool`, `subagent_spawn` (skipped) | The history and events show the calls the program made (`client.get_weather`, `agents.spawn`, each with its result), not the `run_typescript` call; `Completed.tool_calls` lists them; the model reads `main()`'s value as JSON (`"Sunny in Paris"`). | The history shows the `run_typescript` call and its `code_result`, which the model reads. | The program runtime (`internal/harness/program_runtime.go`) is rewritten by another change (replayable workflows); its program rendering and its inner entries belong there. Everything around it (the tools offered, the system prompt, the `agents.*` results, `wait`, the child's prompt and metadata, the child result note) already matches. |
| `InvalidOutput.error` (masked) | Pydantic's message: `1 validation error for Answer\nscore\n  Field required [type=missing, ...]`. | The JSON Schema validator's: `score: Field required`. | Go validates against the JSON Schema, not a Pydantic model; the message is meant for people, and the record's other fields (raw text, no output, one model call) match. |

Behaviour outside the scenarios that is known to differ:

- `search_tool_functions` answers with Python's YAML front matter and TypeScript declarations; Go answers JSON.
- An error's type name comes from the Go error type (`errorString` for `errors.New`), where Python names the
  exception class.
