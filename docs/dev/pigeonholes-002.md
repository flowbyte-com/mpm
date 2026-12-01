# Pigeonholes 002 — correspondence history and conversation traversal

**Status:** implemented on `feat/pigeonholes-002`, awaiting independent review.
**Design of record:** issue #258 comment `7314938263`.
**Baseline:** `189eb99f15dd44d7fa3ef047506f2733eb7e54a2` (tree `a3aac492…`).
**Predecessor:** Pigeonholes 001 (`pigeonholes_v1`, PR #272).

## 1. What this slice adds

Four **query-only** operations over the existing `pigeonhole_messages` rows:

| Operation | Question it answers |
|---|---|
| `sent` | What did I send, and has the recipient read/acknowledged it? |
| `history` | What addressed mail have I already acknowledged? |
| `show` | What exactly did I send? (full body, sender-only) |
| `conversation` | What is the whole thread around this message? |

They close the three gaps the live correspondence exercise exposed: a sender
could not retrieve a sent message, an acknowledged message disappeared from
discovery, and `reply_to` had no traversal surface.

Nothing here creates an assignment, claims a lease, creates an attempt,
approves a merge, launches a runtime or schedules a wake.

## 2. Storage: index-only

No table, no column, no new entity. The delta is one sentinel migration,
`pigeonholes_history_v1`, adding two indexes:

```sql
CREATE INDEX IF NOT EXISTS idx_pigeonhole_sent
    ON pigeonhole_messages(project_id, sender, created_at, id);

CREATE INDEX IF NOT EXISTS idx_pigeonhole_acknowledged
    ON pigeonhole_messages(project_id, recipient, created_at, id)
    WHERE acknowledged_at IS NOT NULL;
```

`idx_pigeonhole_sent` serves the descending `sent` page without a temporary
B-tree. `idx_pigeonhole_acknowledged` is partial because `history` is exactly
the acknowledged subset; `check` keeps `idx_pigeonhole_outstanding` for the
unacknowledged subset. No conversation index is added: the existing
`idx_pigeonhole_reply` serves the recursive step and the remaining sort is
over the bounded thread, not the table.

The DDL is SHA-256 pinned by `TestPigeonholesHistoryDDLIsByteIdentical`.
`TestPigeonholesHistoryMigrationIsAtomic` proves the DDL and the sentinel
share one transaction (an injected sentinel failure rolls the indexes back),
and `TestPigeonholesHistorySentinelGatesTheDDL` pins the sentinel-last
contract from the other direction.

## 3. Operation contracts

### `sent`

`project_id`, `address`; optional `limit` (default 20, max 100), `cursor`.
Newest first: `ORDER BY created_at DESC, id DESC`. Each envelope carries
`id, recipient, subject, created_at, reply_to, read_at, read_by,
acknowledged_at, acknowledged_by` — **no body and no reference**. Status is
derived, never stored twice: delivery is the commit (`created_at`), unread is
`read_at IS NULL`, acknowledged is `acknowledged_at IS NOT NULL`. Acknowledged
without read is a valid state and shows `read_at: null`.

### `history`

`project_id`, `address`; optional `limit`, `cursor`. The acknowledged subset
of incoming mail, newest first, including acknowledged-without-read rows.
`check` and `history` are disjoint by acknowledgement state.

### `show`

`message_id`, `address`; **sender-only**, non-consuming. Returns the full
original message. A recipient calling `show` gets `pigeonhole_not_found`:
incoming bodies stay behind `read`, which records first-read attribution.
`show` never updates read/ack fields.

### `conversation`

`message_id`, `address`; optional `limit` (default 50, max 100), `cursor`.
Returns a flat, chronological page of the thread rooted at the discovered
root. Envelopes only — no body/reference. Each row carries `reply_to` and
`depth`; branches are parent links, not nested arrays.

Page one covers the root's connected thread, not the focus's suffix. The
focus may not be on page 1; `focus_on_page` says whether it is. `root_id` is
authoritative and stable across pages.

## 4. Traversal integrity

Root discovery follows `reply_to` upward from the focus. At every step:

- the focus must be visible to the caller (sender or recipient), else
  `pigeonhole_not_found`;
- the parent must exist, else `pigeonhole_malformed_history`;
- the parent must be in the same project, else malformed;
- **the parent must reverse the child's sender and recipient** (the Reply
  contract), else malformed;
