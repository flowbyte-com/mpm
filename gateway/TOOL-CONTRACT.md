# TOOL-CONTRACT

The public surface is an **exact allowlist**. Nothing else is registered:
`tools/list` cannot leak the backend inventory, and `tools/call` of anything
outside the allowlist fails at the MCP layer before any backend call.
Every schema uses `additionalProperties: false`; all limits are enforced
before anything reaches the backend. `[ACCEPTED mechanism]`

 > **Status legend.** `[ACCEPTED]` = present at the RCN-002 baseline
> `fd611b3`. [IMPLEMENTED — RCN-003B1-O] = delivered in this change per
> RCN-003 §07 and the B1 handoff; the `omega_*` operations below are now
> callable through the launcher-mediated stdio transport.
>
> All operations execute under the fixed institutional identity
> `omega` / `cpj-f2fe1ca0fc4475d6` / `omega`. Caller input cannot select,
> override or impersonate an identity; tunnel IDs, session IDs, `_meta`
> fields and model-supplied identifiers are correlation only, never authority.

## Accepted surface — five logical-read operations `[ACCEPTED]`

### `mpm_search_memories`
- args: `query` string required (1–300 chars at the pilot limit); `limit`
  integer 1–25 (default 10).
- maps to: `mpm_memory` / `query` with
  `{query, limit, scope:"local", projection:"summary"}`.

### `mpm_get_memory`
- args: `id` required, `^[A-Za-z0-9_-]{1,128}$` (rejects `../`, `/`, spaces,
  aliases).
- maps to: `mpm_memory` / `show` with `{memory_id:id, projection:"summary"}`.
- the legacy `memoryId` alias is deliberately **not** accepted.

### `mpm_search_decisions`
- args: `query` required; `limit` as above.
- maps to: `mpm_decisions` / `query` with `{query, limit}`.
- single-token FTS terms match reliably; multi-token phrases follow backend
  FTS semantics (adjacent/phrase matching may exclude).

### `mpm_get_decision`
- args: `id` required (same charset rule).
- maps to: `mpm_decisions` / `show` with `{id}`.

### `mpm_search_lessons`
- args: `query` required; `limit` as above.
- maps to: `mpm_lessons` / `search` with `{query, limit, projection:"summary"}`.

**Result envelope** (all successful operations):
`{success, operation, backend_tool, backend_action, result}`. Errors are MCP
error results with a bounded generic message; raw backend text never reaches
the caller or the audit log.

## Expanded read allowlist — RCN-003B1 target [IMPLEMENTED — RCN-003B1-O]

Reads cover the **complete selected institutional store** under the exact
allowlist — not unrestricted database/file access and not project-scoped
enforcement (there is no project ACL; conversational project context is a
relevance/navigation hint only). Operations are named `omega_*`; each maps
to one explicit `(tool, action, params)` backend call with strict schemas.
Tool annotations are descriptive metadata, not authority.

| Operation | Backend facility | Constraint |
|---|---|---|
| `omega_get_context` | `mpm_context read_wake_context` (compact), `read_directives`, `recent_activity`, bounded `contextual_*` | No full projections; no secret directives; use non-marking reads (peek, not consume) |
| `omega_search_memories` / `omega_get_memory` | `mpm_memory query/show` | Summary only; no `save/patch/promote/challenge/commit_milestone` |
| `omega_search_decisions` / `omega_get_decision` | `mpm_decisions query/list/show` | `list` preferred for status; no mutations |
| `omega_list_theories` / `omega_get_theory` | `mpm_theories list/show/query` | Pending/resolved filtering; no `propose/resolve` |
| `omega_search_lessons` / `omega_get_lesson` | `mpm_lessons search/list/show` | Trusted lessons only |
| `omega_list_lesson_proposals` | narrow pending-proposal read (ADAPTATION) | If required; no `propose/promote` |
| `omega_list_evidence` | `mpm_evidence list` | Requires `artifact_id` **and** `artifact_type`; no global listing; no `add` |
| `omega_search_references` / `omega_get_reference` | `mpm_references search/read/list` | Read source document, not just the search summary; no `add/import` |
| `omega_list_work` / `omega_get_work` | `mpm_work list/show/history` | No `create/update/complete/note/archive` |
| `omega_assignment_inbox` / `omega_assignment_show` | `mpm_assignment inbox/show/history/tree/lineage` | Read-only; no delivery/claim/complete/handoff |
| `omega_handoff_list` / `omega_handoff_read` | `mpm_handoff list/read` | `mark_read` must be false; no `write/shred` |
| `omega_pigeonhole_check` / `omega_pigeonhole_read` / `omega_pigeonhole_history` / `omega_pigeonhole_sent` / `omega_pigeonhole_conversation` | `mpm_pigeonhole` query verbs | Non-destructive check; `check` supports `state=unread` (and exact read/ack states) and is bounded below the MCP spill threshold with cursor continuation; `read` records first read only; bounded pagination |
| `omega_pigeonhole_ack` | `mpm_pigeonhole` / `ack` | Explicit, idempotent exact-message acknowledgement addressed to fixed Omega in the fixed project; requires explicit operator opt-in in `permitted_operations`; no project/address/recipient overrides |
| `omega_skills_list` / `omega_skills_read` / `omega_skills_verify` / `omega_skills_files` / `omega_skills_read_file` | `mpm_skills` read verbs | Bounded package reads; no execution |
| `omega_resolve_pointer` | `mpm_resolve` / `show` | Whitelist `mpm://memory\|work\|lesson\|theory\|blob`; decision IDs via `mpm_decisions show`; no arbitrary URLs/paths |

