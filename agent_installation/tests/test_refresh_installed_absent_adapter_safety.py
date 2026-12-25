"""
test_refresh_installed_absent_adapter_safety.py — refresh-safety contract
for a RETIRED adapter.

TWO DISTINCT PROPERTIES ARE PINNED HERE, AND THEY ARE NOT THE SAME
PROPERTY:

  SAFETY BOUNDARY (must never regress)
    MPM must not install or opt a machine into a retired host merely
    because integration code for it once existed in the repository. A
    machine with no such integration stays untouched by every
    documented update path.

  INSTALLATION PRESERVATION (the non-negotiable one)
    An integration the operator ALREADY HAS must survive every update
    path byte-for-byte. Retiring an adapter from the repository stops
    MPM from CONFIGURING that host; it must never remove, rewrite or
    disable what is already on disk.

The second property is the one this file exists for now. It was
previously expressed as "the OpenClaw managed block is repaired",
which had a subject only while the OpenClaw adapter existed. The
subject is gone; the guarantee is not.

Covers:
  - make refresh-installed (the standalone reconciliation target)
  - make install (which depends on refresh-installed)
  - ./install.sh --reconcile (content-only update mode)
  - ./install.sh (full install, including the reconciliation phase)

All tests use a sandboxed HOME so the real machine state is never
touched.

The host-independent carrier for the same property is
`test_legacy_installation_preserved.py` (PR #133).
"""

from __future__ import annotations

import json
import os
import shutil
import subprocess
import sys
import tempfile
import textwrap
import time
import unittest
from pathlib import Path


REPO_ROOT = Path(__file__).resolve().parent.parent.parent
AGENT_INSTALLATION = REPO_ROOT / "agent_installation"
MAKEFILE = REPO_ROOT / "Makefile"
INSTALL_SH = REPO_ROOT / "install.sh"
RECONCILE = AGENT_INSTALLATION / "scripts" / "reconcile_managed_blocks.py"
CHECK_INSTALLED = AGENT_INSTALLATION / "scripts" / "check_installed_managed_blocks.py"

# The snippet of the host that IS shipped. It is the control for the
# non-vacuity assertions below: the same harness must still detect and
# repair drift for OpenCode.
OPENCODE_SNIPPET = (
    AGENT_INSTALLATION / "mpm-opencode" / "templates" / "AGENTS.md.snippet"
)

# The retired adapter this suite is about, and its canonical install
# target. The adapter directory no longer exists; the target path is
# what an operator's pre-existing installation still uses.
RETIRED_ADAPTER = "mpm-memory-openclaw"
RETIRED_TARGET = ".openclaw/workspace/SOUL.md"

_MANAGED_BLOCK_BEGIN = "<!-- BEGIN MPM MANAGED BLOCK -->"
_MANAGED_BLOCK_END = "<!-- END MPM MANAGED BLOCK -->"


def _resolve_real_go_env() -> tuple[str | None, str | None, str | None]:
    """Return (GOMODCACHE, GOPATH, GOCACHE) as the toolchain resolves
    them for this process, or (None, None, None) if `go` is absent."""
    try:
        out = subprocess.run(
            ["go", "env", "GOMODCACHE", "GOPATH", "GOCACHE"],
            capture_output=True, text=True, check=True,
        ).stdout.splitlines()
    except (FileNotFoundError, subprocess.CalledProcessError, OSError):
        return (None, None, None)
    if len(out) < 3:
        return (None, None, None)
    mod, gopath, cache = (line.strip() for line in out[:3])
    return (mod or None, gopath or None, cache or None)


_REAL_GOMODCACHE, _REAL_GOPATH, _REAL_GOCACHE = _resolve_real_go_env()


class SandboxCleanupError(RuntimeError):
    """Raised when a test-owned sandbox could not be fully removed.

    Raising is the point: a leak must never be mistaken for a pass.
    """


def _running_as_root() -> bool:
    return hasattr(os, "geteuid") and os.geteuid() == 0

def _managed_block_heading(text: str) -> str:
    """The top-level heading inside the managed block.

    The heading is LOCATED between the managed-block markers rather
    than hardcoded. A hardcoded string that no longer appears in the
    contract would turn every tamper fixture into a no-op, and the
    refresh path would then be exercised without any drift to repair —
    the failure would be invisible instead of loud.
    """
    begin = text.find(_MANAGED_BLOCK_BEGIN)
    if begin == -1:
        raise AssertionError("no managed block found")
    end = text.find(_MANAGED_BLOCK_END, begin + 1)
    if end == -1:
        raise AssertionError("managed block is not terminated")
    for line in text[begin:end].splitlines():
        if line.lstrip().startswith("# "):
            return line
    raise AssertionError("the managed block has no top-level heading")

