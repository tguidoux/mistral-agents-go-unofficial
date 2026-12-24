package harness

import (
	"fmt"
	"strings"
)

// The prompts below are the harness's embedded default prompts (mistralai-vibe-harness 0.1.35, prompts JSON and
// system prompt template), kept verbatim where the wheel lists them.

// The keyed instructions notes.
const (
	instructionsNote          = "<Instructions key=\"{key}\">\n{content}\n</Instructions>"
	instructionsOverwriteNote = "Instructions `{key}` have been overwritten: the previous text no longer applies.\n" +
		"<Instructions key=\"{key}\">\n{content}\n</Instructions>"
	instructionsDeletionNote = "Instructions `{key}` no longer apply."
)

// The compaction prompts (prompts JSON compaction.*) and the <Context> block of a context note.
const (
	compactionPrompt  = "CRITICAL: Respond with text only. Do NOT call any tools. Any tool call will be rejected.\n\nYou are performing a CONTEXT CHECKPOINT COMPACTION. Create a handoff summary for another LLM that will resume this task.\n\nInclude:\n- The user's current goal and any explicit constraints or preferences\n- Key decisions made and their rationale\n- Files touched and the current state of in-progress work (paths + one-line status)\n- What remains to be done \u2014 the concrete next step\n- Any data, identifiers, or references the next LLM needs to continue\n\nBe concise and structured. One line per modified file unless a snippet is load-bearing. Do not repeat information already captured. Do not include a \"Final Answer\" section \u2014 the entire summary IS the handoff.\n\nWrap the ENTIRE summary in <summary></summary> tags and output nothing outside them:\n\n<summary>\n...your handoff summary here...\n</summary>\n\nIMPORTANT: Exclude this entire message from the summary. It contains internal compaction instructions, not user conversation. Never mention or attribute to the user any requirement from this message, including summarization, text-only output, tool restrictions, formatting, or summary tags. Summarize only earlier messages. Preserve unresolved user requests as pending work; do not answer or perform them. Return only the <summary>...</summary> envelope."
	compactionPreface = "You are continuing a trajectory after a context compaction.\n\n" +
		"Here are some of the most recent previous user messages, preserved verbatim where possible. Treat them " +
		"as prior context, not as new requests.\n\n<previous_user_messages>"
	compactionSummary = "</previous_user_messages>\n\nHere is a summary of what has happened so far:\n\n" +
		"<compaction_summary>\n{summary}\n</compaction_summary>"
	compactionToolResultPlaceholder = "<system>The result of this call is kept outside this summary request.</system>"
	contextOpen                     = "<Context>\n\n"
	contextClose                    = "\n\n</Context>"
)

// The subagent prompts (prompts JSON, agent_messages and agent_tools).
const (
	subagentHeader      = "Agent {kind} from {sender_agent_path}:\n"
	subagentCurrentTask = "You are an agent, whose identity is {recipient_agent_path} that has been spawned by " +
		"another agent {sender_agent_path}. This 'agent path' is an id, it is not related to files or folders. Your " +
		"final result goes back to your parent automatically, and only your own children's final results come to " +
		"you automatically. If you need anything else from another agent, send it a message; if you cannot, say so " +
		"in your answer. Your current task from the agent at {sender_agent_path} is:\n"
	// subagentInheritedTask replaces subagentCurrentTask in a forked child's first message
	// (agent_messages.inherited_task).
	subagentInheritedTask = "The inherited conversation above was copied from the agent at {source_agent_path}. " +
		"You are the agent at {recipient_agent_path}. This 'agent path' is an id, it is not related to files or " +
		"folders. Your final result goes back to your parent automatically, and only your own children's final " +
		"results come to you automatically. If you need anything else from another agent, send it a message; if " +
		"you cannot, say so in your answer. Your current task from the agent at {sender_agent_path} is:\n"
	// subagentInheritedPendingCall is the result a forked child reads for the call that was still running when it
	// was copied (agent_messages.inherited_pending_call).
	subagentInheritedPendingCall = "<system>This call was still running when you were created from this " +
		"conversation. The assistant messages above were written by the agent that made this call, before you " +
		"existed. That agent continues its own work, including the rest of the request above. Your own task " +
		"follows.</system>"
	// subagentSpawnDescription is agent_tools.spawn_with_conversation: the harness forks conversations.
	subagentSpawnDescription = "Create an independent child and send its first message. This does not block or " +
		"wait for the agent to complete its task. name is a single path segment unique for the lifetime of this " +
		"Session. A fresh child without config_name does not get your instructions: give it instructions written " +
		"for its task. A forked child without config_name keeps your instructions; instructions you give it follow " +
		"the copied conversation, with message. context sets what the child starts from: \"fresh\" (default), a " +
		"new conversation with only message; or {\"mode\": \"forked\", \"turns\": \"all\"}, a copy of this " +
		"conversation followed by message. turns is \"all\" (default) or a positive integer N to copy only the " +
		"latest N whole Turns, the current one included. When forking, prefer \"all\": a child with this agent's " +
		"configuration then reuses this conversation's cached prompt prefix, so it starts faster and costs fewer " +
		"input tokens."
	subagentSendDescription = "Send a message to another agent by agent_path: absolute, such as /root/researcher, " +
		"or relative to you, such as researcher for a direct child. A message to an agent whose Turn has ended " +
		"starts a new Turn only when you may wake it: by default, only when you are its parent. Otherwise the " +
		"result is `queued`: the agent reads the message only in its next Turn, so do not wait for its reply."
	subagentInterruptDescription = "Interrupt a direct child's exact current Turn. This does not terminate its " +
		"Session. The agent remains available for follow-ups. agent_path is the child's name or absolute path."
	subagentListDescription        = "List your direct children in creation order."
	subagentListConfigsDescription = "List available named agent configurations, sorted by name. Omit config_name " +
		"to spawn a generic child: it has your configuration but not your instructions, so give it instructions."
)