- a repeated id is a cycle, else malformed;
- more than 128 ancestors is `pigeonhole_history_too_deep`.

Descendant expansion applies the same project and reversal checks to every
child. A conversation page is refused as a whole if any traversed row is
malformed or outside the participant pair; there is no partial page that
hides a bad row.

Self-addressed correspondence is valid: `{alpha}` reverses to itself, and a
nonparticipant is still refused.

Root discovery, graph validation and page construction run inside one
read-only snapshot (a deferred transaction that only SELECTs and is always
rolled back).

Child enumeration carries **no per-parent ORDER BY**. The reply index
returns children in index order and stops at the remaining-budget `LIMIT`;
the complete validated node set is sorted chronologically once, in
`Conversation`. A per-parent `ORDER BY` was removed in the B1 remediation
because SQLite built a temporary B-tree over the parent's entire fan-out
before applying the limit, so enumeration work grew with fan-out even
though the returned row count did not (see §11).

## 5. Resource bounds and ordering

Three independent bounds, deliberately not conflated:

| Symptom | Answer |
|---|---|
| Page was cut by `limit` | `truncated: true`, `next_cursor` set |
| Thread is deeper than 128 | `depth_limited: true` (page still valid) |
| More than 128 ancestors | `pigeonhole_history_too_deep` |
| Thread exceeds 10,000 nodes | `pigeonhole_history_too_large` |
| Graph is broken | `pigeonhole_malformed_history` |

The node budget constrains expansion, not an already-materialised result: the
child query is `LIMIT remaining+1`, and a result larger than the remaining
budget refuses the page. 10,000 rows including the root.

Ordering:

- `sent`, `history`: `(created_at DESC, id DESC)`.
- `conversation`: `(created_at ASC, id ASC)`.
- `check`: unchanged `(created_at ASC, id ASC)`.

The id is the stable tie-breaker. A conversation is therefore chronological,
not parent-first: equal-second timestamps or a clock change can put a parent
after its child. `root_id` and `reply_to` remain correct.

Cursors are base64url of `<kind>:<created_at>:<id>`, scoped to `sent`,
`history` or `conversation`; a cursor presented to another operation is
`pigeonhole_invalid`. The `check` cursor keeps its original untagged format.
Cursors are **positions**, not authenticated tokens and not frozen snapshots:
new descending rows do not appear on a later `sent`/`history` page, and new
ascending rows may appear on a later `conversation` page (a fresh first page
sees both).

Every page re-runs root discovery and the bounded full traversal, because a
page must not hide a malformed row outside the window it slices. The repeated
work is bounded by 128 ancestors and 10,000 nodes.

## 6. Refusals

Existing codes are unchanged: `pigeonhole_invalid`, `pigeonhole_not_found`,
`pigeonhole_conflict`, `pigeonhole_withdrawn`. Three traversal codes are
added: `pigeonhole_malformed_history`, `pigeonhole_history_too_deep`,
`pigeonhole_history_too_large`.

`sent`/`history` distinguish an unknown project (`pigeonhole_not_found`) from
an existing empty project (successful empty page). Withdrawn projects remain
readable with `project_live: false`; new `send`/`reply` are still refused.
`check` keeps its legacy unknown-project behaviour: this slice does not
remediate the Pigeonholes 001 interface.

## 7. Human output and `GTFO`

`check` with an empty human inbox still prints exactly `GTFO`. The new views
are not inboxes and print explicit prose:

- `No sent correspondence.`
- `No acknowledged correspondence.`
- `No messages in this conversation.`

JSON and MCP always return typed arrays and never the sentinel. `sent` lines
show recipient, derived status (`unread`/`read`/`acknowledged`), subject and
time; `history` shows sender, acknowledgement time and subject; `conversation`
indents by depth and shows `sender → recipient`.

## 8. Evidence

All tests use disposable file-backed databases; production correspondence is
never read or written.

- `internal/core/pigeonhole/history_test.go` — principal scenario,
  non-consumption (row snapshots + no assignment/wake/handoff rows), sent
  status, acknowledged-without-read, scope refusals, withdrawn projects.
- `internal/core/pigeonhole/history_traversal_test.go` — branching,
  middle-focus root discovery, non-monotonic timestamps, equal-second
  pagination, focus on a later page, stable pagination, concurrent append,
  cursor scope, depth bound, wide-conversation budget refusal, malformed
  graph (missing parent, cross-project, participant mismatch, cycle, missing
  project), self-addressed, envelope-only projection, query plans.
