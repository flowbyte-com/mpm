# RCN-003B3 — explicit operator Bravo/Delta registration and two-session pilot runbook

**Status:** operator runbook only — readiness prepared from source. **Not
executed against the live installation.** This document authorises no live
registration, activation, configuration, budget, credential, service or
deployment change. Each step below is an explicit operator action to be
approved and performed separately.

This runbook covers adding the existing optional targets `bravo` and `delta`
to the operator-controlled activation launch configuration and performing a
reversible two-session pilot. It changes no default: the default configured
pair remains `alpha`/`charlie`; `bravo` and `delta` require explicit config,
explicit gateway recipient permission, explicit orientation identity and an
explicit re-arm. No target, recipient, workspace, model choice, limit or
launch permission is inherited or added implicitly.

## Readiness invariants

- **Strict separate worktrees.** Every configured target must have its own
  existing, canonical, non-symlink worktree path. `Config.Validate` refuses
  equal, nested or aliased workspace paths, and the launcher still checks the
  exact canonical directory and operator project binding before spawn.
  Existing configs that share a worktree must be split before PR #333 is
  installed (see the pre-install ordering below), because after installation
  the pre-change overlapping config is refused by local `activation status`
  and `activation arm` and the scheduler refuses to claim. Disarm only stops
  scheduler claims and pre-spawn launches; it does not block request
  admission, because the request handler resolves the retained armed policy
  snapshot while disabled. A request submitted while disarmed is still
  accepted and queued with a `disabled` barrier and no launch, so senders
  must be quiesced and the queue drained before install.
- **Identity.** The target name must resolve as a live operator-registered
  orientation in the fixed project (`project_id`, `agent_id` = target,
  `address` = target). The target's bootstrap prompt derives only from the
  canonical target (`You are Bravo. Check MPM.` / `You are Delta. Check MPM.`)
  unless the operator configured an explicit prompt.
- **Recipient.** `omega_activation_request` accepts an activation target only
  when it is also on the gateway's explicit correspondence recipient
  allowlist. Adding `bravo`/`delta` means appending them to
  `correspondence.allowed_recipients`; existing recipients stay intact.
- **Model selection.** Each target declares its own operator-approved model
  and native-variant choices with exactly one default. Target choices never
  cross-target: a `bravo` request cannot use an `alpha`-only pair. Omit both
  `model` and `variant` to use that target's default, or supply an exact
  approved pair.
- **Armed policy and caps.** The arm snapshot contains the whole configured
  policy. Re-arming with `alpha`/`charlie` preserved in the config keeps their
  approved choices/defaults unchanged. On re-arm, omitted
  `--max-inflight`, `--min-interval-seconds` and `--max-queue` flags preserve
  the currently armed limits; explicit flags override them. `--max-launches`
  is always required and captures a fresh budget baseline from current ledger
  counts (see rollback and budget note below).
- **No default authority expansion.** Defaults remain disabled activation,
  the `alpha`/`charlie` scheduler fallback, the two-recipient correspondence
  allowlist, unchanged `permitted_operations`, and unchanged caps unless the
  operator explicitly changes them.

## Preconditions and pre-install ordering (before installing PR #333)

Perform this phase with the **currently installed pre-#333 binary**, before
installing the PR #333 release (installation is a separate approval; never
performed by PR #333). Once PR #333 is installed, an activation config with
equal, nested or symlink-aliased `alpha`/`charlie` workspaces is refused by
`LoadConfig`/`Config.Validate`: local `mpm activation status --json` and
`mpm activation arm` fail closed, and the scheduler handler refuses to claim.
Disarm does not prevent request admission: a request accepted under the
retained armed policy snapshot is still queued with the `disabled` barrier
and no launch. Complete the sender-quiesce, queue-drain and disarm ordering
in step 5 before installing PR #333.

1. **Confirm install state.** Confirm whether the running release contains
   the reviewed PR #333 changes. Until a separate approval installs it, this
   runbook is source acceptance documentation only. Capture the pre-change
   evidence in step 2 before installing PR #333.
2. **Capture read-only pre-change evidence with the pre-#333 binary:**
   - `mpm activation status --json` (record enabled, limits, budget, armed
     policy choices and `config_matches_armed_policy`). This command reads and
     validates the current launch config, so the pre-#333 binary is what
     captures the overlapping `alpha`/`charlie` baseline; after PR #333 is
     installed the same command against an overlapping config fails closed
     with a validation error.
   - the gateway configuration's identity, `correspondence.allowed_recipients`
     and `permitted_operations` (record exact values and a 0600 backup);
   - the current activation launch configuration (0600 copy as backup);
   - `mpm orientation list --json` and, for each target, an explicit resolve
     check with `--agent`, `--project` and `--project-dir`;
   - inspect the activation launch config for any equal, nested or
     symlink-aliased workspace paths among configured targets.
