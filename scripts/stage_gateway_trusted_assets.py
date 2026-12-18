#!/usr/bin/env python3
"""Stage the gateway supporting assets and the release-generated manifest.

The mpm gateway executable is built from the imported nested module together
with the same-release mpm-mcp backend; the build stamps mpm-mcp's exact digest
into the gateway as its compiled backend pin. This helper verifies that
compiled pin against the candidate `bin/mpm-mcp` bytes, verifies the official
external tunnel-client dependency against the compiled pin and source pin,
copies the sandbox launcher from `gateway/scripts/launch-sandbox.py`, and writes
`trusted/gateway-release.json` describing the exact digests.

The external tunnel client may be supplied explicitly with --tunnel-client or
MPM_GATEWAY_TUNNEL_CLIENT, or via an exact verified official archive with
--tunnel-client-archive or MPM_GATEWAY_TUNNEL_CLIENT_ARCHIVE. With neither, the
helper deterministically fetches and verifies the official versioned release
through `fetch_gateway_tunnel_client.py`. Missing, substituted, symlinked or
malformed inputs fail closed. No credentials are used.

The manifest is derived release provenance, not an independent approval
authority: the gateway binary's compiled pins and the operator's explicit
adoption remain the trust path.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import os
import re
import stat
import subprocess
import sys
import tempfile
from pathlib import Path

_SCRIPT_DIR = Path(__file__).resolve().parent
_LIB_DIR = _SCRIPT_DIR / "lib"
if str(_LIB_DIR) not in sys.path:
    sys.path.insert(0, str(_LIB_DIR))
import gateway_platform  # noqa: E402

TUNNEL_PIN_PATTERN = re.compile(
    r'TunnelClientPinnedSHA256\s*=\s*"([0-9a-f]{64})"'
)
TUNNEL_VERSION_PATTERN = re.compile(
    r'TunnelClientPinnedVersion\s*=\s*"([^"]+)"'
)
MANIFEST_NAME = "gateway-release.json"


def fail(msg: str) -> "NoReturn":
    print(f"stage_gateway_trusted_assets: {msg}", file=sys.stderr)
    raise SystemExit(1)


def sha256_bytes(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def sha256_file(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as fh:
        for chunk in iter(lambda: fh.read(1 << 20), b""):
            h.update(chunk)
    return h.hexdigest()


def read_regular(path: Path, label: str) -> bytes:
    try:
        st = os.lstat(path)
    except OSError as exc:
        fail(f"{label} {path} is missing: {exc}")
    if stat.S_ISLNK(st.st_mode):
        fail(f"{label} {path} is a symlink; refusing")
    if not stat.S_ISREG(st.st_mode):
        fail(f"{label} {path} is not a regular file")
    try:
        return path.read_bytes()
    except OSError as exc:
        fail(f"{label} {path} is unreadable: {exc}")


def read_executable(path: Path, label: str) -> bytes:
    data = read_regular(path, label)
    st = os.lstat(path)
    if st.st_mode & 0o111 == 0:
        fail(f"{label} {path} is not executable")
    if not data:
        fail(f"{label} {path} is empty")
    return data


def atomic_write(path: Path, data: bytes, mode: int) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp = tempfile.mkstemp(prefix=".gateway-trusted-", dir=str(path.parent))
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


def parse_source_pins(source_root: Path) -> tuple[str, str]:
    version_go = source_root / "gateway" / "internal" / "version" / "version.go"
    text = read_regular(version_go, "gateway version source").decode(
        "utf-8", "strict"
    )
    pin_match = TUNNEL_PIN_PATTERN.search(text)
    version_match = TUNNEL_VERSION_PATTERN.search(text)
    if not pin_match:
        fail(f"gateway version source {version_go} does not declare the tunnel-client pin")
    if not version_match:
        fail(f"gateway version source {version_go} does not declare the tunnel-client version")
    return pin_match.group(1), version_match.group(1)


def gateway_version_doc(gateway_binary: Path) -> dict:
    try:
        proc = subprocess.run(
            [str(gateway_binary), "version", "--json"],
            capture_output=True,
            text=True,
            timeout=30,
        )
    except OSError as exc:
        fail(f"gateway binary {gateway_binary} could not be executed: {exc}")
    if proc.returncode != 0:
        fail(
            f"gateway binary {gateway_binary} version --json exited "
            f"{proc.returncode}: {proc.stderr.strip()}"
        )
    try:
        doc = json.loads(proc.stdout)
    except Exception as exc:
        fail(f"gateway binary {gateway_binary} returned invalid version JSON: {exc}")
    if not isinstance(doc, dict):
        fail("gateway version JSON is not an object")
    for key in (
        "version",
        "commit",
        "pinned_backend_version",
        "pinned_backend_sha256",
        "pinned_tunnel_client_version",
        "pinned_tunnel_client_sha256",
    ):
        value = doc.get(key)
        if not isinstance(value, str) or not value.strip():
            fail(f"gateway version JSON does not report {key}")
    for key in ("pinned_backend_sha256", "pinned_tunnel_client_sha256"):
        if not re.fullmatch(r"[0-9a-f]{64}", doc[key]):
            fail(f"gateway version JSON has an invalid {key}")
    return doc


def acquire_tunnel_client(
    source_root: Path,
    explicit_path: str,
    archive_path: str,
) -> tuple[bytes, str]:
    if explicit_path and archive_path:
        fail(
            "--tunnel-client / MPM_GATEWAY_TUNNEL_CLIENT and "
            "--tunnel-client-archive / MPM_GATEWAY_TUNNEL_CLIENT_ARCHIVE are "
            "mutually exclusive"
        )
    if explicit_path:
        path = Path(explicit_path)
        if path.is_symlink():
            fail(f"tunnel client {path} is a symlink; refusing")
        data = read_executable(path, "tunnel client")
        return data, str(path)
    if archive_path:
        path = Path(archive_path)
        if path.is_symlink():
            fail(f"tunnel-client archive {path} is a symlink; refusing")
        return _fetch_from_archive(source_root, path)
    return _fetch_official(source_root)


def _load_fetch_module():
    scripts_dir = str(Path(__file__).resolve().parent)
    if scripts_dir not in sys.path:
        sys.path.insert(0, scripts_dir)
    try:
        import fetch_gateway_tunnel_client as fetch_mod
    except ImportError as exc:
        fail(
            f"official tunnel-client acquisition helper is unavailable "
            f"({exc}); supply --tunnel-client PATH or set MPM_GATEWAY_TUNNEL_CLIENT"
        )
    return fetch_mod


def _fetch_from_archive(source_root: Path, archive: Path) -> tuple[bytes, str]:
    mod = _load_fetch_module()
    tmp_dir = Path(tempfile.mkdtemp(prefix="mpm-stage-tunnel-"))
    out = tmp_dir / "tunnel-client-official"
    try:
        mod.fetch_tunnel_client(out, source_root=source_root, archive=archive)
        return read_executable(out, "staged tunnel client"), str(archive)
    finally:
        try:
            out.unlink()
        except OSError:
            pass
        try:
            tmp_dir.rmdir()
        except OSError:
            pass


def _fetch_official(source_root: Path) -> tuple[bytes, str]:
    mod = _load_fetch_module()
    tmp_dir = Path(tempfile.mkdtemp(prefix="mpm-stage-tunnel-"))
    out = tmp_dir / "tunnel-client-official"
    try:
        mod.fetch_tunnel_client(out, source_root=source_root)
        return read_executable(out, "fetched tunnel client"), mod.TUNNEL_CLIENT_URL
    finally:
        try:
            out.unlink()
        except OSError:
            pass
        try:
            tmp_dir.rmdir()
        except OSError:
            pass


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument(
        "--source-root",
        default=str(Path(__file__).resolve().parent.parent),
    )
    ap.add_argument("--bundle", required=True)
    ap.add_argument("--gateway-binary", default="")
    ap.add_argument("--backend-binary", default="")
    ap.add_argument("--trusted-dir", default="")
    ap.add_argument(
        "--tunnel-client",
        default=None,
        help="explicit verified official tunnel-client executable (or set MPM_GATEWAY_TUNNEL_CLIENT)",
    )
    ap.add_argument(
        "--tunnel-client-archive",
        default=None,
        help="explicit verified official v0.0.23 archive zip (or set MPM_GATEWAY_TUNNEL_CLIENT_ARCHIVE)",
    )
    args = ap.parse_args()
    refusal = gateway_platform.platform_refusal()
    if refusal:
        fail(refusal)
    explicit_client = args.tunnel_client
    explicit_archive = args.tunnel_client_archive
    if explicit_client is not None and explicit_archive is not None:
        fail("--tunnel-client and --tunnel-client-archive are mutually exclusive")
    if explicit_client is not None:
        tunnel_client_arg = explicit_client.strip()
        tunnel_archive_arg = ""
    elif explicit_archive is not None:
        tunnel_client_arg = ""
        tunnel_archive_arg = explicit_archive.strip()
    else:
        tunnel_client_arg = os.environ.get("MPM_GATEWAY_TUNNEL_CLIENT", "").strip()
        tunnel_archive_arg = os.environ.get("MPM_GATEWAY_TUNNEL_CLIENT_ARCHIVE", "").strip()

    source_root = Path(args.source_root).resolve()
    bundle = Path(args.bundle)
    if bundle.is_symlink() or (bundle.exists() and not bundle.is_dir()):
        fail(f"bundle destination {bundle} is not a regular directory")
    bundle.mkdir(parents=True, exist_ok=True)

    gateway_binary = (
        Path(args.gateway_binary)
        if args.gateway_binary
        else bundle / "bin" / "mpm-gateway"
    )
    backend_binary = (
        Path(args.backend_binary)
        if args.backend_binary
        else bundle / "bin" / "mpm-mcp"
    )
    trusted_dir = (
        Path(args.trusted_dir) if args.trusted_dir else bundle / "trusted"
    )
    if trusted_dir.is_symlink():
        fail(f"bundle trusted destination {trusted_dir} is a symlink; refusing")
    if trusted_dir.exists() and not trusted_dir.is_dir():
        fail(f"bundle trusted destination {trusted_dir} is not a directory")

    source_tunnel_pin, source_tunnel_version = parse_source_pins(source_root)

    gateway_data = read_executable(gateway_binary, "gateway binary")
    gateway_sha = sha256_bytes(gateway_data)
    gateway_doc = gateway_version_doc(gateway_binary)
    if (
        gateway_doc["pinned_tunnel_client_sha256"] != source_tunnel_pin
        or gateway_doc["pinned_tunnel_client_version"] != source_tunnel_version
    ):
        fail(
            "gateway binary's compiled tunnel-client pin does not match the "
            "source pin; refusing a mixed build"
        )

    backend_data = read_executable(backend_binary, "same-release backend binary")
    backend_sha = sha256_bytes(backend_data)
    if backend_sha != gateway_doc["pinned_backend_sha256"]:
        fail(
            f"same-release backend {backend_binary} has sha256 {backend_sha}, "
            f"but the gateway binary compiled backend pin is "
            f"{gateway_doc['pinned_backend_sha256']}; refusing substitution"
        )

    tunnel_data, tunnel_source = acquire_tunnel_client(
        source_root, tunnel_client_arg, tunnel_archive_arg
    )
    tunnel_sha = sha256_bytes(tunnel_data)
    if tunnel_sha != source_tunnel_pin:
        fail(
            f"tunnel client from {tunnel_source} has sha256 {tunnel_sha}, "
            f"expected compiled pin {source_tunnel_pin}; refusing substitution"
        )
    if tunnel_sha != gateway_doc["pinned_tunnel_client_sha256"]:
        fail(
            "tunnel client digest does not match the gateway binary's "
            "compiled tunnel-client pin; refusing a mixed build"
        )

    launcher_src = source_root / "gateway" / "scripts" / "launch-sandbox.py"
    launcher_data = read_regular(launcher_src, "trusted launcher source")
    launcher_sha = sha256_bytes(launcher_data)

    manifest = {
        "version": 1,
        "gateway": {
            "path": "bin/mpm-gateway",
            "sha256": gateway_sha,
            "version": gateway_doc["version"],
            "commit": gateway_doc["commit"],
        },
        "backend": {
            "path": "bin/mpm-mcp",
            "sha256": backend_sha,
            "version": gateway_doc["pinned_backend_version"],
        },
        "tunnel_client": {
            "path": "trusted/tunnel-client-official",
            "sha256": tunnel_sha,
            "version": source_tunnel_version,
        },
        "launcher": {
            "path": "trusted/launch-sandbox.py",
            "sha256": launcher_sha,
        },
    }
    manifest_bytes = (
        json.dumps(manifest, indent=2, sort_keys=True) + "\n"
    ).encode("utf-8")

    trusted_dir.mkdir(parents=True, exist_ok=True)
    stale_backend = trusted_dir / "mpm-mcp"
    if os.path.lexists(stale_backend):
        if stale_backend.is_dir() and not stale_backend.is_symlink():
            fail(f"stale {stale_backend} is a directory; refusing")
        stale_backend.unlink()

    atomic_write(
        trusted_dir / "tunnel-client-official", tunnel_data, 0o755
    )
    atomic_write(trusted_dir / "launch-sandbox.py", launcher_data, 0o755)
    atomic_write(trusted_dir / MANIFEST_NAME, manifest_bytes, 0o644)

    for name, want in (
        ("tunnel-client-official", tunnel_sha),
        ("launch-sandbox.py", launcher_sha),
    ):
        got = sha256_file(trusted_dir / name)
        if got != want:
            fail(f"staged trusted/{name} read-back digest mismatch")
    if sha256_file(trusted_dir / MANIFEST_NAME) != sha256_bytes(manifest_bytes):
        fail("staged trusted/gateway-release.json read-back digest mismatch")

    print(
        "stage_gateway_trusted_assets: staged "
        f"trusted/tunnel-client-official (sha256:{tunnel_sha}), "
        "trusted/launch-sandbox.py, trusted/gateway-release.json; "
        f"backend bin/mpm-mcp sha256:{backend_sha} "
        f"version:{gateway_doc['pinned_backend_version']}"
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
