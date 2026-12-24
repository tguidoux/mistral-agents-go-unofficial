# Changelog

Versions mirror the Python [`mistralai-agents`](https://pypi.org/project/mistralai-agents/) releases.
The upstream changelog of each version applies; this file lists the Go-specific notes.

## [Unreleased]

Parity work: `parity/` runs the Python package (`mistralai-agents` 1.2.1, harness 0.1.35) and the Go port against
the same fake Mistral server and compares every request, event, record and error (`parity/README.md`).

### Added

- `Agent.StartSession` takes `agents.WithSessionInputs(...)` and `agents.WithSessionAgent(...)` (Python
  `session_inputs=` and `agent=`), for local and deployed agents, with Python's checks and error messages;
  `Hook.Depends` declares a hook's inputs. The worker and the app server pass session inputs and
  `additional_instructions` through.
- `parity/`: the differential suite against the Python oracle (`parity/run.sh`), with scenarios for replies,
  instructions, tools, structured output, tool errors, permissions, hooks, limits, multi-turn, steering,
  interrupts, compaction, programs and subagents.
- Local sessions run `RemoteMCP` servers (official MCP Go SDK): direct, programmatic and both model access,
  `auth_header_env_vars`, `disabled_tools`, timeouts, failure notices and recovery context, as in Python.
- Local sessions run Mistral connectors (named and `all_connectors()`), with `request_sign_in` and
  `list_unauthenticated_sources` answered through `OnSignIn`.
- Local sessions serve `LocalSkillBundle` and `RegistrySkill` as sandbox files with the `skill` tool, and
  `SandboxWorkspaceSkills`; `SkillProvisioningError` added. `AGENTS_SDK_STRICT_SOURCES` applies to local sessions.
- `run_typescript` programs are replayable workflows, as in the Python harness: a call waiting for an approval, a
  client tool or a hook pauses the program, which replays from the start with the recorded results once answered.
  `Date`, `performance.now()`, `Math.random()`, `crypto.*` and `Promise.race/any` replay the same values;
  `max_effects`, `max_operations`, the time budget (paused while waiting), `tools.self.sleep({seconds})` and
  `step()` work as in Python, with the same `ToolError` codes and result text.
- `agents.State`, `agents.SandboxPolicy`, `agents.StateMap`, `agents.SavedStateTooLargeError`,
  `MaxSavedValueBytes` and `MaxSavedTotalBytes`, written byte for byte as Python's `model_dump_json`, with
  Python's 64 KiB / 256 KiB limits.
- `agents app-server` serves `app_server/subagents/list` and `app_server/catalog/list`, so `Session.Subagents` and
  `ListSessions` work over the socket; it runs its own local runtime.
- Experimental: `agents/experimental` adds `CustomSandbox` (a sandbox you implement), `ResolveFileSource` and
  `SandboxExists`.
- MistralSandbox claims sandboxes from Koyeb service pools when `AGENTS_SDK_MISTRAL_SANDBOX_POOL_SCOPE` is set
  (`mistral.SyncServicePools` syncs them), records the Koyeb readiness, create, create-phase, exec, delete and
  API-error metrics, and refuses a self-hosted sandbox gateway that does not resolve.

- Worker: the listen mailbox workflow (`worker.BuildMailboxWorkflow`, `worker.MailboxWorkflowName`) and its
  activities, with the inbound ledger rules of Python 1.2.1.
- `agents serve` and the worker run the agent's inbound handlers on the channel events its Sessions receive
  (`internal/channels/workerchannels`). Outbounds still receive no events, as in Python 1.2.1.
- Worker: customer completion headers from Albe; with `AGENTS_SDK_USE_IDENTITY_HEADERS`, a Session's Mistral
  completions go to the completion gateway as its caller, with the headers read before each call.
- Worker: agent-runtime OpenTelemetry metrics (per run, turn, model attempt and Koyeb sandbox) when
  `AGENTS_SDK_RUNTIME_METRICS_ENABLED` is set.
- Worker: a managed sandbox's provisioning shows as a progress notice; a Blokhus sandbox is checkpointed when idle
  and restored from its last checkpoint after a loss; sandbox access follows Python's.
- Worker: the Session Workflow opens sealed start values first and refuses what it cannot run; sealed
  continuation values over 64 KiB are stored zstd-compressed (`zstd:` + base64), interoperable with Python.
- Worker: encrypted Sessions run. With `AGENTS_SDK_ENCRYPTION_KEY`, the worker seals what it sends to Temporal
  (activities `<name>_sealed`, sealed failures, the `encrypted-partial` payload codec) and the content of every event
  it publishes with the Session's key; a keyed worker refuses the plain activities.
- Worker: `Options.SendsUserTrainingChoice` and `Options.ComplianceHeaders` complete a Session's completion identity,
  including the root Session's own user band; model-attempt metrics carry the call's real provider and history mode.
- Datalake telemetry: `DATALAKE_OTEL_EXPORTER_OTLP_PROTOCOL=grpc` (the default) exports over OTLP gRPC, insecure
  only for a loopback endpoint; an unknown protocol is refused.

### Changed

- The local runtime sends the model what the Python harness sends: its system prompt sections, keyed
  instructions and context as `<Context>` blocks in the next user message, plain-string content, `metadata`,
  `parallel_tool_calls`, `stream_options` and `prompt_cache_key`.
- Events arrive in Python's order (user entry, `TurnStarted`, `SessionUpdated`, then each tool call opened with
  its arguments delta and completed before its result); there is no `TurnUpdated`, and `on_event` also gets the
  session events of the turn's span. Tool call ids in the history are the harness's own.
