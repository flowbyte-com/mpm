#!/usr/bin/env python3
"""Regression tests for the mpm-claude-code adapter.

Covers the installer (managed block, provenance, legacy replacement,
malformed-input fail-closed, hook/settings merge and uninstall), the
SessionStart hook (explicit identity/project binding, verified wake,
refusal/broken-output fail-closed fallback, provenance), and renderer parity.
No test touches the operator's real ~/.claude or ~/.mpm; everything runs
inside temporary directories.
"""

from __future__ import annotations

import importlib.util
import json
import os
import shutil
import stat
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

ADAPTER = Path(__file__).resolve().parent.parent
AGENT_INSTALLATION = ADAPTER.parent
REPO_ROOT = AGENT_INSTALLATION.parent
SCRIPTS = AGENT_INSTALLATION / "scripts"
INSTALLER = ADAPTER / "scripts" / "install_claude_instructions.py"
HOOK = ADAPTER / "scripts" / "mpm-session-start"
SNIPPET = ADAPTER / "templates" / "CLAUDE.md.snippet"
CANONICAL = AGENT_INSTALLATION / "MPM_AGENT_INTEGRATION_SNIPPETS.md"
MPM_BIN = REPO_ROOT / ".build" / "bin" / "mpm"

sys.path.insert(0, str(SCRIPTS))
import block_provenance  # noqa: E402


def load_renderer():
    spec = importlib.util.spec_from_file_location(
        "render_managed_blocks_claude_test", SCRIPTS / "render_managed_blocks.py"
    )
    assert spec and spec.loader
    mod = importlib.util.module_from_spec(spec)
    sys.modules[spec.name] = mod
    spec.loader.exec_module(mod)
    return mod


RENDER = load_renderer()
OUTER_BEGIN = "<!-- BEGIN MPM-MANAGED SECTION:claude-code-instructions -->"
OUTER_END = "<!-- END MPM-MANAGED SECTION:claude-code-instructions -->"


def install(scope, home, target, snippet=SNIPPET, install_hook=False, uninstall=False,
            extra_env=None, settings=None):
    argv = [sys.executable, str(INSTALLER), "--scope", scope, "--home", str(home),
            "--target", str(target)]
    if uninstall:
        argv.append("--uninstall")
        if install_hook:
            argv.append("--install-hook")
    else:
        argv += ["--snippet", str(snippet)]
        if install_hook:
            argv.append("--install-hook")
    env = os.environ.copy()
    env.update({
        "MPM_BUILD_VERSION": "9.9.9-test",
        "MPM_BUILD_COMMIT": "abcdef1234567890abcdef1234567890abcdef12",
    })
    if extra_env:
        env.update(extra_env)
    return subprocess.run(argv, capture_output=True, text=True, env=env, timeout=30)


def managed_section(text: str) -> str:
    b = text.find(OUTER_BEGIN)
    e = text.find(OUTER_END, b + len(OUTER_BEGIN))
    if b == -1 or e == -1:
        raise AssertionError("managed section markers missing")
    end = text.find("\n", e)
    end = len(text) if end == -1 else end + 1
    return text[b:end]


def expected_managed_block() -> str:
    canonical = CANONICAL.read_text(encoding="utf-8")
    block = RENDER.extract_canonical_block(canonical)
    adapter = next(a for a in RENDER.ADAPTERS if a["name"] == "mpm-claude-code")
    rendered = RENDER.render_adapter_block(block, adapter)
    snippet = RENDER.compose_snippet(rendered, adapter["header"], adapter["footer"])
    return f'{OUTER_BEGIN}\n{snippet}{OUTER_END}\n'


class InstallerBlockTests(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix="mpm-claude-installer-"))
        self.addCleanup(lambda: shutil.rmtree(self.tmp, ignore_errors=True))
        self.home = self.tmp / "home"
        self.home.mkdir()
        self.target = self.home / ".claude" / "CLAUDE.md"

    def test_fresh_install_matches_canonical_render_and_stamps_provenance(self):
        proc = install("user", self.home, self.target)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        text = self.target.read_text(encoding="utf-8")
        section = managed_section(text)
        self.assertEqual(
            block_provenance.strip_provenance(section).rstrip("\n"),
            block_provenance.strip_provenance(expected_managed_block()).rstrip("\n"),
            "installed managed section must match the canonical Claude Code render",
        )
        fields = block_provenance.parse_provenance(text)
        self.assertIsNotNone(fields)
        self.assertEqual(fields["version"], "9.9.9-test")
        self.assertEqual(fields["commit"], "abcdef1234567890abcdef1234567890abcdef12")
        self.assertEqual(fields["protocol"], block_provenance.read_protocol_version())
        self.assertIn("mcp__mpm__mpm_context", section)
        self.assertNotIn("mpm__mpm_context", section.replace("mcp__mpm__mpm_context", ""))

    def test_existing_user_content_preserved_and_second_run_is_byte_stable(self):
        self.target.parent.mkdir(parents=True)
        self.target.write_text("# My notes\n\nKeep this.\n", encoding="utf-8")
        first = install("user", self.home, self.target)
        self.assertEqual(first.returncode, 0, first.stderr)
        content_after_first = self.target.read_text(encoding="utf-8")
        self.assertIn("# My notes", content_after_first)
        self.assertIn("Keep this.", content_after_first)
        backups_before = sorted(p.name for p in self.target.parent.glob("CLAUDE.md.bak*"))

        second = install("user", self.home, self.target)
        self.assertEqual(second.returncode, 0, second.stderr)
        self.assertEqual(self.target.read_text(encoding="utf-8"), content_after_first,
                         "a repeated install must be a byte-stable no-op")
        backups_after = sorted(p.name for p in self.target.parent.glob("CLAUDE.md.bak*"))
        self.assertEqual(backups_before, backups_after)

    def test_stale_claude_block_is_refreshed_without_duplication(self):
        self.target.parent.mkdir(parents=True)
        stale = (
            "# user preamble\n\n"
            f"{OUTER_BEGIN}\n<!-- BEGIN MPM MANAGED BLOCK -->\nOLD CONTRACT\n"
            f"<!-- END MPM MANAGED BLOCK -->\n{OUTER_END}\n\n# user suffix\n"
        )
        self.target.write_text(stale, encoding="utf-8")
        proc = install("user", self.home, self.target)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        text = self.target.read_text(encoding="utf-8")
        self.assertEqual(text.count(OUTER_BEGIN), 1)
        self.assertEqual(text.count(OUTER_END), 1)
        self.assertIn("# user preamble", text)
        self.assertIn("# user suffix", text)
        self.assertNotIn("OLD CONTRACT", text)
        self.assertIn(block_provenance.PROVENANCE_PREFIX, text)

    def test_malformed_begin_without_end_fails_closed(self):
        self.target.parent.mkdir(parents=True)
        broken = f"# user\n\n{OUTER_BEGIN}\npartial block\n"
        self.target.write_text(broken, encoding="utf-8")
        proc = install("user", self.home, self.target)
        self.assertEqual(proc.returncode, 2)
        self.assertEqual(self.target.read_text(encoding="utf-8"), broken)

    def test_uninstall_removes_block_and_keeps_user_content(self):
        self.target.parent.mkdir(parents=True)
        self.target.write_text("# My notes\n\nKeep this.\n", encoding="utf-8")
        self.assertEqual(install("user", self.home, self.target).returncode, 0)
        proc = install("user", self.home, self.target, uninstall=True)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        text = self.target.read_text(encoding="utf-8")
        self.assertIn("# My notes", text)
        self.assertNotIn(OUTER_BEGIN, text)
        self.assertNotIn(OUTER_END, text)


