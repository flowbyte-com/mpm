# RCN-003B3 — controlled agent launch (production OpenCode launcher)

**Status:** implementation for focused independent acceptance. **Baseline:**
`98ae7907325e7dbc8ba9f625960f52d555e59d3b` / tree
`9bb64a1735c7fdbd9793eec3dcb8708780b4c8c8` (canonical integration of PR
#312; installed runtime remains `de9039e9`).

This slice implements the design-defined production OpenCode launcher for
the existing scheduler `agent_activation` seam. It uses the existing
supported `opencode.Runtime` and fixed operator-controlled configuration,
not a new subsystem. **Automatic activation remains disabled by default**
(`activation.enabled=0`); no real launch, provider call, live occupancy or
request mutation was performed in this source slice. The gateway is
unchanged and no new registry/schema/tool/migration is added.

## Fixed operator configuration

`internal/core/activationlaunch` reads a strict JSON file selected by
`MPM_ACTIVATION_LAUNCH_CONFIG` (default `<MPM data root>/activation-launch.json`).
The file is read on each handler tick when activation is enabled. Missing,
malformed, unknown-field, trailing-data or invalid configuration is a
fail-closed fault: the handler logs and claims nothing.

```json
{
  "opencode_bin": "/optional/exact/opencode",
  "targets": {
    "alpha": {
      "workspace": "/exact/operator/registered/workspace",
      "agent": "build",
      "model": "provider/model",
      "timeout_seconds": 600,
      "bootstrap_prompt": "optional operator prompt; default is fixed"
    }
  }
}
```

Bounds and target labels:

- top-level unknown fields and nested unknown fields are refused;
- target keys may be any syntactically valid bounded agent label matching the
  gateway/activation grammar (1..64 bytes, `[A-Za-z0-9][A-Za-z0-9_.-]*`),
  distinct case-insensitively; there is no fixed target or pair count.
  `omega` is the sole reserved coordinator agent/activation target name and is
  refused in every case; malformed labels and case-only duplicate aliases are
  refused. A valid label such as `operator` confers no authority;
  configured keys are also the production scheduler allowlist;
- Each added target needs its own exact orientation identity, project-bound
  disjoint canonical worktree, explicit gateway recipient permission,
  target-local approved model choices and an explicit operator re-arm.
  Existing configurations gain no new recipients, model choices, caps or
  launch permissions; arm keeps existing target choices when the full config
  is preserved and preserves omitted limit flags on re-arm. The generalized
  reversible operator runbook for explicit target registration (including
  Echo/Gamma and the six-agent/three-lane pilot at explicitly approved cap 3)
  is
  [`rcn-003b3-bravo-delta-provisioning.md`](rcn-003b3-bravo-delta-provisioning.md).
- `workspace` must be a cleaned absolute path that is the exact canonical
  directory (no symlinks) and an existing directory; every configured target
  must use its own disjoint canonical worktree path (equal, nested or symlink
  aliases are refused — strict separate worktrees);
- `agent` is a bounded safe identifier (1..64 bytes), and becomes the only
  runtime allow-listed agent definition;
- `model` is optional, bounded and safe (provider/model), and when set is
  verified against the runtime session's own model report;
- `timeout_seconds` is bounded 1..86400 and bounds the runtime child;
- `bootstrap_prompt` is optional, bounded 1..4096 bytes; when omitted the
  fixed minimal default is derived only from the canonical target:
  `You are <Target>. Check MPM.` Correspondence/request reason/body never
  controls the prompt, title (`MPM activation <target>`), paths, agent,
  model, environment or credentials;
- `opencode_bin` is optional; otherwise existing `MPM_OPENCODE_BIN` /
  `opencode` resolution is used. It must resolve to an executable file.

No launch configuration or secrets are stored in correspondence or the
activation request/ledger.

## Production launcher (`internal/core/activationlaunch/launcher.go`)

Before spawning anything, `LaunchActivation` verifies:

1. the target is configured and `ProjectID`, `Address`, exact scheduler
   `Owner` and caller-minted `NativeSessionID` are valid;
2. the configured workspace is still the exact canonical directory;
3. `projectbinding.ResolveOrientation` with `project_dir` proves the
   workspace is operator-registered to the **exact project**, and the
   canonical target orientation resolves with the **exact address/agent**;
4. the exact-owner occupancy fence is active (`activation_occupancy` row
   `occupied` with matching id, project, address, owner, native session id
   and epoch), and is re-checked after the bounded agent-definition
   verification immediately before spawn;
5. the configured OpenCode agent definition exists (`VerifyAgent`
   allow-list) before a session is created.

Any failure in 1-5 is classified as `ErrActivationLaunchNotStarted` (a
definitive pre-spawn refusal), so the scheduler records a failed
request/attempt and releases the exact-owner occupancy, without retrying.
A missing/invalid config or binary at handler construction fails closed
before any claim.

After spawn, the launcher relies only on the runtime session's OWN report
(`opencode.Runtime.Launch` -> `session.list` inspection), never on a
spawned process or exit code:

- exact returned session id must match the caller-minted
  `NativeSessionID` (both `LaunchResult.SessionID` and `State.ID`);
- reported agent must match the configured agent;
- reported `location.directory` must equal the exact configured workspace;
- reported model (when configured) must match provider/id;
- terminal outcome `succeeded` -> `ActivationLaunchSucceeded`;
  `failed`/`interrupted` -> `ActivationLaunchFailed`;
- missing/empty/unknown outcome, identity/workspace/model mismatch, or
  runtime command timeout/cancellation/exit failure/inspect failure -> a
  non-not-started **ambiguous** error. The scheduler maps this to the
  existing hard barrier (`request=stale`, `attempt=stale`, occupancy kept
  `occupied`) and never auto-retries/relaunches. A command start failure
  before spawn is `ErrActivationLaunchNotStarted`; no assumed session id is
  substituted and no process-exit success is inferred.

Runtime command output remains bounded by the existing `opencode` child
capture and is never copied into launcher errors or reports (existing safe
classification/digest only). Secret markers in fake runtime output are
not leaked through error strings.

## Scheduler wiring and failure/restart safety

`ActivationTickHandler` (`internal/scheduler/activation_handler.go`) now
builds the production launcher from the operator config when enabled and
uses its configured target keys as the allowlist. An injected launcher is
still supported for isolated tests. Automatic activation remains off by
default. The existing claim/coalesce/caps/pre-launch occupancy/epoch
fencing and restart reconciliation are preserved; the launcher receives the
occupancy id/epoch fence fields and checks them immediately before spawn.
The N1/N2 nonblocking findings and crash/open-epoch fail-closed limitation
from PR #312 remain preserved (wiring does not change the singleton
sequential scheduler or explicit interval assumptions).