**Backend invariant:** `MPM_EXPOSE_ALL_TOOLS=1` must be present on the
approved backend for the expanded read surface. It is set in the accepted
child environment; `mpm gateway doctor` and acceptance must verify it
explicitly and fail closed when absent. `[ACCEPTED env]` /
`[IMPLEMENTED — doctor verifies]`

**Readiness:** an end-to-end authorised read through the MCP surface is
required before MCP readiness is reported; liveness (`/healthz`) alone is
insufficient. [IMPLEMENTED — RCN-003B1-O]

## Narrow write operations — deferred, not B1 `[DEFERRED / implemented]`

`omega_pigeonhole_send`, `omega_pigeonhole_reply` and opt-in
`omega_pigeonhole_ack` are implemented on the reviewed correspondence surface
with fixed Omega sender/recipient scope, bounded inputs, idempotency and audit
outcomes `correspondence_sent` / `correspondence_replied` /
`correspondence_acknowledged`. `omega_pigeonhole_ack` is never enabled by an
empty or baseline allowlist; the operator must explicitly add it to
`permitted_operations`. `omega_skills_save` remains deferred. Do not treat
undeclared operations as available.

## Bounded remote activation — issue #317 [IMPLEMENTED]

The activation operations extend the exact allowlist (with the operations above
and the two working-context operations in the next section, 30 operations before
§381 `omega_logs`, 31 total):

| Operation | Backend facility | Constraint |
|---|---|---|
| `omega_activation_request` | `mpm_activation` / `request` | Fixed trusted Omega/project identity; `target` must be a valid bounded agent label (1..64 bytes matching `[A-Za-z0-9][A-Za-z0-9_.-]*`), explicitly on the configured correspondence recipient allowlist (any added label such as `bravo`/`delta`/`echo`/`gamma`/`operator` requires explicit operator addition; no target is added implicitly) and must not be `omega` (case-insensitive); exact pending Omega-sent message provenance is checked transactionally by the backend. Optional `model` + `variant` must be supplied together and match an exact locally armed operator-approved pair for that target; omit both for the target default. No sender/address/project/owner/session/epoch/receipt/workspace/agent/provider/prompt overrides or unknown fields. Refusals write no activation row. |
| `omega_activation_status` | `mpm_activation` / `status` | Read-only; only optional `req-<16 hex>` `receipt`. Omit receipt for pilot readback (enabled/disabled, effective_enabled, expiry `expires_at`/`expired`/`time_remaining_seconds`, `unlimited_launches`, policy validity, limits, counters/budget and approved targets/model+variant choices/defaults — never workspace/agent/prompt/binary/env). With a receipt: exact request identity/state/epoch, requested/selected/effective settings, bounded attempt records, latest exact attempt/owner/native session id, truthful queued dispatch `barriers`/`barrier` (including `expired`) plus separate new-request `admission_barriers`/`admission_barrier` (including `expired`; queue saturation at `>= max_queue` and lifetime-budget saturation at `requests_admitted >= max_total_launches` are admission barriers, not false dispatch blocks at equality; dispatch `budget_exhausted` mirrors the claim fence once launches reach the cap or admitted requests exceed it; explicit time-bound unlimited-count mode omits budget-unset/exhausted barriers while the finite expiry bound remains; legacy empty selections resolve the current default), and `completion_scope:"native_session_outcome_only"` with `commissioned_work_verified:false`. |

