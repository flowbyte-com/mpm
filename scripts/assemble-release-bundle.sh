#!/usr/bin/env bash
# scripts/assemble-release-bundle.sh — build a verified, publishable
# release bundle from this checkout.
#
# This is the ONLY supported way to produce the tarball the updater
# downloads. It reuses the existing promotion primitives rather than
# redefining them:
#
#   - scripts/build-provenance.sh names the version, commit and epoch;
#   - scripts/lib/runtime_bundle.sh stages the payload (rb_stage_payloads),
#     writes the identity (rb_write_release) and validates the result
#     (rb_validate_bundle);
#   - scripts/install_runtime_assets.py provisions the host assets.
#
# Usage:
#   scripts/assemble-release-bundle.sh --tag <tag> --out <dir> \
#       [--gateway-tunnel-client <path>] [--gateway-tunnel-client-archive <path>]
#
# The official external OpenAI tunnel-client dependency is versioned and
# digest-pinned. With neither an explicit verified executable path nor a local
# copy of the exact official archive, staging deterministically fetches and
# verifies the official v0.0.23 release. The same-release mpm-mcp backend is
# the bin/mpm-mcp built from this checkout; the staging helper verifies it
# against the gateway binary's compiled pin and refuses missing, substituted,
# symlinked or malformed inputs.
#
# Output in <out>:
#   mpm_<tag>_linux_amd64.tar.gz   the bundle (bin/, agent_installation/,
#                                  config/, schema/, trusted/, RELEASE.json)
#   SHA256SUMS                     checksums of the tarball
#
# The bundle directory inside the tarball is the bundle ROOT (no
# top-level wrapper directory): the updater extracts it and validates
# the result with the same checks install.sh applies.
#
# Exit codes: 0 success, 1 refusal (the reason is on stderr).
set -u
TAG=""
OUT=""
TUNNEL_CLIENT="${MPM_GATEWAY_TUNNEL_CLIENT:-}"
TUNNEL_CLIENT_ARCHIVE="${MPM_GATEWAY_TUNNEL_CLIENT_ARCHIVE:-}"
EXPLICIT_TUNNEL_CLIENT=0
EXPLICIT_TUNNEL_ARCHIVE=0
while [ $# -gt 0 ]; do
  case "$1" in
    --tag) TAG="${2:-}"; shift 2 ;;
    --out) OUT="${2:-}"; shift 2 ;;
    --gateway-tunnel-client) TUNNEL_CLIENT="${2:-}"; EXPLICIT_TUNNEL_CLIENT=1; shift 2 ;;
    --gateway-tunnel-client-archive) TUNNEL_CLIENT_ARCHIVE="${2:-}"; EXPLICIT_TUNNEL_ARCHIVE=1; shift 2 ;;
    -h|--help) sed -n '1,30p' "$0"; exit 0 ;;
    *) echo "assemble-release-bundle: unknown argument: $1" >&2; exit 1 ;;
  esac
done
if [ "$EXPLICIT_TUNNEL_CLIENT" = "1" ] && [ "$EXPLICIT_TUNNEL_ARCHIVE" = "1" ]; then
  echo "assemble-release-bundle: --gateway-tunnel-client and --gateway-tunnel-client-archive are mutually exclusive" >&2
  exit 1
fi
if [ "$EXPLICIT_TUNNEL_CLIENT" = "1" ]; then TUNNEL_CLIENT_ARCHIVE=""; fi
if [ "$EXPLICIT_TUNNEL_ARCHIVE" = "1" ]; then TUNNEL_CLIENT=""; fi
[ -n "$TAG" ] || { echo "assemble-release-bundle: --tag is required (e.g. --tag v0.2.0)" >&2; exit 1; }
[ -n "$OUT" ] || { echo "assemble-release-bundle: --out is required" >&2; exit 1; }
if [ -n "$TUNNEL_CLIENT" ] && [ -n "$TUNNEL_CLIENT_ARCHIVE" ]; then
  echo "assemble-release-bundle: MPM_GATEWAY_TUNNEL_CLIENT and MPM_GATEWAY_TUNNEL_CLIENT_ARCHIVE are mutually exclusive" >&2
  exit 1
fi

PROJECT_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
BUNDLE_LIB="$PROJECT_ROOT/scripts/lib/runtime_bundle.sh"
[ -f "$BUNDLE_LIB" ] || { echo "assemble-release-bundle: missing $BUNDLE_LIB" >&2; exit 1; }
# shellcheck source=scripts/lib/runtime_bundle.sh
. "$BUNDLE_LIB"

case "$TAG" in
  v*.*) ;;
  *) echo "assemble-release-bundle: tag must look like v0.2.0, got '$TAG'" >&2; exit 1 ;;
esac
# Single platform policy shared with the installer and official tunnel-client
# acquisition/staging: supported platform is Linux x86_64.
PLATFORM_HELPER="$PROJECT_ROOT/scripts/lib/gateway_platform.py"
[ -f "$PLATFORM_HELPER" ] || { echo "assemble-release-bundle: missing $PLATFORM_HELPER; refusing to advertise an untested platform" >&2; exit 1; }
if ! python3 "$PLATFORM_HELPER"; then
  echo "assemble-release-bundle: unsupported platform; supported platform is Linux x86_64; refusing to advertise an untested platform" >&2
  exit 1
fi
PLAT="linux_amd64"

