#!/usr/bin/env python3
"""CI gate integrity: the workflow's steps must actually be able to fail.

A gate that cannot fail is not a gate. This file pins the properties that
make the workflow's jobs real:

  * a step whose body pipes into another command must run under a shell
    with `pipefail`, or the pipeline's exit status is the LAST command's
    (usually `tee`, always 0) and the step cannot report the failure of
    the command that was actually being verified;
  * a workflow that runs the same verification for many commits must
    cancel the runs that a newer commit has superseded;
  * the gating jobs, and the checks each is responsible for, must
    still exist, and no job or step may be marked `continue-on-error`.

The `tee` case is not hypothetical. GitHub Actions runs a `run:` step with
the default shell `bash -e {0}` — errexit only, NO pipefail. It applies
`-o pipefail` ONLY when the step opts in with `shell: bash`
(`bash --noprofile --norc -eo pipefail {0}`). A step that read

    go test -tags fts5 ./... 2>&1 | tee test-output.log

under the default shell therefore reported `tee`'s exit status, so the
"Full test suite" job could read `success` while its own log showed
`FAIL github.com/flowbyte-com/mpm/cmd/mpm`. The sweep printed a log; it
did not gate anything.

This file exists so that the next person who reaches for `| tee` does not
silently remove the gate again.

The workflow is scanned structurally rather than through a YAML parser,
following the approach already used by
`scripts/tests/test_release_gate_bootstrap_wiring.py`: the runner image is
not assumed to carry PyYAML, and the workflow's indentation is fixed and
well understood.
"""

import re
import unittest
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parent.parent.parent
WORKFLOW = REPO_ROOT / ".github" / "workflows" / "build-test.yml"


def _workflow_text() -> str:
    return WORKFLOW.read_text(encoding="utf-8")


def _job_block(text: str, job_name: str) -> str:
    """Return the body of a `job_name:` top-level mapping in the workflow.

    Returns '' when the job is absent. Structural, not a parsed AST: the
    scan stops at the next `  <name>:` line at the same indentation, which
    matches the workflow's two-space indent for top-level job keys.
    """
    pattern = re.compile(rf"^  {re.escape(job_name)}:\s*$", re.MULTILINE)
    match = pattern.search(text)
    if not match:
        return ""
    lines: list[str] = []
    for raw_line in text[match.end():].splitlines():
        if raw_line.startswith("    ") or raw_line == "":
            lines.append(raw_line)
            continue
        break
    return "\n".join(lines)


def _step_blocks(job_text: str):
    """Yield (step_name, step_text) for every named step in a job body.

    Steps are `      - name: X` (six spaces, dash) with their keys at
    eight. A step's text runs until the next step or the end of the job.
    """
    lines = job_text.splitlines()
    starts = []
    for i, raw in enumerate(lines):
        m = re.match(r"^      - name:\s*(.+?)\s*$", raw)
        if m:
            starts.append((i, m.group(1)))
    for idx, (i, name) in enumerate(starts):
        end = starts[idx + 1][0] if idx + 1 < len(starts) else len(lines)
        yield name, "\n".join(lines[i:end])


def _strip_comments(text: str) -> str:
    """Remove whole-line YAML comments and trailing ' # ...' comments.

    Used where a check is about a KEY, not about prose: the workflow's
    header discusses `continue-on-error` at length precisely because it
    was removed, and that discussion must not read as its presence.
    """
    out = []
    for raw in text.splitlines():
        stripped = raw.strip()
        if stripped.startswith("#"):
            continue
        # A trailing comment only starts at a '#' that is outside quotes.
        # The workflow has no '#' inside a value except in shell comments,
        # which are inside block scalars and never follow a value on the
        # same line.
        out.append(re.sub(r"\s+#.*$", "", raw))
    return "\n".join(out)


def _invokes_exact_run(job_text: str, command: str) -> bool:
    """True when the job has a `run:` scalar whose command is exactly
    `command`, not a prefix or substring of a longer command."""
    body = _strip_comments(job_text)
    pattern = rf"(?m)^[ \t]*run:[ \t]*{re.escape(command)}[ \t]*$"
    return re.search(pattern, body) is not None


