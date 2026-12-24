"""Capture what the Python SDK's model reads back from search_tool_functions, for the Go parity tests.

Runs each case of cases.json with mistralai-agents 1.2.1 and mistralai-vibe-harness 0.1.35:

    python oracle.py cases.json expected.json

A case is {"name", "tools", "calls"} and, for the agents connector, "subagents": the named configurations
({"name", "description"}) the agent may start children from. Each tool is {"name", "group", "description", "input", "output"}: the
tool's input and output JSON schemas replace the ones its signature gives (an output of null means none). The
agent's model is a ScriptedModel that calls search_tool_functions with each of calls in turn, then replies "done".
The script records, in order, each search message the model read and the details of each "Searched for relevant
tools" notice the session gave.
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


class RecordingModel(testing.ScriptedModel):
    def __init__(self, steps):
        super().__init__(steps)
        self.requests = []

    async def complete(self, request):
        self.requests.append(request)
        async for item in super().complete(request):
            yield item


def make_tool(spec):
    namespace = {}
    exec(f"def {spec['name']}() -> str:\n    return 'x'\n", namespace)
    declared = agents.tool(description=spec["description"], namespace=spec["group"])(namespace[spec["name"]])
    update = {"input_schema": spec["input"], "output_schema": spec["output"]}
    vars(declared)["tool_definition"] = declared.tool_definition.model_copy(update=update)
    return declared


async def run_case(case):
    steps = [ToolCallStep(name="search_tool_functions", arguments=arguments) for arguments in case["calls"]]
    model = RecordingModel(steps + [testing.reply("done")])
    subagents = [agents.Subagent(name=s["name"], description=s["description"], instructions="Work.")
                 for s in case.get("subagents", [])]
    agent = agents.Agent(model="mistral-large-latest", tools=[make_tool(t) for t in case["tools"]],
                         subagents=subagents).override(model=model)
    notices = []

    def on_event(event):
        if type(event).__name__ == "Notice" and event.message == "Searched for relevant tools":
            notices.append(event.details)

    await agent.run("Go", on_event=on_event)
    messages = []
    for message in model.requests[-1].messages:
        if message.role == "tool":
            content = message.content
            messages.append(content if isinstance(content, str) else "\n".join(part.text for part in content))
    return {"name": case["name"], "messages": messages, "notices": notices}


def main():
    cases = json.load(open(sys.argv[1]))
    expected = [asyncio.run(run_case(case)) for case in cases]
    with open(sys.argv[2], "w") as out:
        json.dump(expected, out, indent=1, ensure_ascii=False)
        out.write("\n")


main()
