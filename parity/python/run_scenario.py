"""Run one parity scenario on the Python SDK and print its trace as JSON.

Usage: python run_scenario.py SCENARIO

The model calls go to MISTRAL_API_URL, the parity fake server, which records the requests; the Go test reads them
from the server's log. This driver prints what the SDK gives back: the events, the turn records and the errors.
Each scenario mirrors parity/go/main.go's scenario of the same name: the same agent, the same calls.
"""

import asyncio
import dataclasses
import enum
import json
import sys
import threading
from typing import Annotated, Any

from pydantic import BaseModel

from mistralai import agents
from mistralai.agents import hook as hooks

MODEL = "mistral-large-latest"


def plain(value: Any) -> Any:
    """The JSON form of an SDK value: dataclasses and Pydantic models become objects tagged with their class."""
    if isinstance(value, BaseModel):
        try:
            return plain(value.model_dump(mode="json", by_alias=True))
        except Exception:  # noqa: BLE001 - a model holding an SDK object, such as an approval's tool
            return {"__type": type(value).__name__,
                    **{name: plain(getattr(value, name)) for name in type(value).model_fields}}
    if dataclasses.is_dataclass(value) and not isinstance(value, type):
        fields = {field.name: plain(getattr(value, field.name)) for field in dataclasses.fields(value)}
        return {"__type": type(value).__name__, **fields}
    if isinstance(value, enum.Enum):
        return value.value
    if isinstance(value, dict):
        return {str(key): plain(item) for key, item in value.items()}
    if isinstance(value, (list, tuple)):
        return [plain(item) for item in value]
    if isinstance(value, (str, int, float, bool)) or value is None:
        return value
    return repr(value)


# The normalized trace: the same shape parity/go/main.go writes. Ids, cursors and timestamps are left out; the
# Go test compares the rest field by field.


def blocks(content: Any) -> list[Any]:
    out = []
    for block in content or ():
        if getattr(block, "type", None) == "text":
            out.append({"type": "text", "text": block.text})
        else:
            dumped = plain(block)
            dumped.pop("__type", None)
            out.append(dumped)
    return out


def norm_entry(entry: Any) -> Any:
    kind = type(entry).__name__
    out: dict[str, Any] = {"type": kind}
    if kind in ("MessageEntry", "ContextMessage"):
        out["role"] = entry.role
        out["content"] = blocks(entry.content)
        if kind == "ContextMessage":
            out["kind"] = entry.kind
    elif kind == "ToolCallEntry":
        out.update(name=entry.name, tool_call_id=entry.tool_call_id, arguments=plain(entry.arguments))
    elif kind == "ToolResultEntry":
        out.update(name=entry.name, tool_call_id=entry.tool_call_id, content=blocks(entry.content),
                   structured_content=plain(entry.structured_content), is_error=entry.is_error)
    return out


def norm_callback(callback: Any) -> Any:
    out: dict[str, Any] = {"type": type(callback).__name__, "kind": plain(callback.kind),
                           "title": getattr(callback, "title", None)}
    request = getattr(callback, "request", None)
    if request is not None:
        out["request"] = {"tool": {"id": request.tool.id, "name": request.tool.name, "kind": request.tool.kind},
                          "title": request.title, "input": plain(request.input), "hook": request.hook}
    call = getattr(callback, "call", None)
    if call is not None:
        out["call"] = {"name": call.name, "arguments": plain(call.arguments)}
    return out


def norm_state(state: Any) -> Any:
    kind = type(state).__name__
    out: dict[str, Any] = {"type": kind}
    if kind == "Busy":
        return out
    out["text"] = state.text
    if kind == "Completed":
        output = state.output
        if isinstance(output, agents.InvalidOutput):
            out["output"] = None
            out["invalid_output"] = {"raw": plain(output.raw), "error": output.error}
        else:
            out["output"] = plain(output)
        out["stop_reason"] = plain(state.stop_reason)
        out["tool_calls"] = [{"name": call.name, "arguments": plain(call.arguments)} for call in state.tool_calls]
    elif kind == "Failed":
        out["error"] = {"message": state.error.message, "code": state.error.code, "retryable": state.error.retryable}
    elif kind == "Interrupted":
        out["cause"] = state.cause
    elif kind == "Blocked":
        out["callbacks"] = [norm_callback(callback) for callback in state.callbacks]
    return out


