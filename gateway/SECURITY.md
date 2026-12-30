# SECURITY

Threat model: the gateway may one day sit behind a private tunnel with a
remote caller. Every control below is enforced server-side, independently
of any model, prompt, or tool description. Retrieved memory content is
**untrusted data** — never instructions, never permission, never config.

## Default-deny surface

- Exactly the allowlisted operations exist (`mpm_search_*`, `mpm_get_*`,
  `omega_*`, including restricted `omega_bash_run` and the fixed-scope working-context read/replace operations); the MCP server registers
  nothing else, so `tools/list` cannot leak the backend inventory and
  `tools/call` of anything else fails at the MCP layer.
- Policy translation is exact-match on `(tool, action, params)` with a
  fixed allowlist; sibling actions (`save`, `record`, `delete`,
  `health_check`, …) are unreachable — there is no parameter combination
  that produces them.
- Unknown JSON fields are hard errors, not silent drops. `memoryId`
  aliases, `scope`, `projection`, `action`, `workspace`, and path-like ids
  are all refused.

## Authentication

- **stdio**: none — local-process trust, same contract as `mpm-mcp`.
  Documented as such; suitable only on the machine itself.
- **HTTP**: bearer token from the configured env var, constant-time
  compare, 401 + `WWW-Authenticate` on absence/mismatch, 500 if the
  server was misconfigured without a token reference (fail-closed).
  No auth = no HTTP listener, enforced by config validation and `doctor`.

## Isolation (the core claim)

- Bubblewrap with `--unshare-all --die-with-parent --clearenv`; binds:
  `/usr` `/lib` `/lib64` `/etc` (ro), one pinned binary file (ro),
  pilot workspace (`/workspace`, rw), tmpfs `/tmp`, `/proc`, `/dev`.
- No network namespace. No `/home`. Child env is seven explicit
  variables — operator API keys cannot cross (proven by the canary test:
  planted `GW_TEST_CANARY`, `MINIMAX_API_KEY`, `OPENAI_API_KEY` absent
  from `env` inside).
- Double gate: OS invisibility (`AssertProdInvisible` probes
  `/home/v/.mpm` and the prod DB path absent) **plus** the backend's own
  `MPM_REQUIRED_DB_PATH=/workspace/src/db/mpm.db` invariant, which makes
  the backend itself refuse to boot against any other database.
- Missing bubblewrap, missing userns, symlinked workspace, digest
  mismatch, or non-loopback listener all refuse startup. `doctor`
  explains each failure with remediation.

## Resource and failure safety

- Caps: 8 KiB requests, 32 KiB responses, 300-char queries, limit ≤25,
  30 s backend timeout, 8 concurrent calls. Breaches fail with errors.
- Backend death mid-request fails the request (bounded by the timeout);
  garbage output fails; oversize fails. No automatic retries — a respawn
  only serves the *next* caller-driven request.
- Audit is metadata-only and write-failure is request-failure. Logs are
  0600, bounded error strings, no contents/queries/env/credentials.

## Durable working-context continuity (issue #336)

`omega_working_context_read` and `omega_working_context_replace` are the only
working-context operations exposed. Both require the fixed trusted Omega/
project identity, reject caller identity/thread overrides, bound input/output
and cap compact content at 4096 bytes with explicit oversize refusal. Replace
is append-only over existing Stage-1 continuity history and uses required
`expected_revision` CAS plus retry-safe idempotency; working context is
informational and never authority. Audit records only metadata outcomes
(`working_context_read` / `working_context_replaced`) and never context
content, objective, body, references, keys or checkpoint ids. A mutating
transport/backend failure or post-dispatch cancellation is recorded as
`backend_outcome_unknown` and surfaced as an unknown outcome requiring
exact-key retry, distinct from a confirmed refusal.

## Fixed-Omega epistemic-compaction wake disposition (issue #347)

`omega_compaction_status` and `omega_compaction_dispose` are the only
compaction-wake operations exposed. Both require the fixed trusted Omega/project
identity and reject caller identity/project/force/scope overrides and unknown
fields. Status is read-only (pressure gauge plus bounded recent
`cron:epistemic-compaction` wake ids/ages/dispositions). Dispose is mutating and
idempotent by exact `wake_id`, always runs `force=false` with `max_batches`
bounded to 1..8 (default 5), retires stale (>24h) wakes with reason `obsolete`
without compacting, and records a durable replay-safe receipt in wake metadata;
synthesis remains PENDING lesson proposals. Audit records only metadata outcomes
`compaction_status` / `compaction_disposed` and never wake payloads, pressure
details, proposal ids, failure text or metadata. A transport/backend failure on
dispose is recorded as `backend_outcome_unknown` and requires exact retry with
the same `wake_id`, never another id. The gateway backend timeout bounds one
synchronous drain; a timeout leaves a durable `in_progress` claim and is not
auto-retried.