- The history and events of a `run_typescript` program show the calls it made, not the `run_typescript` call;
  the model reads the value `main()` returned. A call refused or skipped is recorded with its finished result.
- `search_tool_functions` answers as the Python harness: BM25-ranked candidates with scores, a YAML front matter,
  TypeScript declarations in details mode, `all_connector_capabilities`, the connector filter and guidance, and
  jsonschema-style `InvalidToolCall` errors. A search is shown as an info notice ("Searched for relevant tools")
  instead of tool call entries, and is not listed in `tool_calls`. All the calls of a reply are opened first, so the
  model reads them as one assistant message.
- `tools.agents.*` and `wait` match the Python harness: schemas (with key order), descriptions, search
  declarations and scores, argument errors, and the spawn, fork, message, interrupt and list results.
- `permission_mode="ask"` and permission policies no longer ask before `run_typescript` or
  `search_tool_functions` themselves: only the calls a program makes are decided, as in Python.
- An invalid structured output is reported at once, with its raw text, and is not retried. A completed turn
  without an output type has its text (or `""`) as output, also when it stopped early.
- Auto-compaction follows Python's trigger, summary request and rebuilt view, and adds a checkpoint entry; the
  summary is no longer the turn's answer.
- Subagents are reached as `tools.agents.*` inside `run_typescript`, with a direct `wait` tool; children can start
  the tree's subagents, and a child's result reaches the parent in Python's words, as a context entry.
- A local session posts `agents.session_started` to `/v1/datalake/events` when telemetry is on and a token is set,
  as Python does.
- MistralSandbox's deployment definition matches koyeb-sdk 1.7.0, and its settings are read from the same
  variables as Python. Experimental BlokhusSandbox falls back to an empty sandbox on a refused checkpoint or a tag
  without Docker, refuses failed volume mounts for good, and validates `checkpoint_tag` like Python.
- The `agents init`/`info` and `LoadApp` tests run under `bazel test` with the hermetic Go SDK (tag
  `requires-network`).