COMMIT="$(bash "$PROJECT_ROOT/scripts/build-provenance.sh" commit)" || exit 1
TREE="$(git -C "$PROJECT_ROOT" rev-parse "HEAD^{tree}" 2>/dev/null || true)"
VERSION="$(bash "$PROJECT_ROOT/scripts/build-provenance.sh" version)" || exit 1
EPOCH="$(bash "$PROJECT_ROOT/scripts/build-provenance.sh" build-epoch)" || exit 1
case "$EPOCH" in ''|*[!0-9]*) EPOCH=0 ;; esac

WORK="$(mktemp -d "${TMPDIR:-/tmp}/mpm-assemble.XXXXXX")"
CANDIDATE="$WORK/bundle"
mkdir -p "$CANDIDATE/bin" "$OUT"

echo "assembling $TAG ($COMMIT) for $PLAT"

# 1. Binaries, from the developer build. `make build` must have run;
#    the assembler never builds — provenance belongs to one place.
#
#    The OpenCode payload must have been compiled first
#    (`npm ci && npm run build` in agent_installation/mpm-opencode):
#    the bundle ships the COMPILED plugin, and staging a source tree
#    without its build output would register an empty plugin.
for b in mpm mpm-gateway mpm-scheduler mpm-critic mpm-mcp mpm-telemetry mpm-update; do
  src="$PROJECT_ROOT/.build/bin/$b"
  [ -x "$src" ] || { echo "assemble-release-bundle: missing $src — run 'make build' first" >&2; rm -rf "$WORK"; exit 1; }
  install -m 0755 "$src" "$CANDIDATE/bin/$b"
done

# 2. Release-scoped host assets.
if ! python3 "$PROJECT_ROOT/scripts/install_runtime_assets.py" \
    --source-root "$PROJECT_ROOT" \
    --runtime-root "$CANDIDATE" \
    --groups host-assets; then
  echo "assemble-release-bundle: host assets failed" >&2; rm -rf "$WORK"; exit 1
fi

# 2b. The gateway trusted assets and launcher (fail-closed; the same-release
#     bin/mpm-mcp backend is verified against the gateway's compiled pin and
#     the official tunnel client against its compiled pin).
export MPM_GATEWAY_TUNNEL_CLIENT="$TUNNEL_CLIENT"
export MPM_GATEWAY_TUNNEL_CLIENT_ARCHIVE="$TUNNEL_CLIENT_ARCHIVE"
if ! rb_stage_gateway_trusted_assets "$PROJECT_ROOT" "$CANDIDATE"; then
  rm -rf "$WORK"; exit 1
fi

# 3. The host runtime payloads (fail-closed, same rule as install.sh).
if ! rb_stage_payloads "$PROJECT_ROOT" "$CANDIDATE"; then
  rm -rf "$WORK"; exit 1
fi

# 4. The identity. The revision is the TAG: releases/<tag> is what the
#    updater installs, and the exact commit rides alongside it.
rb_write_release "$CANDIDATE" "$TAG" "$COMMIT" "$EPOCH" "$VERSION" "$TREE"

# 5. The substrate's own schema, so the preflight travels with the bundle.
#
# FAIL CLOSED. The schema-collision preflight compares the live table
# against the DDL the substrate itself would apply. A bundle that does
# not carry that DDL degrades the check to a no-op, silently. An
# archive that ships such a bundle installs a runtime whose collision
# check compares the live table against nothing.
if [ ! -r "$PROJECT_ROOT/scripts/lib/schema_preflight.py" ] || [ ! -r "$PROJECT_ROOT/internal/core/schema.go" ]; then
  echo "assemble-release-bundle: the substrate's schema source is not readable, so the bundle cannot carry the schema preflight" >&2
  rm -rf "$WORK"; exit 1
fi
mkdir -p "$CANDIDATE/schema"
python3 "$PROJECT_ROOT/scripts/lib/schema_preflight.py" extract \
  --go "$PROJECT_ROOT/internal/core/schema.go" \
  --table lifecycle_events \
  --out "$CANDIDATE/schema/lifecycle_events.sql" || { rm -rf "$WORK"; exit 1; }

# 6. Validate with the canonical validator before anything is published.
#    The updater applies the same checks on download; a bundle that
#    fails here would fail there, so refuse it at the source.
if ! rb_validate_bundle "$CANDIDATE" "$TAG"; then
  rm -rf "$WORK"; exit 1
fi

# The archive carries every top-level entry of the bundle, and the list
# of those entries is RB_BUNDLE_ENTRIES — the bundle's declared shape,
# defined ONCE in scripts/lib/runtime_bundle.sh and read from here.
#
# It used to be written out by hand, and a test compared it against a
# COPY of the same list. Two copies of a list is exactly how the
# archive came to omit config/ — the directory that holds the
# host-asset declaration — while the bundle it was cut from carried it:
# the assets were in the tarball and the declaration that proves them
# was not, so the updater refused every bundle this script published.
#
# scripts/tests/test_release_bundle_layout.py pins the archive against
# RB_BUNDLE_ENTRIES, so a bundle entry added to that list is in the
# archive by construction.
ARCHIVE="mpm_${TAG}_${PLAT}.tar.gz"
# shellcheck disable=SC2086
tar -C "$CANDIDATE" -czf "$OUT/$ARCHIVE" $RB_BUNDLE_ENTRIES || { rm -rf "$WORK"; exit 1; }
(cd "$OUT" && sha256sum "$ARCHIVE" > SHA256SUMS)

echo "wrote $OUT/$ARCHIVE"
cat "$OUT/SHA256SUMS"
rm -rf "$WORK"
