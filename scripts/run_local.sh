#!/usr/bin/env bash
# Start retrieval + agent + gateway locally (no Docker).
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

python="${PYTHON:-$ROOT/.venv/bin/python}"
if ! command -v "$python" >/dev/null 2>&1; then
  echo "missing .venv; run: make py-install" >&2
  exit 1
fi

# Load local secrets/config. Values are not printed.
if [ -f "$ROOT/.env" ]; then
  set -a
  # shellcheck disable=SC1091
  . "$ROOT/.env"
  set +a
fi

exec "$python" -m scripts.local_stack dev "$@"
