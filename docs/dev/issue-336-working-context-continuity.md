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
  model, variant. Pending recovery entries require a status-specific minimally
  sufficient replay envelope, validated identically by backend and gateway:
  - `pending_send`: `idempotency_key`, `target`, `subject`, and a `body` or
    `reference`; no `reply_to`/`message_id`/`receipt`/`reason`/`model`/`variant`.
  - `pending_reply`: `idempotency_key`, `reply_to`, and a `body` or
    `reference`; optional `subject`; no `target`/`message_id`/`receipt`/
    `reason`/`model`/`variant`.
  - `pending_activation`: `idempotency_key`, `target`, `message_id`, `reason`;
    `model` and `variant` supplied together or both omitted; no `reply_to`/
    `receipt`/`subject`/`body`/`reference`.
  - Pending `pending_send`/`pending_reply` `reference` must use the
    correspondence-replayable allowlist (`memory`, `work`, `lesson`,
    `theory`, `blob`, `assignment`, `handoff`, or `https://`);
    `decision`/`evidence` pointers remain context-only
    (`authority_references`, `evidence_references` and non-pending commission
    references).
  - `pending_activation` `target` must match the activation target grammar
    (`[A-Za-z0-9][A-Za-z0-9_.-]{0,63}`) and exclude reserved `omega`
    case-insensitively; recipient/target allowlists and activation policy/
    provenance remain action-time authority checks.
  - Pending envelope field validation is a replay-safe subset of the actual
    gateway send/reply/activation validation (types, byte bounds, trimming,
    formats, optional combinations, reserved labels), including table-driven
    parity tests and positive exact-envelope replay mapping.
  Partial, contradictory, whitespace-only, control-character or invalid UTF-8
  fields are refused consistently on both surfaces.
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
idempotency key and retry envelope (target/reply_to/message/reason/subject/body/
reference/model/variant as applicable). After an abrupt loss:

1. `read` returns the current checkpoint only; inspect pending entries. A
   persisted intent is informational state, never authority.
2. **Reconcile live evidence and independently established operator
   authority before any potentially mutating replay.** Establish from
   authoritative live sources (operator directives/decisions/approvals,
   assignment/commission state, scope, gateway recipient allowlist,
   registered target orientation, current activation policy/armed choices,
   provenance message state, and live MPM/GitHub evidence) whether the
   recorded intent still belongs to currently authorised scope. Stale,
   revoked, ambiguous or unproven authority blocks fresh action: record a
   blocker and keep the intent unresolved; do not replay it.
3. **Classify outcome separately from authority.** A known committed outcome
   proven by live read-only evidence (durable message id or activation
   receipt/status) is recorded as resolved without replay. A confirmed
   refusal with no durable write may be recorded as refused. An unresolved
   transport result means the outcome is unknown; the stored key is retained
   and no new key is ever minted. An idempotent replay is a potentially
   mutating call, not a read: it may create a new side effect if the original
   did not commit. Therefore it is permitted only after step 2 establishes
   current authority and the scope is still authorised. If the existing
   read-only interface cannot discover the outcome and current authority
   cannot be established, keep the intent unresolved pending authorised
   reconciliation rather than probing with a replay.
4. Only after live reconciliation and current authority, replay the exact
   stored operation with its stored key/envelope through the existing
   fixed-scope gateway operations. Pigeonhole send/reply and activation
   request return the original durable `msg-`/`req-` receipt with
   `duplicate:true` and create no duplicate operation; conflicting key reuse is
   refused.
5. Replace the checkpoint with the resolved ids/status and reconcile recorded
   ids against live MPM (`omega_pigeonhole_check`/`omega_activation_status`/
   `omega_list_work`) and GitHub evidence. Surface unresolved drift as a
   blocker; never treat stale context as authority.

Recovery tests cover crash before/after send, reply and activation, including
lost responses/receipts, exact readback/retry behavior and no duplicate rows;
they also prove stale/revoked/unproven authority produces no fresh
send/reply/activation row and that a mutating transport failure is surfaced
as an unknown outcome requiring exact-key retry, never a new key.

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

Transport/backend errors on mutating calls (`omega_working_context_replace`,
`omega_pigeonhole_send`, `omega_pigeonhole_reply`,
`omega_activation_request`) are reported distinctly as an **unknown outcome**
that may have committed (audit category `backend_outcome_unknown`), with the
instruction to retry the exact same request and idempotency key and never mint
a new key. Read-only backend failures remain bounded `backend_unavailable`
refusals. Structured backend `success:false` envelopes remain confirmed
refusals with no durable write (`correspondence` refusal wording, or
`working context replacement not accepted`).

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
