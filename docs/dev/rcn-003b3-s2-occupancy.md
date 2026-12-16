# RCN-003B3 S2 — occupancy prerequisite (P2/P3)

**Status:** implementation for focused independent acceptance. **Baseline:** `dc49ece4a8c5d948a475764752681a126b2e2af8` / tree `56d76e7b9f7e28e8ee6f88dfb03182fbec8c0719`.

This slice closes the two mandatory preconditions attached to the accepted RCN-003B3 design (Charlie, decision `e5a192d4add19bc5`):

- **P2** — an occupancy record must be releasable after a crash/stale owner instead of wedging the target forever.
- **P3** — manual and runtime starts must share one concrete, stable registration key/path instead of an unverifiable "operator-controlled adapter".

It does **not** register the scheduler `agent_activation` handler, claim or coalesce requests, apply caps, launch a runtime, change the gateway, or enable automatic activation. Delivery remains disabled by default.

## What exists

S1 (`mpm_activation request/status`, `activation_epochs`, `activation_requests`, `activation_attempts`) supplies the durable epoch fence and an assignment-free ledger. This slice adds:

- `activation_occupancy` — a local-only table created by `migration_activation_occupancy.go` with sentinel `activation_occupancy_v1`, wired after the S1 migration inside the fatal migration transaction. It is in the restore allow-list.
- Four actions on the existing `mpm_activation` tool (the Registry entry count stays 25): `occupancy_register`, `occupancy_release`, `occupancy_reconcile`, `occupancy_status`.
- Core primitives in `activation_occupancy.go`: `RegisterActivationOccupancy`, `ReleaseActivationOccupancy`, `ReconcileActivationOccupancy`, `ActivationOccupancyStatus`.

## Identity, authority and fencing

The occupancy key is the **operator-registered, project-qualified orientation address** for an explicit logical agent label, resolved through `ResolveAgentOrientation` with an explicit `project_id`. A caller-supplied address, path, PID, label, elapsed time or message is never an authority source. Ownership is an explicit `owner` plus a caller-minted `native_session_id`; the same path serves manual and runtime starts.

- A partial unique index on `(project_id, address) WHERE state = 'occupied'` prevents duplicate occupation of one registered runtime address.
- `idempotency_key` retries return the stored `occ-` receipt; a different binding is a typed `idempotency_conflict`.
- Each registration allocates the next epoch from `activation_epochs`. Release requires the exact owner, session, project and epoch, and writes a fenced `released` state; repeated release is idempotent.
- History is retained: a stale/crash release writes `stale_released` with a reason and timestamp rather than deleting the row.

## Stale/crash reconciliation

`ReconcileActivationOccupancy` takes an injected `OccupancySessionProbe` that returns `active`, `absent` or `unknown` from authoritative runtime evidence:

- `active` → `occupancy_active`, no release (a live owner is a blocker);
- `unknown` or a probe error → `occupancy_unknown`, no release (hard barrier, fail closed);
- `absent` → fenced write of `stale_released`, after which a new registration may occupy the address.

No probe is wired by this slice itself. **Update:** the follow-up slice
[`rcn-003b3-runtime-evidence-probe.md`](rcn-003b3-runtime-evidence-probe.md)
supplies the real `OccupancySessionProbe` (using the runtime's exact
`session.get` report plus persisted busy/idle transition state: verified
`active` blocks, verified `absent`/`ended` may release, `unknown`/error is
a hard barrier; a persisted historical terminal outcome alone is never
ended evidence) and wires it into the existing
`mpm_activation action=occupancy_reconcile`. The scheduler-owned
`agent_activation` handler slice now follows:
[`rcn-003b3-scheduler-activation-handler.md`](rcn-003b3-scheduler-activation-handler.md).
Heartbeat/elapsed-time telemetry is deliberately not used as stale
evidence.

## Verified properties

Focused tests cover idempotent registration, conflicting bindings, the same label in two projects, manual/runtime overlap, exact-owner and fenced-epoch release, active/unknown/absent reconciliation and audit retention, concurrent registration and reconciliation with non-vacuous controls, file-backed restart persistence, and typed tool-action refusals.

## Out of scope

No scheduler handler registration, launch, gateway operation, live project registration, live occupancy change, installation, deployment, merge, provider call, retention/compaction, or Claude/Hermes integration. The stale Claude-owned `mpm-mcp` child is operator housekeeping and is not touched.
