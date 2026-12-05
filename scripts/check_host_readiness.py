#!/usr/bin/env python3
"""check_host_readiness.py — read-only post-install host readiness inspector.

This is a narrow companion check, not a second installer. It reports five
independent conditions and deliberately DOES NOT claim full readiness from
an installation, a process list, or a historical wake row.

Conditions:
  A release_integrity       active release pointer + runtime assets
  B plugin_registration     configured plugin resolves inside active release
  C host_plugin_loaded      running host loaded the current plugin (log evidence)
  D fresh_session_wake      current-session successful wake retrieval row
  E model_facing_delivery   wake in outgoing request (isolated harness evidence)

Statuses: VERIFIED / FAILED / UNVERIFIED. Exit: 0 only when all five are
VERIFIED; 1 on any FAILED; 2 when nothing failed but evidence is pending.

The inspector never writes: no host restart, no config edit, no session
allocation/rotation, no handoff consumption, no domain record, no database
creation. SQLite is opened read-only.
"""
from __future__ import annotations

import argparse
import json
import os
import sqlite3
import sys
from datetime import datetime, timezone
from pathlib import Path

HERE = Path(__file__).resolve().parent
REPO_ROOT = HERE.parent
JSONC = REPO_ROOT / "agent_installation" / "mpm-opencode" / "scripts" / "jsonc_config.py"
PAYLOADS = REPO_ROOT / "scripts" / "runtime_payloads.json"

VERIFIED, FAILED, UNVERIFIED = "VERIFIED", "FAILED", "UNVERIFIED"


def load_jsonc(path: Path):
    if not path.is_file():
        return None, f"config not found: {path}"
    sys.path.insert(0, str(JSONC.parent))
    try:
        import jsonc_config  # type: ignore
    except Exception as exc:  # pragma: no cover - dependency guard
        return None, f"jsonc parser unavailable: {exc}"
    try:
        return jsonc_config.parse(path.read_text(encoding="utf-8")), None
    except Exception as exc:
        return None, f"config parse failed: {exc}"


def active_release(workspace: Path):
    pointer = workspace / "current"
    if not pointer.is_symlink():
        return None, None, f"active release pointer missing: {pointer}"
    target = pointer.resolve()
    parts = target.parts
    try:
        idx = len(parts) - 1 - parts[::-1].index("releases")
        rev = parts[idx + 1]
    except (ValueError, IndexError):
        return None, None, f"pointer does not resolve inside releases/: {target}"
    return rev, target, None


def condition(name: str, status: str, evidence: str, remediation: str = "") -> dict:
    return {"name": name, "status": status, "evidence": evidence, "remediation": remediation}


def check_release(workspace: Path) -> dict:
    rev, target, err = active_release(workspace)
    if err:
        return condition("A_release_integrity", FAILED, err, "Run the canonical install/update procedure.")
    manifest = target / "scripts" / "runtime_payloads.json"
    if not manifest.is_file():
        manifest = PAYLOADS
    try:
        payloads = json.loads(manifest.read_text(encoding="utf-8"))["payloads"]
    except Exception as exc:
        return condition("A_release_integrity", UNVERIFIED, f"manifest unreadable: {exc}", "Inspect the release payload manifest.")
    missing = []
    for payload in payloads:
        base = target / "agent_installation" / payload["adapter"]
        for rel in payload["files"]:
            if not (base / rel).is_file():
                missing.append(str(base / rel))
    release_json = target / "RELEASE.json"
    if missing or not release_json.is_file():
        return condition("A_release_integrity", FAILED,
                         f"rev={rev} missing_payload_files={missing} RELEASE.json={release_json.is_file()}",
                         "Reinstall the release; do not edit runtime assets.")
    return condition("A_release_integrity", VERIFIED, f"rev={rev} target={target} payload_files={sum(len(p['files']) for p in payloads)}")


def check_registration(workspace: Path, config_path: Path, release_target: Path) -> dict:
    cfg, err = load_jsonc(config_path)
    if err:
        return condition("B_plugin_registration", UNVERIFIED, err, "Point --config at the active OpenCode config.")
    entries = cfg.get("plugins") or cfg.get("plugin") or [] if isinstance(cfg, dict) else []
    mpm = [e for e in entries if isinstance(e, str) and "mpm-opencode" in e]
    if not mpm:
        return condition("B_plugin_registration", FAILED, "no MPM plugin registration", "Run the adapter installer to register the plugin.")
    if len(mpm) != 1:
        return condition("B_plugin_registration", FAILED, f"duplicate registrations: {mpm}", "Remove duplicate MPM plugin entries.")
    raw = mpm[0]
    path = Path(raw[7:] if raw.startswith("file://") else raw)
    resolved = path.resolve()
    expected = (release_target / "agent_installation" / "mpm-opencode").resolve()
    if resolved != expected:
        return condition("B_plugin_registration", FAILED,
                         f"registration resolves to {resolved}, expected {expected}",
                         "Refresh the registration; a configured path alone is not proof of a loaded plugin.")
    entrypoints = [resolved / "server.js", resolved / "dist" / "index.v2.js"]
    if not any(p.is_file() for p in entrypoints):
        return condition("B_plugin_registration", FAILED, f"entrypoint missing under {resolved}", "Rebuild/reinstall the plugin payload.")
    return condition("B_plugin_registration", VERIFIED, f"single registration resolves into active release: {resolved}")


