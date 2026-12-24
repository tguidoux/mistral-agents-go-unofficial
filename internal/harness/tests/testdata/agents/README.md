# agents.* function parity cases

`expected.json` is what the Python SDK (mistralai-agents 1.2.1 with mistralai-vibe-harness 0.1.35) gives for each
case of `cases.json`. It was produced in this directory with:

```bash
python oracle.py cases.json expected.json
```

A case is one session of an agent with one named configuration, `researcher`. Its model runs one `run_typescript`
program that calls `tools.agents.<function>(arguments)` for each of `calls` in order, catching each error, then
calls the direct `wait` tool with each of `wait`. A child the calls start replies at once. For each case the oracle
records each call's result, or its error's code, message and details, and the message the model read for each wait
call.

The calls cover the argument checks of every function, in the harness core's order (the arguments' type, required
fields, each field in the order it was written, then the fields a schema does not have), spawn's messages for the
variant of its schema a call meant (fresh, forked or named child), the numbers a program passes (integers beyond 32
bits read as floats), and the refusals of the runtime: a reserved name, an unknown configuration, a configuration's
name for a generic child, messages outside the tree or to oneself, and interrupts of agents that are not direct
children. The wait calls cover its `InvalidToolCall` envelope; a valid wait is left out, as it waits its timeout.

`TestAgentFunctionsMatchThePythonHarness` (`../../agents_parity_test.go`) runs the same calls on the Go harness and
compares the results, their key order included.
