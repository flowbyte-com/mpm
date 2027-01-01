# CONFIGURATION

One strict-decoded JSON file at an operator-chosen path, mode **0600**.
`DisallowUnknownFields` is in force: typos and unknown keys are errors, not
silent defaults. No data-selecting path has a default, and **no literal
credential is ever stored in config**. `[ACCEPTED discipline]`

 > **Status legend.** `[ACCEPTED]` = enforced at the RCN-002 baseline
> `fd611b3`. [IMPLEMENTED — RCN-003B1-O] = delivered in this change per
> RCN-003 §15 and the B1 handoff.
>
> Configuration is operator-owned. Implementation acceptance and independent
> review use `synthetic_pilot` only; `authorised_live` needs a separate
> explicit operator approval and is never entered by an install, update,
> `setup`, synthetic test or tool argument.

## Accepted config (head `fd611b3`) `[ACCEPTED]`

```jsonc
{
  "backend": {
    "binary":    "/home/v/.mpm/current/bin/mpm-mcp", // pinned file, digest-checked
    "sha256":    "9f16…216cc08",                     // pinned digest, refuse on mismatch
    "workspace": "/home/v/projects/mpm-gateway/pilot-workspace",
    "db_path":   "…/pilot-workspace/src/db/mpm.db",  // MPM_REQUIRED_DB_PATH (backend gate)
    "pilot_root": "…/pilot-workspace",               // exact authorised pilot root
    "session_id": "gw-pilot-001"                     // audit attribution
  },
  "transports": {
    "stdio": { "enabled": true },
    "http":  { "enabled": false, "listen": "127.0.0.1:0",
               "bearer_token_env": "MPM_GATEWAY_BEARER" } // http.enabled MUST be false
  },
  "limits": {
    "max_query_chars": 300, "default_limit": 10, "max_limit": 25,
    "max_request_bytes": 8192, "max_response_bytes": 32768,
    "backend_timeout_ms": 30000, "max_concurrency": 8
  },
  "audit": { "path": "…/pilot-workspace/audit/gateway.log" },
  "isolation": { "backend": "bubblewrap" }           // only verified mechanism
}
```

Validation rules, all fail-closed:

- `backend.binary`, `backend.workspace`, `backend.db_path`, `backend.pilot_root`
  and `audit.path` are required and must be absolute; `backend.sha256` and
  `backend.session_id` are required.
- `workspace` and `pilot_root` must resolve (no symlinks) to the **same exact
  root**. The root must never be `/home/v/.mpm` or beneath it. `db_path` must
  equal `<root>/src/db/mpm.db`. `audit.path` must be inside the root.
- **HTTP is not an operational transport.** `config.Validate` refuses any
  config with `transports.http.enabled: true`; `serve` also refuses it; the
  launcher refuses to launch it. There is no bearer-based HTTP front door to
  configure. The old loopback/bearer rules are inert legacy fields only.
- `isolation.backend` must be `"bubblewrap"`.
- Ranges: query 1–2000, default/max limit 1–50 (`default ≤ max`), request
  bytes 1–65536, response bytes 1–262144, backend timeout 1–110000 ms,
  concurrency 1–32. Breaches fail with an error, never truncation.

`serve` requires `--config` explicitly and refuses all direct invocations
without the launcher's sealed token, boundary proof and backend. `version`,
`doctor` and `tools` default to `./mpm-gateway.json` when `--config` is
omitted. `[ACCEPTED]`

## Target config surface (RCN-003B1) [IMPLEMENTED — RCN-003B1-O]

The managed config adds operator-owned fields. These describe the intended
schema; the current binary does **not** decode them (`DisallowUnknownFields`
would reject them today). Implementation is required before use.

| Field | Requirement |
|---|---|
| `tunnel_id` | Full OpenAI tunnel identifier, operator-supplied; never inferred from conversation or tool arguments. |
| `credential_ref` | Reference to the restricted runtime key: `file:/path/to/runtime.key` (0600, private directory) preferred for services, or `env:CONTROL_PLANE_API_KEY`. No literal value. |
| `tunnel_client_executable` | Absolute path to the official `tunnel-client` binary; digest pinned and verified. |
| `gateway_executable` | Absolute path to the accepted gateway binary; digest pinned and verified by the launcher/manifest. |
| `backend_executable` | Explicit `mpm-mcp` override; absolute, regular file, digest pinned. Distinct from the `mpm` CLI executable — discovery must not conflate them. |
| `mode` | Exactly `synthetic_pilot` or `authorised_live`; operator-approved, never implicit, never caller-selectable. |
| `workspace_root` / `db_path` | Synthetic mode: disposable pilot root with the accepted `config.Validate` semantics. Live mode: exact root `/home/v/.mpm` and DB `/home/v/.mpm/src/db/mpm.db` (plus WAL/SHM sidecars and the locking directory); no secondary store or replica. |
| `fixed_identity` | `agent_id=omega`, `project_id=cpj-f2fe1ca0fc4475d6`, `address=omega`; trusted launch configuration, not caller input. |
| `permitted_operations` | Exact allowlist of gateway operations; unknown operations and backend tool names refused. `setup` writes all 31 reviewed baseline operations (including `omega_activation_request`, `omega_activation_status`, `omega_working_context_read`, `omega_working_context_replace`, `omega_bash_run`, `omega_compaction_status`, `omega_compaction_dispose` and `omega_logs`). An existing explicit allowlist is not widened automatically by `setup --adopt-release`: after an approved release installation the operator adds the new operation names, runs `mpm gateway doctor` and restarts, then refreshes the connector/plugin tool schema from gateway `tools/list` to publish them. `omega_pigeonhole_ack` is an explicit opt-in operation: it is not written by `setup`, is not enabled by an empty allowlist, and becomes available only after the operator deliberately adds it to `permitted_operations` and restarts. |
| `audit_path` / `log_path` | Metadata-only append-only audit (0600, inside the authorised root) and bounded operational log; no credentials or contents. |

