# RCN-003B3 — real runtime evidence probe for occupancy reconciliation

**Status:** implementation for focused independent acceptance. **Baseline:**
`de9039e97174a47d036880dbb543ba1470f7dae9` / tree
`b3e48f13d03523441fb75e1999bd75be08d9bf9f`.

This slice supplies the concrete `OccupancySessionProbe` that the S2
occupancy reconciliation mechanism (`ReconcileActivationOccupancy`) was
designed to receive. It does **not** register the scheduler
`agent_activation` handler, claim or coalesce requests, apply caps, launch a
runtime, change the gateway, add a tool/schema or enable automatic
activation. No live occupancy is touched.

## Authoritative observation

The probe uses the existing supported OpenCode runtime report:
`opencode --standalone api session.list`, read through the same bounded
subprocess boundary the assignment adapter already uses
(`internal/core/opencode`). A new read-only `opencode.Inspector` exposes
only that read path; it has no launch or review method, creates no
directory and cannot run an agent. Runtime configuration uses
`MPM_OPENCODE_BIN` (default `opencode`), the same operator-selected binary
variable as the dispatcher.

The exact recorded native session id is looked up; no heartbeat, elapsed
time, process name, working directory or message metadata is used as
liveness evidence.

## Evidence mapping

| Runtime observation | Probe state | Reconciliation outcome |
|---|---|---|
| Session listed, no terminal outcome (`outcome` absent/empty) | `active` | `occupancy_active` — blocker, no release |
| Session listed, terminal outcome `succeeded` or `failed` | `ended` | `stale_released` (fenced, audit retained) |
| Runtime explicitly reports a `data: []` list without that exact id | `absent` | `stale_released` (fenced, audit retained) |
| Runtime unavailable, command failure/timeout, malformed JSON, missing/non-array `data`, duplicate matching ids, mismatched state id, unrecognised outcome | `unknown` (error) | `occupancy_unknown` — hard barrier, no release |

Missing metadata is never absence evidence: `{}` or `{"data":null}` is an
observation failure, not an empty session list. A session that exists
without a terminal outcome remains a blocker (it may still be working).
`ReconcileActivationOccupancy` keeps the exact project, target/address,
owner and native session identity from the durable occupancy row, and only
the fenced write with the stored epoch mutates `occupied` to
`stale_released`.

## Wiring and surface

`mpm_activation action=occupancy_reconcile` now uses
`DefaultOccupancySessionProbe()` (the real probe). The action name, input
schema, tool count and tables are unchanged. A replay against an already
released receipt returns the stored state with `duplicate: true` and does
not call the probe or touch a newer occupancy that reused the same address
or session id.

## Verified properties

Tests use isolated fixtures plus controlled executable subprocesses that
stand in for the runtime while exercising the real `opencode.Inspector` /
subprocess path, not an injected mock:

- verified active (empty or missing outcome field) blocks release;
- verified ended (`succeeded`, `failed`) and verified absent (`data: []`)
  release stale occupancy with fenced state and retained history;
- malformed JSON, `{}`, `{"data":null}`, wrong `data` shape, duplicate
  matching ids, unrecognised outcomes, command failure, start failure and
  read timeout all return `occupancy_unknown` and leave state `occupied`;
- exact row project/owner/native-session identity is passed to the probe,
  caller-supplied owner/session fields are ignored, and an inspector
  returning a mismatched session id is refused;
- session-id reuse after release is a new occupancy with a new receipt and
  higher epoch; an actively running reused session blocks; replaying the old
  receipt neither probes nor changes the new occupancy;
- the tool boundary (`mpm_activation occupancy_reconcile`) is exercised
  through the controlled subprocess for active, missing-metadata and ended
  cases.

## Out of scope

No scheduler `agent_activation` handler, request claim/coalescing, caps,
actual launch, gateway operation, live occupancy/registration change,
automatic activation enablement, installation, merge or provider call.
