"""Writes sealed_activity.json with the Python oracle (mistralai-vibe-harness 0.1.35, mistralai-agents 1.2.1).

Run from the repository root with the oracle venv:

    python internal/app/worker/tests/testdata/sealed_activity.py

What an encrypted Session's sealed activity carries (content_encryption._seal, _sealed_failure), and the same values
once the worker's payload codec sealed them with the test key (MistralWorkflowsPayloadCodec in mode partial).
"""

import asyncio
import base64
import json
import pathlib

from pydantic import SecretStr
from temporalio.api.common.v1 import Payload
from temporalio.exceptions import ApplicationError
from mistralai.vibe.harness.runtime.hosts.workflows import content_encryption as ce
from mistralai.workflows.core.temporal.payload_codec import MistralWorkflowsPayloadCodec
from mistralai.vibe_agents.sdk.content_encryption import ContentKey

KEY = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
key = ContentKey(SecretStr(KEY))
codec = MistralWorkflowsPayloadCodec(None, key.payload_encryption)

argument = {"session_id": "s", "message": [{"type": "text", "text": "héllo, secret"}]}
big = {"history": ["x" * 100] * 800}
failure = ce._sealed_failure(ApplicationError("the secret failed", {"why": "secret"}, type="start_input_invalid",
                                              non_retryable=True))


def sealed_payload(value) -> dict:
    data = json.dumps(value).encode()
    [encoded] = asyncio.run(codec.encode([Payload(metadata={"encoding": b"json/plain"}, data=data)]))
    return {"metadata": {k: v.decode() for k, v in encoded.metadata.items()}, "data": encoded.data.decode()}


out = {
    "key": KEY,
    "argument": argument,
    "sealed_argument": ce._seal(argument).model_dump(),
    "big": big,
    "sealed_big": ce._seal(big).model_dump(),
    "failure": {"message": failure.message, "type": failure.type, "non_retryable": failure.non_retryable,
                "details": [d for d in failure.details]},
    "codec_argument": sealed_payload(ce._seal(argument).model_dump()),
    "codec_failure_detail": sealed_payload(failure.details[0]),
    "scheduled_argument_bytes": None,
}
pathlib.Path(__file__).with_name("sealed_activity.json").write_text(json.dumps(out, ensure_ascii=False, indent=1) + "\n")
