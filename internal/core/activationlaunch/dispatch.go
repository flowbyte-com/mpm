// dispatch.go — issue #398 shared per-queued-request dispatch blockers.
//
// One computation feeds mpm_activation status and the read-only dashboard so
// both report the actual dispatch deferral reasons/age separately from
// admission limits. The scheduler remains the authority that acts on them;
// this is a read-only projection over the same durable ledger state plus the
// scheduler's persisted observation of blockers that depend on its live
// worker map (recovered untracked occupancy/attempt and workspace_busy).
package activationlaunch

import (
	"context"
	"database/sql"

	core "github.com/flowbyte-com/mpm-core"
)

// QueuedDispatchObstructions returns the dispatch barriers for an already
// queued request and any scheduler-owned occupancy obstructions that latch or
// evidence the global untracked barrier. It mirrors the scheduler claim
// fence: admission saturation (queue_limit at >= max_queue) is NOT a dispatch
// blocker here.
func QueuedDispatchObstructions(
	ctx context.Context,
	dm core.CoreDB,
	requestID string,
	projectID, target, selectedModel, selectedVariant string,
	settings PilotSettings,
	policy ApprovedPolicy,
	policyValid bool,
	nowUnix int64,
) ([]string, []core.ActivationOccupancyObstruction) {
	if ctx == nil {
		ctx = context.Background()
	}
	barriers := make([]string, 0, 8)
	if !settings.Enabled {
		barriers = append(barriers, "disabled")
	}
	if IsActivationExpired(settings, nowUnix) {
		barriers = append(barriers, "expired")
	}
	if !policyValid {
		barriers = append(barriers, "policy_unavailable")
	} else if _, ok := policy.Targets[target]; !ok {
		barriers = append(barriers, "target_not_allowed")
	} else if selectedModel == "" && selectedVariant == "" {
		def, err := policy.ResolveSelection(target, "", "")
		if err != nil || !ValidModelRef(def.Model) || !ValidVariant(def.Variant) {
			barriers = append(barriers, "selection_unavailable")
		}
	} else if selectedModel == "" || selectedVariant == "" {
		barriers = append(barriers, "selection_unavailable")
	} else if _, err := policy.RevalidateSelection(target, selectedModel, selectedVariant); err != nil {
		barriers = append(barriers, "selection_unavailable")
	}
	if settings.UnlimitedLaunches {
		// Explicit time-bound policy: no cumulative count ceiling.
	} else if settings.MaxTotalLaunches <= 0 {
		barriers = append(barriers, "budget_unset")
	} else if budget, err := ReadPilotBudget(dm, settings); err == nil {
		if budget.LaunchesPerformed >= settings.MaxTotalLaunches || budget.RequestsAdmitted > settings.MaxTotalLaunches {
			barriers = append(barriers, "budget_exhausted")
		}
	}
	orientation, err := core.ResolveAgentOrientation(dm, core.OrientationResolveParams{
		AgentID: target, AgentIDSet: true, ProjectID: projectID, ProjectIDSet: true,
	})
	if err != nil || orientation == nil || !orientation.Success || !orientation.ProjectLive || orientation.Address == "" || orientation.AgentID != target {
		barriers = append(barriers, "not_registered")
	} else {
		var liveOcc int
		if err := dm.QueryRowTracked(
			`SELECT COUNT(*) FROM activation_occupancy WHERE project_id = ? AND address = ? AND state = 'occupied'`,
			projectID, orientation.Address,
		).Scan(&liveOcc); err == nil && liveOcc > 0 {
			barriers = append(barriers, "occupancy_active")
		}
	}
	var activeTarget int
	if err := dm.QueryRowTracked(
		`SELECT COUNT(*) FROM activation_requests
		  WHERE project_id = ? AND target = ? AND state IN ('claimed','running')`,
		projectID, target,
	).Scan(&activeTarget); err == nil && activeTarget > 0 {
		barriers = append(barriers, "target_inflight")
	}
	var activeSessions int
	if err := dm.QueryRowTracked(
		`SELECT COUNT(DISTINCT a.native_session_id)
		   FROM activation_attempts a
		   JOIN activation_requests r ON r.id = a.request_id
		  WHERE r.state IN ('claimed','running') AND a.state IN ('claimed','running')`,
	).Scan(&activeSessions); err == nil && activeSessions >= settings.MaxInflight {
		barriers = append(barriers, "inflight_cap")
	}
	orphans, oerr := core.ActivationOrphanOccupanciesContext(ctx, dm, core.ActivationSchedulerOwner)
	if oerr == nil && len(orphans) > 0 && settings.MaxInflight > 1 {
		// The scheduler's global untracked barrier is latched only for the
		// concurrent worker pool (MaxInflight > 1); mirror that exactly.
		barriers = append(barriers, "occupancy_unknown")
	}
	sqlDB := dm.SQLDB()
	if requestID != "" && sqlDB != nil {
		var observedReason, observedSession, observedReceipt string
		err := sqlDB.QueryRowContext(ctx,
			`SELECT dispatch_reason, dispatch_blocker_session, dispatch_blocker_receipt
			   FROM activation_requests WHERE id = ?`, requestID,
		).Scan(&observedReason, &observedSession, &observedReceipt)
		if err == nil {
			switch observedReason {
			case core.ActivationReasonOccupancyUnknown:
				if settings.MaxInflight > 1 {
					if obstacle, ok := activationObservedObstacle(ctx, sqlDB, observedSession, observedReceipt); ok {
						if !hasDispatchBarrier(barriers, "occupancy_unknown") {
							barriers = append(barriers, "occupancy_unknown")
						}
						orphans = appendUniqueObstruction(orphans, obstacle)
					}
				}
			case "workspace_busy":
				if activationObservedSessionCurrent(ctx, sqlDB, observedSession) {
					if !hasDispatchBarrier(barriers, "workspace_busy") {
						barriers = append(barriers, "workspace_busy")
					}
				}
			}
		}
	}
	if settings.MinIntervalSeconds > 0 {
		var last int64
		if err := dm.QueryRowTracked(
			`SELECT COALESCE(MAX(created_at), 0) FROM activation_attempts WHERE owner = ?`,
			core.ActivationSchedulerOwner,
		).Scan(&last); err == nil && last > 0 && nowUnix-last < int64(settings.MinIntervalSeconds) {
			barriers = append(barriers, "min_interval")
		}
	}
	var queued int
	if err := dm.QueryRowTracked(
		`SELECT COUNT(*) FROM activation_requests
		  WHERE project_id = ? AND requester = ? AND target = ? AND state = 'queued'`,
		projectID, "omega", target,
	).Scan(&queued); err == nil && settings.MaxQueue > 0 && queued > settings.MaxQueue {
		barriers = append(barriers, "queue_limit")
	}
	return barriers, orphans
}