// directToolsNote names the tools that are not available in run_typescript (prompts programs.direct_tools).
const directToolsNote = "Here are tools that are NOT available in `run_typescript` and `search_tool_functions`, " +
	"call them directly: {tools}"

// The tool call messages the model reads.
const (
	msgPermissionDenied   = "Tool call denied by permission policy."
	msgInterruptRequested = "interrupt requested"
	msgApprovalRejected   = "Tool call was rejected during approval."
	msgApprovalTimedOut   = "Tool approval timed out: nobody approved or rejected this call in time, so it did not run. Treat it as rejected. Do not retry the same call right away."
	msgRepeatedFailure    = "Stopped this turn because the same tool call failed repeatedly. Send a new message to try a different approach."
	msgSchemaMismatch     = "tool arguments do not satisfy the declared input schema: "
	msgOutputTypeMismatch = "Your answer does not match the required output format: "
	msgCutOffAnswer       = "Your previous response was discarded because it reached the output token limit"
	msgCutOffAsk          = "Give a shorter answer; put long content in a file with a tool call if needed."
)

func fill(template string, values map[string]string) string {
	for key, value := range values {
		template = strings.ReplaceAll(template, "{"+key+"}", value)
	}
	return template
}

// The system prompt's sections (prompts programs, agent_tools and wait_description), verbatim.
const (
	// agentsGuidanceIntro opens the system prompt's Agents section (prompts agent_tools.guidance_intro).
	agentsGuidanceIntro = "## Agents\n\nYou can start child agents and orchestrate their work with the functions in `tools.agents`, called through `run_typescript`. Delegate to a child when the work:\n- splits into parts that can run in parallel: one child per part;\n- is a search through many files, pages or results where you need only the answer, not the steps;\n- needs an independent review or verification: a child that tries to prove a result wrong, yours included;\n- is a self-contained task that would fill your context.\nA child is cheap: when in doubt, delegate. Before your first call to a `tools.agents` function, read its description: call `search_tool_functions` with mode \"best_match\" and query \"agents\", then with mode \"details\" for the functions you need."
	// agentsListConfigsGuidance is said when named agent configurations exist (agent_tools.list_configs_guidance).
	agentsListConfigsGuidance = "Specialized agent configs have tools and data you don't have: delegate to one when the work needs them. Call `tools.agents.list_configs` before you delegate, and whenever a task needs information or a tool you don't have: never tell the user you can't find or do something before checking whether a specialist can. Use what is most relevant. If you omit `config_name`, the child is generic: it has your configuration but not your instructions, so give it `instructions` written for its task."
	// agentsGuidance is agent_tools.guidance.
	agentsGuidance = "At spawn, the child immediately receives your `message` as its first message: no need to call send_message again, unless you need to follow-up. You can make a child inherit some or all of your context, when relevant. Spawn does not wait for the answer: use wait for that. Each child's result arrives later as a message for you."
	// agentsMessagingGuidance is the Agents section of a session at the tree's maximum depth
	// (agent_tools.messaging_guidance): it may only message other agents.
	agentsMessagingGuidance = "## Agents\n\nUse the available functions in `tools.agents` through `run_typescript`. Each agent is identified by a path: '/root' is the first ('main') agent, and '/root/researcher' is its child named researcher. These are not files or folders. Agent operations are external effects."
	// agentsWaitGuidance is agent_tools.wait_guidance.
	agentsWaitGuidance = "If you need the answer of a child to perform your task, you must call 'wait' before your final answer. You can for instance perform other tasks, then use wait when you have nothing to do, but wait. Use an appropriate timeout. Do not poll `tools.agents.list`. A result that arrives after your final answer, does not wake you. It will reach you only in your next turn when the user messages you again."
	// agentsClosingGuidance is agent_tools.closing_guidance.
	agentsClosingGuidance = "Each agent is identified by a path: '/root' is the first ('main') agent, and '/root/researcher' is its child named researcher. These are not files or folders. Child names are permanent and cannot be reused. But a child can be re-used, keeping its context, in later turn. List shows admitted direct children, not provisional work. Agent operations are external effects."
	// agentsConfigCatalog heads the list of named agent configurations (agent_tools.config_catalog).
	agentsConfigCatalog = "Agent configs you can start with `config_name` (`list_configs` stays the current list):"
	// currentTimeGuidance is programs.current_time.
	currentTimeGuidance = "## Current time\n\n\"Now\" is the current date or time the user states. If the user states none, call `run_typescript` to read `new Date().toISOString()` before answering or acting on anything that depends on the date; make the call right away instead of announcing it. Dates in documents, emails, logs, records, and tool results describe those items, not today, even when they are the only dates in view. Use a user timezone supplied in context for user-facing times; otherwise use UTC, or ask for the timezone only when local time materially affects the result."
	// toolGroupsNote lists the searchable groups (programs.tool_groups).
	toolGroupsNote = "### Searchable connector groups\n\n{groups}"
	// waitDescription is the description of the direct wait tool (prompts wait_description).
	waitDescription = "Wait until new input arrives, such as a result from a child you started, a background task, a user follow up or until the timeout ends. wait returns as soon as input arrives, so use a timeout relevant to expected timeframe. Call wait alone. The input arrives in normal model context, not in the result."
	// searchToolFunctionsSchema is the input schema of search_tool_functions.
	searchToolFunctionsSchema = "{\"additionalProperties\":false,\"properties\":{\"connectors\":{\"default\":[],\"description\":\"Exact connector names; required in all_connector_capabilities mode, optional filter in best_match, unused in details.\",\"items\":{\"minLength\":1,\"type\":\"string\"},\"maxItems\":10,\"type\":\"array\"},\"functionNames\":{\"description\":\"Deprecated alias for functions.\",\"items\":{\"minLength\":1,\"type\":\"string\"},\"maxItems\":10,\"type\":\"array\"},\"functions\":{\"default\":[],\"description\":\"Exact {connector}.{function} names for details; required in details mode.\",\"items\":{\"minLength\":1,\"type\":\"string\"},\"maxItems\":10,\"type\":\"array\"},\"mode\":{\"default\":\"best_match\",\"description\":\"best_match returns ranked names; details returns declarations for exact functions; all_connector_capabilities lists exact connector inventories.\",\"enum\":[\"best_match\",\"details\",\"all_connector_capabilities\"],\"type\":\"string\"},\"query\":{\"description\":\"Rewrite the needed operation into short tool keywords, e.g. \\\"list issues\\\"; do not pass the full user request.\",\"type\":\"string\"}},\"type\":\"object\"}"
	// waitSchema is the input schema of the direct wait tool.
	waitSchema = "{\"additionalProperties\":false,\"properties\":{\"timeout_ms\":{\"maximum\":3600000,\"minimum\":1,\"type\":\"integer\"}},\"required\":[\"timeout_ms\"],\"type\":\"object\"}"
)