Local operator authority is separate and CLI-only: `mpm activation arm`,
`mpm activation status` and `mpm activation disarm` (see MPM SPEC §6.22). The
gateway never exposes enable/disable/config/budget-reset, arbitrary model
choices, reasoning parameters, provider/env/credential/workspace/prompt/agent
overrides, occupancy release/reconcile, direct spawn or automatic retries.
Queued barriers surface disabled, occupancy, caps/interval, policy/selection
availability, registration, queue and budget blocks honestly; process/native
session success never marks commissioned work verified. Audit outcomes
`activation_requested` and `activation_status` are metadata-only; no choices,
receipts, native session ids, workspace paths, reasons, bodies or prompts are
logged.

## Restricted remote Bash — issue #327 [IMPLEMENTED]

The remote Bash operation extends the exact allowlist (30 operations before
§381 `omega_logs`, 31 total, with the operations above and the two
working-context operations):

| Operation | Backend facility | Constraint |
|---|---|---|
| `omega_bash_run` | gateway-local restricted runner (no backend mpm-mcp call) | Fixed Omega/project identity from trusted config. Accepts only an operator-approved workspace **label** and a bounded command string. No remote enable/disable/status/history/policy/permissions/limits/timeout/identity/path override or unknown field is accepted. Execution requires local operator enablement (separate from local `mpm bash on|off`; default off, including after restart), a verified privileged host-identity helper service enforcing the dedicated host-kernel non-login OS identity and host-observed ownership, and a successful nested bubblewrap isolation probe; otherwise it fails closed with a bounded refusal. |

The helper (`mpm-gateway _remote-bash-helper --config <root-owned-host-config> --allowed-uid <gateway-uid> --allowed-gid <gateway-gid>`) serves `remote_bash.worker_helper/helper.sock`. `SO_PEERCRED` authenticates only the gateway-service transport; the helper independently enforces root-owned operator enablement (`worker_helper/state/state.json`, 0700/0600 root-owned, volatile default off on missing/invalid state or reboot) and mandatory private redacted history (`history_dir/history.json`, default `/var/lib/mpm-remote-bash-helper/history.json`, separate root-owned 0700/0600 directory, latest 1000 across restarts/reboots, protected pre-execution audit, refusals/failures/timeouts, no raw output/secrets/duplicate records) even for same-UID socket peers. It validates trusted root ownership and safe modes/parent paths of its config, executable, socket/helper directory, executable dependencies (`bwrap`/`bash`/`id`), `/etc/passwd`, volatile state and durable history; unsafe prerequisites fail closed in execution, status and doctor. Status/doctor always run the read-only runtime identity/isolation/ownership probe even while disabled and never claim verified readiness if it was skipped or failed; only root (helper and root/sudo operator CLI) can read history. It starts the sandbox under the real host-kernel dedicated uid/gid, verifies `/proc/<pid>/status` and mode-appropriate host-observed probe-file ownership (sandbox workspace or home-mode operator-home file; failed probes clean up their disposable files), and fails closed for missing/unverifiable separation, gateway-service UID/GID, workspace/home failures or namespace-only mapping. The nested sandbox binds only the selected operator-approved workspace at `/workspace`, unshares all namespaces (no network), clears the environment, and runs under the configured dedicated host uid/gid. Output is bounded and returned but never persisted. Disabling (root operator `off`) cancels active helper work and descendants. Gateway audit records only the allowlisted metadata outcome `remote_bash_run` and never command/output/workspace-path content. Local operator control is separate CLI-only and root/sudo in helper-managed mode from a verified root-owned staged executable: `sudo <staged-release>/bin/mpm-gateway remote-bash on|off|mode sandbox|home|status|history`, plus the stable root-owned routine entry point `sudo mpm-omega on|off|status [--json]` installed at `/usr/local/bin/mpm-omega` by verified `remote-bash provision|refresh` (reuses the same helper controls and canonical root policy `/etc/mpm-gateway/remote-bash-helper.json` + validated `managed.config_path` canonical-config binding; `on` fails closed unless helper lifecycle/mode/prerequisites are verified, `off` works safely when prerequisites fail, mode remains the independent `remote-bash mode sandbox|home` control; see MPM SPEC §6.25). Mode is independent of enablement; absent/invalid mode state is sandbox/fail-closed, switching cancels active work (`mode_changed`), and home mode derives its validated target from the root helper's allowed uid/gid + `/etc/passwd`, binds only the operator home RW plus the approved workspace under the operator UID/GID with the same no-network/cleared-env/no_new_privs/zero-capability nested isolation, and exposes all operator-user readable/writable home files (config/credentials/keys/gateway DB/audit) with the documented indirect-elevation limitation; status/doctor show enabled/mode/mode_valid/effective/mode timestamps/blockers/home target and history/audit carry bounded mode where known; effective reports sandbox/home only when enabled and prerequisites plus the real probe are verified, otherwise disabled. Existing explicit `permitted_operations` lists do not gain the operation automatically; after an approved release installation the operator adds `omega_bash_run`, configures `remote_bash` including the root-owned durable `history_dir`, explicitly provisions/refreshes the root-owned helper binary, stable `mpm-omega` entry point, config and unit from a verified release staged in a root-owned non-writable tree with `sudo <staged-release>/bin/mpm-gateway remote-bash provision|refresh --config PATH` (refusing user-writable release trees and co-tampered binary+manifest; preserving existing root policy; enabling/restarting the existing root systemd unit whose `RuntimeDirectory`/`StateDirectory` recreate the root-owned volatile state directory after reboot and preserve durable history), runs `mpm gateway doctor` and restarts the gateway. Missing/stale helper and unit/path mismatch are actionable diagnostics; `mpm start`/`mpm status [--json]` provide the simple recovery/readiness view without auto-elevating.

