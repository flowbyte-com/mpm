# Contributing to MPM

> **Status: alpha.** APIs, CLI surfaces, on-disk formats, and schema may
> change without notice. Do not assume undocumented behaviour is stable.
> Pin a commit SHA if you need it to stay that way. Note: pinning
> captures *instability*, not security — review what the pinned commit
> exposes before relying on it for sensitive use.

MPM is an alpha-stage project with a deliberately strict architecture. Most
of the rules below exist because the architecture is easy to break in ways
that "work" locally and corrupt invariants globally.

## Before you change code

1. Read [`SPEC.md`](SPEC.md). It is the technical specification; most
   architectural intent is summarised there.
2. Read [`CLAUDE.md`](../CLAUDE.md). It contains the
   repository-specific rules the lead developer relies on day-to-day
   (projection test, scanner coverage, threading caps, single-connection
   invariant, foreign-key posture, the stranger test as a release gate).
3. Read [`docs/SPEC.md`](SPEC.md) for the Projection Principle and the
   Projection Test, and for what is and is not part of the current alpha.
4. Read the code you are about to change. The substrate has structural
   tests that enforce invariants — if your change breaks one, it is
   almost certainly breaking something the tests are designed to catch.

## Architecture rules

These are not stylistic preferences. They are the rules the architecture
is built on. Violations will be rejected in review even when the code
"works."

- **Source of truth vs. projections.** If a value can be computed from
  authoritative state at read time, do not persist it. Indexes are not
  persistence; caches that can drift are. The Projection Test in
  [`docs/SPEC.md`](SPEC.md) is the operational form of this rule.
- **One persistence for one concern.** Do not write the same fact to two
  tables. Do not write the same value to `metadata.X` *and* a dedicated
  column.
- **No persistence for presentation concerns.** Views, summaries,
  formatted strings, sorted lists — compute them on read. If a UI
  needs a sorted list, sort at the query layer, not by writing sorted
  blobs to the database.
- **Observability stays optional.** Telemetry, provenance, confidence
  scores, reinforcement counts — none of these may become correctness
  dependencies. A write path that requires a confidence value to be set
  is wrong. A read path that fails because a confidence value is
  missing is wrong.
- **All artifact writers pass through the scanner boundary.** Memory
  writes go through `SaveMemoryNode` in `internal/core/memory.go`;
  lesson writes go through `AddLesson` in `internal/core/lessons.go`;
  theories, decisions, and skills go through their respective
  writers. Every artifact writer must call the security scanner
  (`isSensitiveContent` + `isPoisoned`) before INSERT. Coverage is
  enforced by `TestScannerCoverage_AllMemoriesWritersScanContent` —
  if you add a new write path, the test will tell you to scan it.
- **Provenance is observational.** Artifact creation must not depend
  on provenance being recorded successfully. Provenance describes
  declared execution metadata and must never be used as a correctness
  or quality signal. A write path that fails because the provenance
  hook errored is wrong.
- **Do not rewrite shared history to hide mistakes.** If credentials
  or sensitive data enter git history, treat it as a security
  incident and follow [`SECURITY.md`](SECURITY.md). Do not assume
  `git rm`, `git commit --amend`, or `git filter-branch` makes
  historical exposure disappear — once a secret is in a commit it is
  in every clone, fork, mirror, and CI cache that has ever fetched
  that SHA. Force-pushing history also breaks any collaborator who
  has already fetched the rewritten SHAs.
- **One shared connection.** All goroutines use the shared
  `DatabaseManager`. Do not `sql.Open` new connections inside hot
  paths. The whitelist is enforced by
  `TestDatabaseManagerIsOnlyOwnerOfSqlOpen` in
  `internal/core/sqlopen_owner_test.go` — if you add a new call site,
  the test will tell you whether it belongs on the whitelist or whether
  the design needs to route through `DatabaseManager` instead.
- **Foreign keys are on.** Always. Both the local DB and the shared
  DB. Foreign keys off is a bug.

## Tool / action surface design