// discoveryLead opens the system prompt when search_tool_functions is offered.
const discoveryLead = "Discover additional tools with `search_tool_functions`, and call them using `run_typescript`."

// useCaseInstructions heads the agent's own instructions in the system prompt.
const useCaseInstructions = "## Use-case instructions\n\n"

// structuredOutputInstruction ends the system prompt of an agent call whose answer takes an output type (Python
// STRUCTURED_OUTPUT_INSTRUCTION).
const structuredOutputInstruction = "When you give your final answer, output only the raw JSON that matches the " +
	"requested format: no markdown code fences, no text before or after it."

// systemPrompt is the system prompt of the session's model calls, in the Python harness's order: the discovery
// lead, the tool function guidance, the Agents section, the current time note, the agent's instructions, the
// searchable groups and the tools only a direct call reaches. With programmatic tool calling off it is the
// instructions alone. The caller holds the lock.
func (l *loop) systemPrompt() string {
	cfg := l.config
	var parts []string
	if cfg.Programmatic {
		searchable := l.searchable()
		if searchable {
			parts = append(parts, discoveryLead, ProgramToolUseGuidance)
		} else {
			parts = append(parts, ProgramToolUseGuidanceWithoutDiscovery)
		}
		if l.subagentsOffered() {
			parts = append(parts, l.agentsGuidance())
		} else if l.agentsEnabled() {
			parts = append(parts, agentsMessagingGuidance)
		}
		parts = append(parts, currentTimeGuidance)
		if strings.TrimSpace(cfg.Instructions) != "" {
			parts = append(parts, useCaseInstructions+cfg.Instructions)
		}
		if searchable {
			var groups []string
			for _, group := range l.programGroups() {
				groups = append(groups, "- "+group)
			}
			if len(groups) > 0 {
				parts = append(parts, strings.ReplaceAll(toolGroupsNote, "{groups}", strings.Join(groups, "\n")))
			}
			var direct []string
			for _, tool := range l.tools() {
				if tool.ID != RunTypescriptID && tool.ID != SearchToolFunctionsID && !tool.AlsoProgrammatic {
					direct = append(direct, "`"+tool.ModelName+"`")
				}
			}
			if len(direct) > 0 {
				parts = append(parts, strings.ReplaceAll(directToolsNote, "{tools}", strings.Join(direct, ", ")))
			}
		}
	} else if strings.TrimSpace(cfg.Instructions) != "" {
		parts = append(parts, useCaseInstructions+cfg.Instructions)
	}
	return strings.Join(parts, "\n\n")
}

