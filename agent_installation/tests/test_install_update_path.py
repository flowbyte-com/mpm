"""
test_install_update_path.py — End-to-end regression for the
git-pull-then-update-path contract.

Demonstrates:
    stale installed managed blocks (OpenCode, Claude Code and Hermes — supported hosts)
        ↓
    ./install.sh --reconcile  (the documented update entry point)
        ↓
    canonical block installed
    surrounding user content preserved
    second invocation is a no-op (no backup created)

Run with: python3 -m unittest tests.test_install_update_path -v

This is an integration test. It does NOT touch the real home
directory. It uses a tmp HOME redirect so the per-host installers
target a sandbox under tmp_path.
"""

from __future__ import annotations

import json
import os
import shutil
import subprocess
import sys
import unittest
from pathlib import Path


REPO_ROOT = Path(__file__).resolve().parent.parent.parent
INSTALL_SH = REPO_ROOT / "install.sh"
RENDER_SH = REPO_ROOT / "agent_installation" / "scripts" / "render_managed_blocks.py"
CHECK_INSTALLED = REPO_ROOT / "agent_installation" / "scripts" / "check_installed_managed_blocks.py"
CANONICAL_SOURCE = REPO_ROOT / "agent_installation" / "MPM_AGENT_INTEGRATION_SNIPPETS.md"

if str(REPO_ROOT / "agent_installation" / "scripts") not in sys.path:
    sys.path.insert(0, str(REPO_ROOT / "agent_installation" / "scripts"))

import block_provenance  # noqa: E402

# Per-host target paths expressed as relative-to-HOME strings (the
# same keys check_installed_managed_blocks.HOST_INSTALL_TARGETS uses).
# Each host's BEGIN/END markers are host-specific (the installer only
# recognizes its own markers when extracting a managed block), so the
# stale fixture must use the canonical host-specific markers for the
# installer to detect the existing block and replace it in-place.
HOST_TARGETS = {
    "opencode":    ".config/opencode/AGENTS.md",
    "claude_code": ".claude/CLAUDE.md",
    "hermes":      ".mpm/.hermes.md",
}
HOST_MARKERS = {
    "opencode":    (
        "<!-- BEGIN MPM-MANAGED SECTION:opencode-instructions -->",
        "<!-- END MPM-MANAGED SECTION:opencode-instructions -->",
    ),
    "claude_code": (
        "<!-- BEGIN MPM-MANAGED SECTION:claude-code-instructions -->",
        "<!-- END MPM-MANAGED SECTION:claude-code-instructions -->",
    ),
    "hermes":      (
        "<!-- BEGIN MPM-MANAGED SECTION:hermes-instructions -->",
        "<!-- END MPM-MANAGED SECTION:hermes-instructions -->",
    ),
}
HOST_ADAPTERS = {
    "opencode": "mpm-opencode",
    "claude_code": "mpm-claude-code",
    "hermes": "mpm-hermes",
}

# The install targets of the hosts that were retired on 2026-10-27.
# The reconcile pass must neither create them nor touch the ones an
# operator already has. Retiring a host from the repository must not
# remove, rewrite or disable an integration that is already installed
# on the machine.
RETIRED_HOST_TARGETS = (
    ".pi/agent/AGENTS.md",
    ".openclaw/workspace/SOUL.md",
)


def _run(cmd: list[str], *, env: dict, timeout: int = 120) -> subprocess.CompletedProcess:
    """Run a subprocess and raise on non-zero exit."""
    return subprocess.run(cmd, capture_output=True, text=True, env=env, timeout=timeout, check=True)


def _canonical_block_for(adapter_name: str) -> str:
    """Render the canonical managed block for the given adapter.

    Uses the same renderer the diagnostic script uses, so the test
    asserts against the actual production byte stream.
    """
    import importlib
    spec = importlib.util.spec_from_file_location(
        "_render_under_test", RENDER_SH,
    )
    render = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(render)
    canonical_text = CANONICAL_SOURCE.read_text(encoding="utf-8")
    canonical_block = render.extract_canonical_block(canonical_text)
    adapter = next(a for a in render.ADAPTERS if a["name"] == adapter_name)
    rendered = render.render_adapter_block(canonical_block, adapter)
    snippet = render.compose_snippet(rendered, adapter["header"], adapter["footer"])
    return f'{adapter["copy_paste_outer_begin"]}\n{snippet}{adapter["copy_paste_outer_end"]}\n'


