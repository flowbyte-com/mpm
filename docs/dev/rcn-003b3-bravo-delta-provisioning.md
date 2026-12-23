# RCN-003B3 — explicit operator target registration and multi-session pilot runbook

**Status:** operator runbook only — readiness prepared from source. **Not
executed against the live installation.** This document authorises no live
registration, activation, configuration, budget, credential, service or
deployment change. Each step below is an explicit operator action to be
approved and performed separately.

This runbook generalizes the reversible #333 provisioning runbook to any
explicitly configured target label (for example the third pair `echo` and
`gamma`, or the earlier `bravo` and `delta` additions). Adding another
implementation/review pair requires configuration only, not source changes.
There is no fixed code-level target or pair count; a future pair is added by
the explicit operator steps below, not by editing a name list.

The operator-owned launch config, exact live orientation/project/address,
armed approved-policy snapshot, explicit trusted recipient permissions and
target-local approved model/variant remain separate necessary gates. Target
labels must be syntactically valid bounded labels (`1..64` bytes matching
`[A-Za-z0-9][A-Za-z0-9_.-]*`), distinct case-insensitively, with `omega` as
the sole reserved coordinator agent/activation target name in every case.
Malformed labels and case-only duplicate aliases/identity collisions are
refused. A valid label such as `operator` is an ordinary target and confers no
authority or privilege. It changes no default: activation remains disabled by
default, the fallback pair remains `alpha`/`charlie`, and existing recipients,
`permitted_operations`, caps and budgets are neither inherited nor expanded
implicitly. The current armed cap remains 2 pending separate operator
approval; the six-agent/three-lane pilot at cap 3 requires explicit separate
approval (see below).

## Readiness invariants

- **Strict separate worktrees.** Every configured target must have its own
  existing, canonical, non-symlink worktree path. `Config.Validate` refuses
  equal, nested or aliased workspace paths for every configured target
  (regardless of label), and the launcher still checks the exact canonical
  directory and operator project binding before spawn. A pre-#333 installation
  with shared paths must split them before installing the strict-validation
  release (see the pre-install ordering below); on the current baseline strict
  validation already applies. Disarm only stops scheduler claims and
  pre-spawn launches; it does not block request admission, because the request
  handler resolves the retained armed policy snapshot while disabled. A
  request submitted while disarmed is still accepted and queued with a
  `disabled` barrier and no launch, so senders must be quiesced and the queue
  drained before config edits, install or re-arm.
- **Identity.** The target name must be a valid bounded label, distinct
  case-insensitively from every other configured target, not `omega` in any
  case, and resolve as an exact live operator-registered orientation in the
  fixed project (`project_id`, `agent_id` = target, `address` = target).
  Activation does not accept a case-insensitive alias in place of an exact
  registered identity. The target's bootstrap prompt derives only from the
  configured label (`You are Echo. Check MPM.`, `You are Gamma. Check MPM.`,
  `You are Operator. Check MPM.`) unless the operator configured an explicit
  prompt; it grants no authority.
- **Recipient.** `omega_activation_request` accepts an activation target only
  when it is also on the gateway's explicit correspondence recipient
  allowlist. Adding any target (for example `echo`/`gamma`, `bravo`/`delta` or
  `operator`) means appending it to `correspondence.allowed_recipients`;
  existing recipients stay intact and no target is added implicitly.
- **Model selection.** Each target declares its own operator-approved model
  and native-variant choices with exactly one default. Target choices never
  cross-target: an `echo` request cannot use a `gamma`-only or `alpha`-only
  pair. Omit both `model` and `variant` to use that target's default, or
  supply an exact approved pair. For the Echo/Gamma example the recommended
  existing choice is `opencode-go/deepseek-v4.1-flash` with variant `default`,
  configured explicitly and approved by the operator for each target; it is
  never copied or inherited from another target silently.
- **Armed policy, target settings and caps.** The arm snapshot contains the
  whole configured policy. Re-arming with the complete existing target entries
  preserved keeps every existing target's workspace, agent, timeout, prompt
  and approved choices/defaults unchanged. Preserve existing target settings
  and the remaining launch budget across re-arm unless the operator separately
  authorizes a change: on re-arm omitted `--max-inflight`,
  `--min-interval-seconds` and `--max-queue` flags preserve the currently
  armed limits, while explicit flags override them. `--max-launches` is always
  required and captures a fresh budget baseline from current ledger counts; to
  preserve the remaining budget, choose the previously recorded remaining
  count (otherwise state the deliberate new budget explicitly). No cap,
  model, recipient, target or budget expansion is implicit.