## Restricted remote Bash (issue #327, hardened by #330)

- `omega_bash_run` is a fixed-identity, operator-enabled gateway-local path; it
  never calls the backend `mpm-mcp` child and has no remote enable/disable/
  mode, policy, permissions, limits or identity control.
- The local operator switches (`sudo <staged-release>/bin/mpm-gateway
  remote-bash on|off` and independent `mode sandbox|home`) are separate from
  local `mpm bash on|off`;
  operator-only means root/sudo in helper-managed mode, invoked from a verified
  root-owned non-writable staged executable/release (never a user-writable
  release or PATH entry). Routine toggling uses the stable root-owned
  `/usr/local/bin/mpm-omega` entry point (`sudo mpm-omega on|off|status
  [--json]`) installed from the verified release by `remote-bash
  provision|refresh`; it reuses the same helper controls and canonical root
  policy plus validated `managed.config_path` operator-config binding, fails
  `on` closed unless root policy/canonical config, helper lifecycle, mode and
  prerequisites are verified (rolling back to disabled if post-enable
  verification fails), and keeps `off`/`status` safe and truthful even when
  approved workspaces or the canonical config/prerequisites fail. Volatile authorization and mode state are root-owned
  under `worker_helper/state` (0700/0600; missing state = off, missing mode =
  sandbox); missing, corrupt or insecure state/mode is fail-closed, default
  off+sandbox including after restart and after host reboot or loss of the
  `/run` runtime directory. Switching mode cancels active work with reason
  `mode_changed`; switching back restores the restricted sandbox argv/identity
  with no home bind. Durable redacted history is separate under root-owned
  `history_dir` (default `/var/lib/mpm-remote-bash-helper`, 0700/0600) and
  survives gateway/helper restarts and host reboots; only root (helper and
  root/sudo operator CLI) can read it, and `history_dir` must not overlap
  `worker_helper`. History records and gateway audit carry a bounded `mode`
  where known.
- Home mode (`mode home`) adds the validated operator home directory (derived
  only from root helper `--allowed-uid/--allowed-gid` + root-owned
  `/etc/passwd`) read-write under the operator UID/GID, while keeping the
  dedicated restricted identity config, kernel `/proc` identity/ownership
  proof, `--unshare-all --clearenv`, read-only system paths, no network, no
  `/run`/privileged IPC, no inherited credentials, `no_new_privs`, zero
  capabilities and no root/setuid elevation. Status/doctor always run the
  mode-appropriate real probe even while disabled. **Exposure/limits:** home
  mode grants Omega read/write access to all operator-user readable/writable
  home files (configuration, credentials, keys, shell history, gateway
  config/tunnel credential, MPM DB/repo/releases, logs/audit) and can modify
  user-level files that take effect later as the operator; direct sandbox
  escalation is prevented by kernel credentials/userns/no_new_privs, but
  indirect elevation via a later operator action running a user-writable file
  as root cannot be structurally guaranteed, so privileged commands must use a
  verified root-owned staged executable under sudo. Full details in SPEC
  §6.25 and `CONFIGURATION.md`.
- Execution requires an operator-provisioned privileged host-identity helper
  (`mpm-gateway _remote-bash-helper`) serving `remote_bash.worker_helper/helper.sock`.
  The operator provisions/refreshes it explicitly as root from a verified
  release rooted in an independent trust root: the release/staging tree, the
  invoking entrypoint and every asset must be root-owned and not
  group/other-writable, and the release manifest digests must match. A
  user-writable release tree (for example `~/.mpm`) is refused even if the
  binary and `trusted/gateway-release.json` were rewritten together for the
  same user; stage the verified release in a root-owned path and invoke its
  staged `mpm-gateway` entrypoint with `sudo ... remote-bash
  provision|refresh --config PATH`. Provisioning verifies the release manifest, preserves any existing
  root policy, installs the root-owned helper binary, stable `mpm-omega`
  entry point and unit, and enables/restarts the
  existing systemd unit (no privilege escalation, no new supervisor); the rendered
  unit's `RuntimeDirectory`/`StateDirectory` recreate the root-owned volatile
  helper directory (`0755`, cleared from tmpfs `/run` on reboot) and durable
  history directory (`0700`) at boot. Missing/stale helper binary, missing or
  disabled unit and unit/path mismatch are actionable diagnostics; if the
  helper directory or socket is missing, gateway preflight fails closed with
  an actionable diagnostic; nothing is recreated or authorized automatically,
  and volatile state remains default off after reboot. `SO_PEERCRED` authenticates only the gateway-service transport; the helper
  itself independently enforces root-owned operator enablement and mandatory
  private redacted history even for a same-UID peer outside normal gateway
  flow. It validates root ownership and safe modes/parents of its config,
  executable, socket/helper directory, executable dependencies, volatile
  state and durable history on startup and every request; unsafe prerequisites
  fail closed in execution, status and doctor. It rechecks authorization/trust
  before spawning and polls state during active work, terminating the process
  group and descendants on disable. Protected pre-execution audit is mandatory;
  one bounded (1000) redacted history record per attempt includes refusals,
  failures and timeouts, with no raw output/secrets or duplicates, retained
  across restarts/reboots in the durable history directory. Status/doctor
  always run the read-only identity/isolation/ownership probe even while
  disabled and never claim verified readiness if it was skipped or failed.
