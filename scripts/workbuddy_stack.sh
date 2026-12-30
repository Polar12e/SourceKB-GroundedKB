#!/usr/bin/env bash
# Manage only the live answer path. Keep existing storage and retrieval services.
set -euo pipefail
cd "$(dirname "$0")/.."
export WB_DIR="${WB_DIR:-$HOME/下载/workbuddy2api-hub-v2.1.2/wb-proxy}"
export WB_UID="$(id -u)" WB_GID="$(id -g)"
keyfile="$HOME/.config/grounded-kb/wb-test.env"
compose=(docker compose --env-file .env -f deploy/compose.yaml -f deploy/compose.semantic.yaml)
case "${1:-up}" in
  up)
    unset WB_TEST_KEY
    "${compose[@]}" --env-file "$keyfile" -f deploy/compose.facts.yaml -f deploy/compose.workbuddy.yaml up -d --no-deps --wait workbuddy model-gateway agent gateway
    ;;
  restore)
    "${compose[@]}" up -d --no-deps --wait model-gateway agent gateway
    ;;
  *) echo "Usage: $0 [up|restore]" >&2; exit 2 ;;
esac
