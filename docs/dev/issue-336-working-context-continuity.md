# Issue #336 — Omega durable working-context continuity

**Status:** implementation design/acceptance record. **Issue:**
[#336](https://github.com/flowbyte-com/mpm/issues/336). **Baseline:**
canonical main `bc98aa3d856b261d4bc91a289b71bf045db2e150`, tree
`e93185483622cdf4ebdd1f1d4b7990578650a896` (same as installed release when
implemented; no live install/service/policy change is part of implementation).

## Scope

One fixed Omega thread (`project cpj-f2fe1ca0fc4475d6`, `agent omega`, focus
`omega-current-context`) over the existing Stage-1 `continuity_threads` and
`continuity_checkpoints` tables. No new table, column, migration or datastore.
A `read` action returns only the current checkpoint named by
`continuity_threads.last_checkpoint_id`; a `replace` action atomically appends
one bounded compact checkpoint and advances the thread pointer under a required
`expected_revision` compare-and-swap. The `continuity_checkpoints` ledger is
append-only history and only the current checkpoint is served.

## Typed compact content

- `objective` <=200 bytes (checkpoint headline).
- `verified_baseline`, `next_actions`, `authority_references`, `blockers`,
  `evidence_references`, optional `hypotheses` bounded arrays; references are
  allowlisted `mpm://` pointers or `https://` URLs.
- `active_commissions`: typed entries with status plus optional message_id,
  receipt, idempotency_key, target, reply_to, subject, body, reason, reference,
  model, variant. Pending recovery entries require an idempotency key.
- Total canonical content <=4096 bytes; oversize is refused (`oversize`) with
  no silent truncation. 500–1000 tokens is a guideline, not a truncation
  target.

## Atomicity, CAS and idempotency

- One `WithTx` transaction: project/live check, fixed thread resolution (lazy
  creation only on first replace with expected_revision=0), checkpoint insert
  (recording pre-increment revision and supersedes pointer), revision-checked
  thread update, read-back of both rows before commit.
- Deterministic checkpoint id `ck-<first 16 hex sha256(thread_id + NUL +
  idempotency_key)>` provides retry-safe idempotency without a new column.
  Identical retry returns the original checkpoint/revision with
  `duplicate:true`; changed content/expected_revision is
  `idempotency_conflict`; stale expected revision is `revision_conflict`.
  Conflicts carry typed current revision/checkpoint/age.
- Concurrent writers produce one winner; injected failure between checkpoint
  insert and thread update rolls both back; retry after rollback succeeds.

## Recovery and reconciliation

Write-through happens at meaningful transitions, not every turn. Before an
outgoing side effect, `replace` records a durable `pending_send`,
`pending_reply` or `pending_activation` entry carrying the exact stable
idempotency key and retry envelope (target/message/reason/subject/body/
reference/model/variant as applicable). After an abrupt loss:

1. `read` returns the current checkpoint only; inspect pending entries.
2. Replay the exact stored operation with its stored key/envelope through the
   existing fixed-scope gateway operations. Pigeonhole send/reply and activation
   request return the original durable `msg-`/`req-` receipt with
   `duplicate:true` and create no duplicate operation; conflicting key reuse is
   refused. If the crash occurred before the side effect, the same replay
   performs it exactly once.
3. Replace the checkpoint with the resolved ids/status and reconcile recorded
   ids against live MPM (`omega_pigeonhole_check`/`omega_activation_status`/
   `omega_list_work`) and GitHub evidence. Surface unresolved drift as a
   blocker; never treat stale context as authority.

Recovery tests cover crash before/after send and activation, including lost
responses/receipts, exact readback/retry behavior and no duplicate rows.

## Gateway surface and audit

Two strict allowlisted operations: `omega_working_context_read` and
`omega_working_context_replace` (backend `mpm_continuity` read/replace). Fixed
Omega/project identity is trusted launch config; caller identity/thread
overrides and unknown fields are refused before any backend call. Working
context never authorises commissions, activations, merges, launches or scope
changes. Gateway audit is metadata-only (`working_context_read` /
`working_context_replaced`, timings, byte counts, OK/refusal category),
never content/objectives/bodies/references/keys/checkpoint ids. Replace is
annotated non-read-only, non-destructive, idempotent.

## Deployment (separate operator approval)

1. Merge after independent Charlie review and green exact-head CI.
2. Install the approved release; no live context/policy/registry change is
   performed by implementation. Stage-1 tables already exist, so no migration.
3. Operator adds `omega_working_context_read` and
   `omega_working_context_replace` to the deployed gateway's explicit
   `permitted_operations`, runs `mpm gateway doctor`, restarts the gateway and
   refreshes the connector/plugin tool schema from `tools/list`.
4. Run the approved recovery smoke test on disposable or approved data; keep
   `max_inflight=1` and all existing activation limits unchanged.
5. Rollback removes the two operations and restarts; checkpoint rows remain
   harmless append-only history.