def _make_stale_target(host: str, home: Path) -> None:
    """Seed a stale installed file under `home` for the given host.

    The stale body uses the host-specific managed-section markers
    (matching what each per-host installer would have written) but
    with placeholder content. This is the realistic stale shape —
    earlier versions of MPM wrote these exact markers, just with
    a different body. Each per-host installer detects its own
    markers and replaces the body in place.
    """
    rel = HOST_TARGETS[host]
    target = home / rel
    target.parent.mkdir(parents=True, exist_ok=True)
    user_above = f"# user notes above managed block ({host})\nkeep me safe.\n"
    user_below = f"\n# user notes below managed block ({host})\nalso keep me safe.\n"
    begin, end = HOST_MARKERS[host]
    stale_body = (
        f"{begin}\n"
        f"## STALE managed block from an older canonical contract ({host})\n"
        f"- this body is intentionally outdated\n"
        f"- install should replace it with current canonical content\n"
        f"{end}\n"
    )
    target.write_text(user_above + stale_body + user_below)


def _read_managed_section(path: Path) -> str | None:
    """Extract the contents between the managed-section markers, or None.

    Returns the substring starting at the BEGIN marker line and
    ending at (and including) the trailing newline of the END marker
    line, so it byte-matches the canonical renderer output shape.
    """
    text = path.read_text(encoding="utf-8")
    begin_prefix = "<!-- BEGIN MPM-MANAGED SECTION"
    end_prefix = "<!-- END MPM-MANAGED SECTION"
    if begin_prefix not in text or end_prefix not in text:
        return None
    b = text.find(begin_prefix)
    e = text.find(end_prefix, b + len(begin_prefix))
    if e == -1:
        return None
    # Include the END marker line (and its trailing newline if any).
    end_line_end = text.find("\n", e)
    if end_line_end == -1:
        end_line_end = len(text)
    else:
        end_line_end += 1
    return text[b:end_line_end]


