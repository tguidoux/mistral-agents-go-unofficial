package harness

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

// The programmatic tool calling built-ins (Python harness features::programs and the prompts JSON's "programs"
// section): run_typescript, search_tool_functions and tools.self.sleep.

const (
	// RunTypescriptID is the stable ID of run_typescript.
	RunTypescriptID = "run_typescript"
	// SearchToolFunctionsID is the stable ID of search_tool_functions.
	SearchToolFunctionsID = "search_tool_functions"
	// SleepID is the stable ID of tools.self.sleep.
	SleepID = "self.sleep"

	// DefaultProgramTimeout bounds each run_typescript program unless the agent or the runtime sets another.
	DefaultProgramTimeout = 60 * time.Second
	// MaxProgramSleep bounds one tools.self.sleep call.
	MaxProgramSleep = 30 * time.Second
)

// RunTypescriptDescription is the description of run_typescript the model reads (harness prompts
// programs.description, with discovery).
const RunTypescriptDescription = "\nExecutes TypeScript code in a sandbox environment.\n\n## How to use run_typescript\n\n" +
	"The `run_typescript` tool executes TypeScript code in a sandbox environment. This sandbox has access to " +
	"ES2015 - ES2022 language features, but doesn't have access to NodeJS, browser APIs, or network I/O.\n\n" +
	"### Sandbox capabilities and durability model\n\n" +
	"- The sandbox is a replayable TypeScript workflow environment, not a general-purpose Node.js runtime. Use it " +
	"for orchestration, tool-call wiring, and local data transformation.\n" +
	"- It supports standard JavaScript/TypeScript computation such as async/await, Promises, JSON, Array/Object/" +
	"Map/Set operations, RegExp, and console output for debugging.\n" +
	"- It does not provide ambient filesystem access, Node.js packages, browser APIs, DOM APIs, or direct network " +
	"I/O. Reach external systems only through the provided `tools.<group>.<function>` functions.\n" +
	"- Execution may pause while tool calls are pending and later replay from the beginning. Local code can " +
	"therefore run more than once; keep it to pure orchestration, pure data transforms, and tool-call wiring.\n" +
	"- Time, randomness, and promise-selection APIs are recorded automatically and replay deterministically. This " +
	"includes `Date()`, `new Date()`, `Date.now()`, `performance.now()`, `Math.random()`, `crypto.randomUUID()`, " +
	"`crypto.getRandomValues()`, `Promise.race()`, and `Promise.any()`.\n" +
	"- Each program has a time budget, paused while waiting for approvals or hooks. When it runs out, sleeps end " +
	"early and the program stops before its next tool call.\n\n" +
	"### The `main` function\n\n" +
	"**IMPORTANT:** The sandboxed environment expects a `main` function that will be run automatically.\n" +
	"- You MUST always define an `async function main() { /* ... */ }` containing all your code\n" +
	"- You MUST NOT call `main()` yourself - the sandbox calls it automatically\n" +
	"- The result of the `main` function will be visible as a { type: \"success\", value } object.\n" +
	"- The input must contain inline `code`.\n" +
	"- A failed tool call throws a `ToolError`, a subclass of `Error`: `name` is `\"ToolError\"`, `message` explains " +
	"the failure, `code` is a stable error code, `tool` names the called function (`tools.<group>.<function>`), and " +
	"`details` or `structuredContent` hold extra data when the tool gives it, such as a failed command's output. " +
	"Codes include:\n" +
	"  - `invalid_arguments`: the arguments are invalid; the call did not run.\n" +
	"  - `permission_denied`, `tool_denied` or `policy_rejected`: a policy, the user or the file system refused " +
	"the call.\n" +
	"  - `approval_failed`: nobody answered the approval request in time.\n" +
	"  - `tool_skipped`: a hook skipped the call.\n" +
	"  - `subagent_not_found`: no agent at that `agent_path` (for `interrupt`, no direct child there).\n" +
	"  - `ProgramBudgetExceeded`: the program's time budget ran out.\n" +
	"  - Any other code: the tool itself failed; `message` says why.\n" +
	"- Use `try/catch` or `.catch(...)` and branch on `error.code` to recover or keep partial results; otherwise " +
	"let errors propagate to the tool result.\n" +
	"- AVOID using console.log or console.error to read the output of functions. Rely on the main function's " +
	"returned value instead. Only use console for debugging.\n" +
	"- For independent calls, prefer `Promise.allSettled(...)`. Use `Promise.all(...)` only when all must " +
	"succeed; avoid sequential awaits when calls can run concurrently.\n" +
	"- You MUST NOT use `fetch()`, `setInterval()`, `atob()`, `btoa()`, `DOMParser`, `Buffer`, `require()`, " +
	"`import()`, or `export` — they do not exist. Tool functions are already available under the `tools` " +
	"namespace.\n" +
	"- When a string contains double quotes, you MUST use single quotes for the outer string.\n" +
	"  WRONG: `await tools.web_search.web_search({ query: \"\"Sample Topic\" TV date\" });`\n" +
	"  CORRECT: `await tools.web_search.web_search({ query: '\"Sample Topic\" TV date' });`\n\n" +
	"### Available tool functions\n\n" +
	"Tool functions are available under `tools.<group>.<function>`; no imports needed. A tool that declares no " +
	"group lives in the `client` group, so it is called as `tools.client.<function>`.\n\n" +
	"Before calling an unfamiliar tool function, use `search_tool_functions` to load details for the exact " +
	"function name. Use only documented function paths and argument shapes.\n\n\n" +
	"### Example\n\n" +
	"1. Discover the appropriate tool function signature. Assuming you found the following type definition:\n\n" +
	"```typescript\ndeclare namespace tools.someGroup {\n" +
	"  function someFunction(args: { timestamp: number, someQuery: string }): Promise<{ someOutput: number }>;\n" +
	"}\n```\n\n" +
	"2. Run TypeScript code. You can call `run_typescript` with code like:\n\n" +
	"```json\n{\"code\": \"async function main() {\\n  const timestamp = Date.now();\\n  const { someOutput } = " +
	"await tools.someGroup.someFunction({ timestamp, someQuery: '...' });\\n  return someOutput;\\n}\"}\n```\n\n"

