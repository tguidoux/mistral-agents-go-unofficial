# Contributing

Thanks for helping with the Go port of [`mistralai-agents`](https://pypi.org/project/mistralai-agents/).
Read [AGENTS.md](AGENTS.md) first: it holds the conventions every change follows.

## Build and test

You need [Bazelisk](https://github.com/bazelbuild/bazelisk) (it reads `.bazelversion`) and the Go version of
`go.mod`'s `toolchain` line.

```bash
bazel build //...
bazel test //...
bazel run //:gazelle      # after adding Go files, packages or imports: regenerates BUILD.bazel files
go vet ./...
go test -race ./...       # also runs the tests that build a Go project, which Bazel excludes
go run golang.org/x/vuln/cmd/govulncheck@latest ./...
```

CI runs all of these; `bazel run //:gazelle` must leave no diff.

## Conventions

- **Mirror the Python SDK.** Every public Python name has a Go counterpart listed in
  [docs/python-mapping.md](docs/python-mapping.md); behaviour, wire formats and errors follow the mirrored
  version (`agents.Version`). Document a Go type with the Python name it mirrors when it differs.
- **Write it the Go way:** `context.Context`, functional options, generics for structured output, sealed
  interfaces with `Unknown*` fallbacks, `errors.Is`/`errors.As`.
- Use the Bazel macros `mag_go_library`, `mag_go_binary` and `mag_go_test` from `//tools/rules/golang:defs.bzl`.
- Tests live in a `tests/` subfolder of their package and use testify. **No test may call a live Mistral API**:
  use `agents/testing.ScriptedModel` and `httptest` servers.
- Keep `README.md`, `docs/` and `CHANGELOG.md` in sync with the code in the same change.

## Conformance tests

`conformance/` checks the port against the behaviour the Python SDK documents. When you port or fix a documented
behaviour, add a test there: quote the documented sentence in a comment above it, then assert what it says. See
[conformance/README.md](conformance/README.md).

## Releases

Versions follow PyPI (`1.2.0rc3` → `v1.2.0-rc.3`). Bump `agents.Version`, add its `CHANGELOG.md` section, then run
`bazel run //tools/release/cmd -- tag`; it refuses a tag that already exists. A pushed tag is never moved.

## Security

Report vulnerabilities privately as described in [SECURITY.md](SECURITY.md).
