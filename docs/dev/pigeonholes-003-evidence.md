# Pigeonholes 003 — measured evidence

All artifacts below come from disposable workspaces and disposable database
copies. The production database was not read or written by any measurement
here (one disclosed incident is recorded in
[§6](#6-incident-production-substrate-touched-by-a-smoke-test) and was
reverted).

## 1. Storage inventory (disposable workspace, 003 migration applied)

```
table  agent_orientations
index  idx_agent_orientation_address     (project_id, address)          -- NOT partial
index  idx_agent_orientation_current     (agent_id) WHERE is_current=1 AND withdrawn_at IS NULL
index  idx_agent_orientation_project     (project_id)
index  sqlite_autoindex_agent_orientations_1                            -- PRIMARY KEY (agent_id, project_id)

sentinels: agent_orientation_v1, pigeonholes_v1, pigeonholes_history_v1
```

`agent_orientations` is **absent** from `BaseTables` (so `attachShared`
never broadcasts it) and **present** in `CanonicalMPMSchema` (so a
legitimate dump declaring it restores).

### 1.1 Measured schema delta — fresh disposable databases

Both binaries were run through the fail-closed wrapper (§9) against
separate disposable workspaces under `/tmp/opencode/p003-disposable`, with
disposable HOME/XDG/TMPDIR. No production path was used.

| measure | base `6f4e6030` | head `805a277b` | delta |
|---|---:|---:|---:|
| tables (non-`sqlite_`) | 98 | 99 | +1 |
| **named (explicit) indexes** | 140 | 143 | +3 |
| SQLite autoindexes | 69 | 70 | +1 |
| all indexes | 209 | 213 | +4 |
| migration sentinels | 25 | 26 | +1 |

**Counting conventions must not be mixed.** The incident verification's
"209 indexes" counts **all** indexes including SQLite autoindexes; the
review's "140→143" counts **explicit named indexes only**. Both are
correct for what they count. The three named indexes added by this slice
are `idx_agent_orientation_current`, `idx_agent_orientation_address` and
`idx_agent_orientation_project`; the single added autoindex is the
primary-key index on `(agent_id, project_id)`.

### 1.2 Measured tool-surface inventory

| convention | base | head | what it counts |
|---|---:|---:|---|
| `len(tools.Registry)` | 22 | **24** | substrate entries only; no `mpm_help`, no `mpm_route` |
| Registry + `mpm_help` | 23 | **25** | the compact-surface policy helper's convention; excludes `mpm_route` |
| full MCP `tools/list` (`MPM_EXPOSE_ALL_TOOLS=1`) | 25 | **26** | measured over stdio JSON-RPC: 24 Registry entries plus the `mpm_help` and `mpm_route` closures |

The full-surface figure was **measured**, not extrapolated from the
component counts: a stdio JSON-RPC `initialize` + `tools/list` against
`.build/bin/mpm-mcp` returned 26 named tools, including both
`mpm_orientation` and `mpm_route`. `docs/library/CONTEXT_EXPOSURE.md` now
records all three conventions; its byte and token figures remain the
Sept 2026 measurements and are explicitly labelled as such.

## 2. Query plans (disposable database with the 003 migration applied)

```
resolver: orientation rows
  SEARCH o USING INDEX sqlite_autoindex_agent_orientations_1 (agent_id=?)
  SEARCH p USING INDEX sqlite_autoindex_projects_1 (id=?) LEFT-JOIN

resolver: project liveness
  SEARCH projects USING INDEX sqlite_autoindex_projects_1 (id=?)

resolver: outstanding correspondence count
  SEARCH pigeonhole_messages USING INDEX idx_pigeonhole_outstanding (project_id=? AND recipient=?)

operator: list
  SCAN o USING INDEX sqlite_autoindex_agent_orientations_1          -- bounded by LIMIT
```

Notes:

- the resolver's row read uses the **primary key** index on
  `(agent_id, project_id)`, so the `ORDER BY o.project_id` is satisfied by
  the index itself — no temporary B-tree, no fan-out;
- the outstanding count uses the **same** index as the pigeonhole address
  report (`idx_pigeonhole_outstanding`), so the two counts cannot drift;
- the operator listing scans the orientation table when no agent filter is
  given. The table holds one row per (agent, project) pair and the result
  is bounded by `LIMIT`, so the enumeration is bounded too.

`PRAGMA foreign_key_check` on the disposable database: **0 violations**.

## 3. Surfaces (disposable workspace, real binary)

```
$ MPM_AGENT_ID=charlie mpm orientation resolve --json
{
  "success": true,
  "status": "ok",
  "agent_id": "charlie",
  "project_id": "cpj-aaaaaaaaaaaaaaab",
  "address": "charlie",
  "project_live": true,
  "project_source": "explicit_current",
  "unacknowledged": 0,
  "candidates": [],
  "candidates_truncated": false,
  "retrieve": {
    "tool": "mpm_pigeonhole",
    "action": "check",
    "params": {"address": "charlie", "project_id": "cpj-aaaaaaaaaaaaaaab"}
  }
}
rc=0

$ MPM_AGENT_ID=charlie mpm orientation resolve
orientation: charlie
  project:     cpj-aaaaaaaaaaaaaaab  (source: explicit_current)
  address:     charlie
  outstanding: 0
  retrieve:    mpm_pigeonhole check --project cpj-aaaaaaaaaaaaaaab --address charlie
rc=0

$ MPM_AGENT_ID=nobody mpm orientation resolve --json
{
  "success": false,
  "status": "unknown_agent",
  "agent_id": "",
  "unacknowledged": 0,
  "candidates": [],
  "candidates_truncated": false,
  "retrieve": {},
  "reason": "agent \"nobody\" has no orientation history"
}
rc=1                       # a typed refusal exits 1

$ MPM_AGENT_ID=charlie mpm call mpm_orientation --payload '{"action":"resolve"}'
{"success":true,"status":"ok","agent_id":"charlie", ... }
rc=0

$ MPM_AGENT_ID=nobody mpm call mpm_orientation --payload '{"action":"resolve"}'
{"success":false,"status":"unknown_agent", ... }
rc=0                       # the same convention as mpm_pigeonhole: the CALL
                           # succeeds, the RESULT carries success:false
```

The CLI `--json` object and the MCP result are the **same object**,
compared byte for byte by `TestOrientationCLIMCPParity` for a success and
for a refusal.

## 4. Previous-binary compatibility (measured, disposable copies)

Old binary built from the canonical parent revision `6f4e6030024f28d1cb2afbc7ac6ac1903ce40533`
(`evidence/bin/mpm-previous`). New binary built from the same worktree with
the 003 change. Every run below is against a **copy** of a disposable
workspace.

Reproduce with:

```
MPM_PREVIOUS_BINARY=<path> go test -run TestOrientationPreviousBinaryCompatibility ./cmd/mpm/
```

| measurement | result |
|---|---|
| the old binary answers `mpm orientation resolve` | **no** — `unknown command 'orientation'` (rc=1) |
| the old binary reads the correspondence in the migrated database | **yes** — `pigeonhole check` lists the seeded message (rc=0) |
| the old binary writes the migrated database | **yes** — `pigeonhole send` returns a new message id (rc=0) |
| the new binary then opens and resolves that database | **yes** — the orientation still resolves and the outstanding count is right |
| the old binary's dump carries `agent_orientations` | **yes** — 171,761 bytes |
| the old binary restores a **new-format** dump | **refused** (rc=1) — `Restore rejected (unsafe dump): statement 100: CREATE on unknown table: AGENT_ORIENTATIONS` |
| the old binary restores a **pre-003** dump | **yes** (rc=0) |
| the new binary restores the pre-003 dump, then migrates | **yes** — the table and the sentinel are back, and the resolver works |

**Runtime-only rollback is safe**: the old binary ignores the table it does
not know and carries on with the correspondence.

**Destructive restoration of a new-format dump is not safe**, and it fails
closed: the restore validator refuses the unknown table. The target binary
owns that path. Measured, not assumed.

## 5. Restore (disposable workspace, real CLI)

| measurement | result |
|---|---|
| backup → restore round trip preserves the orientation rows | **yes** — the rows are byte-identical |
| the restored configuration **resolves** | **yes** — `project_id` and `address` match, and the outstanding count is 1 |
| the correspondence survives the same round trip | **yes** |
| `PRAGMA foreign_key_check` after the restore | **0 violations** |
| a pre-003 dump restores and the next open applies the migration | **yes** — the table and the `agent_orientation_v1` sentinel are back |
| an orphaned orientation row (project id that does not exist) | **refused** by the restore's foreign-key check (rc=1) |

## 6. Incident: production substrate touched by a smoke test

At 10:14:14 local time on 2026-12-02, two shell commands that were meant
to run against a throwaway workspace ran against the **production**
substrate, because the disposable workspace had been exported under the
variable name `WS` while the MPM workspace selector is `MPM_WORKSPACE`.
The two commands inherited no workspace override and MPM resolved its
workspace by the documented fallback chain
`MPM_WORKSPACE → $HOME/.mpm → CWD`.

### 6.1 What was written

| artifact | value |
|---|---|
| `projects` row | `cpj-0123456789abcdef` |
| `agent_orientations` row | `('alpha', 'cpj-0123456789abcdef', 'alpha', is_current=1)` |
| `schema_migrations` row | `agent_orientation_v1` |
| schema objects | `agent_orientations` + 3 indexes + the primary-key autoindex |

A sweep of all 100 tables for rows in the incident window and for any
reference to the test project found **no other rows**. The audit log's
newest entry predates the incident, so no audit row was written.

### 6.2 What was NOT touched

- the live correspondence project `cpj-f2fe1ca0fc4475d6` and its two
  messages (`msg-3d1ff4cf4fa47c08`, `msg-63fd8b1e7470c834`). Both messages
  were already **read and acknowledged** long before this incident, and
  they remain so; no read, acknowledgement or body was changed by the
  incident or the revert.
- every other row of the production database;
- the installed binaries — nothing was installed or replaced.

### 6.3 The revert

A WAL-consistent snapshot was taken first through SQLite's backup API
(`/tmp/opencode/mpm-production-incident/`), then one transaction with
`PRAGMA foreign_keys=ON`:

```sql
DROP TABLE IF EXISTS agent_orientations;
DELETE FROM schema_migrations WHERE id = 'agent_orientation_v1';
DELETE FROM projects WHERE id = 'cpj-0123456789abcdef';
```

### 6.4 Verification after the revert

| check | result |
|---|---|
| `sqlite_master` objects matching `%orientation%` | 0 |
| `schema_migrations` rows with `id='agent_orientation_v1'` | 0 |
| `projects` rows with the test id | 0 |
| `projects` total | 1 (the live project only) |
| `PRAGMA foreign_key_check` | 0 violations |
| `PRAGMA integrity_check` | `ok` |
| `pigeonhole_messages` for the live project | 2 (unchanged) |
| 14-column correspondence digest | `183f48651677d398c34a356562bb97643601c3c5f32feb90fd772d81c0de6f58` — unchanged |

### 6.4.1 Independent verification and its limitation

Bravo independently verified the recovery; the full report is
`/home/v/incident-evidence/pigeonholes-003/INCIDENT-VERIFICATION-REPORT.md`
and the PR comment `7347150471`.

- The schema inventory equals the independently recorded Pigeonholes 002
  state (25 migration sentinels, 98 tables, 209 indexes including
  autoindexes), `integrity_check = ok`, `foreign_key_check` = 0.
- The complete 14-column correspondence digest is byte-identical across
  the P002 pre-update dump, the preserved incident backup and recovered
  production. Both messages are read and acknowledged: the request was
  read by `charlie` at 2026-12-01T12:54:14Z and acknowledged at
  12:54:18Z; the reply was read by `alpha` at 13:26:54Z and acknowledged
  at 13:28:24Z — all many hours before this incident.
- No orientation artifact, no test project row and no orphaned reference
  remain. The preserved backup contains the incident artifacts and is
  explicitly a **post-incident / pre-revert** snapshot — it is **not** a
  pre-incident backup.

**Limitation:** exact whole-database byte equivalence to the instant
before 10:14:14 cannot be reconstructed, because no full pre-incident
snapshot exists. A clean `integrity_check` is not historical proof. The
recovery conclusion rests on schema identity, the unchanged correspondence
digest, the preserved post-incident snapshot and the absence of residual
artifacts — not on a hypothetical full comparison.

The production database is back to its **pre-003** state, so the
`agent_orientation_v1` migration will apply cleanly once the slice is
merged — the correct sequence for an unmerged slice.

### 6.5 The guard applied afterwards

No MPM binary from this worktree is run without an explicit
`MPM_WORKSPACE` in the same command, and the disposable-workspace
variable is now named `MPM_WORKSPACE` itself, so a missing prefix is a
missing variable rather than a silently different one.

**No Go test in this slice ever touched the production database** — the
harness uses `testenv.WithExtra(t, "MPM_WORKSPACE="+ws, …)` throughout, and
every restore and previous-binary measurement runs against a
`t.TempDir()` copy.

## 7. Acceptance scenarios (independent OS processes, disposable databases)

| scenario | test |
|---|---|
| A — historical correspondence | `TestOrientationScenarioAHistoricalCorrespondence` |
| B — outstanding correspondence | `TestOrientationScenarioBOutstandingCorrespondence` |
| C — ambiguity and configuration lifecycle | `TestOrientationScenarioCLifecycle`, `TestOrientationScenarioCAmbiguity` |
| D — framework independence and concurrent distinct agents | `TestOrientationScenarioDFrameworkIndependence` |
| E — non-consumption | `TestOrientationScenarioENonConsumption` |

A **static** guard also pins the harness itself:
`TestOrientationDoesNotTouchTheProductionWorkspace` reads the source of
every subprocess helper in this slice and requires that each function
which starts a process pins `MPM_WORKSPACE`. A subprocess without an
explicit workspace resolves to `$HOME/.mpm` — the production substrate —
through the documented fallback chain, so a helper that can launch the
binary without one is the defect that caused the incident in §6.

The guard's negative control was demonstrated: renaming the override in
one helper makes it fail, and the rename was reverted immediately.

```
--- FAIL: TestOrientationDoesNotTouchTheProductionWorkspace
    orientation_previous_binary_test.go: orientationPreviousRun ... starts a process
    without pinning MPM_WORKSPACE.
```

These are subprocess-level tests: they do **not** claim a real model or
framework execution.

## 8. Gates

**Execution-tree attribution (corrected).** The local gates below were
executed on the **implementation commit** `8862a24726150ab135a9a9f33a51d0a720d7cfd7`
(tree `6f5dffb3eae33a6e83ff53e0184a4b99bfe6dc87`) in the isolated worktree
`/home/v/projects/mpm-pigeonholes-003-wt` — the `make build` line in the
gate log stamps `buildinfo.Commit=8862a247…`. An earlier version of this
record attributed them to `1d60f00f`; that was inaccurate. The two
follow-up commits (`1d60f00f`, `805a277b`) changed documentation only.
Exact-head CI (`46877896541`) ran on the final approved head
`805a277bbdfc371a1a2516a319af8ad7a251f6e3` (tree
`2099cae72b95c68d8442d15d6b6df8cc776f1cae`) and all three jobs passed.

| gate | command | result |
|---|---|---|
| build | `make build` | **PASS** — six binaries in `.build/bin` |
| full test | `make test` | **PASS** (exit 0) |
| race | `make test-race` | **PASS** (exit 0) |
| vet | `go vet ./...` (root), `go vet -tags fts5 ./...` (internal/core, internal/core/tools) | **clean** |
| lint / audit | `go run ./cmd/mpm-lint --gate` | **PASS** |
| docs | `python3 scripts/docs_check --base main` | **OK** — 13 checks, 0 review items, 0 errors |
| nested tools | the `internal/core/tools` suite (full registry, dispatcher parity sweep, compact surface) | **PASS** |
| agent installation | `make test-agent-installation` | **PASS** — 482 tests collected (floor 300) |
| migration / restore | the restore suite: round trip, pre-003 dump → migration, orphan refusal, shared-schema absence | **PASS** |
| Pigeonholes 001/002 regressions | included in `make test` and `make test-race`, plus the previous-binary measurement | **PASS** |
| previous-binary measurement | `MPM_PREVIOUS_BINARY=<path> go test -run TestOrientationPreviousBinaryCompatibility ./cmd/mpm/` | **PASS** |
| golangci-lint | `make lint` | **NOT EXECUTED** — golangci-lint is **not installed** on this host. Not passed, not failed. |

### The full test suite

`make test` — every package green, including the two nested modules:

```
ok  github.com/flowbyte-com/mpm-core            585.083s
ok  github.com/flowbyte-com/mpm-core/tools       177.501s
ok  github.com/flowbyte-com/mpm-core/orientation    (cached)
ok  github.com/flowbyte-com/mpm-core/pigeonhole   (cached)
ok  github.com/flowbyte-com/mpm/cmd/mpm          635.364s
ok  github.com/flowbyte-com/mpm/cmd/mpm-mcp      306.299s
ok  github.com/flowbyte-com/mpm/internal/testenv   4.926s
… (scheduler, critic, telemetry, buildinfo, scripts, bench)
[test-agent-installation] collected 482 tests (floor 300)
TEST_EXIT=0
```

`make test-race` — the canonical pre-merge gate, with the race detector:

```
ok  github.com/flowbyte-com/mpm-core            659.179s
ok  github.com/flowbyte-com/mpm-core/tools       196.988s
ok  github.com/flowbyte-com/mpm-core/orientation    4.381s
ok  github.com/flowbyte-com/mpm/internal/testenv  47.768s
… (cmd/mpm, cmd/mpm-mcp, scheduler, critic, telemetry, testenv, tools, scripts, bench, agent-installation)
RACE_EXIT=0
```

### The lint gate, measured rather than asserted

`mpm-lint --gate` PASSes. Every **zero-tolerance** class is at 0:

| class | actual | class | actual |
|---|---:|---|---:|
| `sql-built` | 0 | `closes-no-close` | 0 |
| `go-detached` | 0 | `closes-rows-discarded` | 0 |
| `imports-forbidden` | 0 | `tx-no-rollback` | 0 |
| `fd-no-close` | 0 | `tx-commit-only` | 0 |
| `mu-no-unlock` | 0 | `ctx-in-scope-missing` | 0 |
| `scans-fake-hard-fail` | 0 | `scans-no-check` | 0 |
| `go-unknown` / `fd-unknown` / `mu-unknown` | 0 | `tx-explicit-rollback` | 0 |

The **review** classes are ratcheted to the measured baseline by default
(their threshold is `-1`), so the gate passes them by construction. The
delta against the parent tree `6f4e6030…` was therefore measured
explicitly, by running the same auditor over both trees and comparing:

| class | parent `6f4e6030` | head `1d60f00` | delta |
|---|---:|---:|---:|
| `closes / defer-close` | 231 | 233 | +2 |
| `ctx / ctx-plain-missing` | 811 | 814 | +3 |
| `scans / hard-fail` | 424 | 427 | +3 |
| `sql / sql-literal` | 732 | 734 | +2 |
| `sql / sql-unknown` | 104 | 105 | +1 |

All six new findings are in the three new orientation files
(`internal/core/migration_agent_orientation.go`, `internal/core/orientation.go`,
`internal/core/orientation/store.go`) and every one of them is the
surrounding convention rather than a defect: `defer rows.Close()` on a
row set, a scan error returned rather than swallowed, and parameterised
SQL with a literal DDL constant.

### The docs gate

`docs-check --base main` reports **13 checks, 0 review items, 0 errors**
on the head. The first run of the slice raised one review item — the
managed instruction source changed — and it was discharged by *doing the
documented work* rather than by waiving it: §1.4 of
`agent_installation/mpm-agent-protocol.md` now states the orientation
contract (what the wake field carries, that orientation is not
permission, that it is never inferred, that the launch context is
process-level, and that a refused orientation is reported rather than
guessed around). The commit carries the matching `Docs-Impact:` trailer.

### The tooling that is not installed

`golangci-lint` is not installed on this host, so `make lint` was **not
executed**. It is reported as not executed — neither passed nor failed.
The substitute gates that did run are `go vet` (all three modules) and
`mpm-lint --gate` with the measured delta above.

## 9. Targeted corrections — execution evidence

### 9.1 The restore test now executes

`TestOrientationRestoreOfAPre003DumpThenMigration` used to match
`CREATE TABLE IF NOT EXISTS agent_orientations` while the dump emits
`CREATE TABLE agent_orientations`. It called `t.Skip` and was therefore a
vacuous green. Correcting only the prefix would still have failed,
because dropping matching LINES leaves the multi-line CREATE TABLE body
behind.

The fixture now removes **whole SQL statements**, each consumed from its
first line through its terminating semicolon, and **requires** exactly one
table statement, three index statements, one orientation INSERT and one
sentinel INSERT. A missing or unexpected statement is a `t.Fatalf`, not a
skip. It also asserts that no `agent_orientation` text remains in the
rewritten dump.

The test now asserts, in one run:

- the pre-003 dump restores (rc 0);
- `agent_orientation_v1` applies on the next open (table + sentinel);
- the pre-existing correspondence row survives;
- an orientation configured after the migration resolves to the expected
  project and address;
- `PRAGMA integrity_check = ok` and `PRAGMA foreign_key_check = 0`.

Executed evidence (`evidence/targeted-corrections.log`):

```
=== RUN   TestOrientationRestoreOfAPre003DumpThenMigration
--- PASS: TestOrientationRestoreOfAPre003DumpThenMigration (0.34s)
PASS
```

### 9.2 Workspace isolation — fail-closed manual wrapper

`evidence/bin/run-mpm-disposable.sh` is a small preflight for manual
candidate-binary smoke tests. Before `exec` it requires:

1. an explicit binary path in a designated candidate/worktree location —
   installed binaries under `$HOME/.mpm/bin` are refused;
2. an explicitly supplied `MPM_WORKSPACE` that resolves beneath
   `MPM_DISPOSABLE_ROOT`;
3. rejection of production (`~/.mpm`), the canonical checkout, unrelated
   workspace paths and the allowed root itself;
4. an existing workspace directory and a database that resolves inside
   it;
5. a disposable `HOME`, `XDG_*` and `TMPDIR` pinned beneath the workspace,
   so offline tests cannot reach the operator's real configuration.

Negative controls executed (no candidate binary was pointed at
production):

| case | exit |
|---|---:|
| empty `MPM_WORKSPACE` | 92 |
| `MPM_WORKSPACE=/home/v/.mpm` | 93 |
| `MPM_WORKSPACE=/home/v/src/mpm` | 93 |
| installed binary as the candidate | 91 |
| positive: disposable workspace, candidate binary | 0 |

### 9.3 Workspace isolation — strengthened static guard

`TestOrientationDoesNotTouchTheProductionWorkspace` was narrow: it
checked only for the literal `MPM_WORKSPACE` in functions containing
`exec.Command(`. Charlie demonstrated that it passed a **production
value** and was blind to `exec.CommandContext(`. The guard now:

- recognises **both** `exec.Command(` and `exec.CommandContext(`;
- requires a **recognised disposable pin** — `"MPM_WORKSPACE="+ws`
  (the `t.TempDir()` workspace variable) or `testenv.Env(t)`, which pins a
  temp workspace and HOME by construction;
- refuses a hardcoded absolute workspace path, a bare mention of the
  variable in a comment or an unrelated string, and a `testenv.WithExtra`
  that does not carry the workspace value;
- inspects the `pigeonRestoreRun` helper in `pigeonhole_restore_test.go`
   as well as the orientation helpers, and excludes the guard's own
   functions (whose negative-control fixtures contain `exec.Command` as
   literal source).

`TestOrientationWorkspacePinNegativeControls` executes the guard's own
predicate against the demonstrated failure modes; all seven cases pass
(`evidence/targeted-corrections.log`).

**This is static inspection and it is not runtime containment.** It
cannot follow a caller's runtime value through a parameter, and it cannot
prevent a manually typed shell command — which is exactly how the
2026-12-02 incident happened. Runtime isolation comes from
`internal/testenv` in the Go suite and from the fail-closed manual wrapper
in §9.2. No new runtime containment subsystem was introduced.

### 9.4 Conversational workflow documentation

§1.4.1 of `agent_installation/mpm-agent-protocol.md` now documents the
operator's chosen **opt-in** workflow: "You are Charlie" at session start
→ `mpm_orientation action=resolve agent_id=charlie` (or
`mpm orientation resolve --agent charlie --json`), retain the resolved
project and address for the session, use the returned retrieval parameters
for "Check", report and ask on a refusal, never configure or revoke from
a session-start instruction, never infer identity from unrelated
conversation, and distinguish explicitly supplied operator context from
automatic identity inference by the substrate. No environment variables
are required. The same contract is mirrored in
`agent_installation/MPM_AGENT_INTEGRATION_SNIPPETS.md`, the OpenCode
adapter README, `docs/dev/pigeonholes-003.md` and `docs/SPEC.md` §6.19.