def _has_pipeline(body: str) -> bool:
    """True if the body contains a shell pipeline.

    A '|' inside a quoted string is not a pipeline: the workflow uses
    `-run "TestA|TestB|TestC"`, where the alternation belongs to the
    regular expression, not to the shell. Quoted spans are therefore
    removed before the search.

    The check is per line. A quoted span may cover several lines (a
    YAML block scalar's content, for instance), and removing it as one
    region would join the lines on either side of it and invent a
    pipeline that is not there.
    """
    for raw in body.splitlines():
        line = re.sub(r'"[^"\n]*"|\'[^\'\n]*\'', "", raw)
        if re.search(r"\S\s*\|\s*\S", line):
            return True
    return False


class TestPipelineStepsCanFail(unittest.TestCase):
    """Every step that pipes must be able to report the piped failure."""

    def test_no_step_pipes_without_pipefail(self):
        offenders = []
        text = _workflow_text()
        for job_name in (
            "gate", "full-suite", "race-root", "race-core", "race-tools",
            "scripts-bench", "release-acceptance", "release-gate",
        ):
            job_text = _job_block(text, job_name)
            self.assertTrue(job_text, f"the {job_name} job is absent")
            for step_name, step_text in _step_blocks(job_text):
                body = _strip_comments(step_text)
                # A pipeline exists only if a command is piped INTO
                # something; a bare '|' in a quoted regex is not.
                if not _has_pipeline(body):
                    continue
                # `shell: bash` gives `bash --noprofile --norc -eo
                # pipefail`, the documented way to make a pipeline's
                # status the failure of any element in it.
                if re.search(r"^\s*shell:\s*bash\s*$", body, re.MULTILINE):
                    continue
                # An explicit `set -o pipefail` in the body works too.
                if re.search(r"set\s+-[a-zA-Z]*o\s+pipefail", body):
                    continue
                offenders.append(f"{job_name} / {step_name}")
        self.assertEqual(
            offenders, [],
            "these steps pipe a verification command into another command "
            "without enabling pipefail, so the step reports the LAST "
            "command's exit status and cannot fail on the verification "
            "itself: " + ", ".join(offenders),
        )

    def test_the_full_sweep_step_opts_into_pipefail(self):
        """Pin the fix for the step that was actually vacuous."""
        job_text = _job_block(_workflow_text(), "full-suite")
        block = ""
        for step_name, step_text in _step_blocks(job_text):
            if step_name == "Full test sweep":
                block = step_text
                break
        self.assertTrue(
            block,
            "the full-suite job no longer has a 'Full test sweep' step",
        )
        self.assertRegex(
            block,
            r"(?m)^\s*shell:\s*bash\s*$",
            "the 'Full test sweep' step must declare `shell: bash`; the "
            "default `bash -e {0}` has no pipefail, so `go test | tee` "
            "could not fail the step.",
        )
        self.assertIn("| tee test-output.log", block)
        self.assertIn("| tee tools-output.log", block)


class TestSupersededRunsAreCancelled(unittest.TestCase):
    """A push must not leave the previous commit's run burning minutes."""

    def test_workflow_declares_a_concurrency_group(self):
        self.assertRegex(
            _strip_comments(_workflow_text()),
            r"(?m)^concurrency:\s*$",
            "the workflow declares no concurrency group, so every push "
            "leaves the previous commit's run running to a conclusion "
            "nobody reads.",
        )

    def test_concurrency_group_is_scoped_to_the_ref(self):
        """A per-ref group: two PRs must never cancel each other."""
        block = self._concurrency_block()
        self.assertRegex(
            block,
            r"github\.ref",
            "the concurrency group must include github.ref, otherwise a "
            "push to one branch would cancel an unrelated branch's run.",
        )

    def test_superseded_runs_are_cancelled(self):
        block = self._concurrency_block()
        self.assertRegex(
            block,
            r"cancel-in-progress:\s*true",
            "cancel-in-progress must be true, otherwise a superseded run "
            "still runs to completion.",
        )

    @staticmethod
    def _concurrency_block() -> str:
        text = _workflow_text()
        match = re.search(r"^concurrency:\s*$", text, re.MULTILINE)
        if not match:
            return ""
        lines = []
        for raw in text[match.end():].splitlines():
            if not raw.strip():
                continue
            if not raw.startswith((" ", "\t")):
                break
            lines.append(raw.strip())
        return "\n".join(lines)


