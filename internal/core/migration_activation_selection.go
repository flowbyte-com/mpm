// migration_activation_selection.go — issue #317: durable model/variant
// selection provenance for the existing activation ledger.
//
// The S1 DDL is pinned unchanged. This additive migration adds nullable-free
// TEXT DEFAULT ” columns so pre-existing rows remain readable and behave as
// legacy/default selections. No new table, registry, service or authority is
// introduced; the columns are metadata bound to the exact request/attempt.
package internal

import (
	"database/sql"
	"fmt"
	"time"
)

// migrationActivationSelectionStatements appends the selection provenance
// columns to the existing activation_requests/activation_attempts tables.
// Each statement is additive and idempotent under the sentinel below.
var migrationActivationSelectionStatements = []string{
	`ALTER TABLE activation_requests ADD COLUMN requested_model TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE activation_requests ADD COLUMN requested_variant TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE activation_requests ADD COLUMN selected_model TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE activation_requests ADD COLUMN selected_variant TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE activation_requests ADD COLUMN effective_model TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE activation_requests ADD COLUMN effective_variant TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE activation_attempts ADD COLUMN selected_model TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE activation_attempts ADD COLUMN selected_variant TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE activation_attempts ADD COLUMN effective_model TEXT NOT NULL DEFAULT ''`,
	`ALTER TABLE activation_attempts ADD COLUMN effective_variant TEXT NOT NULL DEFAULT ''`,
}

const activationSelectionSentinelID = "activation_selection_v1"

// MigrateActivationSelection adds the additive selection provenance columns.
// It MUST run inside the fatal migration transaction after MigrateActivation
// and MigrateActivationOccupancy.
func MigrateActivationSelection(tx *sql.Tx) error {
	var applied int
	if err := tx.QueryRow(
		`SELECT COUNT(*) FROM schema_migrations WHERE id = ?`, activationSelectionSentinelID,
	).Scan(&applied); err != nil {
		return fmt.Errorf("check %s sentinel: %w", activationSelectionSentinelID, err)
	}
	if applied > 0 {
		return nil
	}
	for _, stmt := range migrationActivationSelectionStatements {
		if _, err := tx.Exec(stmt); err != nil {
			return fmt.Errorf("activation selection migration: %w", err)
		}
	}
	if _, err := tx.Exec(
		`INSERT OR IGNORE INTO schema_migrations (id, applied_at) VALUES (?, ?)`,
		activationSelectionSentinelID, time.Now().Unix(),
	); err != nil {
		return fmt.Errorf("record %s sentinel: %w", activationSelectionSentinelID, err)
	}
	return nil
}