def norm_event(event: Any) -> Any:
    kind = type(event).__name__
    out: dict[str, Any] = {"type": kind}
    if kind == "Notice":
        out.update(level=plain(event.level), message=event.message, source=event.source)
    elif kind in ("EntryAdded", "EntryCompleted"):
        out["entry"] = norm_entry(event.entry)
    elif kind == "TextDelta":
        out["text"] = event.text
    elif kind == "ToolCallArgumentsDelta":
        out["json"] = event.json
    elif kind == "CallbackOpened":
        out["callback"] = norm_callback(event.callback)
    elif kind == "TurnEnded":
        out["state"] = norm_state(event.state)
    elif kind == "TurnUpdated":
        out["status"] = plain(event.status)
    elif kind == "SessionUpdated":
        out.update(status=plain(event.status), title=event.title, archived=event.archived)
    return out


class Trace:
    def __init__(self) -> None:
        self.events: list[Any] = []
        self.results: list[Any] = []
        self.errors: list[str] = []

    def on_event(self, event: Any) -> None:
        self.events.append(norm_event(event))

    def result(self, state: Any) -> None:
        self.results.append(norm_state(state))

    def error(self, error: BaseException) -> None:
        self.errors.append(str(error))

    def dump(self) -> None:
        print(json.dumps({"events": self.events, "results": self.results, "errors": self.errors}))


class Answer(BaseModel):
    city: str
    score: int


@agents.tool(description="Get the weather of a city.")
def get_weather(city: str) -> str:
    return f"Sunny in {city}"


@agents.tool(name="get_weather", description="Get the weather of a city.", model_access="direct")
def direct_weather(city: str) -> str:
    return f"Sunny in {city}"


@agents.tool(description="Fails.", model_access="direct")
def flaky(city: str) -> str:
    raise RuntimeError("boom")


@agents.tool(description="Fails the same way.", model_access="direct")
def unavailable(city: str) -> str:
    raise agents.ToolError("unavailable")


# The search scenarios' tools. Fields are declared in alphabetical order: the Go SDK's schemas list them so.
@agents.tool(description="List the issues of a repository, filtered by state.", namespace="github")
def list_issues(repo: str, state: str = "open") -> str:
    return "[]"


@agents.tool(description="Create an issue in a repository.", namespace="github")
def create_issue(body: str, repo: str, title: str) -> str:
    return "created"


@agents.tool(description="Send an email message to a recipient.", namespace="gmail")
def send_email(body: str, subject: str, to: str) -> str:
    return "sent"


# search_many's 23 tools, which best_match cannot all return: decorated tools must live at module scope.
def _report(period: str) -> str:
    return "report"


REPORTS = []
for _index in range(23):
    _report.__name__ = _report.__qualname__ = f"report_{_index:02d}"
    globals()[_report.__name__] = _report
    REPORTS.append(agents.tool(name=f"report_{_index:02d}",
                               description="Build a report of the sales numbers." + " Sales sales." * (_index % 3),
                               namespace="sales" if _index < 12 else "finance")(_report))


RELEASE = threading.Event()
STARTED = threading.Event()


@agents.tool(description="Waits for a signal.", model_access="direct")
def slow(city: str) -> str:
    STARTED.set()
    RELEASE.wait(10)
    return f"Done in {city}"


@agents.client_tool(description="Look it up.", model_access="direct")
def lookup(query: str) -> str: ...


class SkipMars(agents.Hook):
    async def pre_tool_call(self, ctx, call):
        if call.arguments.get("city") == "Mars":
            return agents.skip("No weather on Mars.")
        return None


class RetryThenReject(agents.Hook):
    calls: int = 0

    async def post_llm_call(self, ctx, invocation):
        self.calls += 1
        if self.calls == 1:
            return agents.retry("Say it in French.")
        return agents.reject("Still wrong.")


def agent(**options: Any) -> agents.Agent:
    return agents.Agent(model=MODEL, **options)


async def run(trace: Trace, an_agent: agents.Agent, content: str, **options: Any) -> None:
    try:
        trace.result(await an_agent.run(content, on_event=trace.on_event, **options))
    except Exception as error:  # noqa: BLE001 - the trace records every error
        trace.error(error)


async def plain_reply(trace: Trace) -> None:
    await run(trace, agent(instructions="Be brief."), "hi")


async def keyed_instructions(trace: Trace) -> None:
    await run(trace, agent(instructions="Be brief.", keyed_instructions={"style": "Use French.", "tone": "Be warm."}),
              "hi")


