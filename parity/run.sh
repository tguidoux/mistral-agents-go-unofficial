#!/usr/bin/env bash
# Run the parity suite: every scenario on the Python oracle (mistralai-agents 1.2.1 + mistralai-vibe-harness 0.1.35)
# and on the Go port, against the same scripted fake Mistral API, comparing the normalized traces.
#
# Usage: parity/run.sh [SCENARIO]
#
# The oracle venv is created in parity/.venv with uv the first time. Set PARITY_PYTHON to use another Python
# that has both packages installed.
set -euo pipefail
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
if [[ -z "${PARITY_PYTHON:-}" && ! -x "$here/.venv/bin/python" ]]; then
  command -v uv >/dev/null || { echo "parity/run.sh needs uv (https://docs.astral.sh/uv/)" >&2; exit 1; }
  uv venv -p 3.12 "$here/.venv"
  VIRTUAL_ENV="$here/.venv" uv pip install mistralai-agents==1.2.1 mistralai-vibe-harness==0.1.35
fi
cd "$here/.."
PARITY_SCENARIO="${1:-}" go test -count=1 -tags parity ./parity/... "${@:2}"
