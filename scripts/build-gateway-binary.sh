#!/usr/bin/env bash
# scripts/build-gateway-binary.sh — build the nested gateway module into the
# same developer build directory as the core binaries, compiled with the exact
# backend pin of the same-release mpm-mcp binary.
#
# The gateway stays a nested Go module (its go directive tracks Go 1.27.5 while
# the MPM root module is Go 1.26.6). This script is the single build entry
# point shared by `make build`; it reads the already-built mpm-mcp binary,
# verifies its build provenance and computes its SHA-256, stamps that identity
# into the gateway binary, and then checks the built gateway reports it.
set -euo pipefail

usage() {
    echo "usage: build-gateway-binary.sh <output-path> <mpm-mcp-backend-binary>" >&2
}

if [ "$#" -ne 2 ] || [ -z "$1" ] || [ -z "$2" ]; then
    usage
    exit 2
fi
OUT="$1"
BACKEND="$2"
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
GO_BIN="${GO_BIN:-go}"
GOTOOLCHAIN="${GOTOOLCHAIN:-auto}"

VERSION="$(bash "$ROOT/scripts/build-provenance.sh" version)"
COMMIT="$(bash "$ROOT/scripts/build-provenance.sh" commit)"
SHORT_COMMIT="$(bash "$ROOT/scripts/build-provenance.sh" short-commit)"
DIRTY="$(bash "$ROOT/scripts/build-provenance.sh" dirty)"
BUILD_TYPE="$(bash "$ROOT/scripts/build-provenance.sh" build-type)"
EPOCH="$(bash "$ROOT/scripts/build-provenance.sh" build-epoch)"
case "$EPOCH" in ''|*[!0-9]*) EPOCH=0 ;; esac
BUILT_AT="$(date -u -d "@$EPOCH" +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || echo unknown)"

if [ "$COMMIT" != "unknown" ]; then
    case "$COMMIT" in
      ''|*[!0-9a-f]*) echo "build-gateway-binary.sh: invalid commit identity '$COMMIT'" >&2; exit 1 ;;
    esac
    if [ "${#COMMIT}" -ne 40 ] && [ "${#COMMIT}" -ne 64 ]; then
        echo "build-gateway-binary.sh: unexpected commit identity length '$COMMIT'" >&2
        exit 1
    fi
fi
case "$DIRTY" in true|false|unknown) ;; *) echo "build-gateway-binary.sh: invalid dirty state '$DIRTY'" >&2; exit 1 ;; esac
case "$BUILD_TYPE" in development|release) ;; *) echo "build-gateway-binary.sh: invalid build type '$BUILD_TYPE'" >&2; exit 1 ;; esac

case "$OUT" in
  /*) ;;
  *) OUT="$(pwd -P)/$OUT" ;;
esac
if [ -L "$BACKEND" ] || [ ! -f "$BACKEND" ] || [ ! -x "$BACKEND" ]; then
    echo "build-gateway-binary.sh: backend binary must be a regular executable non-symlink file: $BACKEND" >&2
    exit 1
fi
mkdir -p "$(dirname "$OUT")"

# Read the backend's own build identity and exact digest. The gateway must pin
# the backend built in this same build from the same source revision; a
# mismatch is refused rather than stamped as a false claim.
backend_meta="$(python3 - "$BACKEND" <<'PY'
import hashlib
import subprocess
import sys
from pathlib import Path

backend = Path(sys.argv[1])
try:
    raw = backend.read_bytes()
except OSError as exc:
    sys.exit(f"backend binary could not be read: {exc}")
try:
    proc = subprocess.run([str(backend), "--version"], capture_output=True, text=True, timeout=30)
except OSError as exc:
    sys.exit(f"backend binary could not report its version: {exc}")
if proc.returncode != 0:
    sys.exit(f"backend binary --version exited {proc.returncode}")
lines = proc.stdout.splitlines()
if not lines or not lines[0].startswith("MPM "):
    sys.exit("backend binary did not report an MPM version line")
version = lines[0][4:].strip()
commit = ""
for line in lines[1:]:
    stripped = line.strip()
    if stripped.startswith("commit:"):
        commit = stripped.split(":", 1)[1].strip()
        break
if not version or not commit:
    sys.exit("backend binary did not report both version and commit identity")
print(hashlib.sha256(raw).hexdigest())
print(version.replace("\n", " "))
print(commit)
PY
)" || exit 1
BACKEND_SHA="$(printf '%s\n' "$backend_meta" | sed -n '1p')"
BACKEND_VERSION="$(printf '%s\n' "$backend_meta" | sed -n '2p')"
BACKEND_COMMIT="$(printf '%s\n' "$backend_meta" | sed -n '3p')"
if [ "${#BACKEND_SHA}" -ne 64 ] || [ -z "$BACKEND_VERSION" ]; then
    echo "build-gateway-binary.sh: backend identity was incomplete" >&2
    exit 1
fi
if [ "$BACKEND_COMMIT" != "$COMMIT" ]; then
    echo "build-gateway-binary.sh: backend reports commit '$BACKEND_COMMIT' but this build expects '$COMMIT'; refusing to pin a mixed release" >&2
    exit 1
fi

LDFLAGS="-X github.com/flowbyte-com/mpm-gateway/internal/version.Version=${VERSION} -X github.com/flowbyte-com/mpm-gateway/internal/version.Commit=${COMMIT} -X github.com/flowbyte-com/mpm-gateway/internal/version.ShortCommit=${SHORT_COMMIT} -X github.com/flowbyte-com/mpm-gateway/internal/version.Dirty=${DIRTY} -X github.com/flowbyte-com/mpm-gateway/internal/version.BuildType=${BUILD_TYPE} -X github.com/flowbyte-com/mpm-gateway/internal/version.BuiltAt=${BUILT_AT} -X github.com/flowbyte-com/mpm-gateway/internal/version.BackendPinnedSHA256=${BACKEND_SHA} -X github.com/flowbyte-com/mpm-gateway/internal/version.BackendPinnedVersion=${BACKEND_VERSION}"

cd "$ROOT/gateway"
GOTOOLCHAIN="$GOTOOLCHAIN" "$GO_BIN" build -trimpath -ldflags "$LDFLAGS" -o "$OUT" ./cmd/mpm-gateway

# Read-back assertion: the built binary must carry the exact stamp.
GATEWAY_JSON="$("$OUT" version --json)" || {
    echo "build-gateway-binary.sh: built gateway failed to report version JSON" >&2
    rm -f "$OUT"
    exit 1
}
python3 - "$GATEWAY_JSON" "$BACKEND_SHA" "$BACKEND_VERSION" <<'PY' || { rm -f "$OUT"; exit 1; }
import json
import sys

try:
    doc = json.loads(sys.argv[1])
except Exception as exc:
    sys.exit(f"built gateway version JSON is invalid: {exc}")
if doc.get("pinned_backend_sha256") != sys.argv[2] or doc.get("pinned_backend_version") != sys.argv[3]:
    sys.exit("built gateway does not report the stamped backend pin")
PY
