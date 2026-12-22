# AGENTS.md

Guide for AI agents and contributors working on **mistralai-agents-go**, the Go port of the Python
[`mistralai-agents`](https://pypi.org/project/mistralai-agents/) SDK (Mistral Managed Agents).

## Golden rules

1. **Mirror the Python SDK.** Every public Python name has a Go counterpart (see `docs/python-mapping.md`). Behaviour,
   wire formats and error semantics follow the Python source of the mirrored version (`agents.Version`).
2. **Write it the Go way.** `context.Context` instead of asyncio, functional options instead of kwargs, typed
   generics for structured output, sealed interfaces + `Unknown*` fallbacks for unions, `errors.Is/As` for errors.
3. **Versions follow PyPI.** `agents.Version` is the PyPI version; tags are `vX.Y.Z` (`rcN` → `-rc.N`).
   `bazel run //tools/release/cmd -- tag` tags the current version.
4. **Use Bazel.** `bazel test //...`; run `bazel run //:gazelle` after adding files or packages.
5. **Tests live in `tests/` subfolders** and use testify. No test may call a live Mistral API.
6. **Keep docs in sync** (`README.md`, `docs/`, `CHANGELOG.md`) in the same change.

## Layout

```
agents/                 # public API (== `from mistralai import agents`)
agents/pattern/         # ready-made tools, connectors, hooks
agents/experimental/    # experimental API (channels, image tools, session protocol)
agents/redaction/       # redaction helpers
agents/testing/         # ScriptedModel and test helpers
cmd/agents/             # `agents` CLI
internal/mistral/       # typed HTTP client for the Mistral APIs
internal/harness/       # agent loop (Go re-implementation of mistralai-vibe-harness)
internal/...            # assembly, transport, sessions/agents clients, sandboxes, app, worker
tools/                  # Bazel macros (mag_go_*), release tool, CI helpers
```

## Conventions

- Bazel macros `mag_go_library`, `mag_go_binary`, `mag_go_test`, `mag_go_image` from `//tools/rules/golang:defs.bzl`.
- Import prefix `github.com/tguidoux/mistralai-agents-go`.
- Public types are documented with the Python name they mirror when it differs.