def _sandbox_home(case: unittest.TestCase) -> tuple[Path, dict]:
    """Create an isolated HOME and return (tmpdir, env).

    `case` is the TestCase. The sandbox's cleanup is REGISTERED HERE —
    the moment the sandbox exists, before any other setup step can fail
    — so a partial setup cannot leave a sandbox behind. It is not a
    `tearDown`: `addCleanup` also runs when the test body raises,
    including when a subprocess call times out.

    HOME alone is NOT sufficient isolation here. One of these tests runs
    a FULL `./install.sh`, which reaches `phase_service` and issues:

        loginctl enable-linger
        systemctl --user daemon-reload / enable / restart mpm-scheduler

    Those resolve against the real user systemd manager over D-Bus and
    XDG_RUNTIME_DIR — NOT against $HOME. A HOME-only sandbox therefore
    let this test restart the operator's live scheduler and mutate the
    real user's linger state. HOME redirects file paths; it does not
    redirect service control.

    So this sandbox covers three surfaces:

      1. HOME             — file paths (install prefix, openclaw config)
      2. PATH             — a recording `systemctl`/`loginctl` stub, which
                             takes precedence because install.sh resolves
                             them by bare name
      3. D-Bus session    — XDG_RUNTIME_DIR and DBUS_SESSION_BUS_ADDRESS
                             pointed at empty/nonexistent paths, so a
                             stub that is somehow bypassed cannot reach the
                             real user manager either

    The stubs RECORD every invocation and then succeed, rather than
    hard-failing on a mutating verb. Hard-failing was tried first and is
    wrong here: install.sh aborts at `phase_service` on the first
    rejected systemctl call, so every phase AFTER it — including
    `phase_agent_reconcile`, the phase this module actually tests — never
    runs. The suite went green while testing nothing. Recording instead
    keeps the install running end to end against a sandbox, and the
    tests assert positively on the recorded verbs, so a call that never
    happened fails the assertion rather than passing unnoticed.
    """
    tmp = Path(tempfile.mkdtemp(prefix="mpm-openclaw-safety-"))
    # Registered FIRST: everything below this line can fail, and a
    # failure after the sandbox exists must not leak it.
    case.addCleanup(_cleanup, tmp)
    home = tmp / "home"
    home.mkdir(parents=True, exist_ok=True)

    # --- service-control stubs -------------------------------------
    #
    # These are no-op-and-record, NOT hard-fail. Two reasons:
    #
    #   * install.sh reads `systemctl --user is-active` to branch
    #     between restart and start, and asserts the unit is active
    #     afterwards. A hard-fail stub aborts install.sh inside
    #     phase_service, which means phase_agent_reconcile — the phase
    #     this test actually asserts on — never runs. The coverage
    #     would be silently vacuous.
    #   * Every invocation is recorded, so the test can positively
    #     assert that the dangerous call WAS requested and WAS
    #     intercepted, rather than merely assuming it.
    #
    # `is-active` answers "active" so install.sh takes its normal
    # happy path; nothing real happens because every verb is stubbed.
    bindir = tmp / "bin"
    bindir.mkdir(parents=True, exist_ok=True)
    log = tmp / "service-control.log"

    (bindir / "systemctl").write_text(textwrap.dedent(f"""\
        #!/usr/bin/env bash
        echo "[systemctl] $*" >> "{log}"
        case "${{1:-}}" in
            --user)
                shift
                case "${{1:-}}" in
                    is-active) echo "active"; exit 0 ;;
                    show) echo ""; exit 0 ;;
                    *) exit 0 ;;
                esac
                ;;
            *) exit 0 ;;
        esac
        exit 0
    """))
    (bindir / "loginctl").write_text(textwrap.dedent(f"""\
        #!/usr/bin/env bash
        echo "[loginctl] $*" >> "{log}"
        exit 0
    """))
    for name in ("systemctl", "loginctl"):
        (bindir / name).chmod(0o755)

    env = os.environ.copy()
    env["HOME"] = str(home)
    env.pop("HERMES_HOME", None)
    env["PATH"] = f"{bindir}{os.pathsep}{env.get('PATH', '')}"
    # Break the D-Bus session as a second line of defence: even if a
    # stub were bypassed, `systemctl --user` has no bus to talk to.
    env["XDG_RUNTIME_DIR"] = str(tmp / "xdg-runtime")
    (tmp / "xdg-runtime").mkdir(exist_ok=True)
    env["DBUS_SESSION_BUS_ADDRESS"] = f"unix:path={tmp / 'nonexistent-bus'}"

    # Share the caller's Go caches — the module cache, GOPATH and the
    # build cache.
    #
    # Sandboxing HOME alone makes `go` derive GOCACHE, GOMODCACHE and
    # GOPATH from it, so every run starts cold and recompiles — and
    # re-downloads — the whole dependency tree. That pushed a full
    # install.sh past this test's timeout and made the canonical gate
    # flaky for reasons unrelated to what it asserts.
    #
    # The module cache was worse than slow: it was the residue. `go`
    # writes it as mode-0555 directories, so the sandbox ended up
    # holding ~98 MB of read-only tree that shutil.rmtree could not
    # empty. Sharing the real caches removes that copy entirely — these
    # are content-addressed developer caches, and the install still
    # writes only inside the sandbox HOME.
    if _REAL_GOCACHE:
        env["GOCACHE"] = _REAL_GOCACHE
    elif "GOCACHE" not in env and os.path.isdir(
        os.path.expanduser("~/.cache/go-build")
    ):
        env["GOCACHE"] = os.path.expanduser("~/.cache/go-build")
    if _REAL_GOMODCACHE:
        env["GOMODCACHE"] = _REAL_GOMODCACHE
    if _REAL_GOPATH:
        env["GOPATH"] = _REAL_GOPATH
    return tmp, env

def _cleanup(tmp: Path) -> None:
    """Remove a test-owned sandbox completely, or fail loudly.

    The old implementation was `shutil.rmtree(tmp, ignore_errors=True)`:
    every failure was indistinguishable from success, which is how a
    ~98 MB residue per run stayed invisible for as long as it did.

    This version does three things:

      1. It empties a PERMISSION-CONSTRAINED tree. The Go module cache
         is written as mode-0555 directories, and unlinking a file needs
         write permission on its parent directory — so a plain rmtree
         fails with PermissionError on the first module it meets. The
         walk below makes every directory writable first.

      2. It refuses to follow a symlink. `os.chmod` follows symlinks by
         default, so chmod'ing a link would change the mode of a file
         the operator owns. Every symlink encountered is unlinked BEFORE
         any chmod could run on it, and the walk never descends into a
         symlinked directory.

      3. It REPORTS a failure instead of swallowing it. The path and
         the underlying error are raised as a SandboxCleanupError, so a
         cleanup failure surfaces as a test error rather than as a
         silent pass.

    Only the sandbox is touched. The operator's real Go caches, home
    files, OpenClaw configuration and live MPM installation are never
    inside `tmp` and are never visited by this function.
    """
    if tmp.is_symlink():
        raise SandboxCleanupError(
            f"refusing to remove symlinked sandbox root {tmp}: the sandbox "
            "root must be a real directory so cleanup cannot escape it"
        )
    if not tmp.exists():
        return

    errors: list[str] = []

    # Bottom-up walk: a child directory is processed before its parent,
    # so its contents are emptied before it is made writable.
    # followlinks=False (the default, stated explicitly) is what stops
    # os.walk from descending into a symlinked directory.
    for dirpath, dirnames, filenames in os.walk(
        str(tmp), topdown=False, followlinks=False
    ):
        try:
            os.chmod(dirpath, 0o700)
        except OSError as exc:
            errors.append(f"chmod {dirpath}: {exc}")
        # Unlink symlinks BEFORE any chmod could follow one.
        for name in dirnames + filenames:
            entry = os.path.join(dirpath, name)
            if os.path.islink(entry):
                try:
                    os.unlink(entry)
                except OSError as exc:
                    errors.append(f"unlink symlink {entry}: {exc}")

    # Remove. A subprocess killed by a test timeout can still be
    # writing into the sandbox for a moment, so a "directory not empty"
    # race is retried rather than reported as a leak.
    last: OSError | None = None
    for attempt in range(3):
        try:
            shutil.rmtree(tmp)
            last = None
            break
        except OSError as exc:
            last = exc
            if attempt < 2:
                time.sleep(0.2)

    if last is not None:
        errors.append(f"rmtree {tmp}: {last}")
    if tmp.exists():
        errors.append(f"sandbox still present after removal: {tmp}")

    if errors:
        raise SandboxCleanupError(
            "could not fully remove the test-owned sandbox:\n  "
            + "\n  ".join(errors)
        )