**Deployment exposure gate:** an existing gateway config with an explicit
`permitted_operations` allowlist does not gain these operations automatically.
After an operator-approved installation, the operator updates that allowlist
to include both names, re-runs `mpm gateway doctor` and restarts the gateway,
then refreshes the published connector/plugin tool schema from the gateway's
`tools/list` output. `setup --adopt-release` preserves the existing
`permitted_operations` list; it never silently widens it.

## Durable Omega working-context continuity — issue #336 [IMPLEMENTED]

Two strict operations extend the exact allowlist (30 operations before §381
`omega_logs`, 31 total, with the operations above):

| Operation | Backend facility | Constraint |
|---|---|---|
| `omega_working_context_read` | `mpm_continuity` / `read` | No arguments. Fixed trusted Omega/project identity and fixed thread focus; non-consuming current-only read (named by `continuity_threads.last_checkpoint_id`), returning typed bounded content plus revision/writer/age/size. No history enumeration, no write, no project/thread creation. |
| `omega_working_context_replace` | `mpm_continuity` / `replace` | Fixed trusted Omega/project identity; requires `expected_revision` CAS and `idempotency_key`; typed bounded `objective`, `verified_baseline`, `active_commissions`, `next_actions`, `authority_references`, `blockers`, `evidence_references`, optional `hypotheses`; 4096-byte total canonical cap with explicit oversize refusal and no truncation. Append-only checkpoint + CAS pointer update in one transaction; identical retry returns original checkpoint receipt (`duplicate:true`); stale revision / conflicting key reuse are typed conflicts carrying current revision/checkpoint/age. No identity/thread overrides, generic write, schema change, delete or datastore. |

Working context is informational, never authority: it cannot authorise a
commission, activation, merge, launch or scope change. Pending send/reply/
activation recovery intents carry the exact stable idempotency key and a
status-specific minimally sufficient retry envelope (validated consistently
with the backend and in parity with the actual gateway operations: pending
send/reply references use the correspondence reference allowlist, and
pending activation targets use the activation target grammar excluding
reserved `omega`; recipient/target allowlists and activation policy/provenance
remain action-time checks), so recovery after a lost response replays the same
operation and receives the same durable `msg-`/`req-` receipt without
duplicates; unresolved drift against live MPM/GitHub evidence is surfaced as a
blocker. Recovery reconciles live evidence and independently established
operator authority before any potentially mutating replay; persisted intent is
not authority, and stale/revoked/ambiguous/unproven authority blocks fresh
action. Gateway audit records only metadata outcomes `working_context_read` /
`working_context_replaced`, never content, keys, references or checkpoint ids.

**Unknown mutating outcome.** A backend/transport error or post-dispatch
cancellation on a mutating call (`omega_working_context_replace`,
`omega_pigeonhole_send`, `omega_pigeonhole_reply`, `omega_pigeonhole_ack`,
`omega_activation_request`) may have committed. The gateway reports this
distinctly as an unknown outcome (`backend_outcome_unknown` audit category)
and instructs exact retry of the same request (same message_id for ack);
callers must never mint a new idempotency key after that failure. Structured `success:false` envelopes
remain confirmed refusals.

