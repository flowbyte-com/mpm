# MPM Update Manager

An ordinary user installs MPM once, then maintains it with:

```bash
mpm update --check     # is there a newer release? (changes nothing)
mpm update             # install it (the full safety workflow)
mpm update --status    # what is installed, what happened last
mpm update --rollback  # return to the previous release
```

Developers update from an explicit revision or a local checkout:

```bash
mpm update --to v0.2.0        # a specific published release
mpm update --branch main      # development: tip of a branch
mpm update --commit <sha>     # development: an exact commit
mpm update --from ~/projects/mpm   # development: a local checkout
```

The three development sources need a **build toolchain**: Go (always),
plus Node.js 20 or newer and npm. A development source is compiled from
a checkout, and the OpenCode plugin's compiled output is a build
product — it is not in source control, so a checkout that has never
been built has no plugin payload at all. The updater builds it (in an
isolated copy, so your checkout is left untouched), and refuses the
update if the build fails. Updating from a **published release** needs
no toolchain at all: the release ships the compiled payload.

## Architecture

An installation has two halves with different lifetimes:

- the **runtime** — binaries, host adapters, plugin payloads — replaced
  wholesale on every upgrade, versioned under `releases/<rev>/`;
- the **state** — the database, backups, configuration, definitions —
  which must survive every upgrade unchanged and is never in a bundle.

Promotion is one atomic symlink swap (`current -> releases/<rev>`), and
rollback is the same swap in reverse. The primitives already exist
(`scripts/lib/runtime_bundle.sh`, `scripts/lib/binary_transaction.sh`,
`scripts/lib/schema_preflight.py`, `scripts/build-provenance.sh`) and
the updater **reuses** them: the Go bundle validator applies the same
five checks in the same order (pinned by a parity test), the pointer
swap is the same `rename(2)`, backups use the online path (never a raw
copy), and the preflight compares against a snapshot, never the live
file.

The updater itself does not change `install.sh` or the shared shell
libraries. The **bootstrap** does, because a first installation is the
one surface that can guarantee a recovery executable — see below.

A candidate bundle is a coordinated release: it carries the core binaries,
the separate `mpm-gateway` executable, the same-release `mpm-mcp` executable in
the release `bin/` directory,
the gateway's sandbox launcher and the verified official
`trusted/tunnel-client-official` plus the release-generated digest manifest
`trusted/gateway-release.json`. There is no duplicate `trusted/mpm-mcp`;
legacy installed releases that carried it remain valid rollback targets.
Staging verifies the backend against the gateway binary's compiled pin and
deterministically acquires/verifies the official tunnel client (or accepts an
explicit verified copy via `MPM_GATEWAY_TUNNEL_CLIENT` /
`MPM_GATEWAY_TUNNEL_CLIENT_ARCHIVE`), failing closed on missing, substituted,
symlinked or malformed inputs. The bundle validator requires the `mpm-gateway`
binary, same-release `mpm-mcp` executable, trusted supporting assets and matching
manifest for candidates while pre-consolidation installed releases remain
valid rollback targets. Tunnel acquisition/staging enforces the same Linux
x86_64 platform policy (`scripts/lib/gateway_platform.py`) before any download
or installation change and refuses unsupported OS/architecture with a clear
error (including supplied asset paths). The operator config and live pins are never rewritten
by an update. If a combined release is installed while an older separately
pinned gateway manifest still names different bytes, normal `mpm gateway`
operations fail closed as ambiguous; `mpm gateway stop` still uses the approved
manifest, and `mpm gateway setup --adopt-release` is the explicit adoption step
(stages the new config/manifest before replacing either, backs both up as
`.pre-adopt-release`, rolls back on failure, leaves a fail-closed
`.adopt-release-transaction` marker plus backups if interrupted, preserves
credentials/audit, and never starts). Rollback restores the previous release
pointer and, for an adopted gateway, those backups; existing release
directories are preserved as rollback material.

### The standalone updater

`mpm-update` is a small static binary installed as a **real file** at
`<data root>/mpm-update` — not a symlink into any release. `mpm update`
delegates to it; when the active runtime is broken, the operator runs
`~/.mpm/mpm-update` directly. It links only `internal/update` and
`internal/buildinfo` — never the substrate — so recovering MPM never
requires starting the broken runtime. It is refreshed from every
promoted release, so it tracks the newest known-good runtime.