class InstallerHookTests(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix="mpm-claude-hook-install-"))
        self.addCleanup(lambda: shutil.rmtree(self.tmp, ignore_errors=True))
        self.home = self.tmp / "home"
        self.home.mkdir()
        self.target = self.home / ".claude" / "CLAUDE.md"
        self.settings = self.home / ".claude" / "settings.json"
        self.installed_hook = self.home / ".claude" / "hooks" / "mpm-session-start"

    def test_install_hook_materializes_script_and_merges_settings_preserving_others(self):
        self.settings.parent.mkdir(parents=True)
        seed = {
            "env": {"EXISTING": "1"},
            "hooks": {
                "SessionStart": [
                    {"matcher": "startup", "hooks": [
                        {"type": "command", "command": "/usr/bin/other", "timeout": 5}
                    ]}
                ],
                "UserPromptSubmit": [
                    {"hooks": [{"type": "command", "command": "/usr/bin/prompt-hook"}]}
                ],
            },
            "theme": "dark",
        }
        self.settings.write_text(json.dumps(seed, indent=2) + "\n", encoding="utf-8")
        proc = install("user", self.home, self.target, install_hook=True)
        self.assertEqual(proc.returncode, 0, proc.stderr)

        self.assertTrue(self.installed_hook.is_file())
        self.assertEqual(self.installed_hook.read_bytes(), HOOK.read_bytes())
        self.assertTrue(os.access(self.installed_hook, os.X_OK))

        cfg = json.loads(self.settings.read_text(encoding="utf-8"))
        self.assertEqual(cfg["env"], {"EXISTING": "1"})
        self.assertEqual(cfg["theme"], "dark")
        self.assertEqual(cfg["hooks"]["UserPromptSubmit"], seed["hooks"]["UserPromptSubmit"])
        commands = [h["command"] for e in cfg["hooks"]["SessionStart"] for h in e["hooks"]]
        self.assertIn("/usr/bin/other", commands)
        self.assertEqual(commands.count(os.path.abspath(self.installed_hook)), 1)
        our_entry = next(e for e in cfg["hooks"]["SessionStart"]
                         if any(h.get("command") == os.path.abspath(self.installed_hook) for h in e["hooks"]))
        self.assertEqual(our_entry["matcher"], "startup")
        self.assertEqual(our_entry["hooks"][-1]["timeout"], 10)

        before = self.settings.read_bytes()
        second = install("user", self.home, self.target, install_hook=True)
        self.assertEqual(second.returncode, 0, second.stderr)
        self.assertEqual(self.settings.read_bytes(), before, "hook registration must be idempotent")
        backups = sorted(p.name for p in self.settings.parent.glob("settings.json.bak*"))
        self.assertEqual(len(backups), 1)

    def test_malformed_settings_fails_closed_without_overwriting(self):
        self.settings.parent.mkdir(parents=True)
        broken = "{ this is not json\n"
        self.settings.write_text(broken, encoding="utf-8")
        proc = install("user", self.home, self.target, install_hook=True)
        self.assertEqual(proc.returncode, 2)
        self.assertEqual(self.settings.read_text(encoding="utf-8"), broken)
        self.assertFalse(self.installed_hook.exists(),
                         "malformed settings must fail before the hook script is written")
        self.assertFalse(self.target.exists(),
                         "malformed settings must fail before CLAUDE.md is written")

    def test_hook_uninstall_removes_only_our_hook_and_preserves_other_hooks(self):
        self.settings.parent.mkdir(parents=True)
        seed = {"hooks": {"SessionStart": [
            {"matcher": "startup", "hooks": [
                {"type": "command", "command": "/usr/bin/other", "timeout": 5}
            ]}
        ]}}
        self.settings.write_text(json.dumps(seed, indent=2) + "\n", encoding="utf-8")
        self.assertEqual(install("user", self.home, self.target, install_hook=True).returncode, 0)
        proc = install("user", self.home, self.target, install_hook=True, uninstall=True)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        cfg = json.loads(self.settings.read_text(encoding="utf-8"))
        commands = [h["command"] for e in cfg["hooks"]["SessionStart"] for h in e["hooks"]]
        self.assertEqual(commands, ["/usr/bin/other"])
        self.assertFalse(self.installed_hook.exists())

    def test_install_sh_wrapper_writes_user_scope_block_and_hook(self):
        env = os.environ.copy()
        env["HOME"] = str(self.home)
        proc = subprocess.run(
            ["bash", str(ADAPTER / "install.sh")],
            capture_output=True, text=True, env=env, timeout=30,
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertTrue(self.target.is_file())
        self.assertTrue(self.installed_hook.is_file())
        self.assertTrue(self.settings.is_file())


FAKE_MPM = r'''#!/usr/bin/env python3
import json, os, sys
from pathlib import Path
argv = sys.argv[1:]
keys = [
    "MPM_AGENT_ID", "MPM_AGENT_PROJECT", "MPM_AGENT_ADDRESS",
    "MPM_PROVENANCE_FRAMEWORK", "MPM_FRAMEWORK", "MPM_PROVENANCE_MODEL",
    "MPM_PROVENANCE_INVOCATION_ID", "MPM_PROVENANCE_FRAMEWORK_SESSION_ID",
    "MPM_PROVENANCE_PARENT_INVOCATION_ID",
]
entry = {"argv": argv, "cwd": os.getcwd(), "env": {k: os.environ.get(k) for k in keys}}
log = os.environ.get("FAKE_MPM_LOG")
if log:
    with open(log, "a", encoding="utf-8") as f:
        f.write(json.dumps(entry) + "\n")
if len(argv) >= 2 and argv[0] == "orientation" and argv[1] == "resolve":
    sys.stdout.write(os.environ.get("FAKE_ORIENT_JSON", ""))
    sys.exit(int(os.environ.get("FAKE_ORIENT_EXIT", "0")))
if len(argv) >= 2 and argv[0] == "call":
    payload = {}
    if "--payload" in argv:
        payload = json.loads(argv[argv.index("--payload") + 1])
    if argv[1] == "mpm_context":
        sys.stdout.write(os.environ.get("FAKE_WAKE_RAW", ""))
        sys.exit(int(os.environ.get("FAKE_WAKE_EXIT", "0")))
    if argv[1] == "mpm_handoff":
        params = payload.get("params") or {}
        default_ack = {"success": True, "handoff": {"id": params.get("handoff_id")}}
        sys.stdout.write(os.environ.get("FAKE_ACK_RAW", json.dumps(default_ack)))
        sys.exit(int(os.environ.get("FAKE_ACK_EXIT", "0")))
sys.stdout.write("unexpected fake invocation: " + repr(argv))
sys.exit(1)
'''


def ok_orientation():
    return {
        "success": True, "status": "ok", "agent_id": "bravo",
        "project_id": "cpj-f2fe1ca0fc4475d6", "address": "bravo",
        "project_live": True, "project_source": "explicit_project",
        "unacknowledged": 2, "candidates": [], "candidates_truncated": False,
        "retrieve": {}, "reason": "",
    }


def refusal(status, reason):
    return {
        "success": False, "status": status, "reason": reason,
        "candidates": [], "candidates_truncated": False,
    }


GOOD_WAKE_HANDOFF_ID = "handoff-1"
GOOD_WAKE_TEXT = (
    "**Modes:** default [fallback]\n"
    "**Persona:** default [fallback]\n"
    "**Orientation:** bravo → project cpj-f2fe1ca0fc4475d6, address bravo (2 outstanding)\n"
    "**Active Directives (1):** headlines are discovery, not full instruction text\n"
    "  - ICP-001: ICP-001 — Gateway-Aware Institutional Correspondence Protocol\n"
    "**Previous Session Handoff** (mpm-1, clean)\n"
    "Continue the work.\n"
)
GOOD_WAKE = {
    "success": True, "format": "system-prompt",
    "content": GOOD_WAKE_TEXT, "handoff_id": GOOD_WAKE_HANDOFF_ID,
}


class HookTests(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix="mpm-claude-hook-test-"))
        self.addCleanup(lambda: shutil.rmtree(self.tmp, ignore_errors=True))
        self.home = self.tmp / "home"
        self.home.mkdir()
        self.workspace = self.tmp / "workspace"
        self.workspace.mkdir()
        self.project = self.tmp / "project"
        self.project.mkdir()
        self.cwd = self.tmp / "unrelated-cwd"
        self.cwd.mkdir()
        self.fake_mpm = self.tmp / "fake-mpm"
        self.fake_mpm.write_text(FAKE_MPM, encoding="utf-8")
        self.fake_mpm.chmod(0o755)
        self.log = self.tmp / "fake.log"

    def run_hook(self, *, orient=ok_orientation(), wake=GOOD_WAKE, orient_raw=None,
                 wake_raw=None, orient_exit=0, wake_exit=0, extra_env=None,
                 omit_env=(), stdin_data=None):
        env = {
            "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
            "HOME": str(self.home),
            "MPM_WORKSPACE": str(self.workspace),
            "MPM_BIN": str(self.fake_mpm),
            "FAKE_MPM_LOG": str(self.log),
            "FAKE_ORIENT_JSON": orient_raw if orient_raw is not None else json.dumps(orient),
            "FAKE_WAKE_RAW": wake_raw if wake_raw is not None else json.dumps(wake),
            "FAKE_ORIENT_EXIT": str(orient_exit),
            "FAKE_WAKE_EXIT": str(wake_exit),
        }
        if extra_env:
            env.update(extra_env)
        for key in omit_env:
            env.pop(key, None)
        stdin_kwargs = {"stdin": subprocess.DEVNULL} if stdin_data is None else {"input": stdin_data}
        proc = subprocess.run(
            ["bash", str(HOOK)], capture_output=True, text=True, env=env,
            cwd=str(self.cwd), timeout=30, **stdin_kwargs,
        )
        self.assertEqual(proc.returncode, 0, f"hook must exit 0: stderr={proc.stderr}")
        payload = json.loads(proc.stdout)
        ctx = payload["hookSpecificOutput"]["additionalContext"]
        entries = []
        if self.log.exists():
            entries = [json.loads(line) for line in self.log.read_text().splitlines() if line]
        return ctx, entries

    def test_verified_first_turn_wake_uses_explicit_identity_binding_and_provenance(self):
        ctx, entries = self.run_hook(extra_env={
            "MPM_AGENT_ID": "bravo",
            "CLAUDE_PROJECT_DIR": str(self.project),
            "CLAUDE_MODEL": "claude-test-model",
            "CLAUDE_SESSION_ID": "claude-session-1",
            "CLAUDE_INVOCATION_ID": "inv-9",
        })
        self.assertEqual(ctx, GOOD_WAKE_TEXT)
        self.assertNotIn("UNVERIFIED", ctx)
        self.assertEqual(len(entries), 3, f"unexpected calls: {entries}")
        orient, wake, ack = entries
        self.assertEqual(orient["argv"][:2], ["orientation", "resolve"])
        self.assertIn("--agent", orient["argv"])
        self.assertEqual(orient["argv"][orient["argv"].index("--agent") + 1], "bravo")
        self.assertIn("--project-dir", orient["argv"])
        self.assertEqual(orient["argv"][orient["argv"].index("--project-dir") + 1], str(self.project))
        self.assertEqual(orient["cwd"], str(self.workspace))
        # The wake preview receives the canonical resolved binding, not a guess,
        # and is read-only so validation failure cannot consume the handoff.
        self.assertEqual(wake["argv"][:2], ["call", "mpm_context"])
        wake_payload = json.loads(wake["argv"][wake["argv"].index("--payload") + 1])
        self.assertEqual(wake_payload["action"], "read_wake_context")
        self.assertIs(wake_payload["params"].get("read_only"), True)
        self.assertEqual(wake["env"]["MPM_AGENT_ID"], "bravo")
        self.assertEqual(wake["env"]["MPM_AGENT_PROJECT"], "cpj-f2fe1ca0fc4475d6")
        self.assertEqual(wake["env"]["MPM_AGENT_ADDRESS"], "bravo")
        self.assertEqual(wake["env"]["MPM_PROVENANCE_FRAMEWORK"], "claude-code")
        self.assertEqual(wake["env"]["MPM_FRAMEWORK"], "claude-code")
        self.assertEqual(wake["env"]["MPM_PROVENANCE_MODEL"], "claude-test-model")
        self.assertEqual(wake["env"]["MPM_PROVENANCE_FRAMEWORK_SESSION_ID"], "claude-session-1")
        self.assertEqual(wake["env"]["MPM_PROVENANCE_INVOCATION_ID"], "inv-9")
        self.assertIsNone(wake["env"]["MPM_PROVENANCE_PARENT_INVOCATION_ID"])
        # After validation, the hook acknowledges the exact delivered handoff.
        self.assertEqual(ack["argv"][:2], ["call", "mpm_handoff"])
        ack_payload = json.loads(ack["argv"][ack["argv"].index("--payload") + 1])
        self.assertEqual(ack_payload["action"], "read")
        self.assertEqual(ack_payload["params"].get("handoff_id"), GOOD_WAKE_HANDOFF_ID)
        self.assertIs(ack_payload["params"].get("mark_read"), True)
        self.assertNotEqual(orient["cwd"], str(self.cwd),
                            "cwd must not be used as workspace or identity")

    def test_stdin_session_id_is_propagated_as_framework_session_id(self):
        hook_input = json.dumps({
            "session_id": "native-claude-session-7",
            "hook_event_name": "SessionStart",
            "source": "startup",
        })
        ctx, entries = self.run_hook(
            stdin_data=hook_input,
            extra_env={
                "MPM_AGENT_ID": "bravo",
                "CLAUDE_PROJECT_DIR": str(self.project),
                "CLAUDE_SESSION_ID": "stale-env-session",
            },
        )
        self.assertEqual(ctx, GOOD_WAKE_TEXT)
        self.assertEqual(len(entries), 3, f"unexpected calls: {entries}")
        for entry in entries:
            self.assertEqual(
                entry["env"]["MPM_PROVENANCE_FRAMEWORK_SESSION_ID"],
                "native-claude-session-7",
                "every hook-invoked mpm call must carry the payload session id",
            )

    def test_malformed_stdin_session_id_falls_back_to_env(self):
        for stdin_data in ("not-json", json.dumps({"session_id": "bad value\n"}),
                           json.dumps({"session_id": "x" * 129}),
                           json.dumps({"session_id": 123})):
            with self.subTest(stdin_data=stdin_data):
                if self.log.exists():
                    self.log.unlink()
                ctx, entries = self.run_hook(
                    stdin_data=stdin_data,
                    extra_env={
                        "MPM_AGENT_ID": "bravo",
                        "CLAUDE_PROJECT_DIR": str(self.project),
                        "CLAUDE_SESSION_ID": "env-fallback-session",
                    },
                )
                self.assertEqual(ctx, GOOD_WAKE_TEXT)
                self.assertEqual(len(entries), 3, f"unexpected calls: {entries}")
                for entry in entries:
                    self.assertEqual(
                        entry["env"]["MPM_PROVENANCE_FRAMEWORK_SESSION_ID"],
                        "env-fallback-session",
                    )

    def test_missing_identity_is_never_inferred_and_is_reported_fail_closed(self):
        refused_wake = dict(GOOD_WAKE, content=GOOD_WAKE_TEXT.replace(
            "**Orientation:** bravo → project cpj-f2fe1ca0fc4475d6, address bravo (2 outstanding)",
            "**Orientation:** REFUSED missing_agent_context — no agent label was supplied",
        ))
        ctx, entries = self.run_hook(
            orient=refusal("missing_agent_context",
                           "no agent label was supplied; set MPM_AGENT_ID or pass the agent explicitly"),
            wake=refused_wake,
            extra_env={
                "CLAUDE_PROJECT_DIR": str(self.project),
                "CLAUDE_MODEL": "claude-test-model",
                "CLAUDE_SESSION_ID": "claude-session-1",
            },
            omit_env=("MPM_AGENT_ID", "MPM_AGENT_PROJECT", "MPM_AGENT_ADDRESS"),
        )
        # Orientation refusal suppresses wake content and emits the
        # fail-closed recovery notice instead.
        self.assertIn("MPM WAKE UNVERIFIED", ctx)
        self.assertIn("missing_agent_context", ctx)
        self.assertIn("read_wake_context", ctx)
        self.assertIn("read_directives", ctx)
        self.assertNotIn("Continue the work.", ctx)
        self.assertNotIn("**Orientation:**", ctx)
        # A refused orientation must not reach the consuming wake read:
        # that call is what marks an unread handoff as read.
        self.assertEqual(len(entries), 1, f"unexpected calls: {entries}")
        orient = entries[0]
        self.assertEqual(orient["argv"][:2], ["orientation", "resolve"])
        self.assertNotIn("--agent", orient["argv"])
        for e in entries:
            self.assertNotIn("Claude", str(e["env"].get("MPM_AGENT_ID") or ""))
            self.assertNotIn("claude-test-model", str(e["env"].get("MPM_AGENT_ID") or ""))

    def test_unbound_workspace_refusal_wins_even_if_wake_line_looks_ok(self):
        ctx, entries = self.run_hook(
            orient=refusal("unbound_workspace",
                           "no operator-registered binding matches this project directory; register it with `mpm assignment bind-project`"),
            wake=GOOD_WAKE,
            extra_env={"MPM_AGENT_ID": "bravo", "CLAUDE_PROJECT_DIR": str(self.project)},
        )
        self.assertIn("MPM WAKE UNVERIFIED", ctx)
        self.assertIn("unbound_workspace", ctx)
        self.assertIn("fail closed", ctx)
        self.assertNotIn("Continue the work.", ctx)
        self.assertNotIn("**Orientation:**", ctx)
        self.assertEqual(len(entries), 1, f"unexpected calls: {entries}")
        orient = entries[0]
        self.assertEqual(orient["argv"][:2], ["orientation", "resolve"])
        self.assertIn("--project-dir", orient["argv"])

    def test_orientation_refusal_never_invokes_consuming_wake_read(self):
        ctx, entries = self.run_hook(
            orient=refusal("missing_agent_context",
                           "no agent label was supplied; set MPM_AGENT_ID or pass the agent explicitly"),
            wake=GOOD_WAKE,
            extra_env={"CLAUDE_PROJECT_DIR": str(self.project)},
            omit_env=("MPM_AGENT_ID", "MPM_AGENT_PROJECT", "MPM_AGENT_ADDRESS"),
        )
        self.assertIn("MPM WAKE UNVERIFIED", ctx)
        self.assertEqual(len(entries), 1, f"unexpected calls: {entries}")
        self.assertEqual(entries[0]["argv"][:2], ["orientation", "resolve"])
        self.assertFalse(
            any(e["argv"] and e["argv"][0] == "call" for e in entries),
            "failed orientation must not invoke read_wake_context",
        )

    def test_incomplete_binding_never_invokes_wake_or_ack(self):
        incomplete = ok_orientation()
        incomplete["address"] = ""
        ctx, entries = self.run_hook(
            orient=incomplete,
            wake=GOOD_WAKE,
            extra_env={"MPM_AGENT_ID": "bravo", "CLAUDE_PROJECT_DIR": str(self.project)},
        )
        self.assertIn("MPM WAKE UNVERIFIED", ctx)
        self.assertIn("incomplete binding", ctx)
        self.assertEqual(len(entries), 1, f"unexpected calls: {entries}")
        self.assertEqual(entries[0]["argv"][:2], ["orientation", "resolve"])

    def test_wake_orientation_mismatch_fails_closed_without_ack(self):
        mismatch = dict(GOOD_WAKE, content=GOOD_WAKE_TEXT.replace(
            "**Orientation:** bravo → project cpj-f2fe1ca0fc4475d6, address bravo (2 outstanding)",
            "**Orientation:** charlie → project cpj-9999999999999999, address charlie (0 outstanding)",
        ))
        ctx, entries = self.run_hook(
            wake=mismatch,
            extra_env={"MPM_AGENT_ID": "bravo", "CLAUDE_PROJECT_DIR": str(self.project)},
        )
        self.assertIn("MPM WAKE UNVERIFIED", ctx)
        self.assertNotIn("Continue the work.", ctx)
        self.assertEqual(len(entries), 2, f"unexpected calls: {entries}")
        self.assertFalse(any(e["argv"][:2] == ["call", "mpm_handoff"] for e in entries),
                         "mismatched wake orientation must not acknowledge a handoff")

    def test_wake_refusal_after_explicit_resolve_fails_closed_without_ack(self):
        refused = dict(GOOD_WAKE, content=GOOD_WAKE_TEXT.replace(
            "**Orientation:** bravo → project cpj-f2fe1ca0fc4475d6, address bravo (2 outstanding)",
            "**Orientation:** REFUSED missing_agent_context — synthetic",
        ))
        ctx, entries = self.run_hook(
            wake=refused,
            extra_env={"MPM_AGENT_ID": "bravo", "CLAUDE_PROJECT_DIR": str(self.project)},
        )
        self.assertIn("MPM WAKE UNVERIFIED", ctx)
        self.assertNotIn("Continue the work.", ctx)
        self.assertEqual(len(entries), 2, f"unexpected calls: {entries}")
        self.assertFalse(any(e["argv"][:2] == ["call", "mpm_handoff"] for e in entries),
                         "refused wake content must not acknowledge a handoff")

    def test_handoff_block_without_exact_id_fails_closed_without_ack(self):
        wake = {"success": True, "format": "system-prompt", "content": GOOD_WAKE_TEXT}
        ctx, entries = self.run_hook(
            wake=wake,
            extra_env={"MPM_AGENT_ID": "bravo", "CLAUDE_PROJECT_DIR": str(self.project)},
        )
        self.assertIn("MPM WAKE UNVERIFIED", ctx)
        self.assertNotIn("Continue the work.", ctx)
        self.assertEqual(len(entries), 2, f"unexpected calls: {entries}")
        self.assertFalse(any(e["argv"][:2] == ["call", "mpm_handoff"] for e in entries))

    def test_handoff_id_without_handoff_content_fails_closed_without_ack(self):
        content = GOOD_WAKE_TEXT.replace(
            "**Previous Session Handoff** (mpm-1, clean)\nContinue the work.\n",
            "",
        )
        wake = dict(GOOD_WAKE, content=content)
        ctx, entries = self.run_hook(
            wake=wake,
            extra_env={"MPM_AGENT_ID": "bravo", "CLAUDE_PROJECT_DIR": str(self.project)},
        )
        self.assertIn("MPM WAKE UNVERIFIED", ctx)
        self.assertNotIn("Continue the work.", ctx)
        self.assertEqual(len(entries), 2, f"unexpected calls: {entries}")
        self.assertFalse(any(e["argv"][:2] == ["call", "mpm_handoff"] for e in entries))

    def test_ack_failure_fails_closed(self):
        ctx, entries = self.run_hook(
            extra_env={
                "MPM_AGENT_ID": "bravo",
                "CLAUDE_PROJECT_DIR": str(self.project),
                "FAKE_ACK_RAW": json.dumps({"success": False, "error": "db locked"}),
            },
        )
        self.assertIn("MPM WAKE UNVERIFIED", ctx)
        self.assertNotIn("Continue the work.", ctx)
        self.assertEqual(len(entries), 3, f"unexpected calls: {entries}")
        self.assertEqual(entries[-1]["argv"][:2], ["call", "mpm_handoff"])

    def test_wake_failure_or_malformed_output_emits_explicit_fallback(self):
        for label, kwargs in (
            ("malformed", {"wake_raw": "this is not json"}),
            ("failure", {"wake": {"success": False, "error": "db locked"}}),
            ("empty", {"wake": {"success": True, "format": "system-prompt", "content": ""}}),
            ("missing-markers", {"wake": {"success": True, "format": "system-prompt", "content": "hello"}}),
        ):
            with self.subTest(case=label):
                if self.log.exists():
                    self.log.unlink()
                ctx, _ = self.run_hook(
                    extra_env={"MPM_AGENT_ID": "bravo", "CLAUDE_PROJECT_DIR": str(self.project)},
                    **kwargs,
                )
                self.assertIn("MPM WAKE UNVERIFIED", ctx)
                self.assertIn("fail closed", ctx)
                self.assertIn("read_wake_context", ctx)
                self.assertIn("read_directives", ctx)
                self.assertIn(
                    "No agent identity, project, assignment or authority is established",
                    ctx,
                )

    def test_missing_binary_emits_explicit_fallback_not_empty_context(self):
        ctx, _ = self.run_hook(
            extra_env={"MPM_AGENT_ID": "bravo", "MPM_BIN": str(self.tmp / "missing-mpm")},
        )
        self.assertIn("MPM WAKE UNVERIFIED", ctx)
        self.assertIn("mpm_binary_unavailable", ctx)
        self.assertIn("read_wake_context", ctx)

    def test_explicitly_empty_identity_is_passed_as_invalid_not_absent(self):
        refused_wake = dict(GOOD_WAKE, content=GOOD_WAKE_TEXT.replace(
            "**Orientation:** bravo → project cpj-f2fe1ca0fc4475d6, address bravo (2 outstanding)",
            "**Orientation:** REFUSED invalid_agent_context — the agent label must be 1..64 bytes",
        ))
        ctx, entries = self.run_hook(
            orient=refusal("invalid_agent_context", "the agent label must be 1..64 bytes"),
            wake=refused_wake,
            extra_env={"MPM_AGENT_ID": "", "CLAUDE_PROJECT_DIR": str(self.project)},
        )
        self.assertIn("invalid_agent_context", ctx)
        self.assertIn("MPM WAKE UNVERIFIED", ctx)
        self.assertNotIn("Continue the work.", ctx)
        self.assertEqual(len(entries), 1, f"unexpected calls: {entries}")
        orient = entries[0]
        self.assertEqual(orient["argv"][:2], ["orientation", "resolve"])
        self.assertIn("--agent", orient["argv"])
        self.assertEqual(orient["argv"][orient["argv"].index("--agent") + 1], "")


