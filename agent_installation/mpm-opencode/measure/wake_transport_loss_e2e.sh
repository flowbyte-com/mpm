#!/usr/bin/env bash
# wake_transport_loss_e2e.sh — disposable regression for the handoff
# transport ambiguity documented in protocol §1.3 (Agent Readiness 001 R2/R5).
#
# It reproduces the reviewer's probe: the first host read_wake_context call
# executes the REAL substrate (which consumes the unread handoff) and then
# withholds its response until the plugin's 5-second timeout. The plugin's
# next turn retries and succeeds. The test records what the agent actually
# received and proves the durable handoff remains recoverable.
#
# It does NOT claim exactly-once delivery: the ambiguity is the contract.
#
# Usage: wake_transport_loss_e2e.sh <label> <plugin-dir> [recorder-port] [server-port]
set -uo pipefail

LABEL="${1:?usage: wake_transport_loss_e2e.sh <label> <plugin-dir> [recorder-port] [server-port]}"
PLUGIN_DIR="${2:?a plugin directory is required}"
RECORDER_PORT="${3:-8901}"
SERVER_PORT="${4:-8911}"

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="${WAKE_E2E_ROOT:-/tmp/opencode/wake-continuity-e2e}"
RUN="$ROOT/$LABEL"
MPM_REAL="${WAKE_E2E_MPM_BINARY:-${MPM_BINARY:-$(command -v mpm || true)}}"
OPENCODE_BIN="${OPENCODE_BIN:-$(command -v opencode || true)}"
MARKER="${SEED_MARKER:-WAKE_${LABEL//[^A-Za-z0-9]/}_TL_9F1C}"
HANDOFF_SUMMARY="disposable transport-loss handoff"

rm -rf "$RUN"
mkdir -p "$RUN"/{home,config/opencode,data,state,cache,scratch,out,bin}

export HOME="$RUN/home"
export XDG_CONFIG_HOME="$RUN/config"
export XDG_DATA_HOME="$RUN/data"
export XDG_STATE_HOME="$RUN/state"
export XDG_CACHE_HOME="$RUN/cache"
export TMPDIR="${TMPDIR:-/tmp/opencode}"
export OPENCODE_CONFIG_DIR="$RUN/config/opencode"
export OPENCODE_DISABLE_AUTOUPDATE=1
export MPM_WORKSPACE="$RUN/scratch"
export MPM_DB_PATH="$RUN/scratch/src/db/mpm.db"
export MPM_BINARY="$MPM_REAL"
export RECORDER_API_KEY="synthetic-key-not-a-secret"
export RECORDER_MODE="text"

cat > "$RUN/config/opencode/opencode.jsonc" <<EOF
{
  "\$schema": "https://opencode.ai/config.json",
  "providers": {
    "recorder": {
      "name": "Recorder",
      "env": ["RECORDER_API_KEY"],
      "package": "@opencode/ai/providers/openai-compatible",
      "settings": { "baseURL": "http://127.0.0.1:${RECORDER_PORT}/v1" },
      "models": {
        "recorder-model": { "name": "Recorder Model", "limit": { "context": 100000, "output": 4096 } }
      }
    }
  },
  "plugins": ["file://${PLUGIN_DIR}"]
}
EOF

# --- first read_wake_context executes, then loses its response ------------
cat > "$RUN/bin/mpm-lost-response" <<EOF
#!/usr/bin/env bash
set -u
REAL="$MPM_REAL"
STATE="$RUN/out/lost-state"
if [[ "\$*" == *read_wake_context* ]]; then
  n=\$(wc -l < "\$STATE" 2>/dev/null || echo 0)
  n=\$((n+1)); echo "\$n" >> "\$STATE"
  if [ "\$n" -eq 1 ]; then
    "\$REAL" "\$@" >/dev/null 2>&1 || true   # real substrate: consumes handoff
    sleep 7                                  # past the plugin's 5s timeout
    exit 1
  fi
fi
exec "\$REAL" "\$@"
EOF
chmod +x "$RUN/bin/mpm-lost-response"

RECORDER_LOG="$RUN/out/requests.jsonl" RECORDER_PORT="$RECORDER_PORT" \
  python3 "$HERE/recorder.py" > "$RUN/out/recorder.log" 2>&1 &
REC_PID=$!

MPM_BINARY="$RUN/bin/mpm-lost-response" "$OPENCODE_BIN" serve --hostname 127.0.0.1 --port "$SERVER_PORT" \
  > "$RUN/out/server.log" 2>&1 &
SERVER_PID=$!
for _ in $(seq 1 40); do grep -q listening "$RUN/out/server.log" && break; sleep 1; done
SERVER_PW="$(awk '/server password/{print $3}' "$RUN/out/server.log" | tail -n 1)"
test -n "$SERVER_PW" || { echo "server did not start"; exit 2; }

