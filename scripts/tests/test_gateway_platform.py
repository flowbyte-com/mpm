#!/usr/bin/env python3
"""Tests for the single Linux x86_64 platform policy.

The official OpenAI tunnel client is published for Linux x86_64 only. The
shared helper must accept Linux x86_64 and refuse other OS/architectures with
a clear, actionable error. Acquisition and staging tests also cover the
supplied-asset paths; this file pins the central decision function and its CLI.
"""

from __future__ import annotations

import contextlib
import importlib.util
import io
import unittest
from pathlib import Path
from unittest import mock

REPO_ROOT = Path(__file__).resolve().parent.parent.parent
HELPER = REPO_ROOT / "scripts" / "lib" / "gateway_platform.py"


def load_helper():
    spec = importlib.util.spec_from_file_location("gateway_platform_testmod", HELPER)
    mod = importlib.util.module_from_spec(spec)
    assert spec.loader is not None
    spec.loader.exec_module(mod)
    return mod


class GatewayPlatformTest(unittest.TestCase):
    def setUp(self):
        self.mod = load_helper()

    def test_supported_linux_x86_64_is_accepted(self):
        self.assertIsNone(self.mod.platform_refusal("Linux", "x86_64"))
        self.assertIsNone(self.mod.platform_refusal("Linux", "amd64"))

    def test_other_operating_systems_are_refused(self):
        for system in ("Darwin", "Windows", "FreeBSD"):
            with self.subTest(system=system):
                msg = self.mod.platform_refusal(system, "x86_64")
                self.assertIsNotNone(msg)
                self.assertIn(f"unsupported platform {system} x86_64", msg)
                self.assertIn("Linux x86_64", msg)
                self.assertIn("refusing before any download", msg)

    def test_other_architectures_are_refused(self):
        for machine in ("aarch64", "arm64", "i686", "riscv64"):
            with self.subTest(machine=machine):
                msg = self.mod.platform_refusal("Linux", machine)
                self.assertIsNotNone(msg)
                self.assertIn(f"unsupported platform Linux {machine}", msg)
                self.assertIn("Linux x86_64", msg)

    def test_cli_exit_status_reflects_platform(self):
        out = io.StringIO()
        err = io.StringIO()
        with mock.patch("platform.system", return_value="Linux"), \
             mock.patch("platform.machine", return_value="x86_64"), \
             contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            rc = self.mod.main()
        self.assertEqual(rc, 0, err.getvalue())
        self.assertIn("supported platform Linux x86_64", out.getvalue())

        out = io.StringIO()
        err = io.StringIO()
        with mock.patch("platform.system", return_value="Darwin"), \
             mock.patch("platform.machine", return_value="arm64"), \
             contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            rc = self.mod.main()
        self.assertEqual(rc, 1)
        self.assertIn("unsupported platform Darwin arm64", err.getvalue())
        self.assertIn("Linux x86_64", err.getvalue())


if __name__ == "__main__":
    unittest.main()