Before adding or modifying a tool/action entry in
`internal/core/tools/registry_list.go` (or any handler in
`internal/core/tools/handlers.go` / `internal/core/tools/work_handlers.go`),
read **[`docs/library/tool-behavioral-contract.md`](library/tool-behavioral-contract.md)**.
It codifies the project-wide rules for not-found semantics (per-verb
class, not per-tool), id-parameter naming (canonical `<resource>_id` +
optional D-8.1 `id` alias), silent coercion vs explicit error (no
silent coercion of malformed input), and idempotency (declare the
class explicitly). Adding a tool without consulting it is how
inconsistencies like C.9 / C.15 / C.20 of the 2026-09-05 audit crept in
— one per-tool decision that should have been a project-wide policy. The
contract document is the canonical answer.

That document is a **library** entry: its rules are current, but its
per-action audit tables were taken at the 2026-09-05 baseline and some
rows have since been superseded (the file's own header lists the known
ones). Re-derive a row against `internal/core/tools/registry_list.go`
before relying on it. The companion 2026-09-05 defect audit is **not**
in the tree — it was a snapshot of a closed defect list; use git history
if you need it.

If your new action appears to need behaviour that doesn't fit the
documented rules, **update the contract document first** and then
write the action — do not silently diverge from the project-wide
policy. New-tool authors must also add a `assertParityForTool` lock in
`internal/core/tools/registry_dispatcher_parity_test.go` so future
registry/dispatcher drift is caught.

## Testing

- Full suite:
  ```bash
  make test
  ```
  This runs every Go module the default gate covers: the main module
  (`./cmd/...`, `./internal/telemetry`, `./internal/scheduler`,
  `./internal/critic`), the standalone `internal/core` module, the nested
  `internal/core/tools` module, and the Python suites under `scripts/`
  and `agent_installation/`. `release_acceptance` is a separate Go module
  — see `make test-release`. It is slow enough
  that you should run it before opening a PR, not on every save.
- CI coverage (the contract every PR is checked against). The
  `.github/workflows/build-test.yml` workflow is the single source of
  truth; this section describes it for reviewers, not for CI to read.
  It fans the gate out into parallel jobs and composes them through a
  fail-closed aggregate:
  - `gate` — `make build`, `go vet`, `mpm-lint --gate`, the focused
    synthesis/reliability/lifecycle/hybrid/`TestGetRecentUserTopics`/
    `TestDBSafety` core subset, the OpenCode runtime readiness and
    containment-launcher steps, the gateway module suites (including
    `make test-gateway` and `make test-gateway-race`), renderer-parity
    tests, and `scripts/docs_check`. Required for merge.
  - `full-suite` — `make build` then the non-race root-module `./...`
    sweep under `pipefail`, plus `make test-tools` for the nested tools
    module. Required for merge.
  - `race-root` — `make build` then the root-module
    `go test -tags fts5 -race ... ./...` sweep with a coverage profile.
    Required for merge.
  - `race-core` — `make build` then the `internal/core` module's
    `go test -tags fts5 -race -timeout 30m ... ./...` sweep, with a
    45-minute outer job budget. `internal/core` is a separate Go module,
    so `race-root`'s root `./...` cannot reach it. The 30m Go budget
    keeps the full `./...` coverage; 20m was raised because a green sweep
    measured 1093s while a ~10-15% slower runner timed out at 1200s with
    no failing test. Local `make test-race` uses the same 30m budget
    (`CORE_RACE_TEST_TIMEOUT`) and leaves `cmd/...` at 20m
    (`CMD_TEST_TIMEOUT`). Required for merge.
  - `race-tools` — `make build` then `make test-tools-race` for the
    nested `internal/core/tools` module. Required for merge.
  - `scripts-bench` — `make build`, `make test-scripts` (the
    `scripts/tests/` installer-contract suite), `make test-bench`, and
    `make test-continuity-controls` (the Continuity 001 PR 2
    negative-control harness). Required for merge.
  - `release-acceptance` — Node 20 with `npm ci` in
    `agent_installation/mpm-opencode`, `make build`,
    `make test-agent-installation` (per-adapter suites plus
    `agent_installation/tests/`), bubblewrap, `make test-release`
    (cross-agent continuity, public-CLI subprocess suite, FTS5
    invariant in the separate `release_acceptance` Go module), and
    `make test-release-remote-bash` (non-short remote Bash
    host-identity acceptance). Required for merge.
  - `release-gate` — the unchanged required-check name and the
    fail-closed aggregate over all seven jobs above. It has
    `if: always()` and `needs:` those seven jobs, and runs
    `scripts/tests/ci_aggregate_check.py` with `toJSON(needs)`. The
    checker accepts only when the dependency set is EXACTLY the
    expected set and every result is `success`; failed, cancelled,
    skipped or missing jobs all fail the aggregate.

  Each parallel job owns its leaves once; the aggregate does not
  re-run them. Local `make test`, `make test-race`, and
  `make release-gate` still compose the same Makefile targets (with
  `release-gate` reaching `test-race`, `test-release`, and
  `test-release-remote-bash`). The workflow wiring and aggregate are
  pinned by `TestBuildConfig_CIWiringForIssue14` and
  `TestBuildConfig_ReleaseAcceptanceWiredIntoReleaseGate` in
  `internal/core/build_config_invariants_test.go`, alongside
  `scripts/tests/test_ci_aggregate_check.py`,
  `scripts/tests/test_ci_gate_integrity.py`, and
  `scripts/tests/test_release_gate_bootstrap_wiring.py`.
  The non-vacuity floors (`SCRIPTS_TEST_MIN_TESTS` in the
  `test-scripts` recipe, `RELEASE_TEST_MIN_TESTS` in the `test-release`
  recipe) are enforced inside the Makefile targets themselves, so a
  sabotaged `scripts/tests/` or `release_acceptance/` cannot report a
  green run.
