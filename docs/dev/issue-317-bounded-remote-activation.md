# Issue #317 — bounded Omega remote activation (implementation report)

**Status:** implementation in focused branch
`feat/issue-317-bounded-remote-activation` on canonical MPM main
`f2064c89f16594c18ced3b95fc434af3b465e80a` / tree
`bab6eee84b1b7bf131ae25c83675fe1a84ba9e71`; focused remediation of
independent REQUEST CHANGES decision `35012c34fa958980` at reviewed head
`8aefe517778419b3f18f0d9e4e02f273b58d7b82`, awaiting fresh exact-head CI and
independent delta review. No merge, installation, deployment, production configuration
change, connector publication, live activation, provider call, service
restart or old-repository archival/deletion was performed.

**Scope:** issue #317 is the canonical continuation of gateway #9. It adds
only the narrow remote activation contract, local operator arming/budget,
optional approved model+native-variant selection, additive selection
provenance migration and trusted wake-context launch/receipt correlation.
It reuses the existing `mpm_activation` ledger, scheduler occupancy/epoch
fencing, OpenCode runtime/launcher, fixed Omega gateway identity,
correspondence recipient allowlist and sealed launcher/pins.

## Operator interface and launch config

Operator-only CLI (not an MCP/tool action; default disabled):

```sh
mpm activation arm --config <activation-launch.json> --max-launches <N> \
  [--max-inflight <N>] [--min-interval-seconds <N>] [--max-queue <N>] [--json]
mpm activation status [--config <activation-launch.json>] [--json]
mpm activation disarm [--json]
```

`--max-launches` is required and bounded 1..1000; defaults are
`max_inflight=1` (1..32), `min_interval_seconds=60` (0..86400),
`max_queue=50` (1..1000). `arm` validates the strict mode-0600 launch config
and atomically writes `activation.enabled=1`, limits, the explicit budget
baseline counts, `armed_at` and the sanitised approved policy snapshot only
(target names plus approved model+variant pairs/defaults; no workspace,
agent, prompt, binary or env) to the existing `system_config` store. `disarm`
sets `activation.enabled=0` only, preserving policy, limits, budget baseline
and ledger/occupancy history; it does not kill an in-flight session. The host
scheduler reads the live launch config each tick and fails closed if its
approved policy or full operator config digest (including workspace, agent,
timeout, prompt or runtime binary) differs from the armed snapshot, or if no
arm snapshot exists, until re-armed.

Config target fields keep `workspace`, `agent`, `timeout_seconds` and optional
`bootstrap_prompt`, and accept either legacy `model` (+ optional `variant`,
normalised to one approved choice with variant `"default"`) or:

```json
"approved_choices": [
  {"model": "provider/model", "variant": "default", "default": true},
  {"model": "provider/model", "variant": "max"}
]
```

Exactly one choice per target is the default. Model and variant are exact
pairs; callers supply both or omit both for the default. Native argv is
`provider/model` for `"default"` and `provider/model#variant` otherwise;
operator/request code never embeds `#` in the model field. The launcher
verifies the native session's exact `model.id`, `model.providerID` and
`model.variant` readback; unsupported/different/missing variant is an
ambiguous fail-closed outcome, never a silent downgrade. No arbitrary
reasoning values or provider/env/credential/prompt/workspace/agent overrides
are accepted.

Budget admission is atomic inside the request transaction and bound to
`max(requests admitted, distinct scheduler launches)` measured relative to
the arm baseline; admission refuses `budget_exhausted`/`queue_full` without
writing a request or epoch row. Claim fencing independently enforces the
same lifetime launch budget.

## Migration and selection provenance

`activation_selection_v1` additively extends the existing activation tables
without changing the pinned S1/S2 DDL:

- `activation_requests`: `requested_model`, `requested_variant`,
  `selected_model`, `selected_variant`, `effective_model`,
  `effective_variant`.
- `activation_attempts`: `selected_model`, `selected_variant`,
  `effective_model`, `effective_variant`.

All columns default to empty strings, so installed legacy rows remain
readable and resolve through the current operator default at claim.
Requested/selected/effective values are persisted on the exact request and
attempt, included in idempotency-key conflict semantics, revalidated against
current operator policy before claim and again in the production launcher
before spawn, and returned in bounded status readback. A policy change
between queue and launch either fails the live-vs-armed config gate closed
(no claim) or marks the stale queued selection `unavailable`
(`selection_unavailable`) with no launch.

## Remote gateway contract

Two reviewed strict-schema operations are added to the gateway allowlist
(25 total with existing read/correspondence operations):

