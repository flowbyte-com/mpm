# Issue #373 — simplify MPM startup and privileged helper lifecycle after reboot

**Status:** implementation on branch `fix/issue-373-startup-helper-lifecycle`
based on canonical main `ad98e1eec70c42d6cf605e11363b13d2944c4b28`. Source,
tests and operator runbook only; no live service, helper, config, release,
credential, policy or privilege change was performed in this work.

## Observed failure and root cause

After the 2026-12-26 host reboot on the installed `ad98e1ee` release:

- `mpm-scheduler` recovered through its enabled user unit.
- The gateway stayed unavailable because `/run/mpm-remote-bash-helper` was
  absent (tmpfs `/run` cleared) and the documented root helper unit had not
  been installed/enabled by a supported lifecycle.
- The root-owned helper binary was stale and lacked `--print-systemd-unit`.
- The operator had to refresh the helper binary manually, render the unit
  manually, adjust its hard-coded `ExecStart` path to the installed
  `/usr/local/libexec/mpm/mpm-gateway`, enable the service and restart the
  gateway.
- `mpm gateway start` wrote/started the user unit but did not enable it for
  reboot/login recovery, and the system/user systemd boundary had no explicit
  readiness ordering step.

## Implementation

- **Explicit privileged provisioning/refresh (no auto-elevation).**
  `sudo mpm gateway remote-bash provision|refresh --config PATH [--allowed-uid
  UID --allowed-gid GID] [--json]` (allowed ids default to `SUDO_UID`/`SUDO_GID`
  under sudo) requires an independent trust root: the elevated entrypoint and
  release/staging tree must be root-owned and not group/other-writable, and
  verifies the running gateway executable against its versioned release
  manifest `trusted/gateway-release.json` (gateway, backend, tunnel client and
  launcher digests/paths). A user-writable release tree is refused even when
  binary and manifest are rewritten together for the same user; operators
  stage the verified release root-owned and invoke its staged `mpm` entrypoint. It installs
  or refreshes the root-owned helper binary at
  `/usr/local/libexec/mpm/mpm-gateway` (`0755`), creates the root-owned policy
  copy at `/etc/mpm-gateway/remote-bash-helper.json` (`0600`) only when absent
  while preserving an existing valid root policy untouched,
  renders `/etc/systemd/system/mpm-remote-bash-helper.service` with the actual
  installed executable/config paths, then runs `systemctl daemon-reload`,
  `systemctl enable` and `systemctl restart` for the existing root unit and
  reports bounded socket readiness. It refuses non-root execution with an
  explicit sudo instruction and never invokes sudo or any privilege-escalation
  path.
- **Actionable helper lifecycle diagnostics.** `mpm gateway doctor` adds a
  `remote_bash.helper_lifecycle` check alongside the existing
  `remote_bash.prerequisites`; `mpm gateway status`, `mpm gateway remote-bash
  status` and `mpm status` also report missing/stale helper binary, missing or
  disabled unit, unit `ExecStart` executable/config path mismatch, missing
  root policy and missing socket with exact remediation commands. Preflight
  remains fail-closed.
- **Cross system/user systemd boundary and reboot recovery.** The gateway user
  unit now includes `RequiresMountsFor=%h` and a bounded
  `ExecStartPre=... _wait-helper --config ... --timeout 30s` step that waits
  for the root helper socket/readiness (and exits immediately when
  `remote_bash` is not configured). `mpm gateway start` writes the unit and
  enables the user unit (`systemctl --user enable`); an already-active gateway
  with a valid readiness record is an idempotent success. The helper unit's
  existing `RuntimeDirectory=`/`StateDirectory=` recreate `/run` (`0755`) and
  preserve durable history (`0700`); remote Bash stays default-off after reboot
  and history survives.
