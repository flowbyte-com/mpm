#!/usr/bin/env bash
# wake_continuity_e2e.sh — real-host regression for Agent Readiness 001A.
#
# Drives an actual supported OpenCode host against a DISPOSABLE local
# OpenAI-compatible recording provider. No live model, real credential,
# production context or production database is involved.
#
# The recorder captures the exact outgoing /v1/chat/completions bodies, so
# the witness is the marker inside the MODEL-FACING system message of each
# agent completion — not a hook invocation and not a successful substrate
# fetch.
#
# Coverage:
#   * fresh session, first completion (which makes an actual tool call),
#   * completion after that tool result,
#   * second turn in the same host process,
#   * a SECOND session in the same process and same workspace, with a
#     marker seeded after session 1 retrieved its snapshot (R4),
#   * resumed session after a full host-process restart,
#   * handoff consumption measured from BEFORE host execution (R3).
#
# Usage:
#   wake_continuity_e2e.sh <label> <plugin-dir> [recorder-port] [server-port]
#
# Environment:
#   WAKE_E2E_ROOT         persistent run root (default /tmp/opencode/wake-continuity-e2e)
#   WAKE_E2E_MPM_BINARY   mpm binary under test (default: `mpm` on PATH)
#   WAKE_E2E_SERVER_MPM_BINARY  binary the HOST sees (degradation probes)
#   OPENCODE_BIN          host binary (default: `opencode` on PATH)
#   WAKE_E2E_MODE         text (default), toolcall, compaction, unavailable, minimal
#   WAKE_E2E_MODEL        recorder model id (default recorder-model)
#   WAKE_E2E_PROMPT_EXTRA appended to the long first-turn prompt
#   WAKE_E2E_MINIMAL      skip marker seeding (minimal wake payload)
#
# Every candidate executable invocation is made under this harness's pinned
# disposable MPM_WORKSPACE / MPM_DB_PATH / HOME / XDG_* / TMPDIR.
set -uo pipefail

LABEL="${1:?usage: wake_continuity_e2e.sh <label> <plugin-dir> [recorder-port] [server-port]}"
PLUGIN_DIR="${2:?a plugin directory is required}"
RECORDER_PORT="${3:-8901}"
SERVER_PORT="${4:-8911}"
MODEL="${WAKE_E2E_MODEL:-recorder-model}"
PROMPT_EXTRA="${WAKE_E2E_PROMPT_EXTRA:-}"
MINIMAL="${WAKE_E2E_MINIMAL:-0}"

HERE="$(cd "$(dirname "$0")" && pwd)"
# Bind any emitted delivery evidence to the exact source revision/tree under
# test. A bundle-only run may set these explicitly.
export WAKE_E2E_SOURCE_REVISION="${WAKE_E2E_SOURCE_REVISION:-$(git -C "$HERE/.." rev-parse HEAD 2>/dev/null || true)}"
export WAKE_E2E_SOURCE_TREE="${WAKE_E2E_SOURCE_TREE:-$(git -C "$HERE/.." rev-parse HEAD^{tree} 2>/dev/null || true)}"
ROOT="${WAKE_E2E_ROOT:-/tmp/opencode/wake-continuity-e2e}"
RUN="$ROOT/$LABEL"
MPM_BIN="${WAKE_E2E_MPM_BINARY:-${MPM_BINARY:-$(command -v mpm || true)}}"
SERVER_MPM="${WAKE_E2E_SERVER_MPM_BINARY:-$MPM_BIN}"
OPENCODE_BIN="${OPENCODE_BIN:-$(command -v opencode || true)}"
MODE="${WAKE_E2E_MODE:-text}"
MARKER_ONE="${SEED_MARKER_ONE:-WAKE_${LABEL//[^A-Za-z0-9]/}_ONE_9F1C}"
MARKER_TWO="${SEED_MARKER_TWO:-WAKE_${LABEL//[^A-Za-z0-9]/}_TWO_9F1C}"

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
  OPENCODE_SERVER_PASSWORD="$SERVER_PW" timeout 240 "$OPENCODE_BIN" run \
    --server "http://127.0.0.1:${SERVER_PORT}" --session "$sid" \
    -m "recorder/$MODEL" --auto "$msg" \
    > "$RUN/out/$name.stdout" 2> "$RUN/out/$name.stderr"
  echo "$name rc=$?"
}

