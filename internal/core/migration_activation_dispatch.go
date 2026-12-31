// migration_activation_dispatch.go — scheduler-observed dispatch blocker
// observation on queued activation requests.
//
// The scheduler's global untracked barrier depends on its in-process live
// worker map, which a read-only status/dashboard projection cannot reconstruct
// from database rows without inventing worker ownership. Persist the actual
// deferral reasons that are not derivable from durable ledger state
// (occupancy_unknown and workspace_busy), together with the blocking session,
// so status/dashboard can consume the scheduler's real observation. The pinned
// S1/S2 DDL is untouched; legacy rows keep empty defaults.
package internal

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

const activationDispatchSentinelID = "activation_dispatch_observation_v1"

// MigrateActivationDispatch adds the additive scheduler-dispatch observation
// columns. It MUST run inside the fatal migration transaction after
// MigrateActivationDiagnostics.
func MigrateActivationDispatch(tx *sql.Tx) error {
	ctx := context.Background()
	var applied int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM schema_migrations WHERE id = ?`, activationDispatchSentinelID,
	).Scan(&applied); err != nil {
		return fmt.Errorf("check %s sentinel: %w", activationDispatchSentinelID, err)
	}
	if applied > 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE activation_requests ADD COLUMN dispatch_reason TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("activation dispatch migration (activation_requests.dispatch_reason): %w", err)
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE activation_requests ADD COLUMN dispatch_blocker_session TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("activation dispatch migration (activation_requests.dispatch_blocker_session): %w", err)
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE activation_requests ADD COLUMN dispatch_blocker_receipt TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("activation dispatch migration (activation_requests.dispatch_blocker_receipt): %w", err)
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE activation_requests ADD COLUMN dispatch_observed_at INTEGER NOT NULL DEFAULT 0`); err != nil {
		return fmt.Errorf("activation dispatch migration (activation_requests.dispatch_observed_at): %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO schema_migrations (id, applied_at) VALUES (?, ?)`,
		activationDispatchSentinelID, time.Now().Unix(),
	); err != nil {
		return fmt.Errorf("record %s sentinel: %w", activationDispatchSentinelID, err)
	}
	return nil
}