#### First installation (the bootstrap)

An installation with no `mpm-update` has no repair path, and **nothing
repairs that later**: the updater provisions its stable copy only after
a release has passed its health check, and an *already-current* update
returns before that step. So the first bundle-mode installation
provisions the executable itself:

- `mpm-update` is part of the release bundle
  (`<data root>/releases/<rev>/bin/mpm-update`), so it is validated with
  the rest of the runtime and rolls back with it;
- `install.sh --bundle` then copies it to `<data root>/mpm-update` as a
  **real file** — staged beside the destination, verified
  byte-identical, then swapped by `rename(2)`;
- the copy is made **last**, after the release is active and its layout
  is in place. A promotion that fails at any earlier step leaves the
  previous recovery executable untouched, and a failure at this step
  rolls the promotion back rather than leaving a runtime that cannot be
  repaired;
- it is replaced **atomically**: the previous executable is copied aside
  (never moved), and the validated new one is renamed straight over it.
  There is no interval in which `mpm-update` does not exist — a recovery
  tool that disappears exactly when the runtime breaks is not one;
- the replacement **replaces the directory entry** rather than following
  it. A `mpm-update` that is a symlink to a directory is replaced by a
  real executable, and the directory it named is left untouched; the same
  rule applies to the rollback;
- a promotion that **rolls back** restores the previous executable with
  it, so the recovery tool always belongs to the runtime that is actually
  active. On a first installation the restored state is "no updater", and
  the file the abandoned promotion created is removed rather than left
  behind;
- a build without `mpm-update` is refused before anything is activated,
  instead of producing a bundle with no recovery tool.

`mpm update --status` reports it (`stable_updater` in `--json`), and
`install.sh --validate --bundle` fails if it is missing or is a symlink.
The `--bundle` is required: the recovery-executable check is a
bundle-layout check, and without it the validation silently skips the
one thing this bootstrap guarantees.

`--status --json` also reports the running-process inventory: `processes`
(classified processes only), `opencode_hosts`, `stale_mpm_processes`,
`unknown_evidence_count`, `readiness_verdict` (`STALE`, `UNKNOWN` or
`OK`), `readiness_detail`, and `readiness_check` (the absolute path to the
installed A-E checker). A stale MPM process makes `--status` exit 1; no
active release or unreadable evidence exits 0 with `UNKNOWN`. Process
presence is not the full readiness verdict: run the checker printed in
`readiness_check` for release integrity, plugin registration/load,
fresh-session wake and model-facing delivery. `mpm-update --status` and
the in-process `mpm update --status` marshal the same report shape.

## Threat model

| Threat | Mitigation |
|---|---|
| corrupt / truncated download | SHA256SUMS verification before extraction; fail closed |
| malicious archive (path escape, symlinks) | fail-closed extraction: no absolute paths, no `..`, no links, per-file and total size caps |
| mixture of two builds | RELEASE.json commit must equal the candidate `mpm --version` report |
| bundle carrying operator data | forbidden-list refusal (`src/db`, `mpm_config.json`, …) |
| missing/substituted gateway trusted assets | candidate requires the `mpm-gateway` executable in the release `bin/` directory, same-release `mpm-mcp` executable there, trusted `tunnel-client-official`/`launch-sandbox.py` and matching `trusted/gateway-release.json`; staging verifies the gateway's compiled pins, deterministically acquires/verifies the official tunnel client (or accepts an explicit verified copy), and refuses symlinks/wrong digests |
| bundle registering an empty plugin | the whole declared package must be present and loadable: every file the payload manifest declares, and every relative import resolving inside the package. Fail-closed, not advisory |
| concurrent updates racing on one data root | exclusive file lock; the second updater is refused, never queued |
| migration stranding a rollback | schema fingerprint recorded at backup time; a changed shape refuses a runtime-only rollback and names the recovery options; a failed activation with a migrated schema verifies the old runtime against a scratch copy before falling back, otherwise stops degraded (never silently restores the database) |
| silent database restore | runtime rollback and database restore are separate operations; the restore needs `--with-db-restore --force` |
| uninspectable writer | fail closed on holders and on observation failure; named-but-unruled-out processes require explicit `--force` acceptance (recorded) |
| killing agent sessions | the updater never terminates sessions; it reports them and tells the operator to restart OpenCode by hand |
| restarting services without consent | managed services (`mpm-scheduler`, `mpm-telemetry`) are only probed by default; restarts need `--restart-services` |

