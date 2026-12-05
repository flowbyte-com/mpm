"""test_check_host_readiness.py — AR-001C F6/F16 condition-level gate.

Disposable fixtures only. Every scenario asserts condition statuses AND the
exit contract. The checker must never return full readiness because a release
was installed, a process exists, or a historical wake row succeeded.
"""
from __future__ import annotations

import contextlib
import io
import json
import os
import shutil
import sqlite3
import sys
import tempfile
import unittest
from pathlib import Path

REPO = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(REPO / "scripts"))
import check_host_readiness as chr  # type: ignore


class ReadinessFixtures(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix="ar001c-readiness-"))
        self.ws = self.tmp / "workspace"
        self.rev = "rev-current"
        self.release = self.ws / "releases" / self.rev
        self.adapter = self.release / "agent_installation" / "mpm-opencode"
        self.adapter.mkdir(parents=True)
        (self.adapter / "dist").mkdir()
        (self.release / "RELEASE.json").write_text(json.dumps({"commit": self.rev}))
        (self.release / "scripts").mkdir()
        manifest = json.loads((REPO / "scripts" / "runtime_payloads.json").read_text())
        for payload in manifest["payloads"]:
            base = self.release / "agent_installation" / payload["adapter"]
            base.mkdir(parents=True, exist_ok=True)
            for rel in payload["files"]:
                target = base / rel
                target.parent.mkdir(parents=True, exist_ok=True)
                target.write_text("// fixture payload\n")
        shutil.copy(REPO / "scripts" / "runtime_payloads.json", self.release / "scripts" / "runtime_payloads.json")
        os.symlink(self.release, self.ws / "current")
        self.db = self.ws / "src" / "db" / "mpm.db"
        self.db.parent.mkdir(parents=True)
        con = sqlite3.connect(self.db)
        con.execute("CREATE TABLE tool_invocations (tool_name TEXT, action TEXT, framework_session_id TEXT, started_at INTEGER, result_status TEXT)")
        con.commit()
        con.close()
        self.config = self.tmp / "opencode.jsonc"
        self.session = "ses_current"
        self.log = self.tmp / "host.log"
        self.delivery = self.tmp / "delivery.json"
        self.argv = [
            "--workspace", str(self.ws),
            "--config", str(self.config),
            "--host-log", str(self.log),
            "--session-id", self.session,
            "--delivery-evidence", str(self.delivery),
        ]
        self.set_registration(str(self.adapter))
        self.set_log(f'loading plugin "{self.adapter}"\n')
        self.set_delivery({"verdict": "PASS", "marker": "WAKE_MARKER"})
        self.set_wake(self.session, "success", 2_000_000_000)

    def tearDown(self):
        shutil.rmtree(self.tmp, ignore_errors=True)

    def set_registration(self, path: str, count: int = 1):
        entries = ", ".join(json.dumps("file://" + path) for _ in range(count))
        self.config.write_text('{"$schema":"https://opencode.ai/config.json","plugins":[' + entries + ']}\n')

    def set_log(self, text: str):
        self.log.write_text(text)

    def set_delivery(self, data: dict):
        self.delivery.write_text(json.dumps(data))

    def set_wake(self, session: str, status: str, started: int, tool="mpm_context", action="read_wake_context"):
        con = sqlite3.connect(self.db)
        con.execute("DELETE FROM tool_invocations")
        con.execute("INSERT INTO tool_invocations VALUES (?,?,?,?,?)", (tool, action, session, started, status))
        con.commit()
        con.close()

    def run_check(self, extra=None):
        out = io.StringIO()
        with contextlib.redirect_stdout(out):
            code = chr.main(self.argv + (extra or []))
        return code, out.getvalue()

    def status_map(self, text: str):
        result = {}
        for line in text.splitlines():
            if line.strip().startswith("["):
                part = line.split("]", 1)[0].lstrip("[ ").strip()
                name = line.split(":", 1)[0].split("] ", 1)[-1].strip()
                result[name] = part
        return result

    # --- scenario 1: correct everything -----------------------------------
    def test_01_correct_release_registration_host_and_delivery(self):
        code, out = self.run_check()
        self.assertEqual(code, 0, out)
        self.assertIn("host readiness: VERIFIED", out)
        self.assertEqual(set(self.status_map(out).values()), {"VERIFIED"})

    # --- scenarios 2-4: registration defects ------------------------------
    def test_02_no_plugin_registration(self):
        self.config.write_text('{"plugins":[]}\n')
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.status_map(out)["B_plugin_registration"], "FAILED")

    def test_03_registration_into_obsolete_release(self):
        old = self.ws / "releases" / "rev-old" / "agent_installation" / "mpm-opencode"
        old.mkdir(parents=True)
        (old / "server.js").write_text("// old")
        self.set_registration(str(old))
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.status_map(out)["B_plugin_registration"], "FAILED")

    def test_04_registration_without_entrypoint(self):
        missing = self.tmp / "no-entry"
        missing.mkdir()
        self.set_registration(str(missing))
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.status_map(out)["B_plugin_registration"], "FAILED")

    # --- scenarios 5-7: host load evidence --------------------------------
    def test_05_no_host_evidence_is_unverified_not_success(self):
        self.log.write_text("")
        code, out = self.run_check()
        self.assertEqual(code, 2)
        self.assertEqual(self.status_map(out)["C_host_plugin_loaded"], "UNVERIFIED")

    def test_06_stale_plugin_load_is_failed(self):
        self.set_log('loading plugin "file:///tmp/releases/rev-old/agent_installation/mpm-opencode/dist/index.v2.js"\n')
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.status_map(out)["C_host_plugin_loaded"], "FAILED")

    def test_07_insufficient_load_evidence(self):
        self.set_log("some unrelated host log line\n")
        code, out = self.run_check()
        self.assertEqual(code, 2)
        self.assertEqual(self.status_map(out)["C_host_plugin_loaded"], "UNVERIFIED")

    # --- scenarios 8-11: wake/delivery evidence ---------------------------
    def test_08_loaded_plugin_without_current_wake(self):
        con = sqlite3.connect(self.db)
        con.execute("DELETE FROM tool_invocations")
        con.commit()
        con.close()
        code, out = self.run_check()
        self.assertEqual(code, 2)
        self.assertEqual(self.status_map(out)["D_fresh_session_wake"], "UNVERIFIED")

    def test_09_historical_wake_for_other_session_is_not_current(self):
        self.set_wake("ses_other", "success", 2_000_000_000)
        code, out = self.run_check()
        self.assertEqual(code, 2)
        self.assertEqual(self.status_map(out)["D_fresh_session_wake"], "UNVERIFIED")

    def test_10_cli_precheck_without_host_session_is_not_current(self):
        self.set_wake("", "success", 2_000_000_000)
        code, out = self.run_check()
        self.assertEqual(code, 2)
        self.assertEqual(self.status_map(out)["D_fresh_session_wake"], "UNVERIFIED")

    def test_11_retrieval_without_delivery_is_pending(self):
        self.delivery.unlink()
        code, out = self.run_check()
        self.assertEqual(code, 2)
        self.assertEqual(self.status_map(out)["E_model_facing_delivery"], "UNVERIFIED")

    # --- scenarios 12-13: delivery and substrate availability -------------
    def test_12_verified_synthetic_delivery(self):
        code, out = self.run_check()
        self.assertEqual(code, 0)
        self.assertEqual(self.status_map(out)["E_model_facing_delivery"], "VERIFIED")

    def test_13_missing_database_never_created(self):
        self.db.unlink()
        code, out = self.run_check()
        self.assertEqual(code, 2)
        self.assertEqual(self.status_map(out)["D_fresh_session_wake"], "UNVERIFIED")
        self.assertFalse(self.db.exists(), "read-only check must not create a database")

    # --- scenarios 15-16: release update / host restart -------------------
    def test_15_release_update_with_stale_host(self):
        self.set_log('loading plugin "file:///tmp/releases/rev-old/agent_installation/mpm-opencode"\n')
        code, out = self.run_check()
        self.assertEqual(code, 1)
        self.assertEqual(self.status_map(out)["C_host_plugin_loaded"], "FAILED")

    def test_16_host_restart_reverify(self):
        self.set_log(
            'loading plugin "file:///tmp/releases/rev-old/agent_installation/mpm-opencode"\n'
            f'loading plugin "{self.adapter}"\n'
        )
        code, out = self.run_check()
        self.assertEqual(code, 0, out)
        self.assertEqual(self.status_map(out)["C_host_plugin_loaded"], "VERIFIED")

    # --- negative controls: installation alone is not readiness ----------
    def test_installation_alone_is_not_readiness(self):
        self.log.write_text("")
        self.delivery.unlink()
        con = sqlite3.connect(self.db)
        con.execute("DELETE FROM tool_invocations")
        con.commit()
        con.close()
        code, out = self.run_check()
        self.assertEqual(code, 2)
        self.assertEqual(self.status_map(out)["A_release_integrity"], "VERIFIED")
        self.assertEqual(self.status_map(out)["B_plugin_registration"], "VERIFIED")
        self.assertNotIn("host readiness: VERIFIED", out)

    def test_json_output_carries_condition_statuses(self):
        code, out = self.run_check(["--json"])
        data = json.loads(out)
        self.assertEqual(code, data["exit_code"])
        self.assertEqual(len(data["conditions"]), 5)
        self.assertEqual(data["overall"], "VERIFIED")


if __name__ == "__main__":
    unittest.main(verbosity=2)
