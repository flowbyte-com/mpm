// activation_orphan.go — issue #398 automatic orphan occupancy reconciliation.
//
// A scheduler-owned occupancy can outlive its terminal attempt (for example an
// ambiguous launch barrier such as opencode_launcher:workspace_binding_mismatch
// leaves the attempt stale while occupancy remains occupied). The global
// untracked barrier then defers every unrelated queued target indefinitely.
//
// Orphan reconciliation uses the SAME exact-session evidence contract as the
// manual occupancy_reconcile action: only an authoritative ended or absent
// session may release; active, unknown and error evidence stay fail-closed.
// It never infers from elapsed time, correspondence, a PID or a path.
package internal

import (
	"context"
	"database/sql"
	"fmt"
)

// ActivationOccupancyObstruction is bounded metadata about a scheduler-owned
// occupied row that is not held by a live worker and has no non-terminal
// attempt. It carries no command, body, path or credential.
type ActivationOccupancyObstruction struct {
	Receipt         string
	ProjectID       string
	Target          string
	Address         string
	Owner           string
	NativeSessionID string
	State           string
	Epoch           int64
	CreatedAt       int64
}

// ActivationOrphanOccupancies returns occupied scheduler-owned occupancy rows
// with no non-terminal owning attempt. These are precisely the rows that
// would otherwise keep the global untracked barrier latched forever after a
// terminal attempt. Rows for live local workers or non-terminal attempts are
// excluded and remain owned by the ordinary in-flight reconciliation path.
func ActivationOrphanOccupancies(dm CoreDB, owner string) ([]ActivationOccupancyObstruction, error) {
	return ActivationOrphanOccupanciesContext(context.Background(), dm, owner)
}

// ActivationOrphanOccupanciesContext is the cancellation-aware form used by
// the scheduler pass and read-only dispatch projection.
func ActivationOrphanOccupanciesContext(ctx context.Context, dm CoreDB, owner string) ([]ActivationOccupancyObstruction, error) {
	if dm == nil {
		return nil, fmt.Errorf("activation orphan occupancy: database is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	sqlDB := dm.SQLDB()
	if sqlDB == nil {
		return nil, fmt.Errorf("activation orphan occupancy: database handle unavailable")
	}
	rows, err := sqlDB.QueryContext(ctx,
		`SELECT o.id, o.project_id, o.target, o.address, o.owner,
		        o.native_session_id, o.state, o.epoch, o.created_at
		   FROM activation_occupancy o
		  WHERE o.state = 'occupied' AND o.owner = ?
		    AND NOT EXISTS (
		        SELECT 1 FROM activation_attempts a
		         WHERE a.owner = o.owner
		           AND a.native_session_id = o.native_session_id
		           AND a.state IN ('claimed','running'))
		  ORDER BY o.created_at ASC, o.id ASC`,
		owner,
	)
	if err != nil {
		return nil, fmt.Errorf("activation orphan occupancy lookup: %w", err)
	}
	defer rows.Close()
	var out []ActivationOccupancyObstruction
	for rows.Next() {
		var o ActivationOccupancyObstruction
		if err := rows.Scan(
			&o.Receipt, &o.ProjectID, &o.Target, &o.Address, &o.Owner,
			&o.NativeSessionID, &o.State, &o.Epoch, &o.CreatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func occupancyOrphanByReceipt(ctx context.Context, dm CoreDB, owner, receipt string) (*ActivationOccupancyObstruction, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	sqlDB := dm.SQLDB()
	if sqlDB == nil {
		return nil, fmt.Errorf("activation orphan occupancy: database handle unavailable")
	}
	var o ActivationOccupancyObstruction
	err := sqlDB.QueryRowContext(ctx,
		`SELECT o.id, o.project_id, o.target, o.address, o.owner,
		        o.native_session_id, o.state, o.epoch, o.created_at
		   FROM activation_occupancy o
		  WHERE o.state = 'occupied' AND o.owner = ? AND o.id = ?
		    AND NOT EXISTS (
		        SELECT 1 FROM activation_attempts a
		         WHERE a.owner = o.owner
		           AND a.native_session_id = o.native_session_id
		           AND a.state IN ('claimed','running'))`,
		owner, receipt,
	).Scan(&o.Receipt, &o.ProjectID, &o.Target, &o.Address, &o.Owner,
		&o.NativeSessionID, &o.State, &o.Epoch, &o.CreatedAt)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &o, nil
}

// reconcileOrphanActivationOccupancy attempts evidence-driven release of every
// scheduler-owned orphan occupancy once per pass, before any queued target is
// considered. Local live workers are never touched. A nil probe fails closed
// (no release), and active/unknown evidence leaves the row occupied so the
// existing fail-closed barriers remain in force.
func reconcileOrphanActivationOccupancy(ctx context.Context, dm CoreDB, opts ActivationSchedulerOptions, report *ActivationRunReport) error {
	if opts.Probe == nil {
		return nil
	}
	orphans, err := ActivationOrphanOccupanciesContext(ctx, dm, opts.Owner)
	if err != nil {
		return err
	}
	for _, o := range orphans {
		if opts.Workers.local(o.NativeSessionID) {
			continue
		}
		// Re-read under the current state before probing so a concurrent
		// reconciliation cannot make us probe twice for one row.
		current, err := occupancyOrphanByReceipt(ctx, dm, opts.Owner, o.Receipt)
		if err != nil {
			return err
		}
		if current == nil {
			continue
		}
		out, rerr := ReconcileActivationOccupancy(dm, map[string]interface{}{
			"project_id": o.ProjectID,
			"receipt":    o.Receipt,
			"reason":     "scheduler orphan occupancy reconciliation",
		}, opts.Probe)
		if rerr != nil {
			switch OccupancyErrorCode(rerr) {
			case "occupancy_active", "occupancy_unknown", "occupancy_unverifiable", "occupancy_fenced", "not_found":
				// Active/unknown evidence is a fail-closed barrier. Nothing
				// was released and the row stays visible to status/dashboard.
				continue
			}
			return rerr
		}
		if dup, _ := out["duplicate"].(bool); !dup {
			report.Reconciled++
		}
	}
	return nil
}