def check_loaded(host_log: Path | None, release_target: Path, activation_ns: int) -> dict:
    if host_log is None or not host_log.is_file():
        return condition("C_host_plugin_loaded", UNVERIFIED,
                         "no host log supplied; a config path or running process does not establish plugin load",
                         "Restart the host and inspect its loading-plugin log; or use --host-log with the current session log.")
    adapter = (release_target / "agent_installation" / "mpm-opencode").resolve()
    expected_paths = (str(adapter), str(adapter / "dist" / "index.v2.js"))
    current, stale = [], []
    for line in host_log.read_text(encoding="utf-8", errors="replace").splitlines():
        if "loading plugin" not in line.lower():
            continue
        if any(candidate in line for candidate in expected_paths):
            current.append(line.strip()[:300])
        elif "/releases/" in line or "mpm-opencode" in line:
            stale.append(line.strip()[:300])
    if stale and not current:
        return condition("C_host_plugin_loaded", FAILED, f"stale plugin-load evidence: {stale[:1]}", "Fully restart the host after the release switch.")
    if current:
        return condition("C_host_plugin_loaded", VERIFIED, f"current load event: {current[-1][:300]}")
    return condition("C_host_plugin_loaded", UNVERIFIED,
                     "no load event for the current plugin in the supplied log",
                     "Restart the host or supply a log that covers the current process.")


def check_wake(db_path: Path, session_id: str | None, activation_s: int) -> dict:
    if not session_id:
        return condition("D_fresh_session_wake", UNVERIFIED,
                         "no current host session id supplied; CLI prechecks are not host-session evidence",
                         "Supply --session-id from the current host session and restart it after installation.")
    if not db_path.is_file():
        return condition("D_fresh_session_wake", UNVERIFIED, f"database not present: {db_path} (not created by this check)",
                         "Use an existing workspace; this inspector never creates a database.")
    try:
        con = sqlite3.connect(f"file:{db_path}?mode=ro", uri=True)
        row = con.execute(
            "SELECT started_at, result_status FROM tool_invocations "
            "WHERE tool_name='mpm_context' AND action='read_wake_context' "
            "AND framework_session_id=? ORDER BY started_at DESC LIMIT 1",
            (session_id,),
        ).fetchone()
        con.close()
    except Exception as exc:
        return condition("D_fresh_session_wake", UNVERIFIED, f"read-only query failed: {exc}", "Inspect invocation records manually.")
    if row and row[1] == "success" and int(row[0]) >= activation_s:
        return condition("D_fresh_session_wake", VERIFIED, f"successful read_wake_context in session {session_id} at {row[0]}")
    if row:
        return condition("D_fresh_session_wake", UNVERIFIED,
                         f"only wake evidence for {session_id}: status={row[1]} started_at={row[0]} (activation={activation_s})",
                         "Start a fresh host session and confirm its wake fetch.")
    return condition("D_fresh_session_wake", UNVERIFIED, f"no wake row for current session {session_id}", "Historical or CLI-only wake rows do not establish fresh-session retrieval.")


def check_delivery(evidence_path: Path | None) -> dict:
    if evidence_path is None or not evidence_path.is_file():
        return condition("E_model_facing_delivery", UNVERIFIED,
                         "no isolated real-host capture supplied; substrate retrieval does not prove delivery",
                         "Run agent_installation/mpm-opencode/measure/wake_continuity_e2e.sh and pass --delivery-evidence its summary JSON.")
    try:
        data = json.loads(evidence_path.read_text(encoding="utf-8"))
    except Exception as exc:
        return condition("E_model_facing_delivery", UNVERIFIED, f"evidence unreadable: {exc}", "Supply valid JSON from the synthetic provider harness.")
    if data.get("verdict") == "PASS" and data.get("marker"):
        return condition("E_model_facing_delivery", VERIFIED,
                         f"synthetic provider observed marker {data['marker']} in model-facing system context")
    return condition("E_model_facing_delivery", FAILED, f"delivery evidence verdict={data.get('verdict')!r}", "Re-run the isolated harness against the current workspace.")


def main(argv=None) -> int:
    ap = argparse.ArgumentParser(description=__doc__)
    ap.add_argument("--workspace", default=os.environ.get("MPM_WORKSPACE", str(Path.home() / ".mpm")))
    ap.add_argument("--config", default=os.environ.get("OPENCODE_CONFIG", str(Path(os.environ.get("XDG_CONFIG_HOME", Path.home() / ".config")) / "opencode" / "opencode.jsonc")))
    ap.add_argument("--host-log", default=os.environ.get("OPENCODE_HOST_LOG"))
    ap.add_argument("--session-id", default=os.environ.get("OPENCODE_SESSION_ID"))
    ap.add_argument("--delivery-evidence")
    ap.add_argument("--json", action="store_true")
    args = ap.parse_args(argv)

    workspace = Path(args.workspace)
    rev, release_target, _ = active_release(workspace)
    activation_s = 0
    if release_target is not None:
        try:
            activation_s = int(release_target.stat().st_mtime)
        except OSError:
            activation_s = 0

    checks = [
        check_release(workspace),
        check_registration(workspace, Path(args.config), release_target) if release_target else
            condition("B_plugin_registration", FAILED, "no active release", "Run the canonical install/update procedure."),
        check_loaded(Path(args.host_log) if args.host_log else None, release_target, activation_s) if release_target else
            condition("C_host_plugin_loaded", UNVERIFIED, "no active release", "Install a release first."),
        check_wake(workspace / "src" / "db" / "mpm.db", args.session_id, activation_s),
        check_delivery(Path(args.delivery_evidence) if args.delivery_evidence else None),
    ]
    failed = any(c["status"] == FAILED for c in checks)
    unverified = any(c["status"] == UNVERIFIED for c in checks)
    overall = "FAILED" if failed else ("PENDING" if unverified else "VERIFIED")
    exit_code = 1 if failed else (2 if unverified else 0)
    result = {
        "overall": overall,
        "exit_code": exit_code,
        "active_release": rev,
        "conditions": checks,
        "note": "A successful installation or installed binary does not establish C, D or E.",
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
