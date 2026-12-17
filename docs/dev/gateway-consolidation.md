# Gateway consolidation into MPM (issue #315)

**Status:** implementation on `feat/gateway-consolidation`, awaiting independent
review. No merge, installation, deployment, activation change, live
configuration change or old-repository archival performed.

**Commission:** Omega `msg-3532bf853ebdaff4` (manual execution authorised).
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

- `make build` builds `mpm-gateway` beside the core binaries using
  `scripts/build-gateway-binary.sh` and the shared repository provenance.
- Combined release bundles carry `bin/mpm-gateway` and `trusted/`:
  `launch-sandbox.py` (from `gateway/scripts/launch-sandbox.py`),
  `mpm-mcp` and `tunnel-client-official`. The latter two are copied only from
  an explicit approved-assets directory (`MPM_GATEWAY_APPROVED_ASSETS` or
  `--gateway-approved-assets`) and verified against the compiled pins in
  `gateway/internal/version/version.go` by
  `scripts/stage_gateway_trusted_assets.py`. Missing, substituted, symlinked
  or malformed assets fail closed.
- `mpm gateway` delegation resolves a sibling `mpm-gateway`, or (when the
  sibling is absent) the operator config's `managed.manifest_path` manifest
  after verifying the manifest's `gateway_binary` SHA-256. A sibling/manifest
  mismatch is an ambiguity refusal for normal operations; `stop` remains
  available against the approved manifest and explicit
  `setup --adopt-release` selects the running release. No `PATH`, glob or
  latest-release search is used.
- `mpm gateway setup --adopt-release` explicitly adopts a combined release's
  layout for an existing valid configuration: verifies pins, updates only
  release-scoped paths, preserves tunnel/credential/audit/identity/allowlist
  settings, writes 0600 `.pre-adopt-release` config and manifest backups, and
  never starts or enables the service. Restoring those backups and the
  previous release pointer is the rollback path.
- The gateway's separate executable, sealed launcher/sandbox, fixed Omega
  identity, 23-operation allowlist, metadata-only audit, credential-reference
  isolation and exact pins are preserved. Gateway #9 remote activation
  operations are deferred and not added.

## Canonical CI and tests

- Root CI uses Go 1.27.5 and runs `make test-gateway` and
  `make test-gateway-race` in the gate job; the full integrated gates remain
  the canonical 7-job workflow. Release workflow uses Go 1.27.5 and passes
  `MPM_GATEWAY_APPROVED_ASSETS` from explicit repository configuration.
- Tests cover: approved-assets staging success/refusal/symlinks/paths with
  spaces; shell and Go bundle validation of `bin/mpm-gateway` and `trusted/`;
  baseline-to-new CLI resolution (combined sibling, separately pinned
  manifest, missing/tampered/ambiguous/paths with spaces); CLI/MCP forwarding
  and no implicit activation; `--adopt-release` config/manifest/credential/
  audit preservation, idempotence, backup restore and refusal on changed
  assets; updated installer/updater/rollback fixtures; gateway module unit and
  race suites.
- No schema, migration, activation, scheduler, #314 cursor behavior change,
  remote activation (#9) or unrelated cleanup was performed.

## Production boundary

The live installation remains at MPM `d377c34c`, with pinned gateway release
`rcn003b2-combined-b3a270bc14aa77ba5610616325a0ecc35fe5b956` unchanged. The old
gateway repository remains preserved; no archive or deletion occurred. The
pre-consolidation pinned backend continues old ascending `check` and
unversioned cursor behavior until separately deployed; the §6.18 cursor
upgrade contract applies on that later backend upgrade.
