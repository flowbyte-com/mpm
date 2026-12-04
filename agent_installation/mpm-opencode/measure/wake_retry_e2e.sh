#!/usr/bin/env bash
# wake_retry_e2e.sh — real-host transient-failure and retry-exhaustion probe.
#
# A wrapper fails the first N read_wake_context invocations WITHOUT touching
# the substrate, then passes through. It verifies:
#   * a transient failure recovers on a later model request;
#   * delivery then continues from the cache without re-fetch;
#   * after the three-attempt budget is exhausted no further process is spawned;
#   * explicit retrieval remains available after exhaustion.
#
# Usage: wake_retry_e2e.sh <label> <plugin-dir> <fail-count> [recorder-port] [server-port]
set -uo pipefail

LABEL="${1:?usage: wake_retry_e2e.sh <label> <plugin-dir> <fail-count> [ports]}"
PLUGIN_DIR="${2:?a plugin directory is required}"
FAIL_N="${3:?a fail count is required}"
RECORDER_PORT="${4:-8901}"
SERVER_PORT="${5:-8911}"

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="${WAKE_E2E_ROOT:-/tmp/opencode/wake-continuity-e2e}"
RUN="$ROOT/$LABEL"
MPM_REAL="${WAKE_E2E_MPM_BINARY:-${MPM_BINARY:-$(command -v mpm || true)}}"
OPENCODE_BIN="${OPENCODE_BIN:-$(command -v opencode || true)}"
MARKER="WAKE_${LABEL//[^A-Za-z0-9]/}_RETRY_9F1C"

rm -rf "$RUN"
mkdir -p "$RUN"/{home,config/opencode,data,state,cache,scratch,out,bin}
export HOME="$RUN/home" XDG_CONFIG_HOME="$RUN/config" XDG_DATA_HOME="$RUN/data"
export XDG_STATE_HOME="$RUN/state" XDG_CACHE_HOME="$RUN/cache" TMPDIR="${TMPDIR:-/tmp/opencode}"
export OPENCODE_CONFIG_DIR="$RUN/config/opencode" OPENCODE_DISABLE_AUTOUPDATE=1
export MPM_WORKSPACE="$RUN/scratch" MPM_DB_PATH="$RUN/scratch/src/db/mpm.db"
export MPM_BINARY="$MPM_REAL" RECORDER_API_KEY="synthetic-key-not-a-secret" RECORDER_MODE="text"

cat > "$RUN/config/opencode/opencode.jsonc" <<EOF
{
  "\$schema": "https://opencode.ai/config.json",
  "providers": {
    "recorder": {
      "name": "Recorder", "env": ["RECORDER_API_KEY"],
      "package": "@opencode/ai/providers/openai-compatible",
      "settings": { "baseURL": "http://127.0.0.1:${RECORDER_PORT}/v1" },
      "models": { "recorder-model": { "name": "Recorder Model", "limit": { "context": 100000, "output": 4096 } } }
    }
  },
  "plugins": ["file://${PLUGIN_DIR}"]
}
EOF

cat > "$RUN/bin/mpm-flaky" <<EOF
#!/usr/bin/env bash
set -u
REAL="$MPM_REAL"
STATE="$RUN/out/flaky-state"
if [[ "\$*" == *read_wake_context* ]]; then
  n=\$(wc -l < "\$STATE" 2>/dev/null || echo 0)
  n=\$((n+1)); echo "\$n" >> "\$STATE"
  if [ "\$n" -le "$FAIL_N" ]; then exit 1; fi
fi
exec "\$REAL" "\$@"
EOF
chmod +x "$RUN/bin/mpm-flaky"

RECORDER_LOG="$RUN/out/requests.jsonl" RECORDER_PORT="$RECORDER_PORT" python3 "$HERE/recorder.py" > "$RUN/out/recorder.log" 2>&1 &
REC_PID=$!
MPM_BINARY="$RUN/bin/mpm-flaky" "$OPENCODE_BIN" serve --hostname 127.0.0.1 --port "$SERVER_PORT" > "$RUN/out/server.log" 2>&1 &
SERVER_PID=$!
for _ in $(seq 1 40); do grep -q listening "$RUN/out/server.log" && break; sleep 1; done
SERVER_PW="$(awk '/server password/{print $3}' "$RUN/out/server.log" | tail -n 1)"
test -n "$SERVER_PW" || { echo "server did not start"; exit 2; }