Shared verb flags (target): `--config PATH` required for every operational
verb; `--json` for `status`/`doctor`/`config`; `--limit N` for `logs`.
**No credential value is ever passed as a flag or argument.** [IMPLEMENTED — RCN-003B1-O]

### Credential references

The user-facing environment name `OPENAI_TUNNEL_API_KEY` is an
**operator-facing convenience**, not a documented OpenAI variable. The
trusted launcher boundary maps it to the official client's
`CONTROL_PLANE_API_KEY` reference — either `env:CONTROL_PLANE_API_KEY` or,
preferred for services, `file:/path/to/runtime.key`. Do not assume the
official tunnel client reads `OPENAI_TUNNEL_API_KEY` automatically. The
restricted runtime key authorises daemon polling; a Platform admin key is
for tunnel CRUD only and is never used for normal start/stop. Confined
gateway and backend processes inherit neither credential. [IMPLEMENTED — RCN-003B1-O]

### Two-mode semantics

| Mode | Root / DB | Activation |
|---|---|---|
| `synthetic_pilot` | Disposable pilot workspace and DB; accepted isolation unchanged | Development and independent review only |
| `authorised_live` | Exact `/home/v/.mpm` root and `/home/v/.mpm/src/db/mpm.db` with reviewed minimal filesystem visibility | Only after explicit operator approval at the production gate |

Live-mode filesystem visibility is limited to the DB, its `-wal`/`-shm`
sidecars, the directory needed for SQLite locking, the pinned backend
executable and narrowly determined read-only assets actually opened by
allowlisted operations. The whole MPM home, credentials, private config,
unrelated files and runtime administration facilities are **not** exposed.
Any config, mode, digest, workspace or DB mismatch refuses start and every
request. [IMPLEMENTED — RCN-003B1-O]

## Backend identity, discovery and invariants

RCN-003B1-I re-pinned the approved backend to an `mpm-mcp` built from MPM head
`4fb716b15f003af927a0054f81441e3a2de28f99` (sha256
`7305012058aeaaeb891944b1060fd4aa725f1792b2c583475ce9857c74179eb6`). The
previous `9f16bfc9…` backend lost reference FTS hits for records present in the
synthetic institutional store; the re-pinned backend was verified to return the
authoritative reference record. Operator-supplied configs must use the new
digest; `setup` and `doctor` fail closed on mismatch.

- Convenient discovery finds the installed `mpm-mcp` in the installed
  release, but the result is an **overrideable candidate, never an
  authority**. The resolved absolute path and SHA-256 are recorded and
  re-verified at every spawn (accepted `internal/sealed` + `backend.go`
  behaviour). `[ACCEPTED]`
- Bytes are sealed into a private, gateway-owned location and verified with
  `O_NOFOLLOW` immediately before each spawn/respawn. A mutable installed
  path is never bound into the sandbox, and a changed `/home/v/.mpm/current`
  pointer is never silently followed. `[ACCEPTED]`
- `MPM_REQUIRED_DB_PATH` is set inside the child so the backend itself
  refuses any other database. In synthetic mode it is
  `/workspace/src/db/mpm.db`; under the launcher it is
  `/pilot/src/db/mpm.db`. `[ACCEPTED]`
- `MPM_EXPOSE_ALL_TOOLS=1` is a required backend invariant for the expanded
  read surface. It is set in the accepted child environment; `mpm gateway
  doctor` must verify it explicitly and fail closed when absent.
  `[ACCEPTED env]` / `[IMPLEMENTED — doctor verifies]`
- Before/after an MPM update, record installed release identity, backend
  digest and workspace/DB path; flag changes. Revalidation: `mpm gateway
  doctor` → operator approves new identity → config update → `mpm gateway
  restart` → readiness and synthetic smoke check. No automatic config
  rewrite, credential re-read, service restart or remote activation merely
  because MPM was installed or updated. [IMPLEMENTED — RCN-003B1-O]

## Doctor `[ACCEPTED now; PLANNED additions implemented]`