- `omega_activation_request` — `message_id`, `target`, `reason`,
  `idempotency_key`, optional `model`+`variant`. Fixed Omega identity/project
  come from trusted launch config; the target must be on the existing
  correspondence recipient allowlist and is refused if `omega`
  (case-insensitive). The backend transactionally verifies an existing
  pending Omega-sent message in the fixed project addressed to the resolved
  target. No caller overrides (`sender`, `project_id`, `address`, `owner`,
  `native_session_id`, `epoch`, `receipt`, `workspace`, `agent`, `provider`,
  `prompt`) or unknown fields are accepted. Refusals write no activation row.
- `omega_activation_status` — optional `receipt` only. Omit receipt for
  bounded pilot readback: enabled/disabled, policy source/validity, limits,
  budget and approved targets/choices/defaults (never workspace/agent/
  prompt/binary/env). Supply `req-<16 hex>` for exact request identity/state/
  epoch, requested/selected/effective model+variant, bounded attempt records,
  latest exact attempt id/owner/native session id, queued `barriers`/`barrier`
  and explicit completion truth (`completion_scope:
  "native_session_outcome_only"`, `commissioned_work_verified:false`).
  States/barriers are exposed honestly (disabled/refused/queued/running/
  succeeded/failed/stale/unavailable; disabled, occupancy, target/global
  inflight, interval, budget, queue, policy/selection/registration barriers).
  A backend `success:false` refusal remains a gateway refusal and is never
  reported as delivered.

No generic backend passthrough, shell/arbitrary execution, remote
enable/disable/config/budget reset, occupancy release/reconcile, direct spawn
or automatic retry is added. Gateway audit remains metadata-only with
allowlisted outcomes `activation_requested` and `activation_status`; it never
contains workspace/config paths, model/choices, reasons, bodies, prompts or
native session ids.

## Trusted scheduler-session identity correlation

To fix the concrete earlier scheduler-launched Charlie false
manual-session refusal gap without self-assertion, the full wake context
(`read_wake_context` typed JSON result, `GatherWakeContext` payload and
system-prompt prose) now carries an always-present `activation` block
(`matched|none|unverified|ambiguous`). It is derived only by matching the
host adapter-supplied `MPM_PROVENANCE_FRAMEWORK_SESSION_ID` to exact
scheduler-owned `activation_attempts` rows (owner `mpm-scheduler`, matching
request/project/target/epoch) and returns bounded exact
receipt/message/attempt/epoch/state entries. A manual session sees `none`;
missing host identity is `unverified`; conflicting rows or a foreign owner
are `ambiguous`. Caller-supplied receipts/ids are never used. Matched prose
renders `**Activation:** scheduler-launched by mpm-scheduler …`; it grants
only the active commission's existing scope and explicitly does not prove
commissioned work completion (durable agent report/review evidence remains
separate).

## Acceptance and tests

- Core tests cover config/choice validation, legacy normalization, exact pair
  resolution, arm/status/disarm bounds and preserved state, budget baseline
  accounting, sanitized policy snapshots, policy mismatch/corruption fail-
  closed behavior, additive migration/legacy readability, native model/
  variant argv/readback fail-closed cases, scheduler selection grouping/
  effective persistence, budget bounds, stale-selection and handler policy-
  change/re-arm paths, request/status idempotency conflicts, barriers, unknown/
  cross-project receipts and completion truth.
- Wake-context tests cover matched scheduler-owned attempt/receipt links,
  manual/none, missing/unverified, ambiguous/foreign-owner fail-closed, no
  leakage and always-present typed field.
- Gateway tests pin the 25-operation surface, strict fixed identity/target
  allowlist/pair validation/refusals, metadata-only audit outcomes, managed
  setup allowlist and guided config count.
- `release_acceptance/gateway_activation_test.go` drives actual built
  `mpm`, `mpm-mcp`, `mpm-gateway` and `mpm-scheduler` artifacts through the
  real sealed launcher: disposable local CLI arm/status/disarm, sealed gateway
  pilot policy readback, negative controls with no rows written, message
  provenance/consumed/unknown/conflict refusals, disabled/budget barriers,
  re-arm and one real scheduler launch with fake OpenCode readback/report,
  coalesced receipt/session identity and queued max-variant request behind
  budget, exact matched wake-context correlation vs manual `none`, and
  metadata-only audit leakage checks. No provider call or production state is
  touched.

## Verification run (disposable only)

Original head `8aefe517` verification:
- `make build` — all root/gateway binaries built.
- Core/selection/scheduler/wake/tools tests, gateway short+race, `cmd/mpm`
  targeted tests, full `release_acceptance`, `make docs-check` passed. The
  observed pre-existing unrelated `TestBuildConfig_CIWiringForIssue14`
  CI-workflow drift was not modified.

Remediation delta verification (local; exact-head CI tracked separately):
- `go test -tags fts5 ./internal/testenv -run TestNoUnisolatedMPMSubprocess`
  — PASS (guard not weakened; scheduler subprocess env explicitly pins
  `MPM_WORKSPACE`/`HOME`).
