#!/usr/bin/env bash
# wake_continuity_e2e.sh — real-host regression for Agent Readiness 001 / F1.
#
# Drives an actual supported OpenCode host against a DISPOSABLE local
# OpenAI-compatible recording provider. No live model, real credential,
# production context or production database is involved.
#
# The recorder captures the exact outgoing /v1/chat/completions bodies, so
# the witness is the marker inside the MODEL-FACING system message of each
# agent completion — not a hook invocation and not a successful substrate
# fetch. The harness runs:
#
#   * a fresh session, first completion (which makes an actual tool call),
#   * the following completion after that tool result,
#   * a second conversational turn in the same host process,
#   * an independent second session,
#   * a resumed session after a full host-process restart,
#
# and (when WAKE_E2E_MPM_BINARY points at a missing binary) degradation.
#
# Usage:
#   wake_continuity_e2e.sh <label> <plugin-dir> [recorder-port] [server-port]
#
# Environment:
#   WAKE_E2E_ROOT         persistent run root (default /tmp/opencode/wake-continuity-e2e)
#   WAKE_E2E_MPM_BINARY   mpm binary under test (default: `mpm` on PATH)
#   OPENCODE_BIN          host binary (default: `opencode` on PATH)
#   WAKE_E2E_MODE         text (default) or toolcall
#   SEED_MARKER           override the unique wake marker
#
# Every candidate executable invocation is made under this harness's pinned
# disposable MPM_WORKSPACE / MPM_DB_PATH / HOME / XDG_* / TMPDIR.
set -uo pipefail

LABEL="${1:?usage: wake_continuity_e2e.sh <label> <plugin-dir> [recorder-port] [server-port]}"
PLUGIN_DIR="${2:?a plugin directory is required}"
RECORDER_PORT="${3:-8901}"
MODEL="${WAKE_E2E_MODEL:-recorder-model}"
PROMPT="${WAKE_E2E_PROMPT:-Wake continuity turn one. Reply exactly: E2E_DONE}"
SERVER_PORT="${4:-8911}"

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="${WAKE_E2E_ROOT:-/tmp/opencode/wake-continuity-e2e}"
RUN="$ROOT/$LABEL"
MPM_BIN="${WAKE_E2E_MPM_BINARY:-${MPM_BINARY:-$(command -v mpm || true)}}"
SERVER_MPM="${WAKE_E2E_SERVER_MPM_BINARY:-$MPM_BIN}"
OPENCODE_BIN="${OPENCODE_BIN:-$(command -v opencode || true)}"
MODE="${WAKE_E2E_MODE:-text}"
MINIMAL="${WAKE_E2E_MINIMAL:-0}"
MARKER="${SEED_MARKER:-WAKE_${LABEL//[^A-Za-z0-9]/}_9F1C}"

rm -rf "$RUN"
mkdir -p "$RUN"/{home,config/opencode,data,state,cache,scratch,out}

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
export MPM_BINARY="$MPM_BIN"
export RECORDER_API_KEY="synthetic-key-not-a-secret"
export RECORDER_MODE="$MODE"

cat > "$OPENCODE_CONFIG_DIR/opencode.jsonc" <<EOF
{
  "\$schema": "https://opencode.ai/config.json",
  "providers": {
    "recorder": {
      "name": "Recorder",
      "env": ["RECORDER_API_KEY"],
      "package": "@opencode/ai/providers/openai-compatible",
      "settings": { "baseURL": "http://127.0.0.1:${RECORDER_PORT}/v1" },
      "models": {
        "recorder-model": { "name": "Recorder Model", "limit": { "context": 100000, "output": 4096 } },
        "recorder-small": { "name": "Recorder Small", "limit": { "context": 4000, "output": 500 } }
      }
    }
  },
  "plugins": ["file://${PLUGIN_DIR}"]
}
EOF

# --- recording provider (loopback only, synthetic credential) ---------------
RECORDER_LOG="$RUN/out/requests.jsonl" RECORDER_PORT="$RECORDER_PORT" \
  python3 "$HERE/recorder.py" > "$RUN/out/recorder.log" 2>&1 &
REC_PID=$!

start_server() {
  MPM_BINARY="$SERVER_MPM" "$OPENCODE_BIN" serve --hostname 127.0.0.1 --port "$SERVER_PORT" \
    > "$RUN/out/server-$1.log" 2>&1 &
  SERVER_PID=$!
  for _ in $(seq 1 40); do
    grep -q 'listening' "$RUN/out/server-$1.log" && break
    sleep 1
  done
  SERVER_PW="$(awk '/server password/{print $3}' "$RUN/out/server-$1.log" | tail -n 1)"
  test -n "$SERVER_PW" || { echo "server did not start"; exit 2; }
}

turn() {
  local sid="$1" msg="$2" name="$3"
  OPENCODE_SERVER_PASSWORD="$SERVER_PW" timeout 180 "$OPENCODE_BIN" run \
    --server "http://127.0.0.1:${SERVER_PORT}" --session "$sid" \
    -m "recorder/$MODEL" --auto "$msg" \
    > "$RUN/out/$name.stdout" 2> "$RUN/out/$name.stderr"
  echo "$name rc=$?"
}

# --- disposable substrate snapshot ----------------------------------------
"$MPM_BIN" init > "$RUN/out/init.log" 2>&1 || true
# First substrate open lazily seeds the five default directives. Do that
# with a harmless warm-up write, then let them age: recentMemories() orders
# at one-second resolution and LIMIT 5 would otherwise hide the marker.
"$MPM_BIN" call mpm_memory --payload '{"action":"save","params":{"fact":"harness warm-up (not a witness)","collection":"memories","tags":["readiness-001a"]}}' \
  > "$RUN/out/warmup.json" 2> "$RUN/out/warmup.err"
