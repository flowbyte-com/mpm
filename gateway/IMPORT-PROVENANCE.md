# mpm-gateway import provenance (issue #315)

The `gateway/` tree is a **history-preserving import** of the canonical
`flowbyte-com/mpm-gateway` repository, performed on 2026-12-17.

| Source | Value |
|---|---|
| Original repository | `https://github.com/flowbyte-com/mpm-gateway` |
| Imported canonical main | `e747988e8a579f24e3779f2690e0d763fa0d3fd6` |
| Imported tree | `0ac208ea132049cec51db4f28f3135b5db379b21` |
| MPM pre-import main | `5c6f424b56aa60957887c463ab6f56b6c3306b93` / tree `0b429b5822cb7a1ad2de123eec9c1c73d1d63c94` |
| Import merge commit in MPM | `7624731d5f06e825e169149da6d6539988af0900` |

The import merge commit has two parents: the MPM main baseline and
`e747988e8a579f24e3779f2690e0d763fa0d3fd6`. Its tree carries the gateway
source under `gateway/`. Every original gateway commit remains reachable
through the merge parent; no gateway commit was rewritten, squashed or
discarded, and the original repository remains preserved read-only (not
archived or deleted by this change).

`gateway/go.mod` intentionally remains a nested Go module with its existing
`go 1.27.5` directive. The core MPM module remains `go 1.26.6`; canonical CI
installs Go 1.27.5 so one toolchain builds both.

The gateway executable remains a separate binary (`mpm-gateway`), with
its compiled backend and tunnel-client pins, sandbox launcher, fixed Omega
identity, 23-operation allowlist, metadata-only audit, credential-reference
isolation and exact pins preserved. The build stamps the same-release
`mpm-mcp` digest and identity into the gateway's compiled backend pin.
Release bundles carry the same-release `mpm-mcp` backend executable in the
release `bin/` directory (no duplicate
`trusted/mpm-mcp`) plus `trusted/launch-sandbox.py`,
`trusted/tunnel-client-official` and the release-generated
`trusted/gateway-release.json` digest manifest. The official tunnel client is
deterministically acquired from its exact versioned release URL and verified
against pinned archive/executable digests; `scripts/stage_gateway_trusted_assets.py`
verifies the same-release backend and tunnel client before staging and fails
closed on missing, substituted, symlinked or malformed inputs.

No live gateway configuration, activation setting, old repository archive
state or production installation was changed by the import.
