# INSTALL.md

> **Audience:** both humans and agents. Prose explains *why*. Commands are the
> *what*. Both finish the section with the same understanding.
>
> **TL;DR:** `./install.sh` — done. No sudo required.

Install the MPM cognitive substrate in your user context. Result: a
production-grade agent stack with everything in `$HOME`, isolated from
other users on the host, secured at 0700/0600 by the installer at
provisioning time and re-tightened by the binary's startup gate on every
boot (defence in depth).

For background and design rationale, see [Technical specification](SPEC.md).

---

## Prerequisites

| Requirement | Verify with | Pass criterion |
|---|---|---|
| Linux with systemd (any user) | `systemctl --version` | systemd ≥ 240 |
| Go 1.26+ | `go version` | version ≥ go1.26 |
| Node.js (host tooling only) | `node -v` | version ≥ v22 |
| LLM API key | configured in host config | auth block present |

`sudo` is **not required**. The installer runs entirely in your user
context — no `/var/lib/mpm`, no `/etc/systemd/system` writes, no system
state mutations outside `$HOME`. The legacy `--system` install path
has been removed.

---

## 1. Recommended install: `./install.sh`

> **Why this is the default:** a single command, no sudo, runs entirely in
> your user context. The script detects existing legacy system services and
> offers to tear them down before installing the new user-space one. Handles
> idempotent re-runs, MCP registration, lingering enable, and post-install
> validation. The script logs each phase and fails loudly on any error.

### 1a. Clone and install

`~/.mpm` is the canonical install location. It is simultaneously the Git
checkout and the runtime root, so the source you just cloned is the same
tree that will hold your database, binaries, and backups.

```bash
git clone https://github.com/flowbyte-com/mpm ~/src/mpm
cd ~/src/mpm
./install.sh
```

The co-location is intentional and git-safe. Everything MPM writes at runtime
— `src/db/`, `backups/`, `blobs/`, `run/`, `bin/`, `active.json`,
`toxicphrases.txt`, `config/` — is gitignored, so normal operation never
dirties your checkout or exposes your database to Git. The source directories
that also live at that root (`mode/`, `persona/`) are treated as
source-owned: MPM will not bulk-delete them from a checkout.

**Advanced — alternate checkout.** `install.sh` also supports running from a
checkout somewhere else (for example `~/projects/mpm`) while still installing
the binaries and runtime state under `~/.mpm`. Use this when you want the
source kept out of the runtime root. It is fully supported, but `~/.mpm` is
the primary layout and the one the rest of this document describes.

What the script does, in order:
1. **Preflight** — checks Go, systemd, project layout. Detects legacy
   `/etc/systemd/system/mpm-scheduler.service` and offers to disable it
   (avoids split-brain dual-scheduler scenario for upgrading testers).
   Detects legacy data at `/var/lib/mpm/mpm.db` and warns about migration.
2. **Build** — `make build` produces the core binaries and the separate
   `mpm-gateway` executable in `.build/bin/` (a checkout-local scratch
   directory; `make build` never writes the install prefix)
3. **Binaries** — installs `mpm`, `mpm-gateway`, `mpm-scheduler`, `mpm-critic`,
   `mpm-mcp`, and `mpm-telemetry` to `$HOME/.mpm/bin/`. The CLI binary at
   `$HOME/.mpm/bin/mpm` is the compiled Go binary itself; it defaults
   `MPM_WORKSPACE` to `$HOME/.mpm` internally via
   `internal/core/config.GetMPMDir()` so no shell wrapper is required.
4. **Data directory** — creates `$HOME/.mpm/{src/db,backups/critic-pre}` at
   mode 0700 (installer-enforced; a pre-existing permissive directory is
   hardened on re-install). The binary's startup gate additionally
   tightens the data root to 0700 and files inside `src/db/` and
   `backups/` to 0600 — defence in depth.
5. **Systemd service (user)** — installs
   `$HOME/.config/systemd/user/mpm-scheduler.service`, enables lingering
   via `loginctl enable-linger`, enables and starts the service
6. **Host integration** — reconciles the installed host managed block
   (`~/.config/opencode/AGENTS.md`) to the current canonical render. The
   reconciler is host-agnostic: it discovers the adapters that ship with
   this release and touches nothing on a machine that does not already
   use them.
7. **Validation** — verifies service active (user scope), CLI health check
   passes, MCP points at correct workspace

### 1b. Validate

```bash
./install.sh --validate              # same checks the install script runs
./install.sh --validate --bundle     # bundle layout: also verifies the standalone
                                     # recovery executable at ~/.mpm/mpm-update
```

Or manually:

```bash
systemctl --user status mpm-scheduler                    # expect: active
~/.mpm/bin/mpm call mpm_system --payload '{"action":"health_check","params":{}}'        # expect: "ok":true
journalctl --user -u mpm-scheduler -n 20 --no-pager     # expect: "scheduler running"
```

### 1c. Configure the LLM provider

After installation, run:

```bash
~/.mpm/bin/mpm config
```

The wizard prompts for the default LLM provider/model and saves to
`profiles["default"]` in `mpm_config.json`. The wizard is state-aware:
it reads existing configuration first, preserves non-empty fields, and
never overwrites components, capabilities, embedding configuration,
or the synthesis flag.

For non-interactive configuration (CI, scripts, agent-managed hosts):

```bash
mpm config profile add default --model gpt-4o --base-url https://api.openai.com/v1
mpm config profile set default provider openai
printf '%s' "$OPENAI_API_KEY" | mpm config profile set default api_key --stdin
mpm config component set memory default
```

Embedding and specialised models can be configured later — see
[CONFIGURATION.md](CONFIGURATION.md) for the full reference.

API keys are stored in `mpm_config.json` (file mode 0600). `mpm config show`
redacts them; `mpm config get api_key` returns the full key for the
operator's own use. Environment variables (`MINIMAX_API_KEY`,
`OPENAI_API_KEY`, `OPENROUTER_API_KEY`) work as a non-persisted
alternative.

### 1d. Bootstrap cognitive state

```bash
~/.mpm/bin/mpm status                      # verify DB reachable
~/.mpm/bin/mpm call mpm_context --payload '{"action":"read_wake_context","params":{}}'        # first agent tool call
```

The Baseline Cognitive Bootstrap — the five prime directives that close MPM's
cognitive loops (wake protocol, cluster triage, wake triage, daemon health,
epistemic compaction) — is seeded **automatically** when the database is first
created. A fresh install therefore already carries it.

`mpm ops init directives` re-runs the same idempotent seed. Use it to recover
after an accidental shred, or to seed the shared database of a multi-agent
workspace:

```bash
~/.mpm/bin/mpm ops init directives          # re-seed prime directives (idempotent)
```

Re-running is safe — local edits are preserved. On a fresh install the command
reports `0 created, 5 skipped`, because the rows are already there; a skipped
row is not a failure.

### 1e. Script modes reference