save_marker() {
  "$MPM_BIN" call mpm_memory --payload "$(python3 - "$1" <<'PY'
import json, sys
print(json.dumps({"action": "save", "params": {
    "fact": sys.argv[1] + " unique wake continuity witness",
    "collection": "memories", "tags": ["readiness-001a"]}}))
PY
  )" > /dev/null 2>&1
}

count_handoff() {
  sqlite3 "$MPM_DB_PATH" "SELECT count(*) FROM session_handoffs WHERE read_by='wake-context';" 2>/dev/null || echo 0
}

# --- disposable substrate snapshot ----------------------------------------
"$MPM_BIN" init > "$RUN/out/init.log" 2>&1 || true
# First substrate open lazily seeds the five default directives. Warm up so
# they age, otherwise recentMemories() (one-second resolution, LIMIT 5) can
# hide the markers.
"$MPM_BIN" call mpm_memory --payload '{"action":"save","params":{"fact":"harness warm-up (not a witness)","collection":"memories","tags":["readiness-001a"]}}' \
  > "$RUN/out/warmup.json" 2> "$RUN/out/warmup.err"
sleep 3
if [ "$MINIMAL" != "1" ]; then
  save_marker "$MARKER_ONE"
fi
sleep 1
# The precheck is SEPARATE from host execution. It validates that the
# disposable workspace can produce a system-prompt envelope; its fetch is
# reported separately and must not be counted as a host session read.
"$MPM_BIN" call mpm_context --payload '{"action":"read_wake_context","params":{"format":"system-prompt"}}' \
  > "$RUN/out/wake-envelope-precheck.json" 2> "$RUN/out/wake-envelope-precheck.err"
if [ "$MINIMAL" != "1" ]; then
  grep -q "$MARKER_ONE" "$RUN/out/wake-envelope-precheck.json" || {
    echo "PRECONDITION FAILED: disposable wake envelope lacks $MARKER_ONE" >&2
    exit 2
  }
fi
PRECHECK_FETCHES=$(sqlite3 "$MPM_DB_PATH" "SELECT count(*) FROM tool_invocations WHERE tool_name='mpm_context' AND action='read_wake_context';" 2>/dev/null || echo 0)
# R3: seed the unread handoff AFTER the precheck so the precheck cannot
# consume it. The host's first successful retrieval is then the only event
# that can mark it read_by='wake-context'.
"$MPM_BIN" call mpm_handoff --payload '{"action":"write","params":{"summary":"disposable wake continuity handoff","commitments":["preserve handoff consumption semantics"],"open_questions":[]}}' \
  > "$RUN/out/handoff.json" 2> "$RUN/out/handoff.err"
HANDOFF_BEFORE=$(count_handoff)

start_server first
S1="ses_${LABEL}_one"
S2="ses_${LABEL}_two"

turn "$S1" "S1_TURN_ONE. Reply exactly: E2E_DONE. ${PROMPT_EXTRA}" s1-turn1

# R4: marker TWO is created AFTER S1 cached its snapshot, inside the same
# workspace and the same host process. S1 must keep its older snapshot; S2
# must retrieve a newer one containing both markers.
if [ "$MINIMAL" != "1" ]; then
  sleep 1
  save_marker "$MARKER_TWO"
  sleep 1
fi

turn "$S2" "S2_TURN_ONE. Reply exactly: E2E_DONE" s2-turn1
turn "$S1" "S1_TURN_TWO. Reply exactly: E2E_DONE" s1-turn2
turn "$S2" "S2_TURN_TWO. Reply exactly: E2E_DONE" s2-turn2