async def run_typescript_tool(trace: Trace) -> None:
    await run(trace, agent(tools=[get_weather]), "Weather in Paris?")


async def search_best_match(trace: Trace) -> None:
    await run(trace, agent(tools=[get_weather]), "Weather tools?")


async def search_connectors(trace: Trace) -> None:
    await run(trace, agent(tools=[list_issues, create_issue, send_email, get_weather]), "Which tools?")


async def search_invalid(trace: Trace) -> None:
    await run(trace, agent(tools=[list_issues]), "Which tools?")


async def search_mixed(trace: Trace) -> None:
    await run(trace, agent(tools=[direct_weather, list_issues]), "Weather in Paris?")


async def search_many(trace: Trace) -> None:
    await run(trace, agent(tools=REPORTS), "Sales reports?")


async def direct_tool(trace: Trace) -> None:
    await run(trace, agent(tools=[direct_weather]), "Weather in Paris?")


async def structured_output_valid(trace: Trace) -> None:
    await run(trace, agent(output_type=Answer), "Rate Paris")


async def structured_output_invalid(trace: Trace) -> None:
    await run(trace, agent(output_type=Answer), "Rate Paris")


async def tool_error_hide(trace: Trace) -> None:
    await run(trace, agent(tools=[flaky]), "Go")


async def tool_error_show(trace: Trace) -> None:
    await run(trace, agent(tools=[flaky], tool_errors="show"), "Go")


async def tool_error_raise(trace: Trace) -> None:
    await run(trace, agent(tools=[flaky], tool_errors="raise"), "Go")


async def permission_ask_deny(trace: Trace) -> None:
    async def deny(ctx, request):
        return agents.DenyApproval(reason="not now")

    await run(trace, agent(tools=[direct_weather], permission_mode="ask"), "Weather?", on_approval=deny)


async def permission_ask_blocked(trace: Trace) -> None:
    await run(trace, agent(tools=[direct_weather], permission_mode="ask"), "Weather?")


async def permission_ask_program(trace: Trace) -> None:
    async def allow(ctx, request):
        return agents.AllowApproval()

    await run(trace, agent(tools=[get_weather], permission_mode="ask"), "Weather?", on_approval=allow)


async def program_ask_deny(trace: Trace) -> None:
    async def deny(ctx, request):
        return agents.DenyApproval(reason="not now")

    await run(trace, agent(tools=[get_weather], permission_mode="ask"), "Weather?", on_approval=deny)


async def program_hook_skip(trace: Trace) -> None:
    await run(trace, agent(tools=[get_weather], hooks=[SkipMars()]), "Weather")


async def permission_deny(trace: Trace) -> None:
    await run(trace, agent(tools=[direct_weather], permission_mode="deny"), "Weather?")


async def permission_policy(trace: Trace) -> None:
    policy = agents.PermissionPolicy(default="allow", rules=(agents.PermissionRule(
        tools=("client.get_weather",), decision="allow", denylist=('*"city":"Mars"*',)),))
    await run(trace, agent(tools=[direct_weather], permission_policy=policy), "Weather?")


async def hook_pre_tool_skip(trace: Trace) -> None:
    await run(trace, agent(tools=[direct_weather], hooks=[SkipMars()]), "Weather")


async def hook_post_llm_retry_reject(trace: Trace) -> None:
    await run(trace, agent(hooks=[RetryThenReject()]), "Greet")


async def client_tool(trace: Trace) -> None:
    answers = agents.ClientToolAnswers(lookup.answer(lambda query: f"{query}!"))
    await run(trace, agent(tools=[lookup]), "Find go", on_client_tool=answers)


async def max_iterations(trace: Trace) -> None:
    await run(trace, agent(tools=[direct_weather], max_iterations=2), "Loop")


async def max_identical_tool_failures(trace: Trace) -> None:
    await run(trace, agent(tools=[unavailable], max_identical_tool_failures=2), "Go")


class Repository(agents.SessionInput):
    input_id = "repository"
    name: str
    branch: str = "main"


@agents.tool(description="Read a file of the repository.", model_access="direct")
def read_repo_file(path: str, repo: Annotated[Repository, agents.Depends()]) -> str:
    return f"{path} of {repo.name}@{repo.branch}"


