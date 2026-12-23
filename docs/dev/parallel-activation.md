# Parallel activation

The default remains one session. No target, recipient, workspace or launch
permission is added by this change. To pilot two simultaneous sessions,
provision separate operator-owned worktrees with distinct canonical paths
and verified project bindings, check the agent orientations and recipient
list, and explicitly arm with a maximum of two in flight. Keep the existing
60-second minimum start interval. A queue of two allows two requests to
wait. The queue limit and the lifetime budget are separate constraints.

The daemon runs one coordinator pass at a time. It reconciles the ledger,
claims under the existing database transaction, registers occupancy and
marks each request running before handing execution and settlement to
a worker. The launch count in the pass report means dispatch, not success.
Check terminal receipts and matching replies for actual results.

Busy targets, addresses and equal or nested workspace paths serialize in the
scheduler worker barrier. In addition, activation launch-config validation
refuses equal, nested or aliased workspace paths across configured targets,
so production cannot arm two targets on one writable checkout. The barrier
remains defense-in-depth for direct scheduler seams and already-loaded state.
The directory check uses canonical path names. It cannot detect bind mount
aliases or shared files outside the worktree. Never point different agents
at aliases of one writable checkout. Linked worktrees share Git metadata,
so keep branch names separate and coordinate merges centrally. The
generalized reversible explicit target registration and multi-session pilot
runbook is
[`rcn-003b3-bravo-delta-provisioning.md`](rcn-003b3-bravo-delta-provisioning.md).
The current armed cap remains 2; a six-agent/three-lane pilot at an explicitly
approved cap 3 requires separate operator approval.

Each worker keeps the scheduler cancellation context. The next pass reaps
finished workers before reconciliation. Sessions owned by this process
are excluded from recovery probes until settlement completes. After a
restart, parallel dispatch waits for outstanding scheduler attempts and
occupancy with unknown workspace provenance to resolve through the existing
recovery protocol. Ambiguous outcomes never authorise automatic retries.
On shutdown, the daemon waits for the coordinator and then the workers
before releasing the database and singleton lock.
