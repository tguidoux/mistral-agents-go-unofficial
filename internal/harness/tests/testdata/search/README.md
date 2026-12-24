# search_tool_functions parity cases

`expected.json` is what the Python SDK (mistralai-agents 1.2.1 with mistralai-vibe-harness 0.1.35) gives for each
case of `cases.json`. It was produced in this directory with:

```bash
python oracle.py cases.json expected.json
```

A case declares programmatic tools with explicit input and output JSON schemas, so that both SDKs index and declare
the same text, and a list of `search_tool_functions` calls. For each case the oracle records:

- every search message the model read, in call order: the front matter and body of best_match, details and
  all_connector_capabilities, or the `InvalidToolCall` envelope of invalid arguments;
- the details of each "Searched for relevant tools" notice (none for invalid arguments).

A case may also list `subagents`, named configurations ({"name", "description"}) the agent may start children
from: they offer the agents connector, with `wait` as a direct tool.

The cases cover BM25 ranking and scores (one connector, several, and more than 20 candidates), the connector
filter, the three modes and their error bodies, name resolution in details mode (`group.fn`, `tools.group.fn`,
bare names, the `functionNames` alias), argument validation errors, the TypeScript declarations of many schema
shapes (unions, enums, `$defs`, tuples, records, JSDoc tags and descriptions), and the `agents.*` functions:
their declarations, their scores and their connector guidance.

`TestSearchToolFunctionsMatchesThePythonHarness` (`../../search_parity_test.go`) makes the same calls on the Go
harness and compares the messages and notices exactly.