3. Confirm the gateway `permitted_operations` already contains
   `omega_activation_request` and `omega_activation_status` from the approved
   issue #317 exposure. Do not widen `permitted_operations` as part of this
   runbook.
4. Inspect `mpm activation status --json` and the scheduler/occupancy ledger
   so no ambiguous attempt or occupied target blocks the pilot. Never
   blind-relaunch an ambiguous attempt; resolve it through the existing
   supported recovery path first.
5. **Quiesce senders, drain the queue and disarm before install.** First
   quiesce all activation request senders (for example hold Omega/gateway
   submission) and make no new `omega_activation_request` calls from this
   point through install, provisioning and any later explicit re-arm. Drain
   or safely reconcile all previously submitted queued requests/attempts
   through the existing supported paths: wait for any active sessions to
   reach a truthful terminal state, resolve ambiguous attempts through the
   existing supported recovery path and never blind-relaunch, and verify the
   activation queue is empty, every active attempt is terminal, and
   occupancy is released. Do not wait for queued requests to be claimed
   while disarmed — the disabled scheduler cannot claim them. Then run
   `mpm activation disarm --json` with the pre-#333 binary still installed
   (safe even if already disabled). `disarm` stops scheduler claims and
   pre-spawn launches only: it sets `activation.enabled=0` and preserves the
   armed policy snapshot, limits, budget baseline and ledger/occupancy history,
   while the request handler has no enabled check and still accepts requests
   under that retained snapshot, returning `success: true`,
   `state: "queued"`, a `disabled` barrier and no launch. If any ambiguity
   remains, the queue is not empty, or it cannot be safely reconciled, hold
   and do not install PR #333. This ordering is required because after
   PR #333 is installed the scheduler refuses to claim under a fail-closed
   config while the retained armed policy snapshot can still admit newly
   submitted requests.
