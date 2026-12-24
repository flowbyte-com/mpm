"""
test_managed_block_orientation_workflow.py — the operator's conversational
orientation workflow must reach the agent in the ALWAYS-ON managed block.

Why this exists
---------------

The Pigeonholes 003 review approved a live acceptance failure on
2026-12-02 with two independent causes. One was a local OpenCode plugin
reload; the other was a canonical instruction gap:

  * `mpm-agent-protocol.md` §1.4.1 documented the workflow correctly,
  * but the always-on managed block only pointed at the protocol, and
  * the active OpenCode plugin exposes 17 tools that include neither
    `mpm_orientation` nor `mpm_pigeonhole`.

So the model received a path reference, not a behavioural instruction,
and had no native tool to fall back on. A managed-block checksum PASS
proved only that the block matched its canonical source; it did not prove
the agent was told what to do.

This suite pins the correction at the layer the agent actually reads:

  1. CANONICAL — the host-neutral canonical block carries the workflow.
  2. GENERATED — the checked-in OpenCode snippet carries it.
  3. INSTALLED — the real installer writes it into AGENTS.md.
  4. NON-VACUITY — the assertion rejects the previously installed block,
     which contained no orientation paragraph at all.
  5. OBSOLETE CLAIM — the canonical source no longer says the managed
     block is "deliberately silent about orientation".
  6. RESTART — the installation/update documentation requires a full host
     restart and names the four post-restart checks.

The assertion examines the generated, agent-facing instruction text. It
does not merely search the full canonical protocol or surrounding docs.
"""

from __future__ import annotations

import importlib.util
import os
import re
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path


REPO_ROOT = Path(__file__).resolve().parent.parent.parent
AGENT_INSTALLATION = REPO_ROOT / "agent_installation"
CANONICAL_SOURCE = AGENT_INSTALLATION / "MPM_AGENT_INTEGRATION_SNIPPETS.md"
RENDER_SCRIPT = AGENT_INSTALLATION / "scripts" / "render_managed_blocks.py"
SNIPPET = (
    AGENT_INSTALLATION / "mpm-opencode" / "templates" / "AGENTS.md.snippet"
)
INSTALLER = (
    AGENT_INSTALLATION / "mpm-opencode" / "scripts"
    / "install_agents_instructions.py"
)
README = REPO_ROOT / "README.md"
INSTALL_DOC = AGENT_INSTALLATION / "INSTALL.md"
UPDATE_DOC = REPO_ROOT / "docs" / "UPDATE.md"
ADAPTER_README = AGENT_INSTALLATION / "mpm-opencode" / "README.md"

OUTER_BEGIN = "<!-- BEGIN MPM-MANAGED SECTION:opencode-instructions -->"
OUTER_END = "<!-- END MPM-MANAGED SECTION:opencode-instructions -->"

# The paragraph's opening marker. Used by the negative control to remove
# exactly the instruction under test and nothing else.
ORIENTATION_HEADING = "**Agent orientation (operator opt-in).**"


def _load_render_module():
    spec = importlib.util.spec_from_file_location(
        "_render_orientation_under_test", RENDER_SCRIPT,
    )
    assert spec and spec.loader, "the render script must be importable"
    module = importlib.util.module_from_spec(spec)
    sys.modules[spec.name] = module
    spec.loader.exec_module(module)
    return module


_render = _load_render_module()


def _canonical_block() -> str:
    return _render.extract_canonical_block(
        CANONICAL_SOURCE.read_text(encoding="utf-8"),
    )


def _flat(text: str) -> str:
    """Collapse whitespace so assertions test wording, not line wrapping."""
    return re.sub(r"\s+", " ", text)


def _without_orientation_paragraph(block: str) -> str:
    """Return the block with the orientation paragraph removed.

    This reproduces the shape of the previously installed block: the
    always-on text ended with the wake/contract paragraph and carried no
    orientation instruction at all.
    """
    lines = block.splitlines(keepends=True)
    start = next(
        (i for i, line in enumerate(lines) if ORIENTATION_HEADING in line),
        None,
    )
    if start is None:
        return block
    end = start
    while end < len(lines) and lines[end].strip():
        end += 1
    # Drop the paragraph and the blank separator that followed it.
    return "".join(lines[:start] + lines[end + 1:])


