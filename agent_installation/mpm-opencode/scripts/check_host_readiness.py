#!/usr/bin/env python3
"""check_host_readiness.py — read-only post-install host readiness inspector.

Installed location: <active-release>/agent_installation/mpm-opencode/scripts/
Source location:    agent_installation/mpm-opencode/scripts/

Conditions (reported independently):
  A release_integrity       active release pointer, RELEASE.json and release-owned manifest
  B plugin_registration     configured plugin resolves inside the active release
  C host_plugin_loaded      LAST relevant plugin-load event, bound to run and activation
  D fresh_session_wake      current-session wake result relative to the ACTUAL switch
  E model_facing_delivery   validated summary emitted by the isolated wake harness

Statuses: VERIFIED / FAILED / UNVERIFIED. Exit 0 only when all required
conditions are VERIFIED; 1 on any FAILED; 2 when no failure but evidence is
pending. No host restart, session allocation, handoff consumption, domain
write, database creation, config edit or external model request is performed.
"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import sqlite3
import sys
from datetime import datetime, timezone
from pathlib import Path

# The checker lives inside a versioned, immutable release. Importing a
# sibling module must not drop a __pycache__ into that release: the
# release's own validator treats any undeclared file as tampering.
sys.dont_write_bytecode = True

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE))
ADAPTER = HERE.parent
MANIFEST_REL = Path("agent_installation") / "runtime_payloads.json"
CHECKER_REL = Path("scripts") / "check_host_readiness.py"

VERIFIED, FAILED, UNVERIFIED = "VERIFIED", "FAILED", "UNVERIFIED"
EVIDENCE_FORMAT = "mpm-wake-delivery-evidence/v1"


def cond(name: str, status: str, evidence: str, remediation: str = "") -> dict:
    return {"name": name, "status": status, "evidence": evidence, "remediation": remediation}


def parse_jsonc(path: Path):
    if not path.is_file():
        return None, f"config not found: {path}"
    try:
        import jsonc_config  # type: ignore
        return jsonc_config.parse(path.read_text(encoding="utf-8")), None
    except Exception as exc:
        return None, f"config parse failed: {exc}"


def release_from(workspace: Path):
    """Resolve the CURRENT pointer through the supported versioned layout."""
    pointer = workspace / "current"
    if not pointer.exists() and not pointer.is_symlink():
        return None, None, "missing active release pointer"
    if not pointer.is_symlink():
        return None, None, f"active release pointer is not a symlink: {pointer}"
    target = pointer.resolve()
    if not target.is_dir():
        return None, None, f"broken active release pointer: {pointer} -> {target}"
    rev = target.name
    if rev == "releases" or "releases" not in target.parts:
        return None, None, f"pointer target is not under releases/: {target}"
    return rev, target, None


def installed_manifest_entries(target: Path):
    manifest = target / MANIFEST_REL
    if not manifest.is_file():
        return None, f"release manifest missing: {manifest}"
    try:
        doc = json.loads(manifest.read_text(encoding="utf-8"))
    except Exception as exc:
        return None, f"release manifest malformed: {exc}"
    payloads = doc.get("payloads")
    if not isinstance(payloads, list) or not payloads:
        return None, "release manifest has no payloads"
    entry = next((p for p in payloads if isinstance(p, dict) and p.get("adapter") == "mpm-opencode"), None)
    if entry is None or not isinstance(entry.get("files"), list):
        return None, "release manifest has no mpm-opencode file list"
    return (manifest, entry), None


def check_release(workspace: Path) -> dict:
    rev, target, err = release_from(workspace)
    if err:
        return cond("A_release_integrity", FAILED, err, "Run the canonical install/update procedure.")
    info = target / "RELEASE.json"
    try:
        release = json.loads(info.read_text(encoding="utf-8"))
    except Exception as exc:
        return cond("A_release_integrity", FAILED, f"RELEASE.json unreadable: {exc}", "Reinstall the release.")
    commit = release.get("commit")
    if not isinstance(commit, str) or not commit:
        return cond("A_release_integrity", FAILED,
                    f"RELEASE.json has no commit (release label {rev!r})",
                    "Reinstall the release; do not edit RELEASE.json.")
    parsed, err = installed_manifest_entries(target)
    if err:
        return cond("A_release_integrity", FAILED, err, "Reinstall the release.")
    manifest, entry = parsed
    files = entry["files"]
    if not all(isinstance(f, str) and f for f in files):
        return cond("A_release_integrity", FAILED, "release manifest file list has invalid entries", "Reinstall the release.")
    if str(CHECKER_REL.as_posix()) not in files:
        return cond("A_release_integrity", FAILED, "release manifest does not ship the readiness checker", "Reinstall a release that includes the checker.")
    base = target / "agent_installation" / "mpm-opencode"
    missing = [f for f in files if not (base / f).is_file()]
    empty = [f for f in files if (base / f).is_file() and (base / f).stat().st_size == 0]
    if missing or empty:
        return cond("A_release_integrity", FAILED,
                    f"missing_payload={missing} empty_payload={empty}",
                    "Reinstall the release; do not repair payload files manually.")
    return cond("A_release_integrity", VERIFIED,
                f"release={rev} commit={commit} manifest={manifest} files={len(files)}")


def check_registration(workspace: Path, config_path: Path, target: Path | None) -> dict:
    if target is None:
        return cond("B_plugin_registration", FAILED, "no active release", "Install a release first.")
    cfg, err = parse_jsonc(config_path)
    if err:
        return cond("B_plugin_registration", UNVERIFIED, err, "Point --config at the active OpenCode config.")
    entries = cfg.get("plugins") or cfg.get("plugin") or [] if isinstance(cfg, dict) else []
    mpm = [e for e in entries if isinstance(e, str) and "mpm-opencode" in e]
    if not mpm:
        return cond("B_plugin_registration", FAILED, "no MPM plugin registration", "Run the adapter installer.")
    if len(mpm) != 1:
        return cond("B_plugin_registration", FAILED, f"duplicate MPM registrations: {mpm}", "Remove duplicate MPM plugin entries.")
    raw = mpm[0]
    path = Path(raw[7:] if raw.startswith("file://") else raw).resolve()
    expected = (target / "agent_installation" / "mpm-opencode").resolve()
    if path != expected:
        return cond("B_plugin_registration", FAILED, f"resolves to {path}, expected {expected}", "Refresh the registration.")
    if not (path / "server.js").is_file() or not (path / "dist" / "index.v2.js").is_file():
        return cond("B_plugin_registration", FAILED, f"entrypoint missing under {path}", "Rebuild/reinstall the plugin payload.")
    return cond("B_plugin_registration", VERIFIED, f"single registration resolves into active release: {path}")


def parse_log(path: Path | None, target: Path | None):
    """Return the LAST MPM plugin-load event from an OpenCode host log.

    The host log is append-only across host runs, so one old line proving
    the plugin once loaded says nothing about the current run. Only
    mpm-opencode load events are considered (other plugins loading later
    are not evidence about MPM), and the newest such event wins.
    """
    if path is None or not path.is_file():
        return None, "no host log supplied"
    events = []
    for line in path.read_text(encoding="utf-8", errors="replace").splitlines():
        if 'msg="loading plugin"' not in line and "loading plugin" not in line:
            continue
        if "mpm-opencode" not in line:
            continue
        ts = re.search(r"timestamp=([^ ]+)", line)
        run = re.search(r"\brun=([^ ]+)", line)
        entry = re.search(r"entrypoint=(file://)?([^ ]+)", line)
        events.append({
            "timestamp": ts.group(1) if ts else "",
            "run": run.group(1) if run else "",
            "entrypoint": (entry.group(2) if entry else "").removeprefix("file://"),
            "line": line.strip()[:300],
        })
    if not events:
        return None, "no mpm-opencode plugin-load event in supplied log"
    events = [e for e in events if e["timestamp"]]
    if not events:
        return None, "mpm-opencode plugin-load events carry no usable timestamp"
    events.sort(key=lambda e: e["timestamp"])
    return events[-1], None


def check_loaded(log_path: Path | None, target: Path | None, activation_s: int, run: str | None) -> dict:
    event, reason = parse_log(log_path, target)
    if event is None:
        return cond("C_host_plugin_loaded", UNVERIFIED, reason,
                    "Restart the host and supply its current log, or check manually.")
    expected = str((target / "agent_installation" / "mpm-opencode").resolve()) if target else ""
    if run and event["run"] and event["run"] != run:
        return cond("C_host_plugin_loaded", UNVERIFIED,
                    f"latest load event belongs to run {event['run']}, requested {run}",
                    "Supply the log of the current host run.")
    try:
        ts = datetime.fromisoformat(event["timestamp"].replace("Z", "+00:00")).timestamp()
    except Exception:
        return cond("C_host_plugin_loaded", UNVERIFIED, f"unparseable load timestamp: {event['timestamp']}", "Inspect the host log manually.")
    if activation_s <= 0:
        return cond("C_host_plugin_loaded", UNVERIFIED, "activation time unavailable", "Inspect the release switch manually.")
    if ts < activation_s:
        return cond("C_host_plugin_loaded", UNVERIFIED,
                    f"latest load predates activation ({event['timestamp']} < {activation_s})",
                    "Restart the host after the release switch.")
    if expected and expected not in event["entrypoint"]:
        return cond("C_host_plugin_loaded", FAILED,
                    f"latest plugin-load event is stale: {event['line']}",
                    "Fully restart the host; a current-looking earlier event does not establish readiness.")
    return cond("C_host_plugin_loaded", VERIFIED, f"latest load event: {event['line']}")


def check_wake(db_path: Path, session_id: str | None, activation_s: int) -> dict:
    if not session_id:
        return cond("D_fresh_session_wake", UNVERIFIED, "no current host session id supplied", "Supply --session-id from the current host session.")
    if not db_path.is_file():
        return cond("D_fresh_session_wake", UNVERIFIED, f"database not present: {db_path} (not created by this check)", "Use an existing workspace.")
    try:
        con = sqlite3.connect(f"file:{db_path}?mode=ro", uri=True)
        row = con.execute(
            "SELECT started_at, result_status FROM tool_invocations "
            "WHERE tool_name='mpm_context' AND action='read_wake_context' "
            "AND framework_session_id=? ORDER BY started_at DESC, rowid DESC LIMIT 1",
            (session_id,),
        ).fetchone()
        con.close()
    except Exception as exc:
        return cond("D_fresh_session_wake", UNVERIFIED, f"read-only query failed: {exc}", "Inspect invocation records manually.")
    if not row:
        return cond("D_fresh_session_wake", UNVERIFIED, f"no wake row for current session {session_id}", "Start a fresh host session after the switch.")
    started, status = int(row[0]), row[1]
    if started < activation_s:
        return cond("D_fresh_session_wake", UNVERIFIED,
                    f"only wake row for {session_id} predates activation ({started} < {activation_s})",
                    "Historical or pre-switch wakes do not establish freshness.")
    if status != "success":
        return cond("D_fresh_session_wake", FAILED,
                    f"latest current-session wake failed: status={status} started_at={started}",
                    "Investigate the failed retrieval; a later success is required for readiness.")
    return cond("D_fresh_session_wake", VERIFIED, f"successful wake in session {session_id} at {started}")


def check_delivery(path: Path | None, rev: str | None, target: Path | None, max_age_hours: int) -> dict:
    if path is None or not path.is_file():
        return cond("E_model_facing_delivery", UNVERIFIED,
                    "no delivery evidence; run measure/wake_continuity_e2e.sh at the exact revision",
                    "Produce and pass the harness summary JSON.")
    try:
        data = json.loads(path.read_text(encoding="utf-8"))
    except Exception as exc:
        return cond("E_model_facing_delivery", FAILED, f"delivery evidence malformed: {exc}", "Re-run the harness.")
    if not isinstance(data, dict):
        return cond("E_model_facing_delivery", FAILED, "delivery evidence must be a JSON object", "Re-run the harness.")
    if data.get("format") != EVIDENCE_FORMAT:
        return cond("E_model_facing_delivery", FAILED, f"unsupported evidence format: {data.get('format')!r}", "Re-run the current harness.")
    if data.get("verdict") != "PASS":
        return cond("E_model_facing_delivery", FAILED, f"harness verdict={data.get('verdict')!r}", "Re-run the harness against the exact revision.")
    required_strings = ("source_revision", "plugin", "workspace", "run", "session_id", "expected_marker", "capture", "capture_sha256", "verified_at")
    for key in required_strings:
        if not isinstance(data.get(key), str) or not data[key]:
            return cond("E_model_facing_delivery", FAILED, f"evidence field {key} missing or not a string", "Re-run the harness.")
    if "source_tree" in data and not isinstance(data["source_tree"], str):
        return cond("E_model_facing_delivery", FAILED, "evidence field source_tree is not a string", "Re-run the harness.")
    if data.get("source_revision") != rev:
        return cond("E_model_facing_delivery", FAILED,
                    f"evidence revision {data.get('source_revision')} != active {rev}", "Re-run at the active release revision.")
    plugin = Path(data["plugin"]).resolve()
    expected_plugin = (target / "agent_installation" / "mpm-opencode").resolve() if target else None
    if expected_plugin is not None and plugin != expected_plugin:
        return cond("E_model_facing_delivery", FAILED, f"evidence plugin {plugin} != active {expected_plugin}", "Re-run against the active plugin.")
    applicable, delivered = data.get("applicable_completions"), data.get("delivered_completions")
    counts = data.get("marker_counts")
    if (not isinstance(applicable, int) or applicable <= 0 or
            delivered != applicable or not isinstance(counts, list) or
            len(counts) != applicable or any(c != 1 for c in counts)):
        return cond("E_model_facing_delivery", FAILED,
                    f"inconsistent completion evidence: applicable={applicable} delivered={delivered} counts={counts}",
                    "Re-run the harness.")
    try:
        when = datetime.fromisoformat(data["verified_at"].replace("Z", "+00:00"))
        age_hours = (datetime.now(timezone.utc) - when).total_seconds() / 3600
        if age_hours < -1 or age_hours > max_age_hours:
            return cond("E_model_facing_delivery", FAILED, f"evidence age {age_hours:.1f}h outside 0..{max_age_hours}h", "Re-run the harness.")
    except Exception:
        return cond("E_model_facing_delivery", FAILED, "invalid verified_at timestamp", "Re-run the harness.")
    capture = Path(data["capture"])
    if not capture.is_file():
        return cond("E_model_facing_delivery", FAILED,
                    f"capture file is missing: {capture}", "Re-run the harness and keep its output directory.")
    digest = hashlib.sha256(capture.read_bytes()).hexdigest()
    if digest != data["capture_sha256"]:
        return cond("E_model_facing_delivery", FAILED, "capture checksum mismatch", "Re-run the harness.")
    return cond("E_model_facing_delivery", VERIFIED,
                f"isolated exact-revision delivery evidence: marker {data['expected_marker']}, "
                f"{delivered}/{applicable} completions, run {data['run']} "
                "(capability of the isolated harness; not proof about an installed host)")


def main(argv=None) -> int:
    default_root = os.environ.get("MPM_WORKSPACE", str(Path.home() / ".mpm"))
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--workspace", default=default_root)
    ap.add_argument("--config", default=str(Path(os.environ.get("XDG_CONFIG_HOME", Path.home() / ".config")) / "opencode" / "opencode.jsonc"))
    ap.add_argument("--host-log", default=os.environ.get("OPENCODE_HOST_LOG"))
    ap.add_argument("--session-id", default=os.environ.get("OPENCODE_SESSION_ID"))
    ap.add_argument("--run", default=os.environ.get("OPENCODE_RUN_ID"))
    ap.add_argument("--delivery-evidence")
    ap.add_argument("--max-evidence-age-hours", type=int, default=72)
    ap.add_argument("--json", action="store_true")
    args = ap.parse_args(argv)

    workspace = Path(args.workspace)
    rev, target, _ = release_from(workspace)
    # A release directory may be labelled (e.g. a tag) independently of
    # the commit it was built from. Evidence binds to the COMMIT.
    active_commit = ""
    if target is not None:
        try:
            active_commit = str(json.loads((target / "RELEASE.json").read_text(encoding="utf-8")).get("commit") or "")
        except Exception:
            active_commit = ""
    activation_s = 0
    if (workspace / "current").is_symlink():
        try:
            activation_s = int((workspace / "current").lstat().st_mtime)
        except OSError:
            activation_s = 0

    checks = [
        check_release(workspace),
        check_registration(workspace, Path(args.config), target),
        check_loaded(Path(args.host_log) if args.host_log else None, target, activation_s, args.run),
        check_wake(workspace / "src" / "db" / "mpm.db", args.session_id, activation_s),
        check_delivery(Path(args.delivery_evidence) if args.delivery_evidence else None,
                       active_commit or rev, target, max(0, args.max_evidence_age_hours)),
    ]
    failed = any(c["status"] == FAILED for c in checks)
    unverified = any(c["status"] == UNVERIFIED for c in checks)
    overall = "FAILED" if failed else ("PENDING" if unverified else "VERIFIED")
    exit_code = 1 if failed else (2 if unverified else 0)
    result = {
        "overall": overall,
        "exit_code": exit_code,
        "active_release": rev,
        "active_commit": active_commit,
        "activation_unix": activation_s,
        "evidence_scope": "installed-host inspection; E is isolated exact-revision capability when supplied",
        "conditions": checks,
        "note": "Installation or process presence alone does not establish host readiness.",
        "generated_at": datetime.now(timezone.utc).isoformat(),
    }
    if args.json:
        print(json.dumps(result, indent=2))
    else:
        print(f"host readiness: {overall} (exit {exit_code})")
        for c in checks:
            print(f"  [{c['status']:11s}] {c['name']}: {c['evidence']}")
            if c["remediation"]:
                print(f"               -> {c['remediation']}")
    return exit_code


if __name__ == "__main__":
    raise SystemExit(main())
