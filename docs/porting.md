# Porting guide (Python mistralai-agents → Go)

The reference is the Python sdist of the mirrored version (`agents.Version`). Package map:

| Python | Go |
|--------|----|
| `mistralai.agents` (public names re-exported from `vibe_agents.sdk.agents`) | `agents` |
| `mistralai.agents.pattern.*` | `agents/pattern/...` |
| `mistralai.agents.experimental.*` | `agents/experimental/...` |
| `mistralai.agents.redaction` | `agents/redaction` |
| `mistralai.agents.testing` (`ScriptedModel`) | `agents/testing` |
| `vibe_agents.sdk.authoring.*` | `agents` (public) + `internal/authoring` (helpers) |
| `vibe_agents.sdk.client.*` (Session, Turn, events, records, approvals, waits) | `agents` (`handles.go`, `waits.go`, `run.go`, `local_runtime.go`, `client.go`, `uploads.go`) |
| `vibe_agents.sdk.assembly.*` | `agents/assembly.go`, `agents/builtin_tools.go` (they read the Agent's unexported fields) |
| `vibe_agents.sdk.transport.local` | `agents/local_transport.go` behind the `agents.Transport` interface |
| `vibe_agents.sdk.transport.remote` / `socket` | `internal/transport/{remote,socket}` (the remote one implements `agents.Transport`; `agents/remote` registers it) |
| `vibe_agents.sdk.transport.{unix_jsonrpc,strict_sources,content_encryption,remote_file_upload}` | `internal/transport/{unixjsonrpc,remote}` |
| `vibe_agents.session_workflow` (identity, correlation, annotations, attribution) | `internal/sessionworkflow` |
| `mistralai-vibe-harness` (closed wheel: agent loop, session store, capabilities) | `internal/harness` |
| `vibe_agents.sessions_client`, `agents_client` | `internal/sessionsclient`, `internal/agentsclient` |
| `vibe_agents.session_workflow` + `sdk.app.worker` (Temporal) | `internal/sessionworkflow`, `internal/app/worker` |
| `vibe_agents.sdk.sandbox.*` | `internal/sandbox/...` (`localhost`, `localdocker`, `bashkit`, `mistral`, `blokhus`, `socket`) |
| `vibe_agents.sdk.assembly.sandbox`, `sandbox_skills`, `workspace_skills` | `agents/builtin_tools.go` (compile + tools), `internal/sandbox/skill_files.go`, `internal/sandbox/workspace_skills.go` |
| `vibe_agents.sdk.app.*` + `mistralai.agents._cli*` | `internal/app/...` + `cmd/agents` |
| `mistralai` (Python Mistral client) | `internal/mistral` |
| `vibe_agents.sdk.authoring.channels.*`, `mistralai.agents.experimental.channels.*` | `agents/experimental/channels` (+ `slack`, `github`, `testing`); the `channels=` option is `agents/channels.go` |
| `vibe_agents.channel_routing` | `agents/experimental/channels/routing.go` (pure functions over the wire types) |
| `vibe_agents.sdk.authoring.channels.{handling,sender_scope,session_inbounds,session_outbounds}`, `sdk.channels_local`, `sdk.channels_testing` | `internal/channels` |

## Go idioms

- Every blocking call takes `ctx context.Context` first. Python `timeout=` becomes the context deadline.
- Constructors use functional options: `agents.New(model string, opts ...agents.Option) (*agents.Agent, error)`.
  Validation errors that Python raises as `SdkError` are returned as `*agents.SdkError`.
- Python unions / class hierarchies (`Event`, `Entry`, `TurnState`, `Termination`, `OpenCallback`, `ContentBlock`,
  `Sandbox`, ...) become interfaces with an unexported marker method; each has an `Unknown*` implementation for
  values a newer server sends.
- Python exception hierarchy → error structs implementing `error`; parent classes are modelled with
  `Is(target error) bool` / `Unwrap()` so `errors.As(err, &agents.APIStatusError{})` and
  `errors.Is(err, agents.ErrAgents)` work like `except` on the base class.
- Python `@agents.tool` functions → `agents.NewTool(name, fn, opts...)` where `fn` is
  `func(ctx context.Context, in In) (Out, error)` or `func(tc *agents.ToolCallbackContext, in In) (Out, error)`;
  the input JSON schema is generated from `In` struct tags (`json`, `jsonschema:"description=...,enum=a|b"`).
- Pydantic `output_type` → generics: `agents.RunAs[T](ctx, agent, content, opts...)` / `agents.ResultAs[T]`.
- Async iterators → `iter.Seq2[Event, error]`.
- Snake-case wire names stay snake_case in `json` tags; Go names are CamelCase.
- Experimental Python parameters live behind `agents/experimental` options and log an `ExperimentalWarning`
  once per process via `log/slog`.
- No third-party dependency where the standard library suffices. Allowed: testify (tests), goccy/go-yaml,
  cobra (CLI), go.temporal.io/sdk (worker), OpenTelemetry, a markdown converter for web_fetch.

## Rules

- Each Go file states, in its package doc or type doc, the Python module/class it mirrors when non-obvious.
- Tests in `tests/` subfolders with testify, using `httptest` fakes. Never call real Mistral APIs.
- After adding files: `bazel run //:gazelle`; new go deps: `go get`, `go mod tidy`, then add the repo name to
  `use_repo(go_deps, ...)` in `MODULE.bazel` (gazelle prints the needed name) and `bazel mod tidy`.
- Validate with `bazel test //...` and `go vet ./...`.