class TestGatingJobsStillExist(unittest.TestCase):
    """The gating jobs, and what each is responsible for, must survive."""

    def test_the_gating_jobs_are_present(self):
        text = _workflow_text()
        for job in (
            "gate", "full-suite", "race-root", "race-core", "race-tools",
            "scripts-bench", "release-acceptance", "release-gate",
        ):
            self.assertTrue(
                _job_block(text, job),
                f"the workflow no longer defines the {job} job",
            )

    def test_the_scripts_bench_job_runs_the_installer_contract_suite(self):
        text = _workflow_text()
        self.assertIn(
            "make test-scripts",
            _strip_comments(_job_block(text, "scripts-bench")),
            "the installer-contract suite is no longer run by the scripts-bench job",
        )
        self.assertNotIn(
            "make test-scripts",
            _strip_comments(_job_block(text, "gate")),
            "the installer-contract suite is duplicated in the gate job",
        )

    def test_the_scripts_bench_job_runs_the_negative_control_harness(self):
        """The Continuity 001 PR 2 harness must run in the scripts-bench job.

        It removes one invariant from the service's SOURCE at a time and
        requires the acceptance suite to notice; the harness's exit code
        is the gate.

        Until this step existed, the only invocation of the harness was
        the Go pinning test's --selftest, which returns before main() is
        ever called. So the harness's own gate was exercised by NOTHING
        in the tree, and a mutation of the gate's verdict path left
        every test green. A step that is added and then quietly removed
        is the same class of gap as the ones this file already pins.
        """
        # The COMMENTS are stripped first: a step that is commented
        # out is not run, and a pin that cannot tell the difference
        # between a step and a comment about a step pins nothing.
        self.assertIn(
            "make test-continuity-controls",
            _strip_comments(_job_block(_workflow_text(), "scripts-bench")),
            "the negative-control harness is no longer run by the scripts-bench job",
        )

    def test_the_scripts_bench_job_cannot_swallow_the_harness_exit_status(self):
        """The harness's exit code IS the gate. A step that discards it
        is not running a gate.

        The step that runs the harness pins the harness's own gate: the
        harness refuses a measurement it cannot establish, and its exit
        code is what says so. A step whose body ends in `|| true`, or
        in `exit 0`, reports success whatever the harness said — and the
        integrity file's own purpose is that "a gate that cannot fail is
        not a gate".

        `|| true` was caught before this test, but only incidentally,
        as a "pipeline" — the message named the wrong problem, and
        `; exit 0` was not caught at all.
        """
        block = ""
        for step_name, step_text in _step_blocks(
                _job_block(_workflow_text(), "scripts-bench")):
            if step_name == "Negative-control harness (Continuity 001 PR 2)":
                block = step_text
                break
        self.assertTrue(
            block,
            "the scripts-bench job no longer has a 'Negative-control harness' step",
        )
        body = _strip_comments(block)
        for pattern, what in (
            (r"\|\|\s*(true|:)\b", "`|| true` discards the exit status"),
            # `exit 0` ANYWHERE, not only at the start of a line. The
            # inline form -- `run: make test-continuity-controls; exit
            # 0` -- is the shape the sixteenth round's verification
            # claimed to catch and did not: that round's mutation put
            # `exit 0` on its OWN line, which is the one spelling a
            # line-anchored pattern can see. The seventeenth review
            # found the inline form, and found two more shapes beside
            # it.
            (r"\bexit\s+0\b", "`exit 0` discards the exit status"),
            (r"set\s+\+e\b", "`set +e` discards the exit status"),
            # A backgrounded command discards the exit status outright:
            # the shell reports 0 for a job it did not wait for.
            (r"(?m)&(?!&)\s*$", "a trailing `&` discards the exit status"),
            # A step-level condition means the step may never run at
            # all, while the job still reads green.
            (r"(?m)^\s*if:\s*\S", "a step-level `if:` means the harness "
                                   "may never run, while the job reads "
                                   "green"),
            # `continue-on-error` on THIS step makes GitHub ignore the
            # step's failure: the same swallow, by another name.
            (r"(?mi)^\s*continue-on-error:\s*[\"']?true[\"']?\s*$",
             "`continue-on-error: true` discards the exit status"),
        ):
            self.assertNotRegex(
                body, pattern,
                f"the negative-control harness's step contains {what}, so "
                f"the step reports success whatever the harness said — "
                f"and the harness's exit code is the gate",
            )
        # The step must run the TARGET, not the script: the target is
        # what the invocation pin checks, and a step that calls the
        # script directly is a second, unpinned invocation.
        self.assertIn("make test-continuity-controls", body,
                      "the step no longer runs the Makefile target")
        self.assertNotIn(
            "--only", body,
            "the step asks the harness for a single control, so it "
            "measures one control out of sixteen and certifies it",
        )

    def test_the_race_root_job_still_runs_the_race_sweep_with_coverage(self):
        block = _job_block(_workflow_text(), "race-root")
        self.assertIn("-race", block,
                      "the race-root job no longer runs a race-detector sweep")
        self.assertIn("-coverprofile=coverage.out", block,
                      "the race-root job no longer produces a coverage profile")

    def test_the_race_core_job_runs_the_internal_core_race_sweep(self):
        block = _strip_comments(_job_block(_workflow_text(), "race-core"))
        self.assertIn("cd internal/core && go test -race", block,
                      "the race-core job no longer runs the internal/core race sweep")
        self.assertIn("-tags fts5", block,
                      "the race-core job must keep the FTS5 build tag")
        self.assertIn("-timeout 30m", block,
                      "the race-core job must keep the 30m timeout budget")
        self.assertIn("timeout-minutes: 45", block,
                      "the race-core job must keep an outer budget above 30m")

    def test_the_release_gate_job_is_a_fail_closed_aggregate(self):
        aggregate = _job_block(_workflow_text(), "release-gate")
        self.assertIn("ci_aggregate_check.py", aggregate,
                      "the release-gate aggregate no longer fails closed")
        self.assertIn("always()", aggregate,
                      "the aggregate must also run when a prerequisite fails")
        acceptance = _job_block(_workflow_text(), "release-acceptance")
        self.assertTrue(
            _invokes_exact_run(acceptance, "make test-release"),
            "release acceptance is no longer run",
        )
        self.assertTrue(
            _invokes_exact_run(acceptance, "make test-release-remote-bash"),
            "remote Bash host-identity acceptance is no longer run",
        )

    def test_release_step_guard_rejects_remote_bash_only_mutation(self):
        """Negative control: dropping the exact `make test-release` step
        while retaining `make test-release-remote-bash` must make the
        guard fail rather than matching the longer command as a prefix."""
        text = _workflow_text()
        acceptance = _job_block(text, "release-acceptance")
        self.assertTrue(_invokes_exact_run(acceptance, "make test-release"))
        mutated_text = re.sub(
            r"(?m)^      - name: Release acceptance\n"
            r"        run: make test-release\n",
            "",
            text,
            count=1,
        )
        self.assertNotEqual(
            mutated_text, text,
            "could not locate the exact `make test-release` step to mutate",
        )
        mutated = _job_block(mutated_text, "release-acceptance")
        self.assertTrue(
            _invokes_exact_run(mutated, "make test-release-remote-bash"),
            "mutation must retain the remote-bash step",
        )
        self.assertFalse(
            _invokes_exact_run(mutated, "make test-release"),
            "guard accepts `make test-release-remote-bash` as `make test-release`",
        )

    def test_no_job_or_step_is_marked_continue_on_error(self):
        """`continue-on-error` hides a red job behind a green conclusion.

        The workflow's own header records that this happened once: a job
        "reads `success` while its own log shows `FAIL`". The same
        masking is achievable with an unguarded pipeline, which is what
        the pipefail test above exists to prevent.
        """
        text = _strip_comments(_workflow_text())
        self.assertNotRegex(
            text,
            r"(?mi)^\s*continue-on-error:\s*[\"']?true[\"']?\s*$",
            "a job or step is marked continue-on-error; its conclusion "
            "would read success while its log shows a failure",
        )


if __name__ == "__main__":
    unittest.main()
