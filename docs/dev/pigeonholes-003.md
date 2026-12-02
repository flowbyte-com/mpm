# Pigeonholes 003 — persistent agent orientation

**Status:** implemented. One focused PR, unmerged, awaiting independent review.
**Design of record:** issue #258 comment `7340654302`.
**Local proposal:** `docs/dev/pigeonholes-003-proposal.md` (the accepted
proposal this slice implements).
**Canonical baseline:** `6f4e6030024f28d1cb2afbc7ac6ac1903ce40533` (tree
`127218b1d1ece92a5e018e3be4b3bf57dfbe6c16`); post-merge CI `46732462491`.
**Continuity:** issue #258.

---

## 1. What this slice adds

An agent's logical identity is not its session, its native framework
session, its model, its provider, its credentials or its current execution
attempt. Pigeonholes 001/002 made correspondence durable, but an
independently started session still needs an operator to supply **both** its
project id and its pigeonhole address on every boot.

Pigeonholes 003 adds the missing primitive:

- **storage:** one local-only table, `agent_orientations`, mapping a
  logical agent label to a project and a project-scoped address, with an
  explicit current-project flag;
- **service:** one canonical read-only resolver that turns explicit launch
  context plus that relation into a typed outcome;
- **surfaces:** `mpm orientation configure|list|revoke|resolve` on the CLI
  and a single read-only `mpm_orientation resolve` action on the MCP
  surface;
- **wake:** one small typed `orientation` field in the existing bounded
  wake context.

No agent registry, identity system, capability system, dispatcher, runtime,
HAL change, assignment authority or workspace provisioning is introduced.

Orientation is **correspondence orientation, not permission**. Resolving an
orientation grants no assignment, no lease, no claim, no attempt, no merge
and no execution.

## 2. Storage: one table, one migration

`internal/core/migration_agent_orientation.go` creates the table and its
indexes under the sentinel `agent_orientation_v1`. The DDL's SHA-256 is
pinned by `TestAgentOrientationDDLIsByteIdentical`
(`d55345cf051c71979b69743a1c672c26a81bd878c255ab87c0f37264bcdcb271`).

```sql
CREATE TABLE IF NOT EXISTS agent_orientations (
    agent_id     TEXT NOT NULL
                 CHECK (typeof(agent_id) = 'text'
                        AND length(CAST(agent_id AS BLOB)) BETWEEN 1 AND 64
                        AND length(trim(agent_id)) > 0),
    project_id   TEXT NOT NULL
                 REFERENCES projects(id) ON DELETE RESTRICT,
    address      TEXT NOT NULL
                 CHECK (typeof(address) = 'text'
                        AND length(CAST(address AS BLOB)) BETWEEN 1 AND 64
                        AND length(trim(address)) > 0),
    is_current   INTEGER NOT NULL DEFAULT 0 CHECK (is_current IN (0, 1)),
    created_at   INTEGER NOT NULL CHECK (typeof(created_at) = 'integer' AND created_at > 0),
    updated_at   INTEGER NOT NULL CHECK (typeof(updated_at) = 'integer' AND updated_at > 0),
    created_by   TEXT,
    withdrawn_at INTEGER
                 CHECK (withdrawn_at IS NULL
                        OR (typeof(withdrawn_at) = 'integer' AND withdrawn_at > 0)),
    withdrawn_by TEXT,
    PRIMARY KEY (agent_id, project_id),
    CHECK ((withdrawn_at IS NULL AND withdrawn_by IS NULL)
           OR (withdrawn_at IS NOT NULL AND withdrawn_by IS NOT NULL))
);

CREATE UNIQUE INDEX IF NOT EXISTS idx_agent_orientation_current
    ON agent_orientations(agent_id) WHERE is_current = 1 AND withdrawn_at IS NULL;

CREATE UNIQUE INDEX IF NOT EXISTS idx_agent_orientation_address
    ON agent_orientations(project_id, address);

CREATE INDEX IF NOT EXISTS idx_agent_orientation_project
    ON agent_orientations(project_id);
```

**One amendment to the proposal, and it is a safety amendment.** The
proposal's §4 index list made the project/address ownership unique only
over **live** rows:

```sql
CREATE UNIQUE INDEX idx_agent_orientation_live_address
    ON agent_orientations(project_id, address) WHERE withdrawn_at IS NULL;
```

