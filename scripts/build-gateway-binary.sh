#!/usr/bin/env bash
# scripts/build-gateway-binary.sh — build the nested gateway module into the
# same developer build directory as the core binaries.
#
# The gateway stays a nested Go module (its go directive tracks Go 1.27.5 while
# the MPM root module is Go 1.26.6). This script is the single build entry
# point shared by `make build`; it stamps the same repository provenance the
# core binaries carry into the gateway version package.
set -euo pipefail

if [ "$#" -ne 1 ] || [ -z "$1" ]; then
    echo "usage: build-gateway-binary.sh <output-path>" >&2
    exit 2
fi
OUT="$1"
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
GO_BIN="${GO_BIN:-go}"
GOTOOLCHAIN="${GOTOOLCHAIN:-auto}"

VERSION="$(bash "$ROOT/scripts/build-provenance.sh" version)"
COMMIT="$(bash "$ROOT/scripts/build-provenance.sh" commit)"
EPOCH="$(bash "$ROOT/scripts/build-provenance.sh" build-epoch)"
case "$EPOCH" in ''|*[!0-9]*) EPOCH=0 ;; esac
BUILT_AT="$(date -u -d "@$EPOCH" +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || echo unknown)"

case "$OUT" in
  /*) ;;
  *) OUT="$(pwd -P)/$OUT" ;;
esac
mkdir -p "$(dirname "$OUT")"

LDFLAGS="-X github.com/flowbyte-com/mpm-gateway/internal/version.Version=${VERSION} -X github.com/flowbyte-com/mpm-gateway/internal/version.Commit=${COMMIT} -X github.com/flowbyte-com/mpm-gateway/internal/version.BuiltAt=${BUILT_AT}"

cd "$ROOT/gateway"
GOTOOLCHAIN="$GOTOOLCHAIN" "$GO_BIN" build -trimpath -ldflags "$LDFLAGS" -o "$OUT" ./cmd/mpm-gateway
