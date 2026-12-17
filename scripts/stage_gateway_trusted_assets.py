#!/usr/bin/env python3
"""Stage the approved gateway trusted assets into a candidate release bundle.

The gateway executable is built from the imported gateway source and carries
compiled-in pins for the approved backend (mpm-mcp) and official tunnel
client. Those two external approved binaries are not rebuildable from current
source, so packaging must copy their exact bytes from an explicit approved
asset directory and verify them against the pins read from gateway source.

The sandbox launcher is copied from gateway/scripts/launch-sandbox.py.

No PATH search, glob, "latest" directory or hash-as-approval occurs here: the
caller names the approved asset directory explicitly (or sets
MPM_GATEWAY_APPROVED_ASSETS), and every byte is checked against the compiled
pins before it is staged. Missing, substituted, symlinked or malformed inputs
fail closed.
"""

from __future__ import annotations

import argparse
import hashlib
import os
import re
import sys
import tempfile
from pathlib import Path

PIN_PATTERNS = {
    "backend": re.compile(r'BackendPinnedSHA256\s*=\s*"([0-9a-f]{64})"'),
    "tunnel_client": re.compile(r'TunnelClientPinnedSHA256\s*=\s*"([0-9a-f]{64})"'),
}
ASSETS = (
    ("mpm-mcp", "backend"),
    ("tunnel-client-official", "tunnel_client"),
)


def fail(msg: str) -> "NoReturn":
    print(f"stage_gateway_trusted_assets: {msg}", file=sys.stderr)
    raise SystemExit(1)


def sha256_bytes(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def read_regular(path: Path, label: str) -> bytes:
    try:
        st = os.lstat(path)
    except OSError as exc:
        fail(f"{label} {path} is missing: {exc}")
    if os.path.islink(path):
        fail(f"{label} {path} is a symlink; refusing")
    if not os.path.isfile(path):
        fail(f"{label} {path} is not a regular file")
    try:
        return path.read_bytes()
    except OSError as exc:
        fail(f"{label} {path} is unreadable: {exc}")


def atomic_write(path: Path, data: bytes, mode: int) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp = tempfile.mkstemp(prefix=".gateway-trusted-", dir=str(path.parent))
    try:
        with os.fdopen(fd, "wb") as f:
            f.write(data)
            f.flush()
            os.fsync(f.fileno())
        os.chmod(tmp, mode)
        os.replace(tmp, path)
    except BaseException:
        try:
            os.unlink(tmp)
        except OSError:
            pass
        raise


def parse_pins(source_root: Path) -> dict[str, str]:
    version_go = source_root / "gateway" / "internal" / "version" / "version.go"
    text = read_regular(version_go, "gateway version source").decode("utf-8", "strict")
    pins: dict[str, str] = {}
    for key, pattern in PIN_PATTERNS.items():
        m = pattern.search(text)
        if not m:
            fail(f"gateway version source {version_go} does not declare the {key} pin")
        pins[key] = m.group(1)
    return pins


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--source-root", default=str(Path(__file__).resolve().parent.parent))
    ap.add_argument("--bundle", required=True)
    ap.add_argument(
        "--approved-assets",
        default=os.environ.get("MPM_GATEWAY_APPROVED_ASSETS", ""),
        help="directory holding the approved mpm-mcp and tunnel-client-official bytes (or set MPM_GATEWAY_APPROVED_ASSETS)",
    )
    args = ap.parse_args()

    source_root = Path(args.source_root).resolve()
    bundle = Path(args.bundle)
    if bundle.is_symlink() or (bundle.exists() and not bundle.is_dir()):
        fail(f"bundle destination {bundle} is not a regular directory")
    bundle.mkdir(parents=True, exist_ok=True)
    trusted_dir = bundle / "trusted"
    if trusted_dir.is_symlink():
        fail(f"bundle trusted destination {trusted_dir} is a symlink; refusing")
    if trusted_dir.exists() and not trusted_dir.is_dir():
        fail(f"bundle trusted destination {trusted_dir} is not a directory")

    approved_arg = args.approved_assets.strip()
    if not approved_arg:
        fail(
            "no approved gateway assets directory supplied: pass --approved-assets DIR "
            "or set MPM_GATEWAY_APPROVED_ASSETS to the trusted/ directory of an "
            "approved gateway release containing mpm-mcp and tunnel-client-official"
        )
    approved = Path(approved_arg)
    if approved.is_symlink():
        fail(f"approved assets directory {approved} is a symlink; refusing")
    if not approved.is_dir():
        fail(f"approved assets directory {approved} does not exist or is not a directory")

    pins = parse_pins(source_root)

    launcher_src = source_root / "gateway" / "scripts" / "launch-sandbox.py"
    launcher_data = read_regular(launcher_src, "trusted launcher source")

    staged: list[tuple[str, str]] = []
    for name, pin_key in ASSETS:
        src = approved / name
        data = read_regular(src, f"approved {name}")
        if not data:
            fail(f"approved {name} at {src} is empty")
        digest = sha256_bytes(data)
        if digest != pins[pin_key]:
            fail(
                f"approved {name} at {src} digest is {digest}, expected compiled pin "
                f"{pins[pin_key]} ({pin_key}); refusing substitution"
            )
        atomic_write(trusted_dir / name, data, 0o755)
        staged.append((name, digest))

    launcher_digest = sha256_bytes(launcher_data)
    atomic_write(trusted_dir / "launch-sandbox.py", launcher_data, 0o755)
    staged.append(("launch-sandbox.py", launcher_digest))

    for name, want in staged:
        got = sha256_bytes((trusted_dir / name).read_bytes())
        if got != want:
            fail(f"staged trusted/{name} read-back digest mismatch")
    print("stage_gateway_trusted_assets: staged " + ", ".join(f"trusted/{n}" for n, _ in staged))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
