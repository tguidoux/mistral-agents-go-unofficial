# Changelog

Versions mirror the Python [`mistralai-agents`](https://pypi.org/project/mistralai-agents/) releases.
The upstream changelog of each version applies; this file lists the Go-specific notes.

## [1.2.1] - 2026-12-22

### Added

- First Go release, mirroring `mistralai-agents` 1.2.1: agents, tools, hooks, subagents, connectors, skills,
  sandboxes, sessions (local and remote), channels, the Temporal worker and the `agents` CLI.
- Authoring layer of package `agents`: `agents.New` and its options, tools (`NewTool`, `NewClientTool`, JSON Schema
  from Go types), hooks, subagents, sandboxes, connectors, skills, secrets, permissions, settings and patches, the
  error hierarchy (`errors.Is(err, agents.ErrAgents)`), and the record, event, entry and content types with
  `Unknown*` fallbacks. See `docs/python-mapping.md`.
- Local runtime: `Agent.Run`, `RunAs[T]`, `Agent.StartSession`, `Agent.Session` / `GetSession`, `Session` and `Turn`
  handles (send, start, run, steer, answer, interrupt, cancel, instructions, events as `iter.Seq2`), handlers
  (`OnApproval`, `OnSignIn`, `OnClientTool`, `OnEvent`), `LocalRuntime` with JSON-file journals and an event log,
  `ListSessions`, a local `Client`, file embedding for messages, and the `agents.Transport` seam for the remote
  transport of a later release.
- `internal/harness`: the agent loop the Python SDK runs in the closed `mistralai-vibe-harness` wheel, re-implemented
  from its documented behaviour (hooks, permissions and approvals, client tools, tool errors, structured output,
  compaction, model call timeouts, subagents), with Mistral, OpenAI-compatible and Anthropic providers.
- `agents/testing`: `ScriptedModel` and `Agent.Override`, to run agents in tests without a model.
- Sandboxes at runtime (`internal/sandbox`): the built-in `read_file`, `write_file`, `edit`, `bash` and
  `process_*` tools run on every sandbox kind. `DangerousLocalSandbox` on the host, `LocalDockerSandbox` in a
  Docker container (Engine API on the Unix socket), `BashkitSandbox` in an in-process virtual bash, `MistralSandbox`
  on Mistral Cloud (Koyeb REST API, Sandbox Proxy bootstrap and lifecycle, file upload through the sandbox), the
  experimental `BlokhusSandbox` (microVMs, volumes, pause and checkpoints) and `SocketSandbox` (a sandbox a caller
  serves on a Unix socket). Sandbox hooks run on create and destroy, the sandbox is released when its session ends,
  a lost managed sandbox is replaced, and a subagent shares its root session's sandbox with the tools its access
  level gives. `agents/experimental` re-exports `BlokhusSandbox`, `BlokhusVolume` and `SocketSandbox`.

- Programmatic tool calling: `run_typescript` runs the model's TypeScript programs in an embedded JavaScript engine
  (esbuild + goja), with `search_tool_functions`, `tools.self.sleep`, a time budget per program
  (`program_timeout_seconds`, 60 seconds by default) and `ToolError`s a program can catch. A tool with the default
  `model_access` is reached from a program; a `direct` one is a tool call.
- `agents/pattern`: `web_fetch`, `web_search`, the `WebSearch` connector, `StructuredOutputHook[T]` and
  `GitIdentity`; `agents/experimental/pattern`: `generate_image`, `edit_image`, `analyze_image`, `ocr_document` and
  the `UnifiedSearch` connector; `agents/redaction`: the regex, attribute and callback policies.

- Remote transport (`internal/transport/remote`): the sessions of a deployed agent over the Agents API, behind the
  same `agents.Transport` seam as the local runtime. Send message, start turn, steer, interrupt, cancel, upsert and
  delete instructions on their Session protocol routes (retried within the outcome budget, with a `/commands`
  fallback), answer callbacks, start a session (`SessionStartupTimeoutError` when it never reports ready), read
  events with the transport's own resumable event ids, follow the event stream with a bounded reconnection
  (`RemoteStreamLostError`), upload files, and seal and open the content of encrypted sessions (`ContentKey`,
  AES-GCM in the Workflows codec's partial mode).
- The remote API of package `agents`: `LoadFrom`, `Client` (list, bind and create deployed sessions),
  `ListSessionsOn`, `LoadSession`, `Agent.UploadFile`, and `agents/experimental.Attach` (the raw Session protocol
  client). Import `agents/remote` to register the transport.
- `internal/transport/unixjsonrpc` and `internal/transport/socket`: JSON-RPC 2.0 over the `agents app-server`
  session socket, with the Session API errors the server reports by name raised again on the client.
- The app layer (`internal/app`) and the `agents` CLI (`cmd/agents`): `agents init` creates a Go project (a module,
  a `main.go` that serves its agent, a Dockerfile, a `.env` and a first commit), `agents info` builds it and shows
  what it declares, `agents chat` talks to the project's agent in-process or to a served or deployed agent by name,
  `agents serve` registers it in the workspace, `agents deploy` sends the pushed commit to Studio, and `agents list`,
  `agents logs` and `agents shutdown` manage the deployed agents. `agents app-server` serves a project's Sessions as
  JSON-RPC on a Unix socket. A Go project exposes its agent with `agents.Serve(ctx, agent)`.
- `AGENTS_SDK_STRICT_SOURCES`: a start cancels the session and raises `SourcesLeftOutError` when an MCP server or
  a connector was left out.

### Known gaps

- Koyeb service pools (`koyeb_service_pools.py`) are not ported: the service pool API is not in the koyeb-sdk the
  Python 1.2.1 ships against. The Koyeb readiness, create-phase, delete and API-error metrics are not emitted.
- A `run_typescript` program runs once: the Go runtime does not replay a program around a pending tool call, so
  `step()`, the durable `Date`/`Math.random` and the `max_effects`/`max_operations` budgets are not ported, and
  `search_tool_functions` has no `all_connector_capabilities` mode (connectors do not run locally).
- MCP servers, connectors, skills and sign-ins from sources are declared but not run locally.
- `agents serve`, `agents deploy` and the hidden `run-worker` / `run-shared-worker` reach the Temporal worker
  through `internal/app/workerrunner`; until the worker package registers its entry point, they say the worker is
  not available in this build. The datalake telemetry and the GenAI tracing of the worker are not ported.
- The tests that build a Go project (`agents init`, `agents info`, the loader) need a `go` command and a module
  cache: they run under `go test` and skip under the Bazel sandbox.
