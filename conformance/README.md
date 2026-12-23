# Conformance tests

The Python `mistralai-agents` package does not publish its own test suite: neither the sdist nor the wheel
ships `tests/`, and it has no public source repository. These tests are the equivalent this module can have:
each one takes a behaviour the Python SDK documents, in a docstring, in the `run_typescript` description or in
the `ScriptedModel` contract, and checks the Go port against it.

| File | Covers |
|------|--------|
| `tests/session_turn_test.go` | `Session` and `Turn`: binding sends no request, `started`, equality, steer after the end, answering a callback (Answered / AlreadySettled / NotFound, a non-UUID ID), idempotency keys, Busy, `Result` at its deadline, the output type of a session |
| `tests/agent_loop_test.go` | `Agent`: `max_iterations`, `tool_errors` (hide / show / raise), `permission_mode` (ask / deny), `permission_policy`, `max_identical_tool_failures`, `output_type`, hooks (skip, reject, retry), client tools and `on_client_tool`, instructions |

Run them with `bazel test //conformance/...` or `go test ./conformance/...`. They use `agents/testing.ScriptedModel`
and need no network.

To add one, quote the documented sentence in a comment above the test, then assert the behaviour it describes.