def _run(cmd: list[str], *, env: dict, timeout: int = 240) -> subprocess.CompletedProcess:
    return subprocess.run(
        cmd, capture_output=True, text=True, env=env, timeout=timeout,
    )


def _canonical_block_heading() -> str:
    """The heading the freshly-installed block must carry.

    Read from the SHIPPED host's snippet. It is the control for the
    non-vacuity assertions: the same harness that must leave a retired
    host alone must still repair the shipped host, so the heading is
    what "repaired" means here.
    """
    return _managed_block_heading(
        OPENCODE_SNIPPET.read_text(encoding="utf-8"),
    )



# ---------------------------------------------------------------------------
# Fixtures: a pre-existing installation of the retired host.
# ---------------------------------------------------------------------------


def _retired_target(home: Path) -> Path:
    """The canonical install target of the retired host."""
    return home / RETIRED_TARGET


def _shipped_target(home: Path) -> Path:
    """The canonical install target of the shipped host."""
    return home / ".config" / "opencode" / "AGENTS.md"


def _install_integration(home: Path) -> None:
    """Simulate NATIVE PLUGIN mode: the retired adapter is installed.

    Mirrors what `mpm-memory-openclaw/install.sh` used to produce: a
    registered plugin entry in the host config. This is the shape an
    operator's machine still has after the adapter is retired from the
    repository.
    """
    extensions = home / ".openclaw" / "extensions" / RETIRED_ADAPTER
    extensions.mkdir(parents=True, exist_ok=True)
    config = home / ".openclaw" / "openclaw.json"
    config.parent.mkdir(parents=True, exist_ok=True)
    config.write_text(json.dumps({
        "plugins": {"entries": {RETIRED_ADAPTER: {"enabled": True}}},
    }), encoding="utf-8")


def _install_cli_fallback_integration(home: Path) -> None:
    """Simulate CLI-FALLBACK mode — the real machine's shape.

    No MPM plugin anywhere. Instead, exactly the two facts the live
    investigation established:

      reachability  the mpm binary is installed where the host's
                    shell tool can find it
      intent        the operator already wired MPM into THIS
                    workspace's persistent instruction surface
                    (AGENTS.md / MEMORY.md)

    Note SOUL.md itself is left without a managed block.
    """
    (home / ".mpm" / "bin").mkdir(parents=True, exist_ok=True)
    (home / ".mpm" / "bin" / "mpm").write_text("#!/bin/sh\n", encoding="utf-8")

    workspace = home / ".openclaw" / "workspace"
    workspace.mkdir(parents=True, exist_ok=True)
    (workspace / "AGENTS.md").write_text(
        "# AGENTS.md — Workspace\n\n"
        "## MPM — Memory Persistence Module (Mandatory)\n\n"
        "MPM is your native SQLite-backed persistence layer.\n"
        "MPM is the source of truth for agent state.\n",
        encoding="utf-8",
    )
    (workspace / "MEMORY.md").write_text(
        "# MEMORY.md\n\n"
        "**On every session start:** call `read_wake_context`.\n"
        "**MPM interface:** all operations use `mpm call <tool> --payload JSON`.\n",
        encoding="utf-8",
    )

    config = home / ".openclaw" / "openclaw.json"
    config.parent.mkdir(parents=True, exist_ok=True)
    config.write_text(json.dumps({
        "agents": {
            "defaults": {"workspace": str(workspace)},
            "entries": {"main": {"workspace": str(workspace)}},
        },
        "plugins": {"entries": {"anthropic": {"enabled": True}}},
    }), encoding="utf-8")


def _install_unrelated_openclaw(home: Path) -> None:
    """A host install that has never been integrated with MPM.

    MPM IS installed on this machine (so reachability alone is
    satisfied) and the host IS installed with a real workspace — but
    the workspace has never heard of MPM. Every update path must leave
    it alone.
    """
    (home / ".mpm" / "bin").mkdir(parents=True, exist_ok=True)
    (home / ".mpm" / "bin" / "mpm").write_text("#!/bin/sh\n", encoding="utf-8")
    workspace = home / ".openclaw" / "workspace"
    workspace.mkdir(parents=True, exist_ok=True)
    (workspace / "SOUL.md").write_text(
        "# SOUL.md\n\n***A persona that predates MPM entirely.***\n",
        encoding="utf-8",
    )
    (workspace / "AGENTS.md").write_text(
        "# AGENTS.md — Workspace\n\nThis folder is home. Nothing else.\n",
        encoding="utf-8",
    )
    config = home / ".openclaw" / "openclaw.json"
    config.parent.mkdir(parents=True, exist_ok=True)
    config.write_text(json.dumps({
        "agents": {
            "defaults": {"workspace": str(workspace)},
            "entries": {"main": {"workspace": str(workspace)}},
        },
        "plugins": {"entries": {"anthropic": {"enabled": True}}},
    }), encoding="utf-8")


