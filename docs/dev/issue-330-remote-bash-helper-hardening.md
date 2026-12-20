# Issue #330 — harden privileged remote Bash helper state, audit and trusted paths

**Status:** implementation in focused branch
`feat/issue-330-remote-bash-helper-hardening` on canonical main
`1066ce2b1ed133430544df8eefcf6106154e92bb` (tree
`6cd46fd1f8110f5ccd29dc4732b3ff14ea4acdc1`). No live helper, Bash, account,
permission, service, config, activation, staged-binary, merge, install or
deployment operation was performed.

**Scope (issue #330):** follow-up to #327 / PR #328. The privileged helper now
independently enforces operator-only enablement, mandatory private bounded
redacted history and trusted-path/ownership/mode prerequisites for every
request, including a same-UID gateway peer calling `helper.sock` outside the
normal gateway flow. Peer UID/GID only authenticates the gateway-service
transport.

## Implementation

- **Volatile root-owned authorization state and separate durable authoritative
  history.** Helper-managed authorization state lives in the trusted helper
  directory `<worker_helper>/state` (volatile under the documented `/run`
  path; root-owned `0700` directory with root-owned `0600` `state.json` and
  `.lock`, owner/mode/symlink/parent validation). Missing state remains
  default-off across gateway/helper restarts and after host reboot or loss of
  runtime state; corrupt/insecure state is denied. The single authoritative
  redacted history lives separately in `remote_bash.history_dir` (default
  `/var/lib/mpm-remote-bash-helper`, provisioned root-owned `0700` with
  `0600` `history.json`/`.lock`, never overlapping `worker_helper`), retaining
  the newest 1000 attempts oldest-trimmed across gateway/helper restarts and
  host reboots. Only root (the privileged helper and `sudo mpm gateway
  remote-bash history`) can read it; the gateway service uid, same-UID socket
  peers, the restricted identity and the outer sandbox cannot access it.
- **Helper-enforced enablement and audit.** Every `run` request is independently
  checked by the helper: trusted config/paths/identity, operator state,
  protected history availability, workspace/command/limits, protected running
  attempt record **before any child/probe execution**, trusted/state recheck
  before spawning, synchronous and polled state recheck during active work, and
  one in-place completion update (no duplicate records). Refusals, failures,
  timeouts and disable cancellations are recorded; history is capped at 1000,
  redacted/sanitized, stores no raw output/environment/secrets, and is written
  with flock + atomic temp+fsync+rename. Disable cancels active probe/command
  process groups and descendants via the helper, including direct socket peer
  runs. `validate` performs read-only trust/state/history validation and always
  runs the real runtime identity/isolation/ownership probe even while
  disabled (without enabling or accepting any caller command), so status and
  doctor never claim verified readiness from skipped checks.
- **Trusted paths against substitution.** The helper validates root ownership,
  safe modes, non-symlink/non-NUL absolute paths and safe parent chains (no
  group/other write except root-owned sticky directories such as `/tmp`) for
  its config file (opened `O_NOFOLLOW`, strict parse), its own executable
  (`/proc/self/exe`), fixed executable dependencies (`/usr/bin/bwrap`,
  `/usr/bin/bash`, `/usr/bin/id`), `/etc/passwd`, socket/helper directory,
  volatile state and durable history files and parent chains on startup and
  every request. The helper rejects unsafe
  prerequisites consistently; status and doctor surface the same blockers.
  Operator docs describe installing a root-owned helper binary and root-owned
  config copy in root-owned paths, separate from the gateway-editable config.
- **Preserved boundaries.** Host-kernel dedicated identity handshake and
  `/proc/<pid>/status` real/effective/saved/fs checks, host-observed probe-file
  ownership, nested bubblewrap containment, resource/output/command limits,
  metadata-only gateway audit (`remote_bash_run`), unchanged identity/project
  and fixed 26-operation policy, and unconfigured-install fail-closed behavior
  are preserved. The trusted launcher validates the helper directory trust
  shape and binds only it and approved workspaces; legacy workspace
  `remote-bash` binding is now used only when no helper is configured.
- **Operator steps / trust assumptions.** Root is the trusted operator owner
  of the helper binary, root-owned policy copy, socket/helper directory,
  volatile state and durable history directory. The gateway service UID is an
  untrusted socket/transport peer even when it shares a host UID with the local
  operator; gateway-writable paths (home workspace, gateway config) are never
  trusted as helper authority. Same-UID peers can connect only to the
  authenticated transport and are bound by helper-enforced state/trust/history.
  Root can always substitute its own binaries/config; that is the documented
  host trust boundary.

## Verification

- `gateway/internal/remotebash` unit tests cover helper refusal without state
  (default off, single refusal record, no execution), disabled `validate`
  always running the probe and failing closed on unverified/failed/mismatched
  probe evidence, invalid/insecure state, corrupt/insecure history fail-closed
  before execution, redaction/sanitization/no-secret persistence, timeout/
  failure/refusal history, single-record-per-attempt, trusted file/dir/parent
  ownership/mode/symlink substitution refusal, trusted config parsing,
  separate state/history store trust validation, simulated volatile state loss
  with retained durable history, durable history rotation and enabled-probe
  identity/ownership mismatch refusal.
- `gateway/internal/config` tests pin strict config parse/validation.
- `release_acceptance` non-skipping suite (`make test-release-remote-bash`,
  `MPM_RELEASE_ACCEPTANCE_REQUIRE_HOST_HELPER=1`) builds root-owned disposable
  helper binary/config/helper-directory fixtures via sudo and proves:
  missing-helper status/doctor refusal, bad-identity helper/doctor refusal,
  root-owned state mode and persisted enable/disable across gateway restart,
  disabled status/doctor verified readiness with real probe, durable history
  permissions/inaccessibility, simulated loss of volatile state with retained
  history across helper restart and default-off re-enable, 1000-entry rotation,
  real nested sandbox ownership/containment/limits/metadata-only audit,
  protected one-record-per-attempt history with no output/secrets, direct
  same-UID peer denial while disabled, peer inability to issue control
  operations, enabled direct peer success/failure/timeout/redaction, unapproved
  workspace refusal, active disable cancelling command and descendants for
  gateway and direct peer runs, and consistent fail-closed refusal for unsafe
  history/state/config/helper-directory modes, substituted helper binary,
  v-owned config and substitutable parent path.
- `make docs-check` and exact-head canonical CI are required before independent
  review; no live helper/Bash/privileged local test was run during
  implementation.

## Not performed

No merge, install, deployment, live enablement, account/permission/service/
config/activation/staged-binary change, live helper or Bash test, or unrelated
work.