- Stranger test (the hermetic specification quickstart gate):
  ```bash
  bash scripts/stranger-test.sh
  ```
  This is what catches "the code compiles and the unit tests pass but
  the user-facing quickstart is broken." Run it before opening a PR
  if your change affects user-visible behaviour.
- Add tests for behaviour you add or change. Tests are table-driven;
  match the patterns in the package you are touching.
- A single test in isolation — route through the Makefile so the build
  flags stay in one place (`make test` runs every module):
  ```bash
  make test                      # canonical: all Go modules, FTS5 configured
  make test-race                 # canonical pre-merge gate
  ```
  To narrow to one package or one test, use `go test` with **all three**
  required settings inline — omitting any one fails in a way that looks
  like a code problem:
  ```bash
  cd internal/core && \
    CGO_CFLAGS=-DSQLITE_ENABLE_FTS5=1 CGO_LDFLAGS=-lm \
    go test -tags fts5 -v ./... -run TestName
  ```
- Tests require `CGO_CFLAGS=-DSQLITE_ENABLE_FTS5=1`, `-tags fts5`, **and**
  `CGO_LDFLAGS=-lm`. The last one is easy to miss and fails only on hosts
  that do not link libm implicitly (CI runners, fresh containers), as
  ``undefined reference to `log` `` from `sqlite3-binding.c`.
  If you add a test that needs an environment variable, document it
  in the test and in the PR description.
- **The ordinary gates are hermetic. A test that reaches a REAL provider
  is not, and must say so.** The gates never reach the network unless a
  test asks for it, and a test asks for it by calling
  `testenv.LiveProviderEnabled(t)` (`internal/testenv/liveprovider.go`),
  which requires the explicit opt-in `MPM_TEST_LIVE_PROVIDER` **and** a
  provider credential in the environment. A credential's presence alone is
  **not** sufficient: that was the defect issue #178's phase-1 work found
  — the credential's presence is a property of the operator's environment,
  not a decision about the run, so a host that had a key exported would
  silently make a real, paid request during `make test`. To run the live
  verifications deliberately (the FTS5 settings are required here too —
  they are part of every `go test` invocation in this repository):
  ```bash
  MPM_TEST_LIVE_PROVIDER=1 \
    CGO_CFLAGS=-DSQLITE_ENABLE_FTS5=1 CGO_LDFLAGS=-lm \
    go test -tags fts5 -v ./cmd/mpm/probe/ -run TestLive_...
  ```
  A guard (`internal/testenv/liveprovider_guard_test.go`) keeps every
  provider-reaching test behind that gate, so a new one cannot reintroduce
  the defect.

### mpm-lint fixed budgets

`mpm-lint --gate` runs nine AST audit rules. Fatal classes are
zero-tolerance (`threshold=0`, enforced in `cmd/mpm-lint/main.go`);
review classes that used to self-ratchet to the measured count now use
fixed budgets committed in
[`cmd/mpm-lint/baselines.json`](../cmd/mpm-lint/baselines.json). The
self-referential `ResolveRatchet` helper has been removed: a threshold is
never filled in from the measured count, and a negative threshold fails
the gate.

