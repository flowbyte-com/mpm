#!/usr/bin/env python3
"""Behavioral tests for the default (non-bundle) source installation.

The default install stages and verifies the complete binaries plus the
gateway trusted assets (launcher, verified official tunnel client, release
manifest) before promotion, then commits them as one recoverable transaction
(phase_default_install). A missing tunnel client, staging failure, or a
promotion failure of either half leaves the prior pair unchanged or preserves
explicit recoverable rollback material.
"""

from __future__ import annotations

import hashlib
import json
import os
import re
import shutil
import stat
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

BINARIES = ("mpm", "mpm-scheduler", "mpm-critic", "mpm-mcp", "mpm-telemetry", "mpm-gateway")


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
            REPO_ROOT / "scripts" / "lib" / "gateway_platform.py",
            self.project / "scripts" / "lib" / "gateway_platform.py",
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
            p.write_bytes(f"NEW-{name}-build-binary-bytes\n".encode())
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

    def _seed_old_release(self):
        bindir = self.prefix / "bin"
        bindir.mkdir(parents=True)
        self.old_binaries = {}
        for name in BINARIES:
            p = bindir / name
            data = f"OLD-{name}-installed-bytes\n".encode()
            p.write_bytes(data)
            p.chmod(0o755)
            self.old_binaries[name] = data
        trusted = self.prefix / "trusted"
        trusted.mkdir()
        self.old_trusted = {
            "launch-sandbox.py": b"OLD launcher\n",
            "tunnel-client-official": b"OLD tunnel client\n",
            "gateway-release.json": b'{"old":true}\n',
        }
        for name, data in self.old_trusted.items():
            p = trusted / name
            p.write_bytes(data)
            p.chmod(0o755 if name != "gateway-release.json" else 0o644)

    def _assert_old_pair_unchanged(self, msg):
        for name, data in self.old_binaries.items():
            p = self.prefix / "bin" / name
            self.assertTrue(p.is_file(), f"{msg}: old binary {name} missing")
            self.assertEqual(p.read_bytes(), data, f"{msg}: old binary {name} changed")
        trusted = self.prefix / "trusted"
        for name, data in self.old_trusted.items():
            p = trusted / name
            self.assertTrue(p.is_file(), f"{msg}: old trusted/{name} missing")
            self.assertEqual(p.read_bytes(), data, f"{msg}: old trusted/{name} changed")

    def _assert_no_transaction_leftovers(self, msg):
        for pattern in (".mpm-stage.*", ".mpm-rollback.*"):
            self.assertEqual(
                sorted((self.prefix / "bin").glob(pattern)), [],
                f"{msg}: promotion staging/rollback leftovers under bin/",
            )
        for pattern in (".mpm-trusted-stage.*", ".mpm-trusted-previous.*"):
            self.assertEqual(
                sorted(self.prefix.glob(pattern)), [],
                f"{msg}: trusted staging/backup leftovers under prefix",
            )

    def _assert_new_pair(self, r):
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        for name in BINARIES:
            dst = self.prefix / "bin" / name
            self.assertEqual(
                dst.read_bytes(), (self.build_dir / name).read_bytes(),
                f"installed {name} differs from build output",
            )
            self.assertTrue(dst.stat().st_mode & stat.S_IXUSR)
        trusted = self.prefix / "trusted"
        self.assertEqual((trusted / "tunnel-client-official").read_bytes(), self.tunnel_bytes)
        self.assertTrue((trusted / "tunnel-client-official").stat().st_mode & 0o111)
        self.assertEqual((trusted / "launch-sandbox.py").read_bytes(), self.launcher_bytes)
        self.assertFalse((trusted / "mpm-mcp").exists())
        manifest = json.loads((trusted / "gateway-release.json").read_text())
        self.assertEqual(manifest["version"], 1)
        self.assertEqual(
            manifest["gateway"]["sha256"],
            sha((self.build_dir / "mpm-gateway").read_bytes()),
        )
        self.assertEqual(manifest["backend"]["sha256"], sha(self.backend_bytes))
        self.assertEqual(manifest["tunnel_client"]["sha256"], sha(self.tunnel_bytes))

    def test_default_phase_stages_and_promotes_fresh_install_as_one_unit(self):
        r = self.drive("phase_default_install")
        self._assert_new_pair(r)
        self._assert_no_transaction_leftovers("fresh install")

    def test_upgrade_replaces_both_halves_and_cleans_rollback_material(self):
        self._seed_old_release()
        r = self.drive("phase_default_install")
        self._assert_new_pair(r)
        # The old trusted directory was backed up inside the rollback dir and
        # removed with the committed transaction; no old sentinel survives.
        self.assertFalse(
            (self.prefix / "trusted" / "previous-sentinel").exists()
        )
        self._assert_no_transaction_leftovers("upgrade")

    def test_missing_tunnel_acquisition_leaves_old_pair_unchanged(self):
        self._seed_old_release()
        r = self.drive(
            "phase_default_install",
            env_extra={"MPM_GATEWAY_TUNNEL_CLIENT": str(self._tmp / "missing")},
        )
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("gateway trusted assets could not be staged", r.stderr)
        self._assert_old_pair_unchanged("missing tunnel acquisition")
        self._assert_no_transaction_leftovers("missing tunnel acquisition")

    def test_injected_binary_promotion_failures_restore_old_pair(self):
        for fail_after in (2, len(BINARIES)):
            with self.subTest(fail_after=fail_after):
                self._cleanup()
                self.setUp()
                self._seed_old_release()
                r = self.drive(
                    "phase_default_install",
                    env_extra={"MPM_INSTALL_TEST_FAIL_AFTER": str(fail_after)},
                )
                self.assertNotEqual(r.returncode, 0, r.stdout + r.stderr)
                self.assertIn("injected failure", r.stderr)
                self._assert_old_pair_unchanged(f"binary failure after {fail_after}")
                self._assert_no_transaction_leftovers(f"binary failure after {fail_after}")

    def test_injected_trusted_promotion_failure_restores_old_pair(self):
        self._seed_old_release()
        r = self.drive(
            "phase_default_install",
            env_extra={"MPM_INSTALL_TEST_FAIL_TRUSTED_PROMOTE": "1"},
        )
        self.assertNotEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn("injected failure before promoting gateway trusted assets", r.stderr)
        self._assert_old_pair_unchanged("trusted promotion failure")
        self._assert_no_transaction_leftovers("trusted promotion failure")

    def test_incomplete_trusted_rollback_preserves_recovery_material(self):
        self._seed_old_release()
        stub = self._tmp / "mv-stub"
        stub.mkdir()
        mv = stub / "mv"
        mv.write_text(textwrap.dedent("""\
            #!/usr/bin/env bash
            src=""
            for a in "$@"; do
              case "$a" in -*) continue;; esac
              if [ -z "$src" ]; then src="$a"; fi
            done
            case "$src" in
              */.mpm-rollback.*/trusted) exit 1 ;;
            esac
            exec /usr/bin/mv "$@"
        """))
        mv.chmod(0o755)
        r = self.drive(
            "phase_default_install",
            env_extra={
                "MPM_INSTALL_TEST_FAIL_TRUSTED_PROMOTE": "1",
                "PATH": f"{stub}:{os.environ['PATH']}",
            },
        )
        self.assertNotEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn("rollback was INCOMPLETE", r.stderr)
        self.assertIn("preserved", r.stderr)
        self.assertIn("recover manually", r.stderr)
        rollback_dirs = sorted((self.prefix / "bin").glob(".mpm-rollback.*"))
        self.assertEqual(len(rollback_dirs), 1, rollback_dirs)
        self.assertTrue((rollback_dirs[0] / "trusted").is_dir())
        self.assertEqual(
            (rollback_dirs[0] / "trusted" / "gateway-release.json").read_bytes(),
            self.old_trusted["gateway-release.json"],
        )

    def test_unsupported_platform_refuses_before_any_install_change(self):
        self._seed_old_release()
        helper = self.project / "scripts" / "lib" / "gateway_platform.py"
        helper.write_text(
            "#!/usr/bin/env python3\n"
            "import sys\n"
            "print('unsupported platform TestOS aarch64; supported platform is Linux x86_64', file=sys.stderr)\n"
            "raise SystemExit(1)\n"
        )
        r = self.drive("phase_default_install")
        self.assertNotEqual(r.returncode, 0)
        self.assertIn("unsupported platform", r.stderr)
        self.assertIn("Linux x86_64", r.stderr)
        self._assert_old_pair_unchanged("unsupported platform refusal")
        self._assert_no_transaction_leftovers("unsupported platform refusal")

    def test_normal_install_mode_calls_unified_default_phase(self):
        text = INSTALL_SH.read_text()
        self.assertIn("        phase_default_install\n", text)
        self.assertNotIn("phase_binaries\n        phase_gateway_trusted", text)
        self.assertIn("mpm_promote_release", text)


if __name__ == "__main__":
    unittest.main()