At head `fd611b3` `doctor --config P` emits `CHECK … PASS/WARN/FAIL` lines
and `RESULT ok|fail` (exit 1 on any FAIL): config load, backend binary
digest, workspace (exists, directory, no symlinks), database (WARN if not
yet created), bubblewrap preflight + user-namespace and production-
invisibility probes, and audit path creation. HTTP auth/listen checks are
inert because HTTP is refused.

Target additions: report `mode` and `fixed_identity`, tunnel-client
`doctor --explain`, credential-reference presence (value never displayed),
explicit `MPM_EXPOSE_ALL_TOOLS` check, and live-mode root/DB identity plus
minimal-path checks. Structured/JSON envelope and exit codes 0/1/2. [IMPLEMENTED — RCN-003B1-O]

## Bounded remote activation configuration (issue #317)

The gateway's two reviewed activation operations (`omega_activation_request`,
`omega_activation_status`) require no new gateway config keys: Omega identity,
project and the correspondence recipient allowlist remain the trusted source.
`omega_pigeonhole_check` accepts optional `state` (`outstanding` default,
`unread`, or exact read/ack combinations) and caps `limit` at
`limits.max_limit`; large pages are trimmed below the MCP spill threshold with
`next_cursor` continuation. `omega_pigeonhole_ack` is opt-in via explicit
`permitted_operations` membership and is scoped to the fixed Omega project and
recipient.
The operator's activation launch config and local arming are separate MPM
core state:

```sh
mpm activation arm --config <activation-launch.json> --max-launches <N> \
  [--expires-in <duration>] [--unlimited-launches] \
  [--max-inflight <N>] [--min-interval-seconds <N>] [--max-queue <N>] [--json]
mpm activation status [--config <activation-launch.json>] [--json]
mpm activation disarm [--json]
```

`arm` validates the strict operator launch config (regular non-symlink
mode-0600 file enforced on the opened descriptor) and writes the explicit
bounded lifetime budget, optional durable absolute UTC expiry, optional
explicit time-bound unlimited-count opt-in, limits and a sanitised approved
model+variant policy snapshot (target names and exact default/approved pairs
only; no workspace, agent, prompt or binary) to the existing `system_config`
store in the workspace database. This DB snapshot is deliberately what lets the confined
live gateway backend read approved choices/defaults without mounting the
launch config file. Legacy policies without `--expires-in` retain finite
`--max-launches` semantics; `--expires-in <duration>` adds a positive
whole-second finite authority window (malformed/zero/negative/overflow values
fail closed), and `--unlimited-launches` explicitly opts out of the
cumulative count ceiling only within that finite window. Expiry is enforced
at admission, scheduler claim/dispatch and pre-spawn; already-running
sessions may finish, and queued requests left at expiry become unavailable
(`expired`) rather than replayable after re-arm. Stored policy parsing is
strict and fails closed on null/empty/non-integer values and on an enabled
finite-window policy with neither a count ceiling nor explicit unlimited
opt-in (validation, admission, status and dispatch agree). Within the armed
standing boundary Omega plans allocation/duration/effective concurrency
automatically; its shorter plan is discretionary and never extends or
renews the operator expiry. The host scheduler still reads the live launch config on
each tick and refuses to claim if its approved policy or complete operator
config digest differs from the armed snapshot (or if no arm snapshot exists);
re-run `arm` after an intentional config change. Omitted
`--max-inflight`/`--min-interval-seconds`/`--max-queue` on re-arm preserve the
currently armed limits; explicit flags override them, the existing absolute
expiry is preserved unless `--expires-in` is supplied (never silently
extended), and `--max-launches` re-baselines the finite budget. Target keys may be any bounded
valid agent label (1..64 bytes matching `[A-Za-z0-9][A-Za-z0-9_.-]*`, distinct
case-insensitively; `omega` is reserved case-insensitively), with no fixed
target/pair count. Every configured target needs its own disjoint canonical
worktree path, and adding any target (for example `bravo`, `delta`, `echo`,
`gamma` or `operator`) also requires explicit recipient allowlist permission,
exact orientation identity, target-local approved model choices and re-arm
(no implicit expansion or privilege from the label; defaults remain
`alpha`/`charlie`). `disarm` sets `activation.enabled=0` only and preserves
policy, limits, budget baseline and ledger/occupancy rows.

There is no remote config/enable/disable/budget-reset operation, and
`setup --adopt-release` never edits `permitted_operations` or activation
state. Existing live gateway configs carrying an explicit 23-operation
allowlist stay unchanged until the operator deliberately adds
`omega_activation_request` and `omega_activation_status` after the separately
approved installation and connector schema refresh. See MPM SPEC §6.22 and
`TOOL-CONTRACT.md` for the full contract and refusal catalogue.

## Durable Omega working-context continuity configuration (issue #336)

