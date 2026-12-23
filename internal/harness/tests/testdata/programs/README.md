# run_typescript parity cases

`expected.json` is what the Python SDK (mistralai-agents 1.2.1 with mistralai-vibe-harness 0.1.35) gives for each
program of `cases.json`. It was produced in this directory with:

```bash
python oracle.py cases.json expected.json
```

For each case it records:

- the turn's outcome;
- the callbacks the turn blocked on;
- the run_typescript message the model read.

`TestRunTypescriptMatchesThePythonHarness` (`../../program_parity_test.go`) runs the same programs on the Go harness
and compares the results.

Before comparing, the test normalizes these values:

- `"stack"` members of serialized errors are dropped, because V8 and goja stack traces differ.
- `"used_ms"` in budget errors becomes `"<ms>"`, because it depends on timing.
- Callbacks are compared as canonical JSON.

Python's `permission_mode="ask"` opens an approval for each tool call a program makes, but not for `run_typescript`
itself. The Go test reproduces this with a policy that asks by default and allows `run_typescript` and
`search_tool_functions`.

Python opens all the approvals of a batch of parallel calls at once. Go opens them one after the other, in call order.
The test waits for the callbacks to stop changing before it reads them.