## Tests (`internal/core/activationlaunch/launcher_test.go`, scheduler tests)

Isolated fixtures use a controlled `fake-opencode` executable to exercise
the real `opencode.Runtime` subprocess path (no real agent/provider call):

- success exact launch argv: exact caller session id, configured agent,
  model, title and fixed minimal bootstrap prompt; cwd equals exact
  registered workspace; operator-configured custom prompt path; no
  correspondence/body/reference content in argv;
- strict config validation: missing/unreadable file, unknown nested/top
  fields, trailing data, unknown target, relative/missing/symlink
  workspace, invalid agent/model, zero/oversize timeout, whitespace/oversize
  prompt, missing binary;
- pre-spawn refusals classified `ErrActivationLaunchNotStarted` with no
  process spawn: unconfigured target, wrong owner, missing session id,
  missing/stale/released occupancy fence, unbound workspace, orientation
  address mismatch/withdrawal, agent verification failure, secret not
  leaked;
- runtime outcomes: `failed`/`interrupted` -> terminal failed; empty
  outcome / wrong session id / wrong agent / wrong workspace / wrong model
  -> ambiguous (not success, not not-started); inspect failure and run exit
  failure secret markers not leaked; timeout bounded and ambiguous;
  context cancellation ambiguous;
- scheduler integration: configured production launcher through real
  `Scheduler.Tick` with fake OpenCode executable, exact session/workspace/
  prompt identity, succeeded request/attempt and released occupancy;
  `ErrActivationLaunchNotStarted` scheduler mapping fails/releases without
  retry; existing duplicate/concurrent claims, caps, occupancy/epoch
  fencing, ambiguous start and restart-without-relaunch tests remain green.

## Out of scope

No real agent launch, provider call, live occupancy/request mutation,
activation enablement, installation, restart, gateway change, controlled
end-to-end live acceptance or merge. No new schema/tool/registry; gateway
remains unchanged. Consolidated installation and controlled end-to-end live
acceptance remain subsequent operator decisions.
