#!/usr/bin/env bash
# Start the local stack against synthetic fixtures and run black-box tests.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"
exec "${PYTHON:-$ROOT/.venv/bin/python}" -m scripts.local_stack system "$@"
