"""test_tool_surface_inventory_contract.py — AR-001C F13 drift gate."""
from __future__ import annotations

import json
import os
import re
import shutil
import subprocess
import tempfile
import unittest
from pathlib import Path

REPO = Path(__file__).resolve().parents[2]
SNIPPETS = REPO / "agent_installation" / "MPM_AGENT_INTEGRATION_SNIPPETS.md"
REGISTRY = REPO / "internal" / "core" / "tools" / "registry_list.go"
PLUGIN = REPO / "agent_installation" / "mpm-opencode" / "src" / "index.v2.ts"
MPM = REPO / ".build" / "bin" / "mpm"
MCP = REPO / ".build" / "bin" / "mpm-mcp"


def mcp_tools(binary: Path, all_tools: bool) -> int:
    env = dict(os.environ, MPM_WORKSPACE=tempfile.mkdtemp(prefix="ar001c-inventory-"))
    if all_tools:
        env["MPM_EXPOSE_ALL_TOOLS"] = "1"
    p = subprocess.Popen([str(binary)], stdin=subprocess.PIPE, stdout=subprocess.PIPE,
                         stderr=subprocess.DEVNULL, env=env, text=True, bufsize=1)
    def send(obj):
        p.stdin.write(json.dumps(obj) + "\n"); p.stdin.flush()
    def recv():
        line = p.stdout.readline()
        return json.loads(line) if line else None
    send({"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {
        "protocolVersion": "2024-11-05", "capabilities": {},
        "clientInfo": {"name": "inventory", "version": "0"}}})
    recv()
    send({"jsonrpc": "2.0", "method": "notifications/initialized", "params": {}})
    send({"jsonrpc": "2.0", "id": 2, "method": "tools/list", "params": {}})
    while True:
        msg = recv()
        if msg and msg.get("id") == 2:
            count = len(msg["result"]["tools"])
            break
    p.stdin.close()
    p.stdout.close()
    try:
        p.wait(timeout=5)
    except subprocess.TimeoutExpired:
        p.kill()
    return count


class ToolSurfaceInventory(unittest.TestCase):
    def test_source_counts_match_documented_baseline(self):
        registry_names = re.findall(r'Name:\s*"(mpm_[a-z_]+)"', REGISTRY.read_text())
        native_names = re.findall(r'\bname:\s*"(mpm_[a-z_]+)"', PLUGIN.read_text())
        self.assertEqual(len(registry_names), 24, registry_names)
        self.assertEqual(len(native_names), 17, native_names)

    def test_preamble_is_not_stale(self):
        text = SNIPPETS.read_text(encoding="utf-8")
        for stale in ("22-tool substrate", "21 Registry entries", "mpm_work` is the exception"):
            self.assertNotIn(stale, text, f"stale inventory claim: {stale}")
        for current in ("24 Registry entries", "exposes 26", "17 native tools", "static subset of eight"):
            self.assertIn(current, text, f"missing current inventory claim: {current}")
        for non_native in ("mpm_work", "mpm_assignment", "mpm_orientation",
                           "mpm_pigeonhole", "mpm_resolve"):
            self.assertIn(non_native, text)

    @unittest.skipUnless(MPM.is_file(), "run after make build")
    def test_live_registry_and_mcp_discovery_counts(self):
        with tempfile.TemporaryDirectory(prefix="ar001c-inventory-") as ws:
            env = dict(os.environ, MPM_WORKSPACE=ws, MPM_DB_PATH=str(Path(ws) / "src" / "db" / "mpm.db"))
            out = subprocess.run([str(MPM), "call", "mpm_help", "--payload",
                                  '{"action":"list"}'], env=env, text=True,
                                 capture_output=True, timeout=60)
            self.assertEqual(out.returncode, 0, out.stderr)
            self.assertEqual(len(json.loads(out.stdout)["tools"]), 24)
        if MCP.is_file():
            self.assertEqual(mcp_tools(MCP, False), 3)
            self.assertEqual(mcp_tools(MCP, True), 26)


if __name__ == "__main__":
    unittest.main(verbosity=2)