MUTATING_MPM_WRAPPER = r'''#!/usr/bin/env python3
import json, os, re, subprocess, sys

real = os.environ["MPM_REAL_BIN"]
argv = sys.argv[1:]
if len(argv) >= 2 and argv[0] == "call" and argv[1] == "mpm_context":
    proc = subprocess.run([real, *argv], capture_output=True, text=True)
    stdout = proc.stdout
    line = os.environ.get("MPM_TEST_WAKE_ORIENTATION_LINE")
    if line is not None:
        start = stdout.find("{")
        if start != -1:
            try:
                data = json.loads(stdout[start:])
                content = data.get("content")
                if isinstance(content, str):
                    data["content"] = re.sub(
                        r"(?m)^\*\*Orientation:\*\*.*$", lambda _m: line, content, count=1
                    )
                    stdout = json.dumps(data)
            except json.JSONDecodeError:
                pass
    inject = os.environ.get("MPM_TEST_INJECT_HANDOFF_SUMMARY")
    if inject:
        payload = json.dumps({"action": "write", "params": {"summary": inject}})
        subprocess.run(
            [real, "call", "mpm_handoff", "--payload", payload],
            capture_output=True, text=True, check=False,
        )
    sys.stdout.write(stdout)
    sys.stderr.write(proc.stderr)
    sys.exit(proc.returncode)
os.execvpe(real, [real, *argv], os.environ)
'''


