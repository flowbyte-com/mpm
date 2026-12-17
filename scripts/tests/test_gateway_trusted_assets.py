#!/usr/bin/env python3
"""Tests for staging the approved gateway trusted assets.

The gateway module compiles pins for mpm-mcp and the official tunnel client.
Those bytes are external approved artifacts, so packaging copies them from an
explicit approved asset directory and verifies every byte against the compiled
pins. These tests pin success, missing-explicit-input refusal, wrong-digest
refusal and symlink refusal using disposable fixtures only.
"""

import hashlib
import os
import subprocess
import tempfile
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parent.parent.parent
STAGER = REPO_ROOT / "scripts" / "stage_gateway_trusted_assets.py"


class GatewayTrustedAssetsTest(unittest.TestCase):
    def setUp(self):
        self._tmp = Path(tempfile.mkdtemp(prefix="mpm-gateway-trusted-"))
        self.addCleanup(self._cleanup)
        self.source = self._tmp / "source root with spaces"
        self.bundle = self._tmp / "bundle"
        self.approved = self._tmp / "approved assets with spaces"
        self.source.mkdir()
        self.approved.mkdir()
        self.assets = {
            "mpm-mcp": b"approved mpm-mcp fixture bytes\n",
            "tunnel-client-official": b"approved tunnel client fixture bytes\n",
        }
        for name, data in self.assets.items():
            (self.approved / name).write_bytes(data)
            (self.approved / name).chmod(0o755)
        version_dir = self.source / "gateway" / "internal" / "version"
        version_dir.mkdir(parents=True)
        (version_dir / "version.go").write_text(
            "package version\n\n"
            f'const BackendPinnedSHA256 = "{hashlib.sha256(self.assets["mpm-mcp"]).hexdigest()}"\n'
            f'const TunnelClientPinnedSHA256 = "{hashlib.sha256(self.assets["tunnel-client-official"]).hexdigest()}"\n'
        )
        scripts = self.source / "gateway" / "scripts"
        scripts.mkdir(parents=True)
        (scripts / "launch-sandbox.py").write_text("#!/usr/bin/env python3\nprint('launcher')\n")

    def _cleanup(self):
        import shutil
        shutil.rmtree(self._tmp, ignore_errors=True)

    def run_stager(self, extra=None, env_extra=None):
        env = dict(os.environ)
        env["MPM_GATEWAY_APPROVED_ASSETS"] = str(self.approved)
        if env_extra is not None:
            env.update(env_extra)
        args = ["python3", str(STAGER), "--source-root", str(self.source), "--bundle", str(self.bundle)]
        if extra:
            args += extra
        return subprocess.run(args, capture_output=True, text=True, env=env, timeout=60)

    def test_stages_verified_assets_with_paths_containing_spaces(self):
        r = self.run_stager()
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        trusted = self.bundle / "trusted"
        for name in ("mpm-mcp", "tunnel-client-official"):
            p = trusted / name
            self.assertTrue(p.is_file(), f"missing staged {name}")
            self.assertEqual(p.read_bytes(), self.assets[name])
            self.assertTrue(p.stat().st_mode & 0o111, f"staged {name} not executable")
        launcher = trusted / "launch-sandbox.py"
        self.assertTrue(launcher.is_file())
        self.assertEqual(launcher.read_bytes(), (self.source / "gateway" / "scripts" / "launch-sandbox.py").read_bytes())
        self.assertTrue(launcher.stat().st_mode & 0o111)

    def test_explicit_flag_overrides_environment(self):
        r = self.run_stager(extra=["--approved-assets", str(self.approved)], env_extra={"MPM_GATEWAY_APPROVED_ASSETS": ""})
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_missing_explicit_approved_directory_fails_closed(self):
        r = self.run_stager(env_extra={"MPM_GATEWAY_APPROVED_ASSETS": ""})
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("MPM_GATEWAY_APPROVED_ASSETS", r.stderr)
        self.assertFalse((self.bundle / "trusted" / "mpm-mcp").exists())

    def test_substituted_backend_is_refused(self):
        (self.approved / "mpm-mcp").write_bytes(b"substituted backend bytes\n")
        r = self.run_stager()
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("refusing substitution", r.stderr)
        self.assertIn("mpm-mcp", r.stderr)

    def test_symlinked_tunnel_client_is_refused(self):
        target = self._tmp / "real-client"
        target.write_bytes(self.assets["tunnel-client-official"])
        (self.approved / "tunnel-client-official").unlink()
        (self.approved / "tunnel-client-official").symlink_to(target)
        r = self.run_stager()
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("symlink", r.stderr)

    def test_pin_source_without_compiled_pins_is_refused(self):
        (self.source / "gateway" / "internal" / "version" / "version.go").write_text("package version\n")
        r = self.run_stager()
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("does not declare", r.stderr)


if __name__ == "__main__":
    unittest.main()