**Deployment exposure gate:** existing explicit `permitted_operations` lists
do not gain `omega_working_context_read` or `omega_working_context_replace`
automatically. After an operator-approved release installation, add the two
names, run `mpm gateway doctor`, restart the gateway, refresh the connector/
plugin tool schema from gateway `tools/list`, and run the approved recovery
smoke test. No live context/policy/registry mutation, install, service restart,
provisioning or activation-limit change is part of implementation; `max_inflight`
remains 1.

## Fixed-Omega remote epistemic-compaction wake disposition — issue #347 `[IMPLEMENTED]`

Two strict operations extend the exact allowlist to **30 operations** at that
slice (31 with §381 `omega_logs`), reusing
existing pressure/compaction/wake machinery with fixed trusted Omega identity
(`omega` / `cpj-f2fe1ca0fc4475d6`):

| Operation | Backend facility | Constraint |
|---|---|---|
| `omega_compaction_status` | `mpm_system` / `compaction_wake_status` | No arguments. Fixed trusted project/agent. Read-only canonical pressure gauge plus the newest 10 `cron:epistemic-compaction` wakes with full `wk-<32 hex>` ids, age/staleness (>24h), fired state and durable disposition summary. Never folds/acknowledges/retires/compacts. |
| `omega_compaction_dispose` | `mpm_system` / `compaction_wake_dispose` | Fixed trusted project/agent; exact required `wake_id` (`wk-<32 hex>`); optional `max_batches` 1..8 (default 5). `force` is structurally absent/fixed false; caller identity/force/scope/unknown fields refused before the backend call. Stale (>24h) wake → retired reason `obsolete`, never compacted. Timely wake → one bounded `force=false` `CompactEpistemologyDrain`; synthesis remains PENDING lesson proposals; truthful stop reason/remaining backlog reported under `drain`; durable receipt in wake metadata; repeat same `wake_id` returns `duplicate:true` without another drain; in-progress claim reports `in_progress` without retry. |

Gateway audit outcomes `compaction_status` / `compaction_disposed` are
metadata-only. `omega_compaction_dispose` is mutating: backend/transport error
or post-dispatch cancellation reports `backend_outcome_unknown` with exact
`wake_id` retry instruction (never another id). No generic Bash, force=true,
generic compact, scheduler takeover, requeue/promotion, arbitrary wake
list/resolve, or project/identity expansion.

**Deployment exposure gate:** existing explicit `permitted_operations` lists do
not gain `omega_compaction_status` or `omega_compaction_dispose` automatically;
`setup` writes all 31 reviewed operations, while `setup --adopt-release`
preserves an existing list. After an operator-approved release installation,
back up the config, add the two names, run `mpm gateway doctor`, restart the
gateway, refresh the connector/plugin tool schema from gateway `tools/list`,
and run the read-only status check before the first disposition. The gateway
backend timeout bounds one synchronous drain; a timeout leaves a durable
`in_progress` claim and is not auto-retried.

## Unified read-only diagnostic logs — issue #381 `[IMPLEMENTED]`

One strict read-only operation extends the exact allowlist to **31
operations**:

| Operation | Backend facility | Constraint |
|---|---|---|
| `omega_logs` | `mpm_system` / `logs` plus gateway-local audit merge | Fixed trusted Omega/project identity. Optional `source` (fixed name enum or `all`), minimum `severity`, `since`/`until` (epoch seconds or RFC3339), exact `session`, `limit` 1..25 (default 25), opaque `cursor`. Caller project/agent/sender/path/unit/journal/backend/tool/workspace/max-byte overrides and unknown fields are refused. |

The backend query uses the shared read-only `internal/core/logs` projection.
The gateway merges its own metadata-only audit JSONL under the same
newest-first `(ts desc, source asc, id desc)` cursor and defensively filters
out entries with missing required project/agent/session provenance
(`missing_required_provenance`), foreign-project/foreign-agent/out-of-scope
content (`foreign_scope_omitted`), or non-allowlisted sources, with a truthful
source status. Exact session filtering includes absent session metadata, and
same-timestamp ties are collected before the limit so cursor pages have no gaps
or duplicates. Available sources are
sanitized host metadata `audit` and `watchdog`; fixed-project `activation`,
`coordination` and project/session-scoped `invocations`; and gateway-local
`gateway`. Local-only `mirror`/`update` and fixed journal units return
explicit `denied` statuses (`operator_only`/`journal_local_only`); command
history, privileged helper history and transcripts are never exposed.