class RealHandoffWakeTests(unittest.TestCase):
    """SessionStart hook against the real mpm binary and a disposable DB.

    A failed orientation must not reach the consuming wake read, so the
    unread handoff survives; a verified orientation delivers the handoff's
    summary, commitments and open questions and consumes it exactly once.
    """

    def setUp(self):
        if not (MPM_BIN.is_file() and os.access(MPM_BIN, os.X_OK)):
            self.skipTest(f"{MPM_BIN} not built; run `make build` first")
        self.tmp = Path(tempfile.mkdtemp(prefix="mpm-claude-handoff-"))
        self.addCleanup(lambda: shutil.rmtree(self.tmp, ignore_errors=True))
        self.home = self.tmp / "home"
        self.home.mkdir()
        self.workspace = self.tmp / "workspace"
        self.workspace.mkdir()
        self.project_dir = self.tmp / "project"
        self.project_dir.mkdir()
        self.project_id = "cpj-0102030405060708"
        self.base_env = {
            "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
            "HOME": str(self.home),
            "MPM_WORKSPACE": str(self.workspace),
            "MPM_SCHEDULER_DISABLED": "1",
        }
        self.mpm("assignment", "create-project", "--id", self.project_id, "--json")
        self.mpm(
            "assignment", "bind-project",
            "--project-id", self.project_id, "--dir", str(self.project_dir), "--json",
        )
        self.mpm(
            "orientation", "configure", "--agent", "bravo",
            "--project", self.project_id, "--address", "bravo", "--current", "--json",
        )
        self.mpm("call", "mpm_handoff", "--payload", json.dumps({
            "action": "write",
            "params": {
                "summary": "HANDOFF-MARKER summary",
                "commitments": ["HANDOFF-MARKER commitment"],
                "open_questions": ["HANDOFF-MARKER open question"],
            },
        }))
        self.wrapper = self.tmp / "mpm-wrapper"
        self.wrapper.write_text(MUTATING_MPM_WRAPPER, encoding="utf-8")
        self.wrapper.chmod(0o755)

    def mpm(self, *args):
        proc = subprocess.run(
            [str(MPM_BIN), *args], capture_output=True, text=True,
            env=self.base_env, timeout=60,
        )
        self.assertEqual(
            proc.returncode, 0,
            f"mpm {' '.join(args)} failed: rc={proc.returncode}\n"
            f"stdout={proc.stdout}\nstderr={proc.stderr}",
        )
        out = proc.stdout.strip()
        start = out.find("{")
        self.assertNotEqual(start, -1, f"no JSON object in output: {out!r}")
        return json.loads(out[start:])

    def unread_handoffs(self):
        res = self.mpm("call", "mpm_handoff", "--payload", json.dumps({
            "action": "list", "params": {"limit": 10, "unread": True},
        }))
        return res.get("results") or []

    def run_hook(self, extra_env):
        env = dict(self.base_env)
        env["MPM_BIN"] = str(MPM_BIN)
        env["CLAUDE_PROJECT_DIR"] = str(self.project_dir)
        env.update(extra_env)
        proc = subprocess.run(
            ["bash", str(HOOK)], capture_output=True, text=True,
            env=env, cwd=str(self.tmp), timeout=60,
        )
        self.assertEqual(proc.returncode, 0, f"hook must exit 0: {proc.stderr}")
        return json.loads(proc.stdout)["hookSpecificOutput"]["additionalContext"]

    def test_failed_orientation_preserves_unread_handoff(self):
        self.assertEqual(len(self.unread_handoffs()), 1)
        for extra in (
            {},  # missing MPM_AGENT_ID -> missing_agent_context
            {"MPM_AGENT_ID": "ghost"},  # unknown_agent
        ):
            with self.subTest(extra=extra):
                ctx = self.run_hook(extra)
                self.assertIn("MPM WAKE UNVERIFIED", ctx)
                unread = self.unread_handoffs()
                self.assertEqual(
                    len(unread), 1,
                    "failed orientation consumed the unread handoff",
                )
                self.assertEqual(unread[0]["summary"], "HANDOFF-MARKER summary")
                self.assertIsNone(unread[0].get("read_at"))

    def test_orientation_mismatch_preserves_unread_handoff(self):
        ctx = self.run_hook({
            "MPM_AGENT_ID": "bravo",
            "MPM_BIN": str(self.wrapper),
            "MPM_REAL_BIN": str(MPM_BIN),
            "MPM_TEST_WAKE_ORIENTATION_LINE":
                "**Orientation:** charlie → project cpj-9999999999999999, address charlie (0 outstanding)",
        })
        self.assertIn("MPM WAKE UNVERIFIED", ctx)
        self.assertNotIn("HANDOFF-MARKER summary", ctx)
        unread = self.unread_handoffs()
        self.assertEqual(len(unread), 1, "mismatched wake orientation consumed the handoff")
        self.assertEqual(unread[0]["summary"], "HANDOFF-MARKER summary")
        self.assertIsNone(unread[0].get("read_at"))

    def test_wake_refusal_after_explicit_resolve_preserves_unread_handoff(self):
        ctx = self.run_hook({
            "MPM_AGENT_ID": "bravo",
            "MPM_BIN": str(self.wrapper),
            "MPM_REAL_BIN": str(MPM_BIN),
            "MPM_TEST_WAKE_ORIENTATION_LINE":
                "**Orientation:** REFUSED missing_agent_context — synthetic",
        })
        self.assertIn("MPM WAKE UNVERIFIED", ctx)
        self.assertNotIn("HANDOFF-MARKER summary", ctx)
        unread = self.unread_handoffs()
        self.assertEqual(len(unread), 1, "refused wake content consumed the handoff")
        self.assertEqual(unread[0]["summary"], "HANDOFF-MARKER summary")
        self.assertIsNone(unread[0].get("read_at"))

    def test_verified_orientation_delivers_and_consumes_handoff(self):
        ctx = self.run_hook({"MPM_AGENT_ID": "bravo"})
        self.assertNotIn("MPM WAKE UNVERIFIED", ctx)
        self.assertIn(
            f"**Orientation:** bravo → project {self.project_id}, address bravo",
            ctx,
        )
        self.assertIn("**Previous Session Handoff**", ctx)
        self.assertIn("HANDOFF-MARKER summary", ctx)
        self.assertIn("HANDOFF-MARKER commitment", ctx)
        self.assertIn("HANDOFF-MARKER open question", ctx)
        self.assertEqual(
            self.unread_handoffs(), [],
            "verified orientation must consume the delivered handoff",
        )

    def test_acknowledgement_is_exact_when_new_handoff_arrives_after_preview(self):
        ctx = self.run_hook({
            "MPM_AGENT_ID": "bravo",
            "MPM_BIN": str(self.wrapper),
            "MPM_REAL_BIN": str(MPM_BIN),
            "MPM_TEST_INJECT_HANDOFF_SUMMARY": "HANDOFF-MARKER racing summary",
        })
        self.assertNotIn("MPM WAKE UNVERIFIED", ctx)
        self.assertIn("HANDOFF-MARKER summary", ctx)
        self.assertNotIn("HANDOFF-MARKER racing summary", ctx)
        unread = self.unread_handoffs()
        self.assertEqual(
            [h["summary"] for h in unread],
            ["HANDOFF-MARKER racing summary"],
            "hook must acknowledge the exact validated handoff, not a newer unread handoff",
        )


