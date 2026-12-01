// migration_pigeonholes_history.go — Pigeonholes 002: the index-only
// migration behind the correspondence history and conversation views.
//
// NO TABLE, NO COLUMN. Sent, acknowledged and conversation views are
// projections of the existing pigeonhole_messages columns. The only
// storage delta is two indexes:
//
//	idx_pigeonhole_sent          — (project_id, sender, created_at, id)
//	idx_pigeonhole_acknowledged  — (project_id, recipient, created_at, id)
//	                               WHERE acknowledged_at IS NOT NULL
//
// Both order exactly as their page query reads, so the query planner can
// walk the index instead of filtering from a project scan and sorting
// into a temporary B-tree. The acknowledged index is partial because
// history is exactly the acknowledged subset; the outstanding index from
// Pigeonholes 001 already covers the unacknowledged subset.
//
// WHY A SEPARATE SENTINEL:
//
//	Pigeonholes 001's `pigeonholes_v1` already records its table and
//	indexes. An existing database must gain these two indexes without
//	re-running (or appearing to re-run) the table DDL, so the delta is
//	recorded under `pigeonholes_history_v1`.
//
// THE SENTINEL IS WRITTEN LAST, ON PURPOSE:
//
//	The DDL and the sentinel share the fatal migration transaction in
//	db.go. A sentinel written first would claim a delta that a later
//	failure could roll back — the database would then skip the indexes
//	forever. Written last, the sentinel exists iff the indexes do.
//	CREATE INDEX IF NOT EXISTS makes a retry safe.
//
// LOCAL-ONLY:
//
//	No BaseTables change. CanonicalMPMSchema is unchanged because no
//	table is added. Correspondence is never broadcast into the shared
//	schema.
package internal

import (
	"database/sql"
	"fmt"
	"time"
)

// pigeonholesHistoryDDL is the approved Pigeonholes 002 index delta. Do
// not reformat it: TestPigeonholesHistoryDDLIsByteIdentical pins its
// SHA-256.
const pigeonholesHistoryDDL = `CREATE INDEX IF NOT EXISTS idx_pigeonhole_sent
    ON pigeonhole_messages(project_id, sender, created_at, id);

CREATE INDEX IF NOT EXISTS idx_pigeonhole_acknowledged
    ON pigeonhole_messages(project_id, recipient, created_at, id)
    WHERE acknowledged_at IS NOT NULL;`

// MigratePigeonholesHistory adds the two history indexes.
//
// It MUST be called inside the fatal migration transaction in db.go,
// immediately after MigratePigeonholes (the table it indexes).
func MigratePigeonholesHistory(tx *sql.Tx) error {
	const sentinel = "pigeonholes_history_v1"

	var applied int
	if err := tx.QueryRow(
		`SELECT COUNT(*) FROM schema_migrations WHERE id = ?`, sentinel,
	).Scan(&applied); err != nil {
		return fmt.Errorf("check %s sentinel: %w", sentinel, err)
	}
	if applied > 0 {
		return nil
	}

	if _, err := tx.Exec(pigeonholesHistoryDDL); err != nil {
		return fmt.Errorf("create pigeonhole history indexes: %w", err)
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