The two reviewed working-context operations (`omega_working_context_read`,
`omega_working_context_replace`) require no new gateway config keys: fixed
Omega identity/project and the sealed backend remain the trusted source. They
use the existing Stage-1 `continuity_threads` / `continuity_checkpoints` tables
in the authorised workspace database, so no migration or datastore setup is
needed. Content is bounded to 4096 canonical bytes and request/response caps
apply; exact `expected_revision` CAS and retry-safe idempotency are enforced by
the backend transaction. Existing explicit `permitted_operations` allowlists do
not gain the two operations automatically: after an operator-approved release
installation, add both names, run `mpm gateway doctor`, restart the gateway,
refresh the connector/plugin tool schema from gateway `tools/list`, and run the
operator-approved recovery smoke test. Keep `max_inflight=1` and all existing
activation limits unchanged. See MPM SPEC §6.26 and `TOOL-CONTRACT.md`.

## Fixed-Omega epistemic-compaction wake disposition configuration (issue #347)

The two reviewed compaction-wake operations
(`omega_compaction_status`, `omega_compaction_dispose`) require no new gateway
config keys: fixed Omega identity/project and the sealed backend remain the
trusted source. They add no table, column, migration or datastore; the
disposition receipt is stored in the existing wake row metadata under
`remote_compaction_disposition` and preserves `kind`/`task_id`/`directive_id`.
`omega_compaction_dispose` always passes `force=false`; its optional
`max_batches` accepts 1..8 (default 5), and stale (>24h) wakes retire without
compaction. Existing explicit `permitted_operations` allowlists do not gain the
two operations automatically: after an operator-approved release installation,
back up the config, add both names, run `mpm gateway doctor`, restart the
gateway, refresh the connector/plugin tool schema from gateway `tools/list`,
and run the read-only `omega_compaction_status` check before the first
disposition. The gateway's `backend_timeout_ms` bounds one synchronous drain;
timeout reports `backend_outcome_unknown`, leaves a durable `in_progress`
claim, and is not auto-retried. See MPM SPEC §6.27 and `TOOL-CONTRACT.md`.

## Restricted remote Bash configuration (issue #327)

Remote Bash is disabled by default and requires an optional operator-owned
`remote_bash` block in the gateway config:

```json
"remote_bash": {
  "identity": {"name": "mpm-remote-bash", "uid": 64100, "gid": 64100},
  "worker_helper": "/run/mpm-remote-bash-helper",
  "history_dir": "/var/lib/mpm-remote-bash-helper",
  "approved_workspaces": [{"name": "mpm", "path": "/home/v/projects/mpm"}],
  "limits": {
    "default_timeout_seconds": 30,
    "max_timeout_seconds": 600,
    "max_output_bytes": 4096,
    "max_command_bytes": 2048,
    "max_memory_bytes": 2147483648,
    "max_file_bytes": 67108864,
    "max_open_files": 256
  }
}
```

Prerequisites: a dedicated restricted non-root/non-login OS account distinct
from the invoking host user (e.g. a system account with shell
`/usr/sbin/nologin`), bubblewrap with user namespaces enabled, real
non-symlink operator-approved workspace directories writable by that account,
and an operator-provisioned privileged host-identity helper service run as
root. Because the helper runs as root with operator trust, its config,
executable, helper/socket directory and parent chain must be **root-owned
non-substitutable paths** (no symlinks, no group/other write; directories
world-traversable for the gateway peer, e.g. `0755`/`0711`). The supported
lifecycle is explicit privileged provisioning/refresh from a **verified
release behind an independent root-owned trust root**: the release/staging
tree, the invoking entrypoint and every asset must be root-owned and not
group/other-writable, and the versioned release's
`trusted/gateway-release.json` must bind the gateway/backend/tunnel
client/launcher digests. A user-writable release tree (for example `~/.mpm`)
is refused even if its binary and manifest are internally consistent; stage
the verified release under a root-owned path (for example
`/opt/mpm/release/<rev>`) and invoke that staged release's root-owned
`mpm-gateway` entrypoint directly. A user-installed `mpm` on `PATH` is
refused under sudo, and the delegating `mpm gateway` frontend refuses an
unadopted staged sibling gateway that differs from the approved launch
manifest. Run the staged entrypoint explicitly under sudo; it never escalates
privileges itself and never invokes sudo:

```sh
sudo /opt/mpm/release/<rev>/bin/mpm-gateway remote-bash provision --config "$HOME/.config/mpm/gateway/gateway.json"
# flags --allowed-uid UID --allowed-gid GID default to SUDO_UID/SUDO_GID under sudo
```

`provision` (also accepted as `refresh`) verifies the running release
manifest, installs/refreshes the root-owned helper binary at
`/usr/local/libexec/mpm/mpm-gateway` (mode `0755`) and the stable root-owned
routine operator entry point at `/usr/local/bin/mpm-omega` (mode `0755`, from
the same verified release bytes), creates the root-owned
policy copy at `/etc/mpm-gateway/remote-bash-helper.json` (mode `0600`) only
when absent, and **preserves an existing valid root policy untouched** (a
drift notice is reported when it differs from the operator gateway config;
sync it explicitly if intentional). It renders the root unit with the real
installed paths (no hardcoded executable/config mismatch), then runs
`systemctl daemon-reload`, `systemctl enable` and `systemctl restart` for
`mpm-remote-bash-helper.service`, and reports bounded socket readiness with
`--json` for machine-readable output:

