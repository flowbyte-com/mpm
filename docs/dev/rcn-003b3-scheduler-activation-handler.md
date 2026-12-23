# RCN-003B3 — scheduler-owned activation handler slice

**Status:** implementation for focused independent acceptance. **Baseline:**
`b687eddac97f8336776d86d841dcec161a788cd4` / tree
`3af9bb74aa7f383de9e6b17e32b767afabea1f91` (canonical integration of PR
#311; installed runtime remains `de9039e9`).

> **Update — controlled agent launch slice:** the production OpenCode
> launcher is now wired through the fixed operator configuration described
> in [`rcn-003b3-controlled-agent-launch.md`](rcn-003b3-controlled-agent-launch.md).
> Activation remains disabled by default; missing/invalid config fails
> closed and claims nothing. The sections below record the preceding
> handler slice and the seam that launcher implements.

This slice wires the existing activation ledger/request/attempt handling
and the real runtime occupancy evidence into the scheduler as the
scheduler-owned `agent_activation` tick handler. It does **not** wire a
production launcher, enable automatic activation, touch the gateway, add a
tool/schema/table, create assignments/leases or perform any live launch,
occupancy or request mutation.

## Disabled by default / no production launcher

- `activation.enabled = 0` (absent) means the handler returns before reading
  requests, occupancy or launcher state. Off is the default.
- The scheduler registers `agent_activation` (in `cmd/mpm-scheduler/main.go`).
  The original handler slice had no production launcher; the follow-up
  controlled-launch slice now builds the production launcher from the fixed
  operator configuration when enabled. Missing/invalid config or binary
  still logs the fault and claims nothing (fail-closed).
- Bounded limits are read from `system_config` per tick (env fallback via
  `GetConfigInt`): `activation.max_inflight` (default 1),
  `activation.min_interval_seconds` (default 60), `activation.max_queue`
  (default 50). Production uses only configured, armed targets: any
  syntactically valid bounded agent label (distinct case-insensitively, with
  `omega` reserved in every case and no fixed target/pair count). The fallback
  remains Alpha and Charlie. Every configured target must use a separate
  canonical worktree path.

## What the engine does (`internal/core/activation_scheduler.go`)

1. **Restart reconciliation first.** Non-terminal requests/attempts are
   reconciled by the durable `(request_id, attempt, native_session_id,
   claim_epoch)` tuple and authoritative runtime evidence. No retry or
   relaunch occurs during reconciliation.
   - `claimed` attempt (launcher not invoked because the running state is
     written first): unambiguous pre-launch recovery → request/attempt
     `failed`, exact-owner occupancy released if present.
   - `running` + probe `active` or `unknown`/error: preserve request,
     attempt and occupancy; report blocked/deferred; neither release nor
     relaunch.
   - `running` + probe `ended`: request/attempt `succeeded`, exact-owner
     occupancy released in the same fenced transaction.
   - `running` + probe `absent`: **ambiguous attempt hard barrier** →
     request/attempt `stale`, occupancy left `occupied` (target cannot be
     blind-relaunched), no auto-retry/reuse.
   - Foreign owner or mismatched `claim_epoch` (fenced): hard barrier with
     no state mutation and no launch.
2. **Eligibility / authoritative identity.** Queued requests are grouped by
   exact `(project_id, target)` from the durable ledger. Target allowlist
   and `ResolveAgentOrientation` with explicit project are checked before
   any claim; unknown/not-registered, withdrawn and ambiguous orientation
   become `unavailable` with typed reason (`not_registered`, `withdrawn`,
   `ambiguous_orientation`) and no attempt.
3. **Occupancy barrier.** A live `activation_occupancy` at the resolved
   address is reconciled through the existing real runtime evidence probe
   (`DefaultOccupancySessionProbe`, exact `session.get` + busy/idle
   semantics from PR #311):
   - `occupancy_active` → temporary blocker, requests stay `queued`
     (deferred, no side effect);
   - `occupancy_unknown` / `occupancy_unverifiable` / `occupancy_fenced`
     → fail-closed `unavailable` reason; for a non-scheduler owner the
     reason is `manual_occupancy_unverifiable` (registration path:
     `mpm_activation action=occupancy_register` with exact owner/native
     session id); occupancy is preserved;
   - verified `absent`/`ended` → stale occupancy released by the existing
     fenced reconciler, then the target may be claimed.
   An unregistered manual session has no occupancy row to prove or probe;
   the runtime-wide occupancy contract requires manual starts to register
   through the existing operator-controlled occupancy path (P3).
4. **Atomic claim, coalescing and caps.** Inside one `WithTx`:
   - re-read queued requests for the project/target and take at most
     `MaxQueue` oldest rows (`activation_requests.state='queued'` with
     epoch fence), mint one caller session id (`ses_mpm…`), write one
     `activation_attempts` row per request (strictly attempt 1,
     `claim_epoch = request.epoch`, exact owner/session), and transition
     each request to `claimed`; write-path read-back assertions run inside
     the transaction. All request IDs are retained; the one session id
     ties the coalesced group to one activation/one launcher call.
   - per-target in-flight (`claimed`/`running` request for same
     project/target) defers;
   - global in-flight cap counts distinct active native session ids and
     defers at `MaxInflight`;
   - `MinLaunchInterval` (global per owner, from latest attempt
     `created_at`) defers;
   - any existing attempt on a queued request is refused as `retry_limit`
     (this slice permits at most one attempt per request; no retry loop).
5. **Pre-launch durable writes and occupancy.** After claim, the handler
   registers occupancy with the exact project/target/owner/session and
   idempotency key `activation:<session>`, then fences request+attempt to
   `running` **before** calling the launcher seam. A pre-launch failure
   (`occupancy_busy`/unverifiable/unknown) becomes request `unavailable`
   with the attempt `failed` and no launch; a fenced running write fails
   closed without launch.
6. **Controlled launcher seam.** `ActivationLauncher.LaunchActivation(ctx,
   ActivationLaunchRequest)` receives only project/target/address/owner/
   session id/request IDs plus the scheduler occupancy id/epoch fence —
   never message bodies, references, commands, models, env or credentials.
   Outcome mapping:
   - `succeeded` → request/attempt `succeeded`, exact-owner occupancy
     released in the same transaction;
   - `failed` → request/attempt `failed`, exact-owner occupancy released;
   - `running` → stay `running`/`occupied`, later ticks reconcile via probe;
   - `ErrActivationLaunchNotStarted` (definitive pre-spawn refusal) →
     request/attempt `failed`, exact-owner occupancy released, no retry;
   - any other error/panic/unknown result → ambiguous attempt hard barrier
     (`stale`/`stale`), occupancy left occupied; no retry.

## Schema representation (no new schema)

The existing S1/S2 tables are used without migration: occupancy ownership
is looked up by exact `(project_id, owner, native_session_id)` instead of
a new `occupancy_id` column; `intended_agent` is the durable request's
`target`; typed reason codes appear in the metadata report/log (the ledger
has no reason column; state is persisted). Coalesced requests share one
owner/session id across their individual attempt rows, so all request IDs
and per-request epochs are retained. Bounded queue depth is enforced as the
per-group coalescing limit (`MaxQueue`) with excess left queued untouched;
refusal of new request creation at queue-full belongs to the request/
gateway surface and is not added here.

## Verification

Isolated tests in `internal/core/activation_scheduler_test.go` and
`internal/scheduler/activation_handler_test.go` cover: coalesced
claim/one launch/all IDs retained; ineligible target/allowlist/withdrawn
orientation; active/unknown/absent/ended occupancy barriers and stale
release; global/per-target caps; minimum interval; bounded coalescing;
launcher failed/error/panic and hard barriers; pre-launch and running
restart reconciliation (active/unknown/absent/ended, file-backed reopen);
epoch-fence mismatch no-mutation; concurrent handler ticks single launch;
disabled-by-default; enabled-without-launcher fail-closed; and the handler
running through a real `Scheduler.Tick` with a controlled fake launcher.

## Out of scope

No live activation enablement, gateway change, live occupancy/request
mutation in this slice, installation, merge, restart, `#306`/`#310` or
unrelated maintenance. The production launcher itself is documented in
[`rcn-003b3-controlled-agent-launch.md`](rcn-003b3-controlled-agent-launch.md).
Fail-closed crash/open-epoch limitation from the runtime evidence probe is
preserved (`active`/`unknown` never releases; exact-owner operator release
remains the explicit path).
