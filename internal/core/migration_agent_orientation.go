// migration_agent_orientation.go — Pigeonholes 003: the durable,
// operator-configured relation between a logical agent label and a
// (project, project-scoped address) pair.
//
// ONE additive table, one sentinel. The DDL is transcribed from the
// approved design (issue #258 comment 7340654302, §4) with ONE deliberate
// amendment, recorded below, and its SHA-256 is pinned by
// TestAgentOrientationDDLIsByteIdentical so the storage cannot drift from
// the proposal without failing the build.
//
// WHAT THIS TABLE IS:
//
//	One row per (logical agent label, project). It records where an agent
//	is oriented: which project it belongs to and which project-scoped
//	pigeonhole address it uses there. It is NOT an agent registry: there
//	are no credentials, roles, permissions, capabilities, framework ids,
//	session ids, models, providers or hierarchy columns. The label is a
//	caller-supplied label in the existing single-operator trust domain.
//
// WHY A MIGRATION AND NOT BaseTables:
//
//	BaseTables is the slice attachShared propagates into the
//	cross-workspace `shared` schema. Orientation is workspace-local:
//	broadcasting it would leak one workspace's agent→mailbox mapping into
//	every workspace that reads the shared store. It also carries a
//	foreign key to `projects`, which exists only in the local schema.
//
// THE SENTINEL IS WRITTEN LAST, ON PURPOSE:
//
//	The DDL and the sentinel share the fatal migration transaction in
//	db.go. A sentinel written first would claim a delta that a later
//	failure could roll back — the database would then skip the table
//	forever. Written last, the sentinel exists iff the table does.
//	CREATE ... IF NOT EXISTS makes a retry safe.
//
// ADDRESS CONTINUITY — THE ONE AMENDMENT TO THE PROPOSAL:
//
//	The proposal's §4 index list carried
//
//	    CREATE UNIQUE INDEX idx_agent_orientation_live_address
//	        ON agent_orientations(project_id, address) WHERE withdrawn_at IS NULL;
//
//	That index covers only LIVE rows, so revoking an orientation would
//	release the address and another logical agent could silently acquire
//	a mailbox that already holds the first agent's historical
//	correspondence. The approved clarification (issue #258, Pigeonholes
//	003 implementation brief) requires the opposite: a configured
//	project/address pair stays bound to its ORIGINAL logical agent even
//	after revocation. The index below therefore covers RETAINED rows —
//	every row, live or withdrawn — so ownership survives withdrawal:
//
//	    CREATE UNIQUE INDEX idx_agent_orientation_address
//	        ON agent_orientations(project_id, address);
//
//	Reactivation restores the original address on the original row; it
//	never creates a second owner. Explicit mailbox transfer, aliasing and
//	address renaming are out of scope: they would need a different
//	ownership model and are deliberately not silently available.
package internal

import (
	"database/sql"
	"fmt"
	"time"
)

// agentOrientationDDL is the approved Pigeonholes 003 storage. Do not
// reformat it: TestAgentOrientationDDLIsByteIdentical pins its SHA-256.
const agentOrientationDDL = `CREATE TABLE IF NOT EXISTS agent_orientations (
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
    ON agent_orientations(project_id);`

// MigrateAgentOrientation creates agent_orientations and its indexes.
//
// It MUST be called inside the fatal migration transaction in db.go,
// after MigrateContinuityProjectModel (the projects foreign key) and
// after MigratePigeonholesHistory (the correspondence table the address
// refers to).
func MigrateAgentOrientation(tx *sql.Tx) error {
	const sentinel = "agent_orientation_v1"

	var applied int
	if err := tx.QueryRow(
		`SELECT COUNT(*) FROM schema_migrations WHERE id = ?`, sentinel,
	).Scan(&applied); err != nil {
		return fmt.Errorf("check %s sentinel: %w", sentinel, err)
	}
	if applied > 0 {
		return nil
	}

	if _, err := tx.Exec(agentOrientationDDL); err != nil {
		return fmt.Errorf("create agent_orientations: %w", err)
	}

	// The sentinel is written LAST so an injected failure rolls the DDL
	// back with it.
	if _, err := tx.Exec(
		`INSERT OR IGNORE INTO schema_migrations (id, applied_at) VALUES (?, ?)`,
		sentinel, time.Now().Unix(),
	); err != nil {
		return fmt.Errorf("record %s sentinel: %w", sentinel, err)
	}
	return nil
}