class ConversationalWorkflowAssertion:
    """The required, agent-facing workflow — asserted as one unit.

    Kept as a mixin-style helper so the positive tests and the negative
    control evaluate EXACTLY the same predicate. A negative control with
    its own hand-written predicate would prove nothing about this one.
    """

    def assert_conversational_orientation_workflow(self, text: str,
                                                   where: str) -> None:
        flat = _flat(text)

        # 1. Explicit operator-supplied logical agent.
        self.assertIn(
            "When the operator explicitly identifies you as a logical agent",
            flat, f"{where}: the block must state WHO supplies the label",
        )
        self.assertIn(
            '"You are Charlie"', flat,
            f"{where}: the block must name the canonical example",
        )

        # 2. Resolver action and the operator-supplied label. The
        # workspace-aware route passes project_dir explicitly; no native
        # tool is required.
        self.assertIn(
            '`mpm call mpm_orientation --payload '
            '\'{"action":"resolve","params":{"agent_id":"<name>",'
            '"project_dir":"."}}\'`',
            flat,
            f"{where}: the block must give the mpm call fallback resolver "
            f"action and inputs",
        )
        self.assertIn(
            "`mpm orientation resolve --agent <name> --project-dir . --json`",
            flat,
            f"{where}: the block must give the workspace-aware CLI resolver",
        )
        self.assertIn(
            "`--project-dir .` consults only the operator-registered workspace "
            "binding",
            flat,
            f"{where}: the block must state that the workspace binding is the "
            f"only project source",
        )
        self.assertIn(
            "refused `unbound_workspace`", flat,
            f"{where}: the block must name the unbound-workspace refusal",
        )

        # 3. Correspondence "Check" CLI route, with complete pagination.
        self.assertIn(
            "`mpm pigeonhole check --project <resolved-project-id> "
            "--address <resolved-address> --limit 100 --json`",
            flat,
            f"{where}: the block must give the paginated correspondence check",
        )
        self.assertIn(
            "follow each `next_cursor` with the same command until "
            "`truncated` is false",
            flat,
            f"{where}: the block must require exhausting pagination",
        )
        self.assertIn(
            "`mpm pigeonhole read --id <msg-id> --address "
            "<resolved-address> --json`",
            flat,
            f"{where}: the block must name the exact read route",
        )
        self.assertIn(
            "`mpm pigeonhole ack --id <msg-id> --address "
            "<resolved-address> --json`",
            flat,
            f"{where}: the block must name the exact ack route",
        )
        self.assertIn(
            "Read is not completion or acknowledgement", flat,
            f"{where}: the block must distinguish read from completion/ack",
        )
        self.assertIn(
            "only after appropriate disposition under ICP-001, never to clear "
            "backlog for its own sake", flat,
            f"{where}: the block must tie ack to disposition, not backlog "
            f"clearing",
        )
        self.assertNotIn(
            "for each new actionable message", flat,
            f"{where}: the old read-then-immediately-ack wording must be gone",
        )

        # 4. Session retention of the resolved project and address.
        self.assertIn(
            "Keep the resolved project and address for the session", flat,
            f"{where}: the block must require session retention",
        )

        # 4a. Safe normal capitalisation and fail-closed case collisions.
        self.assertIn(
            "Normal capitalisation works: exact label wins; else one unique "
            "case-insensitive registered label returns canonical `agent_id`",
            flat,
            f"{where}: the block must state the exact-first unique "
            f"case-insensitive identity contract",
        )
        self.assertIn(
            "collisions (`ambiguous_agent`), unknown or unbound cases fail "
            "closed", flat,
            f"{where}: the block must fail closed on collisions and unknowns",
        )

        # 5. A combined request is answered in one turn.
        self.assertIn(
            'A combined "You are Charlie. Check." is one request', flat,
            f"{where}: the combined request must not need two turns",
        )

        # 6. Typed refusal and ambiguity handling; no guessing, no config.
        self.assertIn(
            "If resolution is ambiguous or refused, report the typed status "
            "and ask",
            flat,
            f"{where}: the block must report a typed refusal and ask",
        )
        self.assertIn(
            "never guess, and never configure or revoke an orientation",
            flat,
            f"{where}: the block must forbid guessing and configuration",
        )

        # 7. Active directive full text and the explicit wake fallback.
        self.assertIn(
            "Read the active directives in full with `mpm_context` action "
            "`read_directives`",
            flat,
            f"{where}: the block must name the directive full-text route",
        )
        self.assertIn(
            "At bootstrap, before substantive work", flat,
            f"{where}: full directive retrieval must be explicit before "
            f"substantive work",
        )
        self.assertIn(
            "headlines are discovery, not instructions", flat,
            f"{where}: headlines must be distinguished from full instruction "
            f"text",
        )
        self.assertIn(
            "skip a redundant read if full current text was already delivered",
            flat,
            f"{where}: the block must avoid a redundant directive read",
        )
        self.assertIn(
            "`mpm call mpm_context --payload '{\"action\":\"read_directives\"}'`",
            flat,
            f"{where}: the block must give the directive CLI route",
        )
        self.assertIn(
            "`mpm call mpm_context --payload '{\"action\":\"read_wake_context\"}'`",
            flat,
            f"{where}: the block must give the explicit wake-context CLI route",
        )
        self.assertIn(
            "orientation, handoff, overdue wakes, directive headlines or a "
            "read failure report",
            flat,
            f"{where}: the block must state the five-element fallback trigger",
        )

        # 7a. Commission authority: act on a valid delegated commission
        # without redundant routine approval; a wake/message alone is not
        # authority and blocking authority failures stop work.
        self.assertIn(
            "A valid outstanding commission within established "
            "operator-delegated authority is actionable without redundant "
            "approval", flat,
            f"{where}: the block must make valid delegated commissions "
            f"actionable",
        )
        self.assertIn(
            "a wake or message alone grants no authority", flat,
            f"{where}: the block must deny authority to wakes/messages alone",
        )
        self.assertIn(
            "stop if authority is missing, conflicting or exceeded, or a "
            "material blocker", flat,
            f"{where}: the block must stop on missing/conflicting/exceeded "
            f"authority or a material blocker",
        )

        # 8. No tool-catalogue/help discovery in the startup path; the
        # exact routes above replace it.
        self.assertNotIn(
            "Discover the remaining correspondence verbs with `mpm_help`",
            flat,
            f"{where}: the startup path must not require mpm_help discovery",
        )
        self.assertNotIn(
            "Discover unfamiliar operations with `mpm_help`",
            flat,
            f"{where}: the startup path must not require mpm_help discovery",
        )


