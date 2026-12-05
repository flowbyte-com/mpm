"""test_provenance_contract.py — AR-001C F5 measured provenance contract.

Runs a real OpenCode host against a loopback-only recording provider and
inspects `tool_invocations` / `artifact_provenance` in a disposable workspace.
Skips when the host binary is unavailable, so this remains CI-portable.
"""
from __future__ import annotations

import contextlib
import json
import os
import shutil
import socket
import sqlite3
import subprocess
import tempfile
import time
import unittest
from pathlib import Path

REPO = Path(__file__).resolve().parents[2]
ADAPTER = REPO / "agent_installation" / "mpm-opencode"
MPM = REPO / ".build" / "bin" / "mpm"
RECORDER = ADAPTER / "measure" / "recorder.py"


def free_port() -> int:
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    port = s.getsockname()[1]
    s.close()
    return port


@unittest.skipUnless(shutil.which("opencode"), "OpenCode host binary not available")
@unittest.skipUnless((REPO / ".build" / "bin" / "mpm").is_file(), "run after make build")
@unittest.skipUnless((ADAPTER / "dist" / "index.v2.js").is_file(), "run after adapter build")
class ProvenanceContract(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix="ar001c-provenance-"))
        for name in ("home", "config", "opencode-config", "data", "state", "cache", "scratch", "out"):
            (self.tmp / name).mkdir(parents=True, exist_ok=True)
        self.db = self.tmp / "scratch" / "src" / "db" / "mpm.db"
        self.env = {
            "HOME": str(self.tmp / "home"),
            "XDG_CONFIG_HOME": str(self.tmp / "config"),
            "XDG_DATA_HOME": str(self.tmp / "data"),
            "XDG_STATE_HOME": str(self.tmp / "state"),
            "XDG_CACHE_HOME": str(self.tmp / "cache"),
            "TMPDIR": tempfile.gettempdir(),
            "MPM_WORKSPACE": str(self.tmp / "scratch"),
            "MPM_DB_PATH": str(self.db),
            "MPM_BINARY": str(MPM),
            "PATH": os.environ.get("PATH", "/usr/local/bin:/usr/bin:/bin"),
        }
        self.cli("init")
        self.session_id = "ses_ar001c_prov_test"

    def tearDown(self):
        handle = getattr(self, "server_log", None)
        if handle is not None:
            handle.close()
        shutil.rmtree(self.tmp, ignore_errors=True)

    def cli(self, *args, extra=None):
        env = dict(self.env)
        env.update(extra or {})
        return subprocess.run([str(MPM), *args], env=env, text=True,
                              capture_output=True, timeout=120)

    def rows(self, sql, params=()):
        con = sqlite3.connect(f"file:{self.db}?mode=ro", uri=True)
        try:
            return con.execute(sql, params).fetchall()
        finally:
            con.close()

    def start_server(self, port, server_port):
        cfg = self.tmp / "config" / "opencode" / "opencode.jsonc"
        cfg.parent.mkdir(parents=True, exist_ok=True)
        cfg.write_text(json.dumps({
            "$schema": "https://opencode.ai/config.json",
            "providers": {"recorder": {
                "name": "Recorder", "env": ["RECORDER_API_KEY"],
                "package": "@opencode/ai/providers/openai-compatible",
                "settings": {"baseURL": f"http://127.0.0.1:{port}/v1"},
                "models": {"recorder-model": {"name": "Recorder Model", "limit": {"context": 100000, "output": 4096}}},
            }},
            "plugins": [f"file://{ADAPTER}"],
        }))
        env = dict(self.env, RECORDER_API_KEY="synthetic",
                   OPENCODE_CONFIG_DIR=str(self.tmp / "config" / "opencode"))
        recorder_env = dict(env, RECORDER_LOG=str(self.tmp / "out" / "requests.jsonl"),
                            RECORDER_PORT=str(port),
                            RECORDER_MODE="toolcall",
                            RECORDER_ARGS_JSON=json.dumps({"action": "save", "params": {
                                "fact": "AR001C provenance unit write", "collection": "memories"}}))
        rec = subprocess.Popen([sys_executable(), str(RECORDER)], env=recorder_env,
                               stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        self.server_log = (self.tmp / "out" / "server.log").open("w")
        srv = subprocess.Popen([shutil.which("opencode"), "serve", "--hostname", "127.0.0.1",
                                "--port", str(server_port)], env=env, text=True,
                               stdout=self.server_log, stderr=subprocess.STDOUT)
        deadline = time.time() + 30
        password = ""
        while time.time() < deadline:
            log = (self.tmp / "out" / "server.log").read_text(errors="replace")
            if "server password" in log:
                password = log.split("server password", 1)[1].strip().split()[0]
                break
            time.sleep(0.2)
        self.assertTrue(password, "host did not start")
        return rec, srv, env, password

    def test_measured_provenance_fields(self):
        alloc = self.cli("session", "allocate")
        mpm_sid = alloc.stdout.strip().splitlines()[-1].removeprefix("mpm_session_id: ")
        self.assertTrue(mpm_sid.startswith("mpm-"), alloc.stdout + alloc.stderr)

        port, server_port = free_port(), free_port()
        rec, srv, env, password = self.start_server(port, server_port)
        try:
            run_env = dict(env, OPENCODE_SERVER_PASSWORD=password)
            run = subprocess.run([shutil.which("opencode"), "run", "--server",
                                  f"http://127.0.0.1:{server_port}", "--session", self.session_id,
                                  "-m", "recorder/recorder-model", "--auto", "PROVENANCE_PROBE. Reply exactly: E2E_DONE"],
                                 env=run_env, text=True, capture_output=True, timeout=180)
            self.assertEqual(run.returncode, 0, f"run failed: {run.stdout}\n{run.stderr}\nserver: {(self.tmp / 'out' / 'server.log').read_text(errors='replace')[-2000:]}")
        finally:
            srv.terminate()
            rec.terminate()
            try:
                srv.wait(timeout=10)
            except subprocess.TimeoutExpired:
                srv.kill()
            try:
                rec.wait(timeout=10)
            except subprocess.TimeoutExpired:
                rec.kill()

        native = self.rows(
            "SELECT framework_name, framework_session_id, mpm_session_id, invocation_id "
            "FROM tool_invocations WHERE tool_name='mpm_memory' AND action='save' "
            "AND framework_session_id=?", (self.session_id,))
        self.assertTrue(native, "no native tool invocation row")
        self.assertEqual(native[0][0], "opencode")
        self.assertEqual(native[0][1], self.session_id)
        self.assertEqual(native[0][2], mpm_sid)
        self.assertTrue(native[0][3])

        wake = self.rows(
            "SELECT framework_name, framework_session_id, mpm_session_id, invocation_id, result_status "
            "FROM tool_invocations WHERE tool_name='mpm_context' AND action='read_wake_context' "
            "AND framework_session_id=?", (self.session_id,))
        self.assertTrue(wake, "no wake invocation row")
        self.assertEqual(wake[0][0], "opencode")
        self.assertEqual(wake[0][2], mpm_sid)
        self.assertEqual(wake[0][4], "success")

        # Shell fallback under the plugin's provenance env: framework and
        # invocation are stamped, host session id is not.
        self.cli("call", "mpm_system", "--payload", '{"action":"health_check","params":{}}',
                 extra={"MPM_PROVENANCE_FRAMEWORK": "opencode",
                        "MPM_PROVENANCE_INVOCATION_ID": "inv_ar001c_shell"})
        shell = self.rows(
            "SELECT framework_name, coalesce(framework_session_id,''), mpm_session_id, invocation_id "
            "FROM tool_invocations WHERE invocation_id='inv_ar001c_shell'")
        self.assertTrue(shell, "no shell fallback row")
        self.assertEqual(shell[0][0], "opencode")
        self.assertEqual(shell[0][1], "")
        self.assertEqual(shell[0][3], "inv_ar001c_shell")

        # The always-on note must not claim model attribution.
        template = (ADAPTER / "templates" / "AGENTS.md.snippet").read_text(encoding="utf-8")
        self.assertIn("Model attribution is unavailable on this host", template)
        self.assertNotIn("with `model_name` and", template)


def sys_executable():
    import sys
    return sys.executable


if __name__ == "__main__":
    unittest.main(verbosity=2)
