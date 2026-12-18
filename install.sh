#!/usr/bin/env bash
#
# install.sh — MPM user-space install (alpha baseline)
#
# Provisions the MPM cognitive substrate in a single user's context,
# no root required. This is the only install path; the legacy
# /var/lib/mpm + system systemd mode has been removed.
#
# Ownership boundary (host-agnostic contract, enforced since 2026-09-16):
#   This script owns the MPM substrate ONLY. It is intentionally
#   host/framework agnostic: it does NOT detect, invoke, register
#   with, or restart any agent framework (OpenClaw, Claude Code,
#   OpenCode, Pi, Hermes, …). Framework-specific MCP / plugin
#   wiring lives exclusively under agent_installation/ and is
#   installed by each host's own installer. See
#   agent_installation/INSTALL.md for framework discovery and per-host
#   dispatch.
#
# What this script does:
#   1. Builds binaries (mpm, mpm-mcp, mpm-scheduler, mpm-critic, mpm-telemetry)
#      into the checkout's .build/bin/ — disposable developer artifacts
#   2. Promotes them to $HOME/.mpm/bin/ (canonical install — same root as
#      data). Promotion is explicit and unconditional; the installed
#      `mpm` IS the compiled binary (no shell wrapper — MPM_WORKSPACE
#      defaulting is handled inside the binary)
#   3. Creates $HOME/.mpm/ as the runtime data root (0700/0600 enforced
#      by the binary's startup gate)
#   4. Installs and enables the USER-level systemd service at
#      $HOME/.config/systemd/user/mpm-scheduler.service
#   5. Enables systemd user lingering (loginctl enable-linger) so the
#      scheduler survives logout
#   6. Creates ~/.local/bin and symlinks `mpm` and `mpm-mcp` into it
#      (so subprocesses that inherit the user PATH can resolve them).
#      Internal daemons (mpm-scheduler, mpm-critic, mpm-telemetry) are
#      NOT exposed on PATH — they live only at $PREFIX/bin/ and are
#      invoked by the scheduler / systemd, never directly by the user.
#   7. Warns (read-only) if legacy data exists at /var/lib/mpm/mpm.db —
#      operator must migrate manually if they want to keep it. The
#      script NEVER touches /var/lib/mpm, NEVER invokes sudo, and NEVER
#      tears down a legacy system unit. The legacy `--system` install
#      path has been removed.
#   8. Validates the substrate end-to-end (mpm health_check, scheduler
#      service, lock file, directives count).
#   9. On ecryptfs encrypted homes (linger + default.target invisibility),
#      installs an XDG autostart entry ~/.config/autostart/mpm-post-decrypt.desktop
#      that runs after login/decrypt: daemon-reload + start scheduler (and
#      telemetry if present), plus graphical-session.target Wants as secondary.
#
# Migration guidance: framework-specific setup (the OpenCode plugin, etc.)
# belongs under agent_installation/mpm-<host>/ and is installed by that
# host's own installer.
#
# Multi-tenant / multi-user safety:
#   - No root required for the default flow; everything lives in $HOME
#   - Runtime data perms are 0700/0600 (enforced by the binary at startup,
#     not by this script)
#   - No global state mutations outside $HOME
#   - Single canonical install location per user ($HOME/.mpm) — no PATH
#     ordering, no /usr/local copies, no XDG split, no drift between
#     shells
#   - The PATH surface is exactly two entries: ~/.local/bin/mpm and
#     ~/.local/bin/mpm-mcp. Internal daemons never appear there.
#
# Usage:
#   ./install.sh              # full user-space install (no sudo)
#   ./install.sh --check      # preflight only (no changes)
#   ./install.sh --dry-run    # print intended actions
#   ./install.sh --validate   # post-install check
#   ./install.sh --uninstall  # remove installed artifacts
#
# (The dedicated uninstaller at ./uninstall.sh is the canonical
# removal entry point — it supports --dry-run / --purge / --shred.
# This script keeps --uninstall as a thin alias for backward
# compatibility.)
#
# Environment overrides:
#   PREFIX       Install prefix (default: $HOME/.mpm)
#   DATA_ROOT    Runtime data root (default: $HOME/.mpm)
#   USER_NAME    Target user (default: current user)
#
# Idempotency:
#   Re-running on an existing install detects the state and acts
#   accordingly. It does NOT auto-delete data. Existing mpm binary at
#   $PREFIX/bin/mpm is backed up before the wrapper overwrites it.
#
# Exit codes:
#   0  success
#   1  preflight failed (prereqs missing, env wrong)
#   2  build failed
#   3  install failed (permissions, disk)
#   4  service start failed
#   5  validation failed

set -euo pipefail

# ---------- constants ----------
readonly SCRIPT_NAME=$(basename "$0")
SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
# install.sh lives at the repo root. REPO_ROOT is its own directory,
# which is also the canonical install prefix in production ($HOME/.mpm).
readonly REPO_ROOT="$SCRIPT_DIR"
# PROJECT_ROOT stays equal to SCRIPT_DIR (the installer's working
# directory) for backward-compatibility with code that has historically
# referred to $PROJECT_ROOT for build/script locations — but for new
# callers prefer $REPO_ROOT for repo-wide paths.
readonly PROJECT_ROOT="$REPO_ROOT"
readonly SERVICE_NAME="mpm-scheduler"
# Read-only migration warning target. The script NEVER writes here and
# NEVER invokes sudo. Legacy data migration is the operator's job.
readonly LEGACY_DATA="/var/lib/mpm"
readonly LOG_PREFIX="[mpm-install]"
# User PATH surface for the two binaries subprocesses should resolve by name.
# Internal daemons (mpm-scheduler, mpm-critic, mpm-telemetry) are NOT
# symlinked here — they live only at $PREFIX/bin/ and are invoked by
# systemd, never directly by the user. This is the post-install fix
# against PATH corruption: a minimal, predictable surface.
readonly LOCAL_BIN="${HOME}/.local/bin"

# Transactional binary promotion (2026-10-07).
#
# phase_binaries used to copy the five binaries with five independent
# `install -m 0755 src dst` calls. `install` writes each destination in
# place, so any failure partway through the loop left a MIXED release on disk
# — and because GNU `install` unlinks the destination before reading the
# source, an unreadable candidate destroyed the old binary outright. Both were
# reproduced before the fix; see scripts/lib/binary_transaction.sh for the
# transaction, its commit point, and its rollback contract.
#
# The library is shared with the Makefile's `install:` target so the two
# promotion surfaces implement exactly one transaction, in one order.
#
# Loaded LAZILY, on first use, rather than at source time. Several installer
# test harnesses source a stripped copy of this script with the `readonly
# PROJECT_ROOT=` assignment removed and then supply PROJECT_ROOT themselves;
# under `set -u` a top-level expansion of an unset PROJECT_ROOT aborts before
# any phase can run. Nothing here needs the promotion library until
# phase_binaries executes, so that is where it is loaded.
BT_LIB=""
BT_BINARIES=""

load_promotion_lib() {
    [ -n "$BT_BINARIES" ] && return 0
    local lib="${PROJECT_ROOT:-$SCRIPT_DIR}/scripts/lib/binary_transaction.sh"
    if [ ! -r "$lib" ]; then
        printf '[mpm-install] ERROR: missing %s\n' "$lib" >&2
        printf '[mpm-install] The installer requires the transactional promotion library.\n' >&2
        return 1
    fi
    # shellcheck source=scripts/lib/binary_transaction.sh
    . "$lib"
    BT_LIB="$lib"
    # The single canonical promotion order. This used to differ between
    # install.sh (mpm, mpm-scheduler, mpm-critic, mpm-mcp, mpm-telemetry) and
    # the Makefile (mpm, mpm-mcp, mpm-scheduler, ...), which meant a partial
    # promotion left a different mixture depending on which surface ran.
    BT_BINARIES="$BT_DEFAULT_BINARIES"
    return 0
}

# Versioned runtime bundles (2026-10-28).
#
# The bundle library owns the versioned-release layout: staging a
# candidate, validating it, installing it under releases/<rev>, and
# swapping the `current` pointer that names the active runtime.
#
# Loaded LAZILY for the same reason the promotion library is: the
# installer test harnesses source a stripped copy of this script with
# the `readonly PROJECT_ROOT=` assignment removed, and under `set -u` a
# top-level expansion of an unset PROJECT_ROOT aborts before any phase
# can run.
BUNDLE_LIB=""

load_bundle_lib() {
    [ -n "$BUNDLE_LIB" ] && return 0
    local lib="${PROJECT_ROOT:-$SCRIPT_DIR}/scripts/lib/runtime_bundle.sh"
    if [ ! -r "$lib" ]; then
        printf '[mpm-install] ERROR: missing %s\n' "$lib" >&2
        printf '[mpm-install] The installer requires the runtime bundle library.\n' >&2
        return 1
    fi
    # shellcheck source=scripts/lib/runtime_bundle.sh
    . "$lib"
    BUNDLE_LIB="$lib"
    return 0
}

# ---------- mutable state (set by parse_args / preflight) ----------
MODE="install"
ASSUME_YES=0
USER_NAME="${SUDO_USER:-${USER:-$(id -un)}}"
# USE_BUNDLE selects the versioned runtime-bundle layout (D1). It is
# OPT-IN: the default install path is unchanged, because the live
# installation's cutover is a separately authorised operation and must
# not be a side effect of `git pull && ./install.sh`.
USE_BUNDLE=0
# BUNDLE_REV is the release label for the bundle. Empty means "derive it
# from the build".
BUNDLE_REV=""

# ---------- paths (always user-space; resolved by resolve_paths) ----------
PREFIX=""
DATA_ROOT=""
SERVICE_DST=""
# Absolute path to the Makefile's build output directory, discovered from
# `make print-build-dir` during phase_build. It is deliberately NOT
# hardcoded here: the installer and the Makefile previously each carried
# their own copy of the "bin" literal, and a one-sided edit would point the
# installer at a directory `make build` no longer writes to. Empty until
# phase_build runs, and never defaulted to a guessed path — an unresolved
# value is a hard error (see build_dir).
BUILD_DIR=""

# ---------- logging ----------
log()  { printf '%s %s\n' "$LOG_PREFIX" "$*" >&2; }
warn() { printf '%s WARN: %s\n' "$LOG_PREFIX" "$*" >&2; }
err()  { printf '%s ERROR: %s\n' "$LOG_PREFIX" "$*" >&2; }
die()  { err "$1"; exit "${2:-1}"; }
note() { printf '\n%s ===== %s =====\n' "$LOG_PREFIX" "$*" >&2; }

# ---------- helpers ----------
resolve_user_home() {
    if [ -z "$USER_NAME" ]; then
        die "cannot determine target user" 1
    fi
    if ! id "$USER_NAME" >/dev/null 2>&1; then
        die "user '$USER_NAME' does not exist" 1
    fi
}

# Resolve PREFIX / DATA_ROOT / SERVICE_DST permanently to user space.
# Called after parse_args.
#
# PREFIX and DATA_ROOT both default to $HOME/.mpm — i.e. PREFIX/bin and
# DATA_ROOT are siblings under the same root. Single canonical install
# location. No PATH ordering. No drift. The legacy `--system` mode
# (which wrote to /usr/local + /var/lib/mpm) has been removed.
resolve_paths() {
    PREFIX="${PREFIX:-$HOME/.mpm}"
    DATA_ROOT="${DATA_ROOT:-$HOME/.mpm}"
    SERVICE_DST="$HOME/.config/systemd/user/${SERVICE_NAME}.service"
}

# require_bundle_layout_paths
#
# The versioned bundle layout has ONE root: the install prefix and the
# data root must be the SAME directory.
#
# The stable paths are written with the RELATIVE target "current/<name>",
# so they resolve inside the install prefix, while the active pointer
# lives at <data root>/current. With two different directories the
# conversion would create a `current/<name>` symlink that resolves
# against a `current` that does not exist — a dangling symlink naming no
# binary and no host asset — while the conversion reported success.
#
# This refusal happens BEFORE the installer touches the filesystem, so
# an unsupported combination costs nothing: the installation is exactly
# as it was.
#
# It applies to the bundle layout only. The DEFAULT install path puts
# the binaries in the prefix and the state in the data root, and a
# split there is supported and unchanged.
require_bundle_layout_paths() {
    [ "$USE_BUNDLE" = "1" ] || return 0
    if ! load_bundle_lib; then
        die "the runtime bundle library could not be loaded — refusing to continue." 1
    fi
    if ! rb_layout_paths_compatible "$DATA_ROOT" "$PREFIX"; then
        die "the versioned bundle layout requires --prefix and --data-root to name the SAME directory.
Nothing was changed." 1
    fi
}

# ---------- detection ----------
detect_os() {
    if [ -r /etc/os-release ]; then
        . /etc/os-release
        echo "${ID:-linux}"
    else
        echo "unknown"
    fi
}

# Single platform policy for the gateway trusted assets and the official
# tunnel client. Refuses unsupported OS/architecture before building,
# downloading or changing an installation.
check_gateway_platform() {
    local helper="${PROJECT_ROOT:-$SCRIPT_DIR}/scripts/lib/gateway_platform.py"
    if [ ! -f "$helper" ]; then
        die "gateway platform check helper missing at $helper; refusing to continue" 1
    fi
    if ! python3 "$helper"; then
        die "unsupported platform: gateway trusted assets require Linux x86_64; nothing was built or changed" 1
    fi
}