- **Activation monitor auto-start with gateway (operator clarification).**
  `mpm gateway start` also writes/enables/restarts the existing read-only
  activation monitor as the background user unit
  `mpm-activation-monitor.service` (`mpm activation monitor --background
  --notify`, no terminal/dashboard, existing redaction/read-only preserved).
  Automatic `--notify` desktop notifications are preserved only when a
  graphical display session (DISPLAY/WAYLAND_DISPLAY) and a reachable user bus
  are available; a headless systemd user session with only a bus is detected
  and skips notifications gracefully (observer continues). The unit uses
  `PartOf=`/`WantedBy=mpm-gateway.service` and the gateway unit
  `Wants=mpm-activation-monitor.service`; the monitor's new `--background` mode
  acquires the existing observer lock so duplicate instances fail closed (plus
  systemd singleton). Monitor inspection interprets real non-zero systemctl
  states (inactive/failed/disabled) as authoritative rather than reporting
  systemd unavailable, and `mpm gateway start` restarts the monitor only when
  its unit changed or it is not active (a healthy `mpm start` is idempotent).
  Monitor readiness is included in `mpm status --json`/text services and
  `mpm gateway status`.
- **Simple `mpm start` / `mpm status [--json]` recovery view.** `mpm start`
  enables/starts installed scheduler and optional telemetry user units (absent
  telemetry is skipped, not failed), treats the non-optional scheduler as
  required for overall readiness, starts or recovers the configured gateway
  through `mpm gateway start` (restarting only when active but unready), and
  rejects unknown arguments/flags before any side effect. It reports blocked
  root helper provisioning with explicit sudo remediation. It never escalates
  privilege or introduces a new supervisor. `mpm status` gains
  an additive `services` section/JSON object (scheduler, gateway, optional
  telemetry, remote-bash helper readiness) while preserving existing fields.
- **Docs/runbook.** Updated `gateway/CONFIGURATION.md`, `gateway/README.md`,
  `gateway/SECURITY.md`, `gateway/TOOL-CONTRACT.md`, `docs/INSTALL.md` and
  `docs/SPEC.md` with the provisioning lifecycle, diagnostics, reboot recovery
  behavior and operator reboot verification.

## Operator procedure (summary)

1. `mpm status --json` / `mpm gateway doctor` show service and helper
   readiness with actionable hints.
2. `mpm start --json` enables and starts configured services (scheduler,
   optional telemetry only when installed, configured gateway); no sudo.
3. If `remote_bash` is configured, stage the verified release in a
   root-owned non-writable path and explicitly run its entrypoint as root:
   `sudo /opt/mpm/release/<rev>/bin/mpm gateway remote-bash provision --config "$HOME/.config/mpm/gateway/gateway.json"`
   (or `refresh` after an approved release update). Existing root policy copy
   is preserved; explicit flags are available when SUDO_UID/SUDO_GID are not
   present.
4. Reboot/login verification: `mpm status`, `mpm gateway status --json`,
   `systemctl --user is-active mpm-scheduler.service mpm-gateway.service`,
   `systemctl is-active mpm-remote-bash-helper.service`; verify remote Bash is
   still disabled/default-off and durable history survived.

## Verification (isolated/disposable only)

- Gateway package tests: trusted root-owned non-writable release tree and
  co-tampered binary+manifest refusal, release manifest verification/tamper
  refusal, root refusal/no-escalation, provisioning and refresh (root binary
  digest/mode, policy create/preserve, unit paths, systemd reload/enable/
  restart call order), monitor non-zero state parsing (inactive/failed/
  disabled), healthy-start monitor no-restart idempotence, missing/stale/path-
  mismatch diagnostics and `_wait-helper` timeout behavior.
- Core CLI tests: disposable service fixtures for `mpm start`/services readiness
  (scheduler/optional telemetry enable+start, configured gateway start or
  active-unready restart, activation monitor auto-start/readiness and blocked
  helper reporting without sudo, `--json` shape/text rendering), background
  monitor non-interactive single-instance read-only integration test, and
  existing help/option/registry contracts.
- Gateway monitor unit rendering/write/inspection tests (non-interactive
  `--background`, gateway lifecycle Wants/PartOf, escaped env, 0600 unit,
  readiness from systemd).
- Local package tests, `make docs-check`, build and exact-head CI validate the
  source change; no live helper/service/Bash/config/activation operation is
  performed.