- `internal/core/activationlaunch` full package (including
  `TestLoadConfigRequiresRegularNonSymlinkMode0600` for 0600/0644/0640/0400/
  0700/symlink/directory/device/FIFO/unreadable/missing and
  `TestLauncherFreshOperatorPolicyFenceBeforeSpawn` for disarm, live config
  edit, mode change, re-arm policy and settings changes before spawn) — PASS,
  also under `-race`.
- `internal/core/tools` activation tests including queue-saturation admission
  vs dispatch separation (and dispatch still succeeding at equality), legacy
  empty selection default resolution/explicit invalid-default refusal,
  hook-driven transactional re-arm policy/settings regressions and unsafe
  config fallback refusals — PASS, also under `-race`.
- `internal/scheduler` activation tests including deterministic
  policy/disarm/config/selection fence between claim and launch, unsafe live
  config refusal and operator-only config digest mismatch — PASS, also under
  `-race`.
- Built CLI `cmd/mpm` activation tests including 0644/symlink/FIFO/directory/
  device/valid-0600 arm and status paths plus help/option/help-owner/doctor
  targets — PASS.
- Rebuilt release acceptance full package with FTS5 flags, including the real
  sealed `TestGatewayActivationCandidateSealedBoundArmDisarmLaunchStatusAndIdentity`
  — PASS. Gateway short + race suites — PASS. `make docs-check` — OK.
- Remaining boundary: no cancellation of an already-running native session
  or spawned process after the pre-spawn fence; disarm stops subsequent
  claims and preserves truthful state/status, but does not kill in-flight
  work or claim commissioned-work verification.

## Focused remediation delta (review decision 35012c34)

- **Release-acceptance subprocess isolation:** the scheduler subprocess env in
  `release_acceptance/gateway_activation_test.go` now explicitly re-states
  `MPM_WORKSPACE`/`HOME` alongside the isolated child env. Local
  `TestNoUnisolatedMPMSubprocess` passes without weakening the guard.
- **Strict launch-config object:** `LoadConfig` now opens with
  `O_NOFOLLOW|O_NONBLOCK` and validates the opened descriptor (`fstat`) as a
  regular non-symlink file with exact mode 0600 before reading any bytes.
  Symlinks, loose modes, directories, FIFOs and devices fail closed promptly;
  every arm/request/status/scheduler/pre-spawn path shares the loader. Built
  CLI tests cover 0644, symlink, FIFO, directory, device and valid 0600 with
  no unintended enable/launch.
- **Truthful queued status:** `barriers`/`barrier` are dispatch barriers of
  the already-queued request (no false `queue_limit` block at exactly
  `max_queue`); new `admission_barriers`/`admission_barrier` report
  new-request saturation (including `queue_limit` at `queued >= max_queue`)
  plus policy/target/lifetime-budget admission blocks. Legacy empty persisted
  selections resolve the current approved target default exactly as the
  scheduler does; `selection_unavailable` is reported only when no valid
  current default/pair exists. Tests cover both and prove an at-cap queued
  request still dispatches.
- **Current-policy fence and transactional admission:** the production
  launcher captures the armed settings at construction and, before any spawn
  preparation and again immediately before runtime spawn, rechecks current
  pilot enabled/settings, current armed policy/digest, the strict live config
  file matching the claim snapshot, and re-resolves selection against that
  current policy. A disarm, live config edit/replacement/re-arm after claim
  and before launch is refused pre-spawn (request/attempt failed, occupancy
  released, no runtime spawn). `activationRequest` now resolves policy and
  loads pilot settings through its admission write transaction so concurrent
  re-arm cannot commit a request under superseded policy/settings; hook-driven
  deterministic tests prove both. Boundary: this is a pre-spawn fence only;
  once a native session has spawned, `disarm` stops subsequent claims and
  status stays truthful but does not kill or claim to cancel the running
  session, and the coordinator/reviewer must not infer cancellation of
  already-spawned work.

## Production/connector exposure — not performed here

Existing deployed gateway configs carry an explicit `permitted_operations`
allowlist. Installing a later approved release alone does not widen it, and
`mpm gateway setup --adopt-release` preserves that list. After separate
operator approval to install/deploy, the operator must:

1. Add `omega_activation_request` and `omega_activation_status` to the
   gateway config's `permitted_operations` (leaving all existing operations
   intact), run `mpm gateway doctor`, and restart the gateway through the
   approved service procedure.
2. Refresh/re-publish the remote connector/plugin tool schema from the
   gateway's advertised `tools/list` output so the two new schemas are
   exposed; production plugin/manifest changes were not made or operated by
   this implementation commission.
3. Only if separately authorised for a bounded live proof, locally create the
   strict launch config and run `mpm activation arm --max-launches <N>` with
   explicit limits; keep automatic activation disabled by default and use
   `mpm activation disarm` as the local kill switch.
