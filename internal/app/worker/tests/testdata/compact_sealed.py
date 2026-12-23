"""Writes compact_sealed.json with the Python oracle (mistralai-vibe-harness 0.1.35).

Run from the repository root with the oracle venv:

    python internal/app/worker/tests/testdata/compact_sealed.py

The value's compact JSON is over 64 KiB, so seal_compact_for_codec stores it as "zstd:" + base64(zstd frame).
"""

import json
import pathlib

from mistralai.vibe.harness.runtime.hosts.workflows.content_encryption import seal_compact_for_codec


def value() -> dict:
    return {
        "turns": [{"id": f"turn-{index}", "text": "héllo wörld " * 20, "index": index} for index in range(400)],
        "small": {"ok": True, "n": None},
    }


sealed = seal_compact_for_codec(value())
assert sealed.data.startswith("zstd:")
out = pathlib.Path(__file__).with_name("compact_sealed.json")
out.write_text(json.dumps({"sealed": sealed.model_dump(), "value": value()}, ensure_ascii=False) + "\n")