func hasDispatchBarrier(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func appendUniqueObstruction(items []core.ActivationOccupancyObstruction, o core.ActivationOccupancyObstruction) []core.ActivationOccupancyObstruction {
	for _, existing := range items {
		if existing.NativeSessionID == o.NativeSessionID && existing.Receipt == o.Receipt {
			return items
		}
	}
	return append(items, o)
}

// activationObservedObstacle validates a scheduler-recorded untracked
// barrier against current durable rows. A released occupancy or terminal
// attempt drops the stale observation rather than reporting a barrier the
// scheduler no longer sees.
func activationObservedObstacle(ctx context.Context, sqlDB *sql.DB, session, receipt string) (core.ActivationOccupancyObstruction, bool) {
	if session == "" {
		return core.ActivationOccupancyObstruction{}, false
	}
	var o core.ActivationOccupancyObstruction
	err := sqlDB.QueryRowContext(ctx,
		`SELECT o.id, o.project_id, o.target, o.address, o.owner,
		        o.native_session_id, o.state, o.epoch, o.created_at
		   FROM activation_occupancy o
		  WHERE o.owner = ? AND o.native_session_id = ? AND o.state = 'occupied'
		    AND (? = '' OR o.id = ?)
		  ORDER BY o.created_at ASC, o.id ASC LIMIT 1`,
		core.ActivationSchedulerOwner, session, receipt, receipt,
	).Scan(&o.Receipt, &o.ProjectID, &o.Target, &o.Address, &o.Owner,
		&o.NativeSessionID, &o.State, &o.Epoch, &o.CreatedAt)
	if err == nil {
		return o, true
	}
	if err != sql.ErrNoRows {
		return core.ActivationOccupancyObstruction{}, false
	}
	var createdAt int64
	var pid, tgt string
	err = sqlDB.QueryRowContext(ctx,
		`SELECT r.project_id, r.target, a.created_at
		   FROM activation_attempts a
		   JOIN activation_requests r ON r.id = a.request_id
		  WHERE a.owner = ? AND a.native_session_id = ? AND a.state IN ('claimed','running')
		  ORDER BY a.created_at ASC, a.id ASC LIMIT 1`,
		core.ActivationSchedulerOwner, session,
	).Scan(&pid, &tgt, &createdAt)
	if err != nil {
		return core.ActivationOccupancyObstruction{}, false
	}
	return core.ActivationOccupancyObstruction{
		ProjectID: pid, Target: tgt, Owner: core.ActivationSchedulerOwner,
		NativeSessionID: session, State: "claimed_or_running", CreatedAt: createdAt,
	}, true
}

func activationObservedSessionCurrent(ctx context.Context, sqlDB *sql.DB, session string) bool {
	if session == "" {
		return false
	}
	var count int
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM activation_occupancy
		  WHERE owner = ? AND native_session_id = ? AND state = 'occupied'`,
		core.ActivationSchedulerOwner, session,
	).Scan(&count); err == nil && count > 0 {
		return true
	}
	if err := sqlDB.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM activation_attempts
		  WHERE owner = ? AND native_session_id = ? AND state IN ('claimed','running')`,
		core.ActivationSchedulerOwner, session,
	).Scan(&count); err == nil && count > 0 {
		return true
	}
	return false
}