class CanonicalBlockCarriesTheWorkflow(
    ConversationalWorkflowAssertion, unittest.TestCase,
):
    """Layer 1 — the host-neutral canonical block."""

    def test_canonical_block_carries_the_conversational_workflow(self):
        self.assert_conversational_orientation_workflow(
            _canonical_block(), "canonical managed block",
        )

    def test_the_block_carries_no_second_identity_mechanism(self):
        """The correction is instruction delivery, not a new subsystem.

        It must not mention environment variables, worktree bindings, a
        framework selector or session binding as a prerequisite.
        """
        flat = _flat(_canonical_block())
        for forbidden in (
            "MPM_AGENT_ID",
            "MPM_AGENT_PROJECT",
            "MPM_AGENT_ADDRESS",
            "worktree",
            "framework selector",
            "session binding",
        ):
            self.assertNotIn(
                forbidden, flat,
                f"the block must not require {forbidden!r}; the operator's "
                f"conversational label is sufficient",
            )


class GeneratedAssetsCarryTheWorkflow(
    ConversationalWorkflowAssertion, unittest.TestCase,
):
    """Layer 2 — the checked-in generated OpenCode snippet."""

    def test_opencode_snippet_carries_the_conversational_workflow(self):
        self.assert_conversational_orientation_workflow(
            SNIPPET.read_text(encoding="utf-8"),
            "generated OpenCode snippet",
        )

    def test_opencode_snippet_is_what_the_renderer_produces(self):
        """The assertion above must examine GENERATED text, not a
        hand-maintained copy: re-rendering converges byte-for-byte."""
        rendered = _render.render_all(CANONICAL_SOURCE, AGENT_INSTALLATION)
        self.assertEqual(
            SNIPPET.read_text(encoding="utf-8"),
            rendered["mpm-opencode"],
            "the snippet must be the renderer's output",
        )

    def test_readme_managed_example_carries_the_workflow(self):
        text = README.read_text(encoding="utf-8")
        begin = text.index("<!-- BEGIN MPM-MANAGED README:managed-block -->")
        end = text.index("<!-- END MPM-MANAGED README:managed-block -->")
        self.assert_conversational_orientation_workflow(
            text[begin:end], "README managed-block example",
        )


