# Pigeonholes 001 — implementation notes

**Status:** implemented on `feat/pigeonholes-001`, awaiting independent review.
**Design of record:** issue #258 comment `7288539962` (the complete proposal).
**Baseline:** `5791de5451e6e8e38347e6ce4c558fd35967cf51`, tree `77dabdef997601c01f6d04f1c7a523875fb9a7b1`, CI `46438911800`.

This note records what shipped and the decisions that the code, rather than
the proposal, had to make precise.

## Storage

One local-only table, `pigeonhole_messages`, created by the
`pigeonholes_v1` migration in `internal/core/migration_pigeonholes.go`.
The DDL is the proposal's §4 text, transcribed byte-for-byte;
`TestPigeonholesDDLIsByteIdentical` pins its SHA-256. The migration runs
after the project model migration (the `projects` foreign key), inside the
fatal migration transaction, and its sentinel is written last. It is
registered in `CanonicalMPMSchema` so `restore-db` accepts it; it is *not*
in `BaseTables`, so `attachShared` never broadcasts a project mailbox into
the shared schema.

The table is trigger-free: it is a normal restore passthrough table. The
composite `(reply_to, project_id)` foreign key makes a cross-project reply
a storage refusal, not a convention. There is no `deleted_at`, TTL or
content-update column; ack is not deletion.

## Service

`internal/core/pigeonhole` is the single implementation. The CLI
(`cmd/mpm/pigeonhole_cmds.go`) and the MCP tool
(`internal/core/tools/handlers_pigeonhole.go`) both call
`pigeonhole.NewStore`. There is no second mailbox, idempotency comparison
or read/ack guard.

### Send and reply transaction

Each send/reply runs in one `WithTx` transaction and the response is
returned only after COMMIT:

1. The idempotency row `(project_id, sender, idempotency_key)` is looked
   up **before** any liveness refusal. An identical retry returns the
   existing receipt with `duplicate: true`, even when the project has
   since been withdrawn. A conflicting retry returns
   `pigeonhole_conflict`. This is the clarification that project
   withdrawal blocks **new** correspondence, not recovery of committed
   receipts.
2. For a reply, the original is read first; its recipient must be the
   caller, and the project and recipient are derived from it. The original
   is never read or acknowledged by the reply.
3. If no receipt exists, the insert is one statement whose `SELECT`
   requires `projects.deleted_at IS NULL`. **The liveness predicate is
   part of the write**, so a withdrawal that commits first makes the
   insert match no row — it cannot be raced into a new message by an
   application-level read-then-write gap. A withdrawal that commits after
   the insert takes its write lock later, so the ordering is serialised:
   the message was committed before the withdrawal.
4. `ON CONFLICT(project_id, sender, idempotency_key) DO NOTHING` makes a
   concurrent same-key writer converge. A zero-row result re-reads the
   winner by key and applies the same identical/conflict comparison. A
   primary-key (`msg-`) collision is a different error and retries with a
   new id, bounded to five attempts; it is never reported as an
   idempotency conflict.

`TestConcurrentSameKeySendsConverge`, the cross-process concurrency test
and `TestWithdrawalCannotRaceACommittedSend` exercise these paths with a
separate SQLite connection holding the withdrawal transaction.

### Read, ack and check

`read` and `ack` select the row, require `recipient = address`, then run
a guarded `UPDATE ... WHERE read_at IS NULL` (or `acknowledged_at IS
NULL`). The first writer sets the timestamp; a loser reads the winner's
value back, so concurrent callers converge. `check` is a pure bounded
keyset query ordered `(created_at, id)` and never mutates. `address`
reports the project's live flag and the outstanding count.

### Limits and refusals

Subject 1–200 UTF-8 bytes and not whitespace-only; body ≤65,536 bytes; a
body or a reference is required; reference 1–2,048 bytes; idempotency key
1–128 bytes and not whitespace-only; address 1–64 bytes. `check` limit
defaults to 20 and clamps above 100; a negative limit or an invalid
cursor is a usage error. Refusals carry stable codes:
`pigeonhole_invalid`, `pigeonhole_not_found`, `pigeonhole_conflict`,
`pigeonhole_withdrawn`. The CLI prints `{"success":false,...}` in JSON
mode and a stable-code message on stderr in human mode. The MCP handler
returns the same typed `success:false` document.

## CLI and MCP

The command family and action vocabulary are exactly the proposal's.
`mpm pigeonhole check` is correspondence discovery; the existing `mpm
check` engineering-queue command is untouched. Human empty `check` prints
exactly `GTFO`; JSON and MCP return a typed empty array and never that
literal. `mpm wake` accepts `--pigeonhole-project` / `--pigeonhole-address`
and renders the same bounded hint as `read_wake_context`.

## Wake hint

`WakeContextData.Pigeonholes` is always present. Without the explicit
project/address pair it is `checked:false` with an empty `messages`
array. With both, it carries `checked:true`, the outstanding count and at
most three envelopes (id, sender, subject, created_at, reply_to). No body
and no reference are carried, and no read/ack/wake mutation occurs. The
hint is the first field shed by `EnforceSizeLimit` if the 32 KB budget is
exceeded, so it never pushes other wake sections out silently. Supplying
only one of the pair (or using the hint with the compact projection) is a
usage error.

## Durability and backup

Committed rows survive process/session crashes under WAL +
`synchronous=NORMAL`. Power-loss durability is the existing database-wide
decision and is not changed by this slice. `mpm backup`/`restore-db`
carry the table as a normal passthrough table; the restore path disables
foreign keys and checks them at the end, so a reply may be replayed before
its parent. An older dump without the table restores and the next open
adds it. A dump whose reply names another project fails the foreign-key
check.

## Verification

All tests use disposable file-backed databases. The four-process
acceptance test (`cmd/mpm/pigeonhole_cmds_test.go`) runs a real OS process
per session against one database file; it is a subprocess-level
acceptance test and does **not** claim a real model/framework execution.
Additional coverage: before-commit and after-commit/lost-response
boundaries, concurrent same-key sends (goroutines and OS processes),
conflicting retries, concurrent read/ack, withdrawal receipts and new-mail
refusal, read/ack independence, reply direction and correlation,
cross-project reply (service and foreign key), malformed input, cursor
pagination, empty human/structured responses, wake-budget preservation,
backup/restore round trip, reply-before-parent restore ordering,
pre-feature dump restore, and the absence of assignment/wake/handoff
side effects.

Canonical gates are reported in the PR: build, full test suite, race,
vet, lint/audit gates, docs checks, CLI contract tests, MCP registry and
tool tests, the nested tools module, migration/restore tests and the
cross-process acceptance suite.