class RendererParityTests(unittest.TestCase):
    def test_checked_in_snippet_matches_renderer(self):
        canonical = CANONICAL.read_text(encoding="utf-8")
        block = RENDER.extract_canonical_block(canonical)
        adapter = next(a for a in RENDER.ADAPTERS if a["name"] == "mpm-claude-code")
        rendered = RENDER.render_all(CANONICAL, AGENT_INSTALLATION)[adapter["name"]]
        self.assertEqual(SNIPPET.read_text(encoding="utf-8"), rendered)
        self.assertEqual(adapter["tool_prefix"], "mcp__mpm__")

    def test_copy_paste_example_matches_rendered_block(self):
        canonical = CANONICAL.read_text(encoding="utf-8")
        block = RENDER.extract_canonical_block(canonical)
        adapter = next(a for a in RENDER.ADAPTERS if a["name"] == "mpm-claude-code")
        actual = RENDER.extract_copy_paste_block(
            canonical, adapter["copy_paste_outer_begin"],
            adapter["copy_paste_outer_end"], adapter["name"],
        )
        expected = RENDER.render_adapter_block(block, adapter)
        self.assertEqual(actual, expected)

    def test_claude_block_carries_current_orientation_and_icp_contract(self):
        text = SNIPPET.read_text(encoding="utf-8")
        for needle in (
            "mpm orientation resolve",
            "--project-dir",
            "ICP-001",
            "mpm pigeonhole check",
            "fail closed",
            "MPM_AGENT_ID",
            "mcp__mpm__mpm_context",
            "mcp__mpm__mpm_memory",
            "mcp__mpm__mpm_help",
        ):
            self.assertIn(needle, text)

    def test_claude_block_matches_compact_mcp_surface_and_cli_fallback(self):
        text = SNIPPET.read_text(encoding="utf-8")
        for native in (
            "mcp__mpm__mpm_memory",
            "mcp__mpm__mpm_context",
            "mcp__mpm__mpm_help",
        ):
            self.assertIn(native, text, f"missing native compact tool {native}")
        for non_native in (
            "mcp__mpm__mpm_decisions",
            "mcp__mpm__mpm_lessons",
            "mcp__mpm__mpm_evidence",
            "mcp__mpm__mpm_theories",
            "mcp__mpm__mpm_work",
            "mcp__mpm__mpm_skills",
            "mcp__mpm__mpm_references",
            "mcp__mpm__mpm_handoff",
            "mcp__mpm__mpm_orientation",
        ):
            self.assertNotIn(
                non_native, text,
                f"non-native tool {non_native} must not be taught as a native Claude Code tool",
            )
        self.assertIn("mpm call <tool> --payload", text)
        self.assertIn("mpm call mpm_orientation --payload", text)
        self.assertIn("MPM_EXPOSE_ALL_TOOLS=1", text)
        self.assertIn("compact", text.lower())


