// migration_activation_occupancy.go — RCN-003B3 S2 occupancy prerequisite.
//
// A narrow, local-only table that records the operator-registered runtime
// address occupied by one exact owner/session. It is deliberately separate
// from the S1 ledger DDL (whose stability test pins it byte-for-byte) and
// carries no assignment, lease, process or time-derived authority: the
// epoch comes from activation_epochs, the address from the project-qualified
// orientation resolver, and liveness from an injected evidence probe.
package internal

import (
	"database/sql"
	"fmt"
	"time"
)

// activationOccupancyDDL is pinned by TestActivationOccupancyDDLIsStable.
const activationOccupancyDDL = `CREATE TABLE IF NOT EXISTS activation_occupancy (
    id               TEXT PRIMARY KEY NOT NULL
                       CHECK (typeof(id) = 'text' AND id GLOB 'occ-*'
                              AND length(id) = 20
                              AND substr(id, 5) NOT GLOB '*[^0-9a-f]*'),
    project_id       TEXT NOT NULL REFERENCES projects(id) ON DELETE RESTRICT,
    target           TEXT NOT NULL
                       CHECK (typeof(target) = 'text'
                              AND length(CAST(target AS BLOB)) BETWEEN 1 AND 64),
    address          TEXT NOT NULL
                       CHECK (typeof(address) = 'text'
                              AND length(CAST(address AS BLOB)) BETWEEN 1 AND 128),
    owner            TEXT NOT NULL
                       CHECK (typeof(owner) = 'text'
                              AND length(CAST(owner AS BLOB)) BETWEEN 1 AND 128),
    native_session_id TEXT NOT NULL
                       CHECK (typeof(native_session_id) = 'text'
                              AND length(CAST(native_session_id AS BLOB)) BETWEEN 1 AND 128),
    idempotency_key  TEXT NOT NULL
                       CHECK (typeof(idempotency_key) = 'text'
                              AND length(CAST(idempotency_key AS BLOB)) BETWEEN 1 AND 128),
    epoch            INTEGER NOT NULL CHECK (epoch >= 1),
    state            TEXT NOT NULL DEFAULT 'occupied'
                       CHECK (state IN ('occupied','released','stale_released')),
    reason           TEXT NOT NULL DEFAULT ''
                       CHECK (length(CAST(reason AS BLOB)) <= 128),
    created_at       INTEGER NOT NULL CHECK (typeof(created_at) = 'integer'),
    released_at      INTEGER,
    UNIQUE (project_id, idempotency_key)
);
CREATE UNIQUE INDEX IF NOT EXISTS activation_occupancy_live
    ON activation_occupancy(project_id, address) WHERE state = 'occupied';
CREATE INDEX IF NOT EXISTS activation_occupancy_history
    ON activation_occupancy(project_id, target, created_at);
`

// MigrateActivationOccupancy creates the occupancy record. It MUST run inside
// the fatal migration transaction, after MigrateActivation (the epoch source).
func MigrateActivationOccupancy(tx *sql.Tx) error {
	const sentinel = "activation_occupancy_v1"
	var applied int
	if err := tx.QueryRow(
		`SELECT COUNT(*) FROM schema_migrations WHERE id = ?`, sentinel,
	).Scan(&applied); err != nil {
		return fmt.Errorf("check %s sentinel: %w", sentinel, err)
	}
	if applied > 0 {
		return nil
	}
	if _, err := tx.Exec(activationOccupancyDDL); err != nil {
		return fmt.Errorf("create activation occupancy: %w", err)
	}
	if _, err := tx.Exec(
		`INSERT OR IGNORE INTO schema_migrations (id, applied_at) VALUES (?, ?)`,
		sentinel, time.Now().Unix(),
	); err != nil {
		return fmt.Errorf("record %s sentinel: %w", sentinel, err)
	}
	return nil
}