```sh
sudo /opt/mpm/release/<rev>/bin/mpm-gateway remote-bash provision --config <gateway.json> --json
sudo /opt/mpm/release/<rev>/bin/mpm-gateway remote-bash refresh   --config <gateway.json>
```

After an approved release installation/update or rollback, rerun
`provision`/`refresh` from the verified release to update the root-owned
helper binary, the stable `mpm-omega` entry point and unit together. Missing/stale
helper binary, missing/stale `mpm-omega` entry point, missing unit, disabled
unit, and unit/path mismatch are detected with actionable diagnostics in
`mpm gateway doctor`, `mpm gateway status`,
the staged root-owned `mpm-gateway remote-bash status` command, and
`mpm status`; `mpm gateway doctor` and
preflight fail closed until the helper lifecycle is consistent. The helper
re-reads and revalidates the root policy on every request and also validates
`bwrap`, `bash`, `id`, `/etc/passwd` and its own executable.

The manual/print fallback remains available (it only prints a unit; it
performs no installation or service change by itself). It renders the
canonical helper executable `/usr/local/libexec/mpm/mpm-gateway` and root
policy `/etc/mpm-gateway/remote-bash-helper.json`; install only with those
canonical paths in place or let `provision` render the actual paths:

```sh
sudo /usr/local/libexec/mpm/mpm-gateway _remote-bash-helper \
  --config /etc/mpm-gateway/remote-bash-helper.json \
  --allowed-uid <gateway-service-uid> --allowed-gid <gateway-service-gid> \
  --print-systemd-unit | sudo tee /etc/systemd/system/mpm-remote-bash-helper.service
sudo systemctl daemon-reload
sudo systemctl enable --now mpm-remote-bash-helper.service
```

For the documented paths the rendered unit declares `RuntimeDirectory=mpm-remote-bash-helper`
(`0755`), `RuntimeDirectoryPreserve=restart`, and `StateDirectory=mpm-remote-bash-helper`
(`0700`). `RuntimeDirectoryPreserve=restart` keeps the volatile `worker_helper`
directory and its authorization state across automatic and manual helper
restarts, including `Restart=always` crash restarts. A clean stop
(`systemctl stop`) or host reboot still clears `/run`, so authorization state
resets to default off; after reboot systemd recreates the root-owned `0755`
directory and starts the enabled helper, which recreates `helper.sock`, while
durable `history_dir` history survives reboot. The gateway user unit runs a
bounded `ExecStartPre=... _wait-helper --config ... --timeout 30s` step that
waits for the root helper socket/readiness across the system/user systemd
manager boundary, and `mpm gateway start` enables the user unit so configured
services recover after reboot/login without manual commands. `mpm gateway
start` also installs/enables the background read-only activation monitor user
unit (`mpm-activation-monitor.service`, running `mpm activation monitor
--background --notify` non-interactively with the gateway, `Wants`/`PartOf`
lifecycle, systemd singleton plus the monitor observer lock refusing duplicate
instances; existing redaction/read-only behavior is unchanged; automatic
desktop notifications probe the existing user session bus for the desktop
notification service on startup and on each new event, so a monitor started
before graphical login recovers automatically without a restart and degrades
gracefully with bounded diagnostics on headless hosts, and a healthy active
monitor is restarted only when its unit changed or it is not active). Use
`mpm start`
and `mpm status [--json]` for a simple recovery/readiness view; optional
telemetry is started only when its unit is installed, and monitor readiness is
reported in `mpm status` and `mpm gateway status`. If the helper directory
or socket is absent, gateway preflight fails closed and `mpm gateway doctor`
reports an actionable diagnostic naming the missing directory/socket and the
explicit root provisioning command. For custom `worker_helper`/`history_dir`
paths outside `/run` and `/var/lib`, the rendered unit emits a comment instead
of a systemd directory directive; provision those root-owned directories
(`0755` for `worker_helper`, `0700` for `history_dir`) and run `provision`
before starting the gateway. The unit must run as root; do not add `User=`.
Without systemd, recreate `/run/mpm-remote-bash-helper` root-owned `0755`
after every reboot (`sudo install -d -o root -g root -m 0755 /run/mpm-remote-bash-helper`),
provision `/var/lib/mpm-remote-bash-helper` root-owned `0700`, and invoke the
helper command shown above before starting the gateway.