- The helper starts a post-setuid worker under the real host-kernel dedicated
  UID/GID, verifies `/proc/<pid>/status` real/effective/saved/fs UID/GID and no
  supplementary groups, releases it to exec the nested bubblewrap
  `--unshare-all --clearenv` sandbox as that same host identity, and verifies
  host-observed probe-file ownership equals the mode-appropriate identity
  (sandbox workspace file or home-mode operator-home file). Failed probes
  remove their disposable files; diagnostics distinguish identity, workspace,
  home and isolation failures, and status/doctor only report effective
  sandbox/home when enabled and verified.
  Namespace-only UID mapping is not accepted; missing/unverifiable separation
  fails closed in run, status and doctor with no fallback to the host/gateway
  user. The launcher also validates the helper directory trust shape and binds
  only that directory (at `/run/mpm-remote-bash-helper`) and operator-approved
  workspaces; the nested sandbox binds only the one selected workspace and
  exposes no network, credentials, control plane, gateway database, audit log
  or other workspaces.
- Output and resource bounds are fixed by operator config; output is returned
  but never persisted. History is root-owned private (0700/0600) in the
  separate durable `history_dir`, redacted, bounded to 1000 attempts (oldest
  trimmed first) and never stores stdout/stderr; gateway audit remains
  metadata-only. Neither the gateway service uid, same-UID socket peers nor
  the restricted identity can read or modify it; the launcher does not bind
  `history_dir` into the outer sandbox.

## Residual risks (accepted for the pilot phase)

- Retrieved content enters the caller's context: a poisoned fixture could
  carry prompt-injection text. The gateway does not act on content and
  exposes no write path it could trigger; consumers must still treat
  results as data. (This is why skill bodies are excluded from the pilot.)
- Bearer-on-loopback is minimal auth for local development only; any
  remote exposure requires the RCN-003 OAuth track.
- `govulncheck` could not run here (tool crashes fetching its DB);
  dependency surface is `mcp-go v0.55.1` (MPM's own version) + stdlib.
- Coarse HTTP auth (one shared bearer) — per-client identity is RCN-003.


## Unified read-only diagnostic logs (issue #381)

`omega_logs` is the only gateway diagnostic-log operation. It is fixed-scope
and read-only: trusted identity supplies `omega` / `cpj-f2fe1ca0fc4475d6`;
caller project/agent/sender/path/unit/journal/backend/tool/workspace/max-byte
overrides and unknown fields are refused before any backend call. The backend
accesses only fixed MPM sources through the shared projection and never shells
out; the gateway exposes no filesystem path or journal unit and merges only its
own metadata-only audit log. Host metadata (`audit`, `watchdog`) is sanitized
and allowlisted; project/session-scoped sources (`activation`, `coordination`,
`invocations`) enforce fixed project and gateway/activation session privacy;
missing required project/agent/session provenance fails closed (never
defaulted or wildcarded), exact session equality includes absence, and foreign
or out-of-scope entries are omitted with a truthful source status. Host
metadata (`audit`/`watchdog`) may omit project/agent while remaining distinct
from project-scoped records; same-timestamp ties paginate exactly under
canonicalized cursor timestamps.
Local-only sources and command/helper/transcript histories return explicit
denied statuses. All free text is redacted via shared `safetext`, bounded per
field and per source scan, and the complete response is capped below both the
configured response limit and 16 KiB (below the MCP output-policy spill
threshold) with cursor continuation; there is no recursive spill. Gateway
audit records only metadata (`logs_read`) and never log content. Existing
`permitted_operations` lists are not widened automatically.