That would release the address on revocation and let another logical agent
acquire a mailbox that already holds the first agent's historical
correspondence. The approved clarification requires the opposite: a
configured project/address pair stays bound to its **original** logical
agent even after revocation. The index above therefore covers **retained**
rows — every row, live or withdrawn.

`TestAgentOrientationAddressOwnershipSurvivesRevocation` pins this at the
storage level: a revoked relationship cannot be acquired by another agent,
and the ownership index is not partial.

Other storage facts:

- the table is **local-only**: it is NOT in `BaseTables`, so `attachShared`
  never broadcasts one workspace's agent→mailbox mapping into every
  workspace that reads the shared store;
- it IS in `CanonicalMPMSchema`, so a legitimate backup dump declaring it
  is accepted by `restore-db`;
- the sentinel is written **last**, inside the fatal migration transaction
  in `db.go`, so an injected failure rolls the table back with it
  (`TestAgentOrientationMigrationIsAtomic`);
- `CREATE ... IF NOT EXISTS` makes a retry safe
  (`TestAgentOrientationMigrationCreatesTheTable`).

## 3. Operator configuration semantics

`configure`, `list` and `revoke` are **operator-only** CLI verbs. They are
absent from the agent-facing tool registry, and the MCP surface exposes
only `resolve`. They reuse the existing `assignment.OperatorAuthority`
boundary.

**That boundary is not authentication.** MPM runs in a single-operator trust
domain: an agent running as the operator's own uid can reach the operator
verbs through the operator's binaries. What the boundary does is make the
operator path explicit in the call and keep the agent-facing surface
structurally unable to choose it.

| operation | behaviour |
|---|---|
| initial configuration | inserts the row with `is_current = 0`, or `1` when `--current` is given |
| identical configuration retry | succeeds and changes nothing |
| adding another project | a second row; the current selection is untouched unless `--current` is given |
| explicit current-project switch | the previous current row and the new current row change in **one** transaction |
| reconfiguration **without** `--current` | the current selection is **not** cleared and **not** moved |
| revocation | soft withdrawal: the row is retained, the current flag is cleared, the address stays owned |
| repeated revocation | idempotent: succeeds and reports `already_revoked` |
| reactivation | the **original** row is revived with its **original** address |
| address ownership conflict | refused: the pair belongs to its original logical agent |
| address change on a live relationship | refused: the address of an existing relationship is never silently changed |

Omitting `--current` never clears an existing current selection, because an
operator who re-runs an identical configuration does not mean to move the
agent to another project.

Explicit mailbox **transfer**, **aliasing** and **address renaming** are
out of scope. They would need a different ownership model, and silently
allowing them would redirect historical correspondence. The refusal is the
safeguard.

## 4. The resolution contract

One resolver: `internal.ResolveAgentOrientation` in
`internal/core/orientation.go`. The CLI verb, the MCP action and the wake
assembler all call it. There is no framework adapter that re-derives
logical identity.

### 4.1 Explicit inputs

| input | CLI flag | MCP parameter | environment |
|---|---|---|---|
| logical agent label | `--agent` | `agent_id` | `MPM_AGENT_ID` |
| exact project id | `--project` | `project_id` | `MPM_AGENT_PROJECT` |
| address assertion | `--address` | `address` | `MPM_AGENT_ADDRESS` |
| session assertion | `--session-id` | `session_id` | — |

**Precedence:** an explicit argument wins over the environment, and the
environment wins over absent. An **explicitly empty** value is not an
absent one: an empty agent label is `invalid_agent_context`, an empty
project id is `invalid_project_context`, an empty address is
`invalid_address_context`, and an empty session id is
`invalid_session_context`.

An explicitly empty optional selector is refused rather than ignored,
because ignoring it would silently fall back to another project — which the
contract forbids.

### 4.2 Never inferred

Orientation is never inferred from natural-language instructions, the
provider or model, credentials, recent correspondence, recent assignments,
the working directory, the git remote, the default `mpm_cli` attribution,
or OpenCode's lifecycle `MPM_PROJECT_ID`. Those are different identity
domains and none of them may select a project.

The resolver does **not** read the per-call attribution label, so one
client's most recent call can never determine another client's identity.

### 4.3 Selection order

1. an explicit project selection, if supplied;
2. a configured non-revoked **current** selection;
3. a single selectable **live-project** orientation when there is no
   current selection;
4. otherwise a typed refusal.