# --- full host-process restart: same session, fresh cache -------------------
kill "$SERVER_PID" 2>/dev/null || true
wait "$SERVER_PID" 2>/dev/null || true
sleep 2
start_server second
turn "$S1" "S1_RESUME. Reply exactly: E2E_DONE" s1-resumed

kill "$SERVER_PID" 2>/dev/null || true
wait "$SERVER_PID" 2>/dev/null || true
kill "$REC_PID" 2>/dev/null || true
wait "$REC_PID" 2>/dev/null || true

HANDOFF_AFTER=$(count_handoff)
FETCHES_TOTAL=$(sqlite3 "$MPM_DB_PATH" "SELECT count(*) FROM tool_invocations WHERE tool_name='mpm_context' AND action='read_wake_context';" 2>/dev/null || echo 0)
FETCHES_HOST=$(sqlite3 "$MPM_DB_PATH" "SELECT count(*) FROM tool_invocations WHERE tool_name='mpm_context' AND action='read_wake_context' AND framework_session_id LIKE 'ses_%';" 2>/dev/null || echo 0)

python3 - "$RUN" "$MARKER_ONE" "$MARKER_TWO" "$MODE" "$HANDOFF_BEFORE" "$HANDOFF_AFTER" "$FETCHES_TOTAL" "$FETCHES_HOST" "$PRECHECK_FETCHES" "$PLUGIN_DIR" "$S1" "$S2" <<'PY'
import hashlib, json, os, sys
from datetime import datetime, timezone
run, m1, m2, mode, before, after, total, host, precheck, plugin_dir, primary_session, second_session = sys.argv[1:]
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

def system(b):
    return " ".join(text(m) for m in parts(b, "system"))

def user(b):
    return " ".join(text(m) for m in parts(b, "user"))

def last_user(b):
    us = parts(b, "user")
    return text(us[-1]) if us else ""

title, compaction_request, agent = [], [], []
for b in reqs:
    s = system(b)
    u = user(b)
    if s.startswith("You name conversations"):
        title.append(b)
    elif "You MUST summarize the conversation above" in u:
        # The host's own summariser turn: auxiliary, not an agent completion.
        compaction_request.append(b)
    else:
        agent.append(b)

# Turn phrases are the classification witness (the provider body carries no
# session id). Each agent completion should contain exactly one phrase.
groups = {
    "s1t1": "S1_TURN_ONE",
    "s2t1": "S2_TURN_ONE",
    "s1t2": "S1_TURN_TWO",
    "s2t2": "S2_TURN_TWO",
    "s1resume": "S1_RESUME",
}
observed = {}
unknown = []
for b in agent:
    u = last_user(b)
    hits = [k for k, v in groups.items() if v in u]
    if len(hits) != 1:
        unknown.append((hits, u[:120]))
        continue
    observed.setdefault(hits[0], []).append(b)

print(f"label                     : {os.path.basename(run)}")
print(f"markers                   : {m1} | {m2}")
print(f"recorder mode             : {mode}")
print(f"requests captured         : {len(reqs)} (agent {len(agent)}, titles {len(title)}, compaction-summary {len(compaction_request)})")
print(f"wake fetches              : total={total} host-session={host} precheck={precheck}")
print(f"handoff wake-consumed     : {before} -> {after} (measured before host execution)")
for k in groups:
    bs = observed.get(k, [])
    counts = [(system(b).count(m1), system(b).count(m2)) for b in bs]
    print(f"  {k:9s}: requests={len(bs)} marker_counts={counts}")

