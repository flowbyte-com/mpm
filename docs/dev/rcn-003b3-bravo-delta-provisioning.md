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
  Existing configs that share a worktree must be split before re-arming.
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

## Preconditions (read-only)

1. Confirm the running release contains the reviewed PR #333 changes and is
   installed only after its separate approval. Until then this runbook is
   source acceptance documentation only.
2. Capture read-only evidence before editing anything:
   - `mpm activation status --json` (record enabled, limits, budget, armed
     policy choices and `config_matches_armed_policy`);
   - the gateway configuration's identity, `correspondence.allowed_recipients`
     and `permitted_operations` (record exact values and a 0600 backup);
   - the current activation launch configuration (0600 copy as backup);
   - `mpm orientation list --json` and, for each target, an explicit resolve
     check with `--agent`, `--project` and `--project-dir`.
3. Confirm the gateway `permitted_operations` already contains
   `omega_activation_request` and `omega_activation_status` from the approved
   issue #317 exposure. Do not widen `permitted_operations` as part of this
   runbook.
4. Inspect `mpm activation status --json` and the scheduler/occupancy ledger
   so no ambiguous attempt or occupied target blocks the pilot. Never
   blind-relaunch an ambiguous attempt; resolve it through the existing
   supported recovery path first.

## Provisioning steps (operator, reversible)

Use separate operator-owned worktrees; never use `cp -a` on a linked worktree.
Keep branch names distinct and coordinate merges centrally.

1. **Create separate worktrees** for every configured target that will be
   enabled, in particular `bravo` and `delta`, with distinct canonical paths
   and separate branches, for example:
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
   `charlie` definitions and approved model choices byte-for-byte as they
   were, and give each of `bravo` and `delta` its own `workspace`, `agent`,
   `timeout_seconds` and `approved_choices` (or legacy `model`/`variant`).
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
   edit as a 0600 file and validate with `mpm gateway doctor`; restart only
   under a separate approved change window.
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
     `alpha`/`charlie` pairs and explicit `bravo`/`delta` defaults;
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

## Rollback (reversible, in order)

1. **Stop new claims first:** `mpm activation disarm --json`. This sets
   `activation.enabled=0` only; it preserves policy, limits, budget baseline
   and ledger/occupancy history and does not kill an already-running session.
   Wait for active work to reach a truthful terminal state; if an attempt is
   ambiguous, keep occupancy occupied and follow the existing recovery
   protocol — never blind-relaunch.
2. **Restore gateway config** from the 0600 backup taken before step 4
   (removing any newly added `bravo`/`delta` recipient entries and restoring
   all unchanged fields), or edit those entries back explicitly. Confirm
   `permitted_operations` never changed, run `mpm gateway doctor`, and
   restart the gateway only in the approved rollback window. Refresh the
   connector/plugin schema if recipients changed tool visibility.
3. **Restore the activation launch config** from its 0600 backup (the exact
   pre-change target set and definitions), then either leave activation
   disarmed or, if the operator explicitly elects to re-arm the prior policy,
   run `mpm activation arm --config <pre-change-config> --max-launches <prior
   effective budget value> --max-inflight <prior-max-inflight>
   --min-interval-seconds <prior-min-interval-seconds> --max-queue
   <prior-max-queue> --json`. Note that re-arming re-baselines the budget; if
   exact remaining-budget preservation matters, re-arm with the recorded
   remaining count or keep the pilot disarmed until separately approved.
4. **Worktrees and orientations:** do not delete worktrees while any session
   retains occupancy. After all sessions are terminal and occupancy is
   released, remove only the newly created worktrees with `git worktree
   remove <path>` (never delete shared metadata or `rm -rf` a live worktree).
   Do not revoke orientation rows merely for rollback: address ownership is
   retained and revocation is a separate operator decision; `bravo`/`delta`
   orientations were already operator-registered identities. Never mutate or
   delete activation ledger/occupancy rows.
5. Verify post-rollback: `mpm activation status --json` shows the expected
   target policy/limits (or disabled state), gateway `mpm gateway doctor`
   passes, `omega_activation_request` for `bravo`/`delta` is refused again
   when they are no longer on the recipient allowlist, and no unintended live
   state changed.

## Out of scope

No live registration, activation, cap/budget/credential/service/config
change, deployment, restart, remote Bash, merge or provider call is performed
by PR #333. The pilot and every live step require separate explicit operator
approval.