class ReconcileIntegrationTests(unittest.TestCase):
    """The reconcile manifest must never opt a fresh host in, and must
    refresh an existing MPM Claude Code integration."""

    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix="mpm-claude-reconcile-"))
        self.addCleanup(lambda: shutil.rmtree(self.tmp, ignore_errors=True))
        self.home = self.tmp / "home"
        self.home.mkdir()
        self.reconcile = AGENT_INSTALLATION / "scripts" / "reconcile_managed_blocks.py"

    def _run(self):
        env = {
            "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
            "HOME": str(self.home),
            "MPM_WORKSPACE": str(self.tmp / "workspace"),
        }
        return subprocess.run(
            [sys.executable, str(self.reconcile), "--home", str(self.home),
             "--only", "mpm-claude-code"],
            capture_output=True, text=True, env=env, timeout=60,
        )

    def test_fresh_home_is_not_opted_in(self):
        proc = self._run()
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertFalse((self.home / ".claude").exists(),
                         "a fresh home must not be opted into Claude Code")

    def test_claude_dir_without_mpm_integration_is_left_untouched(self):
        target = self.home / ".claude" / "CLAUDE.md"
        target.parent.mkdir(parents=True)
        original = "# user notes only\n"
        target.write_text(original, encoding="utf-8")
        proc = self._run()
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(target.read_text(encoding="utf-8"), original)
        self.assertFalse((self.home / ".claude" / "hooks" / "mpm-session-start").exists())

    def test_existing_integration_is_reconciled_and_hook_installed(self):
        target = self.home / ".claude" / "CLAUDE.md"
        target.parent.mkdir(parents=True)
        target.write_text(
            "# keep above\n\n"
            f"{OUTER_BEGIN}\n"
            "<!-- BEGIN MPM MANAGED BLOCK -->\nSTALE\n<!-- END MPM MANAGED BLOCK -->\n"
            f"{OUTER_END}\n\n# keep below\n",
            encoding="utf-8",
        )
        proc = self._run()
        self.assertEqual(proc.returncode, 0, proc.stderr)
        text = target.read_text(encoding="utf-8")
        self.assertIn("# keep above", text)
        self.assertIn("# keep below", text)
        self.assertNotIn("STALE", text)
        self.assertIn("mcp__mpm__mpm_context", text)
        self.assertTrue((self.home / ".claude" / "hooks" / "mpm-session-start").is_file())
        cfg = json.loads((self.home / ".claude" / "settings.json").read_text(encoding="utf-8"))
        commands = [h["command"] for e in cfg["hooks"]["SessionStart"] for h in e["hooks"]]
        self.assertTrue(any(c.endswith("/mpm-session-start") for c in commands))


if __name__ == "__main__":
    unittest.main(verbosity=2)
