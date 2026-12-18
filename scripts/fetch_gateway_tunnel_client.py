#!/usr/bin/env python3
"""Fetch and verify the official OpenAI tunnel-client executable dependency.

The gateway keeps the official external tunnel client as an explicitly
versioned, digest-pinned dependency rather than rebuilding it:

  version:        0.0.23
  release URL:    https://github.com/openai/tunnel-client/releases/download/v0.0.23/tunnel-client-v0.0.23-linux-amd64.zip
  archive SHA256: efec9415c4a565f569d93cb535782428bf53d0ec9566afbb80a352e8525c192f
  executable:     tunnel-client
  executable
  SHA256:         6e70d8b256390aa4b7382a5a621eb48450e96606700c43e1afa438539c8dd906

There is no PATH lookup, glob or "latest release" resolution. Acquisition uses
the exact versioned official URL (or an explicitly supplied already-downloaded
copy of that exact archive), checks the archive digest, extracts only the
regular `tunnel-client` member, checks the executable digest, and writes the
result atomically. Missing, substituted, symlinked or malformed inputs fail
closed. No credentials are used or requested.
"""

from __future__ import annotations

import argparse
import hashlib
import os
import re
import stat
import sys
import tempfile
import urllib.request
import zipfile
from pathlib import Path

_SCRIPT_DIR = Path(__file__).resolve().parent
_LIB_DIR = _SCRIPT_DIR / "lib"
if str(_LIB_DIR) not in sys.path:
    sys.path.insert(0, str(_LIB_DIR))
import gateway_platform  # noqa: E402

TUNNEL_CLIENT_VERSION = "0.0.23"
TUNNEL_CLIENT_URL = (
    "https://github.com/openai/tunnel-client/releases/download/"
    "v0.0.23/tunnel-client-v0.0.23-linux-amd64.zip"
)
TUNNEL_CLIENT_ARCHIVE_SHA256 = (
    "efec9415c4a565f569d93cb535782428bf53d0ec9566afbb80a352e8525c192f"
)
TUNNEL_CLIENT_EXECUTABLE_SHA256 = (
    "6e70d8b256390aa4b7382a5a621eb48450e96606700c43e1afa438539c8dd906"
)
TUNNEL_CLIENT_ARCHIVE_MEMBER = "tunnel-client"
MAX_ARCHIVE_BYTES = 64 << 20
MAX_EXECUTABLE_BYTES = 128 << 20


