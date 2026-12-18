#!/usr/bin/env python3
"""Tests for staging gateway trusted assets and the release digest manifest.

The gateway binary carries a same-release mpm-mcp backend pin compiled at
build time; its external tunnel-client dependency is versioned and pinned.
Staging verifies the candidate bin/mpm-mcp bytes against the gateway's
reported compiled pin, verifies the official tunnel client against the source
and compiled pins, copies the launcher, and writes
trusted/gateway-release.json. These tests pin success, paths with spaces,
missing/wrong-digest/symlink refusals and manifest contents with disposable
fixtures only; no network, operator install or credential is used.
"""

import contextlib
import hashlib
import importlib.util
import io
import json
import os
import sys
import subprocess
import tempfile
import unittest
from pathlib import Path
from unittest import mock

REPO_ROOT = Path(__file__).resolve().parent.parent.parent
STAGER = REPO_ROOT / "scripts" / "stage_gateway_trusted_assets.py"


def sha(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


class GatewayTrustedAssetsTest(unittest.TestCase):
    def setUp(self):
        self._tmp = Path(tempfile.mkdtemp(prefix="mpm-gateway-trusted-"))
        self.addCleanup(self._cleanup)
        self.source = self._tmp / "source root with spaces"
        self.bundle = self._tmp / "bundle with spaces"
        self.release_dir = self.bundle
        (self.bundle / "bin").mkdir(parents=True)
        self.backend_bytes = b"same-release mpm-mcp fixture bytes\n"
        self.tunnel_bytes = b"verified official tunnel client fixture bytes\n"
        self.gateway_bytes = b"gateway fixture bytes\n"
        self.backend = self.bundle / "bin" / "mpm-mcp"
        self.backend.write_bytes(self.backend_bytes)
        self.backend.chmod(0o755)
        self.gateway = self.bundle / "bin" / "mpm-gateway"
        self.gateway.write_bytes(self.gateway_bytes)
        self.gateway.chmod(0o755)

        self.tunnel = self._tmp / "verified tunnel client with spaces"
        self.tunnel.write_bytes(self.tunnel_bytes)
        self.tunnel.chmod(0o755)

        version_dir = self.source / "gateway" / "internal" / "version"
        version_dir.mkdir(parents=True)
        (version_dir / "version.go").write_text(
            "package version\n\n"
            f'const TunnelClientPinnedSHA256 = "{sha(self.tunnel_bytes)}"\n'
            'const TunnelClientPinnedVersion = "0.0.23"\n'
        )
        scripts = self.source / "gateway" / "scripts"
        scripts.mkdir(parents=True)
        self.launcher_bytes = b"#!/usr/bin/env python3\nprint('launcher')\n"
        (scripts / "launch-sandbox.py").write_bytes(self.launcher_bytes)

        self._write_gateway_version(
            backend_sha=sha(self.backend_bytes),
            tunnel_sha=sha(self.tunnel_bytes),
        )

    def _write_gateway_version(self, *, backend_sha: str, tunnel_sha: str):
        doc = {
            "version": "0.1.0-dev",
            "commit": "a" * 40,
            "built_at": "2026-12-17T00:00:00Z",
            "build_class": "release",
            "pinned_backend_version": "0.1.0-dev+g" + "a" * 8,
            "pinned_backend_sha256": backend_sha,
            "pinned_tunnel_client_version": "0.0.23",
            "pinned_tunnel_client_sha256": tunnel_sha,
        }
        self.gateway.write_text(
            "#!/usr/bin/env python3\n"
            "import json, sys\n"
            f"DOC = {json.dumps(doc)}\n"
            "if sys.argv[1:] != ['version', '--json']:\n"
            "    raise SystemExit(2)\n"
            "print(json.dumps(DOC))\n"
        )
        self.gateway.chmod(0o755)

    def _cleanup(self):
        import shutil

        shutil.rmtree(self._tmp, ignore_errors=True)

    def run_stager(self, extra=None, env_extra=None):
        env = dict(os.environ)
        for key in (
            "MPM_GATEWAY_TUNNEL_CLIENT",
            "MPM_GATEWAY_TUNNEL_CLIENT_ARCHIVE",
            "MPM_GATEWAY_APPROVED_ASSETS",
        ):
            env.pop(key, None)
        env["MPM_GATEWAY_TUNNEL_CLIENT"] = str(self.tunnel)
        if env_extra:
            for key, value in env_extra.items():
                if value is None:
                    env.pop(key, None)
                else:
                    env[key] = value
        args = [
            "python3",
            str(STAGER),
            "--source-root",
            str(self.source),
            "--bundle",
            str(self.bundle),
        ]
        if extra:
            args += extra
        return subprocess.run(args, capture_output=True, text=True, env=env, timeout=60)

    def test_stages_verified_assets_and_release_manifest_with_spaces(self):
        # A stale legacy trusted/mpm-mcp from an older layout must not remain.
        stale = self.bundle / "trusted" / "mpm-mcp"
        stale.parent.mkdir(parents=True)
        stale.write_bytes(b"stale old backend\n")
        r = self.run_stager(extra=["--tunnel-client", str(self.tunnel)])
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

        trusted = self.bundle / "trusted"
        tunnel = trusted / "tunnel-client-official"
        self.assertTrue(tunnel.is_file())
        self.assertEqual(tunnel.read_bytes(), self.tunnel_bytes)
        self.assertTrue(tunnel.stat().st_mode & 0o111)
        launcher = trusted / "launch-sandbox.py"
        self.assertEqual(launcher.read_bytes(), self.launcher_bytes)
        self.assertTrue(launcher.stat().st_mode & 0o111)
        self.assertFalse(stale.exists(), "stale trusted/mpm-mcp was not removed")

        manifest = json.loads((trusted / "gateway-release.json").read_text())
        self.assertEqual(manifest["version"], 1)
        self.assertEqual(manifest["gateway"]["path"], "bin/mpm-gateway")
        self.assertEqual(manifest["gateway"]["sha256"], sha(self.gateway.read_bytes()))
        self.assertEqual(manifest["gateway"]["commit"], "a" * 40)
        self.assertEqual(manifest["backend"]["path"], "bin/mpm-mcp")
        self.assertEqual(manifest["backend"]["sha256"], sha(self.backend_bytes))
        self.assertEqual(manifest["tunnel_client"]["sha256"], sha(self.tunnel_bytes))
        self.assertEqual(manifest["tunnel_client"]["path"], "trusted/tunnel-client-official")
        self.assertEqual(manifest["tunnel_client"]["version"], "0.0.23")
        self.assertEqual(manifest["launcher"]["sha256"], sha(self.launcher_bytes))
        self.assertEqual(manifest["launcher"]["path"], "trusted/launch-sandbox.py")

    def _load_stager(self):
        spec = importlib.util.spec_from_file_location(
            "stage_gateway_trusted_assets_testmod", STAGER
        )
        mod = importlib.util.module_from_spec(spec)
        assert spec.loader is not None
        spec.loader.exec_module(mod)
        return mod

    def test_unsupported_platform_refused_even_with_supplied_asset_path(self):
        mod = self._load_stager()
        trusted = self.bundle / "trusted"
        trusted.mkdir(parents=True)
        (trusted / "preexisting").write_text("prior material\n")
        err = io.StringIO()
        argv = [
            "stage_gateway_trusted_assets.py",
            "--source-root", str(self.source),
            "--bundle", str(self.bundle),
            "--tunnel-client", str(self.tunnel),
        ]
        with mock.patch("platform.system", return_value="Linux"), \
             mock.patch("platform.machine", return_value="aarch64"), \
             mock.patch.object(sys, "argv", argv), \
             contextlib.redirect_stderr(err):
            with self.assertRaises(SystemExit) as raised:
                mod.main()
        self.assertEqual(raised.exception.code, 1)
        self.assertIn("unsupported platform Linux aarch64", err.getvalue())
        self.assertIn("Linux x86_64", err.getvalue())
        self.assertEqual((trusted / "preexisting").read_text(), "prior material\n")
        self.assertFalse((trusted / "gateway-release.json").exists())

    def test_unsupported_os_refused_with_supplied_asset_path(self):
        mod = self._load_stager()
        err = io.StringIO()
        argv = [
            "stage_gateway_trusted_assets.py",
            "--source-root", str(self.source),
            "--bundle", str(self.bundle),
            "--tunnel-client", str(self.tunnel),
        ]
        with mock.patch("platform.system", return_value="Darwin"), \
             mock.patch("platform.machine", return_value="x86_64"), \
             mock.patch.object(sys, "argv", argv), \
             contextlib.redirect_stderr(err):
            with self.assertRaises(SystemExit) as raised:
                mod.main()
        self.assertEqual(raised.exception.code, 1)
        self.assertIn("unsupported platform Darwin x86_64", err.getvalue())
        self.assertFalse((self.bundle / "trusted").exists())

    def test_explicit_flag_overrides_environment(self):
        r = self.run_stager(
            extra=["--tunnel-client", str(self.tunnel)],
            env_extra={
                "MPM_GATEWAY_TUNNEL_CLIENT": "",
                "MPM_GATEWAY_TUNNEL_CLIENT_ARCHIVE": str(self._tmp / "env-archive.zip"),
            },
        )
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)

    def test_missing_tunnel_client_fails_closed(self):
        r = self.run_stager(extra=["--tunnel-client", str(self._tmp / "missing")])
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("tunnel client", r.stderr)
        self.assertIn("is missing", r.stderr)
        self.assertFalse((self.bundle / "trusted" / "tunnel-client-official").exists())

    def test_substituted_backend_is_refused(self):
        self.backend.write_bytes(b"substituted backend bytes\n")
        r = self.run_stager()
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("refusing substitution", r.stderr)
        self.assertIn("backend", r.stderr)
        self.assertFalse((self.bundle / "trusted" / "gateway-release.json").exists())

    def test_substituted_tunnel_client_is_refused(self):
        self.tunnel.write_bytes(b"substituted tunnel client bytes\n")
        r = self.run_stager()
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("expected compiled pin", r.stderr)
        self.assertIn("tunnel client", r.stderr)

    def test_symlinked_tunnel_client_is_refused(self):
        target = self._tmp / "real-client"
        target.write_bytes(self.tunnel_bytes)
        self.tunnel.unlink()
        self.tunnel.symlink_to(target)
        r = self.run_stager()
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("symlink", r.stderr)

    def test_symlinked_bundle_trusted_destination_is_refused(self):
        real = self._tmp / "real trusted"
        real.mkdir()
        (self.bundle / "trusted").symlink_to(real)
        r = self.run_stager()
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("symlink", r.stderr)

    def test_pin_mismatch_between_gateway_and_source_tunnel_pin_is_refused(self):
        self._write_gateway_version(
            backend_sha=sha(self.backend_bytes), tunnel_sha="0" * 64
        )
        r = self.run_stager()
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("compiled tunnel-client pin", r.stderr)

    def test_archive_input_is_mutually_exclusive_with_executable_input(self):
        r = self.run_stager(
            extra=["--tunnel-client", str(self.tunnel), "--tunnel-client-archive", str(self._tmp / "x.zip")]
        )
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("mutually exclusive", r.stderr)

    def test_source_without_compiled_tunnel_pin_is_refused(self):
        (self.source / "gateway" / "internal" / "version" / "version.go").write_text(
            "package version\n"
        )
        r = self.run_stager()
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("does not declare the tunnel-client pin", r.stderr)


if __name__ == "__main__":
    unittest.main()
