#!/usr/bin/env python3
"""Behavioral tests for default (non-bundle) installer gateway trusted assets.

The default source install promotes mpm-gateway beside the core binaries.
Its sandbox launcher, verified official tunnel-client dependency and release
digest manifest must be staged into the sibling $PREFIX/trusted directory by
phase_gateway_trusted, using the same staging helper as the versioned bundle
path. A failure must leave a previous trusted directory untouched.
"""

from __future__ import annotations

import hashlib
import json
import os
import re
import shutil
import subprocess
import tempfile
import textwrap
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parent.parent.parent
INSTALL_SH = REPO_ROOT / "install.sh"

STRIP_PATTERNS = (
    re.compile(r"^\s*readonly\s+SCRIPT_DIR\s*="),
    re.compile(r"^\s*readonly\s+PROJECT_ROOT\s*="),
    re.compile(r'^\s*main\s+"\$@"\s*$'),
)


def sha(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def strip_installer(text: str) -> str:
    return "\n".join(
        line for line in text.splitlines()
        if not any(p.match(line) for p in STRIP_PATTERNS)
    ) + "\n"


class DefaultInstallGatewayTrustedTest(unittest.TestCase):
    def setUp(self):
        self._tmp = Path(tempfile.mkdtemp(prefix="mpm-install-gw-trusted-"))
        self.addCleanup(self._cleanup)
        self.project = self._tmp / "project root with spaces"
        self.home = self._tmp / "home with spaces"
        self.prefix = self.home / ".mpm"
        self.build_dir = self.project / ".build" / "bin"
        self.tunnel = self._tmp / "verified tunnel client with spaces"
        self.tunnel_bytes = b"verified official tunnel client fixture bytes\n"
        self.tunnel.write_bytes(self.tunnel_bytes)
        self.tunnel.chmod(0o755)

        (self.project / "scripts" / "lib").mkdir(parents=True)
        shutil.copy(
            REPO_ROOT / "scripts" / "lib" / "binary_transaction.sh",
            self.project / "scripts" / "lib" / "binary_transaction.sh",
        )
        shutil.copy(
            REPO_ROOT / "scripts" / "stage_gateway_trusted_assets.py",
            self.project / "scripts" / "stage_gateway_trusted_assets.py",
        )
        shutil.copy(
            REPO_ROOT / "scripts" / "fetch_gateway_tunnel_client.py",
            self.project / "scripts" / "fetch_gateway_tunnel_client.py",
        )
        version_dir = self.project / "gateway" / "internal" / "version"
        version_dir.mkdir(parents=True)
        (version_dir / "version.go").write_text(
            "package version\n\n"
            f'const TunnelClientPinnedSHA256 = "{sha(self.tunnel_bytes)}"\n'
            'const TunnelClientPinnedVersion = "0.0.23"\n'
        )
        (self.project / "gateway" / "scripts").mkdir(parents=True)
        self.launcher_bytes = b"#!/usr/bin/env python3\nprint('launcher fixture')\n"
        (self.project / "gateway" / "scripts" / "launch-sandbox.py").write_bytes(
            self.launcher_bytes
        )

        self.build_dir.mkdir(parents=True)
        self.backend_bytes = b"same-release backend fixture bytes\n"
        (self.build_dir / "mpm-mcp").write_bytes(self.backend_bytes)
        (self.build_dir / "mpm-mcp").chmod(0o755)
        gw_doc = {
            "version": "0.1.0-dev",
            "commit": "a" * 40,
            "built_at": "2026-12-17T00:00:00Z",
            "build_class": "development",
            "pinned_backend_version": "0.1.0-dev+g" + "a" * 8,
            "pinned_backend_sha256": sha(self.backend_bytes),
            "pinned_tunnel_client_version": "0.0.23",
            "pinned_tunnel_client_sha256": sha(self.tunnel_bytes),
        }
        gw = self.build_dir / "mpm-gateway"
        gw.write_text(
            "#!/usr/bin/env python3\n"
            "import json, sys\n"
            f"DOC = {json.dumps(gw_doc)}\n"
            "if sys.argv[1:] != ['version', '--json']:\n"
            "    raise SystemExit(2)\n"
            "print(json.dumps(DOC))\n"
        )
        gw.chmod(0o755)
        for name in ("mpm", "mpm-scheduler", "mpm-critic", "mpm-telemetry"):
            p = self.build_dir / name
            p.write_text(f"#!/bin/sh\nexit 0\n")
            p.chmod(0o755)

        (self.project / "install.sh.lib").write_text(
            strip_installer(INSTALL_SH.read_text())
        )

    def _cleanup(self):
        shutil.rmtree(self._tmp, ignore_errors=True)

    def drive(self, phases: str, env_extra=None):
        driver = self.project / "_drive.sh"
        driver.write_text(
            textwrap.dedent(f"""\
                #!/usr/bin/env bash
                set -uo pipefail
                export PROJECT_ROOT="{self.project}"
                source "{self.project}/install.sh.lib"
                BUILD_DIR="{self.build_dir}"
                PREFIX="{self.prefix}"
                DATA_ROOT="{self.prefix}"
                SERVICE_DST=/dev/null
                export BUILD_DIR PREFIX DATA_ROOT SERVICE_DST
                {phases}
            """)
        )
        driver.chmod(0o755)
        env = dict(os.environ)
        env["HOME"] = str(self.home)
        env["MPM_GATEWAY_TUNNEL_CLIENT"] = str(self.tunnel)
        env.pop("MPM_GATEWAY_TUNNEL_CLIENT_ARCHIVE", None)
        if env_extra:
            env.update(env_extra)
        return subprocess.run(
            ["bash", str(driver)], capture_output=True, text=True, env=env, timeout=120
        )

    def test_default_phase_binaries_plus_gateway_trusted_stages_assets(self):
        r = self.drive("phase_binaries\nphase_gateway_trusted")
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertEqual(
            (self.prefix / "bin" / "mpm-gateway").read_bytes(),
            (self.build_dir / "mpm-gateway").read_bytes(),
        )
        trusted = self.prefix / "trusted"
        self.assertEqual(
            (trusted / "tunnel-client-official").read_bytes(), self.tunnel_bytes
        )
        self.assertTrue((trusted / "tunnel-client-official").stat().st_mode & 0o111)
        self.assertEqual(
            (trusted / "launch-sandbox.py").read_bytes(), self.launcher_bytes
        )
        self.assertFalse((trusted / "mpm-mcp").exists())
        manifest = json.loads((trusted / "gateway-release.json").read_text())
        self.assertEqual(manifest["version"], 1)
        self.assertEqual(
            manifest["gateway"]["sha256"],
            sha((self.build_dir / "mpm-gateway").read_bytes()),
        )
        self.assertEqual(manifest["backend"]["sha256"], sha(self.backend_bytes))
        self.assertEqual(
            manifest["tunnel_client"]["sha256"], sha(self.tunnel_bytes)
        )

    def test_failed_staging_preserves_previous_trusted_directory(self):
        trusted = self.prefix / "trusted"
        trusted.mkdir(parents=True)
        sentinel = trusted / "previous-sentinel"
        sentinel.write_text("prior trusted material\n")
        r = self.drive(
            "phase_gateway_trusted",
            env_extra={"MPM_GATEWAY_TUNNEL_CLIENT": str(self._tmp / "missing")},
        )
        self.assertNotEqual(r.returncode, 0)
        self.assertEqual(sentinel.read_text(), "prior trusted material\n")
        self.assertFalse((trusted / "gateway-release.json").exists())

    def test_normal_install_mode_calls_default_gateway_trusted_phase(self):
        text = INSTALL_SH.read_text()
        self.assertIn("phase_binaries\n        phase_gateway_trusted", text)


if __name__ == "__main__":
    unittest.main()