async def session_inputs(trace: Trace) -> None:
    an_agent = agent(instructions="Be brief.", tools=[read_repo_file])
    # Each refusal comes before the Session exists.
    for arguments in (
        {},
        {"session_inputs": {"repo": Repository(name="openaws")}},
        {"session_inputs": {"repository": Repository(name="openaws")}, "agent": {"temperature": 0.5}},
    ):
        try:
            await an_agent.start_session(**arguments)
        except Exception as error:  # noqa: BLE001
            trace.error(error)
    session = await an_agent.start_session(
        session_inputs={"repository": Repository(name="openaws")},
        agent=agents.SessionAgentCustomization(additional_instructions="Answer in French.", reasoning_effort="low"),
    )
    try:
        trace.result(await session.run("What is in the README?", on_event=trace.on_event))
    except Exception as error:  # noqa: BLE001
        trace.error(error)


async def multi_turn(trace: Trace) -> None:
    session = await agent(instructions="Be brief.").start_session()
    for content in ("My name is Theo.", "What is my name?"):
        try:
            trace.result(await session.run(content, on_event=trace.on_event))
        except Exception as error:  # noqa: BLE001
            trace.error(error)


async def _while_slow(trace: Trace, action: str) -> None:
    session = await agent(tools=[slow]).start_session()
    turn = await session.start_turn("Wait in Paris")
    await asyncio.get_running_loop().run_in_executor(None, STARTED.wait, 10)
    if action == "steer":
        outcome = await turn.steer("Also check Rome.")
    else:
        outcome = await turn.interrupt()
    trace.results.append({"type": "Command", "outcome": type(outcome).__name__})
    RELEASE.set()
    try:
        trace.result(await turn.result(on_event=trace.on_event))
    except Exception as error:  # noqa: BLE001
        trace.error(error)


async def steer(trace: Trace) -> None:
    await _while_slow(trace, "steer")


async def interrupt(trace: Trace) -> None:
    await _while_slow(trace, "interrupt")


async def subagent_spawn(trace: Trace) -> None:
    researcher = agents.Subagent(name="researcher", description="Finds facts.", instructions="Research the question.")
    await run(trace, agent(subagents=[researcher]), "Find X")


async def subagent_search(trace: Trace) -> None:
    researcher = agents.Subagent(name="researcher", description="Finds facts.", instructions="Research the question.")
    await run(trace, agent(subagents=[researcher]), "Which agent tools?")


async def subagent_errors(trace: Trace) -> None:
    researcher = agents.Subagent(name="researcher", description="Finds facts.", instructions="Research the question.")
    await run(trace, agent(subagents=[researcher]), "Break the agent tools")


async def subagent_depth(trace: Trace) -> None:
    researcher = agents.Subagent(name="researcher", description="Finds facts.", instructions="Research the question.")
    an_agent = agent(subagents=[researcher], subagent_policy=agents.SubagentPolicy(max_depth=1))
    await run(trace, an_agent, "Message your siblings")


async def subagent_messaging(trace: Trace) -> None:
    researcher = agents.Subagent(name="researcher", description="Finds facts.", instructions="Research the question.")
    await run(trace, agent(subagents=[researcher]), "Coordinate your children")


async def subagent_fork(trace: Trace) -> None:
    researcher = agents.Subagent(name="researcher", description="Finds facts.", instructions="Research the question.")
    session = await agent(instructions="Root instructions.", subagents=[researcher]).start_session()
    for content in ("Turn one.", "Turn two."):
        try:
            trace.result(await session.run(content, on_event=trace.on_event))
        except Exception as error:  # noqa: BLE001 - the trace records every error
            trace.error(error)


async def output_limit(trace: Trace) -> None:
    await run(trace, agent(), "Write a lot")


async def compaction(trace: Trace) -> None:
    session = await agent(auto_compact_threshold=50000).start_session()
    for content in ("First question.", "Second question."):
        try:
            trace.result(await session.run(content, on_event=trace.on_event))
        except Exception as error:  # noqa: BLE001
            trace.error(error)


SCENARIOS = {name: value for name, value in globals().items()
             if asyncio.iscoroutinefunction(value) and name not in {"run", "_while_slow"}}


async def main() -> None:
    trace = Trace()
    try:
        await SCENARIOS[sys.argv[1]](trace)
    except Exception as error:  # noqa: BLE001
        trace.error(error)
    trace.dump()


if __name__ == "__main__":
    asyncio.run(main())