# Detect the init system. systemd is the only supported init; the
# legacy `--system` install path that wrote to /etc/systemd/system
# has been removed (see agent_installation/INSTALL.md for host-specific
# wiring; this script owns the MPM substrate only).
detect_init_system() {
    if command -v systemctl >/dev/null 2>&1 && \
       ([ -d /run/systemd/system ] || [ -d /run/user/"$(id -u)"/systemd ]); then
        echo "systemd"
    else
        echo "none"
    fi
}

# ---------- ecryptfs detection ----------
# Ubuntu encrypted home (ecryptfs) + linger is incompatible: user@UID
# starts at boot via linger (08:01) before PAM unwraps ecryptfs on
# login (08:17). Unit files in ~/.config/systemd/user/ are inside the
# encrypted tree and are invisible until decrypt. default.target is
# reached at 08:01 before they appear, so Wants= are never evaluated
# and Restart= does not help. Fix: post-decrypt autostart that does
# daemon-reload + start after login. See mpm-scheduler.service.user
# comment + commit 14ac32b. Detects via mount, findmnt, and
# /home/.ecryptfs marker.
is_ecryptfs_home() {
    if mount 2>/dev/null | grep -q "on ${HOME} type ecryptfs"; then
        return 0
    fi
    if findmnt -n -o FSTYPE "${HOME}" 2>/dev/null | grep -q ecryptfs; then
        return 0
    fi
    if [ -d "/home/.ecryptfs/${USER_NAME}" ] || [ -d "${HOME}/.ecryptfs" ]; then
        # marker exists but mount may not be active (e.g. after logout) — treat as ecryptfs host
        if mount 2>/dev/null | grep -q "ecryptfs"; then
            return 0
        fi
    fi
    return 1
}

# ---------- legacy detection (READ-ONLY) ----------
# For alpha testers upgrading from the old /var/lib/mpm + system
# systemd install. The script NEVER touches legacy paths and NEVER
# invokes sudo. We only WARN if legacy data exists, and print the
# manual migration recipe. The operator must execute the migration
# themselves; this script's contract is "do no harm to legacy state."
detect_legacy() {
    local legacy_data_present=0
    [ -f "$LEGACY_DATA/src/db/mpm.db" ] && legacy_data_present=1

    if [ $legacy_data_present -eq 1 ]; then
        warn "════════════════════════════════════════════════════════════════"
        warn "LEGACY DATA DETECTED (read-only)"
        warn "  $LEGACY_DATA/src/db/mpm.db exists from an old install"
        warn "  this new install creates a FRESH database at $DATA_ROOT"
        warn "  if you want to preserve your old memories/decisions/theories,"
        warn "  migrate manually AFTER this install completes:"
        warn "    sudo systemctl stop $SERVICE_NAME        # stop the legacy unit"
        warn "    sudo cp -a $LEGACY_DATA/src/db/mpm.db* $DATA_ROOT/src/db/"
        warn "    sudo chown -R \$USER:\$USER $DATA_ROOT"
        warn "    sudo systemctl disable --now $SERVICE_NAME   # remove legacy unit"
        warn ""
        warn "  This installer will not run any of these commands. Migration"
        warn "  is your responsibility. The legacy --system mode has been"
        warn "  removed; MPM is user-space only as of this release."
        warn "════════════════════════════════════════════════════════════════"
    fi
}

# ---------- state inspection ----------
inspect_existing_state() {
    local has_data=0 has_service=0 has_binaries=0 has_wrapper=0 has_user_unit=0
    [ -f "$DATA_ROOT/src/db/mpm.db" ] && has_data=1
    [ -f "$SERVICE_DST" ] && has_service=1
    [ -x "$PREFIX/bin/mpm-scheduler" ] && has_binaries=1
    [ -f "$PREFIX/bin/mpm" ] && has_wrapper=1
    [ -f "$HOME/.config/systemd/user/${SERVICE_NAME}.service" ] && has_user_unit=1

    log "install mode:    user-space (no sudo, no /var/lib/mpm)"
    log "existing install state:"
    log "  data dir:      $([ -d "$DATA_ROOT" ] && echo present || echo absent)"
    log "  database:      $([ $has_data -eq 1 ] && echo present || echo absent)"
    log "  service unit:  $([ $has_service -eq 1 ] && echo installed || echo absent)"
    log "  binaries:      $([ $has_binaries -eq 1 ] && echo present || echo absent)"
    log "  mpm wrapper:   $([ $has_wrapper -eq 1 ] && echo present || echo absent)"
    log "  user unit:     $([ $has_user_unit -eq 1 ] && echo present || echo absent)"
}

# ---------- preflight ----------
# Resolve go consistently with the Makefile (Makefile:53): prefer
# `$PATH`, fall back to the canonical Go install location. Fresh
# Linux Mint / Ubuntu installs and many CI images have Go extracted
# to /usr/local/go but the directory isn't on PATH for non-login
# shells. Requiring the user to mutate PATH just to run the
# installer would be hostile; mirror the Makefile's resolution
# instead.
GO_BIN=""
if command -v go >/dev/null 2>&1; then
    GO_BIN="$(command -v go)"
elif [ -x /usr/local/go/bin/go ]; then
    GO_BIN="/usr/local/go/bin/go"
fi
export GO_BIN

check_prereqs() {
    log "checking prerequisites..."
    [ -n "$GO_BIN" ] || die "Go not found in PATH or at /usr/local/go/bin/go" 1
    command -v systemctl >/dev/null 2>&1 || die "systemctl not found (systemd required)" 1
    [ -d "$PROJECT_ROOT" ] || die "project root not found: $PROJECT_ROOT" 1
    [ -f "$PROJECT_ROOT/Makefile" ] || die "Makefile not found in $PROJECT_ROOT" 1
    log "  ✓ go:       $GO_BIN"
    log "  ✓ systemd:  present"
    log "  ✓ project:  $PROJECT_ROOT"
}

preflight() {
    note "PREFLIGHT"
    resolve_user_home
    check_gateway_platform
    log "target user:  $USER_NAME"
    log "project:      $PROJECT_ROOT"
    log "prefix:       $PREFIX"
    log "data root:    $DATA_ROOT"
    # The bundle layout's stable paths are written relative to the
    # prefix, so the prefix and the data root must be one directory.
    # Refused here — before anything is built, staged or promoted.
    require_bundle_layout_paths
    log "install mode: USER-SPACE (no sudo required)"
    log "  systemd unit: $SERVICE_DST"

    local init_sys
    init_sys=$(detect_init_system)
    log "init system:  $init_sys"
    [ "$init_sys" = "systemd" ] || die "systemd required (got: $init_sys)" 1

    local os
    os=$(detect_os)
    log "OS:           $os (tested on Ubuntu 24.04)"

    check_prereqs
    detect_legacy
    inspect_existing_state
    log "preflight ok"
}

# ---------- phases ----------
#
# build_dir echoes the Makefile's build output directory. It is a function
# rather than a bare "$BUILD_DIR" read so that an unresolved value fails at
# the point of use instead of silently expanding to "/" or "" — the latter
# would turn every subsequent path into "$PROJECT_ROOT//mpm".
build_dir() {
    if [ -z "$BUILD_DIR" ]; then
        die "internal error: build output directory unknown (phase_build did not run?)" 2
    fi
    printf '%s\n' "$BUILD_DIR"
}

phase_build() {
    note "BUILD"
    cd "$PROJECT_ROOT"

    # The Makefile's `build` target itself detects and removes a stale
    # wrapper at the build path before invoking `go build`, so this phase
    # does not need to duplicate that cleanup. Running `make build` here
    # also handles the legacy wrapper case for users who invoke install.sh
    # against a checkout that was previously installed with the older
    # wrapper+real layout.
    #
    # Ask make where it writes BEFORE building, so a missing `print-build-dir`
    # target is reported as a missing target rather than as five confusing
    # "build did not produce X" errors against a path we guessed wrong.
    #
    # Two defences, because this value gates the whole install:
    #
    #   1. `-s --no-print-directory` suppress the noise make emits to
    #      STDOUT when invoked as a recursive sub-make from inside another
    #      recipe ("make[1]: Entering directory '...'") or when not
    #      silent. Those go to stdout, so `2>/dev/null` alone does not
    #      catch them.
    #   2. The sed extracts the first absolute path from anywhere in the
    #      output. This is what makes the install survive GNU make's
    #      dry-run mode: make propagates MAKEFLAGS to sub-makes, so when
    #      the installer runs from inside a recipe under `make -n` (the
    #      build-config guard test does exactly this:
    #      `make -n test` -> test-agent-installation -> install.sh), the
    #      nested `make print-build-dir` does not RUN its recipe and
    #      instead prints the recipe text, e.g.
    #
    #          echo '/tmp/.../.build/bin'
    #
    #      Requiring the output to be exactly one bare path made that
    #      abort with "could not determine build output directory".
    #      Pulling the path out of the echoed form keeps a legitimate
    #      install working while still refusing anything that does not
    #      resolve to an absolute path.
    if ! BUILD_DIR="$(
            _pbd="$(make -s --no-print-directory print-build-dir 2>/dev/null)"
            # Prefer a bare absolute path (the normal case)...
            printf '%s\n' "$_pbd" | sed -n 's/^\(\/[^ '\''"]*\)$/\1/p' | head -1
            # ...else the path quoted inside an echoed recipe.
            if [ "$_pbd" != "$(printf '%s\n' "$_pbd" | sed -n 's/^\(\/[^ '\''"]*\)$/\1/p' | head -1)" ]; then
                printf '%s\n' "$_pbd" | sed -n "s/^echo '\(\/[^']*\)'\$/\\1/p" | head -1
            fi
        )" || [ -z "$BUILD_DIR" ]; then
        die "could not determine build output directory from the Makefile (\`make print-build-dir\`);