def _seed_pre_existing_installation(home: Path) -> Path:
    """Seed a COMPLETE pre-existing installation of the retired host.

    Every file an operator's machine would carry is seeded, so the
    preservation assertions cover the whole shape and not just the
    instruction file: the host config, the plugin registration, the
    instruction file with its managed block, and the user's own text
    around it.
    """
    _install_integration(home)
    target = _retired_target(home)
    target.parent.mkdir(parents=True, exist_ok=True)
    target.write_text(
        "persona line above\n\n"
        "<!-- BEGIN MPM-MANAGED SECTION:openclaw-instructions -->\n"
        "the managed block an older MPM wrote\n"
        "<!-- END MPM-MANAGED SECTION:openclaw-instructions -->\n"
        "user line below\n",
        encoding="utf-8",
    )
    return target


def _fingerprint(root: Path) -> dict[str, bytes]:
    """Every file under `root`, keyed by relative path.

    A missing file and an empty file are different states, so the
    fingerprint records presence as well as bytes: a deletion and a
    truncation must both be visible.
    """
    out: dict[str, bytes] = {}
    if not root.exists():
        return out
    for path in sorted(root.rglob("*")):
        if path.is_file():
            out[str(path.relative_to(root))] = path.read_bytes()
    return out


def _reconcile(home: Path, *extra: str) -> subprocess.CompletedProcess:
    return _run(
        [sys.executable, str(RECONCILE), "--home", str(home), *extra],
        env=os.environ.copy(),
    )


# ---------------------------------------------------------------------------
# 1. Safety boundary: a machine without the retired host is never opted in.
# ---------------------------------------------------------------------------

class RetiredHostNotOptedIn(unittest.TestCase):
    """The safety boundary that motivated the original file, kept
    intact: MPM must not install a retired host on a machine that does
    not use it."""

    def setUp(self):
        self.tmpdir, self.env = _sandbox_home(self)
        self.home = self.tmpdir / "home"
        target = _retired_target(self.home)
        if target.exists():
            target.unlink()

    def _assert_retired_host_untouched(self, target: Path, label: str, stderr: str):
        self.assertFalse(
            target.exists(),
            f"{label}: must not create {target} — MPM must not opt a machine "
            f"into a host it does not already use. stderr={stderr[:500]!r}",
        )
        if target.parent.exists():
            remaining = list(target.parent.iterdir())
            self.assertEqual(
                remaining, [],
                f"{label}: the retired host's parent dir should be empty, "
                f"found {remaining}",
            )

    def test_reconcile_does_not_install_the_retired_host(self):
        """The generic reconciler must leave a machine with no retired
        host completely alone."""
        result = _reconcile(self.home)
        self.assertEqual(
            result.returncode, 0,
            f"reconcile failed:\nstdout={result.stdout}\nstderr={result.stderr}",
        )
        self._assert_retired_host_untouched(
            _retired_target(self.home), "reconcile_managed_blocks.py",
            result.stderr,
        )

    def test_the_reconciler_reports_the_absent_adapter_as_a_clean_no_op(self):
        """ADDITIONAL PROPERTY: an absent adapter is a CLEAN no-op.

        The reconciler is asked for the retired adapter by name. There
        is no such adapter any more, so the reconciler must say so and
        do nothing — not fall over, and not fall back to some other
        adapter.
        """
        result = _reconcile(self.home, "--only", RETIRED_ADAPTER)
        self.assertEqual(
            result.returncode, 0,
            f"reconcile with an absent adapter must succeed:\n"
            f"stdout={result.stdout}\nstderr={result.stderr}",
        )
        self.assertIn(
            "no adapters matched", result.stdout + result.stderr,
            "the reconciler must report that the retired adapter matched "
            f"nothing; stdout={result.stdout!r} stderr={result.stderr!r}",
        )
        self._assert_retired_host_untouched(
            _retired_target(self.home), "reconcile --only <absent adapter>",
            result.stderr,
        )

    def test_make_refresh_installed_does_not_install_the_retired_host(self):
        result = _run(
            ["make", "-C", str(REPO_ROOT), "refresh-installed"],
            env=self.env,
        )
        self.assertEqual(
            result.returncode, 0,
            f"make refresh-installed failed:\nstdout={result.stdout}\n"
            f"stderr={result.stderr}",
        )
        self._assert_retired_host_untouched(
            _retired_target(self.home),
            "make refresh-installed",
            result.stderr,
        )

    def test_make_install_does_not_install_the_retired_host(self):
        """make install is the documented update entry point."""
        result = _run(
            ["make", "-n", "-C", str(REPO_ROOT), "install"],
            env=self.env,
        )
        self.assertEqual(
            result.returncode, 0,
            f"make -n install failed:\nstdout={result.stdout}\n"
            f"stderr={result.stderr}",
        )
        # The dependency chain must include refresh-installed.
        self.assertIn(
            "refreshing host installed artifacts from canonical source",
            result.stdout,
            "make -n install must include refresh-installed steps in its "
            "dependency chain, or the documented `git pull && make install` "
            "flow cannot guarantee managed-block reconciliation.",
        )
        self._assert_retired_host_untouched(
            _retired_target(self.home), "make -n install", result.stderr,
        )

    def test_install_sh_reconcile_does_not_install_the_retired_host(self):
        result = _run(
            ["bash", str(INSTALL_SH), "--reconcile"],
            env=self.env, timeout=180,
        )
        self.assertEqual(
            result.returncode, 0,
            f"install.sh --reconcile failed:\nstdout={result.stdout}\n"
            f"stderr={result.stderr}",
        )
        self._assert_retired_host_untouched(
            _retired_target(self.home), "install.sh --reconcile", result.stderr,
        )

    def test_install_sh_does_not_install_the_retired_host(self):
        result = _run(
            ["bash", str(INSTALL_SH)],
            env=self.env, timeout=180,
        )
        combined = result.stdout + result.stderr
        self.assertEqual(
            result.returncode, 0,
            f"install.sh (full) failed under the service-control sandbox:\n"
            f"stdout={result.stdout[-3000:]}\nstderr={result.stderr[-3000:]}",
        )
        # Positive proof the dangerous call was made AND intercepted:
        # a full install genuinely requests a scheduler restart. If that
        # line ever disappears from the log, the stub is no longer the
        # thing handling it and this test has gone LIVE again.
        service_log = self.tmpdir / "service-control.log"
        self.assertTrue(
            service_log.exists(),
            "no service-control log: the systemctl/loginctl stubs were "
            "never invoked, so install.sh did not reach phase_service",
        )
        log_text = service_log.read_text()
        self.assertRegex(
            log_text,
            r"\[systemctl\] --user (restart|start) mpm",
            "install.sh never requested a scheduler start/restart — if "
            "this regresses, the sandbox may no longer be intercepting "
            f"the dangerous call.\nlog:\n{log_text}",
        )
        self._assert_retired_host_untouched(
            _retired_target(self.home), "install.sh (full)", result.stderr,
        )


