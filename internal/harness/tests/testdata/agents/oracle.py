"""Capture what the Python SDK's agents.* functions and its direct wait tool answer, for the Go parity tests.

Runs cases.json with mistralai-agents 1.2.1 and mistralai-vibe-harness 0.1.35:

    python oracle.py cases.json expected.json

cases.json is {"calls": [[function, arguments], ...], "wait": [arguments, ...]}. The agent has one named
configuration, researcher. Its model makes one run_typescript call that calls tools.agents.<function>(arguments)
for each call in order, catching each error, then one direct wait call for each wait arguments, then replies
"done". Every child the calls start replies "child done". The script records each call's result or error
({code, message, details}) and the message the model read for each wait call.
"""

import asyncio
import json
import logging
import sys
import warnings

warnings.simplefilter("ignore")

import structlog  # noqa: E402

structlog.configure(wrapper_class=structlog.make_filtering_bound_logger(logging.ERROR))

from mistralai import agents  # noqa: E402
from mistralai.agents import testing  # noqa: E402
from mistralai.vibe_agents.sdk.testing import ToolCallStep  # noqa: E402


def program(calls):
    lines = ["async function main() {", "  const out = [];"]
    for function, arguments in calls:
        lines.append(f"  try {{ out.push(await tools.agents.{function}({json.dumps(arguments)})); }} "
                     "catch (e) { out.push({code: e.code, message: e.message, details: e.details ?? null}); }")
    lines += ["  return out;", "}"]
    return "\n".join(lines)


class Model(testing.ScriptedModel):
    """The root's model plays the script; a child's model replies at once."""

    def __init__(self, steps):
        super().__init__(steps)
        self.requests = []

    async def complete(self, request):
        users = [m for m in request.messages if m.role == "user"]
        texts = [m.content if isinstance(m.content, str) else "".join(getattr(p, "text", "") for p in m.content)
                 for m in users]
        if any(text.startswith("Agent task from") for text in texts):
            async for item in testing.ScriptedModel([testing.reply("child done")]).complete(request):
                yield item
            return
        self.requests.append(request)
        async for item in super().complete(request):
            yield item


async def run_case(case):
    steps = [ToolCallStep(name="run_typescript", arguments={"code": program(case["calls"])})] if case["calls"] else []
    steps += [ToolCallStep(name="wait", arguments=arguments) for arguments in case["wait"]]
    model = Model(steps + [testing.reply("done")])
    researcher = agents.Subagent(name="researcher", description="Finds facts.", instructions="Research.")
    agent = agents.Agent(model="mistral-large-latest", subagents=[researcher]).override(model=model)
    await agent.run("Go")
    tool_messages = []
    for message in model.requests[-1].messages:
        if message.role == "tool":
            content = message.content
            tool_messages.append(content if isinstance(content, str) else "\n".join(p.text for p in content))
    calls = json.loads(tool_messages.pop(0)) if case["calls"] else []
    return {"name": case["name"], "calls": calls, "wait": tool_messages}


def main():
    cases = json.load(open(sys.argv[1]))
    expected = [asyncio.run(run_case(case)) for case in cases]
    with open(sys.argv[2], "w") as out:
        json.dump(expected, out, indent=1, ensure_ascii=False)
        out.write("\n")


main()
