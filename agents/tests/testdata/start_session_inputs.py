"""Writes start_session_inputs.json with the Python oracle (mistralai-agents 1.2.1).

Run from the repository root with the oracle venv:

    python agents/tests/testdata/start_session_inputs.py

Each case starts a local Session with session_inputs= and agent=, and records whether it started or the error it
raised. A Go test starts the same agents and compares. The Go names of input types (package path + name) differ
from Python's module.qualname, so the cases that print class names record them as {Repo} and {Repo2}.
"""

import asyncio
import json
import os
import pathlib
from typing import Annotated

from mistralai import agents

os.environ.setdefault("MISTRAL_API_KEY", "unused-the-starts-make-no-model-call")


class Repo(agents.SessionInput):
    input_id = "repository"
    name: str


class Repo2(agents.SessionInput):
    input_id = "repository"
    name: str


class Org(agents.SessionInput):
    input_id = "org"
    slug: str = "default"


class Path(agents.SessionInput):
    input_id = "path"
    v: str


@agents.tool
async def read_repo(path: str, repo: Annotated[Repo, agents.Depends()]) -> str:
    """Read."""
    return repo.name


@agents.tool
async def read_repo2(path: str, repo: Annotated[Repo2, agents.Depends()]) -> str:
    """Read."""
    return repo.name


@agents.tool
async def read_org(org: Annotated[Org, agents.Depends()]) -> str:
    """Org."""
    return org.slug


@agents.tool
async def collide(path: str, p: Annotated[Path, agents.Depends()]) -> str:
    """Collide."""
    return ""


class Guard(agents.Hook):
    async def pre_llm_call(self, ctx, call, repo: Annotated[Repo, agents.Depends()]):
        return None


def agent(**options) -> agents.Agent:
    return agents.Agent(name="a", model="mistral-medium-latest", instructions="Base.", **options)


CASES = {
    "missing": (agent(tools=[read_repo]), {}),
    "wrong_key": (agent(tools=[read_repo]), {"session_inputs": {"repo": Repo(name="x")}}),
    "not_an_input": (agent(tools=[read_repo]), {"session_inputs": {"repository": {"name": "x"}}}),
    "other_class": (agent(tools=[read_repo]), {"session_inputs": {"repository": Repo2(name="x")}}),
    "ok": (agent(tools=[read_repo]), {"session_inputs": {"repository": Repo(name="x")}}),
    "undeclared_extra": (agent(tools=[read_repo]), {"session_inputs": {"repository": Repo(name="x"), "org": Org()}}),
    "optional_left_out": (agent(tools=[read_org]), {}),
    "two_classes": (agent(tools=[read_repo, read_repo2]), {}),
    "subagent_tool": (
        agent(subagents=[agents.Subagent(name="r", description="d", instructions="i", tools=[read_repo])]),
        {},
    ),
    "guardrail_and_hook": (agent(tools=[read_org], guardrails=[Guard()], hooks=[Guard()]), {}),
    "collision": (agent(tools=[collide]), {"session_inputs": {"path": Path(v="x")}}),
    "agent_refused_settings": (
        agent(),
        {"agent": {"temperature": 0.5, "max_iterations": 3, "environment": {"ttl_seconds": 5}, "instructions": "x"}},
    ),
    "agent_completion_settings": (
        agent(),
        {"agent": agents.SessionAgentCustomization(model="m2", reasoning_effort="low", additional_instructions="More.")},
    ),
}


def described(message: str) -> str:
    return message.replace(f"{__name__}.Repo2", "{Repo2}").replace(f"{__name__}.Repo", "{Repo}")


async def run() -> dict:
    results = {}
    for name, (case_agent, arguments) in CASES.items():
        try:
            await case_agent.start_session(**arguments)
            results[name] = {"started": True}
        except Exception as error:  # noqa: BLE001 - the oracle's error is the expected result
            results[name] = {"error": type(error).__name__, "message": described(str(error))}
    return results


out = pathlib.Path(__file__).with_name("start_session_inputs.json")
out.write_text(json.dumps(asyncio.run(run()), indent=2) + "\n")