The distinction between a **non-revoked orientation** and a **live
project** is load-bearing: a non-revoked orientation may reference a
project that was withdrawn afterwards.

| situation | outcome |
|---|---|
| the agent has no orientation history | `unknown_agent` |
| the agent is known but every orientation has been revoked | `missing_project_context` |
| exactly one non-revoked orientation and its project is withdrawn | `withdrawn_project` |
| several non-revoked orientations, none current, no live project | `missing_project_context` |
| several non-revoked orientations, none current, exactly one live project | that project is selected (`single_live_orientation`) |
| several non-revoked orientations, several live projects, none current | `ambiguous_project` with bounded candidates |
| the explicitly selected project does not exist | `unknown_project` |
| the explicitly selected project is withdrawn | `withdrawn_project` |
| the agent has no live orientation for the explicitly selected project | `conflicting_configuration` |
| the address assertion differs from the configured address | `conflicting_configuration` |
| the session assertion does not match the current MPM session | `stale_session_binding` |

**There is never a silent fallback.** A withdrawn project is a refusal, not
a reason to select another one.

### 4.4 Typed outcomes

`ok`, `missing_agent_context`, `invalid_agent_context`, `unknown_agent`,
`missing_project_context`, `ambiguous_project`, `unknown_project`,
`withdrawn_project`, `conflicting_configuration`, `stale_session_binding`,
`invalid_project_context`, `invalid_address_context`,
`invalid_session_context`.

The last two are additions to the proposal's vocabulary, required by the
rule that an explicitly empty or wrongly typed input must be distinguishable
from a well-formed one that happens to conflict.

A refusal carries `success:false`, the typed status, an explanatory
`reason`, and — for an ambiguity — a bounded `candidates` array. It never
carries a project id, an address or a retrieval instruction: a refusal must
not look like a partial success.

### 4.5 The success result

```json
{
  "success": true,
  "status": "ok",
  "agent_id": "charlie",
  "project_id": "cpj-f2fe1ca0fc4475d6",
  "address": "charlie",
  "project_live": true,
  "project_source": "explicit_current",
  "unacknowledged": 1,
  "candidates": [],
  "candidates_truncated": false,
  "retrieve": {
    "tool": "mpm_pigeonhole",
    "action": "check",
    "params": {"project_id": "cpj-f2fe1ca0fc4475d6", "address": "charlie"}
  }
}
```

`project_source` is one of `explicit_project`, `explicit_current`,
`single_orientation`, `single_live_orientation`. The outstanding figure is
a **count**: no body and no reference is ever returned.

### 4.6 The session assertion

The session id is an **assertion**, never an identity selector. It is
compared with the read-only `CurrentMPMSessionID()`. A mismatch is
`stale_session_binding`.

The resolver never allocates, rotates or persists a session to make an
assertion succeed, and it does not claim that matching a workspace-level
MPM session id proves native framework session identity or authenticates
the agent. There is no framework session-binding storage in this slice.

### 4.7 One consistent snapshot

The orientation rows, the project liveness and the outstanding
correspondence count are read inside **one** transaction, so a concurrent
configuration change cannot produce a mixed answer — an orientation from
before the change and a count from after it.

## 5. Surfaces

### 5.1 CLI

```
mpm orientation configure --agent <label> --project <cpj-id> --address <addr>
                          [--current] [--json]
mpm orientation list [--agent <label>] [--limit N] [--json]
mpm orientation revoke  --agent <label> --project <cpj-id> [--json]
mpm orientation resolve [--agent <label>] [--project <cpj-id>]
                        [--address <addr>] [--session-id <id>] [--json]
```

The human form of `resolve` prints the identity, project, address,
outstanding count and the exact retrieval instruction, or the typed
refusal.

**There is no `GTFO` sentinel on this surface.** That convention belongs to
`mpm pigeonhole check` only. Reusing it here would make a refusal look
like an empty mailbox.

### 5.2 MCP

One new tool, `mpm_orientation`, with one action, `resolve`. There is no
`configure`, no `revoke`, no `list` and no other write action, and no
payload field — including a `confirm` field — can create or change an
orientation. Unknown parameters and wrong scalar types are refused in the
same typed vocabulary.

The MCP result and the CLI `--json` result are the **same object**:
`TestOrientationCLIMCPParity` compares them byte for byte, for a success
and for a refusal.

