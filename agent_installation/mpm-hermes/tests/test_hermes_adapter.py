#!/usr/bin/env python3
"""Regression tests for the mpm-hermes adapter.

Covers the installer (managed block, provenance, legacy replacement,
malformed-input fail-closed, hook/config merge and uninstall), the
pre_llm_call hook (first-turn gating, explicit identity/project binding,
verified wake, refusal/broken-output fail-closed fallback, provenance),
renderer parity, reconciliation and staged-runtime installation.

No test touches the operator's real ~/.hermes or ~/.mpm; everything runs
inside temporary directories.
"""

from __future__ import annotations

import importlib.machinery
import importlib.util
import json
import os
import re
import shutil
import stat
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

ADAPTER = Path(__file__).resolve().parent.parent
AGENT_INSTALLATION = ADAPTER.parent
REPO_ROOT = AGENT_INSTALLATION.parent
SCRIPTS = AGENT_INSTALLATION / "scripts"
INSTALLER = ADAPTER / "scripts" / "install_hermes_instructions.py"
HOOK = ADAPTER / "scripts" / "mpm-pre-llm-call"
SNIPPET = ADAPTER / "templates" / "HERMES.md.snippet"
CANONICAL = AGENT_INSTALLATION / "MPM_AGENT_INTEGRATION_SNIPPETS.md"
MPM_BIN = REPO_ROOT / ".build" / "bin" / "mpm"

sys.path.insert(0, str(SCRIPTS))
import block_provenance  # noqa: E402


def load_renderer():
    spec = importlib.util.spec_from_file_location(
        "render_managed_blocks_hermes_test", SCRIPTS / "render_managed_blocks.py"
    )
    assert spec and spec.loader
    mod = importlib.util.module_from_spec(spec)
    sys.modules[spec.name] = mod
    spec.loader.exec_module(mod)
    return mod


RENDER = load_renderer()
OUTER_BEGIN = "<!-- BEGIN MPM-MANAGED SECTION:hermes-instructions -->"
OUTER_END = "<!-- END MPM-MANAGED SECTION:hermes-instructions -->"


def install(scope, home, target, snippet=SNIPPET, install_hook=False, uninstall=False,
            extra_env=None, hermes_home=None):
    argv = [sys.executable, str(INSTALLER), "--scope", scope, "--home", str(home),
            "--target", str(target)]
    if hermes_home is not None:
        argv += ["--hermes-home", str(hermes_home)]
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
    env.pop("HERMES_HOME", None)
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
    adapter = next(a for a in RENDER.ADAPTERS if a["name"] == "mpm-hermes")
    rendered = RENDER.render_adapter_block(block, adapter)
    snippet = RENDER.compose_snippet(rendered, adapter["header"], adapter["footer"])
    return f'{OUTER_BEGIN}\n{snippet}{OUTER_END}\n'