6. **Split shared worktrees before install.** For every configured target
   that shares a workspace with another configured target (on the current
   baseline this is `alpha`/`charlie`), create its own existing canonical
   non-symlink worktree on a distinct branch and update the strict activation
   launch config so each target has its own disjoint canonical `workspace`
   path. Preserve every non-workspace field and approved model choice
   (`agent`, `timeout_seconds`, `approved_choices` or legacy
   `model`/`variant`, `bootstrap_prompt`) unchanged; at least one of the
   previously shared workspace paths must change, and the old identical path
   is invalid under PR #333. Keep the file mode 0600 and validate the split
   config with the pre-#333 binary: `mpm activation status --config
   <split-config> --json` (omit `--config` if edited in place at the default
   path) must succeed with activation still disabled and
   `config_matches_armed_policy=false` until a later explicit re-arm.
   Immediately after validating the split config (and before installing
   PR #333 or making any provisioning edits), create an explicit 0600 backup
   copy of the validated split config (for example `install -m 0600
   <split-config> <split-config-backup>`), record its exact path, and verify
   the copy has mode 0600 and identical content. This is the 0600 split
   pre-provisioning config backup referenced by rollback.
7. **Install PR #333 only under separate approval**, then verify with the new
   binary that `mpm activation status --config <split-config> --json` succeeds
   (no validation error) and shows activation disabled; if the split changed
   the launch config, `config_matches_armed_policy=false` until a later
   explicit re-arm. If it reports equal/nested/aliased paths, complete the
   split before continuing. Do not proceed to provisioning on an overlapping
   config.

## Provisioning steps (operator, reversible)

Use separate operator-owned worktrees; never use `cp -a` on a linked worktree.
Keep branch names distinct and coordinate merges centrally.

1. **Create separate worktrees** for every configured target that will be
   enabled, in particular `bravo` and `delta` (the pre-install split above
   already gave any previously shared `alpha`/`charlie` workspaces distinct
   paths), with distinct canonical paths and separate branches, for example:
   ```sh
   git worktree add <bravo-worktree-path> <bravo-branch>
   git worktree add <delta-worktree-path> <delta-branch>
   ```
   Verify each path with a canonical-path check (no symlink component, not
   equal to or nested inside another target's path). Linked worktrees share
   the registered project binding through the repository's common git dir;
   for a non-git directory register the exact project binding explicitly
   with the operator verb (`mpm assignment bind-project`). Never point two
   targets at aliases of one writable checkout.
2. **Verify or register orientations** for the exact project:
   - `bravo`: agent `bravo`, address `bravo` in the fixed project;
   - `delta`: agent `delta`, address `delta` in the fixed project.
   If absent, configure them with the operator-only orientation verb; never
   re-use or reassign another agent's address. Orientation is correspondence
   identity, not authority.
3. **Edit the strict activation launch config** (regular non-symlink file,
   mode 0600) with the full desired target set. Keep existing `alpha` and
   `charlie` non-workspace fields and approved model choices unchanged
   (`agent`, `timeout_seconds`, `approved_choices` or legacy
   `model`/`variant`, `bootstrap_prompt`), but retain the distinct split
   `workspace` paths from the pre-install split: if `alpha`/`charlie` shared a
   path on the baseline, at least one workspace path must differ from that
   shared value, and restoring equal, nested or symlink-aliased paths is
   refused by `Config.Validate`. Give each of `bravo` and `delta` its own
   `workspace`, `agent`, `timeout_seconds` and `approved_choices` (or legacy
   `model`/`variant`). Every configured target must have an existing canonical
   non-symlink directory, and no pair may be equal, nested or aliased.
   Example shape for one added target:
   ```json
   "bravo": {
     "workspace": "<bravo-worktree-path>",
     "agent": "build",
     "timeout_seconds": 600,
     "approved_choices": [
       {"model": "provider/model", "variant": "default", "default": true}
     ]
   }
   ```
   Do not copy a target's model choices silently; choose the operator-approved
   pair(s) for that target explicitly.
4. **Append gateway recipients** for `bravo` and/or `delta` in
   `correspondence.allowed_recipients`, preserving existing entries and all
   other gateway fields. Keep `permitted_operations` unchanged. Stage the
   edit as a 0600 file and validate the staged file with
   `mpm gateway doctor --config <staged-file>` before replacing the active
   config; `mpm gateway doctor` without `--config` validates only the active
   config. After replacing the active config, run `mpm gateway doctor` on it
   and restart only under a separate approved change window.
5. **Re-arm explicitly** from the local operator host:
   ```sh
   mpm activation arm --config <activation-launch.json> --max-launches <N> \
     --max-inflight 2 --max-queue <existing-or-explicit> \
     --min-interval-seconds <existing-or-explicit> --json
   ```
   - Use `--max-inflight 2` only for the explicitly approved two-session
     pilot; leaving the flag omitted preserves the currently armed value.
   - For the other omitted limit flags the CLI preserves currently armed
     limits; passing a flag overrides only that limit.
   - `--max-launches` is mandatory and re-baselines the lifetime budget
     against current ledger counts. Record the exact value chosen; to keep
     the same remaining budget, choose the previously remaining count, or
     state the deliberate new budget explicitly.
   - `arm` re-enables activation and captures the sanitised policy/config
     digest. It does not kill already-running sessions and does not reset
     ledger or occupancy rows.
6. **Verify before any pilot launch**:
   - `mpm activation status --config <activation-launch.json> --json` reports
     enabled, `config_matches_armed_policy=true`, expected limits and
     `approved_choices` containing every intended target with unchanged
     `alpha`/`charlie` pairs and explicit `bravo`/`delta` defaults. A
     validation error here (for example equal/nested workspace paths) is a
     failed verification, not a healthy status;
   - remote `omega_activation_status` (no receipt) returns the same bounded
     policy/budget readback and no workspace/path/prompt leakage;
   - gateway `tools/list` / connector schema still exposes only the previously
     approved operations.

## Two-session pilot (separate operator approval; not performed here)

1. From Omega, send two distinct exact pending messages addressed to the two
   chosen targets (for example `bravo` and `delta`), using the explicit
   approved recipient addresses. Do not reuse one target or one message.
2. Submit two `omega_activation_request` calls: one per target, each with its
   own idempotency key, reason, and either omitted model/variant (target
   default) or an exact pair approved for that target. Confirm each receipt.
3. Observe `omega_activation_status` for both receipts until terminal states
   are reported. Confirm distinct native sessions, distinct canonical
   worktrees, exact target/orientation/address attribution, exact model
   variant readback and occupancy release. The two worker sessions may run
   concurrently only up to the explicitly armed `max_inflight`; equal or
   nested worktrees are refused by config validation and still serialize at
   the worker barrier.
4. A native session outcome is **not** proof commissioned work completed.
   Require each agent's durable report and independent review evidence as
   usual; never treat `completion_scope: "native_session_outcome_only"` as
   work verification.
5. Keep the pilot bounded: disarm or stop after the planned requests/attempts
   and do not expand targets, budgets or credentials during the pilot.

## Rollback (executable, in order)

PR #333's strict worktree validation means the pre-change overlapping
`alpha`/`charlie` config is **not** re-armable or status-readable on PR #333.
Choose one of the two executable rollback paths below in step 3; do not
restore an overlapping config while still running PR #333.

1. **Quiesce senders and stop new claims first:** quiesce activation request
   senders and submit no new activation requests during rollback. Run
   `mpm activation disarm --json`. It stops scheduler claims and pre-spawn
   launches only: it sets `activation.enabled=0` and preserves the armed
   policy snapshot, limits, budget baseline and ledger/occupancy history,
   and does not kill an already-running session. It does not block request
   admission under the retained armed policy snapshot, so a request
   submitted while disarmed would still be queued with a `disabled` barrier
   and no launch. Wait for active work to reach a truthful terminal state;
   if an attempt is ambiguous, keep occupancy occupied and follow the
   existing recovery protocol — never blind-relaunch.
2. **Restore gateway config** from the 0600 backup taken before provisioning
   step 4 (removing any newly added `bravo`/`delta` recipient entries and
   restoring all unchanged fields), or edit those entries back explicitly.
   Confirm `permitted_operations` never changed. Validate a staged rollback
   file with `mpm gateway doctor --config <staged-file>` before replacing the
   active config, then run `mpm gateway doctor` on the restored active config
   and restart the gateway only in the approved rollback window. Refresh the
   connector/plugin schema if recipients changed tool visibility.
3. **Activation config and binary — pick one path:**
   - **Stay on PR #333 (preferred):** retain the split `alpha`/`charlie`
     activation launch config (remove the added `bravo`/`delta` target entries,
     or restore the 0600 split pre-provisioning config backup) and its split
     `alpha`/`charlie` worktrees, and leave activation disarmed. If the
     operator separately elects to re-arm, re-arm only the split config with
     `mpm activation arm --config <split-config> --max-launches <prior
     effective budget value> --max-inflight <prior-max-inflight>
     --min-interval-seconds <prior-min-interval-seconds> --max-queue
     <prior-max-queue> --json`. Re-arming re-baselines the budget; if exact
     remaining-budget preservation matters, re-arm with the recorded remaining
     count or stay disarmed until separately approved. Never re-arm or restore
     the overlapping pre-change config on PR #333 — `Config.Validate` refuses
     it.
   - **Exact pre-change config required:** first revert the installed runtime
     to the pre-#333 binary under a separate approved installation, then
     restore the 0600 pre-change activation launch config backup (including
     the prior overlapping `alpha`/`charlie` workspace), and only if separately
     approved re-arm the prior policy with explicit limits and `--max-launches`.
     On the reverted binary `mpm activation status --json` reads the restored
     overlapping config again. Restoring that config before reverting the
     binary is invalid and fails closed.
4. **Worktrees and orientations:** never remove or mutate a worktree that is
   referenced by the current activation launch config, occupied by a session,
   or needed by the retained rollback path; keep the split `alpha`/`charlie`
   worktrees in both paths above. After all sessions are terminal and
   occupancy is released, remove only newly created `bravo`/`delta` worktrees
   that the current config no longer references, using `git worktree remove
   <path>` (never delete shared metadata or `rm -rf` a live worktree). Any
   extra split worktree may be retained safely; removing it is a separate
   decision only when it is unreferenced and unoccupied. Do not revoke
   orientation rows merely for rollback: address ownership is retained and
   revocation is a separate operator decision; `bravo`/`delta` orientations
   were already operator-registered identities. Never mutate or delete
   activation ledger/occupancy rows.
5. **Verify post-rollback truthfully:**
   - Staying on PR #333 with the split config: `mpm activation status
     --config <split-config> --json` succeeds and shows the expected target
     policy/limits (or disabled state) with `config_matches_armed_policy`
     matching the chosen arm state. Do not run it against an overlapping
     config on PR #333: the expected result there is a validation error, not a
     healthy status.
   - After reverting to the pre-#333 binary and restoring the pre-change
     config: `mpm activation status --json` shows the prior target
     policy/limits (disabled or re-armed as separately approved).
   - Gateway `mpm gateway doctor` passes against the active config,
     `omega_activation_request` for `bravo`/`delta` is refused again when they
     are no longer on the recipient allowlist, and no unintended live state
     changed.

## Out of scope

No live registration, activation, cap/budget/credential/service/config
change, deployment, restart, remote Bash, merge or provider call is performed
by PR #333. The pilot and every live step require separate explicit operator
approval.