- Removed the `github.com/dop251/goja_nodejs` dependency.
- Renamed: the context helper `agents.WithSessionInputs(ctx, ...)` is now `agents.ContextWithSessionInputs`.
- A remote start body sends `initial_command`, `app_context` and `session_inputs` as `null`, and
  `initial_subscriptions` and `toolsets` as `[]`, as Python does.
- Fix: `SessionAdditionalInstructionsMaxLength` is 8000, as in Python.
- Fix: `ContentKey.Seal`/`Open` read and write the same sealed form as the Python SDK.
- Fix: a worker Session's later Turns no longer publish the earlier Turns' events again.
- A worker with `AGENTS_SDK_ENCRYPTION_KEY` refuses an agent that declares channels, as Python does.

### Known gaps

- Encrypted Sessions: sealed patches (`encrypted_patches`) and separate sealed session events are not sent; an
  entry is published sealed when added and again when completed. On a shared worker, the caller is not checked
  against the Workflows execution token (the Go worker has no execution-token client).
- Messages to idle subagents support only the `none` wake mode (`hold_after_stop` and wake-idle are not ported).
- Program error stacks are goja's, not V8's; the approvals of a parallel batch open one after another; a
  program's state is not kept across a restore.
- An invalid structured output's message is the JSON Schema validator's, not Pydantic's; a Go error's type name
  is its Go type.
- The Blokhus SDK is not published, so its wire format comes from the Python call sites only.

## [1.2.1] - 2026-12-22

### Added

- The durable worker (`internal/app/worker`, `internal/sessionworkflow`): the Temporal Session Workflow and its
  activities, with the send message, start turn, steer, interrupt, cancel, callback answer, instructions and
  subagent commands as Updates and the `submit_command` signal; the Session limit clock (lifetime, idle and the
  sandbox idle release), Continue-As-New that carries the conversation, the start input read and refused with its
  failure code, a revived Session's stored conversation, the Session control plane, the inbound and outbound seam
  for channels, and `worker.Run(ctx, opts)` for the CLI's `run-worker` and `run-shared-worker`.
- The datalake telemetry (`internal/transport/telemetry`): the `agents.*` events, the OTLP log exporter over HTTP
  or `track=true` log lines, the `/v1/datalake/events` poster, the bounded usage queue, and the Studio GenAI tracer.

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

