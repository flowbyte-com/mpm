"""test_check_host_readiness.py — AR-001C F6 condition-level gate.

Fixtures use the ACTUAL assembled-release layout
(`<release>/agent_installation/runtime_payloads.json`), never a checkout
manifest fallback. Disposable state only.
"""
from __future__ import annotations

import contextlib
import hashlib
import io
import json
import os
import shutil
import sqlite3
import subprocess
import sys
import tempfile
import unittest
from datetime import datetime, timedelta, timezone
from pathlib import Path

REPO = Path(__file__).resolve().parents[2]
CHECKER_DIR = REPO / "agent_installation" / "mpm-opencode" / "scripts"
sys.path.insert(0, str(CHECKER_DIR))
import check_host_readiness as chr  # type: ignore

PAYLOAD_FILES = [
    "server.js", "README.md", "scripts/check_host_readiness.py",
    "dist/index.v2.js", "dist/wake-context.js", "dist/event-envelope.js",
    "dist/event-mapper.js", "dist/event-subscriber.js", "dist/workspace.js",
    "dist/resolve-mpm-binary.js", "package.json",
]


class ReadinessFixtures(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix="ar001c-readiness-"))
        self.ws = self.tmp / "workspace"
        self.rev = "rev-current"
        self.tree = "tree-current"
        self.release = self.ws / "releases" / self.rev
        self.adapter = self.release / "agent_installation" / "mpm-opencode"
        self.adapter.mkdir(parents=True)
        for rel in PAYLOAD_FILES:
            p = self.adapter / rel
            p.parent.mkdir(parents=True, exist_ok=True)
            if rel == "scripts/check_host_readiness.py":
                shutil.copy2(CHECKER_DIR / "check_host_readiness.py", p)
            else:
                p.write_text(f"// fixture {rel}\n")
        shutil.copy2(CHECKER_DIR / "jsonc_config.py", self.adapter / "scripts" / "jsonc_config.py")
        (self.release / "agent_installation" / "MPM_AGENT_INTEGRATION_SNIPPETS.md").write_text("# fixture snippets\n")
        self.set_release()
        self.set_payload_manifest()
        self.set_host_assets()
        os.symlink(self.release, self.ws / "current")
        self.activation = int((self.ws / "current").lstat().st_mtime)
        self.db = self.ws / "src" / "db" / "mpm.db"
        self.db.parent.mkdir(parents=True)
        self._create_db()
        self.config = self.tmp / "opencode.jsonc"
        self.log = self.tmp / "host.log"
        self.delivery = self.tmp / "delivery.json"
        self.session = "ses_current"
        self.run_id = "run-current"
        self.now_s = int(datetime.now(timezone.utc).timestamp())
        self.set_registration(str(self.adapter))
        self.set_wake(self.session, "success", self.now_s)
        self.set_log([(self.now_s, self.run_id, str(self.adapter / "dist" / "index.v2.js"))])
        self.set_delivery()
        self.argv = ["--workspace", str(self.ws), "--config", str(self.config),
                     "--host-log", str(self.log), "--session-id", self.session,
                     "--run", self.run_id, "--delivery-evidence", str(self.delivery)]

    @staticmethod
    def write_binary(path: Path, commit: str):
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text("#!/bin/sh\nprintf 'MPM fixture\\n  binary:  mpm\\n"
                        f"  commit:  {commit}\\n'\n")
        path.chmod(0o755)

    def set_release(self, commit: str | None = None, tree: str | None = None):
        commit = commit or self.rev
        tree = self.tree if tree is None else tree
        (self.release / "RELEASE.json").write_text(json.dumps(
            {"commit": commit, "tree": tree, "version": "test"}))
        self.write_binary(self.release / "bin" / "mpm", commit)

    def set_payload_manifest(self):
        hashes = {rel: hashlib.sha256((self.adapter / rel).read_bytes()).hexdigest()
                  for rel in PAYLOAD_FILES}
        (self.release / "agent_installation" / "runtime_payloads.json").write_text(json.dumps({
            "version": 1,
            "payloads": [{"adapter": "mpm-opencode", "plugin_id": "mpm-opencode",
                          "files": PAYLOAD_FILES, "sha256": hashes}]}))

    def set_host_assets(self):
        assets = {}
        for rel in ("agent_installation/MPM_AGENT_INTEGRATION_SNIPPETS.md",
                    "agent_installation/mpm-opencode/scripts/jsonc_config.py"):
            assets[rel] = {"sha256": hashlib.sha256((self.release / rel).read_bytes()).hexdigest()}
        (self.release / "config").mkdir(parents=True, exist_ok=True)
        (self.release / "config" / "runtime-assets.json").write_text(json.dumps(
            {"version": 1, "assets": assets}))

    def db_state(self):
        if not self.db.is_file():
            return None
        con = sqlite3.connect(f"file:{self.db}?mode=ro", uri=True)
        try:
            return con.execute("SELECT tool_name,action,framework_session_id,started_at,result_status,invocation_id FROM tool_invocations ORDER BY started_at,invocation_id").fetchall()
        finally:
            con.close()

    def tree_state(self):
        out = {}
        for path in sorted(self.release.rglob("*")):
            if path.is_file():
                out[str(path.relative_to(self.release))] = hashlib.sha256(path.read_bytes()).hexdigest()
        return out

    def tearDown(self):
        if not getattr(self, "skip_state_check", False) and hasattr(self, "before"):
            self.assertEqual(self.snapshot(), self.before, "readiness inspection mutated state")
            self.assertEqual(self.db_state(), self.before_db, "readiness inspection wrote substrate state")
            self.assertEqual(self.tree_state(), self.before_tree, "readiness inspection wrote into the release")
        shutil.rmtree(self.tmp, ignore_errors=True)

    def _create_db(self):
        con = sqlite3.connect(self.db)
        con.execute("CREATE TABLE tool_invocations (tool_name TEXT, action TEXT, framework_session_id TEXT, started_at INTEGER, result_status TEXT, invocation_id TEXT)")
        con.commit(); con.close()

    def snapshot(self):
        files = {}
        for p in [self.config, self.log, self.delivery, self.ws / "current",
                  self.release / "agent_installation" / "runtime_payloads.json",
                  self.release / "config" / "runtime-assets.json",
                  self.release / "bin" / "mpm",
                  self.tmp / "isolated-run" / "out" / "run-metadata.json"]:
            try:
                files[str(p)] = (p.read_bytes() if p.is_file() else os.readlink(p) if p.is_symlink() else None)
            except OSError:
                files[str(p)] = None
        return files

    def set_registration(self, path: str, count: int = 1):
        entries = ", ".join(json.dumps("file://" + path) for _ in range(count))
        self.config.write_text('{"plugins":[' + entries + ']}\n')

    def set_wake(self, session: str, status: str, started: int, framework="opencode"):
        con = sqlite3.connect(self.db)
        con.execute("DELETE FROM tool_invocations")
        con.execute("INSERT INTO tool_invocations VALUES (?,?,?,?,?,?)",
                    ("mpm_context", "read_wake_context", session, started, status, "inv_wake"))
        con.commit(); con.close()

    def set_log(self, events):
        lines = []
        for ts, run, entry in events:
            stamp = datetime.fromtimestamp(ts, timezone.utc).isoformat().replace("+00:00", "Z")
            run_field = "" if run is None else f"run={run} "
            lines.append(f'timestamp={stamp} level=INFO {run_field}msg="loading plugin" id=/adapter entrypoint=file://{entry}')
        self.log.write_text("\n".join(lines) + "\n")

    @staticmethod
    def _agent_body(index: int) -> dict:
        return {"messages": [
            {"role": "system", "content": "MPM wake context. Marker: WAKE_ONE"},
            {"role": "user", "content": f"S{index}_TURN_ONE. Reply exactly: E2E_DONE"},
        ]}

    @staticmethod
    def _title_body() -> dict:
        return {"messages": [
            {"role": "system", "content": "You name conversations so the user can find them later."},
            {"role": "user", "content": "name this conversation"},
        ]}

    def _capture_text(self, agents: int = 5, system: str | None = None) -> str:
        records = [{"t": 1, "path": "/v1/chat/completions", "body": self._title_body()}]
        for i in range(agents):
            body = self._agent_body(i)
            if system is not None:
                body["messages"][0]["content"] = system
            records.append({"t": 10 + i, "path": "/v1/chat/completions", "body": body})
        return "\n".join(json.dumps(r) for r in records) + "\n"

    def _write_metadata(self, capture: Path, digest: str) -> tuple[Path, str]:
        run_dir = self.tmp / "isolated-run"
        out = run_dir / "out"
        out.mkdir(parents=True, exist_ok=True)
        metadata_path = out / "run-metadata.json"
        metadata = {
            "format": "mpm-wake-delivery-run/v1",
            "source_revision": self.rev,
            "source_tree": self.tree,
            "plugin": str(self.adapter),
            "workspace": str(run_dir),
            "run": "isolated-run",
            "session_id": "ses_isolated",
            "sessions": ["ses_isolated", "ses_isolated_two"],
            "expected_marker": "WAKE_ONE",
            "capture": str(capture),
            "capture_sha256": digest,
        }
        metadata_path.write_text(json.dumps(metadata, indent=2, sort_keys=True))
        return metadata_path, hashlib.sha256(metadata_path.read_bytes()).hexdigest()

    def set_delivery(self, **overrides):
        capture = self.tmp / "requests.jsonl"
        capture.write_text(self._capture_text())
        digest = hashlib.sha256(capture.read_bytes()).hexdigest()
        metadata_path, metadata_digest = self._write_metadata(capture, digest)
        data = {
            "format": "mpm-wake-delivery-evidence/v1", "verdict": "PASS",
            "source_revision": self.rev, "source_tree": self.tree,
            "plugin": str(self.adapter), "workspace": str(self.tmp / "isolated-run"),
            "run": "isolated-run", "session_id": "ses_isolated",
            "verified_at": datetime.now(timezone.utc).isoformat(),
            "expected_marker": "WAKE_ONE", "applicable_completions": 5,
            "delivered_completions": 5, "marker_counts": [1] * 5,
            "capture": str(capture), "capture_sha256": digest,
            "run_metadata": str(metadata_path), "run_metadata_sha256": metadata_digest,
        }
        data.update(overrides)
        self.delivery.write_text(json.dumps(data))

    def update_metadata(self, **fields):
        data = json.loads(self.delivery.read_text())
        path = Path(data["run_metadata"])
        doc = json.loads(path.read_text())
        doc.update(fields)
        path.write_text(json.dumps(doc, indent=2, sort_keys=True))
        data["run_metadata_sha256"] = hashlib.sha256(path.read_bytes()).hexdigest()
        self.delivery.write_text(json.dumps(data))

    def rewrite_capture(self, text: str, **summary_updates):
        """Rewrite the capture and all checksums so content validation is
        the only thing that can refuse it."""
        data = json.loads(self.delivery.read_text())
        capture = Path(data["capture"])
        capture.write_text(text)
        digest = hashlib.sha256(capture.read_bytes()).hexdigest()
        metadata_path, metadata_digest = self._write_metadata(capture, digest)
        data.update({"capture_sha256": digest, "run_metadata": str(metadata_path),
                     "run_metadata_sha256": metadata_digest})
        data.update(summary_updates)
        self.delivery.write_text(json.dumps(data))

    def run_check(self, extra=None):
        # Snapshot immediately before the inspected invocation, after each
        # test has finished arranging its fixture.
        self.before = self.snapshot()
        self.before_db = self.db_state()
        self.before_tree = self.tree_state()
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            code = chr.main(self.argv + (extra or []))
        return code, out.getvalue()

    def statuses(self, text: str):
        result = {}
        for line in text.splitlines():
            if line.strip().startswith("[") and "]" in line:
                status = line.split("]", 1)[0].lstrip("[ ").strip()
                name = line.split("] ", 1)[1].split(":", 1)[0].strip()
                result[name] = status
        return result

    def test_01_all_conditions_verified(self):
        code, out = self.run_check()
        self.assertEqual(code, 0, out)
        self.assertEqual(set(self.statuses(out).values()), {"VERIFIED"})

    def test_02_no_registration(self):
        self.config.write_text('{"plugins":[]}\n')
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["B_plugin_registration"], "FAILED")

    def test_03_obsolete_release_registration(self):
        old = self.ws / "releases" / "rev-old" / "agent_installation" / "mpm-opencode"
        old.mkdir(parents=True)
        self.set_registration(str(old))
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["B_plugin_registration"], "FAILED")

    def test_04_missing_entrypoint(self):
        empty = self.tmp / "empty-adapter"; empty.mkdir()
        self.set_registration(str(empty))
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["B_plugin_registration"], "FAILED")

    def test_05_current_then_stale_is_failed(self):
        self.set_log([(self.now_s, self.run_id, str(self.adapter / "dist" / "index.v2.js")),
                      (self.now_s + 1, self.run_id, "/releases/rev-old/agent_installation/mpm-opencode/dist/index.v2.js")])
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["C_host_plugin_loaded"], "FAILED")

    def test_06_stale_then_current_is_verified(self):
        self.set_log([(self.now_s, self.run_id, "/releases/rev-old/agent_installation/mpm-opencode/dist/index.v2.js"),
                      (self.now_s + 1, self.run_id, str(self.adapter / "dist" / "index.v2.js"))])
        code, out = self.run_check()
        self.assertEqual(code, 0, out)
        self.assertEqual(self.statuses(out)["C_host_plugin_loaded"], "VERIFIED")

    def test_07_current_event_from_other_run_is_unverified(self):
        self.set_log([(self.now_s, "run-other", str(self.adapter / "dist" / "index.v2.js"))])
        code, out = self.run_check()
        self.assertEqual(code, 2)
        self.assertEqual(self.statuses(out)["C_host_plugin_loaded"], "UNVERIFIED")

    def test_08_pre_activation_current_event_is_unverified(self):
        self.set_log([(self.activation - 60, self.run_id, str(self.adapter / "dist" / "index.v2.js"))])
        code, out = self.run_check()
        self.assertEqual(code, 2)
        self.assertEqual(self.statuses(out)["C_host_plugin_loaded"], "UNVERIFIED")

    def test_09_pre_switch_wake_is_not_fresh(self):
        self.set_wake(self.session, "success", self.activation - 60)
        code, out = self.run_check()
        self.assertEqual(code, 2)
        self.assertEqual(self.statuses(out)["D_fresh_session_wake"], "UNVERIFIED")

    def test_10_other_session_wake_is_not_fresh(self):
        self.set_wake("ses_other", "success", self.now_s)
        code, out = self.run_check()
        self.assertEqual(code, 2)
        self.assertEqual(self.statuses(out)["D_fresh_session_wake"], "UNVERIFIED")

    def test_11_cli_precheck_without_host_session_is_not_fresh(self):
        self.set_wake("", "success", self.now_s)
        code, out = self.run_check()
        self.assertEqual(code, 2)
        self.assertEqual(self.statuses(out)["D_fresh_session_wake"], "UNVERIFIED")

    def test_12_failed_current_wake_is_failed(self):
        self.set_wake(self.session, "error", self.now_s)
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["D_fresh_session_wake"], "FAILED")

    def test_13_retry_then_success_is_verified(self):
        con = sqlite3.connect(self.db)
        con.execute("DELETE FROM tool_invocations")
        con.execute("INSERT INTO tool_invocations VALUES ('mpm_context','read_wake_context',?,?,'error','inv_fail')", (self.session, self.now_s - 10))
        con.execute("INSERT INTO tool_invocations VALUES ('mpm_context','read_wake_context',?,?,'success','inv_ok')", (self.session, self.now_s))
        con.commit(); con.close()
        code, out = self.run_check()
        self.assertEqual(code, 0, out)
        self.assertEqual(self.statuses(out)["D_fresh_session_wake"], "VERIFIED")

    def test_14_wrong_manifest_path_no_checkout_fallback(self):
        self.skip_state_check = True
        manifest = self.release / "agent_installation" / "runtime_payloads.json"
        manifest.unlink()
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["A_release_integrity"], "FAILED")
        self.assertNotIn("checkout", out)

    def test_15_missing_active_release(self):
        self.skip_state_check = True
        (self.ws / "current").unlink()
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["A_release_integrity"], "FAILED")

    def test_16_checker_is_shipped_in_manifest(self):
        doc = json.loads((self.release / "agent_installation" / "runtime_payloads.json").read_text())
        self.assertIn("scripts/check_host_readiness.py", doc["payloads"][0]["files"])

    def test_17_delivery_evidence_list_is_failed_not_exception(self):
        self.delivery.write_text("[]")
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["E_model_facing_delivery"], "FAILED")

    def test_18_stale_delivery_evidence(self):
        old = (datetime.now(timezone.utc) - timedelta(hours=200)).isoformat()
        self.set_delivery(verified_at=old)
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["E_model_facing_delivery"], "FAILED")

    def test_19_wrong_revision_delivery(self):
        self.set_delivery(source_revision="old-rev")
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["E_model_facing_delivery"], "FAILED")

    def test_20_inconsistent_delivery_counts(self):
        self.set_delivery(delivered_completions=3)
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["E_model_facing_delivery"], "FAILED")

    def test_21_capture_mismatch(self):
        self.set_delivery(capture_sha256="0" * 64)
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["E_model_facing_delivery"], "FAILED")

    def test_22_cross_condition_false_readiness(self):
        # Current-looking C, pre-switch D, stale unrelated E must not combine.
        self.set_log([(self.now_s, self.run_id, str(self.adapter / "dist" / "index.v2.js"))])
        self.set_wake(self.session, "success", self.activation - 60)
        self.set_delivery(source_revision="unrelated-rev", workspace="/tmp/other-run")
        code, out = self.run_check()
        self.assertNotEqual(0, code)
        self.assertNotIn("host readiness: VERIFIED", out)

    def test_23_missing_database_never_created(self):
        self.skip_state_check = True
        self.db.unlink()
        code, out = self.run_check()
        self.assertEqual(code, 2)
        self.assertEqual(self.statuses(out)["D_fresh_session_wake"], "UNVERIFIED")
        self.assertFalse(self.db.exists())

    def test_24_json_output_envelope(self):
        code, out = self.run_check(["--json"])
        data = json.loads(out)
        self.assertEqual(code, data["exit_code"])
        self.assertEqual(len(data["conditions"]), 5)
        self.assertIn("evidence_scope", data)

    def test_26_unrelated_later_plugin_does_not_invalidate_mpm_load(self):
        # Another plugin loading after MPM is not evidence about MPM.
        self.set_log([(self.now_s, self.run_id, str(self.adapter / "dist" / "index.v2.js"))])
        with self.log.open("a", encoding="utf-8") as fh:
            stamp = datetime.fromtimestamp(self.now_s + 1, timezone.utc).isoformat().replace("+00:00", "Z")
            fh.write(f'timestamp={stamp} level=INFO run={self.run_id} msg="loading plugin" '
                     'id=/other-plugin entrypoint=file:///tmp/other-plugin/dist/index.js\n')
        code, out = self.run_check()
        self.assertEqual(code, 0, out)
        self.assertEqual(self.statuses(out)["C_host_plugin_loaded"], "VERIFIED")

    def test_27_missing_capture_is_failed(self):
        data = json.loads(self.delivery.read_text())
        Path(data["capture"]).unlink()
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["E_model_facing_delivery"], "FAILED")

    def test_28_tagged_release_label_does_not_break_commit_binding(self):
        # A bundle can be labelled independently of the commit it was
        # built from (release-final did exactly this). A and E must bind
        # to RELEASE.json.commit, not the directory name.
        label = "v9.9.9"
        commit = "deadbeef" * 5
        new_release = self.ws / "releases" / label
        (new_release / "agent_installation").mkdir(parents=True)
        os.symlink(self.adapter, new_release / "agent_installation" / "mpm-opencode")
        shutil.copy2(self.release / "agent_installation" / "MPM_AGENT_INTEGRATION_SNIPPETS.md",
                     new_release / "agent_installation" / "MPM_AGENT_INTEGRATION_SNIPPETS.md")
        (new_release / "RELEASE.json").write_text(json.dumps({"commit": commit, "tree": self.tree}))
        self.write_binary(new_release / "bin" / "mpm", commit)
        shutil.copytree(self.release / "config", new_release / "config")
        (new_release / "agent_installation" / "runtime_payloads.json").write_text(
            (self.release / "agent_installation" / "runtime_payloads.json").read_text())
        (self.ws / "current").unlink()
        os.symlink(new_release, self.ws / "current")
        self.activation = int((self.ws / "current").lstat().st_mtime)
        stamp = self.activation + 1
        self.set_wake(self.session, "success", stamp)
        self.set_log([(stamp, self.run_id, str(self.adapter / "dist" / "index.v2.js"))])
        self.set_delivery(source_revision=commit)
        self.update_metadata(source_revision=commit)
        code, out = self.run_check()
        self.assertEqual(code, 0, out)
        self.assertEqual(self.statuses(out)["A_release_integrity"], "VERIFIED")
        self.assertEqual(self.statuses(out)["E_model_facing_delivery"], "VERIFIED")

    def test_29_installed_checker_is_read_only(self):
        # Invoke the INSTALLED checker (not the test's import) from an
        # unrelated cwd. It must derive the layout from --workspace, and
        # it must not leave bytecode or any other file in the release.
        checker = self.adapter / "scripts" / "check_host_readiness.py"
        before = self.tree_state()
        with tempfile.TemporaryDirectory(prefix="ar001c-cwd-") as cwd:
            proc = subprocess.run(
                [sys.executable, str(checker), *self.argv, "--json"],
                cwd=cwd, text=True, capture_output=True, timeout=120,
            )
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertEqual(self.tree_state(), before, "installed checker wrote into the release")
        self.assertFalse((self.adapter / "scripts" / "__pycache__").exists())

    def test_25_checker_runs_without_source_checkout(self):
        # The checker derives everything from --workspace and its own dir.
        old = os.getcwd()
        os.chdir(self.tmp)
        try:
            code, out = self.run_check()
        finally:
            os.chdir(old)
        self.assertEqual(code, 0, out)


    # ---- A: content integrity -------------------------------------

    def test_30_modified_nonempty_readme_is_failed(self):
        (self.adapter / "README.md").write_text("tampered but non-empty\n")
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["A_release_integrity"], "FAILED")
        self.assertIn("README.md", out)

    def test_31_modified_payload_dist_is_failed(self):
        (self.adapter / "dist" / "index.v2.js").write_text("tampered\n")
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["A_release_integrity"], "FAILED")

    def test_32_modified_declared_host_asset_is_failed(self):
        (self.adapter / "scripts" / "jsonc_config.py").write_text("# tampered\n")
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["A_release_integrity"], "FAILED")
        self.assertIn("jsonc_config.py", out)

    def test_33_wrong_release_commit_is_failed(self):
        doc = json.loads((self.release / "RELEASE.json").read_text())
        doc["commit"] = "deadbeef" * 5
        (self.release / "RELEASE.json").write_text(json.dumps(doc))
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["A_release_integrity"], "FAILED")
        self.assertIn("installed binary reports commit", out)

    def test_34_wrong_binary_identity_is_failed(self):
        self.write_binary(self.release / "bin" / "mpm", "cafebabe" * 5)
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["A_release_integrity"], "FAILED")

    def test_35_missing_payload_hash_declaration_is_failed(self):
        doc = json.loads((self.release / "agent_installation" / "runtime_payloads.json").read_text())
        doc["payloads"][0].pop("sha256")
        (self.release / "agent_installation" / "runtime_payloads.json").write_text(json.dumps(doc))
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["A_release_integrity"], "FAILED")

    def test_36_partial_or_invalid_payload_hash_declaration_is_failed(self):
        self.skip_state_check = True  # fixture is reset between probe iterations
        for mutate in (
            lambda h: h.pop("README.md"),
            lambda h: h.__setitem__("README.md", "0" * 63),
        ):
            doc = json.loads((self.release / "agent_installation" / "runtime_payloads.json").read_text())
            mutate(doc["payloads"][0]["sha256"])
            (self.release / "agent_installation" / "runtime_payloads.json").write_text(json.dumps(doc))
            code, out = self.run_check()
            self.assertEqual(code, 1, out)
            self.assertEqual(self.statuses(out)["A_release_integrity"], "FAILED")
            self.set_payload_manifest()

    def test_37_missing_host_asset_declaration_is_failed(self):
        (self.release / "config" / "runtime-assets.json").unlink()
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["A_release_integrity"], "FAILED")

    def test_38_malformed_host_asset_declaration_is_failed(self):
        self.skip_state_check = True  # fixture is reset between probe iterations
        for text in ("not json", json.dumps({"version": 1, "assets": {}}),
                     json.dumps({"version": 1, "assets": []})):
            (self.release / "config" / "runtime-assets.json").write_text(text)
            code, out = self.run_check()
            self.assertEqual(code, 1, out)
            self.assertEqual(self.statuses(out)["A_release_integrity"], "FAILED")
            self.set_host_assets()

    def test_39_missing_and_empty_payload_are_failed(self):
        (self.adapter / "README.md").unlink()
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["A_release_integrity"], "FAILED")
        (self.adapter / "README.md").write_text("")
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["A_release_integrity"], "FAILED")

    # ---- C: mandatory current-run association ---------------------

    def test_40_missing_expected_run_is_unverified(self):
        args = list(self.argv)
        i = args.index("--run")
        self.argv = args[:i] + args[i + 2:]
        code, out = self.run_check()
        self.assertEqual(code, 2)
        self.assertEqual(self.statuses(out)["C_host_plugin_loaded"], "UNVERIFIED")
        self.assertIn("--run is required", out)

    def test_41_empty_expected_run_is_unverified(self):
        args = list(self.argv)
        args[args.index("--run") + 1] = ""
        self.argv = args
        code, out = self.run_check()
        self.assertEqual(code, 2)
        self.assertEqual(self.statuses(out)["C_host_plugin_loaded"], "UNVERIFIED")

    def test_42_event_without_run_is_unverified(self):
        self.set_log([(self.now_s, None, str(self.adapter / "dist" / "index.v2.js"))])
        code, out = self.run_check()
        self.assertEqual(code, 2)
        self.assertEqual(self.statuses(out)["C_host_plugin_loaded"], "UNVERIFIED")

    def test_43_event_with_empty_run_is_unverified(self):
        self.set_log([(self.now_s, "", str(self.adapter / "dist" / "index.v2.js"))])
        code, out = self.run_check()
        self.assertEqual(code, 2)
        self.assertEqual(self.statuses(out)["C_host_plugin_loaded"], "UNVERIFIED")

    def test_44_append_only_other_then_current_is_verified(self):
        self.set_log([(self.now_s, "run-other", str(self.adapter / "dist" / "index.v2.js")),
                      (self.now_s + 1, self.run_id, str(self.adapter / "dist" / "index.v2.js"))])
        code, out = self.run_check()
        self.assertEqual(code, 0, out)
        self.assertEqual(self.statuses(out)["C_host_plugin_loaded"], "VERIFIED")

    def test_45_current_then_later_other_run_is_unverified(self):
        self.set_log([(self.now_s, self.run_id, str(self.adapter / "dist" / "index.v2.js")),
                      (self.now_s + 1, "run-other", str(self.adapter / "dist" / "index.v2.js"))])
        code, out = self.run_check()
        self.assertEqual(code, 2)
        self.assertEqual(self.statuses(out)["C_host_plugin_loaded"], "UNVERIFIED")

    # ---- E: identity and capture content --------------------------

    def test_46_wrong_source_tree_is_failed(self):
        self.set_delivery(source_tree="wrong-tree")
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["E_model_facing_delivery"], "FAILED")

    def test_47_missing_source_tree_is_failed(self):
        data = json.loads(self.delivery.read_text())
        data.pop("source_tree")
        self.delivery.write_text(json.dumps(data))
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["E_model_facing_delivery"], "FAILED")

    def test_48_wrong_workspace_run_session_are_failed(self):
        self.skip_state_check = True  # fixture is reset between probe iterations
        for field, value in (("workspace", "/tmp/unrelated-run"),
                             ("run", "unrelated-run"),
                             ("session_id", "ses_unrelated")):
            self.set_delivery()
            self.set_delivery(**{field: value})
            code, out = self.run_check()
            self.assertEqual(code, 1, f"{field}: {out}")
            self.assertEqual(self.statuses(out)["E_model_facing_delivery"], "FAILED")
            self.set_delivery()

    def test_49_capture_without_marker_is_failed_even_with_matching_checksum(self):
        self.rewrite_capture(self._capture_text(system="no marker in this prompt"))
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["E_model_facing_delivery"], "FAILED")
        self.assertIn("capture-derived", out)

    def test_50_empty_capture_is_failed_even_with_matching_checksum(self):
        self.rewrite_capture("")
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["E_model_facing_delivery"], "FAILED")
        self.assertIn("empty", out)

    def test_51_invalid_capture_structure_is_failed(self):
        self.rewrite_capture("{not json\n")
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["E_model_facing_delivery"], "FAILED")

    def test_52_capture_count_mismatch_is_failed(self):
        self.rewrite_capture(self._capture_text(agents=4))
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["E_model_facing_delivery"], "FAILED")

    def test_53_duplicate_marker_is_failed(self):
        self.rewrite_capture(self._capture_text(system="WAKE_ONE WAKE_ONE"))
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["E_model_facing_delivery"], "FAILED")

    def test_54_run_metadata_checksum_and_missing_metadata_are_failed(self):
        self.set_delivery(run_metadata_sha256="0" * 64)
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["E_model_facing_delivery"], "FAILED")
        self.set_delivery()
        self.set_delivery(run_metadata=str(self.tmp / "missing-metadata.json"))
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.statuses(out)["E_model_facing_delivery"], "FAILED")

    def test_55_release_without_source_tree_cannot_verify_e(self):
        self.set_release(tree="")
        code, out = self.run_check()
        self.assertEqual(code, 2)
        self.assertEqual(self.statuses(out)["E_model_facing_delivery"], "UNVERIFIED")

if __name__ == "__main__":
    unittest.main(verbosity=2)
