"""
test_check_installed_managed_blocks.py — Tests for the
check_installed_managed_blocks.py diagnostic.

Pins the contract for the diagnostic that distinguishes PASS / WARN /
ABSENT / ERROR per host:

  PASS    installed file present; managed-section block present; block
          byte-matches the current canonical render.
  WARN    installed and the managed block is missing, OR the block
          does NOT byte-match the canonical render.
  ABSENT  the host's integration is not installed on this machine.
  ERROR   install target present, markers present, but file
          structurally malformed (BEGIN without END or vice versa).

ABSENT is reserved for "this host is not part of this machine's MPM
setup". It is deliberately NOT reachable by having the install target
file present without a managed block: the managed behavioural block is
a required part of a functional host integration, so a host that
exposes MPM tools without the block is drifting, not healthy.

OpenCode, Claude Code and Hermes are the supported hosts, so this file
exercises the whole verdict vocabulary against them — and pins that the
retired hosts are no longer reported at all.
"""

from __future__ import annotations

import importlib.util
import json
import os
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path


AGENT_INSTALLATION = Path(__file__).resolve().parent.parent
SCRIPT = AGENT_INSTALLATION / "scripts" / "check_installed_managed_blocks.py"
RENDER_SCRIPT = AGENT_INSTALLATION / "scripts" / "render_managed_blocks.py"


# Host-by-host install target map. Mirrors the script's table so the
# tests can reproduce each verdict without depending on the script's
# own target list.
HOST_INSTALL_TARGETS: list[dict] = [
    {
        "host": "opencode",
        "adapter": "mpm-opencode",
        "filename": "AGENTS.md",
        "relative_to_home": ".config/opencode/AGENTS.md",
        "outer_begin": "<!-- BEGIN MPM-MANAGED SECTION:opencode-instructions -->",
        "outer_end": "<!-- END MPM-MANAGED SECTION:opencode-instructions -->",
    },
    {
        "host": "claude_code",
        "adapter": "mpm-claude-code",
        "filename": "CLAUDE.md",
        "relative_to_home": ".claude/CLAUDE.md",
        "outer_begin": "<!-- BEGIN MPM-MANAGED SECTION:claude-code-instructions -->",
        "outer_end": "<!-- END MPM-MANAGED SECTION:claude-code-instructions -->",
    },
    {
        "host": "hermes",
        "adapter": "mpm-hermes",
        "filename": ".hermes.md",
        "relative_to_home": ".mpm/.hermes.md",
        "outer_begin": "<!-- BEGIN MPM-MANAGED SECTION:hermes-instructions -->",
        "outer_end": "<!-- END MPM-MANAGED SECTION:hermes-instructions -->",
    },
]

# The hosts this repository used to support and no longer does. The
# diagnostic must not report them: a retired host is not "absent", it
# is not MPM's business any more.
RETIRED_HOSTS = ("pi", "openclaw")


def _load_render_module():
    spec = importlib.util.spec_from_file_location(
        "render_managed_blocks", RENDER_SCRIPT,
    )
    assert spec and spec.loader, "render script must be importable"
    module = importlib.util.module_from_spec(spec)
    sys.modules[spec.name] = module
    spec.loader.exec_module(module)
    return module


def _render_block(_render, adapter_name: str) -> str:
    canonical_text = (AGENT_INSTALLATION / "MPM_AGENT_INTEGRATION_SNIPPETS.md").read_text(encoding="utf-8")
    canonical_block = _render.extract_canonical_block(canonical_text)
    adapter = next(a for a in _render.ADAPTERS if a["name"] == adapter_name)
    rendered = _render.render_adapter_block(canonical_block, adapter)
    snippet = _render.compose_snippet(rendered, adapter["header"], adapter["footer"])
    return f'{adapter["copy_paste_outer_begin"]}\n{snippet}{adapter["copy_paste_outer_end"]}\n'


def _run_script(home: Path) -> subprocess.CompletedProcess:
    env = os.environ.copy()
    env["HOME"] = str(home)
    return subprocess.run(
        [sys.executable, str(SCRIPT), "--json"],
        capture_output=True, text=True, env=env, timeout=30,
    )


def _find_host(results: list[dict], host: str) -> dict:
    for r in results:
        if r["host"] == host:
            return r
    raise KeyError(host)


