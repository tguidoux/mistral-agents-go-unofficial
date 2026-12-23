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

- Programmatic tool calling: `run_typescript` runs the model's TypeScript programs in an embedded JavaScript engine
  (esbuild + goja), with `search_tool_functions`, `tools.self.sleep`, a time budget per program
  (`program_timeout_seconds`, 60 seconds by default) and `ToolError`s a program can catch. A tool with the default
  `model_access` is reached from a program; a `direct` one is a tool call.
- `agents/pattern`: `web_fetch`, `web_search`, the `WebSearch` connector, `StructuredOutputHook[T]` and
  `GitIdentity`; `agents/experimental/pattern`: `generate_image`, `edit_image`, `analyze_image`, `ocr_document` and
  the `UnifiedSearch` connector; `agents/redaction`: the regex, attribute and callback policies.

### Known gaps

- A `run_typescript` program runs once: the Go runtime does not replay a program around a pending tool call, so
  `step()`, the durable `Date`/`Math.random` and the `max_effects`/`max_operations` budgets are not ported, and
  `search_tool_functions` has no `all_connector_capabilities` mode (connectors do not run locally).
- `analyze_image` and `ocr_document` need the Session's sandbox; the local runtime gives a tool no sandbox yet, so
  they answer that they cannot reach it until the sandbox phase lands.
- MCP servers, connectors, skills, sign-ins from sources and sandboxes other than `DangerousLocalSandbox` are declared
  but not run locally; the remote transport (`Agent.load_from`, deployed sessions, uploads) comes later.
