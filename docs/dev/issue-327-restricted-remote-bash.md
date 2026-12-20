# Issue #327 — restricted remote Bash for fixed Omega/project through gateway

**Status:** implementation in focused branch
`feat/issue-327-restricted-remote-bash` on canonical MPM main
`1f1a17857fc4c8bd4978be1fd1e0593fc9150ae2`; awaiting exact-head CI and
independent review. No live enablement, account, permission, gateway config,
service, connector or activation change was performed.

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
- **Nested isolation and identity.** Each attempt verifies the configured
  identity against `/etc/passwd` (name/uid/gid match, restricted non-login
  shell, never root/nobody or host uid/gid) and runs an exact nested-bubblewrap
  probe requiring the command identity to report the configured uid/gid. The
  command runs with `bwrap --unshare-all --die-with-parent --clearenv
  --new-session`, minimal read-only `/usr`, `/lib`, `/lib64`, `/etc`, `/bin`,
  `/sbin`, only the selected workspace at `/workspace`, tmpfs `/tmp`, `/proc`,
  `/dev`, explicit uid/gid and minimal PATH/HOME/TMPDIR/LANG. Any identity,
  bubblewrap/user-namespace, probe or workspace failure refuses with
  `identity_unavailable` / `isolation_unavailable` /
  `workspace_not_approved`; there is no host-user fallback.
- **Bounds, disable and descendants.** Runtime, output (validated against the
  gateway response cap for worst-case JSON escaping), command size, CPU,
  memory, file size and open files are bounded. Process-count `RLIMIT_NPROC`
  is not used because it would count the shared host service user's
  processes. Timeout/cancellation/disable signals the sandbox process group,
  then SIGKILLs after a grace period; nested PID namespace teardown plus
  process-group cleanup removes descendants. `mpm gateway remote-bash off`
  writes the private state file atomically and active attempts poll it and
  terminate as cancelled/`disabled`; new runs are blocked.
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
  `CONFIGURATION.md`, `README.md` and `SECURITY.md` document the contract,
  limits, operator prerequisites and the explicit limitation below.

## Explicit limitation / blocker

The unprivileged gateway user service cannot switch the host-kernel uid
without a privileged helper. The nested user namespace maps the configured
dedicated identity to the gateway service user's outer uid, so the sandboxed
process runs as the dedicated in-namespace uid/gid with no host credentials,
control plane, network or unapproved paths visible, but the host kernel still
accounts it to the gateway service user. If host-kernel-level uid separation
is required, it needs an operator-provisioned privileged helper/service; the
feature fails closed unless the configured identity and isolation prerequisites
are actually enforced. The operator must provision a dedicated restricted
non-root/non-login OS account, bubblewrap with user namespaces enabled, and
approved real non-symlink workspace directories before enabling remote Bash.

## Verification (disposable only)

- `gateway/internal/remotebash` unit tests: default off/status creates no
  files; on/off persistence across restart; success/output bounds and no
  stdout/stderr in history; redaction before persistence; refusal records and
  fail-closed identity/workspace/probe negative controls; timeout,
  cancellation and disable terminating a descendant process; history trimming
  to latest 1000; insecure/corrupt state and history fail-closed; sandbox argv
  contains required isolation controls and no host home/credential/network
  references; optional real nested-bubblewrap containment test skips when
  user namespaces are unavailable.
- `gateway/internal/policy` tests pin the 26-operation surface and refuse
  overrides, paths, unapproved workspaces, control/oversized commands and
  drifted/unconfigured identity.
- `gateway/internal/config` tests validate the optional policy block and
  refuse host/root/nobody/partial identity, bad/symlink/missing workspaces and
  out-of-range limits.
- `gateway/internal/gateway` tests verify default-off refusal, metadata-only
  audit without command text, and override/unapproved-workspace refusals.
- `cmd/mpm` tests cover `mpm gateway remote-bash` delegation validation and
  the updated gateway verb surface; `make docs-check` passes.
- The launcher script was syntax-checked (`python3 -m py_compile`); real
  launcher/bubblewrap acceptance runs in the canonical release-acceptance job
  where bubblewrap/user namespaces are available.

## Not performed

No merge, installation, deployment, live enablement, permission/account/
gateway-config/service/connector/activation change, or unrelated work.