def ok_normal():
    if mode == "compaction":
        # Compaction replaces the first-turn user text with a checkpoint, so
        # phrase grouping cannot see s1t1/s2t1. The harness controls the
        # sequence; assert it positionally and require real checkpoints.
        if len(agent) < 5:
            return False
        expect_seq = [(1, 0), (1, 1), (1, 0), (1, 1), (1, 1)]
        counts = [(system(b).count(m1), system(b).count(m2)) for b in agent]
        if counts[:5] != expect_seq:
            return False
        if not any("<conversation-checkpoint>" in user(b) for b in agent):
            return False
        return (before, after) == ("0", "1") and host == "3"
    if unknown or len(agent) < 5:
        return False
    expect = {"s1t1": (1, 0), "s2t1": (1, 1), "s1t2": (1, 0), "s2t2": (1, 1), "s1resume": (1, 1)}
    for k, (c1, c2) in expect.items():
        bs = observed.get(k, [])
        if not bs:
            return False
        for b in bs:
            if (system(b).count(m1), system(b).count(m2)) != (c1, c2):
                return False
    # R3: the host's first successful retrieval is the only consumption.
    if (before, after) != ("0", "1"):
        return False
    # R4: exactly three host session reads: S1 process 1, S2 process 1,
    # S1 after restart. Later turns deliver from cache.
    if host != "3":
        return False
    # The first snapshot really carried the dedicated handoff block.
    first = observed["s1t1"][0]
    if "Previous Session Handoff" not in system(first) or "disposable wake continuity handoff" not in system(first):
        return False
    return True

if mode in ("unavailable", "minimal"):
    ok = len(agent) > 0 and all(m1 not in system(b) and m2 not in system(b) for b in agent)
else:
    ok = ok_normal()
verdict = "PASS" if ok else "FAIL"
print(f"VERDICT                   : {verdict}")
capture = os.path.join(run, "out", "requests.jsonl")
plugin_prov = os.path.join(plugin_dir, "dist", "mpm-build-provenance.json")
source_rev = os.environ.get("WAKE_E2E_SOURCE_REVISION", "")
if not source_rev and os.path.isfile(plugin_prov):
    try:
        source_rev = json.load(open(plugin_prov)).get("source_commit", "")
    except Exception:
        source_rev = ""
source_tree = os.environ.get("WAKE_E2E_SOURCE_TREE", "")
capture_digest = hashlib.sha256(open(capture, "rb").read()).hexdigest() if os.path.isfile(capture) else ""
run_metadata = os.path.join(run, "out", "run-metadata.json")
metadata = {
    "format": "mpm-wake-delivery-run/v1",
    "source_revision": source_rev,
    "source_tree": source_tree,
    "plugin": os.path.abspath(plugin_dir),
    "workspace": os.path.abspath(run),
    "run": os.path.basename(run),
    "session_id": primary_session,
    "sessions": [primary_session, second_session],
    "expected_marker": m1,
    "capture": capture,
    "capture_sha256": capture_digest,
}
with open(run_metadata, "w", encoding="utf-8") as f:
    json.dump(metadata, f, indent=2, sort_keys=True)
metadata_digest = hashlib.sha256(open(run_metadata, "rb").read()).hexdigest()
summary = {
    "format": "mpm-wake-delivery-evidence/v1",
    "verdict": verdict,
    "source_revision": source_rev,
    "source_tree": source_tree,
    "plugin": os.path.abspath(plugin_dir),
    "workspace": os.path.abspath(run),
    "run": os.path.basename(run),
    "session_id": primary_session,
    "verified_at": datetime.now(timezone.utc).isoformat(),
    "expected_marker": m1,
    "applicable_completions": len(agent),
    "delivered_completions": sum(1 for b in agent if system(b).count(m1) == 1),
    "marker_counts": [system(b).count(m1) for b in agent],
    "host_fetches": int(host),
    "precheck_fetches": int(precheck),
    "capture": capture,
    "capture_sha256": capture_digest,
    "run_metadata": run_metadata,
    "run_metadata_sha256": metadata_digest,
    "checks": {"title_requests": len(title), "compaction_summary_requests": len(compaction_request),
               "unknown_phrase_requests": len(unknown), "handoff_consumed_once": (before, after) == ("0", "1")},
}
with open(os.path.join(run, "out", "delivery-evidence.json"), "w", encoding="utf-8") as f:
    json.dump(summary, f, indent=2)
sys.exit(0 if ok else 1)
PY
V=$?
echo "--- artifacts: $RUN/out ---"
exit "$V"