"$MPM_REAL" init > "$RUN/out/init.log" 2>&1 || true
"$MPM_REAL" call mpm_memory --payload '{"action":"save","params":{"fact":"retry warm-up","collection":"memories","tags":["readiness-001a"]}}' >/dev/null 2>&1
sleep 3
"$MPM_REAL" call mpm_memory --payload "$(python3 - "$MARKER" <<'PY'
import json, sys
print(json.dumps({"action":"save","params":{"fact":sys.argv[1]+" retry witness","collection":"memories","tags":["readiness-001a"]}}))
PY
)" > /dev/null 2>&1
sleep 1

for i in 1 2 3 4 5; do
  OPENCODE_SERVER_PASSWORD="$SERVER_PW" timeout 180 "$OPENCODE_BIN" run \
    --server "http://127.0.0.1:${SERVER_PORT}" --session "ses_${LABEL}" \
    -m recorder/recorder-model --auto "RETRY_TURN_${i}. Reply exactly: E2E_DONE" \
    > "$RUN/out/turn$i.stdout" 2> "$RUN/out/turn$i.stderr"
  echo "turn$i rc=$?"
done
kill "$SERVER_PID" 2>/dev/null || true; wait "$SERVER_PID" 2>/dev/null || true
kill "$REC_PID" 2>/dev/null || true; wait "$REC_PID" 2>/dev/null || true

ATTEMPTS=$(wc -l < "$RUN/out/flaky-state" 2>/dev/null || echo 0)
ROWS=$(sqlite3 "$MPM_DB_PATH" "SELECT count(*) FROM tool_invocations WHERE tool_name='mpm_context' AND action='read_wake_context';" 2>/dev/null || echo 0)
"$MPM_REAL" call mpm_context --payload '{"action":"read_wake_context","params":{"format":"system-prompt"}}' \
  > "$RUN/out/explicit-recovery.json" 2>/dev/null

python3 - "$RUN" "$MARKER" "$FAIL_N" "$ATTEMPTS" "$ROWS" <<'PY'
import json, os, sys
run, marker, fail_n, attempts, rows = sys.argv[1:]
fail_n = int(fail_n); attempts = int(attempts); rows = int(rows)
reqs=[]
for line in open(os.path.join(run,"out","requests.jsonl"),encoding="utf-8"):
    try: reqs.append(json.loads(line)["body"])
    except Exception: pass
def parts(b,r): return [m for m in (b.get("messages") or []) if isinstance(m,dict) and m.get("role")==r]
def text(m):
    c=m.get("content"); return c if isinstance(c,str) else json.dumps(c)
def system(b): return " ".join(text(m) for m in parts(b,"system"))
def last_user(b):
    us=parts(b,"user"); return text(us[-1]) if us else ""
agent=[b for b in reqs if not system(b).startswith("You name conversations") and "You MUST summarize the conversation above" not in " ".join(text(m) for m in parts(b,"user"))]
by_turn={i:[b for b in agent if f"RETRY_TURN_{i}" in last_user(b)] for i in range(1,6)}
counts={i:[system(b).count(marker) for b in by_turn[i]] for i in by_turn}
recovered = marker in open(os.path.join(run,"out","explicit-recovery.json"),encoding="utf-8").read()
print(f"fail count                : {fail_n}")
print(f"wrapper attempts          : {attempts}")
print(f"successful mpm rows       : {rows}")
print(f"marker counts per turn    : {counts}")
print(f"explicit recovery works   : {recovered}")
if fail_n == 2:
    ok = (attempts == 3 and rows == 1
          and all(c == 0 for c in counts[1]) and all(c == 0 for c in counts[2])
          and all(c == 1 for c in counts[3]) and all(c == 1 for c in counts[4])
          and all(c == 1 for c in counts[5]))
else:
    ok = (attempts == 3 and rows == 0
          and all(all(c == 0 for c in counts[i]) for i in range(1,6))
          and recovered)
print(f"VERDICT                   : {'PASS' if ok else 'FAIL'}")
sys.exit(0 if ok else 1)
PY
V=$?
echo "--- artifacts: $RUN/out ---"
exit "$V"