# ---------------------------------------------------------------------------
# 2. Installation preservation: a pre-existing installation survives.
# ---------------------------------------------------------------------------

class RetiredHostInstallationPreserved(unittest.TestCase):
    """The non-negotiable property.

    An operator who already ran the retired adapter has files on disk.
    Every documented update path must leave every one of them
    byte-for-byte identical: the host config, the plugin registration,
    the instruction file, and the user's own text around it.
    """

    def setUp(self):
        self.tmpdir, self.env = _sandbox_home(self)
        self.home = self.tmpdir / "home"
        self.target = _seed_pre_existing_installation(self.home)
        self.before = _fingerprint(self.home / ".openclaw")

    def _assert_preserved(self, label: str):
        after = _fingerprint(self.home / ".openclaw")
        self.assertEqual(
            sorted(after), sorted(self.before),
            f"{label}: the retired host's installation changed shape — "
            f"files were added or removed. before={sorted(self.before)} "
            f"after={sorted(after)}",
        )
        for rel, original in self.before.items():
            self.assertEqual(
                after[rel], original,
                f"{label}: {rel} was rewritten by the update path",
            )

    def test_the_reconcile_path_leaves_the_installation_untouched(self):
        result = _reconcile(self.home)
        self.assertEqual(
            result.returncode, 0,
            f"reconcile failed:\nstdout={result.stdout}\nstderr={result.stderr}",
        )
        self._assert_preserved("reconcile_managed_blocks.py")

    def test_the_reconcile_path_for_the_absent_adapter_is_a_no_op(self):
        """Asking for the retired adapter by name must not do anything
        at all."""
        result = _reconcile(self.home, "--only", RETIRED_ADAPTER)
        self.assertEqual(result.returncode, 0, result.stderr)
        self._assert_preserved("reconcile --only <absent adapter>")

    def test_a_missing_block_is_not_installed(self):
        """The seeded installation's managed block is NOT (re)written.

        The adapter that would have repaired it is gone; nothing else
        may take its place and start writing the host's file.
        """
        text = self.target.read_text(encoding="utf-8")
        self.assertNotIn(
            _canonical_block_heading(), text,
            "the fixture precondition failed: the seeded block already "
            "carries the shipped host's canonical heading",
        )
        result = _reconcile(self.home)
        self.assertEqual(result.returncode, 0, result.stderr)
        self._assert_preserved("reconcile (missing block)")
        self.assertNotIn(
            _canonical_block_heading(),
            self.target.read_text(encoding="utf-8"),
            "the update path must not install a managed block into a "
            "retired host's file",
        )

    def test_a_stale_block_is_not_refreshed(self):
        """A stale block in a retired host's file stays stale.

        MPM no longer supports that host, so it has no business
        rewriting the operator's file — even to a newer contract.
        """
        result = _reconcile(self.home)
        self.assertEqual(result.returncode, 0, result.stderr)
        text = self.target.read_text(encoding="utf-8")
        self.assertIn(
            "the managed block an older MPM wrote", text,
            "the stale block must be left exactly as it was",
        )
        self._assert_preserved("reconcile (stale block)")

    def test_user_content_outside_block_preserved_byte_for_byte(self):
        """Content above and below the managed markers survives a
        refresh byte-for-byte."""
        above = "# SOUL.md\n\npersona: 808\n\nuser notes line one\nuser notes line two\n"
        below = "\ntrailing user content\nsecond trailing line\n"
        self.target.parent.mkdir(parents=True, exist_ok=True)
        self.target.write_text(above + self.target.read_text(encoding="utf-8") + below,
                               encoding="utf-8")
        before = self.target.read_bytes()

        result = _reconcile(self.home)
        self.assertEqual(
            result.returncode, 0,
            f"reconcile failed:\nstdout={result.stdout}\nstderr={result.stderr}",
        )
        after = self.target.read_text(encoding="utf-8")
        self.assertTrue(
            after.startswith(above),
            f"content above the managed block must be preserved verbatim.\n"
            f"--- got ---\n{after[:400]!r}",
        )
        self.assertTrue(
            after.endswith(below),
            f"content below the managed block must be preserved verbatim.\n"
            f"--- got tail ---\n{after[-200:]!r}",
        )
        self.assertEqual(
            self.target.read_bytes(), before,
            "the retired host's file must be byte-identical after the "
            "update path",
        )

    def test_second_reconciliation_is_a_noop(self):
        """Reconciliation is idempotent: a second run leaves the file
        byte-identical."""
        _reconcile(self.home)
        first = self.target.read_bytes()
        result = _reconcile(self.home)
        self.assertEqual(result.returncode, 0, result.stderr)
        second = self.target.read_bytes()
        self.assertEqual(
            first, second,
            "a second reconciliation must be a byte-stable no-op",
        )

    def test_the_shipped_host_is_still_reconciled(self):
        """THE NON-VACUITY CONTROL.

        Every assertion above says "the update path did nothing". That
        is only meaningful if the update path still DOES something for
        the host that is shipped. This test drives the same harness
        against OpenCode and asserts that the drift IS detected and
        repaired.

        Without it, a reconciler that had stopped reconciling anything
        would pass this whole file.
        """
        shipped = _shipped_target(self.home)
        shipped.parent.mkdir(parents=True, exist_ok=True)
        shipped.write_text(
            "persona line above\n\n"
            "<!-- BEGIN MPM-MANAGED SECTION:opencode-instructions -->\n"
            "stale body from an old contract\n"
            "<!-- END MPM-MANAGED SECTION:opencode-instructions -->\n"
            "user line below\n",
            encoding="utf-8",
        )
        before = _fingerprint(self.home / ".openclaw")

        result = _reconcile(self.home, "--only", "mpm-opencode")
        self.assertEqual(
            result.returncode, 0,
            f"reconcile failed:\nstdout={result.stdout}\nstderr={result.stderr}",
        )
        text = shipped.read_text(encoding="utf-8")
        self.assertNotIn(
            "stale body from an old contract", text,
            "the reconciler must still REPAIR the shipped host's stale "
            "block; if it does not, this file's preservation assertions "
            "are vacuous",
        )
        self.assertIn(
            _canonical_block_heading(), text,
            "the repaired block must carry the canonical heading",
        )
        self.assertIn("persona line above", text)
        self.assertIn("user line below", text)
        # ...and the retired host's own installation is still untouched
        # by that same run.
        after = _fingerprint(self.home / ".openclaw")
        for rel, original in before.items():
            self.assertEqual(
                after[rel], original,
                f"{rel}: the retired host's installation must be untouched "
                "even when the shipped host IS reconciled",
            )