The baseline-backed review classes (migrated from the measured counts at
base `2a2f03a9`, 2026-12-22):

| Rule | Class | Fixed budget |
|---|---|---:|
| ctx | `ctx-plain-missing` | 863 |
| ctx | `ctx-void` | 164 |
| mutex | `mu-explicit-unlock` | 36 |
| sql | `sql-unknown` | 114 |
| sql | `sql-fmt-safe` | 136 |
| sql | `sql-const` | 82 |
| fd | `fd-unknown` | 0 |
| fd | `fd-explicit-close` | 22 |

`fd-unknown` is 0 (zero tolerance from this point on). The two
pre-existing fixed exceptions (`scans/silent-continue = 1`,
`tx/tx-unknown = 1`) and every zero-tolerance fatal class stay hard-coded
in `cmd/mpm-lint/main.go` and are not in the baseline file, so
`--write-baseline` cannot raise them.

To change a budget deliberately:

1. Make the code change (or reduction) and run the gate to observe the new
   measured counts.
2. Run `go run ./cmd/mpm-lint --write-baseline cmd/mpm-lint/baselines.json`.
   The command is a standalone mode: it refuses `--gate`, `--json`,
   `--rule`, `--include-tests`, `--roots` overrides and `--max-*` flags.
3. Review the resulting `cmd/mpm-lint/baselines.json` diff in the same PR.
   The output is deterministic (sorted keys, two-space indent) and reloads
   through the same validation the gate uses.

The gate passes when an actual count is at or below its fixed budget (so a
reduction needs no immediate baseline edit) and fails on any unexpected
increase. A PR that raises a review-class budget without the matching
committed baseline change fails at the linter gate and in CI.

## Database / schema

- Schema lives in `internal/core/schema.go` as three pieces:
  `BaseTables` (DDL), `CommonIndexes` (indexes), and `SafeMigrations`
  (column additions for upgrade-in-place). Add new tables to
  `BaseTables`. Add new columns to existing tables via
  `SafeMigrations`. Add new indexes when they are derivable from
  existing state and verify query plans and migration/startup
  behaviour — SQLite/FTS5 indexes in particular can be operationally
  significant and may require rebuild logic (see the
  `references_ai` / `references_ad` / `references_au` triggers, which
  keep the `references_fts` index in step with the `reference_docs`
  base table, for the pattern).
- FTS5 virtual tables are created in `db.go` (not `schema.go`); that
  separation is intentional and is how tests get a minimal in-memory
  DB without the FTS surface.
- Do not commit `src/db/mpm.db`. Do not commit any SQLite file,
  including fixtures that contain real data. Use `t.TempDir()` and
  seed in-test; the recent hermetic-fixture work in the alpha
  release is the model.
- Do not casually modify the semantics of historical data. If a
  schema change requires reinterpreting existing rows, write a
  migration. If you cannot write a migration, ask first.

## Security

- See [`SECURITY.md`](SECURITY.md) for how to report a vulnerability
  and what to expect.
- Do not commit credentials. API keys, bot tokens, OAuth refresh
  tokens, database dumps, session files. The `.gitignore` catches the
  common cases. If you find a gap, open an issue — do not work
  around it by deleting the file you were about to commit.
- Do not commit runtime state. The SQLite database, backup SQL
  dumps, WAL/SHM files, populated `mpm_config.json`, scratchpads,
  session captures, personal workspace files.
- A secret that has been in a single commit is in every clone, fork,
  mirror, and CI cache. If you discover that a secret has been
  committed, report it as a security incident, not as cleanup.
  Removal from the working tree is not removal from history.

## Pull requests

PRs that change behaviour should explain:

1. **What changed and why.** A paragraph. "Fix bug" is not enough.
2. **What the new behaviour is** for users on the previous version,
   including how to migrate if migration is needed.
3. **Which tests demonstrate the new behaviour** and which tests
   demonstrate that nothing else broke.
4. **Whether the specification or release notes need an update.** A
   behaviour change without a corresponding specification change is a
   documentation bug.
