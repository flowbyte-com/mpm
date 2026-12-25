"""Workflow-specific verification for the CI Phase 1 fan-out."""

import importlib.util
import pathlib
import re
import unittest

import yaml

ROOT = pathlib.Path(__file__).resolve().parents[2]
WORKFLOW = ROOT / ".github" / "workflows" / "build-test.yml"
CHECKER = pathlib.Path(__file__).with_name("ci_aggregate_check.py")


def load_checker():
    spec = importlib.util.spec_from_file_location("ci_aggregate_check", CHECKER)
    mod = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(mod)
    return mod


def workflow():
    with WORKFLOW.open() as f:
        return yaml.safe_load(f)


def step_runs(job):
    return "\n".join(str(step.get("run", "")) for step in job.get("steps", []))


def has_exact_step_command(job, command):
    """True when a step's `run:` scalar contains `command` as a whole
    command line, not as a prefix or substring of a longer command.

    This rejects the vacuous match where `make test-release` is satisfied
    by `make test-release-remote-bash` (which runs only
    -run '^TestGatewayRemoteBash' and silently drops the rest of the
    release_acceptance suite).
    """
    pattern = re.compile(rf"(?m)^[ \t]*{re.escape(command)}[ \t]*$")
    return any(
        pattern.search(str(step.get("run", "")))
        for step in job.get("steps", [])
    )


class AggregateFailClosed(unittest.TestCase):
    def test_all_success_passes(self):
        mod = load_checker()
        needs = {name: {"result": "success"} for name in mod.EXPECTED_JOBS}
        ok, problems = mod.check_needs(needs)
        self.assertTrue(ok, problems)

    def test_non_success_results_fail(self):
        mod = load_checker()
        for result in ("failure", "cancelled", "skipped", None):
            with self.subTest(result=result):
                needs = {name: {"result": "success"} for name in mod.EXPECTED_JOBS}
                needs["race-root"] = {"result": result}
                ok, problems = mod.check_needs(needs)
                self.assertFalse(ok)
                self.assertTrue(any("race-root" in p for p in problems))

    def test_missing_and_extra_jobs_fail(self):
        mod = load_checker()
        needs = {name: {"result": "success"} for name in mod.EXPECTED_JOBS}
        del needs["release-acceptance"]
        self.assertFalse(mod.check_needs(needs)[0])
        needs = {name: {"result": "success"} for name in mod.EXPECTED_JOBS}
        needs["rogue-job"] = {"result": "success"}
        self.assertFalse(mod.check_needs(needs)[0])

    def test_cli_rejects_bad_payload(self):
        mod = load_checker()
        self.assertEqual(mod.main(["ci_aggregate_check.py", "not-json"]), 2)


class WorkflowFanOut(unittest.TestCase):
    def test_job_set_and_aggregate(self):
        jobs = workflow()["jobs"]
        expected = {
            "gate", "full-suite", "race-root", "race-core", "race-tools",
            "scripts-bench", "release-acceptance", "release-gate",
        }
        self.assertEqual(set(jobs), expected)
        aggregate = jobs["release-gate"]
        self.assertEqual(str(aggregate.get("if")), "always()")
        mod = load_checker()
        self.assertEqual(set(aggregate.get("needs", [])), set(mod.EXPECTED_JOBS))
        self.assertIn("ci_aggregate_check.py", step_runs(aggregate))

    def test_no_continue_on_error(self):
        jobs = workflow()["jobs"]
        for name, job in jobs.items():
            self.assertNotIn("continue-on-error", job, f"job {name} weakens the gate")
            for step in job.get("steps", []):
                self.assertNotIn("continue-on-error", step, f"step in {name} weakens the gate")

    def test_unique_leaf_invocations(self):
        jobs = workflow()["jobs"]
        runs = {name: step_runs(job) for name, job in jobs.items()}
        self.assertIn("make test-scripts", runs["scripts-bench"])
        self.assertIn("make test-bench", runs["scripts-bench"])
        self.assertIn("make test-continuity-controls", runs["scripts-bench"])
        self.assertIn("make test-tools-race", runs["race-tools"])
        self.assertIn(
            "cd internal/core && go test -race -tags fts5 -timeout 30m "
            "-count=1 -v ./...",
            runs["race-core"],
        )
        self.assertEqual(jobs["race-core"].get("timeout-minutes"), 45,
                         "race-core needs an outer job budget above its 30m Go timeout")
        self.assertIn("-race", runs["race-root"])
        self.assertIn("coverage.out", runs["race-root"])
        self.assertTrue(has_exact_step_command(
            jobs["release-acceptance"], "make test-release"))
        self.assertTrue(has_exact_step_command(
            jobs["release-acceptance"], "make test-release-remote-bash"))
        self.assertIn("make test-agent-installation", runs["release-acceptance"])
        self.assertIn("npm ci", runs["release-acceptance"])
        self.assertIn("make test-tools", runs["full-suite"])
        self.assertIn("-timeout 20m", runs["full-suite"])

        # Duplicates removed from the gate job; each leaf runs in exactly one job.
        for leaf in ("make test-scripts", "make test-bench", "make test-tools-race",
                     "make test-continuity-controls", "coverage.out"):
            self.assertNotIn(leaf, runs["gate"], f"{leaf} still duplicated in gate")
        self.assertNotIn("cd internal/core && go test -race", runs["gate"],
                         "internal/core race sweep must not be duplicated in gate")
        for name, body in runs.items():
            if name == "race-core":
                continue
            self.assertNotIn(
                "cd internal/core && go test -race", body,
                f"internal/core race sweep must run only in race-core, not {name}",
            )

    def test_release_step_guard_rejects_remote_bash_only_mutation(self):
        """Negative control: dropping the exact `make test-release` step
        while retaining `make test-release-remote-bash` must fail the
        guard, not be satisfied by the longer command as a substring."""
        job = workflow()["jobs"]["release-acceptance"]
        self.assertTrue(has_exact_step_command(job, "make test-release"))
        mutated = dict(job)
        mutated["steps"] = [
            step for step in job.get("steps", [])
            if str(step.get("run", "")).strip() != "make test-release"
        ]
        self.assertEqual(
            len(mutated["steps"]), len(job.get("steps", [])) - 1,
            "mutation did not remove exactly the make test-release step",
        )
        self.assertTrue(has_exact_step_command(
            mutated, "make test-release-remote-bash"))
        self.assertFalse(
            has_exact_step_command(mutated, "make test-release"),
            "guard accepts make test-release-remote-bash as make test-release",
        )

    def test_required_distinct_checks_unchanged(self):
        jobs = workflow()["jobs"]
        gate = step_runs(jobs["gate"])
        self.assertIn("make build", gate)
        self.assertIn("go vet -tags fts5 ./...", gate)
        self.assertIn("/tmp/mpm-lint --gate", gate)
        self.assertIn("TestDBSafety", gate)
        self.assertIn("TestLauncher", gate)
        self.assertIn("python3 scripts/docs_check", gate)
        self.assertEqual(jobs["gate"]["steps"][0]["with"]["fetch-depth"], 0)


if __name__ == "__main__":
    unittest.main()