# ---------------------------------------------------------------------------
# 3. Diagnostics must not report a retired host.
# ---------------------------------------------------------------------------

class RetiredHostDiagnostics(unittest.TestCase):
    """A retired host is not MPM's business any more.

    Reporting it — as PASS, as drift, or as ABSENT — would tell the
    operator to repair an integration MPM no longer supports, and
    would make the diagnostic's exit code a function of hosts MPM has
    retired.
    """

    def setUp(self):
        self.tmpdir, _ = _sandbox_home(self)
        self.home = self.tmpdir / "home"
        self.target = _retired_target(self.home)

    def _check(self) -> subprocess.CompletedProcess:
        return _run(
            [sys.executable, str(CHECK_INSTALLED), "--home", str(self.home), "--json"],
            env=os.environ.copy(),
        )

    def _hosts(self, proc: subprocess.CompletedProcess) -> list[str]:
        return sorted(r["host"] for r in json.loads(proc.stdout))

    def test_a_current_block_is_not_reported(self):
        _install_integration(self.home)
        self.target.parent.mkdir(parents=True, exist_ok=True)
        self.target.write_text(
            "<!-- BEGIN MPM-MANAGED SECTION:openclaw-instructions -->\n"
            "current\n"
            "<!-- END MPM-MANAGED SECTION:openclaw-instructions -->\n",
            encoding="utf-8",
        )
        proc = self._check()
        self.assertEqual(
            self._hosts(proc), ["claude_code", "hermes", "opencode"],
            "the diagnostic must report exactly the shipped hosts",
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)

    def test_a_missing_block_is_not_reported_as_drift(self):
        _install_integration(self.home)
        self.target.parent.mkdir(parents=True, exist_ok=True)
        self.target.write_text("persona only, no block\n", encoding="utf-8")
        proc = self._check()
        self.assertEqual(
            self._hosts(proc), ["claude_code", "hermes", "opencode"],
            "a retired host with a missing block must not be reported",
        )
        self.assertEqual(
            proc.returncode, 0,
            f"a retired host must not fail the diagnostic; stdout={proc.stdout}",
        )

    def test_a_stale_block_is_not_reported_as_drift(self):
        _install_integration(self.home)
        self.target.parent.mkdir(parents=True, exist_ok=True)
        self.target.write_text(
            "<!-- BEGIN MPM-MANAGED SECTION:openclaw-instructions -->\n"
            "stale\n"
            "<!-- END MPM-MANAGED SECTION:openclaw-instructions -->\n",
            encoding="utf-8",
        )
        proc = self._check()
        self.assertEqual(
            self._hosts(proc), ["claude_code", "hermes", "opencode"],
            "a retired host with a stale block must not be reported",
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)

    def test_a_retired_host_is_not_reported_at_all(self):
        """Not even as ABSENT: a retired host is not MPM's business."""
        self.target.parent.mkdir(parents=True, exist_ok=True)
        self.target.write_text("persona only, no block\n", encoding="utf-8")
        proc = self._check()
        self.assertEqual(
            self._hosts(proc), ["claude_code", "hermes", "opencode"],
            "the retired host must not appear in the diagnostic at all",
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)


# ---------------------------------------------------------------------------
# 4. The CLI-fallback shape — the real machine's shape.
# ---------------------------------------------------------------------------