// RunTypescriptDescriptionWithoutDiscovery is the description when the catalog has no searchable group.
var RunTypescriptDescriptionWithoutDiscovery = strings.Replace(RunTypescriptDescription,
	"Before calling an unfamiliar tool function, use `search_tool_functions` to load details for the exact function "+
		"name. Use only documented function paths and argument shapes.\n\n\n",
	"Use only documented function paths and argument shapes.\n\n\n", 1)

// ProgramToolUseGuidance is the system prompt note on tool functions (prompts programs.tool_use).
const ProgramToolUseGuidance = "## Using tool functions via run_typescript\n\n" +
	"The `run_typescript` tool executes TypeScript code in a sandbox environment. You can access external services " +
	"via functions exposed under the `tools.<group>.<function>` namespace in the sandbox. A tool with no group is " +
	"in the `client` group: call it as `tools.client.<function>`. Users might refer to these functions as \"tools\", " +
	"\"integrations\", \"connectors\", or \"services\". `run_typescript` can also be used to perform data " +
	"manipulation tasks such as counting, computing, filtering, grouping, aggregating, sorting, etc.\n\n" +
	"Available tool functions can be discovered with the top-level `search_tool_functions` tool. For unfamiliar " +
	"tool calls, use this sequence: `best_match` → `details` → `run_typescript`.\n\n" +
	"1. Call `best_match` with a concise capability query to get ranked function names.\n" +
	"2. Call `details` with each selected exact function name before its first use.\n" +
	"3. Call the selected function through its documented `tools.<group>.<function>` path in `run_typescript`."