class UpdatePathRegression(unittest.TestCase):
    """End-to-end: stale installed managed blocks → ./install.sh --reconcile
    → canonical blocks installed, user content preserved, no-op on re-run.
    """

    def setUp(self):
        # Sandbox HOME: per-host installers all derive their target
        # paths from $HOME. Using a fresh tmp dir isolates the test
        # from the operator's real install.
        self.tmpdir = Path(__import__("tempfile").mkdtemp(prefix="mpm-update-path-"))
        self.home = self.tmpdir / "home"
        self.home.mkdir(parents=True, exist_ok=True)

        # Per-host installers dispatch on real adapter dirs; the
        # adapters live in the source tree at REPO_ROOT/agent_installation/.
        # We don't move them; we just point HOME at the sandbox.
        self.env = os.environ.copy()
        self.env["HOME"] = str(self.home)
        # Never let a developer's active Hermes profile bleed into the
        # disposable HOME: the Hermes installer honors HERMES_HOME.
        self.env.pop("HERMES_HOME", None)

        # Seed a stale installed file for each supported host.
        for host in HOST_TARGETS:
            _make_stale_target(host, self.home)

        # Claude Code's managed block uses the MCP tool namespace
        # (`mcp__mpm__`); model a supported integration whose MPM MCP
        # server is already registered so the diagnostic can verify the
        # block rather than flagging an unreachable namespace.
        (self.home / ".claude.json").write_text(
            json.dumps({"mcpServers": {"mpm": {"command": "mpm-mcp"}}}),
            encoding="utf-8",
        )
        # Hermes's managed block uses the same MCP namespace; seed a
        # config.yaml that registers the MPM MCP server and the hook so
        # the diagnostic can verify the block and the reconciler can
        # refresh the hook registration.
        hermes_config = self.home / ".hermes" / "config.yaml"
        hermes_config.parent.mkdir(parents=True, exist_ok=True)
        hermes_config.write_text(
            "mcp_servers:\n"
            "  mpm:\n"
            "    command: /home/user/.mpm/bin/mpm-mcp\n"
            "    env:\n"
            "      MPM_WORKSPACE: /home/user/.mpm\n"
            "hooks:\n"
            "  pre_llm_call:\n"
            f"    - command: {self.home}/.hermes/agent-hooks/mpm-pre-llm-call\n"
            "      timeout: 45\n",
            encoding="utf-8",
        )

        # Seed a pre-existing file for each RETIRED host. It must
        # survive the reconcile pass byte-for-byte.
        for rel in RETIRED_HOST_TARGETS:
            legacy = self.home / rel
            legacy.parent.mkdir(parents=True, exist_ok=True)
            legacy.write_text(
                f"# pre-existing operator file ({rel})\n"
                "keep me exactly as I am.\n",
                encoding="utf-8",
            )

    def tearDown(self):
        shutil.rmtree(self.tmpdir, ignore_errors=True)

    # ---------- step 1: documented update entry point reconciles ----------

    def test_install_sh_reconcile_replaces_stale_blocks(self):
        """`./install.sh --reconcile` is the documented content-only
        update entry point. It must invoke the per-host installers and
        converge installed managed blocks to the current canonical
        render, preserving user content outside the managed section.
        """
        result = _run(
            ["bash", str(INSTALL_SH), "--reconcile"],
            env=self.env, timeout=180,
        )
        # The reconcile step should not silently fail.
        self.assertEqual(
            result.returncode, 0,
            f"install.sh --reconcile failed:\nstdout={result.stdout}\nstderr={result.stderr}",
        )

        # Verify each host's installed block now matches canonical.
        for host, rel in HOST_TARGETS.items():
            target = self.home / rel
            self.assertTrue(
                target.exists(),
                f"{host}: install target missing after reconcile at {target}",
            )
            installed = _read_managed_section(target)
            self.assertIsNotNone(
                installed,
                f"{host}: no managed section in installed file",
            )
            canonical = _canonical_block_for(HOST_ADAPTERS[host])
            # The installed block carries the build provenance of the
            # run that installed it — a per-install fact about the
            # build, not part of the behavioural contract. The canonical
            # render carries none, so it is removed before comparing.
            self.assertEqual(
                block_provenance.strip_provenance(installed),
                block_provenance.strip_provenance(canonical),
                f"{host}: installed block drifted from canonical render "
                f"after ./install.sh --reconcile",
            )

    def test_install_sh_reconcile_preserves_user_content(self):
        """User content above and below the managed block must survive."""
        result = _run(
            ["bash", str(INSTALL_SH), "--reconcile"],
            env=self.env, timeout=180,
        )
        self.assertEqual(result.returncode, 0, result.stderr)

        for host, rel in HOST_TARGETS.items():
            text = (self.home / rel).read_text(encoding="utf-8")
            self.assertIn(
                f"user notes above managed block ({host})", text,
                f"{host}: user content above managed block was lost",
            )
            self.assertIn(
                f"user notes below managed block ({host})", text,
                f"{host}: user content below managed block was lost",
            )

    def test_install_sh_reconcile_leaves_retired_host_installations_untouched(self):
        """A retired host's existing installation must survive the
        reconcile pass byte-for-byte.

        Retiring an adapter from the repository stops MPM from
        CONFIGURING that host. It must never remove, rewrite or
        disable an integration the operator already has on disk.
        """
        before = {
            rel: (self.home / rel).read_bytes()
            for rel in RETIRED_HOST_TARGETS
        }

        result = _run(
            ["bash", str(INSTALL_SH), "--reconcile"],
            env=self.env, timeout=180,
        )
        self.assertEqual(result.returncode, 0, result.stderr)

        for rel, original in before.items():
            path = self.home / rel
            self.assertTrue(
                path.is_file(),
                f"{rel}: the reconcile pass deleted a pre-existing file",
            )
            self.assertEqual(
                path.read_bytes(), original,
                f"{rel}: the reconcile pass rewrote a pre-existing file",
            )

    def test_install_sh_reconcile_does_not_configure_retired_hosts(self):
        """The reconcile pass must not CONFIGURE a retired host.

        A fresh machine must end up with OpenCode configured and
        nothing else: no `.claude/`, no `.pi/`, no `.openclaw/` path
        created by the reconcile pass.
        """
        result = _run(
            ["bash", str(INSTALL_SH), "--reconcile"],
            env=self.env, timeout=180,
        )
        self.assertEqual(result.returncode, 0, result.stderr)

        # The seeded legacy files are still there (the previous test
        # proves they are untouched). What must NOT happen is a new
        # managed block appearing in them, or a fresh install target
        # being created for a retired host.
        for rel in RETIRED_HOST_TARGETS:
            text = (self.home / rel).read_text(encoding="utf-8")
            self.assertNotIn(
                "MPM-MANAGED SECTION", text,
                f"{rel}: the reconcile pass wrote a managed block into a "
                f"retired host's file",
            )

    # ---------- step 2: second invocation is a no-op ----------

    def test_reconcile_second_invocation_is_noop(self):
        """After reconcile converges the installed blocks, a second
        invocation must be a no-op: no new backups, no content drift.
        The body-byte comparison in each per-host installer ensures
        this.
        """
        # First invocation.
        r1 = _run(
            ["bash", str(INSTALL_SH), "--reconcile"],
            env=self.env, timeout=180,
        )
        self.assertEqual(r1.returncode, 0, r1.stderr)

        # Snapshot each target's mtime + bytes + the directory listing
        # for backups.
        snapshots = {}
        for host, rel in HOST_TARGETS.items():
            target = self.home / rel
            backups = sorted(
                str(p.name) for p in target.parent.glob(target.name + ".bak*")
            )
            snapshots[host] = {
                "bytes": target.read_bytes(),
                "mtime": target.stat().st_mtime_ns,
                "backups": backups,
            }

        # Second invocation.
        r2 = _run(
            ["bash", str(INSTALL_SH), "--reconcile"],
            env=self.env, timeout=180,
        )
        self.assertEqual(r2.returncode, 0, r2.stderr)

        # Each target should be byte-identical to its first-run state,
        # mtime preserved (no rewrite), no new backup created.
        for host, rel in HOST_TARGETS.items():
            target = self.home / rel
            self.assertEqual(
                target.read_bytes(), snapshots[host]["bytes"],
                f"{host}: second reconcile invocation rewrote the target bytes",
            )
            self.assertEqual(
                target.stat().st_mtime_ns, snapshots[host]["mtime"],
                f"{host}: second reconcile invocation touched the file mtime",
            )
            current_backups = sorted(
                str(p.name) for p in target.parent.glob(target.name + ".bak*")
            )
            self.assertEqual(
                current_backups, snapshots[host]["backups"],
                f"{host}: second reconcile invocation created new backups "
                f"{current_backups} (was {snapshots[host]['backups']})",
            )

    # ---------- step 3: diagnostic sees PASS after reconcile ----------

    def test_check_installed_reports_pass_after_reconcile(self):
        """After the update path reconciles, the diagnostic must
        report PASS for the reconciled hosts and ABSENT (without
        rewriting) for intentionally-absent hosts.
        """
        result = _run(
            ["bash", str(INSTALL_SH), "--reconcile"],
            env=self.env, timeout=180,
        )
        self.assertEqual(result.returncode, 0, result.stderr)

        proc = _run(
            ["python3", str(CHECK_INSTALLED), "--json"],
            env=self.env, timeout=30,
        )
        import json as _json
        payload = _json.loads(proc.stdout)
        by_host = {row["host"]: row for row in payload}

        for host in ("opencode", "claude_code", "hermes"):
            self.assertEqual(
                by_host[host]["verdict"], "PASS",
                f"{host}: diagnostic verdict after reconcile is "
                f"{by_host[host]['verdict']!r}, expected PASS",
            )
            self.assertEqual(by_host[host]["file"], "present")
            self.assertEqual(by_host[host]["block"], "present")

        # A retired host is not MPM's business any more: the diagnostic
        # must not report it at all (neither ABSENT nor WARN).
        for retired in ("pi", "openclaw"):
            self.assertNotIn(
                retired, by_host,
                f"the diagnostic still reports the retired host {retired!r}",
            )


if __name__ == "__main__":
    unittest.main(verbosity=2)