The ten existing `mpm_pigeonhole` operations are unchanged.

### 5.3 Wake context

The full wake context gains one typed field:

```json
"orientation": {
  "status": "ok",
  "checked": true,
  "agent_id": "charlie",
  "project_id": "cpj-f2fe1ca0fc4475d6",
  "address": "charlie",
  "project_live": true,
  "project_source": "explicit_current",
  "unacknowledged": 1,
  "candidates": [],
  "candidates_truncated": false,
  "retrieve": {"tool": "mpm_pigeonhole", "action": "check",
               "params": {"project_id": "cpj-f2fe1ca0fc4475d6", "address": "charlie"}}
}
```

The status distinguishes **missing context**, **successful resolution**,
**typed refusal**, **operational resolution failure**
(`resolution_failed`) and **budget-induced omission**
(`budget_omitted`, with `truncated: true`). A shed or failed resolution is
therefore never reported as an empty mailbox: `checked` is true only for a
resolution that actually happened.

- the field is ALWAYS present;
- the `pigeonholes` field contract is **unchanged** — it remains
  `checked:false` unless a caller supplies the explicit project/address
  pair, and orientation never repopulates it;
- the **compact projection is unchanged** and does not carry orientation;
- the 32 KB budget is preserved. `orientation` is the **first** shed tier,
  because it is entirely recoverable through the resolver. The shed field
  says how: `reason` names `mpm orientation resolve`;
- the human `mpm wake` renders one orientation line.

### 5.4 The wake lifecycle is unchanged

Orientation introduces **no** new handoff consumption. The read-only
gather path still leaves the handoff unread and the consuming path still
delivers it exactly once
(`TestWakeOrientationIsNonConsuming`). Orientation itself is a pure read:
it writes no row, marks nothing read, acknowledges nothing, claims no
assignment and allocates no session.

## 6. Framework-neutral launch context

The resolver is MPM core. It knows nothing about the caller.

| arrangement | how the context reaches the resolver |
|---|---|
| standalone CLI | `MPM_AGENT_ID` in the launch environment, or an explicit `--agent` |
| `mpm call` | the `agent_id` parameter, or the launch environment |
| the running MCP server | the `agent_id` parameter, or the launch environment |
| OpenCode integration | the launch environment (`MPM_AGENT_ID`, `MPM_AGENT_PROJECT`); the adapter does not derive the logical agent from `mpm-worker`, `ctx.sessionID`, the model or the git remote |

**The launch environment is a PROCESS-level fact.** An MCP server that
serves several clients shares one process environment, so the environment
fallback describes *that process*, not the client that happens to be
connected. A per-client identity is therefore never available through the
environment.

Where per-client context matters, the caller must pass `agent_id`
explicitly, or the process must be launched with the correct variables for
that one logical agent. One connecting client's identity is never derived
from another client's most recent call: the resolver does not read the
per-call attribution label at all.

Scenario D demonstrates the framework independence: the same logical agent
resolves to the same orientation under three different framework/model
launch environments, and two distinct agents resolve concurrently in
separate processes against the same substrate.

**The operator's chosen conversational workflow is the simple opt-in form.**
No environment variables are needed: at session start the operator says
"You are Charlie", and the agent calls `mpm_orientation` with
`action=resolve` and `agent_id=charlie` (or
`mpm orientation resolve --agent charlie --json` on the CLI). It keeps the
successfully resolved project and address for the current session and
uses the returned retrieval parameters when asked to "Check". A refusal
is reported and clarified; the agent never configures, revokes or infers
an identity from unrelated conversation. The operator's statement is
explicit context, not automatic identity inference by the substrate.

HAL is unchanged.

## 7. Restore and compatibility

- a backup/restore round trip preserves the orientation rows and the
  correspondence, and the **restored configuration resolves** — SQL
  integrity alone is not the contract
  (`TestOrientationBackupRestoreRoundTrip`);
- a pre-003 dump restores, and the next open applies the migration
  (`TestOrientationRestoreOfAPre003DumpThenMigration`);
- an orphaned orientation row is refused by the restore's foreign-key
  check (`TestOrientationRestoreRefusesAnOrphanOrientation`);
- the table is absent from `BaseTables` and therefore from the shared
  schema.

### 7.1 Previous-binary compatibility (measured, disposable copies)

