#!/usr/bin/env python3
"""Tests for deterministic official tunnel-client acquisition.

The gateway keeps the external official OpenAI tunnel client as a versioned,
digest-pinned dependency. Acquisition must use the exact official release or
an explicitly supplied copy of that exact archive, verify archive and
executable digests, reject tampered/symlinked/malformed inputs, write only the
executable atomically, and never use credentials. These tests use a local
fixture HTTP server and disposable files only.
"""

import contextlib
import hashlib
import io
import http.server
import importlib.util
import os
import tempfile
import threading
import unittest
import zipfile
from unittest import mock
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parent.parent.parent
FETCH_PATH = REPO_ROOT / "scripts" / "fetch_gateway_tunnel_client.py"


def sha(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


def load_fetch_module():
    spec = importlib.util.spec_from_file_location("fetch_gateway_tunnel_client_testmod", FETCH_PATH)
    mod = importlib.util.module_from_spec(spec)
    assert spec.loader is not None
    spec.loader.exec_module(mod)
    return mod


def make_zip(path: Path, member: str, data: bytes, mode: int = 0o100755):
    with zipfile.ZipFile(path, "w", compression=zipfile.ZIP_DEFLATED) as zf:
        info = zipfile.ZipInfo(member)
        info.external_attr = mode << 16
        zf.writestr(info, data)


class FetchTunnelClientTest(unittest.TestCase):
    def setUp(self):
        self._tmp = Path(tempfile.mkdtemp(prefix="mpm-fetch-tunnel-"))
        self.addCleanup(self._cleanup)
        self.mod = load_fetch_module()
        self.exec_bytes = b"fixture official tunnel-client executable\n"
        self.archive = self._tmp / "official.zip"
        make_zip(self.archive, "tunnel-client", self.exec_bytes)
        self.archive_sha = sha(self.archive.read_bytes())
        self.exec_sha = sha(self.exec_bytes)
        self.source = self._tmp / "source with spaces"
        version_dir = self.source / "gateway" / "internal" / "version"
        version_dir.mkdir(parents=True)
        (version_dir / "version.go").write_text(
            "package version\n"
            f'const TunnelClientPinnedSHA256 = "{self.exec_sha}"\n'
            'const TunnelClientPinnedVersion = "0.0.23"\n'
        )

    def _cleanup(self):
        import shutil

        shutil.rmtree(self._tmp, ignore_errors=True)

    def test_extracts_verified_executable_atomically(self):
        out = self._tmp / "out dir" / "tunnel-client-official"
        digest = self.mod.extract_verified(
            self.archive, out, self.archive_sha, self.exec_sha
        )
        self.assertEqual(digest, self.exec_sha)
        self.assertEqual(out.read_bytes(), self.exec_bytes)
        self.assertTrue(out.stat().st_mode & 0o111)

    def test_tampered_archive_is_refused(self):
        bad = self._tmp / "bad.zip"
        make_zip(bad, "tunnel-client", self.exec_bytes + b"x")
        out = self._tmp / "out"
        err = io.StringIO()
        with self.assertRaises(SystemExit), contextlib.redirect_stderr(err):
            self.mod.extract_verified(bad, out, self.archive_sha, self.exec_sha)
        self.assertIn("archive", err.getvalue())
        self.assertFalse(out.exists())

    def test_tampered_executable_inside_valid_archive_is_refused(self):
        bad = self._tmp / "bad-exec.zip"
        make_zip(bad, "tunnel-client", b"substituted executable\n")
        out = self._tmp / "out"
        err = io.StringIO()
        with self.assertRaises(SystemExit), contextlib.redirect_stderr(err):
            self.mod.extract_verified(
                bad, out, sha(bad.read_bytes()), self.exec_sha
            )
        self.assertIn("executable", err.getvalue())
        self.assertFalse(out.exists())

    def test_symlink_member_is_refused(self):
        bad = self._tmp / "symlink.zip"
        make_zip(bad, "tunnel-client", self.exec_bytes, mode=0o120777)
        out = self._tmp / "out"
        err = io.StringIO()
        with self.assertRaises(SystemExit), contextlib.redirect_stderr(err):
            self.mod.extract_verified(
                bad, out, sha(bad.read_bytes()), self.exec_sha
            )
        self.assertIn("symlink", err.getvalue())
        self.assertFalse(out.exists())

    def test_missing_or_extra_member_is_refused(self):
        bad = self._tmp / "wrong-name.zip"
        make_zip(bad, "other", self.exec_bytes)
        out = self._tmp / "out"
        err = io.StringIO()
        with self.assertRaises(SystemExit), contextlib.redirect_stderr(err):
            self.mod.extract_verified(
                bad, out, sha(bad.read_bytes()), self.exec_sha
            )
        self.assertIn("member", err.getvalue())
        self.assertFalse(out.exists())

    def test_source_pin_must_match_official_constant(self):
        version = self.source / "gateway" / "internal" / "version" / "version.go"
        version.write_text(
            "package version\n"
            'const TunnelClientPinnedSHA256 = "' + ("0" * 64) + '"\n'
            'const TunnelClientPinnedVersion = "0.0.23"\n'
        )
        err = io.StringIO()
        with self.assertRaises(SystemExit), contextlib.redirect_stderr(err):
            self.mod.verify_source_pin(self.source)
        self.assertIn("does not match", err.getvalue())

    def test_deterministic_http_download_acquisition(self):
        serve_dir = self._tmp / "serve"
        serve_dir.mkdir()
        (serve_dir / "tunnel-client-v0.0.23-linux-amd64.zip").write_bytes(
            self.archive.read_bytes()
        )

        class Handler(http.server.SimpleHTTPRequestHandler):
            def __init__(self, *args, **kwargs):
                super().__init__(*args, directory=str(serve_dir), **kwargs)

            def log_message(self, *args):
                pass

        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        self.mod.TUNNEL_CLIENT_VERSION = "0.0.23"
        self.mod.TUNNEL_CLIENT_EXECUTABLE_SHA256 = self.exec_sha
        self.mod.TUNNEL_CLIENT_ARCHIVE_SHA256 = self.archive_sha
        self.mod.TUNNEL_CLIENT_URL = (
            f"http://127.0.0.1:{server.server_address[1]}/"
            "tunnel-client-v0.0.23-linux-amd64.zip"
        )
        out = self._tmp / "downloaded" / "tunnel-client-official"
        digest = self.mod.fetch_tunnel_client(out, self.source)
        self.assertEqual(digest, self.exec_sha)
        self.assertEqual(out.read_bytes(), self.exec_bytes)

    def test_download_of_tampered_http_body_is_refused(self):
        serve_dir = self._tmp / "serve-bad"
        serve_dir.mkdir()
        bad_zip = serve_dir / "tunnel-client-v0.0.23-linux-amd64.zip"
        make_zip(bad_zip, "tunnel-client", b"evil\n")

        class Handler(http.server.SimpleHTTPRequestHandler):
            def __init__(self, *args, **kwargs):
                super().__init__(*args, directory=str(serve_dir), **kwargs)

            def log_message(self, *args):
                pass

        server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        self.addCleanup(server.server_close)
        self.addCleanup(server.shutdown)
        self.mod.TUNNEL_CLIENT_VERSION = "0.0.23"
        self.mod.TUNNEL_CLIENT_EXECUTABLE_SHA256 = self.exec_sha
        self.mod.TUNNEL_CLIENT_ARCHIVE_SHA256 = self.archive_sha
        self.mod.TUNNEL_CLIENT_URL = (
            f"http://127.0.0.1:{server.server_address[1]}/"
            "tunnel-client-v0.0.23-linux-amd64.zip"
        )
        out = self._tmp / "downloaded-bad" / "tunnel-client-official"
        err = io.StringIO()
        with self.assertRaises(SystemExit), contextlib.redirect_stderr(err):
            self.mod.fetch_tunnel_client(out, self.source)
        self.assertIn("archive", err.getvalue())
        self.assertFalse(out.exists())

    def test_unsupported_os_refused_before_download_or_output(self):
        out = self._tmp / "unsupported-os-out"
        err = io.StringIO()
        calls = []
        self.mod.download_archive = lambda *a, **k: calls.append("download")
        with mock.patch("platform.system", return_value="Darwin"), \
             mock.patch("platform.machine", return_value="x86_64"):
            with self.assertRaises(SystemExit), contextlib.redirect_stderr(err):
                self.mod.fetch_tunnel_client(out, self.source)
        self.assertEqual(calls, [], "unsupported OS attempted a download")
        self.assertFalse(out.exists())
        self.assertIn("unsupported platform Darwin x86_64", err.getvalue())
        self.assertIn("Linux x86_64", err.getvalue())

    def test_unsupported_architecture_refuses_supplied_archive_path(self):
        out = self._tmp / "unsupported-arch-out"
        err = io.StringIO()
        with mock.patch("platform.system", return_value="Linux"), \
             mock.patch("platform.machine", return_value="aarch64"):
            with self.assertRaises(SystemExit), contextlib.redirect_stderr(err):
                self.mod.fetch_tunnel_client(base_out := out, self.source, archive=self.archive)
        self.assertFalse(base_out.exists())
        self.assertIn("unsupported platform Linux aarch64", err.getvalue())
        self.assertIn("Linux x86_64", err.getvalue())

    def test_supported_platform_accepted_under_platform_mock(self):
        self.mod.TUNNEL_CLIENT_VERSION = "0.0.23"
        self.mod.TUNNEL_CLIENT_EXECUTABLE_SHA256 = self.exec_sha
        self.mod.TUNNEL_CLIENT_ARCHIVE_SHA256 = self.archive_sha
        out = self._tmp / "supported-out" / "tunnel-client-official"
        with mock.patch("platform.system", return_value="Linux"), \
             mock.patch("platform.machine", return_value="x86_64"), \
             mock.patch.object(self.mod, "download_archive",
                               side_effect=AssertionError("unexpected download")), \
             mock.patch.object(self.mod, "extract_verified", return_value=self.exec_sha) as extract:
            digest = self.mod.fetch_tunnel_client(out, self.source, archive=self.archive)
        self.assertEqual(digest, self.exec_sha)
        extract.assert_called_once_with(self.archive, out)

    def test_explicit_archive_path_is_verified_without_network(self):
        self.mod.TUNNEL_CLIENT_VERSION = "0.0.23"
        self.mod.TUNNEL_CLIENT_EXECUTABLE_SHA256 = self.exec_sha
        self.mod.TUNNEL_CLIENT_ARCHIVE_SHA256 = self.archive_sha

        def unexpected_download(*_args, **_kwargs):
            raise AssertionError("explicit archive path must not touch the network")

        self.mod.download_archive = unexpected_download
        out = self._tmp / "from-archive" / "tunnel-client-official"
        digest = self.mod.fetch_tunnel_client(
            out, self.source, archive=self.archive
        )
        self.assertEqual(digest, self.exec_sha)
        self.assertEqual(out.read_bytes(), self.exec_bytes)


if __name__ == "__main__":
    unittest.main()