// ProgramToolUseGuidanceWithoutDiscovery is the note when there is no search_tool_functions.
const ProgramToolUseGuidanceWithoutDiscovery = "## Using tool functions via run_typescript\n\n" +
	"The `run_typescript` tool executes TypeScript code in a sandbox environment. You can access external services " +
	"via functions exposed under the `tools.<group>.<function>` namespace in the sandbox. A tool with no group is " +
	"in the `client` group: call it as `tools.client.<function>`. Users might refer to these functions as \"tools\", " +
	"\"integrations\", \"connectors\", or \"services\". `run_typescript` can also be used to perform data " +
	"manipulation tasks such as counting, computing, filtering, grouping, aggregating, sorting, etc."

// SearchToolFunctionsDescription is the description of search_tool_functions the model reads (harness prompts
// programs.discovery_description).
const SearchToolFunctionsDescription = "Discover callable tool functions for run_typescript.\n\n" +
	"Use mode=\"best_match\" first with a capability query; it returns up to 20 ranked exact function names, without " +
	"declarations.\n" +
	"If a returned name fits, call mode=\"details\" with that exact name before using it.\n\n" +
	"For query, use short tool-capability keywords, not the full user request.\n" +
	"If no returned function name matches after the available discovery path, answer unsupported instead of probing " +
	"adjacent tools."

// maxDiscoveredFunctions bounds the names best_match returns.
const maxDiscoveredFunctions = 20

// programToolSpecs are the built-ins of programmatic tool calling: run_typescript, search_tool_functions (when the
// catalog has more than tools.self) and the sleep tool of programs.
func (l *loop) programToolSpecs() []*ToolSpec {
	if !l.config.Programmatic {
		return nil
	}
	programmatic := l.programmaticTools()
	searchable := len(programmatic) > 0 || l.config.ProgramSleep
	description := RunTypescriptDescription
	if !searchable {
		description = RunTypescriptDescriptionWithoutDiscovery
	}
	tools := []*ToolSpec{{
		ID: RunTypescriptID, ModelName: RunTypescriptID, Kind: "builtin", Description: description,
		InputSchema: json.RawMessage(`{"type":"object","properties":{"code":{"type":"string","description":"The ` +
			`TypeScript program to run. It must define an async function main()."}},"required":["code"],` +
			`"additionalProperties":false}`),
		Run: l.runTypescript,
	}}
	if searchable {
		tools = append(tools, &ToolSpec{
			ID: SearchToolFunctionsID, ModelName: SearchToolFunctionsID, Kind: "builtin",
			Description: SearchToolFunctionsDescription,
			InputSchema: json.RawMessage(`{"type":"object","properties":{"mode":{"type":"string","enum":` +
				`["best_match","details"],"description":"best_match ranks functions for query; details gives the ` +
				`definition of each name in functions."},"query":{"type":"string","description":"<keywords>: what ` +
				`the function should do, for best_match mode."},"functions":{"type":"array","items":{"type":` +
				`"string"},"description":"[\"<group>.<function>\"]: the exact names to detail."}},"required":` +
				`["mode"],"additionalProperties":false}`),
			Run: l.searchToolFunctions,
		})
	}
	return tools
}

// programmaticTools are the tools a program reaches as tools.<group>.<function>.
func (l *loop) programmaticTools() []*ToolSpec {
	var tools []*ToolSpec
	for _, tool := range l.configTools() {
		if tool.ProgrammaticOnly || tool.AlsoProgrammatic {
			tools = append(tools, tool)
		}
	}
	return tools
}

// programGroups are the groups of the programmatic tools, in catalog order.
func (l *loop) programGroups() []string {
	var groups []string
	for _, tool := range l.programmaticTools() {
		group := toolGroup(tool.ID)
		if !slices.Contains(groups, group) {
			groups = append(groups, group)
		}
	}
	sort.Strings(groups)
	return groups
}