class InstalledBlockCarriesTheWorkflow(
    ConversationalWorkflowAssertion, unittest.TestCase,
):
    """Layer 3 — what the real installer writes into AGENTS.md.

    Runs against a DISPOSABLE HOME; the live installation is never read
    for mutation and never written.
    """

    def setUp(self):
        self.tmpdir = Path(tempfile.mkdtemp(prefix="mpm-orientation-block-"))
        self.home = self.tmpdir / "home"
        self.home.mkdir(parents=True, exist_ok=True)
        self.target = self.home / ".config" / "opencode" / "AGENTS.md"
        self.env = os.environ.copy()
        self.env["HOME"] = str(self.home)

    def tearDown(self):
        shutil.rmtree(self.tmpdir, ignore_errors=True)

    def test_the_installer_delivers_the_workflow_to_agents_md(self):
        proc = subprocess.run(
            [
                sys.executable, str(INSTALLER),
                "--scope", "user",
                "--target", str(self.target),
                "--snippet", str(SNIPPET),
            ],
            capture_output=True, text=True, env=self.env, timeout=120,
        )
        self.assertEqual(
            proc.returncode, 0,
            f"installer failed: {proc.stdout}\n{proc.stderr}",
        )
        installed = self.target.read_text(encoding="utf-8")
        begin = installed.index(OUTER_BEGIN)
        end = installed.index(OUTER_END) + len(OUTER_END)
        self.assert_conversational_orientation_workflow(
            installed[begin:end], "installed AGENTS.md managed region",
        )


class NonVacuity(ConversationalWorkflowAssertion, unittest.TestCase):
    """Layer 4 — the assertion rejects the previously installed block.

    The pre-correction block had no orientation paragraph: the managed
    block was, in the canonical source's own words, "deliberately silent
    about orientation". A test that passed on that block would not be
    testing the correction.
    """

    def test_the_previously_installed_block_fails_the_assertion(self):
        old_block = _without_orientation_paragraph(_canonical_block())
        self.assertNotIn(
            ORIENTATION_HEADING, old_block,
            "the negative-control block must not contain the paragraph",
        )
        with self.assertRaises(AssertionError) as ctx:
            self.assert_conversational_orientation_workflow(
                old_block, "previously installed block",
            )
        self.assertIn(
            "previously installed block", str(ctx.exception),
            "the failure must name the block under test",
        )

    def test_the_canonical_source_no_longer_claims_silence(self):
        """Layer 5 — the obsolete statement must be gone, not merely
        contradicted by a new paragraph elsewhere."""
        source = CANONICAL_SOURCE.read_text(encoding="utf-8")
        self.assertNotIn(
            "deliberately silent about orientation", source,
            "the canonical source must not still claim the managed block is "
            "silent about orientation",
        )
        self.assertIn(
            "The managed block above now carries the operator's opt-in "
            "workflow",
            _flat(source),
            "the orientation section must say the block now carries it",
        )