5. **Whether anything in `docs/` needs updating.** Architecture
   and behaviour shifts go in `docs/SPEC.md`. Design records for work
   that has already landed are preserved under `docs/archive/`.

PRs that claim to add functionality should demonstrate the
functionality working. "I added this and the tests pass" is not
enough if the tests do not actually exercise the feature through a
real call path. If the PR description says "users can now do X",
the stranger test or a sibling test should show X happening.

## Git workflow and branch policy

`main` is the canonical release line. Any work claimed to be part of the
current release must eventually be reachable from `main`.

### Branch categories

| Category | Meaning | Action |
|---|---|---|
| `RELEASE` | `main`, `origin/main` | authoritative |
| `MERGED` | fully reachable from `main` | local copy safe to delete |
| `UNMERGED — REVIEW` | has unique commits not on `main` | operator decides; do not auto-delete |

The script [`scripts/git-audit-refs`](../scripts/git-audit-refs) renders
the full ref inventory with merged/unmerged state, unique-commit counts,
and tip-age hints. Run it before any branch-deletion decision.

### Audit / WIP branches

Audit branches (e.g. `audit/*`) may exist when they contain genuinely
independent or in-progress work. They must not be mistaken for release
history. When retaining an audit branch, document its status (in the
branch's last commit subject or a separate `docs/` note) so future
contributors do not assume its content is on `main`.

### Required all-ref inspection before history rewrites

Before any destructive history operation (`git filter-repo`, `git rebase
--onto`, `git push --force`, `git push --force-with-lease`, or branch
deletion of an unmerged branch), inspect **every ref** — local and
remote-tracking. A blob can be reachable from a remote-tracking branch
even after it has been removed from `main`'s history. The
2026-09-10 `cmd/mpm/mpm_config.json` scrub demonstrated this: a
test-fixture blob survived main's filter-repo pass because the
remote-tracking `origin/audit/...` ref still pointed to a pre-filter
commit. The audit caught it before force-push.

[`scripts/git-safety-gate`](../scripts/git-safety-gate) is the canonical
guardrail. It enumerates refs, highlights substantive unmerged history,
runs a path-reachability check, and requires explicit confirmation
before destructive operations proceed. Use it; do not bypass it.

```bash
# Standard pre-destructive workflow:
scripts/git-safety-gate --op=filter-repo --path=cmd/mpm/mpm_config.json
```

For path-specific checks (e.g. "is this sensitive file present in any
ref?"), use [`scripts/git-history-check`](../scripts/git-history-check):

```bash
scripts/git-history-check cmd/mpm/mpm_config.json
scripts/git-history-check mpm_config.json --content="sk-cp-"
```

### Force-push expectations

- `main` may be force-pushed only when a security or correctness
  operation requires it (e.g. scrubbing leaked secrets). Use
  `git-safety-gate` first; document the rationale in the commit message.
- Audit branches should never be force-pushed unilaterally. They may
  carry unmerged WIP; rewriting their history orphans that work.
- Remote branch deletion requires explicit authorisation — never
  scripted without a human-reviewed list.

### How to determine whether work is actually on `main`

```bash
git log --oneline main..<branch>          # commits on <branch> not on main
git log --oneline <branch>..main          # commits on main not on <branch>
git merge-base --is-ancestor <branch> main && echo "merged" || echo "not merged"
```

If the first command produces output, the branch has unique work not on
`main`. Decide explicitly whether to merge, archive, or delete.

## Issues

- Use the issue templates under `.github/ISSUE_TEMPLATE/` if one
  matches. If none matches, write a clear title and a complete body.
- Bug reports: include the version (commit SHA or tag), OS, the
  exact command that failed, and the observed vs. expected output.
  The stranger test runs against a hermetic install — most user
  reports need a more specific repro to be actionable.
- Feature requests: describe the use case, not just the proposed
  solution. MPM has strong opinions about how features fit into the
  substrate; "it would be nice if…" often turns into "actually no"
  once the architectural cost is named.

## License

AGPL-3.0. Contributions are accepted under the project's AGPL-3.0
license. If your situation requires a formal Contributor License
Agreement (CLA) or Developer Certificate of Origin (DCO), contact
the maintainer before sending a patch. See [`LICENSE`](../LICENSE) for
the full text.

---

_Last updated: 2026-09-05, post-2026-09-05 audit + tool-behavioral-contract map._