- **No default authority expansion.** Defaults remain disabled activation,
  the `alpha`/`charlie` scheduler fallback, the existing correspondence
  recipient allowlist, unchanged `permitted_operations`, and unchanged caps
  (current cap remains 2) unless the operator explicitly changes them.
  Existing four-agent setups remain backward compatible.

## Preconditions and pre-install ordering

Perform the evidence and quiesce/drain phase with the currently installed
binary. Installation of any reviewed release is a separate approval; never
performed by this runbook without it. Once strict worktree validation is
installed, an activation config with equal, nested or symlink-aliased target
workspaces is refused by `LoadConfig`/`Config.Validate`: local `mpm activation
status --json` and `mpm activation arm` fail closed, and the scheduler handler
refuses to claim.

1. **Confirm install state.** Confirm whether the running release contains the
   reviewed arbitrary-label support and strict worktree validation. Until a
   separate approval installs it, this runbook is source acceptance
   documentation only. Capture the pre-change evidence in step 2 before any
   install or edit.
2. **Capture read-only pre-change evidence:**
   - `mpm activation status --json` (record enabled, limits, budget, armed
     policy choices and `config_matches_armed_policy`). This command reads and
     validates the current launch config.
   - the gateway configuration's identity, `correspondence.allowed_recipients`
     and `permitted_operations` (record exact values and a 0600 backup);
   - the current activation launch configuration (0600 copy as backup);
   - `mpm orientation list --json` and, for each existing and new target, an
     explicit resolve check with `--agent`, `--project` and `--project-dir`;
   - inspect the activation launch config for any equal, nested or
     symlink-aliased workspace paths among configured targets;
   - record the currently armed limits (`max_inflight`, `min_interval_seconds`,
     `max_queue`), the remaining lifetime budget and every existing target's
     exact config entry so re-arm preserves them unless separately authorized.
3. Confirm the gateway `permitted_operations` already contains
   `omega_activation_request` and `omega_activation_status` from the approved
   issue #317 exposure. Do not widen `permitted_operations` as part of this
   runbook.
4. Inspect `mpm activation status --json` and the scheduler/occupancy ledger
   so no ambiguous attempt or occupied target blocks the pilot. Never
   blind-relaunch an ambiguous attempt; resolve it through the existing
   supported recovery path first.
5. **Quiesce senders, drain the queue and disarm before edits or install.**
   First quiesce all activation request senders (for example hold Omega/gateway
   submission) and make no new `omega_activation_request` calls from this
   point through provisioning and any later explicit re-arm. Drain or safely
   reconcile all previously submitted queued requests/attempts through the
   existing supported paths: wait for any active sessions to reach a truthful
   terminal state, resolve ambiguous attempts through the existing recovery
   path and never blind-relaunch, and verify the activation queue is empty,
   every active attempt is terminal, and occupancy is released. Do not wait
   for queued requests to be claimed while disarmed — the disabled scheduler
   cannot claim them. Then run `mpm activation disarm --json` (safe even if
   already disabled). `disarm` stops scheduler claims and pre-spawn launches
   only: it sets `activation.enabled=0` and preserves the armed policy
   snapshot, limits, budget baseline and ledger/occupancy history, while the
   request handler has no enabled check and still accepts requests under that
   retained snapshot, returning `success: true`, `state: "queued"`, a
   `disabled` barrier and no launch. If any ambiguity remains, the queue is not
   empty, or it cannot be safely reconciled, hold and do not proceed.
