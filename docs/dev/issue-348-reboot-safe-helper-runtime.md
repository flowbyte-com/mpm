# Issue #348 — reboot-safe remote Bash helper runtime directory and provisioning

**Status:** implementation in focused branch
`fix/issue-348-reboot-safe-helper-runtime` on canonical main
`f66615d8c63888fc981be99f645cdd245845a468` (tree
`96288cb9831c7c04a6e39c6127a2cb8e1ef6fc03`). Source, tests and operator
runbook only. No root/live service, installation, gateway config, Bash
execution, credential, activation or policy change was performed; MPM SPEC was
not edited (avoids the concurrent wake/core issue #282/#283 scope).

## Observed failure and root cause

After an operator reboot, `/run/mpm-remote-bash-helper` was absent because
`/run` is tmpfs, and gateway preflight correctly failed closed:

```
start: preflight: remote_bash.prerequisites: identity: dedicated host identity unverified: worker_helper unavailable: lstat /run/mpm-remote-bash-helper: no such file or directory
```

The failure was both a provisioning gap and a diagnostics gap:

- The documented helper setup was a one-shot manual `sudo install -d ... /run/...`
  plus a foreground `sudo ... _remote-bash-helper` invocation, not a boot
  service, so nothing recreated the volatile directory or the helper socket
  after reboot.
- The fail-closed error named the missing directory but gave no remediation
  path to the helper service or its systemd runtime-directory unit.

The fail-closed preflight, root ownership/mode checks, helper identity/isolation
probe, durable history semantics and default-off policy are unchanged.

## Implementation

- **Actionable fail-closed diagnostics.** `validateHelperDir` now reports a
  missing `worker_helper` directory as a volatile `/run` reboot loss and names
  the privileged helper systemd unit's `RuntimeDirectory=` remediation and
  `gateway/CONFIGURATION.md`; missing `helper.sock` names the helper service
  and root-owned `0755` directory requirement. The helper's own config load
  reports the same missing-directory hint. No prerequisite is weakened and no
  directory/socket is created by preflight.
- **Rendered root helper systemd unit.** `managed.RemoteBashHelperUnitText`
  renders the existing privileged helper invocation as an enabled root system
  unit (`mpm-remote-bash-helper.service`), exposed by
  `mpm-gateway _remote-bash-helper --config PATH --allowed-uid UID --allowed-gid GID --print-systemd-unit`.
  For the documented `/run/mpm-remote-bash-helper` and
  `/var/lib/mpm-remote-bash-helper` paths it emits
  `RuntimeDirectory=mpm-remote-bash-helper` (`RuntimeDirectoryMode=0755`) and
  `StateDirectory=mpm-remote-bash-helper` (`StateDirectoryMode=0700`), so
  systemd recreates the root-owned volatile directory at boot before the
  helper creates `helper.sock`; durable history survives reboot and volatile
  state remains default off. `Restart=always`, `WantedBy=multi-user.target`
  and no `User=` keep the helper running as root. Custom paths outside
  `/run`/`/var/lib` are not silently auto-created; the unit emits comments
  requiring explicit root-owned operator provisioning.
- **Operator runbook.** `gateway/CONFIGURATION.md` documents rendering the
  unit, `systemctl daemon-reload`/`enable --now`, checking helper status before
  `mpm gateway start`, the non-systemd manual fallback, and custom-path
  provisioning. `gateway/README.md`, `gateway/SECURITY.md` and
  `gateway/TOOL-CONTRACT.md` cross-reference the unit and fail-closed
  diagnostic. No SPEC edit.

## Operator procedure (summary)

1. Install the root-owned helper binary and root-owned helper config copy.
2. Render the unit with `--print-systemd-unit` and install it as
   `/etc/systemd/system/mpm-remote-bash-helper.service` (root-owned `0644`).
3. `sudo systemctl daemon-reload && sudo systemctl enable --now mpm-remote-bash-helper.service`.
4. Start/restart the gateway only after `systemctl status` shows the helper
   active; `mpm gateway doctor` verifies helper readiness and fails closed if
   not ready.
5. After reboot, systemd recreates `/run/mpm-remote-bash-helper` root-owned
   `0755` and starts the helper; durable history remains under
   `/var/lib/mpm-remote-bash-helper`, while remote Bash stays default off until
   the root operator re-enables it.

## Verification (isolated/disposable only)

- `gateway/internal/remotebash` tests reproduce an absent volatile helper
  directory with durable history present: preflight fails closed with the
  actionable directory/service/unit diagnostic, creates nothing, refuses Run
  with `identity_unavailable`, leaves durable history intact (`0700`/`0600`),
  and defaults authorization off. A missing-socket test pins the service
  diagnostic.
- `gateway/internal/managed` tests pin the rendered unit's `ExecStart`,
  `RuntimeDirectory=` with mode `0755`, `StateDirectory=` with mode `0700`,
  `Restart=always`, `WantedBy=multi-user.target`, absence of `User=`, default
  history directory, nested `/run` handling, custom-path comments and invalid
  input refusals.
- Local gateway package tests, `make docs-check` and exact-head CI validate the
  source change; no live helper/service/Bash operation is performed here.