sleep 3
if [ "$MINIMAL" != "1" ]; then
  "$MPM_BIN" call mpm_memory --payload "$(python3 - "$MARKER" <<'PY'
import json, sys
print(json.dumps({"action": "save", "params": {
    "fact": sys.argv[1] + " unique wake continuity witness",
    "collection": "memories", "tags": ["readiness-001a"]}}))
PY
  )" > "$RUN/out/seed.json" 2> "$RUN/out/seed.err"
fi
"$MPM_BIN" call mpm_handoff --payload '{"action":"write","params":{"summary":"disposable wake continuity handoff","commitments":["preserve handoff consumption semantics"],"open_questions":[]}}' \
  > "$RUN/out/handoff.json" 2> "$RUN/out/handoff.err"
sleep 1
"$MPM_BIN" call mpm_context --payload '{"action":"read_wake_context","params":{"format":"system-prompt"}}' \
  > "$RUN/out/wake-envelope.json" 2> "$RUN/out/wake-envelope.err"
if [ "$MINIMAL" != "1" ]; then
  grep -q "$MARKER" "$RUN/out/wake-envelope.json" || {
    echo "PRECONDITION FAILED: disposable wake envelope lacks $MARKER" >&2
    exit 2
  }
fi
HANDOFF_BEFORE=$(sqlite3 "$MPM_DB_PATH" "SELECT count(*) FROM session_handoffs WHERE read_by='wake-context';" 2>/dev/null || echo 0)

start_server first
S1="ses_${LABEL}_one"
S2="ses_${LABEL}_two"
turn "$S1" "$PROMPT" s1-turn1
turn "$S1" "Wake continuity turn two. Reply exactly: E2E_DONE" s1-turn2
turn "$S2" "Independent session. Reply exactly: E2E_DONE" s2-turn1

# --- full host-process restart: same session, fresh cache -------------------
kill "$SERVER_PID" 2>/dev/null || true
wait "$SERVER_PID" 2>/dev/null || true
sleep 2
start_server second
turn "$S1" "Resumed after restart. Reply exactly: E2E_DONE" s1-resumed

kill "$SERVER_PID" 2>/dev/null || true
wait "$SERVER_PID" 2>/dev/null || true
kill "$REC_PID" 2>/dev/null || true
wait "$REC_PID" 2>/dev/null || true

HANDOFF_AFTER=$(sqlite3 "$MPM_DB_PATH" "SELECT count(*) FROM session_handoffs WHERE read_by='wake-context';" 2>/dev/null || echo 0)
WAKE_FETCHES=$(sqlite3 "$MPM_DB_PATH" "SELECT count(*) FROM tool_invocations WHERE tool_name='mpm_context' AND action='read_wake_context';" 2>/dev/null || echo 0)

python3 - "$RUN" "$MARKER" "$MODE" "$HANDOFF_BEFORE" "$HANDOFF_AFTER" "$WAKE_FETCHES" <<'PY'
import json, os, sys
run, marker, mode, before, after, fetches = sys.argv[1:]
path = os.path.join(run, "out", "requests.jsonl")
reqs = []
if os.path.exists(path):
    for line in open(path, encoding="utf-8"):
        try:
            reqs.append(json.loads(line)["body"])
        except Exception:
            pass

def parts(b, role):
    return [m for m in (b.get("messages") or []) if isinstance(m, dict) and m.get("role") == role]

def text(m):
    c = m.get("content")
    return c if isinstance(c, str) else json.dumps(c, ensure_ascii=False)

title, compaction_request, agent = [], [], []
for b in reqs:
    s = " ".join(text(m) for m in parts(b, "system"))
    users = " ".join(text(m) for m in parts(b, "user"))
    if s.startswith("You name conversations"):
        title.append(b)
    elif "You MUST summarize the conversation above" in users:
        # The host's own summariser turn: auxiliary, not an agent completion.
        compaction_request.append(b)
    else:
        agent.append(b)

print(f"label                     : {os.path.basename(run)}")
print(f"marker                    : {marker}")
print(f"recorder mode             : {mode}")
print(f"requests captured         : {len(reqs)} (agent completions {len(agent)}, titles {len(title)}, compaction-summary turns {len(compaction_request)})")
print(f"read_wake_context fetches : {fetches}")
print(f"handoff wake-consumed     : {before} -> {after}")
for i, b in enumerate(agent):
    s = " ".join(text(m) for m in parts(b, "system"))
    roles = [m.get("role") for m in (b.get("messages") or []) if isinstance(m, dict)]
    print(f"  agent req {i}: roles={roles} marker_count={s.count(marker)}")

if mode in ("unavailable", "minimal"):
    ok = len(agent) > 0 and all(marker not in " ".join(text(m) for m in parts(b, "system")) for b in agent)
else:
    counts = [" ".join(text(m) for m in parts(b, "system")).count(marker) for b in agent]
    post_compaction = [
        b for b in agent
        if "<conversation-checkpoint>" in " ".join(text(m) for m in parts(b, "user"))
    ]
    ok = (
        len(agent) >= 4
        and all(c == 1 for c in counts)
        and all(marker not in " ".join(text(m) for m in parts(b, "system")) for b in title)
        and int(after) >= 1  # seeded handoff consumed once by the precheck wake
        and int(after) >= int(before)
        and int(fetches) >= 2  # fresh process after restart re-fetches
        and (mode != "compaction" or len(post_compaction) >= 2)
    )
    print(f"post-compaction requests   : {len(post_compaction)}")
print(f"VERDICT                   : {'PASS' if ok else 'FAIL'}")
sys.exit(0 if ok else 1)
PY
V=$?
echo "--- artifacts: $RUN/out ---"
exit "$V"