- `internal/core/migration_pigeonholes_history_test.go` — DDL hash,
  idempotency, atomicity, sentinel gating, inventory.
- `internal/core/tools/pigeonhole_tools_test.go` — MCP surface parity.
- `cmd/mpm/pigeonhole_history_test.go` — cross-process reconstruction (12
  steps, independent OS processes, ids discovered rather than retained),
  empty prose/`GTFO`, CLI/MCP parity, fresh-bootstrap indexes.
- `cmd/mpm/pigeonhole_history_restore_test.go` — new-format backup/restore,
  pre-002 dump restore then migration.

Query plans on a seeded disposable database: `sent` uses
`idx_pigeonhole_sent` with no `TEMP B-TREE`; `history` uses
`idx_pigeonhole_acknowledged` with no `TEMP B-TREE`; conversation uses
`idx_pigeonhole_reply`; `check` still uses `idx_pigeonhole_outstanding`.

## 9. Previous-binary compatibility (measured, disposable copies)

The migration is index-only, so the previous installed binary (`189eb99f`)
was built separately and exercised on discarded copies:

- **Runtime:** the old binary opened a database carrying both new indexes and
  the `pigeonholes_history_v1` sentinel, and performed `address`, `check`,
  `read` and `send` successfully. The indexes survived its writes.
- **Restore:** the old binary restored a new-format dump containing the two
  `CREATE INDEX` statements and the sentinel row. It then opened the restored
  database and read correspondence normally.
- **Reverse direction:** the new binary reads rows written by the old binary
  and traverses them.

No runtime or restore incompatibility was observed. The old binary cannot use
the four new actions (it does not know them), which is expected.

## 10. Limitations

- No authenticated identity: addresses are caller-supplied labels.
- No delivery state beyond the commit; there is no `delivered_at` column.
- No conversation index; the thread sort is bounded, not indexed.
- Cursors are not authenticated and not thread-scoped: a valid conversation
  cursor from another thread slices at that keyset position.
- No deletion, TTL, archive, search or body retrieval through the new views.
- The deferred MCP fixture flake (`d01c8fbb8a6ee8e1`) is untouched.
- N1 (deferred): once `pigeonholes_history_v1` has been applied, an index
  that later goes missing is not repaired, because the sentinel gates the
  whole delta. This is the existing migration policy, not a Pigeonholes 002
  behaviour, and it is deliberately unchanged.
- The four operations and their cursor helpers live in
  `internal/core/pigeonhole/history.go`; `store.go` (the Pigeonholes 001
  lifecycle service) is unchanged except for nothing at all. The published
  proposal's "expected file scope" named `store.go`; this is the layout that
  was actually implemented.

## 11. B1 remediation — bounded child enumeration

The rejected head (`537d8725`) selected children with
`WHERE reply_to = ? ORDER BY created_at ASC, id ASC LIMIT ?`. The
`idx_pigeonhole_reply` index satisfied the predicate but not the ordering,
so SQLite examined the parent's **entire** fan-out into a temporary B-tree
before applying `LIMIT`. The 10,000-node budget bounded returned rows, not
enumeration work.

Measured with `set_progress_handler` on the exact shipped SQL (disposable
database, `LIMIT=1`): 1,000 children = 9,000 VM steps; 5,000 = 45,000;
20,000 = 180,000; 50,000 = 450,000. At the production `LIMIT=10001`,
50,000 children cost 858,000 steps.

The correction removes the redundant `ORDER BY`; the final `sort.Slice` in
`Conversation` already orders the validated node set by
`(created_at, id)`. The index now terminates the scan at the limit:

| children | LIMIT | rejected steps | corrected steps |
|---|---|---|---|
| 1,000 | 1 | 9,000 | 0 (<1,000) |
| 5,000 | 1 | 45,000 | 0 (<1,000) |
| 20,000 | 1 | 180,000 | 0 (<1,000) |
| 50,000 | 1 | 450,000 | 0 (<1,000) |
| 50,000 | 10,001 | 858,000 | 160,000 (limit-bound) |

No index, migration, schema or response-ordering change was required.
`TestHistoryQueryPlans` now fails if the child plan reintroduces a temporary
B-tree, and the acceptance suite pins the exact 10,000/10,001 budget
boundary, cross-branch exhaustion, and a malformed descendant outside the
first page.