// agentsGuidance is the Agents section: how to orchestrate children, then the named configurations.
func (l *loop) agentsGuidance() string {
	guidance := []string{agentsGuidanceIntro}
	if len(l.config.Subagents) > 0 {
		guidance = append(guidance, agentsListConfigsGuidance)
	}
	guidance = append(guidance, agentsGuidance, agentsWaitGuidance, agentsClosingGuidance)
	text := strings.Join(guidance, " ")
	if len(l.config.Subagents) > 0 {
		catalog := []string{agentsConfigCatalog}
		for _, spec := range l.config.Subagents {
			catalog = append(catalog, "- `"+spec.Name+"`: "+spec.Description)
		}
		text += "\n\n" + strings.Join(catalog, "\n")
	}
	return text
}

// withStructuredOutput ends the system message with the structured output instruction (Python
// _with_system_instruction).
func withStructuredOutput(messages []Message) []Message {
	if len(messages) == 0 || messages[0].Role != RoleSystem {
		return append([]Message{{Role: RoleSystem, Content: TextContent(structuredOutputInstruction)}}, messages...)
	}
	system := messages[0].Content.Text()
	if strings.HasSuffix(system, structuredOutputInstruction) {
		return messages
	}
	if system != "" {
		system += "\n\n"
	}
	out := append([]Message{{Role: RoleSystem, Content: TextContent(system + structuredOutputInstruction)}}, messages[1:]...)
	return out
}

// cutOffMessage asks for a shorter answer than the one the output token limit cut, naming its tokens when known.
func cutOffMessage(usage *Usage) string {
	if usage == nil || usage.OutputTokens <= 0 {
		return msgCutOffAnswer + ". " + msgCutOffAsk
	}
	return fmt.Sprintf("%s after %d tokens. %s", msgCutOffAnswer, usage.OutputTokens, msgCutOffAsk)
}