`worker_helper` names the helper's dedicated root-owned volatile directory
containing `helper.sock` (root helper; socket owned by the gateway service
identity with mode `0600`; `SO_PEERCRED` authenticates transport only) and
root-owned `state/` (`0700`; `state.json`, `.lock` `0600`). Because the
documented `worker_helper` is under `/run` (tmpfs), authorization state and
the helper socket are process/reboot-volatile: state survives gateway/helper
process restarts while `/run` remains, but is lost on host reboot and missing
state defaults off. `history_dir` names the separate durable root-owned `0700`
directory (default `/var/lib/mpm-remote-bash-helper`, provisioned above)
containing `history.json` and `.lock` (`0600`); it must not overlap
`worker_helper`. Redacted history retains the newest 1000 attempts across
gateway/helper restarts and host reboots, oldest trimmed first; only root (the
privileged helper and the staged root-owned `mpm-gateway remote-bash history`
command) can read it, and the gateway service identity, same-UID socket peers,
the restricted dedicated
identity and the outer sandbox cannot access it. The launcher also validates
the `worker_helper` directory's root ownership/safe mode/parent chain, binds
only it at `/run/mpm-remote-bash-helper` (never `history_dir`), binds approved
workspaces at `/workspaces/<label>`, and rewrites the worker policy paths. The
helper independently enforces operator enablement and mandatory redacted
history for every request (including direct same-UID socket peers): default
off; missing or invalid authorization denied; refusals/failures/timeouts
recorded; protected pre-execution audit; single in-place history record per
attempt (latest 1000); state/trusted paths rechecked before execution; active
work and descendants cancelled on disable. `status` and `doctor` always run
the read-only runtime identity/isolation/ownership probe, even while disabled,
and never claim verified readiness or isolation if it was skipped or failed.
It starts the sandbox under the real host-kernel dedicated UID/GID, verifies
`/proc/<pid>/status` real/effective UID/GID plus mode-appropriate
host-observed probe-file ownership (sandbox: approved workspace; home: operator
home directory), and refuses root/nobody, login-shell or gateway-service
identities. Diagnostics distinguish `identity`, `workspace`, `home` and
`isolation` failures, failed probes remove their disposable files, and
`effective` reports `sandbox|home` only when enabled and prerequisites plus the
real probe are verified (otherwise `disabled`). Missing or unverifiable
identity, helper socket, trusted path/mode/owner, isolation or workspace fails
closed in run, status and doctor with no fallback to the host/gateway user.
See MPM SPEC §6.25.

Local operator-only control is separate from `mpm bash on|off` and requires
root/sudo in helper-managed mode because state and durable history are
root-owned and a same-UID gateway peer must not control enablement:

```sh
sudo /opt/mpm/release/<rev>/bin/mpm-gateway remote-bash on|off|mode sandbox|home|status|history [--config PATH] [--json] [--limit N]
```

`on`/`off` update `<worker_helper>/state/state.json` (root-owned 0700 dir,
0600 file); `history` reads the root-owned durable `<history_dir>/history.json`
(0600); missing/corrupt/insecure state fails closed as disabled. `off` also
terminates active remote commands and descendants (the helper polls the
state). Remote callers and socket peers cannot enable/disable/change mode, read
history or change policy, permissions, limits or identity. Privileged
remote-bash commands (`on|off|mode|status|history|provision|refresh`) require
a verified root-owned, non-writable staged executable/release under sudo; never
invoke a user-writable release or PATH-resolved copy as root.

#### Simple routine commands: `mpm-omega on|off|status` (issue #392)

Explicit helper provisioning installs the stable, root-owned, release-independent
entry point `/usr/local/bin/mpm-omega`. Routine toggling no longer needs a
release directory or a long config argument:

```sh
sudo mpm-omega on      [--json]
sudo mpm-omega off     [--json]
sudo mpm-omega status  [--json]
```

- The entry point is a root-owned 0755 copy of the verified release gateway
  binary (a multi-call name: invoked as `mpm-omega` it runs the restricted
  on/off/status control; `mpm-gateway omega ...` is the same alias). Upgrade
  and rollback update it through the existing verified
  `remote-bash provision|refresh` workflow; it is never a user-writable
  wrapper or a path-dependent on `PATH`/release hash.
- Control is local root-operator only: non-root invocation is refused, the
  root-owned non-writable entrypoint and parent chain are revalidated under
  root, and setuid/real-vs-effective mismatches are refused (no
  privilege escalation, no passwordless sudo, no remote control).
- Without `--config` it reads the canonical root-owned helper policy
  `/etc/mpm-gateway/remote-bash-helper.json` via root-owned O_NOFOLLOW
  validation, resolves the canonical operator config through the existing
  `managed.config_path` binding, and uses the root policy's
  `remote_bash.worker_helper`/`history_dir` (the same state/history the
  privileged helper enforces). `--config PATH` selects an explicit root-owned,
  non-writable, non-symlink policy copy for staging/testing; a user-writable
  config is refused. Drift between the root policy and canonical operator
  config is reported without trusting the operator-writable copy for
  privileged state paths.