Authenticity today rests on TLS to the release host plus checksum and
identity verification, with the full provenance recorded in
`update-history.jsonl`. Signature verification of release artifacts is
deferred (the checksum hook is the seam); published tarballs carry a
GitHub build-provenance attestation verifiable with
`gh attestation verify`.

## Sources

- **GitHub releases (default).** Latest published stable release;
  drafts and prereleases are ignored unless named. Ordinary users need
  no Go, Node or Git — just HTTPS. Downloads are bounded (512 MiB) and
  a missing SHA256SUMS is a refusal, not a warning.
- **Git branch / commit (development).** Fetched into an isolated temp
  clone (`--no-checkout`, single revision), resolved to an immutable
  SHA, built, and recorded in the release metadata. A dirty source is
  impossible — the clone starts clean by construction.
- **Local source (development).** Must live outside the installed
  runtime, must resolve to a commit, and must be clean unless
  `--allow-dirty` is given. The install stays independent of the
  checkout after promotion.

A development source is COMPILED, so it needs the toolchain: Go, plus
Node.js 20 or newer and npm for the OpenCode plugin payload. The
plugin's compiled output is a build product, not a source file — the
updater builds it in an isolated copy of the adapter (your checkout is
never written to) and refuses the update if the build fails. There is
no fallback to an installed plugin or to compiled files left over from
another revision: a bundle must carry a payload built from the
revision it claims, or it must not be built at all.

The **published release** path needs none of this. A release bundle is
assembled by the release pipeline, which builds the payload in its own
environment, so updating from a release needs no Go, Node or Git.

`--to` names a release tag. (`--version` cannot take a value: the
router reserves it for build-identity reporting, so the update flag is
`--to`.)

## The safety workflow

1. Identify the current release and the requested candidate.
2. Acquire the update lock; reject concurrent updates.
3. Resolve and (for releases) download + verify the candidate.
4. Stage the candidate outside the active release.
5. Take and verify a SQLite online backup (`VACUUM INTO` + integrity
   check + table-set parity against a snapshot + full readability).
   Row counts are deliberately NOT compared: the backup is a snapshot
   of one instant and the live database is read at another, so a
   legitimate concurrent write would produce a false failure. Operator
   files are copied alongside; credentials are never printed.
6. Check schema compatibility against a snapshot (collision = refusal).
7. Validate binaries, plugin payload, manifests and metadata.
8. Atomically activate the candidate; record the previous pointer.
   With `--restart-services`, the managed units that were active are
   stopped first (previously inactive services stay untouched) and
   started back afterwards; without it they are left running and the
   report says they may still use the old executable.
9. Verify the new identity, smoke-test against a scratch copy, then
   health-check the live runtime while watching for schema migration.
   Scratch copies are staged with the SQLite online backup, not a raw
   file copy, so a migration still sitting in an uncheckpointed WAL
   is visible to the check instead of silently missing. Any failure
   restores the pointer (and restarts what was stopped). If the
   post-smoke schema fingerprint itself cannot be read,
   compatibility is UNKNOWN: the update does not claim "unchanged",
   and no automatic fallback happens on an unverified shape.
   The stable `mpm-update` copy is replaced only after the health
   checks pass, so a failed activation never leaves an unproven
   recovery binary behind. If the new binary migrated the database
   before a later failure, the record says so explicitly and names the
   recovery point — the old binaries are restored only after the
   previous release verifies clean against the migrated shape;
   otherwise the update stops degraded and the migrated data is
   never silently overwritten.
10. Record the outcome and preserve rollback material (the previous
    release dir, the backup).

`--dry-run` is nonmutating: the candidate is staged in a temp
directory, no backup is taken, no lock is held and nothing is
recorded. It answers "would this validate?" and keeps nothing.
`--check` is even cheaper (resolve only). `--status` is local-only
(no network). Re-runs are idempotent: an already-current target
reports "already up to date" and changes nothing.

## Rollback