class ProtocolCarriesBootstrapCorrections(unittest.TestCase):
    """The canonical protocol behind the managed block states all four
    #299 bootstrap corrections in full so the always-on summary and the
    deeper contract cannot drift apart."""

    def setUp(self):
        self.flat = _flat(
            (AGENT_INSTALLATION / "mpm-agent-protocol.md").read_text(
                encoding="utf-8",
            )
        )

    def test_protocol_states_safe_capitalisation_and_collisions(self):
        self.assertIn(
            "The resolver matches an exact registered label first. When no "
            "exact label exists, it accepts a unique case-insensitive "
            "registered label and returns that canonical registered "
            "`agent_id`", self.flat,
        )
        self.assertIn(
            "Multiple case-distinct matches refuse `ambiguous_agent` rather "
            "than merging or guessing; unknown labels refuse `unknown_agent`; "
            "unbound workspaces fail closed.", self.flat,
        )

    def test_protocol_states_directive_bootstrap_and_redundancy(self):
        self.assertIn(
            "Headlines are discovery, not full instruction text: at "
            "bootstrap, before substantive work, read the active directives "
            "in full.", self.flat,
        )
        self.assertIn(
            "Avoid a redundant read when the full current directive text was "
            "already delivered this session.", self.flat,
        )

    def test_protocol_states_read_ack_and_disposition(self):
        self.assertIn(
            "`mpm pigeonhole read` records first-read attribution; it is not "
            "completion, acceptance or acknowledgement.", self.flat,
        )
        self.assertIn(
            "Acknowledge a message according to the ICP-001 lifecycle after "
            "appropriate disposition — never infer completion from a read "
            "flag, and never clear a backlog for its own sake.", self.flat,
        )

    def test_protocol_states_commission_authority_boundary(self):
        self.assertIn(
            "An outstanding valid commission within established "
            "operator-delegated authority is actionable without a redundant "
            "routine approval. A wake or message alone grants no authority: "
            "if authority is missing, conflicting or exceeded, or a material "
            "blocker exists, stop and report it rather than acting.",
            self.flat,
        )


class RestartDocumentation(unittest.TestCase):
    """Layer 6 — installation and update docs require a FULL restart.

    The 2026-12-02 incident showed a new session alone was insufficient
    after a release switch: the host never loaded a current plugin
    instance. The docs must say so and must not promise that a restart
    fixes every plugin-loading failure.
    """

    def test_installation_doc_requires_a_full_restart(self):
        flat = _flat(INSTALL_DOC.read_text(encoding="utf-8"))
        self.assertIn("quit OpenCode fully and start it again", flat)
        self.assertIn("A new session is **not** enough", flat)

    def test_installation_doc_names_the_four_post_restart_checks(self):
        flat = _flat(INSTALL_DOC.read_text(encoding="utf-8"))
        for check in (
            "Active plugin registration",
            "Entrypoint resolves to the current release",
            "Fresh-session wake-context retrieval",
            "Actual available tool surface",
        ):
            self.assertIn(
                check, flat,
                f"the restart checklist must name {check!r}",
            )

    def test_installation_doc_does_not_promise_a_restart_always_fixes_it(self):
        flat = _flat(INSTALL_DOC.read_text(encoding="utf-8"))
        self.assertIn(
            "A restart is necessary, not sufficient", flat,
            "the doc must not claim restarting fixes every plugin failure",
        )
        self.assertIn(
            "host's own plugin reload mechanism", flat,
            "the doc must point at separate host investigation when a full "
            "restart still fails",
        )

    def test_update_doc_and_adapter_readme_carry_the_same_requirement(self):
        update = _flat(UPDATE_DOC.read_text(encoding="utf-8"))
        self.assertIn(
            "A new OpenCode session is not enough after a release switch",
            update,
        )
        self.assertIn("quit OpenCode fully and start it again", update)
        adapter = _flat(ADAPTER_README.read_text(encoding="utf-8"))
        self.assertIn(
            "quit OpenCode fully and start it again", adapter,
        )
        self.assertIn(
            "a new session is not enough after a release switch", adapter,
        )


if __name__ == "__main__":
    unittest.main(verbosity=2)
