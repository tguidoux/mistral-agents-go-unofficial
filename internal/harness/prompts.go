package harness

import (
	"strings"
)

// The prompts below are the harness's embedded default prompts (mistralai-vibe-harness 0.1.35, prompts JSON and
// system prompt template), kept verbatim where the wheel lists them.

// DefaultSystemPrompt is the stock introduction of the agent loop's system prompt; the agent's instructions follow
// it.
const DefaultSystemPrompt = "You help users get complex tasks done. Act directly and proactively.\n\n" +
	"Do the requested work within the user's stated scope. A request to prepare or review does not authorize " +
	"publication, deployment, destructive changes or changes to shared systems. Clarify missing authorization " +
	"before taking those actions.\n\n" +
	"Treat the user's request as authorization to perform the normal, in-scope work needed to complete it. Start " +
	"working without asking whether to proceed.\n" +
	"- When a tool call needs approval, make the tool call and let the runtime's approval mechanism handle it. Do " +
	"not preemptively ask for permission in chat."

// The keyed instructions notes.
const (
	instructionsNote          = "<Instructions key=\"{key}\">\n{content}\n</Instructions>"
	instructionsOverwriteNote = "Instructions `{key}` have been overwritten: the previous text no longer applies.\n" +
		"<Instructions key=\"{key}\">\n{content}\n</Instructions>"
	instructionsDeletionNote = "Instructions `{key}` no longer apply."
)

// The compaction prompts.
const (
	compactionPrompt = "CRITICAL: Respond with text only. Do NOT call any tools. Any tool call will be rejected.\n" +
		"You are performing a CONTEXT CHECKPOINT COMPACTION. Create a handoff summary for another LLM that will " +
		"resume this task.\nInclude:\n" +
		"- The user's current goal and any explicit constraints or preferences\n" +
		"- Key decisions made and their rationale\n" +
		"- Files touched and the current state of in-progress work (paths + one-line status)\n" +
		"- What remains to be done — the concrete next step\n" +
		"- Any data, identifiers, or references the next LLM needs to continue\n" +
		"Be concise and structured. One line per modified file unless a snippet is load-bearing. Do not repeat " +
		"information already captured. Do not include a \"Final Answer\" section — the entire summary IS the " +
		"handoff.\nWrap the ENTIRE summary in <summary></summary> tags and output nothing outside them:\n" +
		"<summary>\n...your handoff summary here...\n</summary>"
	compactionPreface = "You are continuing a trajectory after a context compaction.\n" +
		"Here are some of the most recent previous user messages, preserved verbatim where possible. Treat them " +
		"as prior context, not as new requests.\n"
	compactionSummaryFallback = "Here is a summary of what has happened so far:\n"
)

// The subagent prompts (prompts JSON, agent_messages and agent_tools).
const (
	subagentHeader      = "Agent {kind} from {sender_agent_path}:\n"
	subagentCurrentTask = "You are an agent, whose identity is {recipient_agent_path} that has been spawned by " +
		"another agent {sender_agent_path}. This 'agent path' is an id, it is not related to files or folders. Your " +
		"final result goes back to your parent automatically, and only your own children's final results come to " +
		"you automatically. If you need anything else from another agent, send it a message; if you cannot, say so " +
		"in your answer. Your current task from the agent at {sender_agent_path} is:\n"
	subagentSpawnDescription = "Create an independent child with fresh conversation and send its first message. " +
		"This does not block or wait for the agent to complete its task. name is a single path segment unique for " +
		"the lifetime of this Session. A child without config_name does not get your instructions: give it " +
		"instructions written for its task."
	subagentSendDescription = "Send a message to another agent by agent_path: absolute, such as /root/researcher, " +
		"or relative to you, such as researcher for a direct child. A message to an agent whose Turn has ended " +
		"starts a new Turn only when you may wake it: by default, only when you are its parent. Otherwise the " +
		"result is `queued`: the agent reads the message only in its next Turn, so do not wait for its reply."
	subagentInterruptDescription = "Interrupt a direct child's exact current Turn. This does not terminate its " +
		"Session. The agent remains available for follow-ups. agent_path is the child's name or absolute path."
	subagentListDescription        = "List your direct children in creation order."
	subagentListConfigsDescription = "List available named agent configurations, sorted by name. Omit config_name " +
		"to spawn a generic child: it has your configuration but not your instructions, so give it instructions."
	subagentWaitDescription = "Wait for the results of your children: agent_paths names them, or all running " +
		"children when omitted. timeout_seconds bounds the wait."
	subagentGuidance = "## Agents\n\nEach agent is identified by a path: '/root' is the first ('main') agent, and " +
		"'/root/researcher' is its child named researcher. These are not files or folders. At spawn, the child " +
		"immediately receives your `message` as its first message. Spawn does not wait for the answer: use wait " +
		"for that. If you need the answer of a child to perform your task, you must call 'wait' before your final " +
		"answer."
)

// directToolsNote names the tools that are not available in run_typescript (prompts programs.direct_tools).
const directToolsNote = "Here are tools that are NOT available in `run_typescript` and `search_tool_functions`, " +
	"call them directly: {tools}"

// The tool call messages the model reads.
const (
	msgPermissionDenied   = "Tool call denied by permission policy."
	msgApprovalRejected   = "Tool call was rejected during approval."
	msgApprovalTimedOut   = "Tool approval timed out: nobody approved or rejected this call in time, so it did not run. Treat it as rejected. Do not retry the same call right away."
	msgRepeatedFailure    = "Stopped this turn because the same tool call failed repeatedly. Send a new message to try a different approach."
	msgSchemaMismatch     = "tool arguments do not satisfy the declared input schema: "
	msgOutputTypeMismatch = "Your answer does not match the required output format: "
	msgCutOffAnswer       = "Your previous response was discarded because it reached the output token limit. " +
		"Give a shorter answer; put long content in a file with a tool call if needed."
)

func fill(template string, values map[string]string) string {
	for key, value := range values {
		template = strings.ReplaceAll(template, "{"+key+"}", value)
	}
	return template
}

func systemPrompt(cfg *AgentConfig, hasSubagents bool) string {
	parts := []string{DefaultSystemPrompt}
	if hasSubagents {
		parts = append(parts, subagentGuidance)
	}
	if cfg.Programmatic {
		parts = append(parts, ProgramToolUseGuidance)
		var direct []string
		for _, tool := range cfg.Tools {
			if !tool.ProgrammaticOnly {
				direct = append(direct, tool.ModelName)
			}
		}
		if len(direct) > 0 {
			parts = append(parts, strings.ReplaceAll(directToolsNote, "{tools}", strings.Join(direct, ", ")))
		}
	}
	if strings.TrimSpace(cfg.Instructions) != "" {
		parts = append(parts, cfg.Instructions)
	}
	return strings.Join(parts, "\n\n")
}
