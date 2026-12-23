"""A scriptable fake Mistral API for the parity suite.

Usage: python fake_server.py PORT_FILE LOG_FILE SCRIPT_FILE

The server listens on a free port and writes it to PORT_FILE. Every POST is appended to LOG_FILE as one JSON line
({"path": ..., "body": ...}). Each POST to /v1/chat/completions answers with the next step of SCRIPT_FILE, a JSON
list of steps, streamed as Server-Sent Events:

- {"text": "..."}: an assistant answer.
- {"tool_calls": [{"name": "...", "arguments": {...}}]}: tool calls.
- {"chunks": ["...", ...]}: an assistant answer streamed in several deltas.
- Optional on all: "delay" (seconds to wait before answering), "finish_reason" (default "stop" or "tool_calls") and "usage" ({"prompt_tokens": ...}).
- {"match": "substring", ...}: the step answers only a request whose last message contains the substring; the server
  answers with the first unused step that matches, so concurrent sessions (subagents) get their own steps.
- {"after": INDEX, ...}: the step answers only once step INDEX (0-based) has been answered, so a scenario does not
  depend on which of two concurrent sessions calls the model first.

When the script is exhausted the server answers "(script exhausted)". Tool call ids are deterministic.
"""

import http.server
import json
import sys
import threading

PORT_FILE, LOG, SCRIPT = sys.argv[1], sys.argv[2], sys.argv[3]
with open(SCRIPT) as script_file:
    STEPS = json.load(script_file)
USED = [False] * len(STEPS)
# ANSWERED marks the steps whose answer was fully sent.
ANSWERED = [False] * len(STEPS)
LOCK = threading.Lock()
CALL_COUNTER = [0]


def last_message_text(body):
    messages = body.get("messages") or []
    if not messages:
        return ""
    content = messages[-1].get("content")
    return content if isinstance(content, str) else json.dumps(content)


def all_messages_text(body):
    return json.dumps(body.get("messages") or [])


def next_step(body):
    # A step that waits on another ("after") answers once that one has; retry while such a step is pending.
    import time
    for _ in range(200):
        step = _pick_step(body)
        if step is not None:
            return step
        time.sleep(0.05)
    return {"text": "(script exhausted)"}


def _pick_step(body):
    last = last_message_text(body)
    everything = all_messages_text(body)
    waiting = False
    with LOCK:
        for index, step in enumerate(STEPS):
            if USED[index]:
                continue
            match = step.get("match")
            if match is not None and match not in last:
                continue
            within = step.get("within")
            if within is not None and within not in everything:
                continue
            after = step.get("after")
            if after is not None and not ANSWERED[after]:
                waiting = True
                continue
            USED[index] = True
            return dict(step, _index=index)
    return None if waiting else {"text": "(script exhausted)"}


class Handler(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        pass

    def _json(self, status, payload):
        data = json.dumps(payload).encode()
        self.send_response(status)
        self.send_header("content-type", "application/json")
        self.send_header("content-length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        model = {"id": "mistral-large-latest", "object": "model", "max_context_length": 262144,
                 "capabilities": {"completion_chat": True, "function_calling": True, "vision": True}}
        if "/models/" in self.path:
            self._json(200, {**model, "id": self.path.rsplit("/", 1)[-1]})
            return
        self._json(200, {"object": "list", "data": [model]})

    def do_POST(self):
        length = int(self.headers.get("content-length", 0))
        body = json.loads(self.rfile.read(length) or b"{}")
        with LOCK:
            with open(LOG, "a") as log:
                log.write(json.dumps({"path": self.path, "body": body}) + "\n")
        if not self.path.endswith("/chat/completions"):
            self._json(200, {})
            return
        step = next_step(body)
        if step.get("delay"):
            import time
            time.sleep(step["delay"])
        self.send_response(200)
        self.send_header("content-type", "text/event-stream")
        self.send_header("transfer-encoding", "chunked")
        self.end_headers()

        def chunk(payload):
            data = ("data: " + json.dumps(payload) + "\n\n").encode()
            self.wfile.write(("%x\r\n" % len(data)).encode() + data + b"\r\n")
            self.wfile.flush()

        base = {"id": "cmpl", "object": "chat.completion.chunk", "model": body.get("model", "m"), "created": 0}
        calls = step.get("tool_calls")
        if calls:
            deltas = []
            for index, call in enumerate(calls):
                with LOCK:
                    CALL_COUNTER[0] += 1
                    call_id = "call%05d" % CALL_COUNTER[0]
                deltas.append({"id": call_id, "type": "function", "index": index, "function": {
                    "name": call["name"], "arguments": json.dumps(call.get("arguments", {}))}})
            delta = {"role": "assistant", "content": step.get("text", ""), "tool_calls": deltas}
            finish = step.get("finish_reason", "tool_calls")
        else:
            delta = {"role": "assistant", "content": step.get("text", "")}
            finish = step.get("finish_reason", "stop")
        for piece in step.get("chunks", [])[:-1]:
            chunk({**base, "choices": [{"index": 0, "delta": {"role": "assistant", "content": piece},
                                        "finish_reason": None}]})
        if step.get("chunks"):
            delta = {"role": "assistant", "content": step["chunks"][-1]}
        chunk({**base, "choices": [{"index": 0, "delta": delta, "finish_reason": None}]})
        usage = step.get("usage", {"prompt_tokens": 10, "completion_tokens": 5, "total_tokens": 15})
        chunk({**base, "choices": [{"index": 0, "delta": {}, "finish_reason": finish}], "usage": usage})
        done = b"data: [DONE]\n\n"
        self.wfile.write(("%x\r\n" % len(done)).encode() + done + b"\r\n")
        self.wfile.write(b"0\r\n\r\n")
        self.wfile.flush()
        if "_index" in step:
            with LOCK:
                ANSWERED[step["_index"]] = True


server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
with open(PORT_FILE + ".tmp", "w") as port_file:
    port_file.write(str(server.server_address[1]))
import os  # noqa: E402

os.replace(PORT_FILE + ".tmp", PORT_FILE)
server.serve_forever()
