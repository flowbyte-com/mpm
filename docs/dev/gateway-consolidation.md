# Gateway consolidation into MPM (issue #315)

**Status:** implementation on `feat/gateway-consolidation` (PR #316), addressing
the four second-delta release-safety blockers, awaiting delta review. No merge,
installation, deployment, activation change, live configuration change or
old-repository archival performed.

**Commission:** Omega `msg-3532bf853ebdaff4`, first delta correction commission
`msg-d77b41959ba429f0`, and second delta correction commission
`msg-4f74f0684c3ac539`; independent review decision
`f1b1c37fea875fad` (REQUEST CHANGES at the prior delta head).
**Baselines:** MPM canonical main
`5c6f424b56aa60957887c463ab6f56b6c3306b93` / tree
`0b429b5822cb7a1ad2de123eec9c1c73d1d63c94`; gateway canonical main
`e747988e8a579f24e3779f2690e0d763fa0d3fd6` / tree
`0ac208ea132049cec51db4f28f3135b5db379b21`.

## History-preserving import

- `gateway/` was imported by merge commit
  `7624731d5f06e825e169149da6d6539988af0900`, whose parents are the MPM
  baseline and `e747988e...`. Every original gateway commit remains reachable
  ancestry; no history was rewritten or squashed.
- `gateway/IMPORT-PROVENANCE.md` records the source and imported revisions.
- `gateway/go.mod` remains a nested module (`go 1.27.5`); the root module stays
  `go 1.26.6`. Canonical CI installs Go 1.27.5 so one toolchain builds both.

## Build, release packaging and lifecycle

- `make build` builds the same-release `mpm-mcp` backend and `mpm-gateway`
  beside the core binaries using `scripts/build-gateway-binary.sh`. The
  script verifies the backend's build identity, stamps its exact SHA-256 and
  reported version into the gateway as compiled pins alongside the shared
  repository version/commit/short-commit/dirty/build-type/built-at provenance,
  and verifies the built gateway's `version --json` read-back. A direct
  unstamped gateway-module build carries an empty backend pin and fails
  closed.
- Combined release bundles carry `bin/mpm-gateway`, the same-release
  `bin/mpm-mcp` backend (no duplicate `trusted/mpm-mcp` asset), and
  `trusted/{launch-sandbox.py,tunnel-client-official,gateway-release.json}`.
  The sandbox launcher comes from `gateway/scripts/launch-sandbox.py`. The
  official OpenAI tunnel client is an explicitly versioned v0.0.23 dependency:
  `scripts/fetch_gateway_tunnel_client.py` deterministically acquires the
  exact official release archive, verifies pinned archive/executable SHA-256
  digests, extracts only the regular `tunnel-client` member and writes it
  atomically (or accepts an explicit verified executable/archive path); no
  credentials are used. `scripts/stage_gateway_trusted_assets.py` verifies
  the candidate `bin/mpm-mcp` digest against the gateway binary's compiled
  backend pin, verifies the tunnel client against source and compiled pins,
  and writes the release-generated digest manifest
  `trusted/gateway-release.json`. Missing, substituted, symlinked or
  malformed inputs fail closed.
- Default non-bundle `./install.sh` stages and verifies the complete binaries
  plus the same `trusted/` assets before promotion and commits both halves as
  ONE recoverable transaction (`mpm_promote_release` in
  `scripts/lib/binary_transaction.sh`): a missing tunnel client, staging
  failure, or promotion failure of either binaries or trusted assets restores
  the prior pair (or preserves the rollback directory and prints the explicit
  recovery command if rollback is incomplete). `scripts/assemble-release-bundle.sh`
  and GoBuilder use the same staging helper, and the tagged release workflow
  explicitly fetches/verifies the official tunnel client with no undefined
  repository variable or old-local-release path. Shell and Go candidate
  validators require the gateway binary, same-release backend, trusted
  launcher/tunnel assets and matching manifest; pre-consolidation installed
  releases remain valid rollback targets.
- One shared Linux x86_64 platform policy
  (`scripts/lib/gateway_platform.py`) is enforced by tunnel-client acquisition,
  trusted-asset staging (including explicitly supplied asset/archive paths),
  the assembler, and `install.sh` preflight/default staging before any download
  or installation change; unsupported OS/architecture is refused with a clear
  error, and no additional architecture is added in this slice.
- `mpm gateway` delegation resolves a sibling `mpm-gateway`, or (when the
  sibling is absent) the operator config's `managed.manifest_path` manifest
  after verifying the manifest's `gateway_binary` SHA-256. A sibling/manifest
  mismatch is an ambiguity refusal for normal operations; `stop` remains
  available against the approved manifest and explicit
  `setup --adopt-release` selects the running release. No `PATH`, glob or
  latest-release search is used. Boolean adoption flags use Go parsing
  semantics; invalid values, unexpected positional arguments and conflicting
  duplicate flags are refused before delegation (and by the direct gateway
  `setup` parser) before any mutation.
- `mpm gateway setup --adopt-release` explicitly adopts a combined release's
  layout for an existing valid configuration, including a transition from an
  older config's compiled pins: it verifies the running gateway's pins and
  same-release `bin/mpm-mcp`, updates only release-scoped paths, preserves
  tunnel/credential/audit/identity/allowlist settings, stages new config and
  manifest files (with final 0600 mode before the rename commit, eliminating
  post-rename chmod ambiguity), writes 0600 `.pre-adopt-release`
  config/manifest backups, rolls back on failure and leaves a fail-closed
  `.adopt-release-transaction` marker plus preserved backups if interrupted.
  The shared marker refusal blocks ordinary setup, `setup --adopt-release`
  (including an already-matching unchanged retry), `doctor`, preflight,
  `start` and `restart` before side effects or service-manager calls, names
  the marker/recovery path explicitly and never silently clears the marker;
  `stop` remains available. It never starts or enables the service; restoring
  backups and the previous release pointer is the rollback path. Ordinary
  `setup` never rewrites an existing config's pinned manifest to another
  release.
- The gateway's separate executable, sealed launcher/sandbox, fixed Omega
  identity, 23-operation allowlist, metadata-only audit, credential-reference
  isolation and exact pins are preserved. Gateway #9 remote activation
  operations are deferred and not added.

## Canonical CI and tests

- Root CI uses Go 1.27.5 and runs `make test-gateway` and
  `make test-gateway-race` in the gate job; the full integrated gates remain
  the canonical 7-job workflow. Release workflow uses Go 1.27.5, explicitly
  fetches/verifies the official tunnel client v0.0.23 and passes it to the
  assembler with no repository variable. Release-acceptance CI installs
  bubblewrap so its real sealed-launcher integration test runs.
- Tests cover: deterministic tunnel-client acquisition (local fixture HTTP,
  archive verification and tampered/symlink/missing refusals); centralized
  platform policy refusal for unsupported OS/architecture (including supplied
  asset/archive paths) and supported Linux x86_64; same-release backend
  pin/version provenance with real `make build` artifacts; manifest
  generation/matching and missing/tampered/symlinked asset refusals in both
  shell and Go validators; default non-bundle unified binaries+trusted staging
  and transaction with missing-tunnel, injected binary-promotion (mid and
  pre-commit), injected trusted-promotion and incomplete-rollback recovery
  tests, fresh install and upgrade; clean-checkout bundle assembly;
  baseline-to-new CLI resolution (combined sibling, separately pinned
  manifest, missing/tampered/ambiguous/paths with spaces); CLI/MCP forwarding
  and no implicit activation; conflict/invalid boolean flag parsing including
  the `--adopt-release --adopt-release=false` repro and reverse order;
  `--adopt-release` config/manifest/credential/audit preservation, idempotence,
  backup restore, changed-pin adoption, permission failures at manifest and
  config writes leaving the prior pair intact, rename-failure rollback,
  incomplete-rollback preservation, transaction-marker refusal (changed,
  unchanged retry and ordinary setup) and ordinary-setup non-repin; real
  built direct-gateway and `mpm gateway` CLI marker tests for mismatched and
  already-matching pairs with fake systemctl proving no start/profile/unit
  mutation while stop stays available; updated installer/updater/rollback
  fixtures; gateway module unit and race suites; real disposable
  gateway/backend path proving versioned `check:v2` cursor
  delivery/continuation and legacy cursor refusal.
- No schema, migration, activation, scheduler, #314 backend behavior
  regression, remote activation (#9), production config/service/credential
  access or unrelated cleanup was performed.

## Production boundary

The live installation remains at MPM `d377c34c`, with pinned gateway release
`rcn003b2-combined-b3a270bc14aa77ba5610616325a0ecc35fe5b956` unchanged. The old
gateway repository remains preserved; no archive or deletion occurred. The
pre-consolidation pinned backend continues old ascending `check` and
unversioned cursor behavior until separately deployed; the §6.18 cursor
upgrade contract applies on that later backend upgrade.
