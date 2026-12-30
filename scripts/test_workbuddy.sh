#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
export WB_DIR="${WB_DIR:-$HOME/下载/workbuddy2api-hub-v2.1.2/wb-proxy}"
export WB_UID="$(id -u)" WB_GID="$(id -g)"
[[ -f "$WB_DIR/wb_proxy.py" ]] || { echo 'Set WB_DIR to the wb-proxy directory' >&2; exit 1; }
umask 077
keyfile="$HOME/.config/grounded-kb/wb-test.env"
mkdir -p "$(dirname "$keyfile")"
if [[ ! -e "$keyfile" ]]; then
  echo "WB_TEST_KEY=wb-$(openssl rand -hex 24)" > "$keyfile"
fi
unset WB_TEST_KEY
export COMPOSE_IGNORE_ORPHANS=true
compose=(docker compose --env-file "$keyfile" -f deploy/compose.yaml -f deploy/compose.workbuddy.yaml)
if [[ ${1:-} == stop ]]; then
  "${compose[@]}" rm -sf workbuddy
  exit
fi
"${compose[@]}" up -d --wait workbuddy
gateway="wb-test-gateway-$$"
"${compose[@]}" run --rm -d --no-deps --name "$gateway" model-gateway >/dev/null
trap 'docker stop "$gateway" >/dev/null' EXIT
"${compose[@]}" exec -T workbuddy python - "$gateway" <<'PY'
import json
import sys
import time
from http.client import HTTPConnection

conn = HTTPConnection(sys.argv[1], 8084, timeout=195)
for attempt in range(10):
    try:
        conn.connect()
        break
    except OSError:
        if attempt == 9:
            raise
        time.sleep(0.5)
payload = {
    "messages": [{"role": "user", "content": "只输出 JSON 对象，字段 result 为 17 加 25 的整数结果。"}],
    "response_format": {"type": "json_object"},
    "max_tokens": 512,
}
start = time.monotonic()
conn.request("POST", "/v1/chat/completions", json.dumps(payload), {"Content-Type": "application/json"})
res = conn.getresponse()
data = json.load(res)
print(f"HTTP {res.status}, {time.monotonic()-start:.2f}s")
if res.status != 200 or "error" in data:
    sys.exit(data.get("error", {}).get("message", res.reason))
answer = json.loads(data["choices"][0]["message"]["content"])
if answer != {"result": 42}:
    sys.exit("Unexpected model output")
print(data.get("model"), answer)
PY