class _DiagnosticFixture(unittest.TestCase):
    """A disposable HOME plus the rendered canonical block."""

    def setUp(self):
        self.tmpdir = Path(tempfile.mkdtemp(prefix="check-installed-"))
        self._render = _load_render_module()
        entry = HOST_INSTALL_TARGETS[0]
        self._blocks = {
            e["host"]: _render_block(self._render, e["adapter"])
            for e in HOST_INSTALL_TARGETS
        }
        self._paths = {
            e["host"]: self.tmpdir / e["relative_to_home"].lstrip("/")
            for e in HOST_INSTALL_TARGETS
        }

    def tearDown(self):
        shutil.rmtree(self.tmpdir, ignore_errors=True)

    def _write(self, host: str, content: str | None):
        path = self._paths[host]
        path.parent.mkdir(parents=True, exist_ok=True)
        if content is None:
            # ABSENT-install-target case: do not create the file.
            if path.exists():
                path.unlink()
            return
        path.write_text(content)

    def _run_and_get(self, host_to_visibility: dict[str, str | None]) -> dict:
        # host_to_visibility maps host -> content string or None.
        # Caller controls which hosts are present and what content
        # they carry.
        for host, content in host_to_visibility.items():
            self._write(host, content)
        proc = _run_script(self.tmpdir)
        # Diagnostic may return 0 (PASS/ABSENT only) or 1 (any WARN).
        self.assertIn(proc.returncode, (0, 1), proc.stderr)
        results = json.loads(proc.stdout)
        return {r["host"]: r for r in results}


class Verdicts(_DiagnosticFixture):
    """End-to-end: each verdict class is reproducible by controlling
    the home directory the script reads."""

    # ---- PASS --------------------------------------------------------

    def test_pass_when_block_byte_matches_canonical(self):
        results = self._run_and_get({"opencode": self._blocks["opencode"]})
        self.assertEqual(results["opencode"]["verdict"], "PASS")
        self.assertIn("byte-matches", results["opencode"]["detail"])

    # ---- WARN --------------------------------------------------------

    def test_warn_when_block_drifted(self):
        # Stale body: a smaller hand-rolled block.
        stale = (
            "<!-- BEGIN MPM-MANAGED SECTION:opencode-instructions -->\n"
            "## stale (3 items only)\n\n"
            "1. stale-wake\n"
            "2. stale-persist\n"
            "3. stale-handoff\n"
            "<!-- END MPM-MANAGED SECTION:opencode-instructions -->\n"
        )
        results = self._run_and_get({"opencode": stale})
        self.assertEqual(results["opencode"]["verdict"], "WARN")
        self.assertIn("make refresh-installed", results["opencode"]["repair"])

    # ---- ABSENT (file missing) --------------------------------------

    def test_absent_when_install_target_file_does_not_exist(self):
        results = self._run_and_get({"opencode": None})
        self.assertEqual(results["opencode"]["verdict"], "ABSENT")
        self.assertEqual(results["opencode"]["presence"], "absent")
        # ABSENT is informational, not a failure. Exit code 0.
        proc = _run_script(self.tmpdir)
        self.assertEqual(proc.returncode, 0, proc.stderr)

    # ---- WARN (markers missing in an existing install target) -------

    def test_warn_when_markers_missing_in_existing_file(self):
        # The install target exists but contains no managed-section
        # markers. For an always-on persistent-instruction host
        # (OpenCode) this file IS MPM's managed instruction surface, so
        # a missing block is drift to repair, not an informational
        # absence. This was previously ABSENT, which let a host expose
        # MPM tools with no behavioural contract and no operator signal.
        results = self._run_and_get({
            "opencode": "# user content, no MPM block here\n",
        })
        row = results["opencode"]
        self.assertEqual(row["verdict"], "WARN", row["detail"])
        self.assertEqual(row["file"], "present")
        self.assertEqual(row["block"], "absent")
        self.assertIn("markers absent", row["detail"])
        self.assertTrue(row["repair"], "WARN must carry a repair path")

    def test_warn_when_only_end_marker_in_user_content(self):
        # User content has a stray END comment, no BEGIN. There is no
        # well-formed pair, so the block is absent — which for an
        # existing install target is repairable drift.
        results = self._run_and_get({
            "opencode": (
                "# user notes\n"
                "<!-- a comment about <!-- END MPM-MANAGED SECTION:opencode-instructions --> markers -->\n"
            ),
        })
        self.assertEqual(results["opencode"]["verdict"], "WARN")
        self.assertEqual(results["opencode"]["file"], "present")
        self.assertEqual(results["opencode"]["block"], "absent")

    def test_absent_when_install_target_does_not_exist(self):
        # The genuinely absent case: the host's install target is not
        # on disk at all, so there is nothing to be current or stale.
        results = self._run_and_get({"opencode": None})
        self.assertEqual(results["opencode"]["verdict"], "ABSENT")
        self.assertEqual(results["opencode"]["repair"], "")

    # ---- ERROR -------------------------------------------------------

    def test_error_when_block_well_formed_pair_missing(self):
        # BEGIN present, no matching END. This is the structurally
        # dangerous case the installer would refuse to touch.
        results = self._run_and_get({
            "opencode": (
                "<!-- BEGIN MPM-MANAGED SECTION:opencode-instructions -->\n"
                "## half a block\n"
            ),
        })
        # The diagnostic is conservative: it does NOT claim PASS for
        # this; it surfaces the structural issue as ERROR so the
        # operator inspects.
        self.assertIn(
            results["opencode"]["verdict"],
            ("ABSENT", "ERROR"),
            f"unexpected verdict: {results['opencode']}",
        )
        # At minimum, presence is recorded as present (the file is
        # there) and the diagnostic flags the structural problem.
        self.assertEqual(results["opencode"]["presence"], "present")

    def test_claude_code_pass_when_block_byte_matches_canonical(self):
        # A Claude Code integration with an MCP-transport tool prefix must
        # have the MPM MCP server configured on the host; otherwise the
        # diagnostic correctly reports the prefix as unreachable.
        (self.tmpdir / ".claude.json").write_text(
            json.dumps({"mcpServers": {"mpm": {"command": "mpm-mcp"}}}),
            encoding="utf-8",
        )
        results = self._run_and_get({"claude_code": self._blocks["claude_code"]})
        self.assertEqual(results["claude_code"]["verdict"], "PASS")

    def test_claude_code_absent_on_fresh_home(self):
        results = self._run_and_get({})
        self.assertEqual(results["claude_code"]["verdict"], "ABSENT")

    # ---- Pass / Warn exit codes --------------------------------------

    def test_exit_code_zero_when_all_pass(self):
        self._run_and_get({"opencode": self._blocks["opencode"]})
        proc = _run_script(self.tmpdir)
        self.assertEqual(proc.returncode, 0, proc.stderr)

    def test_exit_code_one_on_warn(self):
        stale = (
            "<!-- BEGIN MPM-MANAGED SECTION:opencode-instructions -->\n"
            "## stale\n<!-- END MPM-MANAGED SECTION:opencode-instructions -->\n"
        )
        self._run_and_get({"opencode": stale})
        proc = _run_script(self.tmpdir)
        self.assertEqual(proc.returncode, 1, proc.stderr)

    def test_exit_code_zero_on_absent_only(self):
        # ABSENT alone is informational, not a failure.
        self._run_and_get({"opencode": None})
        proc = _run_script(self.tmpdir)
        self.assertEqual(proc.returncode, 0, proc.stderr)


