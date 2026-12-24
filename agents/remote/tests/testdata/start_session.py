"""Writes start_session.json with the Python oracle (mistralai-agents 1.2.1).

Run from the repository root with the oracle venv:

    python agents/remote/tests/testdata/start_session.py

Each case starts a Session of a deployed agent with session_inputs= and agent= against a fake control plane and
records the body of the start request, as its bytes and as JSON, or the error the start raises before it sends one.
"""

import asyncio
import http.server
import logging
import json
import pathlib
import threading

from mistralai import agents

SESSION_ID = "0199c5e1-8a3b-7d42-9f20-3c5e7a2b1d84"
ROW = {
    "agent_session_id": SESSION_ID,
    "status": "waiting",
    "session_protocol": "session_v1",
    "application_id": "0199c5e1-8a3b-7d42-9f20-3c5e7a2b1d80",
    "application_name": "app",
    "agent_id": "0199c5e1-8a3b-7d42-9f20-3c5e7a2b1d81",
    "principal": {
        "workspace_id": "0199c5e1-8a3b-7d42-9f20-3c5e7a2b1d82",
        "organization_id": "0199c5e1-8a3b-7d42-9f20-3c5e7a2b1d83",
        "customer_id": "0199c5e1-8a3b-7d42-9f20-3c5e7a2b1d85",
    },
    "last_event_insert_seq": 1,
    "agent_name": "deployed-agent",
    "workflow_name": "wf",
    "deployment_name": "dep",
    "created_at": "2026-12-22T10:00:00Z",
    "updated_at": "2026-12-22T10:00:01Z",
}
BODIES: list[str] = []


class ControlPlane(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        pass

    def _answer(self, status, payload):
        data = json.dumps(payload).encode()
        self.send_response(status)
        self.send_header("content-type", "application/json")
        self.send_header("content-length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        path = self.path.split("?")[0].removeprefix("/v2/agents")
        if path == f"/sessions/{SESSION_ID}/events/history":
            frame = {"type": "event", "payload": {"type": "session_updated", "session": {"id": SESSION_ID, "status": "waiting"}}}
            self._answer(200, {"events": [{"sequence": "seq-1", "event": frame}], "nextCursor": None})
        elif path == f"/sessions/{SESSION_ID}":
            self._answer(200, ROW)
        elif path == "/controller":
            self._answer(200, {"version": "test", "features": ["encrypted_sessions"]})
        else:
            self._answer(404, {"detail": "Not Found"})

    def do_POST(self):
        length = int(self.headers.get("content-length", 0))
        BODIES.append(self.rfile.read(length).decode())
        self._answer(200, {"agent_session": ROW})


class Repository(agents.SessionInput):
    input_id = "repository"
    name: str
    branch: str = "main"


CASES = {
    "inputs_and_agent": {
        "session_inputs": {"repository": Repository(name="openaws")},
        "agent": agents.SessionAgentCustomization(
            model="mistral-medium-latest",
            reasoning_effort="high",
            environment={"ttl_seconds": 600},
            additional_instructions="Answer in French.",
        ),
    },
    "agent_only": {"agent": {"temperature": 0.2}},
    "inputs_only": {"session_inputs": {"repository": Repository(name="openaws", branch="dev")}},
    "empty_agent": {"agent": agents.SessionAgentCustomization()},
    "encrypted_refuses_clear_settings": {
        "encrypted": True,
        "agent": agents.SessionAgentCustomization(temperature=0.2, max_iterations=3, model="m"),
    },
}


async def run(port: int) -> dict:
    results = {}
    for name, case in CASES.items():
        BODIES.clear()
        client = agents.Client(
            server_url=f"http://127.0.0.1:{port}",
            api_key="k",
            content_encryption_key="00" * 32 if case.get("encrypted") else None,
        )
        agent = agents.Agent.load_from(agent_name="deployed-agent", client=client)
        arguments = {key: value for key, value in case.items() if key in ("session_inputs", "agent")}
        try:
            await agent.start_session(idempotency_key="k1", **arguments)
            results[name] = {"raw": BODIES[0], "body": json.loads(BODIES[0])}
        except Exception as error:  # noqa: BLE001 - the oracle's error is the expected result
            results[name] = {"error": type(error).__name__, "message": str(error), "sent": len(BODIES)}
    return results


# The fake's frames carry only what the start reads; the SDK warns about the fields they leave out.
logging.disable(logging.WARNING)
server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), ControlPlane)
threading.Thread(target=server.serve_forever, daemon=True).start()
out = pathlib.Path(__file__).with_name("start_session.json")
out.write_text(json.dumps(asyncio.run(run(server.server_port)), indent=2, ensure_ascii=False) + "\n")
server.shutdown()
