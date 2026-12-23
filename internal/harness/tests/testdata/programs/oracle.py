"""Capture what the Python SDK's model reads back from run_typescript, for the Go parity tests.

Runs each case of cases.json with mistralai-agents 1.2.1 and mistralai-vibe-harness 0.1.35:

    python oracle.py cases.json expected.json

A case is {"name", "code", "tools", "permission_mode", "answers", "program_timeout", "hooks"}. The agent's model is a
ScriptedModel that calls run_typescript with code, then replies "done". Each open callback is answered in turn with
the next answer: "allow" or "deny" for an approval, a JSON value for a client tool call, or {"delay": s, "answer":
a} to wait s seconds first. The script records the callbacks the turn blocked on and the run_typescript message
the model read on its last call (the content parts the harness core gives, which the provider joins with "\n").
"""

import asyncio
import json
import sys
import warnings

warnings.simplefilter("ignore")

from mistralai import agents  # noqa: E402
from mistralai.agents import testing  # noqa: E402


class RecordingModel(testing.ScriptedModel):
    def __init__(self, steps):
        super().__init__(steps)
        self.requests = []

    async def complete(self, request):
        self.requests.append(request)
        async for item in super().complete(request):
            yield item


def get_weather(city: str) -> dict:
    """Get the weather."""
    return {"forecast": "Sunny in " + city}


def ping() -> str:
    """Replies pong."""
    return "pong"


def fail(reason: str) -> dict:
    """Always fails."""
    raise RuntimeError("boom: " + reason)


async def aslow(seconds: float) -> str:
    """Sleeps then answers."""
    await asyncio.sleep(seconds)
    return "slept"


@agents.client_tool
def lookup(key: str) -> dict:
    """Look a key up on the client."""


class SkipPing(agents.Hook):
    async def pre_tool_call(self, ctx, call):
        if call.tool_id == "client.ping":
            return agents.skip("not today")
        return None


TOOLS = {"get_weather": get_weather, "ping": ping, "fail": fail, "aslow": aslow, "lookup": lookup}
HOOKS = {"skip_ping": SkipPing}


async def run_case(case):
    model = RecordingModel([testing.run_typescript(case["code"]), testing.reply("done")])
    options = {}
    if "program_timeout" in case:
        options["program_timeout_seconds"] = case["program_timeout"]
    agent = agents.Agent(
        model="mistral-large-latest",
        tools=[TOOLS[name] for name in case.get("tools", [])],
        permission_mode=case.get("permission_mode", "auto"),
        hooks=[HOOKS[name]() for name in case.get("hooks", [])],
        **options,
    ).override(model=model)
    session = await agent.start_session()
    state = await session.run("Go")
    answers = list(case.get("answers", []))
    blocked = []
    while type(state).__name__ == "Blocked":
        blocked.append([
            {"kind": callback.kind, "title": callback.title,
             "input": callback.request.input if callback.kind == "approval" else None,
             "call": {"name": callback.call.name, "arguments": callback.call.arguments}
             if callback.kind == "client_tool" else None}
            for callback in state.callbacks
        ])
        answer = answers.pop(0)
        if isinstance(answer, dict) and "delay" in answer:
            await asyncio.sleep(answer["delay"])
            answer = answer["answer"]
        if answer == "allow":
            answer = agents.AllowApproval()
        elif answer == "deny":
            answer = agents.DenyApproval()
        turn = session.turn(state.turn_id)
        await turn.answer(state.callbacks[0].id, answer)
        state = await turn.result()
    parts = None
    for message in model.requests[-1].messages:
        if message.role == "tool":
            parts = message.content if isinstance(message.content, str) else [p.text for p in message.content]
    await session.cancel()
    return {"name": case["name"], "outcome": type(state).__name__, "blocked": blocked, "tool_message": parts}


async def main():
    cases = json.load(open(sys.argv[1]))
    results = [await run_case(case) for case in cases]
    with open(sys.argv[2], "w") as out:
        json.dump(results, out, indent=1, sort_keys=True)
        out.write("\n")


asyncio.run(main())