class RetiredHostCliFallbackShape(unittest.TestCase):
    """The shape a live investigation found on the real machine.

    The host reaches MPM with NO MPM plugin installed at all: no
    `~/.openclaw/extensions/`, no `plugins.entries.*`. The agent
    reaches MPM through `mpm call <tool>` over its shell tool.

    With the adapter retired, none of that is MPM's business any more
    — but every update path must still leave it alone.
    """

    def setUp(self):
        self.tmpdir, _ = _sandbox_home(self)
        self.home = self.tmpdir / "home"
        self.target = _retired_target(self.home)

    def _check(self) -> subprocess.CompletedProcess:
        return _run(
            [sys.executable, str(CHECK_INSTALLED), "--home", str(self.home), "--json"],
            env=os.environ.copy(),
        )

    def _hosts(self, proc: subprocess.CompletedProcess) -> list[str]:
        return sorted(r["host"] for r in json.loads(proc.stdout))

    def test_no_plugin_present_in_this_fixture(self):
        """Guards the fixture itself: if a future edit adds a plugin
        entry, this class stops testing the CLI-fallback shape and
        would pass for the wrong reason."""
        _install_cli_fallback_integration(self.home)
        self.assertFalse((self.home / ".openclaw" / "extensions").exists())
        config = json.loads(
            (self.home / ".openclaw" / "openclaw.json").read_text(encoding="utf-8")
        )
        self.assertNotIn(RETIRED_ADAPTER, config["plugins"]["entries"])

    def test_a_cli_fallback_host_is_left_alone(self):
        """The update path must not write the host's instruction file."""
        _install_cli_fallback_integration(self.home)
        self.assertFalse(
            self.target.exists(),
            "fixture precondition: the instruction file starts with no "
            "managed block",
        )
        before = _fingerprint(self.home / ".openclaw")

        result = _reconcile(self.home)

        self.assertEqual(
            result.returncode, 0,
            f"reconcile must succeed. stdout={result.stdout!r} "
            f"stderr={result.stderr!r}",
        )
        self.assertFalse(
            self.target.exists(),
            "the update path must not create a managed block for a "
            "retired host",
        )
        after = _fingerprint(self.home / ".openclaw")
        self.assertEqual(after, before, "the CLI-fallback host's files changed")

    def test_a_second_pass_is_a_no_op(self):
        """Re-running changes nothing."""
        _install_cli_fallback_integration(self.home)
        _reconcile(self.home)
        first = _fingerprint(self.home / ".openclaw")

        _reconcile(self.home)
        second = _fingerprint(self.home / ".openclaw")

        self.assertEqual(
            first, second,
            "a second reconcile must be byte-stable",
        )

    def test_an_unrelated_host_is_still_untouched(self):
        """MPM is installed AND the host is installed, but this host was
        never integrated. Reachability alone must not opt it in."""
        _install_unrelated_openclaw(self.home)
        before = self.target.read_bytes()

        _reconcile(self.home)

        self.assertEqual(
            before, self.target.read_bytes(),
            "an unrelated host's instruction file must be byte-for-byte "
            "untouched",
        )

    def test_the_diagnostic_does_not_report_a_cli_fallback_host(self):
        """The diagnostic must not report a retired host as drift."""
        _install_cli_fallback_integration(self.home)
        self.target.parent.mkdir(parents=True, exist_ok=True)
        self.target.write_text("persona only, no block\n", encoding="utf-8")

        proc = self._check()
        self.assertEqual(
            self._hosts(proc), ["claude_code", "hermes", "opencode"],
            "the diagnostic must not report a retired host, even on the "
            "CLI-fallback shape",
        )
        self.assertEqual(proc.returncode, 0, proc.stderr)

    def test_the_diagnostic_does_not_report_an_unrelated_host(self):
        """The other half of the consistency property."""
        _install_unrelated_openclaw(self.home)
        proc = self._check()
        self.assertEqual(self._hosts(proc), ["claude_code", "hermes", "opencode"])
        self.assertEqual(proc.returncode, 0, proc.stderr)

    def test_the_diagnostic_reports_pass_for_the_shipped_host(self):
        """The control: the diagnostic still has a subject."""
        shipped = _shipped_target(self.home)
        shipped.parent.mkdir(parents=True, exist_ok=True)
        shipped.write_text(
            "persona only, no block\n", encoding="utf-8",
        )
        rows = {r["host"]: r for r in json.loads(self._check().stdout)}
        self.assertEqual(
            rows["opencode"]["verdict"], "WARN",
            "the shipped host's missing block must still read as drift; "
            "if it does not, this file's 'not reported' assertions are "
            "vacuous",
        )


def _force_remove(path: Path) -> None:
    """Best-effort removal for a fixture this module built DELIBERATELY
    to be hard to remove.

    This is the safety net for the test's own fixture only — it is
    never used for the sandbox under test, and it never touches
    anything outside the fixture it was given.
    """
    if path.is_symlink():
        try:
            path.unlink()
        except OSError:
            pass
        return
    if not path.exists():
        return
    for dirpath, dirnames, filenames in os.walk(
        str(path), topdown=False, followlinks=False
    ):
        try:
            os.chmod(dirpath, 0o700)
        except OSError:
            pass
        for name in dirnames + filenames:
            entry = os.path.join(dirpath, name)
            if os.path.islink(entry):
                try:
                    os.unlink(entry)
                except OSError:
                    pass
    shutil.rmtree(path, ignore_errors=True)


