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
- `AGENTS_SDK_STRICT_SOURCES`: a start cancels the session and raises `SourcesLeftOutError` when an MCP server or
  a connector was left out.

### Known gaps

- Every tool is offered to the model directly: there is no `run_typescript` (programmatic tool calling) runtime.
- MCP servers, connectors, skills, sign-ins from sources and sandboxes other than `DangerousLocalSandbox` are declared
  but not run locally.
- The socket transport calls the app server's procedures and maps its errors, but does not yet adapt the harness
  wire models (camelCase by alias) to the `agents.Transport` seam; the datalake telemetry and the GenAI tracing of
  the worker are not ported.