// toolGroup is the group of a tool ID: its namespace, or "client" when it has none.
func toolGroup(toolID string) string {
	if dot := strings.LastIndex(toolID, "."); dot > 0 {
		return toolID[:dot]
	}
	return "client"
}

// toolFunction is the function name of a tool ID: the part after its last dot.
func toolFunction(toolID string) string {
	if dot := strings.LastIndex(toolID, "."); dot >= 0 {
		return toolID[dot+1:]
	}
	return toolID
}

// searchToolFunctions answers search_tool_functions.
func (l *loop) searchToolFunctions(_ context.Context, call ToolInvocation) ToolOutcome {
	var input struct {
		Mode      string   `json:"mode"`
		Query     string   `json:"query"`
		Functions []string `json:"functions"`
	}
	if err := json.Unmarshal(call.Arguments, &input); err != nil {
		return ErrorOutcome(CodeInvalidToolCall, msgSchemaMismatch+err.Error())
	}
	tools := l.programmaticTools()
	byName := func(name string) *ToolSpec {
		for _, tool := range tools {
			if toolGroup(tool.ID)+"."+toolFunction(tool.ID) == name || tool.ModelName == name {
				return tool
			}
		}
		return nil
	}
	switch input.Mode {
	case "best_match":
		if strings.TrimSpace(input.Query) == "" {
			return ErrorOutcome(CodeInvalidToolCall, "No query provided. Describe the capability you need for "+
				"best_match mode.")
		}
		type scored struct {
			tool  *ToolSpec
			score int
		}
		var ranked []scored
		terms := strings.Fields(strings.ToLower(input.Query))
		for _, tool := range tools {
			haystack := strings.ToLower(tool.ID + " " + tool.Description + " " + tool.Title)
			score := 0
			for _, term := range terms {
				if strings.Contains(haystack, term) {
					score++
				}
			}
			if score > 0 {
				ranked = append(ranked, scored{tool, score})
			}
		}
		sort.SliceStable(ranked, func(i, j int) bool { return ranked[i].score > ranked[j].score })
		more := len(ranked) > maxDiscoveredFunctions
		if more {
			ranked = ranked[:maxDiscoveredFunctions]
		}
		if len(ranked) == 0 {
			return ToolOutcome{Content: TextContent("No matching tool candidates for the query.")}
		}
		var lines []string
		for i, entry := range ranked {
			lines = append(lines, fmt.Sprintf("%d. %s — %s", i+1, toolGroup(entry.tool.ID)+"."+toolFunction(entry.tool.ID),
				entry.tool.Description))
		}
		if more {
			lines = append(lines, "moreCandidatesAvailable: true")
		}
		return ToolOutcome{Content: TextContent("# Best Matching Tool Candidates\n\n" + strings.Join(lines, "\n"))}
	case "details":
		if len(input.Functions) == 0 {
			return ErrorOutcome(CodeInvalidToolCall, "No function named. Give the exact names in functions.")
		}
		var missing []string
		functions := make([]any, 0, len(input.Functions))
		for _, name := range input.Functions {
			tool := byName(name)
			if tool == nil {
				missing = append(missing, name)
				continue
			}
			var schema any
			_ = json.Unmarshal(tool.InputSchema, &schema)
			var output any
			if len(tool.OutputSchema) > 0 {
				_ = json.Unmarshal(tool.OutputSchema, &output)
			}
			functions = append(functions, map[string]any{"name": toolGroup(tool.ID) + "." + toolFunction(tool.ID),
				"description": tool.Description, "input_schema": schema, "output_schema": output})
		}
		if len(missing) > 0 {
			return ErrorOutcome(CodeInvalidToolCall, "# Missing Exact Names\n\n"+strings.Join(missing, ", "))
		}
		return jsonOutcome(map[string]any{"functions": functions})
	}
	return ErrorOutcome(CodeInvalidToolCall, "mode must be 'best_match' or 'details'")
}