```bash
mpm update --rollback                        # runtime only; DB untouched
mpm update --rollback --with-db-restore --force   # both halves (destroys newer data)
```

If the update migrated the database into a shape the previous runtime
never knew, the one-command rollback is **refused** with the exact
recovery options (restore the pre-update backup first, or confirm the
combined restore). A failed promotion restores the pointer
automatically — unless the new runtime already migrated the live
schema. In that case the updater first verifies the previous release
reads the migrated shape (health check against a scratch copy, never
the live file): if it verifies, the fallback proceeds and says so;
if not, the update stops in a clearly identified degraded state (new
binaries kept, because they match the migrated data) with the
recovery point named. The database is never silently restored.

A database restore additionally requires writer quiescence. The
updater scans `/proc` for open file descriptions on the live database
(plus WAL/SHM sidecars), consulting the world-readable lock table
where descriptors cannot be inspected. The verdict has four outcomes:

- **holder found** — restore refused, holder named;
- **clear** — every process inspected, none holds the database;
- **unverifiable** — no holder found, but some process could neither
  be inspected nor positively ruled out (foreign uid on a closed
  database and kernel threads are ruled out; anything else is
  named, not hidden). Refused unless `--force` explicitly accepts
  the NAMED residual — recorded, never silent;
- **inconclusive** — observation itself failed. Always refused,
  even with `--force`.

Authorized managed services stop FIRST (a running scheduler pins the
database by design), and a second scan runs immediately before the
swap to narrow the check-then-act window to the rename itself. That
window cannot be closed by a one-time scan, so the `--force`
confirmation and the recorded outcome remain the backstop — the scan
is not claimed to be atomic. Immediately before the swap, the staged
copy is re-verified standalone (integrity + readability, no live
comparison): a recovery point damaged after its backup-time check
must never replace the live database.

## Stale processes

Updating files does not update running processes. After every update
and rollback the updater inventories `/proc`: which MPM binaries run
an older release, which agent sessions exist. It restarts nothing on
its own. Managed services restart only with `--restart-services`;
OpenCode sessions are reported and left to the operator.

**A new OpenCode session is not enough after a release switch.** The host
loads plugin code and the persistent instruction file at application
start, and a long-running host can keep serving the previously loaded
plugin even though `~/.mpm/current` already names the new release (the
2026-12-02 incident left the host with no plugin instance after an MPM
install for exactly this reason). After an update, quit OpenCode fully and
start it again, then verify:

1. the plugin is still registered in `~/.config/opencode/opencode.jsonc`;
2. `readlink -f ~/.mpm/agent_installation/mpm-opencode` resolves under the
   release `readlink -f ~/.mpm/current` names;
3. a fresh session receives MPM wake context on its first turn;
4. the actual tool surface is what the host reports (`:tools`), not what
   the managed block promises.

A restart is necessary, not sufficient: it does not repair a broken plugin
path, a stale registration or a host loader fault. If the checks still
fail, investigate the local plugin path and the host's reload mechanism
separately. The full procedure is in `agent_installation/INSTALL.md`.

## Recovery

- **Active runtime broken:** run `~/.mpm/mpm-update --status`, then
  `~/.mpm/mpm-update --rollback`. No network, no working `mpm`
  needed.
- **Pointer broken:** `readlink ~/.mpm/current` shows the target;
  `ls ~/.mpm/releases/` shows the options; point it back with
  `ln -s releases/<rev> ~/.mpm/current.swap && mv -T
  ~/.mpm/current.swap ~/.mpm/current`.
- **Database broken:** the pre-update backup is in
  `backups/upgrade-<ts>/` (recorded in `.last-update-backup` and the
  history). Stop writers first, then restore.
- **Everything unclear:** `update-history.jsonl` records every attempt
  with its backup dir and schema fingerprints.

## Deferred

- Signature verification of release artifacts (checksum + attestation
  today; the seam exists).
- Platforms beyond Linux x86_64 (the shared platform policy refuses the rest
  at acquisition, staging and source-install entry points before downloading
  or changing an installation; the assembler refuses to advertise them).
- Per-leaf option vocabularies for family subcommands (out of scope).
- Automatic background updates (explicitly not offered: updates are
  operator-initiated so the operator sees the stale-process report).