| Mode | Purpose |
|------|---------|
| `(default)` | Full install (user-space) |
| `--check` | Preflight only — verify environment, no changes |
| `--dry-run` | Print intended actions, no changes |
| `--validate` | Post-install validation (read-only) |
| `--uninstall` | Remove installed artifacts. Data at `$HOME/.mpm/` is preserved |
| `--bundle` | Install into the versioned runtime-bundle layout — see §1g |
| `--rev <label>` | The release label for `--bundle` (default: the build's commit SHA) |
| `--prefix <path>` | Override install prefix (default `$HOME/.mpm`) |
| `--data-root <path>` | Override data root (default `$HOME/.mpm`) |
| `--user <name>` | Override target user (default: current user) |
| `--yes` | Skip confirmation prompts |

```bash
./install.sh --check           # safe, no changes
./install.sh --dry-run         # show what would happen
./install.sh --uninstall       # remove artifacts (data preserved)
```

> **The two roots are separate in the default layout, and one in the bundle
> layout.** `--prefix` and `--data-root` may name different directories in the
> default layout: the binaries go to the prefix and the state to the data root.
> In the **versioned bundle layout** they must name the **same** directory —
> see §1g.

> The `--system` flag and `MPM_SYSTEM=1` env form have been removed. MPM
> is user-space only as of this release. A legacy `/etc/systemd/system/
> mpm-scheduler.service` left over from a previous install must be
> disabled manually with `sudo`; the installer will not touch it.

### 1g. The versioned runtime bundle layout (opt-in)

> **Why this is opt-in:** the default install path is unchanged. Converting
> an existing installation to the versioned layout is a **migration**, and
> it is a separately authorised operation — not something `git pull &&
> ./install.sh` should ever do behind your back.

`./install.sh --bundle` installs into a layout where the runtime and the
state are separate:

```text
~/.mpm/                          ← the DATA ROOT: unchanged, forever
├── bin/                         → symlink into the active bundle
├── agent_installation/          → symlink into the active bundle
├── current                      → symlink to releases/<rev>   (THE POINTER)
├── releases/
│   └── <rev>/                   ← a versioned, Git-free bundle
│       ├── bin/                 (the six runtime binaries incl. mpm-gateway)
│       ├── trusted/             (verified tunnel client, launcher, gateway release manifest)
│       ├── agent_installation/  (the host assets and the plugin payload)
│       ├── RELEASE.json         (the build identity — readable without Git)
│       └── schema/              (the substrate's own DDL, for the preflight)
├── src/db/mpm.db                ← the persistent state: never copied, never moved
├── backups/
├── mpm_config.json              ← operator-owned: never in a bundle
├── mode/, persona/, drills/     ← operator-owned: never in a bundle
└── staging/                     ← where the candidate bundle is assembled
```

**What the split buys you.** A version switch replaces the *bundle*
wholesale. The database, the backups, your configuration and your
definitions live in the data root, where a version switch cannot reach
them. The installer refuses to promote a bundle that carries any of them.

**What happens during the install.** The candidate bundle is assembled in
`staging/`, the runtime binaries (including `mpm-gateway`) are promoted into
it as one transaction, the same-release gateway backend is verified against the
compiled pin, and the verified official tunnel client, launcher and release
digest manifest are staged, the bundle is validated (all
runtime binaries executable, no `.git`, no state, an
identity that matches the binaries inside, the **host-asset declaration**
the bundle carries, and the **schema preflight** — the substrate's own
`lifecycle_events` DDL, without which the schema-collision check would
degrade to a silent no-op), and only then is it renamed into
`releases/<rev>` and the `current` pointer swapped. The swap is a
`rename(2)`, so `current` never dangles and never names a half-installed
release.

**A fresh checkout needs the compiled OpenCode payload first.** `dist/` is
gitignored generated output, so a clean Git checkout has no
`agent_installation/mpm-opencode/dist/index.v2.js`. Before
`./install.sh --bundle` (or the updater's checkout build) stages the
release, build the adapter payload once:

```bash
cd agent_installation/mpm-opencode
npm ci
npm run build
```

Without it, staging fails closed before activation with `manifest entry not
found in source: dist/index.v2.js`. That is a build prerequisite of a
source checkout, not bundle corruption and not a reason to weaken the
staging manifest check. An installed release is different: it carries the
compiled payload and the release-scoped host assets, but not `src/`,
`package-lock.json` or `node_modules/`. Reconciling from an installed
release verifies every declared payload file against the release's
`agent_installation/runtime_payloads.json` sha256 map before staging —
a missing/unreadable manifest or any digest mismatch fails closed — then
leaves its bundled compiled payload untouched and does not attempt an
npm build; the build-provenance sidecar is written only when a source
build runs.

**A candidate is checked for construction; an installed release is checked
for integrity.** A bundle being assembled must account for EVERY file it
carries — a file nobody provisioned is a file nobody owns. A release that
was already installed is only checked for what it declares: a release
directory accumulates files after installation (Python's bytecode caches,
the adapter's build-provenance sidecar), and refusing it for those would
push you towards deleting an immutable rollback target. The declaration
itself is still required in both cases. The exact rule is in
[`docs/dev/bundle-validation-scopes.md`](dev/bundle-validation-scopes.md).

**The first conversion.** A checkout-style installation has real `bin/`
and `agent_installation/` directories. The conversion turns them into
symlinks into the active bundle and **moves the originals aside** rather
than deleting them — they are the rollback material, and their locations
are recorded in `~/.mpm/.legacy-layout-paths`.

**The layout has one root.** The stable paths are written with the
*relative* target `current/<name>`, so they resolve inside the install
prefix, while the active pointer lives at `<data root>/current`. The two
agree only when the install prefix and the data root are the **same**
directory — which is the default, `~/.mpm` for both. With `--bundle`,
`--prefix` and `--data-root` naming different directories is **refused
before anything is created**: the stable paths would resolve against a
`current` that does not exist, and a conversion that cannot produce a
resolvable stable path must not report success. The default (non-bundle)
layout is unaffected — there the split is supported, and the binaries go
to the prefix while the state goes to the data root.

**A failed promotion rolls back.** If anything fails after the pointer was
swapped, the previous pointer is restored and the layout conversion is
undone. That is a **filesystem** rollback: it restores which files are
where. It is **not** a data rollback — a migration the new binary applied
to the database is not undone by it. See
[the migration plan](dev/runtime-migration-plan.md) §4.5.

The rollback reads `.legacy-layout-paths` as a statement that can be
false, and **fails closed** when it is. A record whose last line has no
trailing newline is truncated, and it is read as a complete list rather
than a shorter one — the dropped entry is the operator's directory. A
record that names something other than a preserved directory inside the
install prefix is malformed, and it is not acted on at all. A missing
record does not hide conversion material that is still sitting in the
prefix. And a rollback that does not complete leaves the record in
place, naming what is still unrestored, so the operator can read it.

**The schema preflight runs on every install.** Before the build and
before any promotion, the installer compares the live database's table
shapes against the substrate's own DDL and refuses a collision — a table
named `lifecycle_events` that is not the substrate's. SQLite's
`CREATE TABLE IF NOT EXISTS` would silently keep such a table and never
apply the substrate's schema, so the install stops instead. The live
database is read only through SQLite's online backup API; no MPM binary
is run against it.

**Gateway assets and explicit adoption (issue #315).** A combined bundle
carries the separate `mpm-gateway` executable, the same-release `mpm-mcp`
executable in the release `bin/` directory, and supporting assets under `trusted/` (`tunnel-client-official`,
`launch-sandbox.py`, and the release-generated digest manifest
`gateway-release.json`). There is no duplicate `trusted/mpm-mcp`. The default
non-bundle `./install.sh` stages and verifies the complete binaries plus the
same `trusted/` assets for `$PREFIX/trusted` before promotion, then commits
both halves as one recoverable transaction (a missing tunnel client, staging
failure, or failure promoting either half leaves the prior pair unchanged or
preserves explicit rollback material). The same staging helper is used by the
bundle path.

Packaging verifies the built same-release `mpm-mcp` executable digest against the gateway
binary's compiled backend pin and the official OpenAI tunnel-client executable
against the compiled/source pin. The official external tunnel client is an
explicitly versioned dependency (v0.0.23): with no explicit verified copy
(`MPM_GATEWAY_TUNNEL_CLIENT` / `--tunnel-client` for an executable, or
`MPM_GATEWAY_TUNNEL_CLIENT_ARCHIVE` / `--tunnel-client-archive` for the exact
archive), `scripts/fetch_gateway_tunnel_client.py` deterministically downloads
the official versioned release URL, verifies the pinned archive and executable
SHA-256 digests, extracts only the regular `tunnel-client` member and writes it
atomically. No credentials are used; missing, substituted, symlinked or
malformed bytes fail closed. Acquisition, staging and source-install paths
share a single Linux x86_64 platform policy (`scripts/lib/gateway_platform.py`)
and refuse unsupported operating systems or architectures with a clear error
before any download or installation change, including when an explicit asset
path is supplied; other architectures are not supported in this slice.

An existing separately pinned gateway remains usable after a core-only update
because `mpm gateway` verifies and uses the operator config's
`managed.manifest_path` manifest when the release sibling is absent. When a
combined release is installed while an older approved manifest still names a
different gateway binary, `mpm gateway` refuses the ambiguity for normal
operations (`stop` remains available against the approved manifest). The
operator explicitly adopts the running release layout with:

```bash
mpm gateway setup --adopt-release
```

This verifies the running gateway's compiled backend/tunnel pins and the
same-release `mpm-mcp` executable against the existing config, updates only
release-scoped paths, preserves tunnel/credential/audit/identity/allowlist
settings, stages new config and manifest files before replacing either (with
their final 0600 mode established before the rename commit), writes 0600
`.pre-adopt-release` backups, rolls back on failure and leaves a fail-closed
`.adopt-release-transaction` marker plus preserved backups if interrupted. An
interrupted marker is refused by ordinary setup, `setup --adopt-release`
(including an already-matching unchanged retry), `doctor`, preflight, `start`
and `restart` before side effects or service-manager calls, with the marker and
recovery path named explicitly; the marker is never silently cleared and
`stop` remains available. It never starts or enables the service. Ordinary
`setup` never rewrites an existing config's pinned manifest to another release,
and conflicting duplicate `--adopt-release` flags are refused before
delegation.
To roll back a successful adoption, restore those backups and the previous
release pointer; old gateway releases remain preserved and are not archived or
deleted here.

**Rollback to the previous release:**

```bash
ln -sfn "releases/<previous-rev>" ~/.mpm/current.new
mv -T ~/.mpm/current.new ~/.mpm/current
systemctl --user restart mpm-scheduler
```

The design, the rehearsal that validated it and the operator checklist are
in [the runtime migration plan](dev/runtime-migration-plan.md).

---

> **eCryptfs encrypted-home autostart workaround.** When `/home` is eCryptfs-encrypted
> AND `loginctl enable-linger` is set, the user manager boots at ~08:01 (before
> PAM unwraps eCryptfs on the first login at ~08:17). Unit files inside the
> encrypted tree are invisible at that point — `default.target` is reached before
> `Wants=mpm-scheduler.service` can be evaluated, so `Restart=` does not help.
> The fix is a `~/.config/autostart/mpm-post-decrypt.desktop` entry that runs
> `systemctl --user daemon-reload && systemctl --user start mpm-scheduler.service`
> on every graphical login (post-decrypt). `install.sh` detects this case
> via `mount` + `findmnt` + the `/home/.ecryptfs/$USER` marker and writes the
> autostart entry automatically; `uninstall.sh` removes it.
> The `.desktop` `Comment=` line carries the string `071911bc`. It is not a
> lesson ID: it resolves to no row in any substrate table and to no git object in
> this repository, and its origin is unknown. The autostart mechanism was
> introduced by commit `14ac32b`. Separately, the substrate memory that frames the
> daemon-stays-dead-at-boot behaviour as a designed "Lazy-Start Architecture" is
> `463fb2c8014fc1f1`, which carries forward the reasoning from an earlier,
> no-longer-retrievable reference `24be03ec71a5981f` — that reference is not
> independently queryable, so query the memory ID, not the reference.
> `463fb2c8014fc1f1` is currently flagged for manual review — the challenge
> queue's `unresolved state collision (cosine=0.88)` is a stale-detection flag,
> not a substantive dispute of its content. **Both are cited because the substrate
> does not articulate how the two mechanisms relate; the relationship
> between the wake-layer design and the autostart-layer workaround is
> unresolved in the cited material.**
>
> Operators on systems without an agent wake path (cron-driven unattended tasks,
> headless deployments) can opt out by removing the autostart entry and instead
> adding `ExecStartPre=/bin/bash -c 'until mountpoint -q $HOME; do sleep 1; done'`
> to `mpm-scheduler.service` via `systemctl --user edit mpm-scheduler`.

### 1f. Reading the installer's report

A successful install ends with a `VALIDATION` section and an `INSTALL COMPLETE`
banner. Every message the installer prints — progress, warnings, errors, the
completion banners — goes to **stderr**, so capture it if you are logging the
install (`./install.sh 2>&1 | tee install.log`).

Two failure classes are distinguished, and the distinction is load-bearing:

- **Fatal.** The install aborts and exits non-zero, naming what failed — a
  failed validation, a service that would not start, a refused or rolled-back
  binary promotion, or a host reconciliation that could not be performed at all
  (the reconciler itself failed, so the host integration state is unknown). The
  message is always printed.
- **Non-fatal.** A host-adapter reconciliation failure is a *warning*. One
  broken adapter (a host whose managed-block installer fails) does not abort
  the install: the installer says so and carries on to validation and the
  completion banner. The reconciler's per-adapter lines, which name the adapter,
  are written to **stdout**; the installer's own warning is on stderr. Capture
  both streams (`./install.sh 2>&1 | tee install.log`) to see which adapter
  failed. Retry it later with that adapter's own installer, or with
  `make refresh-installed`.

So: an install whose output ends without `INSTALL COMPLETE` did not complete.
Read the error immediately above the end of the output — it is there.

### 1h. Startup recovery and operator reboot verification

Configured MPM services recover after reboot/login through the **existing**
systemd units — there is no new supervisor daemon. A simple recovery and
readiness surface is available:

```sh
mpm start [--json]      # enable/start installed scheduler/optional telemetry
                        # user units; start or recover the configured gateway
mpm status [--json]     # substrate dashboard + per-service readiness/hints
```

`mpm gateway start` writes the user gateway unit (with a bounded
`_wait-helper` `ExecStartPre` step when remote Bash is configured) and the
background read-only activation monitor user unit
`mpm-activation-monitor.service` (running `mpm activation monitor --background
--notify`, auto-started with the gateway via Wants/PartOf, no terminal
dashboard, no duplicate instances because systemd singleton plus the monitor
observer lock refuse duplicates; existing read-only/redaction behavior is
preserved, automatic desktop notifications are delivered only when a graphical
display session and user bus are available and degrade gracefully on headless
hosts, and monitor readiness is reported in `mpm status`/`mpm gateway status`;
a healthy active monitor is not restarted). It enables both units for
boot/login recovery; `mpm start` preserves that behavior, treats the
non-optional scheduler as required for overall readiness, and restarts a
gateway that is active but not ready. Optional telemetry is started
only when its user unit is installed; an absent telemetry unit is reported as
optional, not an error. `mpm start` never invokes sudo or escalates privilege.

If the gateway config includes `remote_bash`, the privileged root helper is
provisioned/refreshed **explicitly** from a verified release staged behind an
independent root-owned, non-writable trust root (a user-writable release such
as `~/.mpm` is refused even if its binary and `trusted/gateway-release.json`
were rewritten together; the entrypoint and release/staging tree must be
root-owned and not group/other-writable, and the manifest must bind the
release asset digests):

```sh
sudo /opt/mpm/release/<rev>/bin/mpm gateway remote-bash provision --config "$HOME/.config/mpm/gateway/gateway.json"
# refresh after an approved release installation/update
sudo /opt/mpm/release/<rev>/bin/mpm gateway remote-bash refresh   --config "$HOME/.config/mpm/gateway/gateway.json"
```

`provision`/`refresh` installs the root-owned helper binary at
`/usr/local/libexec/mpm/mpm-gateway`, creates the root-owned policy copy at
`/etc/mpm-gateway/remote-bash-helper.json` only when absent (an existing root
policy is preserved), renders the root unit with the actual installed paths,
and runs `systemctl daemon-reload`/`enable`/`restart`. Missing/stale helper
binary, missing/disabled unit and unit/path mismatch are reported with
actionable diagnostics by `mpm gateway doctor`, `mpm gateway status`,
`mpm gateway remote-bash status` and `mpm status`; preflight fails closed until
corrected. Gateway start/status check the root helper across the system/user
systemd boundary via the gateway unit `ExecStartPre` wait and the gateway's
request-time probe.

Operator reboot verification (disposable fixtures are used in tests; perform
live steps only when authorised):

1. `mpm status --json` shows scheduler/gateway readiness and any helper
   diagnostics; every configured/installed required service reports `ready`.
2. `mpm start --json` exits 0 for configured services and leaves optional
   uninstalled telemetry skipped, not failed.
3. For remote Bash, `mpm gateway doctor` reports both
   `remote_bash.prerequisites` and `remote_bash.helper_lifecycle` PASS and
   `sudo mpm gateway remote-bash status --json` reports `helper_lifecycle.ready`
   true; remote Bash remains default-off after reboot/missing state while
   durable `history_dir` history survives.
4. Reboot/login and run `mpm status`, `mpm gateway status --json`,
   `systemctl --user is-active mpm-scheduler.service mpm-gateway.service mpm-activation-monitor.service`
   and `systemctl is-active mpm-remote-bash-helper.service` — configured
   services, the background activation monitor and (when configured) the root
   helper must be active/ready with no manual start commands, no duplicate
   monitor instances, and remote Bash still disabled until the root operator
   explicitly re-enables it.

## 2. Agentic Cron (recurring tasks, optional)

> **Skip this subsection if:** self-scheduled one-off wakes via `schedule_wake`
> are enough. The Agentic Cron adds a registry of recurring tasks the daemon
> polls on its 60s tick — nightly compactions, weekly security audits, etc.
> Single-agent workflows that don't need a fixed cadence can skip this.

A fresh MPM install (since the 2026-09-01 productization pass) arrives
with one canonical scheduled task pre-configured:

| Task ID | Cron (UTC) | Directive | What it does |
|---|---|---|---|
| `epistemic-compaction` | `0 3 * * *` (daily 03:00) | `mpm-seed-epistemic-compaction-policy` | Wakes the agent. The agent reads the directive and invokes `mpm_system.compact` with `force=false`, `max_batches=5`. |

This is the **agent-owned** reflex to `epistemic_pressure.exceeded=true`.
The scheduler only delivers the wake — it does not invoke compaction
itself. The substrate measures pressure, the agent runs the reflex, the
scheduler transports the wake. The boundary is preserved end-to-end.

**Why daily 03:00 UTC.** The 19-day empirical gap (2026-08-13 →
2026-09-01) where no compact invocation occurred produced no measurable
substrate harm: 99% compaction ratio held, query latencies stayed
nominal, FTS5 indexes were unaffected. The reflex does not need to be
aggressive. Daily 03:00 UTC is the documented cadence and the seed
default. Operators with different ingest profiles can re-upsert to a
custom cadence (see "Custom cadence" below).

**Custom cadence by ingest profile.** The seed default is the
conservative middle. Re-upsert the task with a different cron if the
default doesn't fit your workload:

| Profile | Suggested cron | Reasoning |
|---|---|---|
| High ingest (≥500 raw/day) | `0 */4 * * *` (every 4h) | Pressure may exceed threshold between daily cycles; shorter cycles keep `raw_count` near the threshold without crossing it. |
| Normal / default | `0 3 * * *` (daily 03:00 UTC) | Low-noise window for a background LLM reflection pass. Matches the seed default. |
| Low ingest (<50 raw/week) | `0 3 * * 0` (weekly Sunday) | Threshold rarely crossed; weekly is enough. |

Inspect or change the current schedule:

```bash
mpm tasks list                          # see all tasks and their cron
mpm tasks upsert epistemic-compaction \
  "Nightly epistemic compaction" \
  "0 */4 * * *" \
  mpm-seed-epistemic-compaction-policy active
```

**Idempotency and operator customization.** Re-running the seed
(`mpm ops init tasks`, or restarting any `mpm` binary — boot calls
the same apply loop) NEVER overwrites a customized row. If the
operator paused the task or changed the cron, the seed reports
`Skipped` and leaves the row verbatim. The seed is a starting
configuration, not a sync target. To upgrade a canonical row, the
operator must `mpm tasks upsert` it explicitly with the new
parameters.

Once the daemon is running, recurring tasks are managed via `mpm tasks`:

```bash
mpm tasks upsert <id> <name> <cron_expr> <directive_id> [status]
mpm tasks list
mpm tasks delete <id>    # or pass 'rm'; prefer status='paused' for soft-stop
```

**Compact contract (what the directive tells the agent to do).** The
`mpm_system.compact` call has explicit force/threshold/batch semantics:

- `force=false` (default) — RELIEVE pressure. The drain stops as soon
  as `raw_count <= threshold`. Eligible raw memories may remain after
  the call. This is the safe reflex.
- `force=true` — DRAIN everything. The threshold gate is bypassed;
  the drain continues until the substrate is empty or the per-
  invocation safety cap is hit. Use only for explicit operator or
  agent action, not from a scheduled wake.
- `max_batches` (default 20, hard cap 100) — per-invocation safety
  cap on LLM calls. 20 × 50 = 1000 raw memories per invocation. The
  seed-directive default is 5, which keeps the per-wake LLM cost
  bounded for the common case.

Inspect the response's `stop_reason` and `raw_remaining`:
- `no_work` — no eligible raw memories (below threshold or all consumed).
- `completed` — eligible rows consumed; `raw_remaining` may be > 0 if
  ineligible rows remain (the seed default).
- `threshold_reached` — pressure relieved; eligible rows may remain
  below the gate.
- `max_batches_reached` — safety cap hit; the next scheduled cycle
  resumes the work.
- `failure` — mid-drain batch failure; earlier batches are durable;
  the next cycle resumes the remaining work.

`success=true` does NOT mean `raw_remaining == 0`. `success=false`
is set ONLY on a mid-drain batch failure.

**Example: nightly epistemic compaction at 03:00 UTC (manual override).** The directive_id

must already exist in `memories` where `collection='directives'` — the
handler runs a fail-fast index lookup before writing, so a typo is caught
at upsert time, not at 3 AM as a silent wake drop.

```bash
# Create the directive first (one-time)
mpm call mpm_memory --payload '{
  "action": "save",
  "params": {
    "fact": "Compact last week'"'"'s memories tagged \"scratchpad\" into a durable lesson. Shred the originals.",
    "collection": "directives",
    "tags": ["prime_directive", "epistemic-compaction", "2026-07-23"]
  }
}'    # note the returned id, e.g. abc123...

# Then schedule the task
mpm tasks upsert epistemic-compaction \
  "Nightly epistemic compaction" \
  "0 3 * * *" \
  abc123... active
```

The daemon's tick loop polls `scheduled_tasks WHERE status='active' AND
next_run_at <= ?` and, for each due task, injects a standard `scheduled_wakes`
row in the same transaction as the `next_run_at` rollover. A daemon crash
between injection and rollover cannot double-fire. The agent sees the
injected wake on its next MCP call and reads the directive.

**Three MCP tools** mirror the CLI for agent-driven automation:
`upsert_scheduled_task`, `list_scheduled_tasks`, `delete_scheduled_task`.
Architecture and edge cases (re-upsert semantics, poison-pill handling,
why pre-compute `next_run_at`) documented in [Specification: Agentic Cron](SPEC.md#agentic-cron-recurring-tasks).

## 3. Wire to your host

> **OpenCode, Claude Code and Hermes are the officially supported agent hosts for this release.**
> The supported integration is the `mpm-opencode` adapter: an OpenCode
> plugin plus a managed behavioural block in the host's `AGENTS.md`.
>
> ```bash
> cd ~/.mpm/agent_installation/mpm-opencode
> ./install.sh
> ```
>
> The installer builds the plugin payload, registers it in
> `~/.config/opencode/opencode.jsonc`, and refreshes the managed block in
> `~/.config/opencode/AGENTS.md`. Then **quit OpenCode fully and start it
> again** — a new session alone is not enough after a release switch. Verify
> plugin registration, the plugin entrypoint resolving into the active
> release, a fresh-session wake fetch and the actual tool surface; the
> checklist is under "Restart the host after an install or update" in
> `agent_installation/INSTALL.md`.
>
> `agent_installation/INSTALL.md` is the canonical installation and
> integration authority and carries the full OpenCode walkthrough —
> prerequisites, verification, updates, recovery and uninstall.
>
> **Claude Code.** The restored Claude Code adapter installs the managed
> `~/.claude/CLAUDE.md` block and a SessionStart hook that verifies explicit
> identity (`MPM_AGENT_ID`) and an operator-registered workspace binding for
> `CLAUDE_PROJECT_DIR` before injecting first-turn wake context. It never
> infers identity and fails closed to an explicit recovery notice. See
> `agent_installation/mpm-claude-code/README.md` and
> `agent_installation/INSTALL.md`.
>
> **Hermes.** The restored Hermes adapter installs a project-scope
> `.hermes.md` managed block (Hermes discovers it from the session cwd up to
> the git root; the `--scope user` target `~/.mpm/.hermes.md` is only the
> MPM-workspace scope, not global) and a profile-global `pre_llm_call` hook
> that verifies explicit identity (`MPM_AGENT_ID`, e.g. `hermes`) and an
> operator-registered workspace binding for the Hermes session `cwd` before
> injecting first-turn wake context. It never infers identity and fails closed
> to an explicit recovery notice. See `agent_installation/mpm-hermes/README.md`
> and `agent_installation/INSTALL.md`.
>
> **The other adapters.** The Pi and OpenClaw adapters were retired
> on 2026-10-27; their directories are gone from the tree. Retiring an adapter
> stops MPM from CONFIGURING that host — it never removes, rewrites or
> disables an integration an operator already has installed. No `sudo` is
> required at any point — every command runs in the user's context.
>
> **The substrate is host-independent.** The MPM CLI, `mpm call <tool>
> --payload '<json>'`, and the `mpm-mcp` stdio server work from any host.
> What an unsupported host lacks is the managed behavioural block and
> host-native wake-context delivery.

### 3a. OpenCode (supported host)

See `agent_installation/INSTALL.md` § OpenCode for the authoritative
walkthrough. The short form:

```bash
# Build, register the plugin, refresh the managed behavioural block.
cd ~/.mpm/agent_installation/mpm-opencode
./install.sh

# Quit OpenCode fully and start it again, THEN verify:
#   - the plugin is registered in ~/.config/opencode/opencode.jsonc
#   - the plugin entrypoint resolves into the active release
#   - a fresh session receives wake context
#   - the actual tool surface (below)
opencode # then :tools — expect 17 tool registrations named `mpm_*`
grep -c 'BEGIN MPM-MANAGED SECTION:opencode-instructions' \
  ~/.config/opencode/AGENTS.md
# expect: 1
```

If a tool the managed block names is absent from the host's surface, the
block's CLI fallback is the supported path; the orientation workflow does
not require the native tool.

### 3b. Claude Code (supported host)

See `agent_installation/mpm-claude-code/README.md` for the authoritative
walkthrough. The short form:

```bash
# Explicit identity is operator-supplied (for example MPM_AGENT_ID=bravo);
# register the project workspace binding first (operator action).
cd ~/.mpm/agent_installation/mpm-claude-code
./install.sh
# Restart Claude Code, then verify:
grep -c 'BEGIN MPM-MANAGED SECTION:claude-code-instructions' ~/.claude/CLAUDE.md
test -x ~/.claude/hooks/mpm-session-start
MPM_AGENT_ID=bravo mpm orientation resolve --project-dir "$PWD" --json
```

The managed block carries ICP-001 and the orientation workflow; the hook
delivers a verified first-turn wake or an explicit fail-closed recovery
notice.

### 3c. Hermes (supported host)

See `agent_installation/mpm-hermes/README.md` for the authoritative
walkthrough. Hermes discovers `.hermes.md` by walking from the session cwd
up to the git root and has no global user-level `.hermes.md`, so install
into each project root with project scope; `--scope user` targets
`~/.mpm/.hermes.md`, which Hermes loads only inside the `~/.mpm` checkout.

```bash
# Explicit identity is operator-supplied (for example MPM_AGENT_ID=hermes,
# MPM_AGENT_ADDRESS=hermes); register the project workspace binding first
# (operator action).
cd <project> && ~/.mpm/agent_installation/mpm-hermes/install.sh --scope project --target "$PWD/.hermes.md"
# (MPM workspace only: ~/.mpm/agent_installation/mpm-hermes/install.sh writes ~/.mpm/.hermes.md)
# Restart Hermes, then verify (custom profiles: export HERMES_HOME first):
grep -c 'BEGIN MPM-MANAGED SECTION:hermes-instructions' ./.hermes.md
test -x "${HERMES_HOME:-$HOME/.hermes}/agent-hooks/mpm-pre-llm-call"
grep -n 'mpm-pre-llm-call' "${HERMES_HOME:-$HOME/.hermes}/config.yaml"
MPM_AGENT_ID=hermes mpm orientation resolve --project-dir "$PWD" --json
```

The managed block carries ICP-001 and the orientation workflow; the
`pre_llm_call` hook delivers a verified first-turn wake or an explicit
fail-closed recovery notice. Hermes fires `pre_llm_call` on every turn; the
hook acts only on `extra.is_first_turn` and emits `{}` on later turns and
resumed sessions. The logical agent identity and address are independent of
the underlying model. MCP registration uses
`mpm integration export-mcp --framework hermes`; its emitted
`mcp_servers.mpm.env` includes explicit `MPM_AGENT_ID=hermes` /
`MPM_AGENT_ADDRESS=hermes` (plus optional `MPM_AGENT_PROJECT` when set in
the emitter environment), because Hermes filters stdio MCP child
environments. The installer and reconciler honor `HERMES_HOME`.

### 3d. Other adapters (retired)

The Pi and OpenClaw adapters were retired on 2026-10-27. Their
directories are gone from `agent_installation/`, and this release configures
OpenCode, Claude Code and Hermes only.

**What that means for an existing installation.** Retiring an adapter
stops MPM from CONFIGURING that host. It never removes, rewrites or
disables an integration an operator already has: an existing
`~/.pi/agent/AGENTS.md` or `~/.openclaw/workspace/SOUL.md`
is left exactly as it is, and the diagnostic no longer reports it (a
retired host is not MPM's business any more — reporting it would tell the
operator to repair an integration MPM no longer supports).

**What to do with a retired integration.** Remove it with the host's own
mechanism, at your own pace — MPM will not do it for you. What MPM
guarantees is that it will not interfere while you decide.

**The substrate is unchanged.** `mpm`, `mpm call <tool> --payload
'<json>'` and the `mpm-mcp` stdio server are host-independent, so a
retired host that speaks MCP can still reach MPM directly:

```bash
mpm-mcp < /dev/null                 # the stdio server speaks JSON-RPC
```

What a retired host loses is the *managed behavioural block* and
host-native wake-context delivery — the two layers that make MPM part
of normal agent behaviour rather than a tool the agent has to remember
to reach for.

---

## 4. Uninstall

```bash
./install.sh --uninstall
```

Removes: `~/.mpm/bin/` (all six compiled runtime binaries), the `~/.local/bin/mpm`
and `~/.local/bin/mpm-mcp` symlinks, and
`~/.config/systemd/user/mpm-scheduler.service`.
**Preserves:** your data (`~/.mpm/src/db/`, `~/.mpm/backups/`,
`~/.mpm/blobs/`, `~/.mpm/active.json`) and your Git checkout.

> **In the versioned bundle layout** (§1g) the runtime-only uninstall
> removes the release-scoped material — the `current` pointer, the
> `releases/` tree, the `staging/` area and the `bin/` and
> `agent_installation/` symlinks — as a whole. It never follows a symlink
> into a release to delete a file there. Your database, backups,
> configuration and definitions are preserved, and so are the operator's
> own directories that the layout conversion moved aside (their locations
> stay recorded in `~/.mpm/.legacy-layout-paths`).

> **Your source checkout is not the runtime root.** `--uninstall` removes
> binaries and services, not your source. Do **not** run `rm -rf ~/.mpm` to
> clear data unless your checkout is colocated there — on a host that has
> already moved its checkout to e.g. `~/src/mpm`, that would delete the
> database along with your repository.

To remove data too, keep the source and delete only the runtime state:

```bash
rm -rf ~/.mpm/src/db ~/.mpm/backups ~/.mpm/blobs ~/.mpm/run ~/.mpm/active.json
```

`./uninstall.sh` is the supported way to remove the runtime. It stages itself
to a temporary directory when the checkout is inside the path being deleted, so
it completes safely even when invoked from `~/.mpm`. If you choose to remove
`~/.mpm` itself, do so only after you no longer need the source — and keep a
backup of `src/db/` first.

If a stale legacy unit remains at `/etc/systemd/system/mpm-scheduler.service`
from a previous `--system` install, disable it manually:

```bash
sudo systemctl disable --now mpm-scheduler
sudo rm -f /etc/systemd/system/mpm-scheduler.service
```

---

## 5. Path cheat sheet

`./install.sh` is the only install path. All paths below are
user-owned; no `/usr/local` or `/var/lib/mpm` exists.

| Path | Owner | Purpose |
|------|-------|---------|
| `~/.local/bin/mpm` | $USER | Symlink → `~/.mpm/bin/mpm`. User-PATH entry; subprocesses resolve this by name. |
| `~/.local/bin/mpm-mcp` | $USER | Symlink → `~/.mpm/bin/mpm-mcp`. User-PATH entry for MCP hosts. |
| `~/.mpm/bin/mpm` | $USER | Compiled Go CLI binary. Defaults `MPM_WORKSPACE` to `$HOME/.mpm` via `internal/core/config.GetMPMDir()`; the env var overrides at invocation. |
| `~/.mpm/bin/mpm-mcp` | $USER | MCP server stdio binary |
| `~/.mpm/bin/mpm-scheduler` | $USER | Scheduler daemon (invoked by systemd --user only — not on PATH) |
| `~/.mpm/bin/mpm-critic` | $USER | Memory critic binary (invoked by mpm-scheduler only — not on PATH) |
| `~/.mpm/bin/mpm-telemetry` | $USER | Telemetry sidecar (invoked by systemd --user only — not on PATH) |
| `~/.config/systemd/user/mpm-scheduler.service` | $USER | User service unit |
| `~/.mpm/src/db/mpm.db` | $USER | SQLite database |
| `~/.mpm/src/db/telemetry.db` | $USER | Telemetry sidecar database (separate from the substrate) |
| `~/.mpm/backups/critic-pre/` | $USER | Pre-critic DB snapshots |
| `~/.mpm/blobs/` | $USER | Content-addressed blob store |
| `~/.mpm/run/` | $USER | Scheduler state, pid/lock files |
| `~/.mpm/active.json` | $USER | Active mode selection |
| `~/.mpm/scheduler.lock` | $USER | flock singleton lock |

In the versioned bundle layout (§1g) these four paths join the table:

| Path | Owner | Purpose |
|------|-------|---------|
| `~/.mpm/current` | $USER | The active-runtime pointer: a symlink to `releases/<rev>` |
| `~/.mpm/releases/<rev>/` | $USER | A versioned, Git-free runtime bundle |
| `~/.mpm/releases/<rev>/RELEASE.json` | $USER | The build identity — readable without Git |
| `~/.mpm/staging/` | $USER | Where the candidate bundle is assembled; disposable |

### The canonical layout

MPM has two distinct roots with two distinct owners. Keeping them straight is
the single most useful thing to know about an installation.

```text
SOURCE CHECKOUT (yours, disposable, rebuilt from upstream)
    ~/src/mpm/            or wherever you cloned
    ├── .git/
    ├── internal/ cmd/ scripts/ docs/ agent_installation/
    ├── Makefile install.sh
    ├── mode/ persona/ drills/      ← the CANONICAL definitions
    └── .build/bin/                ← developer artifacts (never installed)

RUNTIME ROOT (MPM's, installed, operator-owned)
    ~/.mpm/
    ├── bin/                        ← the six installed runtime binaries
    ├── mode/ persona/ drills/      ← PROVISIONED runtime definitions
    ├── src/db/                     ← mpm.db, telemetry.db, sidecars
    ├── config/                     ← incl. runtime-assets.json (ownership manifest)
    ├── backups/ blobs/ run/
    ├── active.json toxicphrases.txt
    └── logs/

~/.local/bin/mpm      -> ~/.mpm/bin/mpm
~/.local/bin/mcp-mcp  -> ~/.mpm/bin/mpm-mcp
```

The runtime root needs **no** repository content. No `.git/`, no Go source, no
`Makefile`, no `scripts/`, no `docs/`. Given only the runtime root and the
installed binaries, MPM resolves modes, personas, and drills, opens its
database, and runs.

> **Existing hosts are not required to have moved yet.** The layout above is
> the target the installer now targets, and `install.sh` / `make install`
> provision the runtime definitions wherever the source checkout happens to
> live. A host whose checkout is still colocated at `~/.mpm` continues to work
> unchanged. No physical migration has been performed as part of this change.

#### Who owns `~/.mpm/mode`, `~/.mpm/persona`, `~/.mpm/drills`

These are **runtime state that happens to have an upstream origin**. They are
provisioned by the installer and then owned by you. They are not tracked
source, and editing them is expected.

`install` reconciles them against the source checkout under a recorded
ownership manifest at `~/.mpm/config/runtime-assets.json`:

| You did | Result |
|---|---|
| Nothing (stock file) | Upstream changes flow through on the next install |
| Nothing (file absent) | Provisioned and recorded as managed |
| Edited a managed file | **Preserved.** Upstream changes are not applied; the conflict is reported |
| Added your own file | **Untouched.** Never claimed, never overwritten |
| Deleted a managed file | **Not resurrected.** The deletion is treated as intentional |

Ownership is decided by content hash, not by path, so a file you edited is
never mistaken for stock. There is deliberately no `--force` flag: overwriting
an operator edit is not a decision an installer should make on your behalf.

#### Shredding

`mpm shred modes -f` and `mpm shred personas -f` bulk-delete definitions. They
refuse to run when the target directory is inside a Git worktree, because
there the definitions are repository files rather than runtime state. In a
pure runtime root — no `.git` anywhere above it — the shred proceeds, and it
touches only the runtime root; a source checkout elsewhere is unaffected.

#### Upgrades

`make install` (or `./install.sh`) is the upgrade path. It rebuilds, promotes
binaries to `~/.mpm/bin/`, and reconciles runtime definitions. Runtime data
survives: `src/db/`, `blobs/`, `backups/`, and `config/` are runtime state and
are never touched by an upgrade.

#### Binary promotion is transactional

The runtime binaries — `mpm`, `mpm-gateway`, `mpm-mcp`, `mpm-scheduler`,
`mpm-critic`, `mpm-telemetry` — are promoted as **one transaction** by both
`./install.sh` and `make install` using the same implementation
(`scripts/lib/binary_transaction.sh`). The default `./install.sh` additionally
includes the gateway `trusted/` assets in that same transaction: it stages and
verifies the complete binaries and trusted assets before promotion, backs up
and promotes both halves together, and commits them as one recoverable unit
(the final trusted-asset rename is the commit point when assets are present):

1. Every candidate is validated (regular file, readable, executable) **before**
   any installed binary is touched.
2. All are staged into a private directory under `~/.mpm/bin/`, so
   promotion is a same-filesystem `rename(2)` rather than a copy.
3. The currently installed set is backed up by `rename(2)`.
4. Each staged binary is promoted by `rename(2)`.
5. The **last rename is the commit point.** Rollback material is deleted only
   after it.

If any step fails before the commit, the installer returns non-zero and
`~/.mpm/bin/` is returned to **exactly** the state it had before the install —
same bytes, same mode, same ownership for every binary. On a first install,
where no previous binary exists, any newly created binary is removed instead,
so a failed first install does not leave a false complete installation.

An interrupted promotion counts as a pre-commit failure. `SIGINT` and
`SIGTERM` arriving between the first backup rename and the commit point
trigger the same rollback, so Ctrl-C mid-install does not leave a partial
release; the installer then exits 130 or 143. `SIGKILL` cannot be trapped, so
after one the prefix may hold a partial set — the preserved rollback directory
remains the recovery material in that case. The installer restores any signal
handlers it displaced, so this does not change how your own shell behaves.

Two consequences worth knowing:

- A missing, unreadable, or non-executable candidate aborts the whole
  promotion before binary 1 is replaced. Previously a mid-loop failure left a
  mixture of old and new binaries — and because `install(1)` unlinks the
  destination before reading the source, an unreadable candidate *deleted* the
  installed binary outright.
- No service restart happens until the transaction has committed.

Promotion is serialised per install prefix with `flock` on
`~/.mpm/.mpm-install.lock`, so two concurrent installers cannot interleave. The
lock is released by the kernel when the process exits, including on a crash.

**Scope — what this does and does not promise.** Only the binary promotion
(and, for the default `./install.sh`, the paired gateway trusted-asset
promotion) is transactional. The installer performs other work after the
commit point
(PATH symlinks, runtime-asset reconciliation, the systemd unit,
`daemon-reload`, service start). If one of *those* fails, the binaries are
already committed and are **not** rolled back; the installer reports the later
step's failure. The installation as a whole is not atomic.

If rollback itself fails, the installer exits non-zero, names the binaries it
could not restore, and **preserves** the rollback directory rather than
deleting the only remaining copy of your previous binaries. It prints the
command to recover by hand.

---

## 6. Troubleshooting

| Symptom | Diagnose with | Fix |
|---------|---------------|-----|
| Install fails: "Go not found" | `go version` | Install Go 1.27.5+ or add to PATH (gateway module requires 1.27.5; core remains 1.26.6) |
| Install fails: "systemd required" | `systemctl --version` | Install systemd (most distros have it) |
| `systemctl --user` fails with "Failed to connect to bus" | `loginctl show-user $USER --property=Linger` | `loginctl enable-linger $USER` (set `Linger=yes`) |
| Service won't start: "permission denied" on data dir | `ls -la ~/.mpm/` | `chown -R $USER:$USER ~/.mpm` |
| Service won't start after reboot on encrypted home | `findmnt /home` | Use `./install.sh` (full install flow handles linger + drop-in); or manually `systemctl --user edit mpm-scheduler` to add the post-decrypt delay described below. |
| `mpm-scheduler`: DB not found in logs | `systemctl --user show mpm-scheduler -p Environment` | Set `MPM_DB_PATH` in `~/.config/mpm/mpm.env`, or `systemctl --user edit mpm-scheduler` |
| `mpm-scheduler` stays `inactive` after reboot on encrypted `/home` | `systemctl --user is-active mpm-scheduler` returns `inactive`; `journalctl --user -u mpm-scheduler` shows no entries since boot | The autostart fix should have handled this — `~/.config/autostart/mpm-post-decrypt.desktop` runs `daemon-reload && start mpm-scheduler.service` on every graphical login. Verify the file exists; if missing, re-run `./install.sh` (it re-detects via `mount` + `findmnt` + `/home/.ecryptfs/$USER` and reinstalls the `.desktop`). If your workload runs unattended with no graphical login (cron / system timers only), opt out by removing the `.desktop` and adding a drop-in: `systemctl --user edit mpm-scheduler` → under `[Service]` add `ExecStartPre=/bin/bash -c 'until mountpoint -q $HOME; do sleep 1; done'` to delay-start until the mount is up. Commit `14ac32b` introduced the detection/wiring. |
| CLI fails: "no such file or directory" for mpm | `ls -la ~/.mpm/bin/mpm*` | Re-run `./install.sh` to (re)install the binary. |
| CLI reads from a different DB than the daemon | `mpm ops health_check`; `echo $MPM_WORKSPACE` | Both sides must resolve `MPM_WORKSPACE` the same way. The canonical DB is `~/.mpm/src/db/mpm.db`; a DB under some other checkout means `MPM_WORKSPACE` is set to a non-default value. Unset it, or point it at `~/.mpm` consistently in `~/.config/mpm/mpm.env` and the unit. |
| Spawn ENOENT when host tries to launch mpm-mcp | `ls -l ~/.mpm/bin/mpm-mcp` (or `.build/bin/mpm-mcp` for a local build) | If missing: run `./install.sh` (or `make install`) to place the binary in `~/.mpm/bin/`. `make build` alone only fills `.build/bin/`. If not executable: `chmod +x`. Then re-register with correct path. |
| `mpm` not found on PATH after install | `command -v mpm`; `echo $PATH` | Verify `~/.local/bin` is on PATH: most shells pick it up via `/etc/profile.d/` defaults. If not: `export PATH="$HOME/.local/bin:$PATH"`. Internal daemons (mpm-scheduler, mpm-critic, mpm-telemetry) are NOT on PATH by design — they are invoked by systemd, never directly. |
| MCP tools return data, but writes don't persist | the host's MCP server listing | Check `MPM_WORKSPACE` matches the canonical path (`$HOME/.mpm`) |
| `mpm ops init directives` errors: "no such table: directives" | `mpm status` | Schema not initialized. Run `mpm status` first to init, then re-run `mpm ops init directives`. |
| MCP tools load but `read_wake_context` returns empty | `mpm ops stats` | DB may be empty. Confirm `MPM_WORKSPACE` matches the canonical db path prime directive. |
| Stale legacy unit at `/etc/systemd/system/mpm-scheduler.service` | `systemctl status mpm-scheduler` (system) shows `loaded failed` or `active` against the old path | The user installer cannot remove it (no sudo). Disable manually: `sudo systemctl disable --now mpm-scheduler && sudo rm -f /etc/systemd/system/mpm-scheduler.service && sudo systemctl daemon-reload`. The current user-space install is unaffected. |

---

## `_epistemic_snapshot` configuration

Default values (override via `system_config`):

| Key | Default | Meaning |
|---|---|---|
| `epistemic_snapshot.max_observation_window_ms` | `60000` | Drop tool calls older than this from `provenance` |
| `goal_snapshot` overflow cap | `200` chars | Reject (don't truncate) on overflow |
| `provenance.uri` overflow cap | `2048` chars | Reject (don't truncate) on overflow |

Override example:

```bash
mpm ops config set epistemic_snapshot.max_observation_window_ms 90000
```

**Backfill for legacy databases** (alpha testers importing databases
that pre-date this release):

```bash
mpm ops maintain backfill-snapshots
```

Derives `creator` (from existing `created_by` field) and `validation`
(from the evidence table) for every existing memory. Other sub-blocks
(`execution`, `provenance`, `context`) are unrecoverable for memories
saved before the resolver existed — those rows carry partial snapshots.

---

## 7. Migrating from an older layout

Older installs kept the MPM checkout somewhere other than `~/.mpm`, most
commonly `~/projects/mpm`. The canonical *runtime* root is `~/.mpm`; the
checkout may live anywhere outside it, and `~/src/mpm` is the suggested
convention.

Nothing here needs to be done by the installer. The checkout and the data are
separate concerns, and they must be moved separately.

### What is what

| Concern | Where it lives | Migrate how |
|---|---|---|
| Source / Git history | the checkout directory | Fresh `git clone` to `~/src/mpm` (any path outside `~/.mpm` works) |
| Runtime definitions | `~/.mpm/mode/`, `~/.mpm/persona/`, `~/.mpm/drills/` | Not copied — re-provisioned by `install`, reconciled against the manifest |
| Durable DB + state | `~/.mpm/src/db/`, plus `active.json`, `backups/`, `blobs/`, `run/` | Stays at `~/.mpm`; nothing to move |
| Binaries / generated | `~/.mpm/bin/` (the install; `make build` writes `.build/bin/` instead) | Rebuilt by `install.sh` — never copy |
| Host integrations | host config (`CLAUDE.md`, `AGENTS.md`, MCP registration) | Re-run each adapter installer |

### Steps

1. **Preserve the old data.** Copy the old database and state somewhere safe
   *before* touching anything:

   ```bash
   cp -a ~/projects/mpm/src/db ~/mpm-db-backup
   ```

2. **Get current source in a checkout of its own.** If you have no checkout yet:

   ```bash
   git clone https://github.com/flowbyte-com/mpm ~/src/mpm
   ```

   If `~/src/mpm` already holds something, use the decision table in
   [agent_installation/INSTALL.md](../agent_installation/INSTALL.md#deciding-where-the-source-goes)
   — do not clone over it.

3. **Build and install the current code:**

   ```bash
   cd ~/.mpm && ./install.sh
   ```

4. **Restore the durable DB and state deliberately.** Stop any MPM service
   first, then copy the database — not the whole old directory — into place:

   ```bash
   systemctl --user stop mpm-scheduler 2>/dev/null || true
   cp ~/mpm-db-backup/mpm.db ~/.mpm/src/db/mpm.db
   # optionally: active.json, backups/, blobs/
   ```

5. **Validate before trusting it:**

   ```bash
   mpm ops health_check
   mpm doctor
   ```

   Schema migrations run on open; confirm the health check passes before
   re-enabling the scheduler.

6. **Reconcile the host integrations.** Re-run each host adapter's installer
   from `~/.mpm/agent_installation/` so the managed blocks and MCP
   registration point at the canonical paths. The old checkout can then be
   removed once you are satisfied.

> **Do not copy an old MPM directory wholesale over a fresh clone.** It
> overwrites the checkout with stale source and imports an old database
> without migrating it. Move source and data as two separate, deliberate
> steps.

---

## See also

- [Technical specification](SPEC.md) — cognitive model, design, full reference
- [install.sh](../install.sh) — the install script (read the source)
- [scripts/](../scripts/) — utility scripts (smoke tests, completion, etc.)
- [contrib/systemd/](../contrib/systemd/) — unit file templates (user only; the legacy system template has been removed)
