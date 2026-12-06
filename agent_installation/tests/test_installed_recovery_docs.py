"""test_installed_recovery_docs.py — AR-001C F12 payload/pointer coverage."""
from __future__ import annotations

import json
import unittest
from pathlib import Path

REPO = Path(__file__).resolve().parents[2]
ADAPTER = REPO / "agent_installation" / "mpm-opencode"
PAYLOADS = REPO / "scripts" / "runtime_payloads.json"


class InstalledRecoveryDocs(unittest.TestCase):
    def test_payload_includes_the_referenced_readme(self):
        manifest = json.loads(PAYLOADS.read_text(encoding="utf-8"))
        files = next(p["files"] for p in manifest["payloads"] if p["adapter"] == "mpm-opencode")
        self.assertIn("README.md", files)
        self.assertTrue((ADAPTER / "README.md").is_file())

    def test_readme_contains_promised_recovery_information(self):
        text = (ADAPTER / "README.md").read_text(encoding="utf-8")
        for phrase in ("quit OpenCode fully", "registration", "lifecycle", "system-prompt"):
            self.assertIn(phrase.lower(), text.lower(), f"README missing {phrase!r}")

    def test_managed_reference_is_not_a_missing_document(self):
        snippet = (ADAPTER / "templates" / "AGENTS.md.snippet").read_text(encoding="utf-8")
        self.assertIn("documented in the\nplugin's README", snippet)
        self.assertFalse((ADAPTER / "README.md.missing").exists())


if __name__ == "__main__":
    unittest.main(verbosity=2)