- `on` reuses the existing helper operator control and fails closed (exit
  nonzero, state unchanged) unless the trusted root policy and canonical
  operator config validate, canonical helper lifecycle readiness, mode
  validity and the real runtime prerequisites/isolation probe are verified;
  success reports the effective usable mode. It never falsely reports usable
  access, and a post-enable verification failure rolls back to disabled and
  reports the result (including any rollback failure). `off` always
  writes/confirms disabled state safely using the trusted root policy's state
  paths even when approved workspaces, the canonical operator config,
  prerequisites, mode or helper lifecycle fail (or reports already-default-off
  when the volatile helper directory is absent), and leaves mode, policy and
  durable history untouched. `status` is read-only and reports blockers and
  effective-disabled truthfully even when canonical config/workspace
  prerequisites fail, plus enabled/mode/mode_valid/effective, `usable`,
  `ready`, `readiness`, helper lifecycle diagnostics with actionable fixes
  (including unsafe entrypoint owner/mode or digest failure), and canonical
  policy/config paths; it exits nonzero when state/mode/helper-readiness/
  prerequisites/policy binding are not healthy. Default behavior remains off
  and sandbox; mode changes remain the independent `remote-bash mode
  sandbox|home` control.

### Operator-only sandbox|home mode (issue #377)

Remote Bash execution mode is a second, independent root-operator control:

```sh
sudo /opt/mpm/release/<rev>/bin/mpm-gateway remote-bash mode sandbox|home --config "$HOME/.config/mpm/gateway/gateway.json" [--json]
```

Invoke the root-owned staged `mpm-gateway` entrypoint directly (the staged
release must include it). The delegated `mpm gateway remote-bash ...` form is
usable only from a root-owned staged `mpm` whose sibling gateway matches the
approved launch manifest; an installed user-owned `mpm` on `PATH` is refused
under sudo and an unadopted staged sibling is refused as ambiguous. Both
surfaces enforce the same root-owned staged entrypoint check.

`on`/`off` never change the mode and `mode` never changes enablement;
effective execution is `disabled` when off, otherwise `mode`. Mode state is a
root-owned `0600` `mode.json` in the volatile root-owned `state/` directory
under `worker_helper` (absent = `sandbox`; strict version/mode/fields/fowner/
mode/parent validation; atomic replacement under the state lock). It survives
helper/gateway restarts, is cleared by a clean stop/host reboot (resetting to
off+sandbox), and invalid/corrupt/unsafe mode state fails closed in run,
status and doctor (`state_invalid`) with no sandbox fallback. Switching mode
cancels active commands/descendants (`mode_changed`). The remote
`omega_bash_run` schema is unchanged.

`mode home` derives its target solely from the root helper's
`--allowed-uid/--allowed-gid` and `/etc/passwd` (matching non-root/non-nobody
login account and gid; real non-symlink home dir owned by that uid:gid; not
`/`/`/nonexistent`; not overlapping trusted/system/helper/state/history
paths). `mode home` preflights this target before writing `mode.json`; later
degradation fails closed with `home_access_unavailable` in run, status and
doctor. Home mode keeps the same `--unshare-all --clearenv` nested bubblewrap
isolation, read-only system paths, approved workspace `/workspace`, limits and
root redacted history, and adds the validated operator home bound read-write
at the same path running under the validated operator UID/GID (no network, no
`/run`/privileged IPC, no inherited credentials, `no_new_privs`, zero
capabilities, no root/setuid elevation). The home-mode probe verifies identity
and a disposable operator-home file/ownership; the approved workspace remains
bound but may be inaccessible to the operator identity when it is owned
exclusively by the dedicated sandbox identity (sandbox mode verifies its
workspace probe instead). Status/doctor show `enabled`, `mode`, `mode_valid`,
`effective`, `mode_updated_at[_rfc3339]`, mode blockers and home target
identity, and always run the mode-appropriate real probe even when disabled;
`effective` is `disabled` whenever prerequisites or the probe are not verified. History records and gateway audit carry a bounded `mode` where
known.

**EXPOSURE WARNING:** home mode intentionally grants Omega read/write access
to all operator-user readable/writable home files, including configuration,
credentials, keys, shell history/rc, `.ssh`/`.gnupg`, gateway config/tunnel
runtime key, the MPM repository/database/releases and audit/log files. Kernel
credentials/`no_new_privs`/user namespaces prevent direct root/setuid
elevation inside the sandbox, but indirect elevation cannot be structurally
guaranteed: any later operator action that runs a user-writable file as root
(for example sudo on a user-writable release, script, binary or PATH entry)
could execute Omega-influenced code. Use only root-owned staged executables
under sudo. If credential confidentiality from Omega is required, stay in
sandbox mode or use a dedicated restricted workspace.

Existing explicit `permitted_operations` lists do not gain `omega_bash_run`
automatically; the operator adds it after an approved installation, configures
the block, runs `mpm gateway doctor` and restarts. The gateway's
operator-editable config may remain gateway-readable, but the privileged
helper config must be the root-owned copy above and kept in sync by the
operator.

## Never in configuration

No literal credentials or API keys; no caller-selected identity; no mode
selection from a tool argument or MCP metadata; no project ACL; no generic
HTTP listener; no secondary authoritative database, replica or shadow store.
No command argument may carry a literal credential; no config, source
control, log or support export may contain one.

## RCN-003B1-O-R1 clarifications

- `managed.config_path` is the single canonical operator config path. setup
  writes it; unit, tunnel profile and readiness smoke all use it. An absent,
  relocated or unreadable canonical config is a hard failure, not a silent
  default.
