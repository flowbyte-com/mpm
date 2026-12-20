# Issue #327 — restricted remote Bash for fixed Omega/project through gateway

**Status:** remediation in focused branch
`feat/issue-327-restricted-remote-bash` addressing Charlie's REQUEST CHANGES
review at rejected head `84c891a03b725034560f58ffc2cf5b4d279b8dd5` / tree
`ab2313b482121cc1f59be67c12a1fefb6ff64c92` (base
`1f1a17857fc4c8bd4978be1fd1e0593fc9150ae2`). No live enablement, account,
permission, gateway config, service, connector or activation change was
performed.

**Update (issues #330/#331):** the privileged helper was subsequently hardened
to own root-only volatile operator state under `<worker_helper>/state`,
separate durable redacted history under `remote_bash.history_dir` (default
`/var/lib/mpm-remote-bash-helper`, newest 1000 across restarts/reboots), honest
disabled probe validation in status/doctor, enablement/audit/trusted paths for
every request (including same-UID direct peers), and root/sudo operator
control. Where this historical issue note says workspace `remote-bash`
state/history or non-root control, issue #330
(`docs/dev/issue-330-remote-bash-helper-hardening.md`) and MPM SPEC §6.25 are
authoritative.

**Scope:** add one strict gateway operation, `omega_bash_run`, for the fixed
authenticated Omega identity/project (`omega` / `cpj-f2fe1ca0fc4475d6` /
`omega`) over the existing gateway allowlist. It is separate from the local
operator-only `mpm bash on|off` switch, disabled by default (including after
restart), cannot be enabled or reconfigured remotely, and fails closed unless
a dedicated restricted non-host non-login OS identity, nested bubblewrap
isolation and operator-approved workspaces are all verified.

## Implementation

- **Gateway operation and policy.** `omega_bash_run` accepts only an
  operator-approved workspace label and bounded command string. Fixed
  Omega/project identity comes from trusted config; all overrides of
  project/sender/address/owner/identity/uid/gid/enabled/policy/permissions/
  limits/timeout/output/path/approved workspaces and unknown fields are
  refused before execution. The gateway-local path never calls the backend
  `mpm-mcp` child; audit adds only the metadata outcome `remote_bash_run`.
- **Operator policy.** Optional strict `remote_bash` config block holds the
  dedicated identity, approved workspaces and fixed limits (timeout, output,
  command size, CPU, memory, file size, open files). The launcher binds only
  approved workspaces into the outer boundary at `/workspaces/<label>` and the
  private `remote-bash` state directory at `/pilot/remote-bash`; the worker
  config is rewritten to those sandbox paths. Existing explicit
  `permitted_operations` allowlists are not widened automatically.
- **Host-kernel identity helper and nested isolation.** The unprivileged
  gateway worker cannot switch host UID/GID itself; every probe and command
  goes through the operator-provisioned privileged helper
  (`mpm-gateway _remote-bash-helper --config <host-config> --allowed-uid <uid>
  --allowed-gid <gid>`) serving `remote_bash.worker_helper/helper.sock`
  (peer-checked by `SO_PEERCRED`). The helper re-reads the operator config per
  request, refuses root/nobody/login-shell/gateway-service identity, starts a
  handshake worker with real/effective/saved/fs host UID/GID set to the
  dedicated identity and no supplementary groups, verifies actual host
  `/proc/self/status` and independently `/proc/<pid>/status` UID/GID fields,
  then releases it to exec the nested sandbox as the same host identity. The
  probe also creates a host-visible workspace file and verifies its
  host-observed owner UID/GID equals the dedicated identity; namespace-only
  mapping is not accepted. The command runs with `bwrap --unshare-all
  --die-with-parent --clearenv --new-session`, minimal read-only `/usr`,
  `/lib`, `/lib64`, `/etc`, `/bin`, `/sbin`, only the selected workspace at
  `/workspace`, tmpfs `/tmp`, `/proc`, `/dev`, explicit uid/gid and minimal
  PATH/HOME/TMPDIR/LANG. Any missing/unverifiable helper, identity,
  bubblewrap/user-namespace, probe or workspace failure refuses in run, status
  and doctor with `identity_unavailable` / `isolation_unavailable` /
  `workspace_not_approved`; there is no host-user or gateway-user fallback.
- **Bounds, disable and descendants.** Runtime, output (validated against the
  gateway response cap for worst-case JSON escaping), command size, CPU,
  memory, file size and open files are bounded. Process-count `RLIMIT_NPROC`
  is not used because it would count the shared host service user's
  processes. Timeout/cancellation/disable half-closes the helper request; the
  root helper sends SIGTERM to the sandbox process group and SIGKILL after a
  grace period; nested PID namespace teardown plus process-group cleanup
  removes descendants. `mpm gateway remote-bash off` writes the private state
  file atomically, active attempts poll it and cancel as cancelled/`disabled`,
  and new runs are blocked.
- **Private history and local control.** The newest 1000 attempts (including
  refusals, failures, timeouts and disable cancellations) are stored in a
  private workspace `remote-bash/history.json` (0700 dir, 0600 files,
  owner/symlink/mode checks, flock + mutex + atomic temp+fsync+rename) with
  bounded sanitized/redacted command text and no stdout/stderr, environment
  or output paths. Pre-execution history write failure fails closed. Local
  operator-only control is `mpm gateway remote-bash on|off|status|history`,
  delegated through the existing `mpm gateway` namespace and separate from
  local `mpm bash`.
- **Documentation.** MPM SPEC §6.25, gateway `TOOL-CONTRACT.md`,
  `CONFIGURATION.md`, `README.md`, `SECURITY.md` and `ARCHITECTURE.md`
  document the contract, limits and operator prerequisites including the
  privileged host-identity helper service.

## Operator prerequisites / limitations

The operator must provision a dedicated restricted non-root, non-login OS
account, bubblewrap with user namespaces enabled, approved real non-symlink
workspace directories writable by that dedicated identity, and run
`mpm-gateway _remote-bash-helper --config <host-gateway.json> --allowed-uid
<gateway-service-uid> --allowed-gid <gateway-service-gid>` as root with a
dedicated `remote_bash.worker_helper` directory. Without that helper (or when
host identity/ownership cannot be verified) run, status and doctor fail closed.
This source remediation performs no live account, permission, helper-service or
gateway-config provisioning; the operator installs/enables the helper only
after an approved release.

## Verification (disposable only)

- `gateway/internal/remotebash` unit tests: default off/status creates no
  files; on/off persistence across restart; success/output bounds and no
  stdout/stderr in history; redaction before persistence; refusal records and
  fail-closed identity/helper/workspace/probe negative controls including
  missing helper socket and mismatched host UID/GID/file ownership; timeout,
  cancellation and disable terminating a descendant process; history trimming
  to latest 1000; insecure/corrupt state and history fail-closed; sandbox argv
  contains required isolation controls and no host home/credential/network
  references.
- `gateway/internal/config` tests validate the optional policy block,
  `worker_helper` syntax and refuse host/root/nobody/partial identity,
  bad/symlink/missing workspaces and out-of-range limits.
- `gateway/internal/managed` tests verify doctor fails closed with
  `remote_bash.prerequisites FAIL` when the host-identity helper is missing.
- `gateway/internal/policy` tests pin the 26-operation surface and refuse
  overrides, paths, unapproved workspaces, control/oversized commands and
  drifted/unconfigured identity.
- `gateway/internal/gateway` tests verify default-off refusal, metadata-only
  audit without command text, and override/unapproved-workspace refusals.
- `cmd/mpm` tests cover `mpm gateway remote-bash` delegation validation and
  the updated gateway verb surface; `make docs-check` passes.
- `make test-release` is verbose so per-test PASS/SKIP is visible. The
  non-short `make test-release-remote-bash` target (wired into CI's
  release-acceptance job and local `release-gate`) runs the real privileged
  helper through disposable sudo, the real nested bubblewrap sandbox, host
  identity/ownership proof, gateway-service-UID refusal, missing-helper
  status/doctor refusal, and active disable terminating a running command and
  descendants. Under `MPM_RELEASE_ACCEPTANCE_REQUIRE_HOST_HELPER=1` missing
  prerequisites fail rather than skip.

## Not performed

No merge, installation, deployment, live enablement, permission/account/
gateway-config/service/connector/activation change, or unrelated work.