this installer deliberately does not guess the path — fix the Makefile or use an
older checkout of install.sh with a matching Makefile." 2
    fi
    case "$BUILD_DIR" in
        /*) ;;
        *) die "make print-build-dir returned a non-absolute path '$BUILD_DIR'" 2 ;;
    esac
    log "build output: $BUILD_DIR"

    if ! make build; then
        die "make build failed" 2
    fi
    for bin in mpm mpm-mcp mpm-scheduler mpm-critic mpm-telemetry mpm-gateway; do
        [ -x "$(build_dir)/$bin" ] || die "build did not produce $(build_dir)/$bin" 2
    done
    # The standalone updater. Required only by the bundle layout, which
    # is the only layout that carries it and provisions it (the
    # non-bundle path deliberately promotes the five substrate binaries
    # only — see scripts/tests/test_build_install_separation.py). Caught
    # here, before anything is built into a candidate or promoted, so a
    # stale build tree fails early instead of at the provisioning step.
    if [ "$USE_BUNDLE" = "1" ] && [ ! -x "$(build_dir)/mpm-update" ]; then
        die "the bundle layout requires $(build_dir)/mpm-update, which the build did not produce.
The updater is the recovery executable: a bundle without it cannot be activated
(this is the bootstrap gap the bundle exists to close)." 2
    fi

    # The whole point of the build/install split. These are two different
    # directories and must stay that way: writing build output into $PREFIX/bin
    # is what previously let a plain build overwrite the running services.
    # Checked after the build rather than only before, because a symlinked
    # or overridden BUILD_DIR could resolve differently by this point.
    _install_bin="$(cd "$PREFIX" 2>/dev/null && realpath -m "$PREFIX/bin" || printf '%s' "$PREFIX/bin")"
    if [ "$(realpath -m "$BUILD_DIR")" = "$_install_bin" ]; then
        die "build output ($BUILD_DIR) and install target ($_install_bin) are the same
directory. Refusing to continue: promotion must copy distinct files, and an
ordinary build must never write into the directory the running services execute
from. Set BUILD_DIR to a scratch subdirectory of the checkout." 2
    fi

    log "build complete"
}

# Backup any pre-existing binary at $1 if it's an ELF (not a wrapper).
backup_raw_binary_if_present() {
    local target="$1"
    if [ ! -e "$target" ]; then
        return 0
    fi
    local first_bytes
    first_bytes=$(head -c 2 "$target" 2>/dev/null || true)
    if [ "$first_bytes" = "#!" ]; then
        log "  $target is already a wrapper — keeping"
        return 0
    fi
    local ts backup
    ts=$(date +%Y%m%d-%H%M%S)
    backup="${target}.pre-wrapper.${ts}"
    log "  backing up raw binary: $target -> $backup"
    mv "$target" "$backup"
    printf '%s\n' "$backup"
}

# Validate every default-install binary candidate before any promotion or
# trusted-asset staging. SAME-FILE IS AN ERROR, NOT A SKIP: build output must
# be a scratch directory distinct from $PREFIX/bin.
validate_default_binaries() {
    local bin src dst
    for bin in $BT_BINARIES; do
        src="$(build_dir)/$bin"
        dst="$PREFIX/bin/$bin"
        if [ ! -f "$src" ]; then
            die "build did not produce $src (run make build first)" 2
        fi
        if [ "$src" -ef "$dst" ]; then
            die "refusing to install $bin: build output and install target are the same file
  src: $src
  dst: $dst
Build output must be a scratch subdirectory of the checkout, separate from the
install prefix. Something has aliased them (symlinked BUILD_DIR, or a checkout
whose .build/ points at the install) — fix that rather than letting the
installer report a deployment that did not happen." 2
        fi
    done
}

# Default (non-bundle) source install: stage and verify the complete binaries
# and gateway trusted assets before promotion, then commit them as ONE
# recoverable unit. A missing tunnel client, a staging failure, or a failure
# promoting either the binaries or trusted/assets restores the prior pair (or,
# on a first install, removes what was newly created); an incomplete rollback
# preserves the rollback directory and reports the explicit recovery command.
phase_default_install() {
    note "BINARIES AND GATEWAY TRUSTED ASSETS"

    load_promotion_lib || exit 2
    check_gateway_platform
    validate_default_binaries

    install -d -m 0755 "$PREFIX"
    local stage_root trc=0
    stage_root="$(mktemp -d "$PREFIX/.mpm-trusted-stage.XXXXXX")" || \
        die "could not create a private staging directory under $PREFIX" 3
    chmod 0755 "$stage_root"
    if ! python3 "$PROJECT_ROOT/scripts/stage_gateway_trusted_assets.py" \
            --source-root "$PROJECT_ROOT" \
            --bundle "$PREFIX" \
            --gateway-binary "$(build_dir)/mpm-gateway" \
            --backend-binary "$(build_dir)/mpm-mcp" \
            --trusted-dir "$stage_root"; then
        rm -rf "$stage_root"
        die "the gateway trusted assets could not be staged for the default install.
Verify the built same-release mpm-mcp backend and the pinned official
tunnel-client dependency (supply a verified local copy with
MPM_GATEWAY_TUNNEL_CLIENT or MPM_GATEWAY_TUNNEL_CLIENT_ARCHIVE, or allow the
helper to fetch and verify the official release). Nothing in $PREFIX/bin or
$PREFIX/trusted was changed." 3
    fi

    mpm_promote_release "$(build_dir)" "$PREFIX/bin" "$stage_root" "$PREFIX/trusted" $BT_BINARIES || trc=$?
    rm -rf "$stage_root" 2>/dev/null || true
    case "$trc" in
        0)
            log "  installed all binaries and gateway trusted assets transactionally"
            ;;
        10)
            # The transaction rolled back cleanly: the previous binaries and
            # trusted assets are back in place, and the library said so.
            die "release promotion failed; the previous binaries and gateway trusted assets have been restored to their pre-install state" 3
            ;;
        11)
            # The transaction could not restore the previous state. The
            # library has printed which paths failed and where the only
            # recoverable copies are. Never claim a complete restoration.
            die "release promotion failed and the rollback was INCOMPLETE. Your previous binaries and/or gateway trusted assets are preserved in the rollback directory named above — do NOT delete it. Restore them manually with the recovery command printed above. Nothing else is deployed." 3
            ;;
        12)
            die "release promotion refused before modifying anything (see the error above)" 3
            ;;
        *)
            die "release promotion failed unexpectedly (exit $trc)" 3
            ;;
    esac

    # Migrate historical wrapper+real artifacts from older installs only after
    # the unified promotion succeeded.
    if [ -f "$PREFIX/bin/mpm.real" ] || [ -f "$PREFIX/bin/mpm.pre-wrapper."* ] 2>/dev/null; then
        log "  removing legacy wrapper artifacts from prior install"
        rm -f "$PREFIX/bin/mpm.real"
        rm -f "$PREFIX/bin/mpm.pre-wrapper."*
    fi
    log "  installed binaries and gateway trusted assets under $PREFIX/trusted (tunnel client, launcher, release manifest)"
}

phase_binaries() {
    note "BINARIES"

    load_promotion_lib || exit 2

    # Migrate any pre-existing wrapper+real layout from older installs.
    #
    # Historical installs wrote a shell wrapper to $PREFIX/bin/mpm and the
    # compiled binary to $PREFIX/bin/mpm.real. The wrapper is no longer
    # needed — the Go binary itself defaults MPM_WORKSPACE to $HOME/.mpm
    # via internal/core/config.GetMPMDir() when the env var is unset, so
    # wrapping the binary in a shell shim is redundant. Removing the
    # wrapper also restores a clean separation between the Makefile-owned
    # build artifact at $PREFIX/bin/mpm (which must remain an ELF) and
    # any installation-only files. After this migration block, the layout
    # is: $PREFIX/bin/<bin> = compiled Go binary, nothing else.
    if [ -f "$PREFIX/bin/mpm.real" ] || [ -f "$PREFIX/bin/mpm.pre-wrapper."* ] 2>/dev/null; then
        log "  removing legacy wrapper artifacts from prior install"
        rm -f "$PREFIX/bin/mpm.real"
        rm -f "$PREFIX/bin/mpm.pre-wrapper."*
    fi

    # Daemon binaries (raw ELF, owned by current user in user mode).
    #
    # The source is the Makefile's build output directory, discovered in
    # phase_build via `make print-build-dir`. It is a scratch subdirectory
    # of the checkout and is DISTINCT from $PREFIX/bin even when the
    # checkout is $PREFIX itself — the canonical install.
    #
    # ``mpm`` itself is installed here too (no separate .real or wrapper).
    # The Go binary handles MPM_WORKSPACE defaulting internally, so there
    # is no reason for the installer to write a non-ELF anywhere.
    #
    # SAME-FILE IS AN ERROR, NOT A SKIP. This check used to guard an
    # ``install -m 0755 "$src" "$dst"`` loop that treated
    # ``[ "$src" -ef "$dst" ]`` as "already installed, skip" — a guard that
    # existed only because source and destination used to be the same inode
    # whenever the checkout WAS the prefix. Now that they are two distinct
    # paths, reaching that state means the build/install split has been
    # violated by something (a symlinked BUILD_DIR, a stale configuration),
    # and the correct response is to stop. Skipping would report a successful
    # install of a binary that was never copied, which is precisely the
    # "success printed over a partial install" failure mode this installer
    # already guards against elsewhere.
    #
    # Checked for all candidates before promotion begins, not inside the
    # loop, so a misconfigured BUILD_DIR cannot leave a partial promotion
    # behind.
    validate_default_binaries

    install -d -m 0755 "$PREFIX/bin"

    # TRANSACTIONAL PROMOTION (2026-10-07).
    #
    # This phase used to copy the five binaries with five independent
    # `install -m 0755 src dst` calls in a loop. That was not atomic in the
    # sense that mattered: `install` writes each destination in place, so a
    # failure at binary 3 left a MIXED release on disk (binaries 1-2 new,
    # 3-5 old) with no way back. Worse, GNU `install` unlinks the destination
    # before reading the source, so an unreadable candidate destroyed the old
    # binary outright rather than leaving it stale.
    #
    # Promotion is now a transaction: stage every candidate, validate all
    # five, back up the old set by rename, promote by rename(2), and roll
    # back to the exact prior state on any failure. The transaction lives in
    # scripts/lib/binary_transaction.sh so that `make install` and this
    # installer cannot drift apart again.
    #
    # Exit codes: 0 committed, 10 rolled back cleanly, 11 rollback
    # incomplete (operator must intervene), 12 refused before promotion.
    local trc=0
    mpm_promote_binaries "$(build_dir)" "$PREFIX/bin" $BT_BINARIES || trc=$?
    case "$trc" in
        0)
            log "  installed all five binaries transactionally"
            ;;
        10)
            # The transaction rolled back cleanly: the previous set is
            # back in place, and the library has already said so.
            die "binary promotion failed; the previous binary set has been restored to its pre-install state" 3
            ;;
        11)
            # The transaction could not restore the previous set. The
            # library has printed which binaries failed and where the only
            # recoverable copies are. Never claim a complete restoration
            # here: the operator must act manually.
            die "binary promotion failed and the rollback was INCOMPLETE. Your previous binaries are preserved in the rollback directory named above — do NOT delete it. Restore them manually with the recovery command printed above. Nothing else is deployed." 3
            ;;
        12)
            die "binary promotion refused before modifying anything (see the error above)" 3
            ;;
        *)
            die "binary promotion failed unexpectedly (exit $trc)" 3
            ;;
    esac
}

# ---------------------------------------------------------------------------
# phase_schema_preflight
# ---------------------------------------------------------------------------
#
# Refuse a SCHEMA COLLISION before any new binary can reach the live
# database.
#
# THE HAZARD. The substrate creates its tables with `CREATE TABLE IF NOT
# EXISTS`, and SQLite's rule for that statement is not "create it if it
# is missing" — it is "create it if it is missing, and otherwise leave
# whatever is there ALONE". So a database that already carries a table
# named `lifecycle_events` which is NOT the substrate's keeps that
# unrelated table forever: the substrate's own schema is never applied,
# and the substrate then fails at some later, unrelated moment with an
# error that names a column rather than the collision that caused it.
#
# The runtime-migration rehearsal reproduced exactly this (case S5): an
# unrelated table named `lifecycle_events` survives the upgrade, and
# the upgrade reports success.
#
# WHAT THIS CHECK DOES. It compares the live table's shape against the
# shape the substrate ITSELF would create, by applying the substrate's
# own DDL to an empty scratch database and comparing the two. A table
# that is absent is fine — the substrate will create it. A table whose
# shape matches is fine — it is the substrate's own table. A table whose
# shape DIFFERS is a collision, and the install stops.
#
# WHAT THIS CHECK DOES NOT DO. It never opens the live database with an
# MPM binary. A newer binary applies pending migrations the moment it
# opens a database, so "inspect the live database" must never mean "run
# the new binary against it". The live database is read through
# SQLite's online backup API into a scratch file, and the comparison is
# made against that copy.
#
# The reference DDL is extracted from the substrate's Go schema source,
# which is the authority — there is no second copy of the shape to drift
# out of date.
phase_schema_preflight() {
    note "SCHEMA PREFLIGHT"

    local db="$DATA_ROOT/src/db/mpm.db"
    if [ ! -f "$db" ]; then
        log "  no live database at $db — nothing to check"
        return 0
    fi

    local helper="${PROJECT_ROOT:-$SCRIPT_DIR}/scripts/lib/schema_preflight.py"
    local schema_go="$PROJECT_ROOT/internal/core/schema.go"

    if [ ! -r "$helper" ] || [ ! -r "$schema_go" ]; then
        # The bundle layout is the MIGRATION path: it refuses to proceed
        # without the check, because a collision caught after the cutover
        # is a collision the operator has to undo by hand.
        if [ "$USE_BUNDLE" = "1" ]; then
            die "the schema-collision preflight could not run
  helper:     $helper
  schema:     $schema_go
The bundle layout refuses to install without it: a schema collision must be
caught BEFORE a new binary reaches the live database, not afterwards." 3
        fi
        warn "  the schema-collision preflight could not run (helper or schema source missing)"
        warn "  the live database's table shapes were NOT checked against this revision's schema"
        return 0
    fi

    local ddl rc=0
    ddl="$(mktemp "${TMPDIR:-/tmp}/mpm-schema-preflight.XXXXXX.sql")" || {
        die "could not create a temporary file for the reference schema" 3
    }
    if ! python3 "$helper" extract --go "$schema_go" --table lifecycle_events --out "$ddl"; then
        rm -f "$ddl"
        die "could not extract the substrate's lifecycle_events DDL from $schema_go
The schema-collision preflight cannot run without it." 3
    fi

    python3 "$helper" check --db "$db" --ddl "$ddl" || rc=$?
    rm -f "$ddl"

    case "$rc" in
        0)
            log "  the live database's table shapes are compatible with this revision"
            ;;
        1)
            die "SCHEMA COLLISION in the live database
The live database carries a table named 'lifecycle_events' that is NOT the
substrate's own. SQLite's CREATE TABLE IF NOT EXISTS would leave that
unrelated table in place and never apply the substrate's schema, so the
install is REFUSED. The differences are printed above.
Rename or drop the unrelated table, or migrate it into the substrate's
shape, and run the install again." 3
            ;;
        *)
            die "the schema-collision preflight failed (exit $rc)" 3
            ;;
    esac
}

# ---------------------------------------------------------------------------
# phase_bundle
# ---------------------------------------------------------------------------
#
# Install a VERSIONED RUNTIME BUNDLE and make it the active runtime.
#
# THE LAYOUT
#
#     <data root>/
#       releases/<rev>/     a versioned, Git-free bundle
#       current -> releases/<rev>      THE ACTIVE POINTER
#       staging/            where the candidate is assembled
#       src/db/ backups/ mpm_config.json mode/ persona/   the STATE
#
# THE ORDER, AND WHY IT IS THIS ORDER
#
#   1. assemble   the candidate under <data root>/staging/. Nothing
#                 outside the staging area is touched.
#   2. promote    the five binaries into the candidate's bin/ as ONE
#                 transaction (scripts/lib/binary_transaction.sh), so a
#                 failure partway through leaves no mixture.
#   3. validate   the candidate. A bundle that fails validation is
#                 deleted, and the active runtime is not touched.
#   4. install    the candidate at releases/<rev> with a rename(2) — the
#                 release directory is either absent or complete, never
#                 half-populated.
#   5. activate   swap `current` with a rename(2). The pointer never
#                 dangles and never names a half-installed release.
#   6. convert    turn the checkout-style bin/ and agent_installation/
#                 directories into symlinks into the active bundle. The
#                 real directories are MOVED ASIDE, not deleted: they are
#                 the rollback material.
#
# Steps 1-3 are reversible with no effect at all on the running
# installation. Steps 4-6 change what is running, so each of them is
# individually recoverable: the previous pointer is recorded, and the
# moved-aside directories are listed in <data root>/.legacy-layout-paths.
phase_bundle() {
    note "RUNTIME BUNDLE"

    load_promotion_lib || die "the transactional promotion library could not be loaded" 3
    load_bundle_lib || die "the runtime bundle library could not be loaded" 3

    # The layout has ONE root. This phase refuses an incompatible
    # prefix/data-root pair BEFORE it creates the lock file, the
    # staging area or the release — so an unsupported combination
    # leaves the filesystem exactly as it was.
    require_bundle_layout_paths

    # ---- the release identity ----
    #
    # The revision label comes from the BINARY being installed, not from
    # Git. That is what makes the label trustworthy in a Git-free source
    # tree, and it guarantees that the label and the binary's own
    # reported identity cannot disagree.
    #
    # The probe is rb_reported_commit, and it is the SAME probe the
    # bundle validator uses to ask a bundle's binary the same question.
    # It reads the binary's output to EOF on purpose: a probe whose
    # consumer exits at the match closes the pipe while the producer may
    # still have output to write, and the producer is then killed by
    # SIGPIPE — which, under pipefail and set -e, turns into an exit
    # status of 141 with no diagnostic at all. See rb_reported_commit.
    #
    # The probe's STATUS is checked here as well as its value, and the
    # check is explicit. A binary that prints a valid commit and THEN
    # fails has not reported its identity successfully, and its revision
    # label must not be taken from it. The check cannot be left to the
    # assignment's own status: under `set -e` that would abort the
    # installation without saying what went wrong, and the distinction
    # between "the binary reported NO commit" (the provenance fallback
    # below) and "the binary FAILED" would be lost.
    local commit version epoch probe_status=0
    commit="$(rb_reported_commit "$(build_dir)/mpm")" || probe_status=$?
    if [ "$probe_status" -ne 0 ]; then
        die "the build's mpm binary failed to report its build commit (exit $probe_status).
The installation stops here: a binary that cannot report its own identity cannot be
given one, and the revision label would be a guess. Nothing was installed." 3
    fi
    [ -n "$commit" ] || commit="$(bash "$PROJECT_ROOT/scripts/build-provenance.sh" commit 2>/dev/null || printf 'unknown')"
    version="$(bash "$PROJECT_ROOT/scripts/build-provenance.sh" version 2>/dev/null || printf 'unknown')"
    epoch="$(bash "$PROJECT_ROOT/scripts/build-provenance.sh" build-epoch 2>/dev/null || printf '0')"
    # The epoch goes into RELEASE.json as a NUMBER. A build that cannot
    # report one must not write a JSON document that cannot be parsed.
    case "$epoch" in
        ''|*[!0-9]*) epoch=0 ;;
    esac

    local rev="$BUNDLE_REV"
    local tree=""
    tree="$(git -C "$PROJECT_ROOT" rev-parse "HEAD^{tree}" 2>/dev/null || true)"
    if [ -z "$rev" ]; then
        rev="$commit"
        if [ -z "$rev" ] || [ "$rev" = "unknown" ]; then
            rev="unknown-$(date -u +%Y%m%dT%H%M%SZ)"
        fi
    fi
    log "  revision:  $rev"
    log "  commit:    $commit"

    # ---- serialise against a concurrent installer ----
    #
    # The promotion library locks the directory it promotes into, which
    # for a candidate bundle is the staging area — a per-run directory
    # that no other process shares. The thing two installers actually
    # contend for is the DATA ROOT, so that is what is locked here.
    local lockfile="$DATA_ROOT/.mpm-bundle.lock"
    install -d -m 0700 "$DATA_ROOT"
    exec 8>"$lockfile" || die "could not open the bundle lock $lockfile" 3
    if ! flock -n 8; then
        die "another installer holds the bundle lock $lockfile; refusing to run concurrently" 3
    fi

    # ---- 1. assemble the candidate ----
    local staging_root candidate
    staging_root="$(rb_staging_dir "$DATA_ROOT")"
    candidate="$staging_root/$rev.$$"
    rm -rf "$candidate"
    install -d -m 0755 "$staging_root"
    install -d -m 0755 "$candidate"
    install -d -m 0755 "$candidate/bin"
    _bundle_fail_at assemble || {
        rm -rf "$candidate"
        die "the candidate bundle could not be assembled. Nothing was changed." 3
    }

    # ---- 2. promote the runtime binaries into the candidate ----
    #
    # The five substrate binaries PLUS the standalone updater. The
    # updater is release-scoped here so it validates with the rest of the
    # runtime and rolls back with it; a second, stable copy is
    # provisioned at the data-root top level once this release is active
    # (see rb_provision_stable_updater) because the versioned bin/ is a
    # symlink into the active release and therefore useless as a
    # recovery path.
    local trc=0
    mpm_promote_binaries "$(build_dir)" "$candidate/bin" $RB_BINARIES || trc=$?
    # The promotion library's lock file lives beside the directory it
    # promoted into. Inside a candidate bundle it is residue, and the
    # bundle must contain nothing but the runtime.
    rm -f "$candidate/.mpm-install.lock"
    case "$trc" in
        0) log "  promoted ${RB_BINARIES} into the candidate bundle" ;;
        10) rm -rf "$candidate"; die "binary promotion failed; the candidate bundle was discarded and nothing was changed" 3 ;;
        11) die "binary promotion failed and the rollback was INCOMPLETE. The rollback material named above is your only recoverable copy — do NOT delete it. Nothing was activated." 3 ;;
        12) rm -rf "$candidate"; die "binary promotion refused before modifying anything (see the error above)" 3 ;;
        *)  rm -rf "$candidate"; die "binary promotion failed unexpectedly (exit $trc)" 3 ;;
    esac
    _bundle_fail_at promote || {
        rm -rf "$candidate"
        die "the candidate bundle was discarded. Nothing was changed." 3
    }

    # ---- the release-scoped host assets ----
    #
    # mode/, persona/ and drills/ are OPERATOR-owned and belong to the
    # data root, where a version switch cannot reach them.
    # agent_installation/** is RELEASE-scoped and belongs in the bundle,
    # so it rolls back with the release.
    local assets_script="$PROJECT_ROOT/scripts/install_runtime_assets.py"
    if [ -f "$assets_script" ]; then
        if ! python3 "$assets_script" \
                --source-root "$PROJECT_ROOT" \
                --runtime-root "$candidate" \
                --groups host-assets; then
            rm -rf "$candidate"
            die "the release-scoped host assets could not be provisioned into the candidate bundle" 3
        fi
        log "  release-scoped host assets provisioned into the candidate"
    else
        warn "  install_runtime_assets.py missing at $assets_script"
        warn "  (the candidate bundle will carry no host assets)"
    fi
    _bundle_fail_at assets || {
        rm -rf "$candidate"
        die "the candidate bundle was discarded. Nothing was changed." 3
    }

    # ---- the host runtime payloads ----
    #
    # A host's runtime package (the compiled plugin it loads) is
    # RELEASE-SCOPED: it must roll back with the release, so it belongs
    # in the bundle.
    #
    # The staging is DATA-DRIVEN and host-agnostic: the release's
    # payload manifest names the adapters, and the staging code
    # iterates over whatever it declares. The root installer names no
    # adapter — that is a boundary the repository enforces, because the
    # substrate installer must not know about agent hosts.
    #
    # FAIL CLOSED. The registration points into the bundle; a bundle
    # without a validated payload registers a plugin that loads
    # NOTHING — silently, because the plugin registry stays empty. So a
    # payload that cannot be staged refuses the promotion.
    if ! rb_stage_payloads "$PROJECT_ROOT" "$candidate"; then
        rm -rf "$candidate"
        die "a host runtime payload could not be staged into the candidate bundle.
A bundle without a validated payload would register a plugin that loads
nothing. Nothing was activated." 3
    fi
    _bundle_fail_at payload || {
        rm -rf "$candidate"
        die "the candidate bundle was discarded. Nothing was changed." 3
    }

    # ---- gateway trusted assets and launcher ----
    #
    # The gateway executable in bin/ is built from the imported nested module
    # with the same-release bin/mpm-mcp backend's exact digest stamped as its
    # compiled backend pin. Stage the verified official tunnel-client
    # dependency and the sandbox launcher from the imported gateway tree,
    # verify the same-release backend against the gateway's compiled pin, and
    # write trusted/gateway-release.json. With no explicit verified
    # tunnel-client path/archive (MPM_GATEWAY_TUNNEL_CLIENT /
    # MPM_GATEWAY_TUNNEL_CLIENT_ARCHIVE), the helper deterministically fetches
    # the official versioned release. Missing, substituted, symlinked or
    # malformed inputs fail closed.
    if ! rb_stage_gateway_trusted_assets "$PROJECT_ROOT" "$candidate"; then
        rm -rf "$candidate"
        die "the gateway trusted assets could not be staged into the candidate bundle.
A combined release without the verified official tunnel-client bytes and
sandbox launcher cannot support mpm gateway setup/start. Supply a verified
local copy with MPM_GATEWAY_TUNNEL_CLIENT (executable) or
MPM_GATEWAY_TUNNEL_CLIENT_ARCHIVE (official v0.0.23 archive), or allow the
helper to fetch and verify the official release. Nothing was activated." 3
    fi

    # ---- the build identity ----
    rb_write_release "$candidate" "$rev" "$commit" "$epoch" "$version" "$tree"

    # ---- the substrate's own schema, so the preflight can travel ----
    #
    # The collision check compares the live table against the DDL the
    # substrate itself would apply. Carrying that DDL in the bundle
    # means the check does not need a source checkout at install time.
    local helper="$PROJECT_ROOT/scripts/lib/schema_preflight.py"
    local schema_go="$PROJECT_ROOT/internal/core/schema.go"
    #
    # FAIL CLOSED. The schema-collision preflight compares the live
    # table against the DDL the substrate itself would apply. A bundle
    # without that DDL degrades the check to a no-op, silently: the
    # check compares the live table against nothing and reports
    # success. A bundle that cannot carry the preflight must not be
    # installed.
    if [ ! -r "$helper" ] || [ ! -r "$schema_go" ]; then
        rm -rf "$candidate"
        die "the substrate's schema source is not readable, so the candidate bundle cannot
carry the schema preflight:
  helper: $helper
  schema: $schema_go
A bundle without the preflight installs a runtime whose schema-collision check
degrades to a no-op. Nothing was activated." 3
    fi
    install -d -m 0755 "$candidate/schema"
    if ! python3 "$helper" extract --go "$schema_go" --table lifecycle_events \
            --out "$candidate/schema/lifecycle_events.sql"; then
        rm -rf "$candidate"
        die "could not extract the substrate's lifecycle_events DDL into the candidate bundle" 3
    fi
    _bundle_fail_at identity || {
        rm -rf "$candidate"
        die "the candidate bundle was discarded. Nothing was changed." 3
    }

    # ---- 3. validate the candidate ----
    #
    # Nothing outside the staging area has been touched, so a refusal
    # here costs nothing: the running installation is exactly as it was.
    if ! rb_validate_bundle "$candidate" "$rev"; then
        rm -rf "$candidate"
        die "the candidate bundle failed validation and was discarded. Nothing was changed." 3
    fi
    log "  candidate bundle validated"
    _bundle_fail_at validate || {
        rm -rf "$candidate"
        die "the candidate bundle was discarded. Nothing was changed." 3
    }

    # ---- 4. install the release ----
    local prev_target final
    prev_target="$(rb_current_target "$DATA_ROOT" || true)"
    final="$DATA_ROOT/releases/$rev"
    if [ -n "$prev_target" ]; then
        printf '%s\n' "$prev_target" > "$DATA_ROOT/.previous-release"
        log "  previous active pointer recorded: $prev_target"
    fi

    if [ -e "$final" ]; then
        # The release is already there — the recovery case after a
        # promotion that failed between installing the release and
        # activating it. A release is immutable, so it is NOT replaced;
        # it is validated and activated as it stands.
        #
        # The release is ALREADY INSTALLED, so it is checked for
        # INTEGRITY, not for construction: a release directory
        # accumulates files after installation (the runtime's own
        # Python bytecode caches, the adapter's build-provenance
        # sidecar), and refusing it for those would push the operator
        # towards deleting an immutable rollback target.
        if rb_validate_installed_release "$final" "$rev"; then
            log "  release $rev is already installed and valid — activating it as it stands"
            rm -rf "$candidate"
        else
            rm -rf "$candidate"
            die "release $rev already exists at $final and does not validate.
A release is immutable, so it will not be replaced. Do NOT delete it by hand — it
may be the operator's rollback target. Install under a different --rev, or, if
this release was built before the host-asset contract existed, install a
revision that carries the integration assets.
Nothing was activated." 3
        fi
    else
        if ! rb_install_release "$candidate" "$DATA_ROOT" "$rev"; then
            rm -rf "$candidate"
            die "the release could not be installed. Nothing was activated." 3
        fi
    fi
    _bundle_fail_at install || die "the release was installed but the promotion was abandoned.
The active pointer was NOT moved, so the previous runtime is still active.
Remove $final if you want to retry from scratch." 3

    # ---- the rollback ----
    #
    # A promotion that fails AFTER the pointer was swapped must not leave
    # the installation pointing at a revision whose promotion did not
    # complete. The previous pointer is restored and the layout
    # conversion is undone, so the installation is exactly as it was.
    #
    # NOTE THE DISTINCTION. This is a FILESYSTEM rollback: it restores
    # which files are where. It is NOT an operational rollback — the
    # database is not restored, and a migration the new binary applied
    # to it is not undone. The rehearsal's migration procedure takes an
    # online backup BEFORE any new binary can reach the database for
    # exactly that reason; this function is the recovery path for the
    # half of the upgrade that happens after the backup.
    rollback_promotion() {
        local why="$1"
        err "rolling back the promotion: $why"
        if [ -n "$prev_target" ]; then
            if rb_restore_pointer "$DATA_ROOT" "$prev_target"; then
                log "  the active pointer is back at $prev_target"
            else
                err "  the active pointer could NOT be restored — it still points at releases/$rev"
                err "  fix it by hand:  ln -s $prev_target $DATA_ROOT/current.swap && mv -T $DATA_ROOT/current.swap $DATA_ROOT/current"
            fi
        else
            rm -f "$DATA_ROOT/current" 2>/dev/null || true
            log "  the active pointer is removed (there was no previous revision)"
        fi
        if ! rb_revert_layout "$DATA_ROOT" "$PREFIX"; then
            err "  the layout conversion could not be fully undone — see $DATA_ROOT/.legacy-layout-paths"
        fi
        # The recovery executable travels with the runtime it belongs to.
        # A rollback that restored the pointer but left the NEW release's
        # updater in place would give the operator a recovery tool for a
        # release that is no longer active — and on a first installation
        # it would leave a tool where there was deliberately none.
        if ! rb_restore_stable_updater "$DATA_ROOT"; then
            err "  the previous recovery executable could NOT be restored (see above)."
            err "  The installation still has SOME updater only if that message did not"
            err "  name it missing; verify with: ls -l $DATA_ROOT/mpm-update"
        fi
    }

    # ---- 5. activate ----
    if ! rb_activate "$DATA_ROOT" "$rev"; then
        die "the release $rev is installed at releases/$rev, but the active pointer could not be
swapped. The previous revision is still active. To finish the cutover by hand:
  ln -s releases/$rev $DATA_ROOT/current.swap && mv -T $DATA_ROOT/current.swap $DATA_ROOT/current" 3
    fi
    _bundle_fail_at activate || {
        rollback_promotion "the promotion was abandoned after the pointer was swapped"
        die "the promotion was rolled back. The previous runtime is active again." 3
    }

    # ---- 6. convert the layout ----
    #
    # The stable paths become symlinks into the active bundle, so every
    # registration that names ~/.mpm keeps naming the same place — and
    # now resolves into the versioned runtime.
    if ! rb_convert_layout "$DATA_ROOT" "$PREFIX" "releases/$rev"; then
        rollback_promotion "the layout conversion did not complete"
        die "the release $rev is installed, but the stable paths could not be converted
into symlinks, so the promotion was rolled back. The previous runtime is
active again." 3
    fi
    _bundle_fail_at convert || {
        rollback_promotion "the promotion was abandoned after the layout conversion"
        die "the promotion was rolled back. The previous runtime is active again." 3
    }

    # ---- 7. provision the standalone recovery executable ----
    #
    # LAST, and deliberately so. This mirrors the update workflow's rule
    # (internal/update/orchestrate.go: "Only now is the stable updater
    # replaced: every earlier failure leaves the known-good copy in
    # place, so recovery never depends on a release that never proved
    # itself."). The active release has passed validation and its layout
    # is in place, so it is the newest release that has proved itself —
    # that is the one whose updater should be the recovery tool.
    #
    # A promotion that failed at ANY earlier step leaves the previous
    # standalone copy untouched, so the operator keeps a recovery tool
    # that is known to work with the runtime they are still running.
    #
    # WHY THE INSTALLER MUST DO THIS AT ALL. The updater provisions its
    # own stable copy, but only on a successful activation — an
    # already-current `mpm update` returns before that step
    # (orchestrate.go, AlreadyCurrent). So an installation that starts
    # without the copy would never gain one. The first installation is
    # the only surface that can guarantee it, and this is that surface.
    if ! rb_provision_stable_updater "$DATA_ROOT" "$final" "$rev"; then
        rollback_promotion "the standalone recovery executable could not be provisioned"
        die "the release $rev was activated, but the standalone recovery executable could not
be provisioned at $DATA_ROOT/$RB_UPDATER_BINARY, so the promotion was rolled back.
The previous runtime is active again.

A runtime with no independent recovery executable cannot be repaired when it
breaks, and a later update will not repair it (an already-current update returns
before the provisioning step). Refusing to leave an installation in that state.

Fix the cause above. The previous executable, if any, is still in place." 3
    fi
    _bundle_fail_at updater || {
        rollback_promotion "the promotion was abandoned after provisioning the recovery executable"
        die "the promotion was rolled back. The previous runtime is active again, and the
previous recovery executable was restored with it." 3
    }

    # The promotion is complete. The preserved executable and its journal
    # are the material a rollback would have needed; drop them now, so the
    # data root holds no rollback residue from a promotion that succeeded.
    rb_commit_stable_updater "$DATA_ROOT"

    log "  active runtime: releases/$rev"
    log "  stable paths:   $PREFIX/bin -> current/bin, $PREFIX/agent_installation -> current/agent_installation"
    log "  recovery:       $DATA_ROOT/$RB_UPDATER_BINARY (real file; runs when the runtime does not)"
}

# _bundle_fail_at <step>
#
# TEST-ONLY FAILURE SEAM.
#
#   MPM_INSTALL_TEST_FAIL_AT=<step>   fail immediately AFTER <step>
#                                     completed. The step names are
#                                     assemble, promote, assets, payload,
#                                     identity, validate, install,
#                                     activate, convert, updater.
#
# Used to pin the RECOVERY MATRIX of the conversion: a failure at each
# intermediate step must leave the installation recoverable, and the
# step that fails determines what "recoverable" means. Never set in
# production; the name is deliberately conspicuous so it cannot be
# enabled by accident, and it is ignored unless the value names a step.
_bundle_fail_at() {
    [ "${MPM_INSTALL_TEST_FAIL_AT-}" = "$1" ] || return 0
    err "MPM_INSTALL_TEST_FAIL_AT=$MPM_INSTALL_TEST_FAIL_AT: injected failure after '$1'"
    return 1
}


# updater_link_is_owned reports whether the symlink at $1 resolves to $2.
#
# This is the install-side twin of uninstall.sh's verify_owned_symlink:
# same predicate (resolved target equality, nothing looser), same shape,
# deliberately duplicated rather than shared — the installer test
# harness sources a stripped copy of this file, so a lazily loaded
# library would not be present under test. Keep the two in sync.
updater_link_is_owned() {
    local path="$1"
    local expected_target="$2"
    [ -L "$path" ] || return 1
    local link_target
    link_target="$(readlink "$path" 2>/dev/null)" || return 1
    # Resolve to absolute (canonical) form for comparison. Read-only:
    # cd only normalises the path string, nothing is written anywhere —
    # in particular a link pointing at a directory is never entered for
    # any purpose but naming it in the comparison.
    local abs_target
    abs_target="$(cd "$(dirname -- "$path")" && cd "$(dirname -- "$link_target")" 2>/dev/null && pwd)/$(basename -- "$link_target")" || return 1
    abs_target="${abs_target%/}"
    expected_target="${expected_target%/}"
    [ "$abs_target" = "$expected_target" ]
}

# Symlink mpm + mpm-mcp into ~/.local/bin so subprocesses that inherit
# the user PATH can resolve them by name.
#
# Strictly limited to user-invokable binaries:
#   - mpm       (CLI)
#   - mpm-mcp   (MCP stdio server, spawned by Claude Code / OpenClaw)
#
# Internal daemons are NOT symlinked:
#   - mpm-scheduler   (invoked only by systemd --user)
#   - mpm-critic      (invoked only by mpm-scheduler via fork+exec)
#   - mpm-telemetry   (invoked only by systemd --user)
# Putting those on PATH would invite accidental direct invocation and
# drift; keeping them inside $PREFIX/bin/ is the documented boundary.
#
# ~/.local/bin is the freedesktop.org standard user-PATH location and
# is on PATH by default for almost every modern desktop Linux shell
# (bash, zsh, fish). It's preferred over ~/.mpm/bin because the latter
# is a tool-specific install root, not a generic PATH surface.
phase_symlinks() {
    note "USER PATH SYMLINKS"
    install -d -m 0755 "$LOCAL_BIN"

    # Symlink mpm and mpm-mcp only. Replace any existing symlink/file
    # at the target (the legacy installer may have left stale entries).
    for name in mpm mpm-mcp; do
        local target="$LOCAL_BIN/$name"
        local source="$PREFIX/bin/$name"
        if [ ! -e "$source" ]; then
            die "expected $source to exist (phase_binaries must run first)" 3
        fi
        rm -f "$target"
        ln -s "$source" "$target"
        log "  $target -> $source"
    done

    # The standalone updater's convenience link.
    #
    # It names the DATA-ROOT copy, not $PREFIX/bin/mpm-update: bin/ is a
    # symlink into the ACTIVE RELEASE, so a link through it would die with
    # the release it is meant to repair. <data root>/mpm-update is a real
    # file that survives version switches, and the updater replaces it by
    # rename(2), so this link keeps resolving to the current one after
    # every update without needing to be recreated.
    #
    # DELIBERATELY NOT PART OF THE LOOP ABOVE. That loop `rm -f`s whatever
    # is at the destination; an operator may already have their own
    # mpm-update on PATH, and clobbering a real executable to install a
    # convenience link is not a trade this installer gets to make.
    #
    # OWNERSHIP IS POSITIVE, NEVER ASSUMED. A symlink's mere existence
    # proves nothing: it may be the operator's own link to a different
    # executable, a dangling leftover, or a link to a directory. Only a
    # link that already resolves to the standalone updater below is
    # treated as ours (and is then left untouched, not recreated).
    # Everything else is preserved byte-for-byte with a warning naming
    # the direct executable path.
    #
    # The twin rule lives in uninstall.sh's verify_owned_symlink, which
    # refuses to DELETE a link that does not resolve to the same target.
    # The two predicates must stay identical: if one changes, change the
    # other, or install and uninstall will disagree about what "ours"
    # means. (Deliberately a twin rather than shared code: the installer
    # test harness sources a stripped copy of this file, so a lazily
    # loaded library would not be present under test.)
    local updater_source="$DATA_ROOT/mpm-update"
    local updater_link="$LOCAL_BIN/mpm-update"
    if [ ! -x "$updater_source" ]; then
        log "  $updater_link not created: no standalone updater at $updater_source"
        log "    (it is provisioned by the bundle layout; the non-bundle layout has none)"
    elif updater_link_is_owned "$updater_link" "$updater_source"; then
        # Owned link: already points at our standalone updater. Leave the
        # inode alone — repointing it would be pointless churn, and the
        # updater's rename(2) replacement keeps it resolving on its own.
        log "  $updater_link -> $updater_source (already owned, left intact)"
    elif [ -L "$updater_link" ]; then
        # Foreign, dangling, or directory symlink: preserve unchanged.
        # No `ln -sfn` here, in any form — there is no safe repoint of a
        # link whose ownership cannot be established, and the unsafe forms
        # can additionally resolve through a directory target.
        warn "  $updater_link already exists and does not point at $updater_source — leaving it untouched"
        warn "  (invoke the updater directly: $updater_source)"
    elif [ -e "$updater_link" ]; then
        warn "  $updater_link already exists and is NOT a symlink — leaving it untouched"
        warn "  (invoke the updater directly: $updater_source)"
    else
        # Truly absent: neither symlink nor file. Plain `ln -s` (no -f,
        # no -n) cannot follow or replace anything that exists.
        ln -s "$updater_source" "$updater_link"
        log "  $updater_link -> $updater_source"
    fi

    # Warn (non-fatal) if ~/.local/bin is not on the user's current PATH.
    # We don't error because (a) some shells source PATH lazily, and
    # (b) many agents spawn subprocesses with an explicit PATH that
    # already includes ~/.local/bin. The warning is just a heads-up.
    #
    # 2026-09-16 fresh-profile fix: pre-fix wording claimed "new shells
    # will pick it up automatically (XDG default)". That is empirically
    # inaccurate. ~/.profile conditionally adds ~/.local/bin to PATH,
    # but ordinary new terminal windows inside an existing graphical
    # login inherit the desktop environment and do NOT process
    # .profile. So `bash -ic 'command -v mpm'` fails on a fresh
    # install while `bash -lc 'command -v mpm'` succeeds. The accurate
    # framing is: a new LOGIN session will normally pick it up
    # (because that's when the shell sources .profile); for the
    # current shell, the operator must either export PATH or invoke
    # the canonical binary path directly. The installer never modifies
    # the parent shell environment.
    case ":${PATH:-}:" in
        *":$LOCAL_BIN:"*) log "  $LOCAL_BIN is on PATH (good)" ;;
        *)
            warn "  $LOCAL_BIN is NOT on your current PATH"
            warn "  a new login session will normally pick it up automatically"
            warn "  for this shell, use:"
            warn "    export PATH=\"\$HOME/.local/bin:\$PATH\""
            warn "  or invoke:"
            warn "    $PREFIX/bin/mpm"
            ;;
    esac

    # PATH-shadow detection (2026-09-14 release-pass). If `command -v mpm`
    # resolves to a path other than the canonical $PREFIX/bin/mpm
    # (via the symlink chain $LOCAL_BIN/mpm -> $PREFIX/bin/mpm), warn
    # the operator. We compare canonicalized paths (readlink -f) so the
    # check survives symlink chains. The shadowing binary is NEVER
    # removed automatically — the operator decides what to do. (A stale
    # repo-root `./mpm` binary was the most common offender; see
    # install.sh history.)
    if command -v mpm >/dev/null 2>&1; then
        local resolved
        resolved=$(command -v mpm 2>/dev/null) || true
        if [ -n "$resolved" ] && command -v readlink >/dev/null 2>&1; then
            local canonical_resolved canonical_expected
            canonical_resolved=$(readlink -f "$resolved" 2>/dev/null) || canonical_resolved="$resolved"
            canonical_expected=$(readlink -f "$PREFIX/bin/mpm" 2>/dev/null) || canonical_expected="$PREFIX/bin/mpm"
            if [ "$canonical_resolved" != "$canonical_expected" ]; then
                warn "  PATH-shadow detected: \`command -v mpm\` -> $canonical_resolved"
                warn "  expected canonical install:                 $canonical_expected"
                warn "  the shadowing executable will NOT be removed automatically."
                warn "  resolve by fixing your shell PATH (remove the shadowing directory)"
                warn "  or replacing the binary at the shadowing path."
            else
                log "  \`command -v mpm\` -> $canonical_resolved  (canonical)"
            fi
        fi
    fi
}

phase_data_dir() {
    note "DATA DIRECTORY"
    # Runtime perms enforced by the binary at startup (AssertUserDirPerms0700
    # + TightenFilePerms0600 sweep on the data root). Here we create the
    # structure at 0700 so the disclosure surface is closed at install time
    # — the runtime sweep is defence in depth, not the primary gate.
    #
    # Both `src/db` (the SQLite database + WAL/SHM sidecars + audit
    # mirror) and `backups/` (the backup tree, including `critic-pre`
    # snapshot dumps) hold confidential cognitive data per
    # `docs/SECURITY.md` §"A note specifically about memory contents".
    # 0755 would let other local users enumerate the database filename
    # and probe sidecars even when the parent data root is 0700.
    #
    # The chmod after install -d mirrors the canonical blobstore
    # pattern (`internal/blobstore/fs.go` MkdirAll + os.Chmod): a
    # pre-existing permissive directory is corrected on re-install,
    # so idempotence does not preserve an insecure state.
    # Track per-path state so the log distinguishes newly-created
    # directories from pre-existing ones (truthful output).
    #
    # Pre-existence is decided BEFORE `install -d` runs, by inspecting
    # the inode (or any kind of entry) at the target path. We do NOT
    # infer creation from the directory existing AFTER `install -d`,
    # because `install -d` is idempotent — running it on an existing
    # directory must not be misreported as a creation.
    _preexisted_src_db=0
    [ -e "$DATA_ROOT/src/db" ] && _preexisted_src_db=1
    install -d -m 0700 "$DATA_ROOT/src/db"
    chmod 0700 "$DATA_ROOT/src/db"
    if [ "$_preexisted_src_db" = "1" ]; then
        log "  verified existing $DATA_ROOT/src/db (mode 0700)"
    else
        log "  created $DATA_ROOT/src/db (mode 0700)"
    fi
    _preexisted_backups=0
    [ -e "$DATA_ROOT/backups/critic-pre" ] && _preexisted_backups=1
    install -d -m 0700 "$DATA_ROOT/backups/critic-pre"
    chmod 0700 "$DATA_ROOT/backups/critic-pre"
    if [ "$_preexisted_backups" = "1" ]; then
        log "  verified existing $DATA_ROOT/backups/critic-pre (mode 0700)"
    else
        log "  created $DATA_ROOT/backups/critic-pre (mode 0700)"
    fi
    unset _preexisted_src_db _preexisted_backups

    if [ ! -f "$DATA_ROOT/src/db/mpm.db" ]; then
        log "  no database at $DATA_ROOT/src/db/mpm.db"
        log "  it will be initialized on first 'mpm' CLI invocation"
    else
        log "  database present at $DATA_ROOT/src/db/mpm.db"
    fi

    # 2026-09-18 hardening pass: existing-DB-tree permission
    # normalization. Forward enforcement is handled by the
    # process-wide umask in the binaries (see EnforcePrivateUmask),
    # but pre-existing state created before that hardening — or by
    # an old install that used a permissive umask — is normalized
    # here on every install/repair pass. Scope is intentionally
    # limited to $DATA_ROOT/src/db (NOT the whole data root, NOT
    # the install tree).
    #
    # Invariants enforced:
    #   - directories under src/db/   -> 0700
    #   - regular files under src/db/  -> 0600
    # Symlinks are NOT followed (no -L) so external targets are
    # never chmod'd. Filenames with whitespace/newlines are handled
    # by the NUL-delimited -print0/-read.
    if [ -d "$DATA_ROOT/src/db" ]; then
        local db_root
        db_root="$(cd "$DATA_ROOT/src/db" && pwd)"
        local _fixed=0 _checked=0
        while IFS= read -r -d '' p; do
            _checked=$((_checked + 1))
            # Tighten directories to 0700. Skip symlinks.
            if [ -L "$p" ]; then
                continue
            fi
            if [ -d "$p" ]; then
                chmod 0700 "$p" 2>/dev/null && _fixed=$((_fixed + 1))
            elif [ -f "$p" ]; then
                chmod 0600 "$p" 2>/dev/null && _fixed=$((_fixed + 1))
            fi
        done < <(find "$db_root" -mindepth 1 -print0 2>/dev/null)
        # Touch the root too in case it was permissive.
        chmod 0700 "$db_root" 2>/dev/null || true
        if [ "$_fixed" -gt 0 ]; then
            log "  tightened DB-tree perms: $_fixed entr(ies) (out of $_checked)"
        fi
    fi
}

phase_service() {
    note "SYSTEMD SERVICE"
    install -d -m 0755 "$(dirname "$SERVICE_DST")"

    # USER-level unit only. The legacy SYSTEM-level template has been
    # removed from contrib/systemd/ — only one install path exists.
    local service_src="${PROJECT_ROOT}/contrib/systemd/${SERVICE_NAME}.service.user"

    # Rewrite the template's canonical `%h/.mpm` placeholder to the prefix
    # actually being installed.
    #
    # The unit used to be copied verbatim, so a PREFIX override installed a
    # unit that still pointed at %h/.mpm — binaries at the default location,
    # data at the overridden one, and two install roots in one service. The
    # failure is quiet: systemd starts the scheduler happily from the old
    # prefix while the operator believes the new one is live.
    #
    # DATA_ROOT, not PREFIX, is what gets substituted: every %h/.mpm path in
    # the template is a RUNTIME path (workspace, DB, backups, and the two
    # subprocess binaries), and DATA_ROOT is the runtime root. With the
    # defaults they are the same directory, so this is a no-op for the
    # canonical install.
    local service_tmp
    service_tmp="$(mktemp)"
    sed "s|%h/\.mpm|${DATA_ROOT}|g" "$service_src" > "$service_tmp"
    install -m 0644 "$service_tmp" "$SERVICE_DST"
    rm -f "$service_tmp"
    log "  installed $SERVICE_DST"
    if [ "$DATA_ROOT" != "$HOME/.mpm" ]; then
        log "  unit paths rewritten for DATA_ROOT=$DATA_ROOT"
    fi

    # User-space service. Two extra concerns vs the legacy system mode:
    #   1. Need loginctl enable-linger so the user service survives
    #      logout / session end (default user services die with the
    #      session — fatal for a long-running scheduler).
    #   2. systemctl --user needs XDG_RUNTIME_DIR; the env var may
    #      need to be set explicitly for non-interactive shells.
    local runtime_dir="${XDG_RUNTIME_DIR:-/run/user/$(id -u)}"
    if [ ! -d "$runtime_dir" ]; then
        warn "XDG_RUNTIME_DIR ($runtime_dir) not present"
        warn "user systemd services may not start until you log in interactively"
    fi

    log "  enabling user lingering (loginctl enable-linger)"
    loginctl enable-linger "$USER_NAME" 2>/dev/null \
        || warn "  loginctl enable-linger failed (the service will stop at logout)"

    systemctl --user daemon-reload
    systemctl --user enable "$SERVICE_NAME"
    log "  enabled $SERVICE_NAME (user)"

    if systemctl --user is-active --quiet "$SERVICE_NAME"; then
        systemctl --user restart "$SERVICE_NAME"
    else
        systemctl --user start "$SERVICE_NAME"
    fi
    sleep 2
    if systemctl --user is-active --quiet "$SERVICE_NAME"; then
        log "  ✓ $SERVICE_NAME active (user)"
    else
        err "  ✗ $SERVICE_NAME failed to start"
        err "  diagnostics: journalctl --user -u $SERVICE_NAME -n 20 --no-pager"
        die "user service failed to start" 4
    fi

    # Encrypted home fix: user@UID with linger starts before ecryptfs decrypt,
    # so default.target is reached before ~/.config/systemd/user/ is visible.
    # Install an XDG autostart entry that runs after login/decrypt and does
    # daemon-reload + start. Idempotent — safe to re-run.
    phase_ecryptfs_autostart
}

phase_ecryptfs_autostart() {
    if ! is_ecryptfs_home; then
        return 0
    fi
    note "ECRYPTFS POST-DECRYPT WORKAROUND"
    log "encrypted home detected (ecryptfs on $HOME) — installing autostart fix"
    log "  linger + ecryptfs: user@UID starts before decrypt, so"
    log "  default.target (≈08:01) is reached before unit files in"
    log "  ~/.config/systemd/user/ are visible (decrypt at login ≈08:17)."
    log "  Fix: XDG autostart entry that runs after decrypt: daemon-reload + start"
    local autostart_dir="$HOME/.config/autostart"
    local autostart_file="$autostart_dir/mpm-post-decrypt.desktop"
    install -d -m 0755 "$autostart_dir"
    # Build Exec line: always scheduler, plus telemetry if its unit exists
    local exec_cmd="sh -c \"systemctl --user daemon-reload; systemctl --user start mpm-scheduler.service"
    if [ -f "$HOME/.config/systemd/user/mpm-telemetry.service" ]; then
        exec_cmd="$exec_cmd; systemctl --user start mpm-telemetry.service 2>/dev/null || true"
    fi
    exec_cmd="$exec_cmd\""
    cat > "$autostart_file" <<EOF
[Desktop Entry]
Type=Application
Name=MPM Post-Decrypt Reload (ecryptfs fix)
Comment=Reload systemd user manager after ecryptfs decrypt and start MPM scheduler. Installed by mpm install.sh for linger+ecryptfs hosts. See mpm-scheduler.service.user comment and commit 14ac32b.
Exec=$exec_cmd
Hidden=false
NoDisplay=false
X-GNOME-Autostart-enabled=true
X-Cinnamon-Autostart-enabled=true
X-MATE-Autostart-enabled=true
EOF
    chmod 0644 "$autostart_file"
    log "  installed $autostart_file"
    # Also add graphical-session wants as secondary (harmless, requires daemon-reload above to be visible)
    if [ -f "$SERVICE_DST" ]; then
        systemctl --user add-wants graphical-session.target "$SERVICE_NAME" 2>/dev/null || true
        log "  also added Wants=graphical-session.target for $SERVICE_NAME (secondary, needs daemon-reload)"
    fi
    if [ -f "$HOME/.config/systemd/user/mpm-telemetry.service" ]; then
        systemctl --user add-wants graphical-session.target mpm-telemetry.service 2>/dev/null || true
        log "  also added Wants=graphical-session.target for mpm-telemetry.service"
    fi
    systemctl --user daemon-reload 2>/dev/null || true
}


# ---------------------------------------------------------------------------
# export_build_provenance
# ---------------------------------------------------------------------------
#
# Publish the build provenance to the managed-block installers.
#
# An installed managed block names the MPM product version and the
# exact source commit it was applied from. Those two values come from
# the SAME script the Makefile uses to stamp the binaries, so an
# installed block and the installed binary can never disagree about
# which build they are.
#
# When a value cannot be established — a checkout without git, a
# missing VERSION file — the installers record "unknown", which is a
# statement of absence rather than a guess. They never claim a version
# or a commit this installer could not establish.
export_build_provenance() {
    local provenance_script="$PROJECT_ROOT/scripts/build-provenance.sh"
    if [ ! -f "$provenance_script" ]; then
        warn "  build-provenance.sh missing at $provenance_script"
        warn "  (installed managed blocks will record an unknown version/commit)"
        MPM_BUILD_VERSION="unknown"
        MPM_BUILD_COMMIT="unknown"
        export MPM_BUILD_VERSION MPM_BUILD_COMMIT
        return 0
    fi
    MPM_BUILD_VERSION="$(bash "$provenance_script" version 2>/dev/null || printf 'unknown')"
    MPM_BUILD_COMMIT="$(bash "$provenance_script" commit 2>/dev/null || printf 'unknown')"
    export MPM_BUILD_VERSION MPM_BUILD_COMMIT
    log "  build provenance: version=$MPM_BUILD_VERSION commit=$MPM_BUILD_COMMIT"
}


# ---------------------------------------------------------------------------
# phase_agent_reconcile
# ---------------------------------------------------------------------------
#
# Reconcile installed host managed blocks to the current canonical render.
#
# Why: this installer (the documented "git pull && ./install.sh" update path)
# rebuilds the binary but does NOT otherwise touch host state. Without this
# phase, an installed ~/.config/opencode/AGENTS.md whose managed section was
# written from an older canonical contract would silently drift further on
# every update.
#
# This phase delegates to the host-agnostic generic entry point at
# agent_installation/scripts/reconcile_managed_blocks.py. That script
# discovers every adapter with a `reconcile.json` manifest and invokes
# each adapter's installer. Adapters that declare a `reconcile_if` gate
# are reconciled only when that host's integration is already installed
# on this machine, so MPM never opts a machine into a host it does not
# use. The root installer stays host-agnostic: it never names a
# specific adapter or host.
#
# Failure mode: each adapter is invoked independently. A failure in one
# adapter is logged as WARN; the install continues for the remaining
# adapters. Operators can re-run the failed adapter's installer or
# `make refresh-installed` to retry.
# hosts. Operators can re-run the failed host's installer or
# `make refresh-installed` to retry.
#
# There is ONE failure mode that is NOT advisory. The reconciler
# distinguishes two:
#
#   rc=1  an advisory failure — a managed block did not converge.
#         The install continues; the operator is told how to retry.
#   rc=2  a REQUIRED provisioning step failed — a host integration
#         MPM is responsible for (a built plugin payload, its
#         registration) could not be produced. The install CANNOT
#         report success: the host is wired to an artifact that does
#         not exist, which is the false-success this phase exists to
#         prevent.
#
# The distinction is made by the generic reconciler, not here: this
# file stays host-agnostic and honours the reconciler's exit-code
# contract.
#
# RETURN VALUE: 0 reconciled, 1 at least one adapter failed (advisory),
# 2 a required provisioning step failed, 70 the reconciler itself failed.
# Only 0 means "everything was reconciled". Callers MUST capture a
# non-zero return (`phase_agent_reconcile || rc=$?`) rather than call the
# phase bare: under `set -e` an uncaptured non-zero return aborts the
# script at the call site, which would turn the documented advisory
# warning into a silent fatal exit that never reaches validation.
phase_agent_reconcile() {
    note "AGENT INSTALL RECONCILE"
    local reconcile_script="$PROJECT_ROOT/agent_installation/scripts/reconcile_managed_blocks.py"
    if [ ! -f "$reconcile_script" ]; then
        warn "  reconcile_managed_blocks.py missing at $reconcile_script"
        warn "  (this is unexpected on a stock MPM checkout)"
        return 0
    fi
    export_build_provenance || return $?
    local rc=0
    python3 "$reconcile_script" --home "$HOME" || rc=$?
    if [ "$rc" -eq 0 ]; then
        log "  reconciliation ok"
        return 0
    fi
    if [ "$rc" -eq 2 ]; then
        err "a REQUIRED host provisioning step failed (see above)"
        err "  a host integration MPM builds could not be produced;"
        err "  nothing was registered for that host."
        err "  The installation is NOT complete — fix the reported cause"
        err "  and re-run, or run 'make refresh-installed' to retry."
        return 2
    fi
    if [ "$rc" -eq 70 ]; then
        # The reconciler's own error handling did not complete. This is
        # NOT an adapter failure: the script may have died before invoking
        # any adapter, so the host integration state is unknown. The
        # operator must not be told the installation succeeded.
        err "the host-adapter reconciliation script failed internally (see above)"
        err "  the host integration state is UNKNOWN; the installation is NOT complete."
        err "  fix the reported cause and re-run."
        return 70
    fi
    warn "  one or more adapters reported non-zero exit (continuing)"
    return 1
}


# ---------------------------------------------------------------------------
# reconcile_outcome <reconciler-exit-code>
# ---------------------------------------------------------------------------
#
# Translate the reconciler's exit code into what the INSTALL does.
#
#   0  everything reconciled.
#   1  an advisory failure — a managed block did not converge. The
#      install continues; the operator is told how to retry.
#   2  a REQUIRED provisioning step failed — a host integration MPM
#      builds could not be produced. The install must NOT report
#      success: the host would be wired to an artifact that does not
#      exist, which is the false-success this whole mechanism exists
#      to prevent.
#   70 the reconciler itself failed (its error handling did not
#      complete), so the host integration state is unknown. The
#      install must NOT report success.
#
# Returns 0 for "continue" and a non-zero code for "stop".
reconcile_outcome() {
    local rc="$1"
    if [ "$rc" -eq 70 ]; then
        err "host adapter reconciliation could not be performed (internal reconciler error)"
        err "  the host integration state is unknown — the installation is incomplete"
        return 70
    fi
    if [ "$rc" -eq 2 ]; then
        err "required host provisioning failed — the installation is incomplete"
        err "  fix the reported cause and re-run the installer"
        return 2
    fi
    if [ "$rc" -ne 0 ] && [ "$rc" -ne 1 ]; then
        err "host adapter reconciliation failed unexpectedly (rc=$rc)"
        return "$rc"
    fi
    if [ "$rc" -ne 0 ]; then
        warn "  agent adapter reconciliation reported warnings (non-fatal)."
        warn "  Re-run the failing adapter's installer, or 'make refresh-installed', to retry."
    fi
    return 0
}


phase_runtime_assets() {
    note "RUNTIME DEFINITION ASSETS"
    local assets_script="$PROJECT_ROOT/scripts/install_runtime_assets.py"
    if [ ! -f "$assets_script" ]; then
        warn "  install_runtime_assets.py missing at $assets_script"
        warn "  (this is unexpected on a stock MPM checkout)"
        return 0
    fi
    # Reconciles mode/ persona/ drills/ into $DATA_ROOT. Same script
    # `make install` calls, so the two install surfaces cannot drift
    # into different ownership semantics.
    #
    # In the BUNDLE layout the ownership split is explicit: the
    # operator's definitions live in the DATA ROOT, where a version
    # switch cannot reach them, and the release-scoped host assets live
    # in the BUNDLE, so they roll back with the release. The bundle
    # phase already provisioned the host assets; this phase provisions
    # the definitions, and only the definitions.
    #
    # Non-zero is FATAL here, unlike phase_agent_reconcile. A host whose
    # runtime root has no mode/persona definitions routes nothing and
    # injects no persona, which looks like a working install that is
    # silently inert. Failing loudly is the correct outcome; the
    # reconciler's own output names the specific conflicting files.
    local groups_arg=()
    if [ "$USE_BUNDLE" = "1" ]; then
        groups_arg=(--groups definitions)
    fi
    if python3 "$assets_script" \
            --source-root "$PROJECT_ROOT" \
            --runtime-root "$DATA_ROOT" \
            ${groups_arg[@]+"${groups_arg[@]}"}; then
        log "  runtime definitions reconciled"
    else
        err "  runtime-asset reconciliation failed (see above)"
        return 1
    fi
}


# recovery_executable_problem <path>
#
# The three ways the standalone recovery executable can be unusable, as
# a message, or the empty string when it is fine.
#
# This is deliberately stricter than `[ -x ]`: a SYMLINK is a failure
# even when it resolves to an executable. In the versioned layout the
# stable bin/ path is a link into the active release, so a recovery
# tool that is itself a link dies with the runtime it exists to repair.
# Accepting it here would report a green validation over an installation
# with no independent recovery path.
recovery_executable_problem() {
    local p="$1"
    if [ -L "$p" ]; then
        printf 'is a SYMLINK at %s (must be a real file, independent of the active release)' "$p"
        return 0
    fi
    if [ ! -f "$p" ]; then
        printf 'missing at %s' "$p"
        return 0
    fi
    if [ ! -x "$p" ]; then
        printf 'is not executable at %s' "$p"
        return 0
    fi
    return 0
}

phase_validate() {
    note "VALIDATION"
    local errors=0

    # 1. Service (user scope only — system mode has been removed)
    if systemctl --user is-active --quiet "$SERVICE_NAME"; then
        log "  ✓ systemd service active (user scope)"
    else
        err "  ✗ systemd service NOT active (user scope)"
        errors=$((errors + 1))
    fi

    # 2. CLI wrapper (uses wrapper which sets MPM_WORKSPACE)
    if "$PREFIX/bin/mpm" call mpm_system --payload '{"action":"health_check"}' 2>/dev/null \
        | grep -q '"ok":true'; then
        log "  ✓ CLI wrapper functional (health_check ok)"
    else
        err "  ✗ CLI wrapper health_check FAILED"
        errors=$((errors + 1))
    fi

    # 2b. The standalone recovery executable (bundle layout only).
    #
    #      This is the file an operator runs when the active runtime is
    #      broken, so it must be a REAL file at the data-root top level
    #      and it must be executable. A SYMLINK here would resolve into
    #      the release it is meant to repair, which is precisely the
    #      property that makes it useless as a recovery path — so a
    #      symlink is a failure, not a pass.
    #
    #      The predicate is a function so the three rejection reasons are
    #      testable on their own (scripts/tests/test_install_updater_bootstrap.py)
    #      instead of only being reachable through a full install.
    if [ "$USE_BUNDLE" = "1" ]; then
        local recovery="$DATA_ROOT/mpm-update"
        local problem
        problem="$(recovery_executable_problem "$recovery")"
        if [ -n "$problem" ]; then
            err "  ✗ recovery executable: $problem"
            [ -L "$recovery" ] || [ -f "$recovery" ] || \
                err "    without it a broken runtime has no repair path"
            errors=$((errors + 1))
        else
            log "  ✓ recovery executable present ($recovery, real file)"
        fi
    fi

    # 3. Lock file
    if [ -f "$DATA_ROOT/scheduler.lock" ]; then
        log "  ✓ lock file present at $DATA_ROOT/scheduler.lock"
    else
        warn "  ! lock file not found (daemon may not have ticked yet)"
    fi

    # 4. Directives seeded (warn-only — the baseline is seeded automatically
    #    when the database is created, so a zero count here means the seed
    #    did not take, not that the operator has to seed it by hand)
    local directives_count=0
    local directives_json
    directives_json=$("$PREFIX/bin/mpm" call mpm_context --payload '{"action":"read_directives","params":{}}' 2>/dev/null \
        | grep -oE '"count":[0-9]+' | head -1 | grep -oE '[0-9]+' || true)
    if [ -n "$directives_json" ]; then
        directives_count="$directives_json"
    fi
    if [ "$directives_count" -gt 0 ]; then
        log "  ✓ directives present ($directives_count)"
    else
        warn "  ! no directives found"
        warn "    the agent will boot without cognitive bootstrap"
        warn "    the baseline is seeded automatically when the database is created;"
        warn "    to (re-)seed it explicitly, run: $PREFIX/bin/mpm ops init directives"
    fi

    if [ $errors -gt 0 ]; then
        die "validation failed ($errors error(s))" 5
    fi
    log "validation passed"
}

# ---------- modes ----------
mode_install() {
    preflight
    # The schema-collision preflight runs BEFORE anything is built or
    # promoted. It is read-only, and it is the last point at which a
    # collision can be reported without the operator having to undo a
    # half-finished install.
    phase_schema_preflight
    phase_build
    if [ "$USE_BUNDLE" = "1" ]; then
        # The bundle layout replaces phase_default_install: the binaries
        # are promoted into a VERSIONED BUNDLE, not over the top of the
        # directory that also holds the state.
        phase_bundle
    else
        phase_default_install
    fi
    phase_symlinks
    phase_data_dir
    phase_runtime_assets
    phase_service
    # Adapter reconciliation is NON-FATAL by contract (see
    # phase_agent_reconcile): one broken host adapter must not abort the
    # install. The phase returns non-zero to report "some adapter
    # failed", and under `set -e` an uncaptured non-zero return would
    # abort the install RIGHT HERE — before validation, before the
    # completion banner — turning a documented warning into a silent
    # fatal exit. Capture it, report it, and continue.
    local reconcile_rc=0
    phase_agent_reconcile || reconcile_rc=$?
    # A REQUIRED provisioning step failed: a host integration MPM builds
    # could not be produced. The install must not report success — but
    # it must also not leave a half-installed state behind silently, so
    # this is a hard stop with a diagnostic.
    reconcile_outcome "$reconcile_rc" \
        || die "host reconciliation failed — the installation is incomplete" 6
    phase_validate
    note "INSTALL COMPLETE"
    # Use the canonical path so the next-steps commands are runnable
    # in the installer's own shell (where ~/.local/bin may not yet
    # be on PATH — see phase_symlinks' on-PATH warning). Defining
    # `cli` once avoids backslash-escape gymnastics inside the log
    # double-quoted strings below.
    local cli="$PREFIX/bin/mpm"
    log "  Mode:       USER-SPACE (no sudo, no /var/lib/mpm)"
    log "  CLI:        $cli (compiled binary; MPM_WORKSPACE defaults to $DATA_ROOT internally)"
    log "  PATH:       $LOCAL_BIN/mpm + $LOCAL_BIN/mpm-mcp  (via symlinks)"
    log "  Daemon:     $(systemctl --user is-active $SERVICE_NAME) ($SERVICE_DST)"
    log "  Logs:       journalctl --user -u $SERVICE_NAME -f"
    log "  Data root:  $DATA_ROOT"
    log ""
    log "next steps (manual):"
    log "  $cli status                # verify DB reachable"
    log "  $cli call mpm_context --payload '{\"action\":\"read_wake_context\"}'  # first agent tool call"
    log "  host readiness: see agent_installation/INSTALL.md (post-install integration check; exit 2 = pending)"
    log ""
    log "tip: ~/.local/bin/mpm will normally be available after a new login session;"
    log "     until then, use $cli directly."
    log ""
    log "configuration (required for LLM-backed features — synthesis, critic, review):"
    log "  config file:    $DATA_ROOT/mpm_config.json (canonical; checked first)"
    log "  env-file path:  ~/.config/mpm/mpm.env (optional override; systemd unit sources it via EnvironmentFile=-)"
    log "  setup:          mpm config profile add default --model <model> --base-url <url>"
    log "                  mpm config profile set default api_key            # hidden prompt (no echo)"
    log "                  mpm config component set memory default            # bind component to profile"
    log "  automation:     printf '%s' \"\$KEY\" | mpm config profile set default api_key --stdin"
    log "  the installer did NOT create, store, request, or echo any API key or secret."
}

mode_check() {
    preflight
    log "check complete (no changes made)"
}

mode_dry_run() {
    log "DRY RUN — printing intended actions, no changes will be made"
    preflight
    log ""
    log "would execute:"
    log "  cd $PROJECT_ROOT && make build"
    log "  # build output is $(make -C "$PROJECT_ROOT" -s --no-print-directory print-build-dir 2>/dev/null || echo '<BUILD_DIR>')"
    log "  #   (scratch, inside the checkout; distinct from \$PREFIX/bin even when"
    log "  #    the checkout IS \$PREFIX, as in the canonical \$HOME/.mpm install)"
    log "  # default non-bundle install: promote all six binaries plus gateway"
    log "  # trusted assets as ONE TRANSACTION:"
    log "  #   1. validate every binary candidate (regular file, executable, readable)"
    log "  #      and stage/verify the complete gateway trusted assets"
    log "  #      ($PREFIX/trusted: tunnel client, launcher, release manifest)"
    log "  #   2. stage all binaries into a private dir under $PREFIX/bin"
    log "  #      (same filesystem, so promotion is rename(2), never a copy)"
    log "  #   3. back up the currently installed binaries and trusted/ by rename(2)"
    log "  #   4. promote each staged binary, then rename trusted/ into place"
    log "  #   5. COMMIT (the final trusted-asset rename, or last binary rename when"
    log "  #      no trusted assets are involved) — then delete rollback material"
    log "  #   on any failure before step 5: restore the prior binaries AND prior"
    log "  #   trusted assets (or remove newly created ones on a first install)"
    log "  #   promoted, in order: $(load_promotion_lib >/dev/null 2>&1 && printf '%s' "$BT_BINARIES" || printf 'mpm mpm-scheduler mpm-critic mpm-mcp mpm-telemetry mpm-gateway') then trusted/"
    log "  #   a failed promotion leaves $PREFIX/bin/ and $PREFIX/trusted/ as they were"
    log "  (legacy cleanup: rm -f $PREFIX/bin/mpm.real $PREFIX/bin/mpm.pre-wrapper.* from older installs)"
    if [ "$USE_BUNDLE" = "1" ]; then
        log "  # --- VERSIONED RUNTIME BUNDLE (--bundle) ---"
        log "  # the bundle layout replaces the in-place binary promotion above:"
        log "  #   1. assemble a candidate bundle under $DATA_ROOT/staging/<rev>.<pid>/:"
        log "  #      bin/ (the five substrate binaries + mpm-update), agent_installation/"
        log "  #      (the release-scoped host assets and the validated host runtime"
        log "  #      payload), RELEASE.json (the build identity) and"
        log "  #      schema/lifecycle_events.sql"
        log "  #   2. promote those six binaries into the candidate as ONE TRANSACTION"
        log "  #      (scripts/lib/binary_transaction.sh) — a failure leaves no mixture"
        log "  #   3. VALIDATE the candidate: six executable binaries, no .git, NO STATE"
        log "  #      (src/db, backups, mpm_config.json, mode/, persona/ are refused),"
        log "  #      and an identity that matches the binaries inside"
        log "  #   4. install it at $DATA_ROOT/releases/<rev> with a rename(2)"
        log "  #   5. ACTIVATE: swap $DATA_ROOT/current with a rename(2)"
        log "  #   6. convert the layout: $PREFIX/bin and $PREFIX/agent_installation"
        log "  #      become symlinks into current/; the previous real directories are"
        log "  #      MOVED ASIDE (never deleted) and listed in"
        log "  #      $DATA_ROOT/.legacy-layout-paths"
        log "  #   7. provision the standalone recovery executable: copy the release's"
        log "  #      mpm-update to $DATA_ROOT/mpm-update as a REAL file (staged,"
        log "  #      verified byte-identical, then rename(2)). It must not be a symlink"
        log "  #      into the active release: it is the tool that repairs the runtime"
        log "  #      when the runtime does not work. A failure here rolls the"
        log "  #      promotion back rather than leaving a runtime with no repair path."
        log "  # the state (src/db, backups, mpm_config.json, mode/, persona/) is NEVER"
        log "  #   moved, copied, or replaced by any of the above"
    fi
    log "  symlink $PREFIX/bin/mpm     -> $LOCAL_BIN/mpm"
    log "  symlink $PREFIX/bin/mpm-mcp -> $LOCAL_BIN/mpm-mcp"
    log "  install -d -m 0700 $DATA_ROOT/src/db $DATA_ROOT/backups/critic-pre  (and chmod 0700 to harden pre-existing dirs)"
    log "  reconcile runtime definitions (mode/ persona/ drills/) into $DATA_ROOT via"
    log "    scripts/install_runtime_assets.py --source-root $PROJECT_ROOT --runtime-root $DATA_ROOT"
    log "    (provisioned as owned copies, so the runtime root needs no repository"
    log "     tree; locally modified definitions are preserved, untouched ones"
    log "     refresh from source, custom files are never touched)"
    log "  loginctl enable-linger $USER_NAME"
    log "  install -m 0644 .../contrib/systemd/${SERVICE_NAME}.service.user -> $SERVICE_DST"
    log "  systemctl --user daemon-reload && enable --now $SERVICE_NAME"
    if is_ecryptfs_home; then
        log "  ecryptfs detected → install ~/.config/autostart/mpm-post-decrypt.desktop (daemon-reload + start after decrypt)"
        log "  and: systemctl --user add-wants graphical-session.target mpm-scheduler.service (secondary)"
    fi
    log "  validate via systemctl --user status + mpm health_check"
    log "  reconcile installed host managed blocks via the host-agnostic"
    log "    agent_installation/scripts/reconcile_managed_blocks.py entry"
    log "    point (idempotent; preserves user content outside managed block;"
    log "    reconciles a host only when its integration is already installed)"
    log ""
    log "dry run complete (no changes made)"
}

mode_validate() {
    log "VALIDATE (read-only)"
    if [ ! -f "$SERVICE_DST" ]; then
        die "no MPM service found at $SERVICE_DST — run install first" 5
    fi
    phase_validate
}

mode_uninstall() {
    note "UNINSTALL"
    log "this removes installed artifacts but PRESERVES $DATA_ROOT"
    log "to remove data too: rm -rf $DATA_ROOT (after this script completes)"

    if [ -f "$SERVICE_DST" ]; then
        systemctl --user disable --now "$SERVICE_NAME" 2>/dev/null || true
        rm -f "$SERVICE_DST"
        systemctl --user daemon-reload 2>/dev/null || true
        log "  removed $SERVICE_DST"
    fi
    # Ecryptfs autostart workaround (installed by phase_ecryptfs_autostart)
    local autostart_file="$HOME/.config/autostart/mpm-post-decrypt.desktop"
    if [ -f "$autostart_file" ]; then
        rm -f "$autostart_file"
        log "  removed $autostart_file (ecryptfs autostart)"
    fi
    # Graphical-session wants added as secondary for ecryptfs hosts
    if [ -L "$HOME/.config/systemd/user/graphical-session.target.wants/mpm-scheduler.service" ]; then
        rm -f "$HOME/.config/systemd/user/graphical-session.target.wants/mpm-scheduler.service"
        log "  removed graphical-session want for mpm-scheduler"
    fi
    if [ -L "$HOME/.config/systemd/user/graphical-session.target.wants/mpm-telemetry.service" ]; then
        rm -f "$HOME/.config/systemd/user/graphical-session.target.wants/mpm-telemetry.service"
        log "  removed graphical-session want for mpm-telemetry"
    fi
    systemctl --user daemon-reload 2>/dev/null || true
    # Note: loginctl enable-linger is intentionally NOT undone —
    # operator may have other user services that benefit.

    # Remove the user-PATH symlinks. Internal daemons (mpm-scheduler,
    # mpm-critic, mpm-telemetry) are NOT symlinked and don't need this.
    for symlink in "$LOCAL_BIN/mpm" "$LOCAL_BIN/mpm-mcp"; do
        if [ -L "$symlink" ] || [ -f "$symlink" ]; then
            rm -f "$symlink"
            log "  removed $symlink"
        fi
    done

    # All installed default-layout binaries under $PREFIX/bin/.
    for bin in mpm mpm-gateway mpm-mcp mpm-scheduler mpm-critic mpm-telemetry; do
        if [ -f "$PREFIX/bin/$bin" ]; then
            rm -f "$PREFIX/bin/$bin"
            log "  removed $PREFIX/bin/$bin"
        fi
    done

    # Generated gateway trusted assets from the default install layout. A
    # checkout's own gateway/ source tree is untouched; only the generated
    # trusted/ directory carrying the gateway release manifest is removed.
    if [ -f "$PREFIX/trusted/gateway-release.json" ] && [ ! -L "$PREFIX/trusted" ]; then
        rm -rf "$PREFIX/trusted"
        log "  removed $PREFIX/trusted"
    fi

    # Legacy wrapper + mpm.real artefacts from older installs.
    for pat in "$PREFIX/bin/mpm.real" "$PREFIX/bin/mpm.pre-wrapper."*; do
        # shellcheck disable=SC2086
        for f in $pat; do
            if [ -f "$f" ]; then
                rm -f "$f"
                log "  removed legacy $f"
            fi
        done
    done

    log "uninstall complete"
    log "  source code at $PROJECT_ROOT is untouched"
    log "  data at $DATA_ROOT is preserved (remove manually if desired)"
}

# ---------- arg parsing ----------
usage() {
    cat <<USAGE
$SCRIPT_NAME — MPM install (user-space only)

Usage: $SCRIPT_NAME [mode] [options]

Modes (default: install):
  (default)       Full install: preflight, build, install binaries + service,
                  reconcile host managed blocks, validate
  --check         Preflight only — verify environment, no changes
  --dry-run       Print intended actions, no changes
  --validate      Post-install validation (read-only)
  --reconcile     Reconcile host managed blocks to canonical render only
                  (the documented "git pull && ./install.sh --reconcile"
                  path after a content-only MPM update)
  --uninstall     Remove installed artifacts (data preserved)

Options:
  --prefix <path>      Install prefix (default: \$HOME/.mpm)
  --data-root <path>   Runtime data root (default: \$HOME/.mpm)
  --user <name>        Target user (default: current user)
  --bundle             Install into the VERSIONED RUNTIME BUNDLE layout:
                        releases/<rev>/ holds the runtime, and
                        \$DATA_ROOT/current is the active pointer.
                        The state (database, backups, mpm_config.json,
                        mode/, persona/) stays where it is and is never
                        touched by a version switch.
  --rev <label>        The release label for --bundle (default: the
                        build's own commit SHA).
  --yes                Skip confirmation prompts
  -h, --help           Show this help

Examples:
  $SCRIPT_NAME                  # full user-space install (no sudo)
  $SCRIPT_NAME --check          # environment check (no changes)
  $SCRIPT_NAME --dry-run        # show intended actions
  $SCRIPT_NAME --validate       # verify install
  $SCRIPT_NAME --reconcile      # reconcile host managed blocks only
  $SCRIPT_NAME --uninstall      # remove install (data preserved)
  $SCRIPT_NAME --bundle         # install into the versioned bundle layout

Exit codes:
  0  success
  1  preflight failed
  2  build failed
  3  install failed
  4  service start failed
  5  validation failed
  6  reconciliation failed (--reconcile, or a fatal host-adapter
     reconciliation during install)

Notes:
  - The user-space install requires no root.
  - The legacy --system mode (sudo / /var/lib/mpm / /etc/systemd/system)
    has been removed. If you find a stale legacy unit at
    /etc/systemd/system/mpm-scheduler.service, disable it manually with
    sudo before running this installer; the installer will NOT touch it.
  - This script NEVER invokes sudo and NEVER writes outside \$HOME.
USAGE
}

parse_args() {
    while [ $# -gt 0 ]; do
        case "$1" in
            --check)        MODE="check"; shift ;;
            --dry-run)      MODE="dry_run"; shift ;;
            --validate)     MODE="validate"; shift ;;
            --reconcile)    MODE="reconcile"; shift ;;
            --uninstall)    MODE="uninstall"; shift ;;
            --prefix)       PREFIX="$2"; shift 2 ;;
            --data-root)    DATA_ROOT="$2"; shift 2 ;;
            --user)         USER_NAME="$2"; shift 2 ;;
            --bundle)       USE_BUNDLE=1; shift ;;
            --rev)          BUNDLE_REV="$2"; USE_BUNDLE=1; shift 2 ;;
            --yes)          ASSUME_YES=1; shift ;;
            -h|--help)      usage; exit 0 ;;
            *)              err "unknown option: $1"; usage; exit 1 ;;
        esac
    done
}

mode_reconcile() {
    note "RECONCILE (managed-block reconciliation only)"
    preflight
    # Reconciliation IS this mode's purpose, so a failed adapter is
    # reported as a failure — but it must not abort the mode silently
    # before the completion banner prints. The capture keeps the
    # distinction explicit: the work is done and reported, and the exit
    # status still says "not everything reconciled".
    #
    # Exit code 6 is dedicated to reconciliation failure. Returning the
    # reconciler's own code (1 for an adapter failure) would collide with
    # "1 = preflight failed" in the documented table, so a CI job could
    # not tell the two apart.
    local reconcile_rc=0
    phase_agent_reconcile || reconcile_rc=$?
    local failure_code=0
    if [ "$reconcile_rc" -ne 0 ]; then
        warn "  one or more adapters did not reconcile (see above)."
        failure_code=6
    fi
    note "RECONCILE COMPLETE"
    return "$failure_code"
}

main() {
    parse_args "$@"
    resolve_paths

    case "$MODE" in
        install)   mode_install ;;
        check)     mode_check ;;
        dry_run)   mode_dry_run ;;
        validate)  mode_validate ;;
        reconcile) mode_reconcile ;;
        uninstall) mode_uninstall ;;
        *)         err "unknown mode: $MODE"; usage; exit 1 ;;
    esac
}

main "$@"