- `credential_ref` is validated as exactly `file:<absolute path>` or
  `env:<NAME>` by setup, config loading, doctor and start. A bare literal is
  refused before any file is written and is never displayed.
- `tunnel.id` must match `tunnel_<32 lowercase hex>` with an optional
  four-character namespace; newline/control-character injection is refused.
- `start` revalidates all requirements on every invocation (no reliance on an
  earlier setup or doctor run). A FAIL exits nonzero before service startup.
- Live-mode binds refuse symlink components at the database, WAL, SHM, audit
  and asset paths. A test live-root override is honoured only when the pinned
  gateway binary is a `managedtest` build; the release build cannot be
  redirected by a leaked environment variable.
- `status` reports `unit_active`, `mcp_ready` (bounded retrieval smoke bound to
  current config and service identity) and `tunnel_connected` as distinct
  values. Tunnel health is the shared bounded evidence model:
  `health_state` is `observed_connected`, `observed_disconnected`, `stale`,
  `unknown` or `unavailable`; `tunnel_connected` is true/false only for a
  fresh explicit `observed_connected`/`observed_disconnected` observation and
  null otherwise (stale or missing evidence is never a definite disconnect or
  healthy). Freshness comes from the tunnel-client `/health` snapshot's
  `snapshot_at` (30s window), not the once-written `health-url` pointer file's
  mtime. `health_observation_age_seconds`, `health_observation_reason`,
  `health_observation_source`, `health_observed_at` and `health_remediation`
  expose age/reason/remediation. The fresh producer `/health` snapshot is the
  sole connectivity evidence; local gateway audit success (including the
  loopback smoke) is never treated as tunnel health. Health requests are
  loopback-only, refuse HTTP redirects and never use an ambient HTTP proxy.
  Health URLs are never printed; the dashboard consumes this existing status
  provider read-only and does not launch probes or infer connectivity from the
  active unit alone.
- `serve` requires kernel-observed confinement and launcher ancestry; a
  caller-created proof file, token or namespace claim cannot activate worker
  mode. Remaining trust assumption: the local operator and trusted launcher
  binary are inside the trusted computing base; no resistance to a hostile
  privileged host administrator is claimed.
- `setup --adopt-release` explicitly rebinds an existing valid config to the
  running release layout after verifying the gateway's compiled pins and the
  same-release `mpm-mcp` executable. It updates only release-scoped paths
  (backend/tunnel-client/launcher/manifest), preserves the tunnel id,
  credential reference, audit path/history, mode, identity, limits,
  operations and correspondence allowlist, stages both files before replacing
  either, writes 0600 `.pre-adopt-release` backups, rolls back on failure,
  leaves a fail-closed `.adopt-release-transaction` marker plus backups if
  interrupted, and never starts or enables the service. An interrupted marker
  blocks ordinary setup, `setup --adopt-release` (including an already-matching
  unchanged retry), `doctor`, preflight, `start` and `restart` before side
  effects, while `stop` remains available; the marker is never silently
  cleared. The prior release and backups remain the explicit rollback path.
  Ordinary `setup` never rewrites an existing config's pinned manifest to
  another release, and conflicting duplicate `--adopt-release` flags are
  refused before mutation.


## Unified read-only diagnostic logs — issue #381

`omega_logs` is one strict read-only operation added to the exact allowlist
(31 operations total). It accepts only `source`, `severity`, `since`, `until`,
`session`, `limit` (1..25, default 25) and `cursor`; caller-supplied project,
agent, sender, path, unit, journal, backend, tool, workspace or max-byte
overrides are refused before any backend call. Fixed Omega identity/project
comes from trusted configuration.

The gateway calls the backend `mpm_system` / `logs` action with the fixed
project/agent and one extra candidate, merges its own metadata-only gateway
audit JSONL under the same cursor, and returns only sanitized metadata from
`audit`, `watchdog`, `invocations`, `activation`, `gateway` and `coordination`.
Local-only `mirror`/`update` metadata and fixed journal tails return a truthful
`denied` source status; no filesystem path or `journalctl` is reachable through
the gateway or backend. Missing required project/agent/session provenance and
exact session mismatches (including absent session) are dropped fail-closed
with truthful source status; host `audit`/`watchdog` metadata may omit
project/agent. Cursor timestamps are canonicalized and same-timestamp ties
paginate without gaps. The complete response is capped below both
`max_response_bytes` and 16 KiB (below the 20,480-byte MCP output-policy spill
threshold), with cursor continuation preserved when entries are trimmed; there
is no partial entry and no recursive spill. Gateway audit records only metadata
(`operation=omega_logs`, outcome `logs_read`).

**Exposure is explicit:** existing `permitted_operations` lists are not widened
automatically by upgrade or `setup --adopt-release`. After an
operator-approved release installation, back up the config, add `omega_logs`
to `permitted_operations`, run `mpm gateway doctor`, restart the gateway,
refresh the connector/plugin tool schema from gateway `tools/list`, and verify
with a bounded read. No live configuration, installation or restart is
performed by the implementation.