- Channels (`agents/experimental/channels`, `internal/channels`): the inbounds an agent declares with
  `agents.WithChannels(channels.New(inbounds, outbounds))` and the session each event reaches (`channels.Per`,
  `NewSessionRule`, `ThisSessionRule`), the Slack built-ins (`slack.NewMentions`, `NewDirectMessages`, `NewMessages`,
  `NewChannelMessages`, `NewSlashCommands`, `NewReactions`) and the GitHub ones (`github.NewPullRequests`,
  `NewPullRequestComments`, `NewIssues`, with the agent marker that keeps the agent's own writing from coming back to
  it), their typed events, prompts, session keys and fixtures, the shared routing module, the handler contract
  (`internal/channels.RunInboundHandler`, with the served agent's retries), the sender scope behind
  `ctx.session.channels`, and the testing hub (`channels/testing.NewHub`) that delivers fixture events to an
  in-process agent's sessions with a `ScriptedModel`. `Agent(channels=)` validates as Python does: a session's own
  rule and a duplicate id are refused, an agent that acts as the session's user cannot declare inbounds or
  interactive outbounds, and outbounds are checked then refused as `unsupported`, as in Python 1.2.1. Go adds the
  outbounds Python only documents (`slack.Thread` with approval cards a click answers, `github.Comments`), the
  outbound routing (`internal/channels.OutboundSet`) and a webhook `net/http` handler for `agents serve`
  (`internal/channels.WebhookHandler`) with Slack's and GitHub's HMAC signature verification; the Python SDK ships
  no webhook endpoint and verifies no signature, which Mistral's Triggers does for it.

### Changed

- A `run_typescript` program defines `async function main()`, which the sandbox runs, as the tool's description
  tells the model. The README, the examples and the hint `ScriptedModel` gives for a tool the model cannot call
  directly showed a bare top-level `return`, which does not compile; they now show a whole program.
- `tool_errors="raise"` ends the turn when a tool a program called raised, even when the program caught the
  `ToolError`, as Python's "the caller ends the turn instead" says.
- `max_identical_tool_failures` counts the failures of the tools a program calls, across the programs of a turn.
- `Turn.Answer` refuses a callback ID that is not a UUID before it sends anything, as Python's `ValueError` does.
- A reply cut at the output token limit is asked again, shorter, up to 6 times before the turn stops with
  `output_limit`, as Python documents.
- A `run_typescript` program that awaits a sleep or a slow tool ends at its time budget, and `Interrupt` and
  `Cancel` no longer wait for it.
- `agents chat` follows a project's turn with a long poll instead of reading its events in a loop.
- The worker's `Close` of a Session stops its sandbox and frees the Session from the runtime.
- The event log keeps each session's file open, and a file journal appends a turn's events to
  `<session id>/session.events.jsonl` instead of rewriting them all in `session.json`.
- The CLI removes the binary it builds for a project once it no longer runs it.
- `Agent.With` and `WithModel` on a `LoadFrom` handle return a handle to the same deployment, with its name, as
  Python's `model_copy` does; they used to return a local agent. `Agent.Override` on a handle returns Python's
  `SdkError` instead of being ignored.
- The pointer getters of `Agent` and `Subagent` (`Builtins`, `PermissionPolicy`, `SubagentPolicy`, `MaxIterations`,
  ...) return copies, and the options copy what they take: an agent no longer changes after `New`.
- `WithSubagentPolicy` gives a field left at its zero value its documented default, so
  `SubagentPolicy{MaxDepth: 3}` is valid.
- `WithOutputOf[T]` and `RunAs[T]` refuse a `T` whose schema is not an object, as `WithOutputType` does, and
  `WithOutputOf` returns its schema error from the call instead of dropping it.
- `AgentSettings`, `AgentSettingsPatch`, `SessionAgentSettingsPatch` and their nested settings refuse a field they do
  not have (`<field>: Extra inputs are not permitted`), as Python's `extra="forbid"` models do; the `Unknown*`
  members of the kind unions still keep every field. New `agents.SessionRefusedSettings` mirrors
  `session_refused_settings`, and `SessionAgentCustomization` refuses those settings with its reasons.
- Keyed instructions keep their declared order end to end: `agents.KeyedInstructions` (ordered, with JSON that
  writes and reads its keys in order) replaces `map[string]string` in `AgentSettings.KeyedInstructions`,
  `AgentSettingsPatch.KeyedInstructions`, `DeployHarnessConfig.KeyedInstructions` and `WithKeyedInstructions`;
  `Agent.OrderedKeyedInstructions` returns them.
- The deploy body sends `tool_errors` when it is not the default, as Python's does.
- No exported API names an internal type: `LocalRuntimeOptions.Journals` takes an `agents.JournalFactory` of
  `agents.Journal`; `testing.ReplyWithUsage` and `ReplyStep.Usage` take a `testing.Usage`;
  `ScriptedModel.Complete` and `Agent.CompileHarness` are no longer exported; `tool.ImageToolClient` and
  `tool.FileAnalysisClient` take a `tool.ClientOptions` (API key, server URL, HTTP client, attempts).
- `LoadSession` carries a `Deprecated:` marker, as Python's `Agent.load_session` is deprecated for
  `LoadFrom(...).Session(id)`.

### Security

- Built with Go 1.26.12 (`toolchain go1.26.12` in `go.mod`, the same SDK under Bazel): the binaries of the first
  `v1.2.1` upload were built with Go 1.26.0, which `govulncheck` reports as affected by 32 reachable standard
  library vulnerabilities (net/http, crypto/tls, crypto/x509, ...). CI and the release now run `govulncheck`.
- `DangerousLocalSandbox` and `LocalDockerSandbox` never follow a symlink or `..` out of the workspace when they
  read or write host files (`os.Root`): a symlink a container planted in the bind mount could read any host file.
- The webhook handler fails closed: a provider with no verifier, or a provider name in another case, is refused
  instead of skipping the signature check.
- `agents init` reads the pasted API key without echo.
- The `agents app-server` session socket is created under umask `0o177`, so only its owner can connect.
- `read_file` cuts a long file on a UTF-8 character boundary.
- `ProcessWait` on the local host returns the running status after its timeout instead of waiting for the exit.
- Koyeb and Blokhus bound each API call by its own deadline: a command is no longer cut by a client-wide timeout,
  and its exit code and partial output are kept.
- The Slack and GitHub outbounds default to an HTTP client with a 30 s timeout.

### Network and remote sessions

- Retried requests resend their body, only requests that never reached the server are retried, and streams fail
  after 30 s without a byte instead of at a fixed attempt timeout.
- Remote event streams use an idle timeout and their lost-stream budget restarts after a working stream drops, so
  a quiet deployed session is no longer reported as `RemoteStreamLostError` after about 90 s.
- Resuming from a cursor pages through the whole history instead of the first 200 frames.
- The OpenAI-compatible and Anthropic providers jitter their retries and honour `Retry-After` up to 60 s.
- `Turn.Answer` on a deployed agent reads the session first and refuses an answer the local transport refuses; an
  encrypted session's answer or content is never sent in clear. Callback IDs are accepted in any UUID form.

### Tooling

- `release tag` refuses a tag that already exists locally or on origin (a pushed tag is never moved); the PyPI
  mapping rejects `.postN`/`.devN` releases explicitly; the upstream watch orders versions by PEP 440, reports
  pre-releases and never proposes an older version. The release workflow builds `windows/arm64` too.

### Conformance tests

`conformance/` checks the port against the behaviour the Python SDK documents (see `conformance/README.md`):
the Python package does not publish its own test suite.

### Known gaps

- The agent loop is re-implemented from the Python SDK's call sites and documented behaviour: its source lives in
  the closed `mistralai-vibe-harness` package. Loop ordering, parallel tool dispatch, the compaction trigger, the
  subagent tool schemas and the structured-output retry are inferred.
- MCP servers, connectors, skills and sign-ins from sources are declared but not run locally.
- A `run_typescript` program runs once: the Go runtime does not replay a program around a pending tool call, so
  `step()`, the durable `Date`/`Math.random` and the `max_effects`/`max_operations` budgets are not ported, and
  `search_tool_functions` has no `all_connector_capabilities` mode.
- Koyeb service pools (`koyeb_service_pools.py`) are not ported: the service pool API is not in the koyeb-sdk the
  Python 1.2.1 ships against. The Koyeb readiness, create-phase, delete and API-error metrics are not emitted.
- The worker does not run the mailbox workflow of a listened agent (`listen_mailbox`), nor the completion gateway
  identity, the worker-owned sandbox lifecycle or the runtime metrics of the Python worker. Its channel seam
  (`worker.InboundRouter`, `worker.OutboundSink`) has no adapter to `agents/experimental/channels` yet, so a
  served agent receives no channel event. The OTLP gRPC exporters are not shipped: with
  `DATALAKE_OTEL_EXPORTER_OTLP_PROTOCOL=grpc`, datalake events stay log lines, as Python's do without their exporter.
- Over the `agents app-server` socket, `Subagents` and `ListSessions` return `UnsupportedSessionProcedureError`:
  the app server serves no such procedure.
- The webhook handler's signature verification is Go-only: the Python SDK verifies none.
- The tests that build a Go project (`agents init`, `agents info`, the loader) need a `go` command and a module
  cache: `bazel test` excludes them (`-test.skip` in their `BUILD.bazel`) and CI's Go job runs them with
  `go test ./...`.