def fail(msg: str) -> "NoReturn":
    print(f"fetch_gateway_tunnel_client: {msg}", file=sys.stderr)
    raise SystemExit(1)


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as fh:
        for chunk in iter(lambda: fh.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def read_regular(path: Path, label: str) -> Path:
    try:
        st = os.lstat(path)
    except OSError as exc:
        fail(f"{label} {path} is missing: {exc}")
    if stat.S_ISLNK(st.st_mode):
        fail(f"{label} {path} is a symlink; refusing")
    if not stat.S_ISREG(st.st_mode):
        fail(f"{label} {path} is not a regular file")
    return path


def atomic_write(path: Path, data: bytes, mode: int) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    if path.parent.is_symlink():
        fail(f"output parent {path.parent} is a symlink; refusing")
    fd, tmp = tempfile.mkstemp(prefix=".tunnel-client-", dir=str(path.parent))
    try:
        with os.fdopen(fd, "wb") as fh:
            fh.write(data)
            fh.flush()
            os.fsync(fh.fileno())
        os.chmod(tmp, mode)
        os.replace(tmp, path)
    except BaseException:
        try:
            os.unlink(tmp)
        except OSError:
            pass
        raise


def verify_source_pin(source_root: Path) -> tuple[str, str]:
    version_go = source_root / "gateway" / "internal" / "version" / "version.go"
    read_regular(version_go, "gateway version source")
    try:
        text = version_go.read_text(encoding="utf-8")
    except OSError as exc:
        fail(f"gateway version source {version_go} is unreadable: {exc}")
    pin_match = re.search(
        r'TunnelClientPinnedSHA256\s*=\s*"([0-9a-f]{64})"', text
    )
    version_match = re.search(
        r'TunnelClientPinnedVersion\s*=\s*"([^"]+)"', text
    )
    if not pin_match or not version_match:
        fail(f"gateway version source {version_go} does not declare the tunnel-client pin")
    pin = pin_match.group(1)
    version = version_match.group(1)
    if pin != TUNNEL_CLIENT_EXECUTABLE_SHA256:
        fail(
            f"source tunnel-client pin {pin} does not match the official "
            f"{TUNNEL_CLIENT_VERSION} executable digest {TUNNEL_CLIENT_EXECUTABLE_SHA256}"
        )
    if version != TUNNEL_CLIENT_VERSION:
        fail(
            f"source tunnel-client version {version!r} does not match the official "
            f"version {TUNNEL_CLIENT_VERSION!r}"
        )
    return pin, version


def download_archive(dest: Path) -> None:
    req = urllib.request.Request(
        TUNNEL_CLIENT_URL,
        headers={"User-Agent": "mpm-gateway-tunnel-client-fetch/1"},
    )
    try:
        with urllib.request.urlopen(req, timeout=120) as resp:
            status = getattr(resp, "status", 200)
            if status != 200:
                fail(f"official tunnel-client download returned HTTP {status}")
            total = 0
            with dest.open("wb") as fh:
                while True:
                    chunk = resp.read(1 << 20)
                    if not chunk:
                        break
                    total += len(chunk)
                    if total > MAX_ARCHIVE_BYTES:
                        fail(
                            f"official tunnel-client archive exceeds the "
                            f"{MAX_ARCHIVE_BYTES}-byte bound; refusing"
                        )
                    fh.write(chunk)
    except ImportError:
        fail("urllib is unavailable; install Python's standard library")
    except OSError as exc:
        fail(
            f"could not download the official tunnel-client archive from "
            f"{TUNNEL_CLIENT_URL}: {exc}; supply a verified local copy via "
            f"--archive PATH or set MPM_GATEWAY_TUNNEL_CLIENT_ARCHIVE"
        )


def extract_verified(
    archive_path: Path,
    out_path: Path,
    expected_archive_sha: str | None = None,
    expected_executable_sha: str | None = None,
) -> str:
    refusal = gateway_platform.platform_refusal()
    if refusal:
        fail(refusal)
    if expected_archive_sha is None:
        expected_archive_sha = TUNNEL_CLIENT_ARCHIVE_SHA256
    if expected_executable_sha is None:
        expected_executable_sha = TUNNEL_CLIENT_EXECUTABLE_SHA256
    read_regular(archive_path, "official tunnel-client archive")
    archive_sum = sha256_file(archive_path)
    if archive_sum != expected_archive_sha:
        fail(
            f"official tunnel-client archive {archive_path} has sha256 {archive_sum}, "
            f"expected {expected_archive_sha}; refusing"
        )
    try:
        with zipfile.ZipFile(archive_path) as zf:
            names = zf.namelist()
            matches = [n for n in names if n == TUNNEL_CLIENT_ARCHIVE_MEMBER]
            if len(matches) != 1:
                fail(
                    f"official tunnel-client archive must contain exactly one "
                    f"{TUNNEL_CLIENT_ARCHIVE_MEMBER!r} member"
                )
            info = zf.getinfo(TUNNEL_CLIENT_ARCHIVE_MEMBER)
            mode = (info.external_attr >> 16) & 0o170000
            if mode == stat.S_IFLNK:
                fail("official tunnel-client archive member is a symlink; refusing")
            if info.file_size > MAX_EXECUTABLE_BYTES:
                fail("official tunnel-client executable exceeds size bound; refusing")
            with zf.open(info, "r") as fh:
                data = fh.read(MAX_EXECUTABLE_BYTES + 1)
    except zipfile.BadZipFile as exc:
        fail(f"official tunnel-client archive is not a valid zip: {exc}")
    except OSError as exc:
        fail(f"official tunnel-client archive could not be read: {exc}")
    if len(data) > MAX_EXECUTABLE_BYTES:
        fail("official tunnel-client executable exceeds size bound; refusing")
    executable_sum = hashlib.sha256(data).hexdigest()
    if executable_sum != expected_executable_sha:
        fail(
            f"official tunnel-client executable has sha256 {executable_sum}, "
            f"expected {expected_executable_sha}; refusing"
        )
    atomic_write(out_path, data, 0o755)
    read_regular(out_path, "staged tunnel-client")
    if sha256_file(out_path) != executable_sum:
        fail("staged tunnel-client read-back digest mismatch")
    return executable_sum


def fetch_tunnel_client(
    out_path: Path,
    source_root: Path | None = None,
    archive: Path | None = None,
) -> str:
    refusal = gateway_platform.platform_refusal()
    if refusal:
        fail(refusal)
    if source_root is not None:
        verify_source_pin(source_root)
    if archive is not None:
        return extract_verified(archive, out_path)
    tmp_dir = Path(tempfile.mkdtemp(prefix="mpm-tunnel-client-fetch-"))
    try:
        downloaded = tmp_dir / "tunnel-client-v0.0.23-linux-amd64.zip"
        download_archive(downloaded)
        return extract_verified(downloaded, out_path)
    finally:
        for child in tmp_dir.iterdir():
            try:
                child.unlink()
            except OSError:
                pass
        try:
            tmp_dir.rmdir()
        except OSError:
            pass


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--out", required=True, help="destination executable path")
    ap.add_argument(
        "--source-root",
        default="",
        help="MPM checkout whose gateway tunnel-client pin must match the official artifact",
    )
    ap.add_argument(
        "--archive",
        default=os.environ.get("MPM_GATEWAY_TUNNEL_CLIENT_ARCHIVE", ""),
        help="explicit local copy of the exact official archive (offline path)",
    )
    args = ap.parse_args()
    refusal = gateway_platform.platform_refusal()
    if refusal:
        fail(refusal)
    out = Path(args.out)
    if out.exists() and (out.is_symlink() or not out.is_file()):
        fail(f"output {out} exists but is not a regular non-symlink file")
    source_root = Path(args.source_root).resolve() if args.source_root else None
    archive = Path(args.archive).resolve() if args.archive else None
    digest = fetch_tunnel_client(out, source_root, archive)
    print(
        f"fetch_gateway_tunnel_client: staged verified official tunnel-client "
        f"v{TUNNEL_CLIENT_VERSION} at {out} sha256:{digest}"
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