6. **Legacy shared-worktree split (only when upgrading from pre-#333).** For
   every configured target that shares a workspace with another configured
   target, create its own existing canonical non-symlink worktree on a
   distinct branch and update the strict activation launch config so each
   target has its own disjoint canonical `workspace` path. Preserve every
   non-workspace field and approved model choice unchanged; at least one of
   the previously shared workspace paths must change, and the old identical
   path is invalid under strict validation. Keep the file mode 0600 and
   validate the split config with the installed binary: `mpm activation
   status --config <split-config> --json` must succeed with activation
   disabled and `config_matches_armed_policy=false` until a later explicit
   re-arm. Immediately after validating the split config (and before making
   any provisioning edits), create an explicit 0600 backup copy of the
   validated split config (for example `install -m 0600 <split-config>
   <split-config-backup>`), record its exact path, and verify the copy has
   mode 0600 and identical content. This is the 0600 pre-provisioning config
   backup referenced by rollback.
7. **Install reviewed support only under separate approval**, then verify with
   the new binary that `mpm activation status --config <split-config> --json`
   succeeds (no validation error) and shows activation disabled; if the split
   changed the launch config, `config_matches_armed_policy=false` until a
   later explicit re-arm. If it reports equal/nested/aliased paths, complete
   the split before continuing. Do not proceed to provisioning on an
   overlapping config.

## Provisioning steps (operator, reversible)

Use separate operator-owned worktrees; never use `cp -a` on a linked worktree.
Keep branch names distinct and coordinate merges centrally. The example below
provisions the third pair `echo`/`gamma`; substitute any explicitly chosen
valid target labels for another future pair.

1. **Create separate worktrees** for every configured target that will be
   enabled, in particular the new `echo` and `gamma` targets (the pre-install
   split above already gave any previously shared `alpha`/`charlie` workspaces
   distinct paths), with distinct canonical paths and separate branches, for
   example:
   ```sh
   git worktree add <echo-worktree-path> <echo-branch>
   git worktree add <gamma-worktree-path> <gamma-branch>
   ```
   Verify each path with a canonical-path check (no symlink component, not
   equal to or nested inside another target's path). Linked worktrees share
   the registered project binding through the repository's common git dir;
   for a non-git directory register the exact project binding explicitly with
   the operator verb (`mpm assignment bind-project`). Never point two targets
   at aliases of one writable checkout.
2. **Verify or register orientations** for the exact project:
   - `echo`: agent `echo`, address `echo` in the fixed project;
   - `gamma`: agent `gamma`, address `gamma` in the fixed project;
   - for any other label `<target>`: agent `<target>`, address `<target>` in
     the fixed project, with the exact label spelling used in the launch
     config.
   If absent, configure them with the operator-only orientation verb; never
   re-use or reassign another agent's address. Orientation is correspondence
   identity, not authority; the label must not be `omega` in any case and must
   be distinct case-insensitively from every other configured target.
3. **Edit the strict activation launch config** (regular non-symlink file,
   mode 0600) with the full desired target set. Preserve every existing
   target's non-workspace settings and approved model choices exactly
   (`agent`, `timeout_seconds`, `approved_choices` or legacy `model`/`variant`,
   `bootstrap_prompt`) unless the operator separately authorizes a change, and
   retain the distinct split `workspace` paths from the pre-install split.
   Give each new target its own `workspace`, `agent`, `timeout_seconds` and
   `approved_choices` (or legacy `model`/`variant`). Every configured target
   must have an existing canonical non-symlink directory, and no pair may be
   equal, nested or aliased. Example shape for the Echo/Gamma pair using the
   recommended existing model choice (each target explicitly approved):
   ```json
   "echo": {
     "workspace": "<echo-worktree-path>",
     "agent": "build",
     "timeout_seconds": 600,
     "approved_choices": [
       {"model": "opencode-go/deepseek-v4.1-flash", "variant": "default", "default": true}
     ]
   },
   "gamma": {
     "workspace": "<gamma-worktree-path>",
     "agent": "build",
     "timeout_seconds": 600,
     "approved_choices": [
       {"model": "opencode-go/deepseek-v4.1-flash", "variant": "default", "default": true}
     ]
   }
   ```
   Do not copy a target's model choices silently; choose the operator-approved
   pair(s) for that target explicitly. Validate the edited config with `mpm
   activation status --config <activation-launch.json> --json` (omit
   `--config` if edited in place at the default path); it must succeed with
   `config_matches_armed_policy=false` until the explicit re-arm and must not
   report equal/nested/aliased paths. Create an explicit 0600 backup copy of
   the edited validated config (for example `install -m 0600
   <activation-launch.json> <provisioned-config-backup>`) and record its exact
   path alongside the pre-change backup.
4. **Append gateway recipients** for the new targets (for example `echo` and
   `gamma`) in `correspondence.allowed_recipients`, preserving existing
   entries and all other gateway fields. Keep `permitted_operations`
   unchanged. Stage the edit as a 0600 file and validate the staged file with
   `mpm gateway doctor --config <staged-file>` before replacing the active
   config; `mpm gateway doctor` without `--config` validates only the active
   config. After replacing the active config, run `mpm gateway doctor` on it
   and restart only under a separate approved change window. Refresh the
   connector/plugin schema if recipients changed tool visibility.
5. **Re-arm explicitly** from the local operator host:
   ```sh
   mpm activation arm --config <activation-launch.json> --max-launches <N> \
     [--max-inflight <N>] [--min-interval-seconds <N>] [--max-queue <N>] --json
   ```
   - Preserve existing target settings and the remaining budget across re-arm
     unless separately authorized. Keep all existing target entries and their
     approved choices/defaults/workspaces unchanged; choose `--max-launches`
     equal to the previously recorded remaining count to preserve the
     remaining budget, or state the deliberate new budget explicitly. Record
     the exact value chosen. `arm` re-baselines the lifetime budget against
     current ledger counts.
   - For the other omitted limit flags the CLI preserves currently armed
     limits; passing a flag overrides only that limit. Do not change
     `max_inflight`, `min_interval_seconds` or `max_queue` unless separately
     authorized. The current armed cap remains 2 pending separate operator
     approval; use `--max-inflight 3` only under the separate approval for the
     six-agent/three-lane pilot described below. Leaving the cap flag omitted
     preserves the currently armed value.
   - `arm` re-enables activation and captures the sanitised policy/config
     digest. It does not kill already-running sessions and does not reset
     ledger or occupancy rows.
6. **Verify before any pilot launch**:
   - `mpm activation status --config <activation-launch.json> --json` reports
     enabled, `config_matches_armed_policy=true`, expected limits and
     `approved_choices` containing every intended target with unchanged
     existing target pairs/defaults and explicit new target defaults. A
     validation error here (for example equal/nested workspace paths) is a
     failed verification, not a healthy status;
   - remote `omega_activation_status` (no receipt) returns the same bounded
     policy/budget readback and no workspace/path/prompt leakage;
   - gateway `tools/list` / connector schema still exposes only the previously
     approved operations and deletes no existing permitted operation.

## Two-session pilot (separate operator approval; not performed here)

1. From Omega, send two distinct exact pending messages addressed to the two
   chosen targets (for example `bravo` and `delta`, or `echo` and `gamma`),
   using the explicit approved recipient addresses. Do not reuse one target or
   one message.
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

## Six-agent / three-lane pilot at explicitly approved cap 3 (separate operator approval; not performed here)

The six explicit targets are `alpha`, `bravo`, `charlie`, `delta`, `echo` and
`gamma` (three implementation/review lanes coordinated by Omega; pairing is a
coordination convention, not a new scheduler or registry architecture). This
pilot requires all six targets explicitly configured, oriented, recipient-
approved and target-local model-approved as above, plus **separate explicit
operator approval** to raise `max_inflight` to 3. The current armed cap remains
2 pending that approval; the default remains disabled and `arm` still requires
the explicit `--max-launches` budget. `min_interval_seconds`, `max_queue`,
lifetime budget and every other limit remain independently enforced and
unchanged unless separately approved.

1. Complete the provisioning steps for `echo` and `gamma` (recommended
   existing `opencode-go/deepseek-v4.1-flash/default`, explicitly approved per
   target), preserving existing `alpha`/`bravo`/`charlie`/`delta` settings and
   the remaining budget across re-arm unless separately authorized.
2. Only after the separate cap-3 approval, re-arm with the explicit flag
   `--max-inflight 3` (and the preserved/explicit other limits and budget
   value). Verify the readback shows all six targets, `max_inflight=3` and
   `config_matches_armed_policy=true`.
3. Submit a bounded three-session pilot with distinct exact pending messages
   and distinct idempotency-keyed requests (for example one chosen target from
   each of the three lanes, according to the operator's lane mapping). Confirm
   at most three concurrent native sessions, distinct canonical worktrees,
   exact target/address/model-variant attribution and occupancy release for
   every request; no target, recipient, model, budget or cap is gained
   implicitly.
4. Keep the pilot bounded and disarm or stop after the planned requests or
   attempts. Require durable agent reports and independent review evidence;
   session completion alone never verifies commissioned work. Roll back to the
   prior cap/configuration or disarmed state under the rollback procedure if
   the pilot is not continued.

## Rollback (executable, in order)

Strict worktree validation means an overlapping `alpha`/`charlie` config is
**not** re-armable or status-readable on the strict-validation release.
Choose one of the two executable rollback paths below in step 3; do not
restore an overlapping config while still running the strict-validation
release.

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
   step 4 (removing any newly added target recipient entries such as
   `echo`/`gamma` and restoring all unchanged fields), or edit those entries
   back explicitly. Confirm `permitted_operations` never changed. Validate a
   staged rollback file with `mpm gateway doctor --config <staged-file>`
   before replacing the active config, then run `mpm gateway doctor` on the
   restored active config and restart the gateway only in the approved
   rollback window. Refresh the connector/plugin schema if recipients changed
   tool visibility.
3. **Activation config and binary — pick one path:**
   - **Stay on the current strict-validation release (preferred):** retain
     the split existing-target activation launch config (remove only the newly
     added target entries such as `echo`/`gamma`, or restore the 0600
     pre-provisioning config backup) and the existing targets' split
     worktrees and settings, and leave activation disarmed. The existing
     targets' settings and armed-policy defaults remain unchanged. If the
     operator separately elects to re-arm, re-arm only the retained config
     with the preserved limits and prior remaining-budget value (or the
     deliberate explicitly approved budget) via `mpm activation arm --config
     <retained-config> --max-launches <prior-remaining-or-explicit> ... --json`.
     Re-arming re-baselines the budget; preserve the remaining budget by
     choosing the recorded remaining count. Never re-arm or restore the
     overlapping pre-change config on the strict-validation release —
     `Config.Validate` refuses it.
   - **Exact pre-change config required:** first revert the installed runtime
     to the pre-change binary under a separate approved installation, then
     restore the 0600 pre-change activation launch config backup (including
     any prior overlapping `alpha`/`charlie` workspace), and only if
     separately approved re-arm the prior policy with explicit limits and
     `--max-launches`. On the reverted binary `mpm activation status --json`
     reads the restored overlapping config again. Restoring that config
     before reverting the binary is invalid and fails closed.
4. **Worktrees and orientations:** never remove or mutate a worktree that is
   referenced by the current activation launch config, occupied by a session,
   or needed by the retained rollback path; keep the existing split
   `alpha`/`charlie` worktrees in both paths above. After all sessions are
   terminal and occupancy is released, remove only newly created target
   worktrees (for example `echo`/`gamma`) that the current config no longer
   references, using `git worktree remove <path>` (never delete shared
   metadata or `rm -rf` a live worktree). Any extra split worktree may be
   retained safely; removing it is a separate decision only when it is
   unreferenced and unoccupied. Do not revoke orientation rows merely for
   rollback: address ownership is retained and revocation is a separate
   operator decision; new target orientations were already operator-registered
   identities. Never mutate or delete activation ledger/occupancy rows.
5. **Verify post-rollback truthfully:**
   - Staying on the strict-validation release with the retained config: `mpm
     activation status --config <retained-config> --json` succeeds and shows
     the expected target policy/limits (or disabled state) with
     `config_matches_armed_policy` matching the chosen arm state. Do not run
     it against an overlapping config on the strict-validation release: the
     expected result there is a validation error, not a healthy status.
   - After reverting to the pre-change binary and restoring the pre-change
     config: `mpm activation status --json` shows the prior target
     policy/limits (disabled or re-armed as separately approved).
   - Gateway `mpm gateway doctor` passes against the active config,
     `omega_activation_request` for removed targets (for example
     `echo`/`gamma`) is refused again when they are no longer on the recipient
     allowlist, and no unintended live state changed. Existing target settings
     and budget remain preserved unless separately authorized.

## Out of scope

No live registration, activation, cap/budget/credential/service/config
change, deployment, restart, remote Bash, merge or provider call is performed
by the source change. The pilot and every live step require separate explicit
operator approval. The current armed cap remains 2 pending separate operator
approval for the six-agent/three-lane pilot at cap 3. Future target pairs
require configuration only, not source changes.
