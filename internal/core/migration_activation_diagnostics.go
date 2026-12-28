// migration_activation_diagnostics.go — producer-recorded terminal failure
// and timeout diagnostic metadata for the existing activation ledger.
//
// The S1/S2 DDL is pinned unchanged. This additive migration adds bounded
// machine-readable diagnostic columns to both requests and attempts so the
// unified logs projection and the activation monitor can report truthful
// failure classes and explicit timeout evidence instead of hard-coded
// "generic_failure" / "producer_does_not_record_timeout_evidence" for every
// failed or stale row. Empty defaults preserve legacy rows as unknown
// (never inferred).
package internal

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

const activationDiagnosticsSentinelID = "activation_diagnostics_v1"

// MigrateActivationDiagnostics adds the additive terminal-diagnostic columns.
// It MUST run inside the fatal migration transaction after
// MigrateActivationSelection.
func MigrateActivationDiagnostics(tx *sql.Tx) error {
	ctx := context.Background()
	var applied int
	if err := tx.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM schema_migrations WHERE id = ?`, activationDiagnosticsSentinelID,
	).Scan(&applied); err != nil {
		return fmt.Errorf("check %s sentinel: %w", activationDiagnosticsSentinelID, err)
	}
	if applied > 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE activation_requests ADD COLUMN failure_class TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("activation diagnostics migration (activation_requests.failure_class): %w", err)
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE activation_requests ADD COLUMN failure_code TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("activation diagnostics migration (activation_requests.failure_code): %w", err)
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE activation_requests ADD COLUMN failure_source TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("activation diagnostics migration (activation_requests.failure_source): %w", err)
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE activation_requests ADD COLUMN timeout_status TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("activation diagnostics migration (activation_requests.timeout_status): %w", err)
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE activation_requests ADD COLUMN timeout_evidence TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("activation diagnostics migration (activation_requests.timeout_evidence): %w", err)
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE activation_attempts ADD COLUMN failure_class TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("activation diagnostics migration (activation_attempts.failure_class): %w", err)
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE activation_attempts ADD COLUMN failure_code TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("activation diagnostics migration (activation_attempts.failure_code): %w", err)
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE activation_attempts ADD COLUMN failure_source TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("activation diagnostics migration (activation_attempts.failure_source): %w", err)
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE activation_attempts ADD COLUMN timeout_status TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("activation diagnostics migration (activation_attempts.timeout_status): %w", err)
	}
	if _, err := tx.ExecContext(ctx, `ALTER TABLE activation_attempts ADD COLUMN timeout_evidence TEXT NOT NULL DEFAULT ''`); err != nil {
		return fmt.Errorf("activation diagnostics migration (activation_attempts.timeout_evidence): %w", err)
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT OR IGNORE INTO schema_migrations (id, applied_at) VALUES (?, ?)`,
		activationDiagnosticsSentinelID, time.Now().Unix(),
	); err != nil {
		return fmt.Errorf("record %s sentinel: %w", activationDiagnosticsSentinelID, err)
	}
	return nil
}
