#!/usr/bin/env python3
"""install_runtime_assets.py — provision runtime definition assets.

WHY THIS EXISTS
---------------

`mode/*.md`, `persona/*.md`, and `drills/*.yaml` are loaded at runtime
(see internal/core/router.go:97-98, internal/core/mode.go:44,
internal/core/persona.go:41, cmd/mpm/drill_cmds.go:96). Historically
they were git-tracked source sitting at the runtime root, which only
worked because the checkout IS `~/.mpm`. If the source checkout ever
moves to e.g. `~/src/mpm`, a pure runtime root at `~/.mpm` would have
no mode, persona, or drill definitions at all.

This script changes the OWNERSHIP of those directories without changing
any runtime lookup path. `$MPM_WORKSPACE/mode/`, `.../persona/`, and
`.../drills/` remain the only places the binaries look. The router,
CLI, MCP server, scheduler, and drill runner are untouched.

Both install surfaces call this one script:

    make install            -> Makefile target `install-runtime-assets`
    ./install.sh            -> phase_runtime_assets

`make build`, `make test`, and `make release-gate` MUST NOT invoke it.
A build is not a deployment.

OWNERSHIP MODEL
---------------

Three files own the same directory, and conflating them is how upgrades
destroy operator work. The manifest is what makes the difference
recoverable:

    stock + unmodified   MPM provisioned the file; refresh it when
                         upstream changes (CASE D).

    stock + modified     operator edited a provisioned file. Preserve
                         it and report the conflict (CASE E).

    custom               the file is not in the source tree at all.
                         Never touched, never listed in the manifest.

Ownership is recorded in `<runtime-root>/config/runtime-assets.json`,
which records the content hash of what was last installed per relative
path. That hash is the only durable question the next run has to
answer: "is what I find on disk still what I put there?"

Two extremes are explicitly rejected. Blind `cp -f` destroys local
edits. Copy-if-missing means a stock definition can never receive an
upstream fix. The cases below are the space between them.

MANIFEST SAFETY
---------------

The manifest is written atomically (`<target>.tmp` + `os.replace`), the
same idiom used by internal/scheduler/state.go:118-129 and
internal/core/config/config.go:177-181. It contains only bounded
metadata: relative paths and SHA-256 hex digests. It never contains
absolute source-checkout paths, file contents, database rows, or
credentials.

A malformed, partial, or unknown-version manifest FAILS CLOSED. It is
never silently treated as "fresh", because a fresh manifest plus a
blind copy is exactly how local edits get destroyed.

EXIT CODES
----------

    0   reconciliation completed (conflicts may still be reported)
    1   usage / environment error
    2   manifest unreadable, malformed, or unknown version (fail closed)
    3   filesystem error while provisioning
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import shutil
import sys
import tempfile
from pathlib import Path

# Version of the manifest schema. Bump when the on-disk shape changes.
# An unknown version is refused rather than migrated implicitly: a
# migration path from a schema this installer does not understand would
# be guesswork about ownership, and guessing wrong overwrites operator
# files.
MANIFEST_VERSION = 1

MANIFEST_RELPATH = Path("config") / "runtime-assets.json"

# Source-managed asset directories. The value is the file suffix that
# marks a provisionable definition file.
#
# README.md is deliberately INCLUDED. It is genuine operator
# documentation for a runtime directory the operator now owns and edits,
# and every runtime loader already rejects it as a selectable
# definition via internal.IsDefinitionFile (internal/core/
# definition.go:66), consulted by router_loader.go:85, mode.go:137, and
# persona.go:124. Shipping the docs alongside the definitions they
# document is more useful than shipping definitions with no explanation.
ASSET_DIRS = {
    "mode": ".md",
    "persona": ".md",
    "drills": ".yaml",
}

# ASSET_GROUPS partitions the assets by OWNERSHIP LIFETIME.
#
# A versioned runtime bundle and a persistent data root have different
# lifetimes, so the assets they hold must not be provisioned together:
#
#   definitions   mode/, persona/, drills/ -- the operator may edit these.
#                 The reconciler refuses to overwrite an operator's edit, so
#                 they are OPERATOR-OWNED and belong in the data root, where
#                 they survive every upgrade.
#
#   host-assets   agent_installation/** -- the per-host adapters, their
#                 reconcilers and the shared behavioural protocol. These are
#                 RELEASE-SCOPED: they change with the release and must roll
#                 back with it, so they belong in the bundle.
#
# WHY THE SPLIT IS NOT OPTIONAL. A version switch replaces a bundle
# wholesale. If the operator's definitions lived in the bundle, the switch
# would replace them -- and the reconciler's refusal to overwrite an
# operator's edit (CASE C and CASE E) would turn every upgrade into a
# conflict report for files the operator had deliberately customised.
#
# The default (no --groups) provisions everything into one root, which is
# exactly the pre-split behaviour.
ASSET_GROUPS = {
    "definitions": ("mode/", "persona/", "drills/"),
    "host-assets": ("agent_installation/",),
}

# Explicit, enumerated assets. ASSET_DIRS cannot express these because it is
# a (directory, suffix) pair and onboarding needs files that share a
# directory with different suffixes plus per-adapter manifests.
#
# `mpm onboard` inspects installed hosts by running
# agent_installation/scripts/check_installed_managed_blocks.py, which
# locateHostInspector() (cmd/mpm/onboard_cmds.go:1026) resolves
# repo-relative: MPM_REPO_ROOT, then up from the executable, then up from
# the CWD. An installed binary at ~/.mpm/bin/mpm satisfies none of those
# unless invoked from a source checkout, so onboard reports "inspection
# unavailable" from anywhere else. Staging these files into the runtime
# root is what makes the executable's own upward walk succeed.
#
# Both halves are required. Staging the .py files alone is WORSE than
# staging neither: check_installed_managed_blocks.py:238-249 reads
# AGENT_INSTALLATION/<adapter>/reconcile.json and fails closed to ABSENT
# when the manifest or the reconciler module is missing, so a half-staged
# install converts "I could not look" into a false "no hosts installed".
#
# block_provenance.py belongs here for a different reason: every
# per-adapter installer imports it by path (they resolve the shared
# scripts directory as a sibling of the adapter directory), so a runtime
# root without it cannot install or refresh ANY managed block — the
# adapters die at import time. The per-adapter scripts/*.py files are
# discovered automatically (see discover_assets); the SHARED scripts
# are an explicit list, so a new shared module has to be added here or
# it silently does not ship.
#
# scripts/tests/test_runtime_asset_provisioning.py pins the invariant:
# every shared module an adapter imports by path must be in this list.
ONBOARDING_SUPPORT = [
    "agent_installation/MPM_AGENT_INTEGRATION_SNIPPETS.md",
    "agent_installation/scripts/block_provenance.py",
    "agent_installation/scripts/check_installed_managed_blocks.py",
    "agent_installation/scripts/managed_block_convergence.py",
    "agent_installation/scripts/reconcile_managed_blocks.py",
    "agent_installation/scripts/render_managed_blocks.py",
    "agent_installation/scripts/stage_runtime_package.sh",
]

# The shared behavioural protocol, staged so the path the managed block
# advertises actually resolves.
#
# Every installed managed block carries this header line:
#
#   <!-- Full behavioural protocol: ~/.mpm/agent_installation/mpm-agent-protocol.md -->
#
# It has advertised that runtime path since the block was introduced,
# but nothing ever staged the file, so on every installed machine that
# pointer resolved to a path that did not exist. An agent that followed
# it — which is exactly what it is invited to do — found nothing.
#
# The protocol is the detailed semantics behind the managed block's
# summary rules (agent_installation/INSTALL.md names it as the
# source-of-truth tier below the adapter implementation). The block is
# the always-loaded summary; this document is what an agent reads when
# it needs the full contract. Without it installed, that distinction is
# invisible.
#
# This stages the existing canonical file. It does not create a second
# copy: the repo file remains the single source of truth, and the
# runtime root holds a provisioned asset like every other entry above.
AGENT_PROTOCOL_DOCS = [
    "agent_installation/mpm-agent-protocol.md",
]

# Per-adapter templates/*.snippet files are discovered by scan (see
# discover_source_assets), not listed here. They are NOT optional: each
# reconcile.json names its snippet via "@/templates/<name>.snippet", and
# render_managed_blocks.py resolves that against the staged adapter
# directory. Without them the inspector reaches main(), passes the
# existence checks, and then fails while rendering — reported as
# "inspector failed: exit status 2" rather than as a missing asset, which
# is a materially worse diagnostic than a clean absence.
#
# Per-adapter install.sh entry points and every regular file under
# scripts/ are likewise discovered by scan. They are runtime files, not
# tests: reconcile invokes the installer with --install-hook, which reads
# the hook script from the adapter's scripts/ directory, and operators /
# `mpm onboard --hosts install` invoke the adapter's install.sh directly.
# Staging only scripts/*.py left both missing in a provisioned runtime.

# Runtime directories are created 0755 and definition files 0644: owned
# by the installing user and freely editable, because the operator is
# expected to customize them. This deliberately matches what a
# git checkout produces (see the umask policy note in
# internal/core/config/umask.go:50 — mode/ and persona/ are operator
# config, and config/fileperms.go:22-25 explicitly excludes them from
# the 0700/0600 sensitive-state tightening).
#
# Executable source assets (adapter install.sh entry points, the Claude
# Code SessionStart hook) keep 0755 when provisioned: losing the bit
# makes the documented `cd .../mpm-claude-code && ./install.sh` fail in a
# provisioned runtime.
DIR_MODE = 0o755
FILE_MODE = 0o644
EXEC_MODE = 0o755


def asset_mode(src: Path) -> int:
    """Destination mode for a provisioned asset: preserve owner-exec."""
    try:
        if src.stat().st_mode & 0o111:
            return EXEC_MODE
    except OSError:
        pass
    return FILE_MODE

# Runtime root is private; it holds the database and backups.
RUNTIME_ROOT_MODE = 0o700


class ManifestError(Exception):
    """Manifest is unreadable, malformed, or of an unknown version.

    Always fatal. See MANIFEST SAFETY above.
    """


class Result:
    """Accumulates per-asset outcomes and the operator-facing report."""

    def __init__(self) -> None:
        self.actions: list[tuple[str, str, str]] = []  # (kind, relpath, detail)

    def add(self, kind: str, relpath: str, detail: str = "") -> None:
        self.actions.append((kind, relpath, detail))

    def conflicts(self) -> list[tuple[str, str, str]]:
        return [a for a in self.actions if a[0] == "conflict"]

    def changed(self) -> list[tuple[str, str, str]]:
        return [a for a in self.actions if a[0] in ("provisioned", "refreshed", "adopted")]


# --------------------------------------------------------------------------
# Hashing
# --------------------------------------------------------------------------


def sha256_file(path: Path) -> str:
    """Return the hex SHA-256 of a file's contents.

    Chunked so a large asset cannot blow the interpreter's memory
    budget; definition files are small today but this is cheap
    insurance for operator-authored files that land here.
    """
    h = hashlib.sha256()
    with path.open("rb") as fh:
        for chunk in iter(lambda: fh.read(1024 * 1024), b""):
            h.update(chunk)
    return h.hexdigest()


# --------------------------------------------------------------------------
# Atomic writes
# --------------------------------------------------------------------------


def atomic_write_bytes(target: Path, data: bytes, mode: int = FILE_MODE) -> None:
    """Write `data` to `target` atomically.

    Writes a sibling temp file in the SAME directory (so os.replace is a
    same-filesystem rename and therefore atomic per POSIX rename(2)),
    fsyncs it, then renames into place. A concurrent reader — an agent
    reading a mode file while an install runs — sees either the old
    bytes or the new bytes, never a truncated file.

    The temp file is created with O_EXCL semantics via mkstemp so two
    concurrent installs cannot collide on the same scratch name.
    """
    target.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp_name = tempfile.mkstemp(
        dir=str(target.parent), prefix=target.name + ".", suffix=".tmp"
    )
    tmp = Path(tmp_name)
    try:
        with os.fdopen(fd, "wb") as fh:
            fh.write(data)
            fh.flush()
            os.fsync(fh.fileno())
        os.chmod(tmp, mode)
        os.replace(tmp, target)
    except BaseException:
        # Never leave a partial scratch file behind for the next run to
        # trip over, and never leave the target half-written.
        try:
            tmp.unlink()
        except OSError:
            pass
        raise
    # Durability of the rename itself.
    try:
        dir_fd = os.open(str(target.parent), os.O_RDONLY)
        try:
            os.fsync(dir_fd)
        finally:
            os.close(dir_fd)
    except OSError:
        # Directory fsync is not supported everywhere (and is not
        # required for correctness of the rename itself). The rename has
        # already happened at this point.
        pass


def atomic_write_manifest(target: Path, payload: dict) -> None:
    """Serialize and atomically install the manifest.

    The manifest carries no mode bits of its own worth speaking of; it
    lives inside the runtime root's private config directory, so it is
    written 0600 like other internal state.
    """
    text = json.dumps(payload, indent=2, sort_keys=True) + "\n"
    atomic_write_bytes(target, text.encode("utf-8"), mode=0o600)


# --------------------------------------------------------------------------
# Manifest
# --------------------------------------------------------------------------


def load_manifest(path: Path) -> dict:
    """Load and validate the manifest, failing closed on any doubt.

    A missing manifest is the legitimate fresh-install case and yields an
    empty record set. Anything PRESENT but not exactly what this version
    expects raises ManifestError. The distinction matters: "absent"
    means we have never claimed ownership of anything, while "present
    and unreadable" means we may have — and treating that as fresh would
    authorize overwrites we never actually know are safe.
    """
    if not path.exists():
        return {"version": MANIFEST_VERSION, "assets": {}}

    try:
        raw = path.read_text(encoding="utf-8")
    except OSError as exc:
        raise ManifestError(f"cannot read manifest {path}: {exc}") from exc

    if raw.strip() == "":
        # An interrupted write that predates the atomic-rename guarantee
        # can leave a zero-length file. Same reasoning as unreadable:
        # we cannot prove we own nothing.
        raise ManifestError(
            f"manifest {path} is empty; refusing to treat it as a fresh install "
            "because ownership of existing files cannot be proven. "
            "Restore it from backup, or move it aside to force an explicit re-adoption."
        )

    try:
        data = json.loads(raw)
    except json.JSONDecodeError as exc:
        raise ManifestError(
            f"manifest {path} is not valid JSON ({exc}); refusing to continue. "
            "Restore it from backup, or move it aside to force an explicit re-adoption."
        ) from exc

    if not isinstance(data, dict):
        raise ManifestError(f"manifest {path} must be a JSON object, got {type(data).__name__}")

    version = data.get("version")
    if version != MANIFEST_VERSION:
        raise ManifestError(
            f"manifest {path} declares version {version!r}, this installer understands "
            f"{MANIFEST_VERSION}. Refusing to continue rather than guess at ownership. "
            "Upgrade the installer, or move the manifest aside to re-adopt explicitly."
        )

    assets = data.get("assets")
    if not isinstance(assets, dict):
        raise ManifestError(f"manifest {path} has no valid 'assets' object")

    for rel, entry in assets.items():
        if not isinstance(entry, dict) or not isinstance(entry.get("sha256"), str):
            raise ManifestError(
                f"manifest {path} entry {rel!r} is malformed (expected an object with a "
                "string 'sha256')"
            )
        # Ownership records are runtime-root-relative by construction.
        # A leading slash or a '..' segment would let a corrupted
        # manifest steer reconciliation outside the runtime root.
        p = Path(rel)
        if p.is_absolute() or ".." in p.parts:
            raise ManifestError(
                f"manifest {path} entry {rel!r} is not a safe runtime-relative path"
            )

    return {"version": MANIFEST_VERSION, "assets": dict(assets)}


def save_manifest(path: Path, manifest: dict) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    atomic_write_manifest(path, manifest)


# --------------------------------------------------------------------------
# Source discovery
# --------------------------------------------------------------------------


def discover_source_assets(source_root: Path) -> list[str]:
    """Return sorted runtime-relative paths of all source-managed assets.

    Sorted so reconciliation order — and therefore the operator-facing
    report — is deterministic across runs.
    """
    found: list[str] = []
    for subdir, suffix in ASSET_DIRS.items():
        d = source_root / subdir
        if not d.is_dir():
            continue
        for entry in sorted(d.iterdir()):
            if entry.is_file() and entry.suffix == suffix:
                found.append(f"{subdir}/{entry.name}")

    # Onboarding support and the shared behavioural protocol. The
    # enumerated lists are used verbatim; a missing entry is skipped
    # rather than fatal, because a partial source tree (a per-adapter
    # checkout, a vendored install) legitimately lacks some of them and
    # should still provision what it does have.
    for rel in ONBOARDING_SUPPORT + AGENT_PROTOCOL_DOCS:
        if (source_root / rel).is_file():
            found.append(rel)

    # Per-adapter reconcile.json and templates. Enumerated by scan rather
    # than hardcoded, so adding an adapter needs no change here — the
    # omission that made this whole gap invisible is exactly the kind a
    # static list invites.
    ai = source_root / "agent_installation"
    if ai.is_dir():
        for entry in sorted(ai.iterdir()):
            if not entry.is_dir():
                continue
            manifest = entry / "reconcile.json"
            if manifest.is_file():
                found.append(f"agent_installation/{entry.name}/reconcile.json")
            installer = entry / "install.sh"
            if installer.is_file():
                found.append(installer.relative_to(source_root).as_posix())
            for tmpl in sorted(entry.glob("templates/*.snippet")):
                if tmpl.is_file():
                    # `entry` is absolute, so glob returns absolute paths;
                    # every other entry here is source-root relative.
                    found.append(tmpl.relative_to(source_root).as_posix())
            # Per-adapter agent definitions under templates/agents/.
            # OpenCode's install.sh installs the isolated reviewer from
            # templates/agents/mpm-reviewer.md; omitting them from the
            # release-scoped assets made a provisioned runtime unable
            # to reconcile. Stage every regular file beside the
            # snippets so a new agent definition travels with them.
            for tmpl in sorted(entry.glob("templates/agents/*")):
                if tmpl.is_file():
                    found.append(tmpl.relative_to(source_root).as_posix())
            # Per-adapter installer modules and runtime helper scripts.
            # SECTION_BUILDERS (check_installed_managed_blocks.py:149) maps
            # an adapter to a module it imports by file path to build the
            # expected block, and those modules import their own siblings
            # (jsonc_config, claude_mcp_config). Staging every regular file
            # under scripts/ per adapter (not just *.py) avoids both a
            # partial import graph and a missing non-Python runtime script
            # such as mpm-claude-code's SessionStart hook.
            for mod in sorted(entry.glob("scripts/*")):
                if mod.is_file():
                    found.append(mod.relative_to(source_root).as_posix())

    return sorted(found)


# --------------------------------------------------------------------------
# Reconciliation
# --------------------------------------------------------------------------


def _same_file(a: Path, b: Path) -> bool:
    """True when a and b are the same filesystem object.

    Handles the transitional canonical layout, where the source checkout
    IS the runtime root and `mode/default.md` on the source side is the
    very same inode as its destination. Without this check the copier
    would read and rewrite a file with itself.
    """
    try:
        return a.samefile(b)
    except OSError:
        # One of them does not exist yet, or is unreadable. Fall back to
        # a resolved-path comparison, which still catches the case where
        # neither exists yet but the paths are textually the same file.
        try:
            return os.path.realpath(a) == os.path.realpath(b)
        except OSError:
            return False


def reconcile(source_root: Path, runtime_root: Path, dry_run: bool = False,
              groups: list[str] | None = None) -> Result:
    """Reconcile source-managed assets into the runtime root.

    Implements the ownership cases:

      A  destination absent, never managed      -> provision, record
      B  destination present, no record,        -> adopt without rewriting
         byte-identical to source
      C  destination present, no record,        -> preserve, report as
         differs from source                      operator-owned
      D  destination matches its recorded hash  -> source unchanged: no-op
                                                   source changed:   refresh
      E  destination differs from recorded hash -> preserve, report conflict
      F  source removed a managed file          -> retain runtime copy,
                                                   drop the record
      G  destination for a managed file is      -> respect it as an
         missing                                  intentional local deletion

    Case G is the conservative one. Resurrecting a file an operator
    deliberately deleted is surprising and, for a mode or persona,
    silently reactivates behavior they turned off. The manifest record
    is intentionally RETAINED in this case so the deletion stays
    respected on every subsequent run instead of decaying back into
    case A on the next upgrade.
    """
    result = Result()
    manifest_path = runtime_root / MANIFEST_RELPATH
    manifest = load_manifest(manifest_path)
    records: dict[str, dict] = manifest["assets"]

    source_assets = discover_source_assets(source_root)
    scope_prefixes: tuple[str, ...] | None = None
    if groups:
        # Restrict the source set to the requested ownership groups.
        #
        # The filter is by PATH PREFIX, so an asset that belongs to
        # neither group is simply not provisioned into either root --
        # which is correct: the two roots together must cover the whole
        # asset set, and an asset in neither group is one this installer
        # does not manage.
        scope_prefixes = tuple(p for g in groups for p in ASSET_GROUPS[g])
        source_assets = [a for a in source_assets if a.startswith(scope_prefixes)]
    source_set = set(source_assets)

    if not dry_run and not runtime_root.exists():
        runtime_root.mkdir(parents=True, exist_ok=True)
        try:
            os.chmod(runtime_root, RUNTIME_ROOT_MODE)
        except OSError:
            pass

    for rel in source_assets:
        src = source_root / rel
        dst = runtime_root / rel
        rec = records.get(rel)
        src_hash = sha256_file(src)

        if not dst.exists():
            if rec is not None:
                # CASE G — previously managed, now absent. Treat as an
                # intentional local deletion; do not resurrect.
                result.add("kept-deleted", rel, "previously provisioned, now removed locally")
                continue

            # CASE A — absent and never managed. Provision it.
            # Directory creation is a write too: --dry-run must leave the
            # runtime root exactly as it found it, empty scaffolding
            # included, or the flag reports a no-op it did not perform.
            if not dry_run:
                dst.parent.mkdir(parents=True, exist_ok=True)
                try:
                    os.chmod(dst.parent, DIR_MODE)
                except OSError:
                    pass
                atomic_write_bytes(dst, src.read_bytes(), mode=asset_mode(src))
            records[rel] = {"sha256": src_hash}
            result.add("provisioned", rel, src_hash[:12])
            continue

        # The transitional case: source root == runtime root.
        if _same_file(src, dst):
            # Adopting in place is the only safe action. Copying a file
            # onto itself would truncate it first on most implementations.
            if rec is None:
                records[rel] = {"sha256": src_hash}
                result.add("adopted", rel, "source and destination are the same file")
            else:
                rec["sha256"] = src_hash
                result.add("unchanged", rel, "source and destination are the same file")
            continue

        dst_hash = sha256_file(dst)

        if rec is None:
            if dst_hash == src_hash:
                # CASE B — identical to source but unrecorded. Adopt it
                # WITHOUT rewriting, so the file's mtime stays put and
                # any tooling watching the directory sees no churn.
                records[rel] = {"sha256": src_hash}
                result.add("adopted", rel, "byte-identical to source, adopted without rewrite")
            else:
                # CASE C — differs from source and we never claimed it.
                # Claiming ownership would arm a future refresh that
                # overwrites operator work.
                result.add(
                    "operator-owned",
                    rel,
                    "differs from source and was never provisioned; preserving untouched",
                )
            continue

        if dst_hash != rec["sha256"]:
            # CASE E — we provisioned this, and it no longer matches what
            # we wrote. The operator edited it. Never overwrite.
            result.add(
                "conflict",
                rel,
                "locally modified since install; preserving. Upstream changes are NOT applied. "
                "Reconcile manually, or move the file aside and re-run to re-adopt upstream.",
            )
            continue

        # CASE D — destination is exactly what we last installed.
        if src_hash == rec["sha256"]:
            result.add("unchanged", rel, "up to date")
            continue

        # Upstream changed and our copy is untouched: safe refresh.
        previous = rec["sha256"]
        if not dry_run:
            atomic_write_bytes(dst, src.read_bytes(), mode=asset_mode(src))
        rec["sha256"] = src_hash
        result.add(
            "refreshed",
            rel,
            f"upstream changed {previous[:12]} -> {src_hash[:12]}; refreshed from source",
        )

    # CASE F — a managed file the source tree no longer ships.
    #
    # The sweep is SCOPED to the groups this run owns. A group-scoped
    # reconcile must not release ownership of assets outside its groups:
    # the data root and the bundle are separate roots in the real
    # deployment, and a reconcile of one into the other root must leave
    # the other root's records untouched.
    stale_candidates = set(records) - source_set
    if scope_prefixes is not None:
        stale_candidates = {
            rel for rel in stale_candidates if rel.startswith(scope_prefixes)
        }
    for rel in sorted(stale_candidates):
        dst = runtime_root / rel
        if not dst.exists():
            # Case G territory: operator removed it. Drop the record —
            # with no file and no source, there is nothing left to own.
            del records[rel]
            result.add("forgotten", rel, "managed file and source copy both absent")
            continue
        dst_hash = sha256_file(dst)
        if dst_hash == records[rel]["sha256"]:
            # Unmodified runtime copy of an upstream-deleted definition.
            # Retain it: the operator may be actively using it, and
            # deleting a working definition because upstream dropped it
            # is a destructive surprise. Ownership is released so the
            # file is never touched again.
            del records[rel]
            result.add(
                "unmanaged",
                rel,
                "no longer shipped upstream; runtime copy retained and ownership released",
            )
        else:
            del records[rel]
            result.add(
                "unmanaged",
                rel,
                "no longer shipped upstream and locally modified; retained untouched",
            )

    if not dry_run:
        save_manifest(manifest_path, {"version": MANIFEST_VERSION, "assets": records})

    return result


# --------------------------------------------------------------------------
# Reporting
# --------------------------------------------------------------------------


def report(result: Result, dry_run: bool) -> None:
    prefix = "[runtime-assets] DRY RUN " if dry_run else "[runtime-assets] "
    by_kind: dict[str, list[tuple[str, str]]] = {}
    for kind, rel, detail in result.actions:
        by_kind.setdefault(kind, []).append((rel, detail))

    if not result.actions:
        print(f"{prefix}nothing to reconcile; runtime definitions already match source")
        return

    for kind in (
        "provisioned",
        "refreshed",
        "adopted",
        "unchanged",
        "kept-deleted",
        "forgotten",
        "unmanaged",
        "operator-owned",
        "conflict",
    ):
        entries = by_kind.get(kind)
        if not entries:
            continue
        for rel, detail in entries:
            line = f"{prefix}{kind:>14}  {rel}"
            if detail:
                line += f"  ({detail})"
            print(line)

    conflicts = result.conflicts()
    if conflicts:
        print()
        print(
            f"{prefix}{len(conflicts)} file(s) have local modifications that upstream "
            "changes did not touch:"
        )
        for rel, _ in conflicts:
            print(f"{prefix}    - {rel}")
        print(
            f"{prefix}These files are operator-owned now. Nothing was overwritten. "
            "Review each diff, then either keep your version (delete the manifest entry "
            "by moving the file aside) or accept upstream (delete the file and re-run)."
        )


# --------------------------------------------------------------------------
# Entry point
# --------------------------------------------------------------------------


def default_runtime_root() -> Path:
    env = os.environ.get("MPM_WORKSPACE", "").strip()
    if env:
        return Path(env).expanduser()
    return Path.home() / ".mpm"


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(
        description="Provision mode/persona/drill definitions into an MPM runtime root.",
    )
    parser.add_argument(
        "--source-root",
        type=Path,
        default=Path(__file__).resolve().parent.parent,
        help="Checkout providing the stock definitions (default: this script's repository).",
    )
    parser.add_argument(
        "--runtime-root",
        type=Path,
        default=None,
        help="Destination runtime root (default: $MPM_WORKSPACE, else ~/.mpm).",
    )
    parser.add_argument(
        "--dry-run",
        action="store_true",
        help="Report intended operations without writing anything.",
    )
    parser.add_argument(
        "--groups",
        nargs="+",
        choices=sorted(ASSET_GROUPS),
        default=None,
        help=(
            "Provision only these asset groups (default: all). "
            "'definitions' is operator-owned and survives upgrades; "
            "'host-assets' is release-scoped and belongs in a bundle."
        ),
    )
    args = parser.parse_args(argv)

    source_root = args.source_root.expanduser().resolve()
    runtime_root = (
        args.runtime_root.expanduser().resolve()
        if args.runtime_root
        else default_runtime_root().resolve()
    )

    if not source_root.is_dir():
        print(f"[runtime-assets] FAIL: source root {source_root} is not a directory", file=sys.stderr)
        return 1

    try:
        result = reconcile(source_root, runtime_root, dry_run=args.dry_run,
                           groups=args.groups)
    except ManifestError as exc:
        print(f"[runtime-assets] FAIL: {exc}", file=sys.stderr)
        return 2
    except OSError as exc:
        print(f"[runtime-assets] FAIL: filesystem error: {exc}", file=sys.stderr)
        return 3

    report(result, args.dry_run)
    return 0


if __name__ == "__main__":
    sys.exit(main())