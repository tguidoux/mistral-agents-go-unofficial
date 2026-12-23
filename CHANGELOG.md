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

### Known gaps

- Every tool is offered to the model directly: there is no `run_typescript` (programmatic tool calling) runtime.
- MCP servers, connectors, skills and sign-ins from sources are declared but not run locally; the remote transport
  (`Agent.load_from`, deployed sessions, uploads) comes later.
- Koyeb service pools (`koyeb_service_pools.py`) are not ported: the service pool API is not in the koyeb-sdk the
  Python 1.2.1 ships against. The Koyeb readiness, create-phase, delete and API-error metrics are not emitted.