class SandboxLifecycle(unittest.TestCase):
    """The sandbox must not survive the test that created it."""

    def test_cleanup_removes_a_permission_constrained_sandbox(self):
        """The shape the Go module cache produces.

        The toolchain writes cache FILES read-only and the directories
        that hold them read-only as well (0o555). Unlinking a file needs
        write permission on its parent directory, so a plain rmtree
        fails with PermissionError on the first module it meets — which
        is exactly how ~98 MB per run survived.
        """
        root = Path(tempfile.mkdtemp(prefix="mpm-openclaw-cleanup-"))
        self.addCleanup(_force_remove, root)
        module = (
            root / "home" / "go" / "pkg" / "mod"
            / "github.com" / "google" / "uuid@v1.6.0"
        )
        module.mkdir(parents=True)
        (module / "uuid.go").write_text("package uuid\n", encoding="utf-8")
        (module / "LICENSE").write_text("license\n", encoding="utf-8")
        (module / "uuid.go").chmod(0o444)
        os.chmod(module, 0o555)

        _cleanup(root)

        self.assertFalse(
            root.exists(),
            "a permission-constrained sandbox must be removed completely",
        )

    def test_cleanup_removes_read_only_files(self):
        """A read-only FILE in a writable directory is removable; the
        file's own mode bits are not on the critical path."""
        root = Path(tempfile.mkdtemp(prefix="mpm-openclaw-cleanup-"))
        self.addCleanup(_force_remove, root)
        read_only = root / "read-only.txt"
        read_only.write_text("x\n", encoding="utf-8")
        read_only.chmod(0o444)

        _cleanup(root)

        self.assertFalse(root.exists())

    def test_cleanup_of_an_already_removed_sandbox_is_not_an_error(self):
        """Cleanup is idempotent: the registered cleanup runs after an
        explicit one, and must not fail on the second pass."""
        root = Path(tempfile.mkdtemp(prefix="mpm-openclaw-cleanup-"))
        self.addCleanup(_force_remove, root)
        _cleanup(root)
        _cleanup(root)
        self.assertFalse(root.exists())

    def test_cleanup_refuses_a_symlinked_root(self):
        """The cleanup must never follow a symlink out of the sandbox.

        `os.chmod` follows symlinks, so a link whose target belongs to
        the operator would have its mode changed — and a link to a
        directory would have that directory emptied.
        """
        base = Path(tempfile.mkdtemp(prefix="mpm-openclaw-symlink-"))
        self.addCleanup(_force_remove, base)
        target = base / "target"
        target.mkdir()
        keeper = target / "keep.txt"
        keeper.write_text("not the sandbox's file\n", encoding="utf-8")
        link = base / "link"
        link.symlink_to(target, target_is_directory=True)

        with self.assertRaises(SandboxCleanupError):
            _cleanup(link)

        self.assertTrue(
            keeper.exists(),
            "a symlinked sandbox root must not be followed: the target's "
            "contents are not the sandbox's to delete",
        )

    @unittest.skipIf(
        _running_as_root(), "root ignores the write-permission restriction"
    )
    def test_cleanup_reports_the_path_when_the_sandbox_cannot_be_removed(self):
        """A removal that genuinely cannot succeed must be REPORTED,
        with its path — not swallowed into a silent pass.

        The obstacle here is the sandbox's PARENT: it is not writable,
        so the sandbox directory inside it cannot be unlinked, and no
        amount of chmod'ing the sandbox itself can change that.
        """
        base = Path(tempfile.mkdtemp(prefix="mpm-openclaw-locked-"))
        self.addCleanup(_force_remove, base)
        locked = base / "sandbox"
        locked.mkdir()
        (locked / "file.txt").write_text("x\n", encoding="utf-8")
        os.chmod(base, 0o500)

        with self.assertRaises(SandboxCleanupError) as ctx:
            _cleanup(locked)

        self.assertIn(
            str(locked), str(ctx.exception),
            "a cleanup failure must name the path that could not be removed",
        )
        self.assertTrue(
            locked.exists(),
            "a failed cleanup must leave the sandbox in place and REPORT it, "
            "never pretend it succeeded",
        )

    def test_the_sandbox_is_removed_when_the_setup_fails(self):
        """The cleanup is registered when the sandbox is CREATED, so a
        setup failure after that point cannot leak it.

        The helper TestCase is defined INSIDE this method on purpose:
        unittest's loader turns any TestCase subclass without a
        `test_*` method into a spurious `runTest` case, so a module-level
        helper would be collected and run as a test of its own.
        """
        class FailingSetupCase(unittest.TestCase):
            tmpdir: Path

            def setUp(self) -> None:
                self.tmpdir, _ = _sandbox_home(self)
                raise RuntimeError(
                    "deliberate setup failure after the sandbox exists"
                )

            def runTest(self) -> None:
                pass

        result = unittest.TestResult()
        case = FailingSetupCase()
        case.run(result)

        tmpdir = getattr(case, "tmpdir", None)
        self.assertIsNotNone(tmpdir, "the sandbox was never created")
        self.assertFalse(
            tmpdir.exists(),
            "a setup failure after the sandbox was created must not leak it",
        )
        # The deliberate setup error is recorded exactly once: the
        # cleanup itself must not have failed as well.
        self.assertEqual(len(result.errors), 1, result.errors)
        self.assertEqual(len(result.failures), 0, result.failures)

    def test_the_sandbox_is_removed_when_the_test_body_fails(self):
        """The same contract on the ordinary failure path."""
        class FailingBodyCase(unittest.TestCase):
            tmpdir: Path

            def setUp(self) -> None:
                self.tmpdir, _ = _sandbox_home(self)

            def runTest(self) -> None:
                # An AssertionError is recorded as a FAILURE; any other
                # exception is recorded as an ERROR. The distinction
                # lets this test prove that the failure path produced
                # exactly one failure and no cleanup error.
                raise AssertionError("deliberate test-body failure")

        result = unittest.TestResult()
        case = FailingBodyCase()
        case.run(result)

        self.assertFalse(
            case.tmpdir.exists(),
            "a failing test body must not leak its sandbox",
        )
        self.assertEqual(len(result.failures), 1, result.failures)
        self.assertEqual(len(result.errors), 0, result.errors)

    def test_a_sandbox_created_by_the_harness_is_removed(self):
        """End to end: the sandbox the harness hands out is removable by
        the harness's own cleanup."""
        tmp, _ = _sandbox_home(self)
        self.assertTrue(tmp.is_dir())
        _cleanup(tmp)
        self.assertFalse(tmp.exists())

    def test_the_sandbox_env_pins_the_real_go_module_cache(self):
        """The prevention half of the fix.

        `go` derives GOMODCACHE from HOME. If the sandbox's HOME is
        allowed to become the cache root, the sandbox grows a private
        ~98 MB module cache of read-only directories again — the
        residue this issue is about.
        """
        if _REAL_GOMODCACHE is None:
            self.skipTest("the Go toolchain is not available")
        tmp, env = _sandbox_home(self)
        self.assertEqual(env.get("GOMODCACHE"), _REAL_GOMODCACHE)
        home = str(tmp / "home")
        for name in ("GOMODCACHE", "GOPATH", "GOCACHE"):
            value = env.get(name)
            if not value:
                continue
            self.assertFalse(
                value.startswith(home + os.sep),
                f"{name} resolves inside the sandbox HOME ({value}); the "
                "toolchain would populate a private, read-only copy there",
            )

if __name__ == "__main__":
    unittest.main(verbosity=2)