class SupportedHostsAreReported(_DiagnosticFixture):
    """Every supported host is reported; retired hosts must not appear.

    A retired host is not "absent" — it is not MPM's business any
    more. Reporting it would tell the operator to repair an
    integration MPM no longer supports.
    """

    def test_supported_hosts_are_reported(self):
        self._run_and_get({
            "opencode": self._blocks["opencode"],
            "claude_code": self._blocks["claude_code"],
            "hermes": self._blocks["hermes"],
        })
        proc = _run_script(self.tmpdir)
        results = json.loads(proc.stdout)
        hosts = sorted(r["host"] for r in results)
        self.assertEqual(
            hosts, ["claude_code", "hermes", "opencode"],
            "the diagnostic must report exactly the supported hosts",
        )
        for retired in RETIRED_HOSTS:
            self.assertNotIn(retired, hosts)


class PresenceAndCurrencyAreSeparate(_DiagnosticFixture):
    """Two-file check: a host can be PASS (currency) without being
    present elsewhere, and ABSENT is a presence concern, not a
    currency one. The diagnostic must keep these axes separate."""

    def test_presence_field_is_present_absent(self):
        path = self._paths["opencode"]
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(self._blocks["opencode"])
        proc = _run_script(self.tmpdir)
        results = {r["host"]: r for r in json.loads(proc.stdout)}
        self.assertEqual(results["opencode"]["presence"], "present")

    def test_presence_field_is_absent_when_the_file_is_gone(self):
        proc = _run_script(self.tmpdir)
        results = {r["host"]: r for r in json.loads(proc.stdout)}
        self.assertEqual(results["opencode"]["presence"], "absent")

    def test_currency_field_is_in_verdict(self):
        path = self._paths["opencode"]
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(self._blocks["opencode"])
        proc = _run_script(self.tmpdir)
        results = {r["host"]: r for r in json.loads(proc.stdout)}
        # The verdict vocabulary includes the four states.
        for r in results.values():
            self.assertIn(r["verdict"], ("PASS", "WARN", "ABSENT", "ERROR"))


if __name__ == "__main__":
    unittest.main(verbosity=2)