Measured with the canonical parent revision `6f4e6030…` built as a
separate binary (`evidence/bin/mpm-previous`) and run against **copies** of
a disposable workspace. Reproduce with
`MPM_PREVIOUS_BINARY=<path> go test -run TestOrientationPreviousBinaryCompatibility`.

| measurement | result |
|---|---|
| the previous binary answers `mpm orientation resolve` | **no** — `unknown command 'orientation'` (rc=1) |
| the previous binary reads the correspondence in the migrated database | **yes** — `pigeonhole check` returns the seeded message (rc=0) |
| the previous binary writes the migrated database | **yes** — `pigeonhole send` succeeds (rc=0) |
| the current binary then opens and resolves that database | **yes** — the orientation still resolves |
| the previous binary's dump carries `agent_orientations` | **yes** — 171,761 bytes |
| the previous binary restores a **new-format** dump | **refused** — `Restore rejected (unsafe dump): statement 100: CREATE on unknown table: AGENT_ORIENTATIONS` (rc=1) |
| the previous binary restores a **pre-003** dump | **yes** (rc=0) |
| the current binary restores the pre-003 dump, then migrates | **yes** — the table and the sentinel are back and the resolver works |

**Runtime-only rollback is safe.** The previous binary ignores the table it
does not know and carries on with the correspondence.

**Destructive restoration of a new-format dump is NOT safe**, and it fails
closed: the restore validator refuses the unknown table. The target binary
owns that path. This is measured, not assumed.

## 8. Acceptance scenarios

All of them use independent OS processes and disposable file-backed
databases. They are subprocess-level tests: they do **not** claim a real
model or framework execution.

| scenario | what it proves |
|---|---|
| A — historical correspondence | alpha and charlie exchange a request, an acknowledgement, a correlated reply and a second acknowledgement; both inboxes end empty; FRESH processes that know only `MPM_AGENT_ID` resolve and reconstruct the conversation without a retained message id, project id or address |
| B — outstanding correspondence | a second, distinct request is left unacknowledged; a FRESH process with only `MPM_AGENT_ID=charlie` resolves the mailbox and discovers it through the **returned retrieval parameters**; neither the resolution nor the discovery reads or acknowledges it |
| C — ambiguity and configuration lifecycle | current switching, multiple projects, explicit selection, revocation, withdrawal, address conflicts and reactivation, with the specified typed refusals and no silent fallback |
| D — framework independence | the same logical agent resolves identically under three framework/model launch environments; two distinct agents resolve concurrently in separate processes |
| E — non-consumption | a fingerprint of the correspondence, assignment, attempt, lease, wake, handoff, orientation and knowledge tables is identical before and after resolving through the CLI, through the MCP surface and through the non-consuming wake path |

## 9. Limitations

- The launch environment is process-level. A multi-client server needs an
  explicit `agent_id` per call, or one process per logical agent.
- Orientation is workspace-local. A stale workspace yields stale
  orientation; that interaction is identified and not solved here.
- There is no project-name resolver and no mapping from OpenCode's
  lifecycle `MPM_PROJECT_ID` or git remote to a `cpj-` project.
- There is no cryptographic identity and no confidentiality claim. The
  agent label and the address are caller-supplied labels in the
  single-operator trust domain.
- There is no framework session-binding subsystem. The session assertion
  is a consistency check, not an identity proof.
- The `mpm_orientation` MCP tool is exposed on the full registry surface.
  Whether it belongs on the compact three-tool surface is a separate
  question and was not changed here.
- There is no live-framework exercise. Only a later exercise with real
  framework sessions and recorded native session ids can support a
  native-session continuity claim.

## 10. File map

| file | role |
|---|---|
| `internal/core/migration_agent_orientation.go` | the table, the indexes, the sentinel |
| `internal/core/orientation.go` | the canonical resolver and the typed vocabulary |
| `internal/core/orientation/store.go` | the operator-only configure/list/revoke store |
| `internal/core/tools/handlers_orientation.go` | the read-only MCP surface |
| `cmd/mpm/orientation_cmds.go` | the CLI namespace |
| `internal/core/wake_context.go` | the typed wake field and its shed tier |
| `cmd/mpm/handlers_session.go` | the human orientation line |
| `internal/core/sql_dump_validator.go` | the canonical restore allow-list |
| `cmd/mpm/cli_options_registry.go` | the router's option vocabulary |
| `docs/dev/pigeonholes-003.md` | this document |