"$MPM_REAL" init > "$RUN/out/init.log" 2>&1 || true
"$MPM_REAL" call mpm_memory --payload '{"action":"save","params":{"fact":"transport-loss warm-up","collection":"memories","tags":["readiness-001a"]}}' >/dev/null 2>&1
sleep 3
"$MPM_REAL" call mpm_memory --payload "$(python3 - "$MARKER" <<'PY'
import json, sys
print(json.dumps({"action": "save", "params": {
    "fact": sys.argv[1] + " transport-loss witness",
    "collection": "memories", "tags": ["readiness-001a"]}}))
PY
)" > /dev/null 2>&1
sleep 1
"$MPM_REAL" call mpm_handoff --payload "{\"action\":\"write\",\"params\":{\"summary\":\"${HANDOFF_SUMMARY}\",\"commitments\":[\"recoverable after transport loss\"],\"open_questions\":[]}}" \
  > "$RUN/out/handoff.json" 2> "$RUN/out/handoff.err"
HANDOFF_BEFORE=$(sqlite3 "$MPM_DB_PATH" "SELECT count(*) FROM session_handoffs WHERE read_by='wake-context';" 2>/dev/null || echo 0)

turn() {
  OPENCODE_SERVER_PASSWORD="$SERVER_PW" timeout 240 "$OPENCODE_BIN" run \
    --server "http://127.0.0.1:${SERVER_PORT}" --session ses_${LABEL}_tl \
    -m recorder/recorder-model --auto "$1" > "$RUN/out/$2.stdout" 2> "$RUN/out/$2.stderr"
  echo "$2 rc=$?"
}
turn "TL_TURN_ONE. Reply exactly: E2E_DONE" tl-turn1
turn "TL_TURN_TWO. Reply exactly: E2E_DONE" tl-turn2

kill "$SERVER_PID" 2>/dev/null || true; wait "$SERVER_PID" 2>/dev/null || true
kill "$REC_PID" 2>/dev/null || true; wait "$REC_PID" 2>/dev/null || true

HANDOFF_AFTER=$(sqlite3 "$MPM_DB_PATH" "SELECT count(*) FROM session_handoffs WHERE read_by='wake-context';" 2>/dev/null || echo 0)
MPM_ROWS=$(sqlite3 "$MPM_DB_PATH" "SELECT count(*) FROM tool_invocations WHERE tool_name='mpm_context' AND action='read_wake_context';" 2>/dev/null || echo 0)
# The durable row must remain recoverable through the EXISTING handoff API.
"$MPM_REAL" call mpm_handoff --payload '{"action":"list","params":{"limit":5}}' \
  > "$RUN/out/handoff-recovery.json" 2> "$RUN/out/handoff-recovery.err"

python3 - "$RUN" "$MARKER" "$HANDOFF_SUMMARY" "$HANDOFF_BEFORE" "$HANDOFF_AFTER" "$MPM_ROWS" <<'PY'
import json, os, sys
run, marker, summary, before, after, rows = sys.argv[1:]
reqs = []
p = os.path.join(run, "out", "requests.jsonl")
if os.path.exists(p):
    for line in open(p, encoding="utf-8"):
        try:
            reqs.append(json.loads(line)["body"])
        except Exception:
            pass

def parts(b, role):
    return [m for m in (b.get("messages") or []) if isinstance(m, dict) and m.get("role") == role]

def text(m):
    c = m.get("content")
    return c if isinstance(c, str) else json.dumps(c, ensure_ascii=False)

def system(b):
    return " ".join(text(m) for m in parts(b, "system"))

def last_user(b):
    us = parts(b, "user")
    return text(us[-1]) if us else ""

agent = [b for b in reqs if not system(b).startswith("You name conversations") and "You MUST summarize the conversation above" not in " ".join(text(m) for m in parts(b, "user"))]
turn1 = [b for b in agent if "TL_TURN_ONE" in last_user(b)]
turn2 = [b for b in agent if "TL_TURN_TWO" in last_user(b)]
retry = turn2[-1] if turn2 else None
recovery = ""
rp = os.path.join(run, "out", "handoff-recovery.json")
if os.path.exists(rp):
    recovery = open(rp, encoding="utf-8").read()

print(f"handoff consumed          : {before} -> {after}")
print(f"read_wake_context rows    : {rows} (1 lost real call + 1 successful retry)")
print(f"turn 1 wake markers       : {[system(b).count(marker) for b in turn1]}")
print(f"turn 2 wake markers       : {[system(b).count(marker) for b in turn2]}")
print(f"retry has dedicated block : {'**Previous Session Handoff**' in system(retry) if retry else None}")
print(f"retry mentions focus      : {'Contextual focus' in system(retry) if retry else None}")
print(f"durable handoff recovered : {summary in recovery}")

ok = (
    (before, after) == ("0", "1")
    and rows == "2"
    and turn1 and all(marker not in system(b) for b in turn1)
    and retry is not None
    and system(retry).count(marker) == 1
    and "**Previous Session Handoff**" not in system(retry)
    and summary in recovery
)
print(f"VERDICT                   : {'PASS' if ok else 'FAIL'}")
sys.exit(0 if ok else 1)
PY
V=$?
echo "--- artifacts: $RUN/out ---"
exit "$V"
