// dispatch.go — issue #398 shared per-queued-request dispatch blockers.
//
// One computation feeds mpm_activation status and the read-only dashboard so
// both report the actual dispatch deferral reasons/age separately from
// admission limits. The scheduler remains the authority that acts on them;
// this is a read-only projection over the same durable ledger state.
package activationlaunch

import (
	core "github.com/flowbyte-com/mpm-core"
)

// QueuedDispatchObstructions returns the dispatch barriers for an already
// queued request and any scheduler-owned orphan occupancy rows that latch the
// global untracked barrier. It mirrors the scheduler claim fence: admission
// saturation (queue_limit at >= max_queue) is NOT a dispatch blocker here.
func QueuedDispatchObstructions(
	dm core.CoreDB,
	projectID, target, selectedModel, selectedVariant string,
	settings PilotSettings,
	policy ApprovedPolicy,
	policyValid bool,
	nowUnix int64,
) ([]string, []core.ActivationOccupancyObstruction) {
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
	orphans, oerr := core.ActivationOrphanOccupancies(dm, core.ActivationSchedulerOwner)
	if oerr == nil && len(orphans) > 0 && settings.MaxInflight > 1 {
		// The scheduler's global untracked barrier is latched only for the
		// concurrent worker pool (MaxInflight > 1); mirror that exactly.
		barriers = append(barriers, "occupancy_unknown")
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
