#!/usr/bin/env python3
"""Fail-closed aggregate check for the CI Phase 1 fan-out.

The workflow passes `toJSON(needs)` to this script. It succeeds only when the
dependency set is EXACTLY the expected set and every job result is `success`.
Failed, cancelled, skipped or missing jobs all fail the aggregate. It never
uses continue-on-error and never reports success on an incomplete graph.
"""

import json
import sys

EXPECTED_JOBS = (
    "gate",
    "full-suite",
    "race-root",
    "race-core",
    "race-tools",
    "scripts-bench",
    "release-acceptance",
)


def check_needs(needs):
    """Return (ok, problems) for a parsed `needs` mapping."""
    problems = []
    if not isinstance(needs, dict):
        return False, ["needs payload is not an object"]

    expected = set(EXPECTED_JOBS)
    actual = set(needs)
    missing = sorted(expected - actual)
    extra = sorted(actual - expected)
    if missing:
        problems.append("missing required jobs: " + ", ".join(missing))
    if extra:
        problems.append("unexpected jobs in dependency set: " + ", ".join(extra))

    bad = []
    for name in sorted(expected & actual):
        result = needs[name].get("result") if isinstance(needs[name], dict) else None
        if result != "success":
            bad.append(f"{name}={result!r}")
    if bad:
        problems.append("non-success required jobs: " + ", ".join(bad))
    return (not problems), problems


def main(argv):
    if len(argv) != 2:
        print("ci-aggregate: usage: ci_aggregate_check.py '<needs-json>'", file=sys.stderr)
        return 2
    try:
        needs = json.loads(argv[1])
    except Exception as exc:
        print(f"ci-aggregate: invalid needs JSON: {exc}", file=sys.stderr)
        return 2
    ok, problems = check_needs(needs)
    if not ok:
        for p in problems:
            print("ci-aggregate: " + p, file=sys.stderr)
        return 1
    print(f"ci-aggregate: {len(EXPECTED_JOBS)} required jobs succeeded; aggregate PASS")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv))
