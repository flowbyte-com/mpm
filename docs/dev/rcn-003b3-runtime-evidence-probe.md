# RCN-003B3 — real runtime evidence probe for occupancy reconciliation

**Status:** implementation for focused independent acceptance, including the
authoritative-absence correction. **Baseline:**
`de9039e97174a47d036880dbb543ba1470f7dae9` / tree
`b3e48f13d03523441fb75e1999bd75be08d9bf9f`.

This slice supplies the concrete `OccupancySessionProbe` for the S2
occupancy reconciliation mechanism (`ReconcileActivationOccupancy`). It does
**not** register the scheduler `agent_activation` handler, claim or coalesce
requests, apply caps, launch a runtime, change the gateway, add a
tool/schema or enable automatic activation. No live occupancy is touched.

## Authoritative observation (verified OpenCode 2.5.1 contract)

The probe uses the runtime's exact-session lookup, not a paginated list:

```text
opencode --standalone api session.get --param sessionID=<exact-id>
```

The upstream read-only API contract (`opencode --standalone api GET
/openapi.json`) and live read-only observations establish:

- `session.list` is paginated: `limit` defaults to the newest **50**
  sessions, `cursor.next`/`cursor.previous` carry opaque cursors, and an
  invalid cursor is a 400 `InvalidCursorError`. Using a first page (or an
  empty first page) as global absence is therefore invalid. The probe does
  **not** call `session.list`.
- `session.get` returns one exact `Session.Info` by id (200) or the
  documented 404 `SessionNotFoundError` with `_tag`, matching `sessionID`
  and `message`. Live read-only checks confirmed 200 for existing sessions
  across projects, including the current manual host session, and 404 for
  an unknown id. It is global over the shared runtime store (service and
  `--standalone` read the same persisted sessions), so no directory/project
  enumeration or pagination is needed.
- `session.active` lists sessions running **in that server process only**
  (`opencode api session.active` on the background service showed the
  current manual session running while `opencode --standalone api
  session.active` returned `{}` from its private server). It cannot prove
  the absence of activity in another server process and is not used as
  absence or ended evidence.
- `outcome` (`succeeded` / `failed` / `interrupted`) is the persisted last
  idle outcome. A currently active/resumed session still reports its old
  terminal outcome; live read-only observation confirmed the running manual
  session reported `outcome: "succeeded"` from its previous turn. A
  persisted historical terminal result alone is **never** ended evidence.
- `Session.Info.time.busy` and `time.idle` are the runtime's persisted
  transition state (OpenAPI `Session.Info`; verified against live active
  and idle sessions and the runtime's event projection): `time.busy` is set
  when a run starts; `time.idle` is set when a run reaches a terminal
  transition. An open busy epoch (`busy` present and (`idle` absent or
  `busy > idle`)) means started/not-ended; a closed idle transition (`idle`
  present and (`busy` absent or `idle >= busy`)) plus a terminal outcome
  means ended.

Configuration uses `MPM_OPENCODE_BIN` (default `opencode`), the same
operator-selected binary variable as the dispatcher. `opencode.Inspector` is
read-only, creates no directory, has no launch or review method, and runs
one bounded subprocess per lookup. No heartbeat, elapsed time, process
name, working directory or message metadata is used as liveness evidence.

## Evidence mapping

| Runtime observation | Probe state | Reconciliation outcome |
|---|---|---|
| `session.get` returns the exact 404 `SessionNotFoundError` for this id | `absent` | `stale_released` (fenced, audit retained) |
| Session exists with an open busy epoch (`busy > idle` or no `idle`) | `active` | `occupancy_active` — blocker, no release |
| Session exists, closed idle transition, outcome `succeeded` / `failed` / `interrupted` | `ended` | `stale_released` (fenced, audit retained) |
| Session exists with missing/incomplete time metadata, missing/unknown outcome, mismatched id, malformed/partial response, runtime error/timeout, or any not-found shape other than the exact documented 404 | `unknown` (error) | `occupancy_unknown` — hard barrier, no release |

Missing metadata is never absence evidence: `{}`, `{"data":null}`, a
mismatched id, a 404 body with wrong tag/id/message/extra/trailing data, or
a command failure all yield `occupancy_unknown`. Only the exact documented
404 body for the requested session id yields `absent`.

`ReconcileActivationOccupancy` keeps the exact project, target/address,
owner and native session identity from the durable occupancy row, and only
the fenced write with the stored epoch mutates `occupied` to
`stale_released`.

## Known concrete limitation (fail-closed)

A run that was interrupted by a host shutdown/crash may remain persisted
with an open busy epoch (`busy > idle`, no terminal idle update) or with
incomplete transition metadata. The supported read-only API cannot prove
such a session ended; the probe therefore keeps it `active` (busy epoch
open) or `unknown` (incomplete metadata) and refuses stale release. No
absence or ended outcome is guessed. Exact-owner `occupancy_release`
remains the explicit operator/owner path in that situation. This is a
limitation of the available authoritative runtime evidence, not a silent
release path.

## Wiring and surface

`mpm_activation action=occupancy_reconcile` uses
`DefaultOccupancySessionProbe()` (the real probe). The action name, input
schema, tool count and tables are unchanged. A replay against an already
released receipt returns the stored state with `duplicate: true` and does
not call the probe or touch a newer occupancy that reused the same address
or session id.

## Verified properties

Tests use isolated fixtures plus controlled executable subprocesses that
stand in for the runtime while exercising the real `opencode.Inspector` /
subprocess path, not an injected mock:

- verified active (open busy epoch, including a persisted historical
  `succeeded` outcome) blocks release;
- verified ended (`succeeded`/`failed`/`interrupted` with closed idle
  transition) releases stale occupancy with fenced state and retained
  history;
- exact documented 404 `SessionNotFoundError` releases; wrong tag, wrong
  id, empty message, extra field, trailing data or malformed output all
  remain `occupancy_unknown` and leave state `occupied`;
- malformed JSON, missing/null/wrong `data`, mismatched id, missing or
  incomplete time metadata, missing/unknown outcome, no idle transition,
  command failure, start failure and read timeout all return
  `occupancy_unknown` and leave state `occupied`;
- the old false-absence failure is reproduced and corrected: a controlled
  subprocess whose `session.list` first page omits the target while the
  exact `session.get` reports it busy yields `occupancy_active`, not an
  absence release; the probe never calls `session.list`;
- exact row project/owner/native-session identity is passed to the probe,
  caller-supplied owner/session fields are ignored, and an inspector
  returning a mismatched session id is refused;
- session-id reuse after release is a new occupancy with a new receipt and
  higher epoch; a resumed active session blocks because its busy epoch is
  open; replaying the old receipt neither probes nor changes the new
  occupancy;
- the tool boundary (`mpm_activation occupancy_reconcile`) is exercised
  through the controlled subprocess for active, missing-metadata and ended
  cases, with fail-closed `occupancy_unknown` when observation fails.

## Out of scope

No scheduler `agent_activation` handler in this slice (the follow-up
handler slice is documented in
[`rcn-003b3-scheduler-activation-handler.md`](rcn-003b3-scheduler-activation-handler.md)),
no request claim/coalescing, caps, actual launch, gateway operation, live
occupancy/registration change, automatic activation enablement,
installation, merge or provider call.