class InstallerBlockTests(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix="mpm-hermes-installer-"))
        self.addCleanup(lambda: shutil.rmtree(self.tmp, ignore_errors=True))
        self.home = self.tmp / "home"
        self.home.mkdir()
        self.target = self.home / ".mpm" / ".hermes.md"

    def test_fresh_install_matches_canonical_render_and_stamps_provenance(self):
        proc = install("user", self.home, self.target)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        text = self.target.read_text(encoding="utf-8")
        section = managed_section(text)
        self.assertEqual(
            block_provenance.strip_provenance(section).rstrip("\n"),
            block_provenance.strip_provenance(expected_managed_block()).rstrip("\n"),
            "installed managed section must match the canonical Hermes render",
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
        backups_before = sorted(p.name for p in self.target.parent.glob(".hermes.md.bak*"))

        second = install("user", self.home, self.target)
        self.assertEqual(second.returncode, 0, second.stderr)
        self.assertEqual(self.target.read_text(encoding="utf-8"), content_after_first,
                         "a repeated install must be a byte-stable no-op")
        backups_after = sorted(p.name for p in self.target.parent.glob(".hermes.md.bak*"))
        self.assertEqual(backups_before, backups_after)

    def test_stale_hermes_block_is_refreshed_without_duplication(self):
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

    def test_legacy_hermes_anchors_are_migrated(self):
        for begin, end in (
            ("<!-- BEGIN MPM-MANAGED BLOCK:mpm-hermes -->",
             "<!-- END MPM-MANAGED BLOCK:mpm-hermes -->"),
            ("<!-- BEGIN MPM MANAGED BLOCK:hermes-mpm -->",
             "<!-- END MPM MANAGED BLOCK:hermes-mpm -->"),
        ):
            with self.subTest(begin=begin):
                self.target.parent.mkdir(parents=True, exist_ok=True)
                self.target.write_text(
                    "# keep above\n\n"
                    f"{begin}\n<!-- BEGIN MPM MANAGED BLOCK -->\nOLD\n"
                    f"<!-- END MPM MANAGED BLOCK -->\n{end}\n\n# keep below\n",
                    encoding="utf-8",
                )
                proc = install("user", self.home, self.target)
                self.assertEqual(proc.returncode, 0, proc.stderr)
                text = self.target.read_text(encoding="utf-8")
                self.assertIn("# keep above", text)
                self.assertIn("# keep below", text)
                self.assertNotIn("OLD", text)
                self.assertEqual(text.count(OUTER_BEGIN), 1)
                self.assertEqual(text.count(begin), 0)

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

    def test_project_scope_target_is_written_where_hermes_loads_it(self):
        project = self.tmp / "project"
        project.mkdir()
        target = project / ".hermes.md"
        proc = install("project", self.home, target, install_hook=True)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertTrue(target.is_file(), "project-scope .hermes.md was not written")
        text = target.read_text(encoding="utf-8")
        self.assertIn(OUTER_BEGIN, text)
        self.assertIn("mcp__mpm__mpm_context", text)
        self.assertFalse(
            (self.home / ".mpm" / ".hermes.md").exists(),
            "project scope must not write the MPM-workspace block",
        )

    def test_docs_stop_describing_mpm_target_as_global_user_scope(self):
        readme = (ADAPTER / "README.md").read_text(encoding="utf-8")
        self.assertIn("no global user-level `.hermes.md`", readme)
        self.assertIn("MPM workspace scope", readme)
        self.assertIn("not a general user-scope block", readme)
        self.assertIn("--scope project", readme)
        wrapper = (ADAPTER / "install.sh").read_text(encoding="utf-8")
        self.assertIn("no global user-level .hermes.md", wrapper)
        self.assertIn("MPM workspace scope", wrapper)


class InstallerHookTests(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix="mpm-hermes-hook-install-"))
        self.addCleanup(lambda: shutil.rmtree(self.tmp, ignore_errors=True))
        self.home = self.tmp / "home"
        self.home.mkdir()
        self.target = self.home / ".mpm" / ".hermes.md"
        self.config = self.home / ".hermes" / "config.yaml"
        self.installed_hook = self.home / ".hermes" / "agent-hooks" / "mpm-pre-llm-call"

    def test_install_hook_materializes_script_and_merges_config_preserving_others(self):
        self.config.parent.mkdir(parents=True)
        seed = (
            "# operator comment stays\n"
            "model: some-model\n"
            "hooks:\n"
            "  pre_llm_call:\n"
            "    - command: /usr/bin/other-hook\n"
            "      timeout: 5\n"
            "  on_session_end:\n"
            "    - command: /usr/bin/end-hook\n"
            "theme: dark\n"
        )
        self.config.write_text(seed, encoding="utf-8")
        proc = install("user", self.home, self.target, install_hook=True)
        self.assertEqual(proc.returncode, 0, proc.stderr)

        self.assertTrue(self.installed_hook.is_file())
        self.assertEqual(self.installed_hook.read_bytes(), HOOK.read_bytes())
        self.assertTrue(os.access(self.installed_hook, os.X_OK))

        text = self.config.read_text(encoding="utf-8")
        self.assertIn("# operator comment stays", text)
        self.assertIn("model: some-model", text)
        self.assertIn("theme: dark", text)
        self.assertIn("/usr/bin/other-hook", text)
        self.assertIn("/usr/bin/end-hook", text)
        self.assertEqual(text.count(os.path.abspath(self.installed_hook)), 1)
        self.assertIn(f"- command: {os.path.abspath(self.installed_hook)}", text)
        self.assertIn("timeout: 45", text)

        before = self.config.read_bytes()
        second = install("user", self.home, self.target, install_hook=True)
        self.assertEqual(second.returncode, 0, second.stderr)
        self.assertEqual(self.config.read_bytes(), before, "hook registration must be idempotent")
        backups = sorted(p.name for p in self.config.parent.glob("config.yaml.bak*"))
        self.assertEqual(len(backups), 1)

    def test_fresh_config_is_created_with_hook(self):
        proc = install("user", self.home, self.target, install_hook=True)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        text = self.config.read_text(encoding="utf-8")
        self.assertIn("hooks:\n  pre_llm_call:\n", text)
        self.assertIn(os.path.abspath(self.installed_hook), text)

    def test_unsupported_config_shape_fails_closed_without_overwriting(self):
        self.config.parent.mkdir(parents=True)
        broken = "hooks: [not-a-mapping]\n"
        self.config.write_text(broken, encoding="utf-8")
        proc = install("user", self.home, self.target, install_hook=True)
        self.assertEqual(proc.returncode, 2)
        self.assertEqual(self.config.read_text(encoding="utf-8"), broken)
        self.assertFalse(self.installed_hook.exists(),
                         "unsupported config must fail before the hook script is written")
        self.assertFalse(self.target.exists(),
                         "unsupported config must fail before .hermes.md is written")

    def test_flow_and_quoted_top_level_shapes_fail_closed(self):
        cases = {
            "empty flow document": "{}\n",
            "flow mapping": "{model: x}\n",
            "quoted hooks key": '"hooks": {}\n',
            "single-quoted hooks key": "'hooks': {}\n",
            "doc marker plus flow mapping": "---\n{model: x}\n",
            "top-level sequence": "- a\n",
        }
        for label, text in cases.items():
            with self.subTest(shape=label):
                self.config.parent.mkdir(parents=True, exist_ok=True)
                self.config.write_text(text, encoding="utf-8")
                if self.target.exists():
                    self.target.unlink()
                if self.installed_hook.exists():
                    self.installed_hook.unlink()
                proc = install("user", self.home, self.target, install_hook=True)
                self.assertEqual(
                    proc.returncode, 2,
                    f"{label}: must fail closed; stdout={proc.stdout} stderr={proc.stderr}",
                )
                self.assertEqual(self.config.read_text(encoding="utf-8"), text)
                self.assertFalse(self.installed_hook.exists(),
                                 f"{label}: must fail before hook script write")
                self.assertFalse(self.target.exists(),
                                 f"{label}: must fail before block write")

    def test_empty_flow_hooks_mapping_and_inline_empty_list_are_upgraded_safely(self):
        for label, seed in (
            ("hooks: {}", "hooks: {}\nmodel: x\n"),
            ("pre_llm_call: []", "model: x\nhooks:\n  pre_llm_call: []\n"),
        ):
            with self.subTest(shape=label):
                self.config.parent.mkdir(parents=True, exist_ok=True)
                self.config.write_text(seed, encoding="utf-8")
                if self.target.exists():
                    self.target.unlink()
                if self.installed_hook.exists():
                    self.installed_hook.unlink()
                proc = install("user", self.home, self.target, install_hook=True)
                self.assertEqual(proc.returncode, 0, proc.stderr)
                text = self.config.read_text(encoding="utf-8")
                self.assertIn("model: x", text)
                self.assertIn("pre_llm_call:", text)
                self.assertIn(os.path.abspath(self.installed_hook), text)
                self.assertNotIn("hooks: {}", text)
                self.assertNotIn("pre_llm_call: []", text)

    def test_review_yaml_shapes_fail_closed_without_data_loss(self):
        """Exact YAML shapes from the PR #369 re-review must fail closed."""
        cases = {
            "quoted hooks.pre_llm_call key": (
                'hooks:\n  "pre_llm_call":\n    - command: /other\n'
            ),
            "quoted command field in hook entry": (
                'hooks:\n  pre_llm_call:\n    - "command": /tmp/hook\n'
            ),
            "YAML document-end marker": "model: x\n...\n",
        }
        for label, text in cases.items():
            with self.subTest(shape=label):
                self.config.parent.mkdir(parents=True, exist_ok=True)
                self.config.write_text(text, encoding="utf-8")
                if self.target.exists():
                    self.target.unlink()
                if self.installed_hook.exists():
                    self.installed_hook.unlink()
                proc = install("user", self.home, self.target, install_hook=True)
                self.assertEqual(
                    proc.returncode, 2,
                    f"{label}: must fail closed; stdout={proc.stdout} stderr={proc.stderr}",
                )
                self.assertEqual(self.config.read_text(encoding="utf-8"), text)
                self.assertFalse(self.installed_hook.exists(),
                                 f"{label}: must fail before hook script write")
                self.assertFalse(self.target.exists(),
                                 f"{label}: must fail before block write")

    def test_yaml_boundary_bypasses_fail_closed_without_data_loss(self):
        """All reported YAML boundary bypasses must fail closed untouched."""
        cases = {
            "top-level merge key with anchor": (
                "defaults: &d\n"
                "  hooks:\n"
                "    pre_llm_call:\n"
                "      - command: /other\n"
                "<<: *d\n"
            ),
            "hooks-level merge key with anchor": (
                "common: &c\n"
                "  pre_llm_call:\n"
                "    - command: /other\n"
                "hooks:\n"
                "  <<: *c\n"
            ),
            "escaped double-quoted nested key": (
                'hooks:\n  "pre_llm_\\x63all":\n    - command: /other\n'
            ),
            "escaped double-quoted top-level key": (
                '"hook\\x73":\n  pre_llm_call:\n    - command: /other\n'
            ),
            "escaped double-quoted hook entry key": (
                'hooks:\n  pre_llm_call:\n    - "comm\\x61nd": /tmp/hook\n'
            ),
            "merge key without anchor": (
                "hooks:\n  <<: {pre_llm_call: []}\n"
            ),
            "explicit nested complex key": (
                "hooks:\n  ? pre_llm_call\n  : - command: /other\n"
            ),
        }
        for label, text in cases.items():
            with self.subTest(shape=label):
                self.config.parent.mkdir(parents=True, exist_ok=True)
                self.config.write_text(text, encoding="utf-8")
                if self.target.exists():
                    self.target.unlink()
                if self.installed_hook.exists():
                    self.installed_hook.unlink()
                proc = install("user", self.home, self.target, install_hook=True)
                self.assertEqual(
                    proc.returncode, 2,
                    f"{label}: must fail closed; stdout={proc.stdout} stderr={proc.stderr}",
                )
                self.assertEqual(self.config.read_text(encoding="utf-8"), text)
                self.assertFalse(self.installed_hook.exists(),
                                 f"{label}: must fail before hook script write")
                self.assertFalse(self.target.exists(),
                                 f"{label}: must fail before block write")

    def test_review_validation_defects_fail_closed_before_writes(self):
        """Inline doc-start content, repeated '---', and tab indent fail
        closed before any filesystem writes."""
        cases = {
            "inline document-start flow mapping": (
                "--- {hooks: {pre_llm_call: [{command: /other}]}}\n"
            ),
            "inline document-start flow sequence": "--- [1, 2]\n",
            "inline document-start scalar": '--- "scalar"\n',
            "inline document-start tag": "--- !!map\n",
            "repeated document-start markers": (
                "---\n"
                "---\n"
                "hooks:\n"
                "  pre_llm_call:\n"
                "    - command: /other\n"
            ),
            "leading tab indentation": "\tmodel: x\n",
            "leading spaces then tab indentation": "  \tmodel: x\n",
        }

        def snapshot():
            return sorted(
                (
                    str(path.relative_to(self.home)),
                    path.is_dir(),
                    b"" if path.is_dir() else path.read_bytes(),
                )
                for path in self.home.rglob("*")
            )

        for label, text in cases.items():
            with self.subTest(shape=label):
                self.config.parent.mkdir(parents=True, exist_ok=True)
                self.config.write_text(text, encoding="utf-8")
                if self.target.exists():
                    self.target.unlink()
                if self.installed_hook.exists():
                    self.installed_hook.unlink()
                before = snapshot()
                proc = install("user", self.home, self.target, install_hook=True)
                self.assertEqual(
                    proc.returncode, 2,
                    f"{label}: must fail closed; stdout={proc.stdout} stderr={proc.stderr}",
                )
                self.assertEqual(
                    snapshot(), before,
                    f"{label}: rejection must happen before any filesystem write",
                )
                self.assertEqual(self.config.read_text(encoding="utf-8"), text)

    def test_supported_yaml_boundary_preserves_existing_configuration(self):
        seed = (
            "---\n"
            "# operator comment\n"
            'model: "provider:model"\n'
            "platform_toolsets:\n"
            "  disabled: []\n"
            "description: |\n"
            "  literal text with <<: *alias and \"quotes\" and ? marker\n"
            "  second line\n"
            "hooks:\n"
            "  pre_llm_call:\n"
            "    - command: /usr/bin/other-hook\n"
            "      timeout: 10\n"
            "  extra_hook:\n"
            "    nested: value\n"
        )
        self.config.parent.mkdir(parents=True, exist_ok=True)
        self.config.write_text(seed, encoding="utf-8")
        proc = install("user", self.home, self.target, install_hook=True)
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        text = self.config.read_text(encoding="utf-8")
        self.assertIn("# operator comment\n", text)
        self.assertIn('model: "provider:model"\n', text)
        self.assertIn("  disabled: []\n", text)
        self.assertIn(
            "  literal text with <<: *alias and \"quotes\" and ? marker\n", text
        )
        self.assertIn("    - command: /usr/bin/other-hook\n", text)
        self.assertIn("      timeout: 10\n", text)
        self.assertIn("  extra_hook:\n    nested: value\n", text)
        self.assertIn(f"- command: {os.path.abspath(self.installed_hook)}\n", text)
        self.assertIn("timeout: 45", text)

    def test_hermes_home_env_is_honored_by_direct_installer(self):
        custom = self.tmp / "custom-hermes"
        proc = install(
            "user", self.home, self.target, install_hook=True,
            extra_env={"HERMES_HOME": str(custom)},
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertTrue((custom / "agent-hooks" / "mpm-pre-llm-call").is_file())
        self.assertTrue((custom / "config.yaml").is_file())
        self.assertFalse((self.home / ".hermes").exists(),
                         "HERMES_HOME must win over <home>/.hermes")

    def test_explicit_hermes_home_argument_wins_over_env(self):
        explicit = self.tmp / "explicit-hermes"
        env_home = self.tmp / "env-hermes"
        proc = install(
            "user", self.home, self.target, install_hook=True,
            hermes_home=explicit,
            extra_env={"HERMES_HOME": str(env_home)},
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertTrue((explicit / "config.yaml").is_file())
        self.assertFalse(env_home.exists())

    def test_hook_uninstall_removes_only_our_hook_and_preserves_other_hooks(self):
        self.config.parent.mkdir(parents=True)
        seed = (
            "hooks:\n"
            "  pre_llm_call:\n"
            "    - command: /usr/bin/other-hook\n"
            "      timeout: 5\n"
            "  on_session_end:\n"
            "    - command: /usr/bin/end-hook\n"
        )
        self.config.write_text(seed, encoding="utf-8")
        self.assertEqual(install("user", self.home, self.target, install_hook=True).returncode, 0)
        proc = install("user", self.home, self.target, install_hook=True, uninstall=True)
        self.assertEqual(proc.returncode, 0, proc.stderr)
        text = self.config.read_text(encoding="utf-8")
        self.assertIn("/usr/bin/other-hook", text)
        self.assertIn("/usr/bin/end-hook", text)
        self.assertNotIn(os.path.abspath(self.installed_hook), text)
        self.assertFalse(self.installed_hook.exists())

    def test_install_sh_wrapper_writes_user_scope_block_and_hook(self):
        env = os.environ.copy()
        env["HOME"] = str(self.home)
        env.pop("HERMES_HOME", None)
        proc = subprocess.run(
            ["bash", str(ADAPTER / "install.sh")],
            capture_output=True, text=True, env=env, timeout=30,
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertTrue(self.target.is_file())
        self.assertTrue(self.installed_hook.is_file())
        self.assertTrue(self.config.is_file())


FAKE_MPM = r'''#!/usr/bin/env python3
import json, os, sys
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
        "success": True, "status": "ok", "agent_id": "hermes",
        "project_id": "cpj-f2fe1ca0fc4475d6", "address": "hermes",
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
    "**Orientation:** hermes → project cpj-f2fe1ca0fc4475d6, address hermes (2 outstanding)\n"
    "**Active Directives (1):** headlines are discovery, not full instruction text\n"
    "  - ICP-001: ICP-001 — Gateway-Aware Institutional Correspondence Protocol\n"
    "**Previous Session Handoff** (mpm-1, clean)\n"
    "Continue the work.\n"
)
GOOD_WAKE = {
    "success": True, "format": "system-prompt",
    "content": GOOD_WAKE_TEXT, "handoff_id": GOOD_WAKE_HANDOFF_ID,
}


def make_payload(*, is_first_turn=True, cwd="/tmp/project", session_id="20261225_120000_ab12cd",
                 model="some-other-model", event="pre_llm_call"):
    return {
        "hook_event_name": event,
        "tool_name": None,
        "tool_input": None,
        "session_id": session_id,
        "cwd": cwd,
        "profile": "default",
        "extra": {
            "is_first_turn": is_first_turn,
            "platform": "cli",
            "model": model,
            "user_message": "hello",
            "conversation_history": [] if is_first_turn else [{"role": "user", "content": "hello"}],
            "task_id": "task-1",
            "turn_id": "turn-1",
            "kanban_task_id": "",
            "telemetry_schema_version": "hermes.observer.v1",
        },
    }


class HookTests(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix="mpm-hermes-hook-test-"))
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

    def run_hook(self, *, payload=None, orient=ok_orientation(), wake=GOOD_WAKE,
                 orient_raw=None, wake_raw=None, orient_exit=0, wake_exit=0,
                 extra_env=None, omit_env=(), raw_stdin=None):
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
        if payload is None:
            payload = make_payload(cwd=str(self.project))
        stdin = raw_stdin if raw_stdin is not None else json.dumps(payload)
        proc = subprocess.run(
            [str(HOOK)], input=stdin, capture_output=True, text=True, env=env,
            cwd=str(self.cwd), timeout=30,
        )
        self.assertEqual(proc.returncode, 0, f"hook must exit 0: stderr={proc.stderr}")
        out = json.loads(proc.stdout)
        entries = []
        if self.log.exists():
            entries = [json.loads(line) for line in self.log.read_text().splitlines() if line]
        return out, entries

    def test_verified_first_turn_wake_uses_explicit_identity_binding_and_provenance(self):
        out, entries = self.run_hook(extra_env={
            "MPM_AGENT_ID": "hermes",
            "MPM_AGENT_ADDRESS": "hermes",
        })
        self.assertEqual(out.get("context"), GOOD_WAKE_TEXT)
        self.assertNotIn("UNVERIFIED", out.get("context", ""))
        self.assertEqual(len(entries), 3, f"unexpected calls: {entries}")
        orient, wake, ack = entries
        self.assertEqual(orient["argv"][:2], ["orientation", "resolve"])
        self.assertIn("--agent", orient["argv"])
        self.assertEqual(orient["argv"][orient["argv"].index("--agent") + 1], "hermes")
        self.assertIn("--project-dir", orient["argv"])
        self.assertEqual(
            orient["argv"][orient["argv"].index("--project-dir") + 1], str(self.project)
        )
        self.assertEqual(orient["cwd"], str(self.workspace))
        self.assertEqual(wake["argv"][:2], ["call", "mpm_context"])
        wake_payload = json.loads(wake["argv"][wake["argv"].index("--payload") + 1])
        self.assertEqual(wake_payload["action"], "read_wake_context")
        self.assertIs(wake_payload["params"].get("read_only"), True)
        self.assertEqual(wake["env"]["MPM_AGENT_ID"], "hermes")
        self.assertEqual(wake["env"]["MPM_AGENT_PROJECT"], "cpj-f2fe1ca0fc4475d6")
        self.assertEqual(wake["env"]["MPM_AGENT_ADDRESS"], "hermes")
        self.assertEqual(wake["env"]["MPM_PROVENANCE_FRAMEWORK"], "hermes")
        self.assertEqual(wake["env"]["MPM_FRAMEWORK"], "hermes")
        self.assertEqual(wake["env"]["MPM_PROVENANCE_MODEL"], "some-other-model")
        self.assertEqual(
            wake["env"]["MPM_PROVENANCE_FRAMEWORK_SESSION_ID"], "20261225_120000_ab12cd"
        )
        self.assertEqual(
            orient["env"]["MPM_PROVENANCE_FRAMEWORK_SESSION_ID"], "20261225_120000_ab12cd"
        )
        self.assertEqual(
            ack["env"]["MPM_PROVENANCE_FRAMEWORK_SESSION_ID"], "20261225_120000_ab12cd"
        )
        self.assertEqual(orient["env"]["MPM_PROVENANCE_FRAMEWORK"], "hermes")
        self.assertEqual(ack["env"]["MPM_PROVENANCE_FRAMEWORK"], "hermes")
        self.assertIsNone(wake["env"]["MPM_PROVENANCE_PARENT_INVOCATION_ID"])
        self.assertEqual(ack["argv"][:2], ["call", "mpm_handoff"])
        ack_payload = json.loads(ack["argv"][ack["argv"].index("--payload") + 1])
        self.assertEqual(ack_payload["action"], "read")
        self.assertEqual(ack_payload["params"].get("handoff_id"), GOOD_WAKE_HANDOFF_ID)
        self.assertIs(ack_payload["params"].get("mark_read"), True)
        self.assertNotEqual(orient["cwd"], str(self.cwd),
                            "cwd must not be used as workspace or identity")

    def test_identity_is_independent_of_model(self):
        out, entries = self.run_hook(
            payload=make_payload(cwd=str(self.project), model="totally-different-model"),
            extra_env={"MPM_AGENT_ID": "hermes", "MPM_AGENT_ADDRESS": "hermes"},
        )
        self.assertEqual(out.get("context"), GOOD_WAKE_TEXT)
        self.assertEqual(entries[0]["env"]["MPM_AGENT_ID"], "hermes")
        self.assertEqual(entries[0]["env"]["MPM_PROVENANCE_MODEL"], "totally-different-model")

    def test_non_first_turn_emits_empty_object_and_makes_no_calls(self):
        out, entries = self.run_hook(
            payload=make_payload(is_first_turn=False, cwd=str(self.project)),
            extra_env={"MPM_AGENT_ID": "hermes"},
        )
        self.assertEqual(out, {})
        self.assertEqual(entries, [], "non-first turn must not call MPM")

    def test_resumed_session_with_history_is_not_reinjected(self):
        out, entries = self.run_hook(
            payload=make_payload(is_first_turn=False, cwd=str(self.project)),
            extra_env={"MPM_AGENT_ID": "hermes"},
        )
        self.assertEqual(out, {})
        self.assertEqual(entries, [])

    def test_unrelated_event_emits_empty_object(self):
        out, entries = self.run_hook(
            payload=make_payload(event="on_session_end", cwd=str(self.project)),
            extra_env={"MPM_AGENT_ID": "hermes"},
        )
        self.assertEqual(out, {})
        self.assertEqual(entries, [])

    def test_malformed_payload_fails_closed(self):
        out, entries = self.run_hook(raw_stdin="not json", extra_env={"MPM_AGENT_ID": "hermes"})
        self.assertIn("MPM WAKE UNVERIFIED", out.get("context", ""))
        self.assertEqual(entries, [])

    def test_missing_identity_is_never_inferred_and_is_reported_fail_closed(self):
        refused_wake = dict(GOOD_WAKE, content=GOOD_WAKE_TEXT.replace(
            "**Orientation:** hermes → project cpj-f2fe1ca0fc4475d6, address hermes (2 outstanding)",
            "**Orientation:** REFUSED missing_agent_context — no agent label was supplied",
        ))
        out, entries = self.run_hook(
            orient=refusal("missing_agent_context",
                           "no agent label was supplied; set MPM_AGENT_ID or pass the agent explicitly"),
            wake=refused_wake,
            omit_env=("MPM_AGENT_ID", "MPM_AGENT_PROJECT", "MPM_AGENT_ADDRESS"),
        )
        ctx = out.get("context", "")
        self.assertIn("MPM WAKE UNVERIFIED", ctx)
        self.assertIn("missing_agent_context", ctx)
        self.assertIn("read_wake_context", ctx)
        self.assertIn("read_directives", ctx)
        self.assertNotIn("Continue the work.", ctx)
        self.assertNotIn("**Orientation:**", ctx)
        self.assertEqual(len(entries), 1, f"unexpected calls: {entries}")
        orient = entries[0]
        self.assertEqual(orient["argv"][:2], ["orientation", "resolve"])
        self.assertNotIn("--agent", orient["argv"])
        for e in entries:
            self.assertNotIn("some-other-model", str(e["env"].get("MPM_AGENT_ID") or ""))

    def test_unbound_workspace_refusal_wins_even_if_wake_line_looks_ok(self):
        out, entries = self.run_hook(
            orient=refusal("unbound_workspace",
                           "no operator-registered binding matches this project directory; register it with `mpm assignment bind-project`"),
            wake=GOOD_WAKE,
            extra_env={"MPM_AGENT_ID": "hermes"},
        )
        ctx = out.get("context", "")
        self.assertIn("MPM WAKE UNVERIFIED", ctx)
        self.assertIn("unbound_workspace", ctx)
        self.assertIn("fail closed", ctx)
        self.assertNotIn("Continue the work.", ctx)
        self.assertEqual(len(entries), 1, f"unexpected calls: {entries}")
        orient = entries[0]
        self.assertEqual(orient["argv"][:2], ["orientation", "resolve"])
        self.assertIn("--project-dir", orient["argv"])

    def test_conflicting_identity_assertion_fails_closed_without_consuming(self):
        out, entries = self.run_hook(
            orient=refusal("conflicting_binding",
                           "the explicit project conflicts with the registered binding"),
            wake=GOOD_WAKE,
            extra_env={
                "MPM_AGENT_ID": "hermes",
                "MPM_AGENT_PROJECT": "cpj-9999999999999999",
            },
        )
        ctx = out.get("context", "")
        self.assertIn("MPM WAKE UNVERIFIED", ctx)
        self.assertIn("conflicting_binding", ctx)
        self.assertNotIn("Continue the work.", ctx)
        self.assertEqual(len(entries), 1, f"unexpected calls: {entries}")
        self.assertEqual(entries[0]["argv"][:2], ["orientation", "resolve"])

    def test_orientation_refusal_never_invokes_consuming_wake_read(self):
        out, entries = self.run_hook(
            orient=refusal("missing_agent_context",
                           "no agent label was supplied; set MPM_AGENT_ID or pass the agent explicitly"),
            wake=GOOD_WAKE,
            omit_env=("MPM_AGENT_ID", "MPM_AGENT_PROJECT", "MPM_AGENT_ADDRESS"),
        )
        self.assertIn("MPM WAKE UNVERIFIED", out.get("context", ""))
        self.assertEqual(len(entries), 1, f"unexpected calls: {entries}")
        self.assertEqual(entries[0]["argv"][:2], ["orientation", "resolve"])
        self.assertFalse(any(e["argv"] and e["argv"][0] == "call" for e in entries))

    def test_incomplete_binding_never_invokes_wake_or_ack(self):
        incomplete = ok_orientation()
        incomplete["address"] = ""
        out, entries = self.run_hook(
            orient=incomplete, wake=GOOD_WAKE,
            extra_env={"MPM_AGENT_ID": "hermes"},
        )
        self.assertIn("MPM WAKE UNVERIFIED", out.get("context", ""))
        self.assertIn("incomplete binding", out.get("context", ""))
        self.assertEqual(len(entries), 1, f"unexpected calls: {entries}")
        self.assertEqual(entries[0]["argv"][:2], ["orientation", "resolve"])

    def test_wake_orientation_mismatch_fails_closed_without_ack(self):
        mismatch = dict(GOOD_WAKE, content=GOOD_WAKE_TEXT.replace(
            "**Orientation:** hermes → project cpj-f2fe1ca0fc4475d6, address hermes (2 outstanding)",
            "**Orientation:** charlie → project cpj-9999999999999999, address charlie (0 outstanding)",
        ))
        out, entries = self.run_hook(
            wake=mismatch, extra_env={"MPM_AGENT_ID": "hermes"},
        )
        self.assertIn("MPM WAKE UNVERIFIED", out.get("context", ""))
        self.assertNotIn("Continue the work.", out.get("context", ""))
        self.assertEqual(len(entries), 2, f"unexpected calls: {entries}")
        self.assertFalse(any(e["argv"][:2] == ["call", "mpm_handoff"] for e in entries))

    def test_wake_refusal_after_explicit_resolve_fails_closed_without_ack(self):
        refused = dict(GOOD_WAKE, content=GOOD_WAKE_TEXT.replace(
            "**Orientation:** hermes → project cpj-f2fe1ca0fc4475d6, address hermes (2 outstanding)",
            "**Orientation:** REFUSED missing_agent_context — synthetic",
        ))
        out, entries = self.run_hook(
            wake=refused, extra_env={"MPM_AGENT_ID": "hermes"},
        )
        self.assertIn("MPM WAKE UNVERIFIED", out.get("context", ""))
        self.assertNotIn("Continue the work.", out.get("context", ""))
        self.assertEqual(len(entries), 2, f"unexpected calls: {entries}")
        self.assertFalse(any(e["argv"][:2] == ["call", "mpm_handoff"] for e in entries))

    def test_handoff_block_without_exact_id_fails_closed_without_ack(self):
        wake = {"success": True, "format": "system-prompt", "content": GOOD_WAKE_TEXT}
        out, entries = self.run_hook(wake=wake, extra_env={"MPM_AGENT_ID": "hermes"})
        self.assertIn("MPM WAKE UNVERIFIED", out.get("context", ""))
        self.assertNotIn("Continue the work.", out.get("context", ""))
        self.assertEqual(len(entries), 2, f"unexpected calls: {entries}")
        self.assertFalse(any(e["argv"][:2] == ["call", "mpm_handoff"] for e in entries))

    def test_handoff_id_without_handoff_content_fails_closed_without_ack(self):
        content = GOOD_WAKE_TEXT.replace(
            "**Previous Session Handoff** (mpm-1, clean)\nContinue the work.\n", ""
        )
        wake = dict(GOOD_WAKE, content=content)
        out, entries = self.run_hook(wake=wake, extra_env={"MPM_AGENT_ID": "hermes"})
        self.assertIn("MPM WAKE UNVERIFIED", out.get("context", ""))
        self.assertNotIn("Continue the work.", out.get("context", ""))
        self.assertEqual(len(entries), 2, f"unexpected calls: {entries}")
        self.assertFalse(any(e["argv"][:2] == ["call", "mpm_handoff"] for e in entries))

    def test_ack_failure_fails_closed(self):
        out, entries = self.run_hook(
            extra_env={
                "MPM_AGENT_ID": "hermes",
                "FAKE_ACK_RAW": json.dumps({"success": False, "error": "db locked"}),
            },
        )
        self.assertIn("MPM WAKE UNVERIFIED", out.get("context", ""))
        self.assertNotIn("Continue the work.", out.get("context", ""))
        self.assertEqual(len(entries), 3, f"unexpected calls: {entries}")
        self.assertEqual(entries[-1]["argv"][:2], ["call", "mpm_handoff"])

    def test_nonzero_ack_exit_with_success_json_fails_closed(self):
        out, entries = self.run_hook(
            extra_env={
                "MPM_AGENT_ID": "hermes",
                "FAKE_ACK_EXIT": "1",
            },
        )
        self.assertIn("MPM WAKE UNVERIFIED", out.get("context", ""))
        self.assertNotIn("Continue the work.", out.get("context", ""))
        self.assertEqual(len(entries), 3, f"unexpected calls: {entries}")
        self.assertEqual(entries[-1]["argv"][:2], ["call", "mpm_handoff"])

    def test_nonzero_wake_exit_with_success_json_fails_closed(self):
        out, entries = self.run_hook(
            extra_env={
                "MPM_AGENT_ID": "hermes",
                "FAKE_WAKE_EXIT": "1",
            },
        )
        self.assertIn("MPM WAKE UNVERIFIED", out.get("context", ""))
        self.assertNotIn("Continue the work.", out.get("context", ""))
        self.assertEqual(len(entries), 2, f"unexpected calls: {entries}")
        self.assertFalse(any(e["argv"][:2] == ["call", "mpm_handoff"] for e in entries))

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
                out, _ = self.run_hook(extra_env={"MPM_AGENT_ID": "hermes"}, **kwargs)
                ctx = out.get("context", "")
                self.assertIn("MPM WAKE UNVERIFIED", ctx)
                self.assertIn("fail closed", ctx)
                self.assertIn("read_wake_context", ctx)
                self.assertIn("read_directives", ctx)
                self.assertIn(
                    "No agent identity, project, assignment or authority is established",
                    ctx,
                )

    def test_missing_binary_emits_explicit_fallback_not_empty_context(self):
        out, _ = self.run_hook(
            extra_env={"MPM_AGENT_ID": "hermes", "MPM_BIN": str(self.tmp / "missing-mpm")},
        )
        ctx = out.get("context", "")
        self.assertIn("MPM WAKE UNVERIFIED", ctx)
        self.assertIn("mpm_binary_unavailable", ctx)
        self.assertIn("read_wake_context", ctx)

    def test_explicitly_empty_identity_is_passed_as_invalid_not_absent(self):
        refused_wake = dict(GOOD_WAKE, content=GOOD_WAKE_TEXT.replace(
            "**Orientation:** hermes → project cpj-f2fe1ca0fc4475d6, address hermes (2 outstanding)",
            "**Orientation:** REFUSED invalid_agent_context — the agent label must be 1..64 bytes",
        ))
        out, entries = self.run_hook(
            orient=refusal("invalid_agent_context", "the agent label must be 1..64 bytes"),
            wake=refused_wake,
            extra_env={"MPM_AGENT_ID": ""},
        )
        ctx = out.get("context", "")
        self.assertIn("invalid_agent_context", ctx)
        self.assertIn("MPM WAKE UNVERIFIED", ctx)
        self.assertNotIn("Continue the work.", ctx)
        self.assertEqual(len(entries), 1, f"unexpected calls: {entries}")
        orient = entries[0]
        self.assertEqual(orient["argv"][:2], ["orientation", "resolve"])
        self.assertIn("--agent", orient["argv"])
        self.assertEqual(orient["argv"][orient["argv"].index("--agent") + 1], "")


class BudgetAndDeadlineTests(unittest.TestCase):
    def test_subprocess_budgets_fit_inside_installed_hook_timeout(self):
        hook_text = HOOK.read_text(encoding="utf-8")
        installer_text = INSTALLER.read_text(encoding="utf-8")
        values: dict[str, int] = {}
        for name in ("ORIENT_TIMEOUT_SECS", "WAKE_TIMEOUT_SECS",
                     "ACK_TIMEOUT_SECS", "TOTAL_BUDGET_SECS"):
            m = re.search(rf"^{name}\s*=\s*(\d+)", hook_text, re.MULTILINE)
            self.assertIsNotNone(m, f"{name} not found in hook source")
            values[name] = int(m.group(1))
        m = re.search(r"^HOOK_TIMEOUT_SECS\s*=\s*(\d+)", installer_text, re.MULTILINE)
        self.assertIsNotNone(m, "HOOK_TIMEOUT_SECS not found in installer source")
        external = int(m.group(1))
        self.assertEqual(external, 45)
        self.assertGreater(values["TOTAL_BUDGET_SECS"], 0)
        self.assertLessEqual(
            values["ORIENT_TIMEOUT_SECS"] + values["WAKE_TIMEOUT_SECS"]
            + values["ACK_TIMEOUT_SECS"],
            values["TOTAL_BUDGET_SECS"],
        )
        self.assertLess(values["TOTAL_BUDGET_SECS"], external,
                        "global deadline must leave margin before Hermes kills the hook")

    def test_exhausted_global_deadline_emits_fail_closed_notice(self):
        loader = importlib.machinery.SourceFileLoader("mpm_hook_budget_test", str(HOOK))
        spec = importlib.util.spec_from_loader(loader.name, loader)
        self.assertIsNotNone(spec)
        module = importlib.util.module_from_spec(spec)
        loader.exec_module(module)

        tmp = Path(tempfile.mkdtemp(prefix="mpm-hermes-budget-"))
        self.addCleanup(lambda: shutil.rmtree(tmp, ignore_errors=True))
        workspace = tmp / "workspace"
        workspace.mkdir()
        fake = tmp / "fake-mpm"
        fake.write_text(FAKE_MPM, encoding="utf-8")
        fake.chmod(0o755)
        payload = make_payload(cwd=str(tmp))
        extra = payload["extra"]
        with mock.patch.dict(os.environ, {
            "HOME": str(tmp),
            "MPM_WORKSPACE": str(workspace),
            "MPM_BIN": str(fake),
            "MPM_AGENT_ID": "hermes",
        }, clear=True):
            original = module.TOTAL_BUDGET_SECS
            module.TOTAL_BUDGET_SECS = 0
            try:
                context = module.build_first_turn_context(payload, extra)
            finally:
                module.TOTAL_BUDGET_SECS = original
        self.assertIn("MPM WAKE UNVERIFIED", context)
        self.assertIn("orientation_unavailable", context)
        self.assertNotIn("Continue the work.", context)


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
    """pre_llm_call hook against the real mpm binary and a disposable DB."""

    def setUp(self):
        if not (MPM_BIN.is_file() and os.access(MPM_BIN, os.X_OK)):
            self.skipTest(f"{MPM_BIN} not built; run `make build` first")
        self.tmp = Path(tempfile.mkdtemp(prefix="mpm-hermes-handoff-"))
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
            "orientation", "configure", "--agent", "hermes",
            "--project", self.project_id, "--address", "hermes", "--current", "--json",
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

    def run_hook(self, extra_env, *, is_first_turn=True):
        env = dict(self.base_env)
        env["MPM_BIN"] = str(MPM_BIN)
        env.update(extra_env)
        payload = make_payload(is_first_turn=is_first_turn, cwd=str(self.project_dir))
        proc = subprocess.run(
            [str(HOOK)], input=json.dumps(payload), capture_output=True, text=True,
            env=env, cwd=str(self.tmp), timeout=60,
        )
        self.assertEqual(proc.returncode, 0, f"hook must exit 0: {proc.stderr}")
        return json.loads(proc.stdout).get("context", "")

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
            "MPM_AGENT_ID": "hermes",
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
            "MPM_AGENT_ID": "hermes",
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
        ctx = self.run_hook({"MPM_AGENT_ID": "hermes"})
        self.assertNotIn("MPM WAKE UNVERIFIED", ctx)
        self.assertIn(
            f"**Orientation:** hermes → project {self.project_id}, address hermes",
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
            "MPM_AGENT_ID": "hermes",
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

    def test_non_first_turn_does_not_consume_handoff(self):
        ctx = self.run_hook({"MPM_AGENT_ID": "hermes"}, is_first_turn=False)
        self.assertEqual(ctx, "")
        unread = self.unread_handoffs()
        self.assertEqual(len(unread), 1, "non-first turn must not consume the handoff")


class RendererParityTests(unittest.TestCase):
    def test_checked_in_snippet_matches_renderer(self):
        canonical = CANONICAL.read_text(encoding="utf-8")
        adapter = next(a for a in RENDER.ADAPTERS if a["name"] == "mpm-hermes")
        rendered = RENDER.render_all(CANONICAL, AGENT_INSTALLATION)[adapter["name"]]
        self.assertEqual(SNIPPET.read_text(encoding="utf-8"), rendered)
        self.assertEqual(adapter["tool_prefix"], "mcp__mpm__")

    def test_copy_paste_example_matches_rendered_block(self):
        canonical = CANONICAL.read_text(encoding="utf-8")
        block = RENDER.extract_canonical_block(canonical)
        adapter = next(a for a in RENDER.ADAPTERS if a["name"] == "mpm-hermes")
        actual = RENDER.extract_copy_paste_block(
            canonical, adapter["copy_paste_outer_begin"],
            adapter["copy_paste_outer_end"], adapter["name"],
        )
        expected = RENDER.render_adapter_block(block, adapter)
        self.assertEqual(actual, expected)

    def test_hermes_block_carries_current_orientation_and_icp_contract(self):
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

    def test_hermes_block_matches_compact_mcp_surface_and_cli_fallback(self):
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
                f"non-native tool {non_native} must not be taught as a native Hermes tool",
            )
        self.assertIn("mpm call <tool> --payload", text)
        self.assertIn("mpm call mpm_orientation --payload", text)
        self.assertIn("MPM_EXPOSE_ALL_TOOLS=1", text)
        self.assertIn("compact", text.lower())

    def test_hermes_footer_documents_session_continuity_and_handoff_contract(self):
        text = SNIPPET.read_text(encoding="utf-8")
        for needle in (
            "pre_llm_call",
            "extra.is_first_turn",
            "on_session_end",
            "MPM_PROVENANCE_FRAMEWORK_SESSION_ID",
            "MPM_PROVENANCE_MODEL",
            "MPM_PROVENANCE_PARENT_INVOCATION_ID",
            "write_handoff",
            "summary",
            "commitments",
            "open_questions",
        ):
            self.assertIn(needle, text)


class ReconcileIntegrationTests(unittest.TestCase):
    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix="mpm-hermes-reconcile-"))
        self.addCleanup(lambda: shutil.rmtree(self.tmp, ignore_errors=True))
        self.home = self.tmp / "home"
        self.home.mkdir()
        self.reconcile = AGENT_INSTALLATION / "scripts" / "reconcile_managed_blocks.py"

    def _run(self, *extra, extra_env=None):
        env = {
            "PATH": os.environ.get("PATH", "/usr/bin:/bin"),
            "HOME": str(self.home),
            "MPM_WORKSPACE": str(self.tmp / "workspace"),
        }
        env.pop("HERMES_HOME", None)
        if extra_env:
            env.update(extra_env)
        return subprocess.run(
            [sys.executable, str(self.reconcile), "--home", str(self.home),
             "--only", "mpm-hermes", *extra],
            capture_output=True, text=True, env=env, timeout=60,
        )

    def test_fresh_home_is_not_opted_in(self):
        proc = self._run()
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertFalse((self.home / ".hermes").exists(),
                         "a fresh home must not be opted into Hermes")
        self.assertFalse((self.home / ".mpm").exists(),
                         "a fresh home must not get a Hermes managed block")

    def test_hermes_dir_without_mpm_integration_is_left_untouched(self):
        config = self.home / ".hermes" / "config.yaml"
        config.parent.mkdir(parents=True)
        original = "model: some-model\n"
        config.write_text(original, encoding="utf-8")
        proc = self._run()
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertEqual(config.read_text(encoding="utf-8"), original)
        self.assertFalse((self.home / ".hermes" / "agent-hooks" / "mpm-pre-llm-call").exists())

    def test_existing_integration_is_reconciled_and_hook_installed(self):
        target = self.home / ".mpm" / ".hermes.md"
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
        hook = self.home / ".hermes" / "agent-hooks" / "mpm-pre-llm-call"
        self.assertTrue(hook.is_file())
        self.assertTrue(os.access(hook, os.X_OK))
        cfg = (self.home / ".hermes" / "config.yaml").read_text(encoding="utf-8")
        self.assertIn("pre_llm_call:", cfg)
        self.assertIn(os.path.abspath(hook), cfg)

    def test_custom_hermes_home_is_honored_by_reconcile(self):
        target = self.home / ".mpm" / ".hermes.md"
        target.parent.mkdir(parents=True)
        target.write_text(
            f"{OUTER_BEGIN}\n"
            "<!-- BEGIN MPM MANAGED BLOCK -->\nSTALE\n<!-- END MPM MANAGED BLOCK -->\n"
            f"{OUTER_END}\n",
            encoding="utf-8",
        )
        custom = self.tmp / "custom-hermes"
        proc = self._run(extra_env={"HERMES_HOME": str(custom)})
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        hook = custom / "agent-hooks" / "mpm-pre-llm-call"
        self.assertTrue(hook.is_file(), "reconcile did not honor HERMES_HOME")
        cfg = (custom / "config.yaml").read_text(encoding="utf-8")
        self.assertIn(os.path.abspath(hook), cfg)
        self.assertFalse(
            (self.home / ".hermes").exists(),
            "custom HERMES_HOME reconcile must not write <home>/.hermes",
        )

    def test_custom_hermes_home_is_discovered_without_mpm_block(self):
        """Re-review finding: a custom profile must trigger reconciliation
        even when only HERMES_HOME carries the existing integration."""
        custom = self.tmp / "custom-profile"
        (custom / "agent-hooks").mkdir(parents=True)
        hook = custom / "agent-hooks" / "mpm-pre-llm-call"
        hook.write_text("#!/bin/sh\nexit 0\n", encoding="utf-8")
        hook.chmod(0o755)
        config = custom / "config.yaml"
        config.write_text(
            "model: some-model\n"
            "hooks:\n"
            "  pre_llm_call:\n"
            f"    - command: {hook}\n"
            "      timeout: 25\n",
            encoding="utf-8",
        )
        self.assertFalse((self.home / ".mpm").exists(),
                         "test must exercise discovery without a managed block")
        proc = self._run(extra_env={"HERMES_HOME": str(custom)})
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertNotIn("SKIP", proc.stdout,
                         "custom HERMES_HOME profile was skipped by reconcile_if")
        self.assertIn("invoking", proc.stdout)
        refreshed = config.read_text(encoding="utf-8")
        self.assertIn("timeout: 45", refreshed,
                      "custom profile hook timeout was not refreshed to 45s")
        self.assertIn(os.path.abspath(hook), refreshed)
        self.assertFalse((self.home / ".hermes").exists(),
                         "custom profile reconcile must not write <home>/.hermes")


class StagedRuntimeReconciliationTests(unittest.TestCase):
    """A provisioned runtime must be able to install and reconcile Hermes."""

    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix="mpm-staged-hermes-"))
        self.addCleanup(lambda: shutil.rmtree(self.tmp, ignore_errors=True))
        self.runtime = self.tmp / "bundle"
        self.home = self.tmp / "home"
        self.home.mkdir()
        proc = subprocess.run(
            [sys.executable, str(REPO_ROOT / "scripts" / "install_runtime_assets.py"),
             "--source-root", str(REPO_ROOT), "--runtime-root", str(self.runtime),
             "--groups", "host-assets"],
            capture_output=True, text=True, timeout=120,
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)

    def _adapter(self) -> Path:
        return self.runtime / "agent_installation" / "mpm-hermes"

    def test_hook_script_and_install_entry_point_are_staged(self):
        hook = self._adapter() / "scripts" / "mpm-pre-llm-call"
        installer = self._adapter() / "install.sh"
        self.assertTrue(hook.is_file(), "pre_llm_call hook was not staged")
        self.assertTrue(installer.is_file(), "adapter install.sh was not staged")
        self.assertTrue(os.access(installer, os.X_OK), "staged install.sh is not executable")
        self.assertTrue(os.access(hook, os.X_OK), "staged hook is not executable")
        self.assertTrue((self._adapter() / "templates" / "HERMES.md.snippet").is_file())
        self.assertTrue((self._adapter() / "reconcile.json").is_file())

    def test_staged_install_sh_installs_block_and_hook(self):
        env = {**os.environ, "HOME": str(self.home)}
        env.pop("HERMES_HOME", None)
        proc = subprocess.run(
            [str(self._adapter() / "install.sh")], capture_output=True, text=True,
            env=env, timeout=60,
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)
        self.assertTrue((self.home / ".mpm" / ".hermes.md").is_file())
        self.assertTrue((self.home / ".hermes" / "agent-hooks" / "mpm-pre-llm-call").is_file())
        self.assertTrue((self.home / ".hermes" / "config.yaml").is_file())

    def test_staged_reconcile_of_existing_integration_succeeds(self):
        env = {**os.environ, "HOME": str(self.home)}
        env.pop("HERMES_HOME", None)
        install = subprocess.run(
            [str(self._adapter() / "install.sh")], capture_output=True, text=True,
            env=env, timeout=60,
        )
        self.assertEqual(install.returncode, 0, install.stderr)

        reconcile_script = (
            self.runtime / "agent_installation" / "scripts" / "reconcile_managed_blocks.py"
        )
        proc = subprocess.run(
            [sys.executable, str(reconcile_script), "--home", str(self.home),
             "--only", "mpm-hermes"],
            capture_output=True, text=True, env=env, timeout=60,
        )
        self.assertEqual(proc.returncode, 0, proc.stdout + proc.stderr)
        self.assertIn("hermes: invoking", proc.stdout)
        self.assertNotIn("FAIL", proc.stdout)
        self.assertNotIn("hook source missing", proc.stderr)


if __name__ == "__main__":
    unittest.main(verbosity=2)