Responses are redacted with the shared `safetext` rules, bounded per field and
per source scan, and trimmed so the complete gateway envelope stays below
`max_response_bytes` and 16 KiB (below the 20,480-byte MCP output-policy spill
threshold). Trimming preserves `has_more`/`next_cursor` continuation; invalid
cursors and unknown sources are refused. Audit records only metadata
(`logs_read`) and never log content.

**Deployment exposure gate:** existing explicit `permitted_operations` lists do
not gain `omega_logs` automatically; `setup` writes all 31 reviewed operations,
while `setup --adopt-release` preserves an existing list. After an
operator-approved release installation, back up the config, add `omega_logs`,
run `mpm gateway doctor`, restart the gateway, refresh the connector/plugin
tool schema from gateway `tools/list`, and run a bounded read check.

## Refusal catalogue `[ACCEPTED]`

Unknown operation · backend tool names as operations (`mpm_memory`,
`mpm_system`, …) · unknown fields (including `workspace`, `action`, `scope`,
`projection`, `memoryId`) · wrong types · empty query · missing required
field · bad ID charset · `limit` 0/negative/fractional/string/over-max ·
query over the configured maximum · request JSON over the byte cap · result
over the response byte cap (fail, no truncation) · any direct `serve`
invocation without launcher proof · any HTTP transport · cancellation before
completion · missing or failed audit write · any activation caller override of
identity/project/recipient/session/epoch/receipt/workspace/agent/provider/
prompt · reserved target `omega` (case-insensitive) · model or variant without
its approved pair · target outside the correspondence recipient allowlist ·
invalid/unknown receipt or backend activation refusal · working-context
identity/thread override or unknown field · missing/fractional/negative
`expected_revision` · oversize or malformed compact content (no truncation) ·
stale revision / conflicting idempotency key / backend working-context refusal ·
partial, contradictory or invalid-UTF-8 pending recovery envelope ·
backend/transport failure or post-dispatch cancellation on a mutating call
(reported as unknown outcome with exact-key retry instruction, never a
confirmed refusal) · compaction-wake `wake_id` missing/malformed · non-compaction
wake, unknown wake, future (not-due) wake or corrupt wake metadata/disposition
for `omega_compaction_dispose` · caller identity/project/force/scope/unknown
field or `max_batches` outside 1..8 for either compaction-wake operation.

## Enforcement invariants

- Request path: bounded frame → strict unmarshal → query-length check →
  policy translate → backend call (deadline from admission, concurrency
  semaphore) → response size check → audit → response. A failed audit write
  refuses the request; no result is delivered without it. `[ACCEPTED]`
- Backend failures, garbage output, timeouts and death mid-call surface as
  errors; a respawn serves only the **next** caller-driven request and never
  replays a killed call. `[ACCEPTED]`
- Audit is metadata-only: request ID, transport label, operation, backend
  tool/action, outcome, timing, byte counts and an allowlisted error category.
  The audit row has **no caller identity field**; Omega's identity is fixed in
  trusted launch configuration and the gateway refuses caller-supplied
  attribution parameters. No credentials, queries, message bodies, skill
  contents, retrieved knowledge, raw errors or claimed individual callers.
  `[PRECISION — RCN-003B1-I]`
- "Reads" are logical, not physically read-only: incidental retrieval
  telemetry, access metadata and gateway audit are written by design,
  disclosed and excluded from knowledge-preservation digests. `[ACCEPTED]`
- Fail-closed on config, mode, digest, workspace or DB identity mismatch;
  no secondary authoritative store or replica. `[ACCEPTED synthetic]` /
  [IMPLEMENTED — live mode tested with disposable fixtures only]

## Explicitly out of scope

No `full` projections, no arbitrary pointer following (`mpm_resolve` is
unexposed at head; spill envelopes pass through as opaque strings), no
generic `mpm call` or backend passthrough, no `mpm_system` administration,
no arbitrary SQL/shell/filesystem access or credential reads, no knowledge
writes, no assignment or lease transitions, no decision/theory/lesson
mutation, no skill activation/execution, no remote identity selection, no
remote enable/config/budget-reset for activation, no arbitrary model/reasoning
values or provider/env/prompt/workspace/agent overrides, no project ACL, and
no native HTTP transport in the confined gateway. See RCN-003 §07/§08/§17:
future capabilities are not smuggled in via parameters, and implementation
acceptance grants no live connectivity.
