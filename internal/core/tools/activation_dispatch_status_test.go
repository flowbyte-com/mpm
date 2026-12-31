package tools

import (
	"testing"
	"time"

	mpminternal "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/activationlaunch"
)

func TestActivationQueuedStatusReportsActualOrphanDispatchBlockerAndRecovery(t *testing.T) {
	dm, messageID, _ := armedActivationFixture(t, activationlaunch.ArmParams{
		MaxTotalLaunches: 10, MaxInflight: 2, MinIntervalSeconds: 0, MaxQueue: 5,
	})
	now := time.Now().Unix()
	if _, err := dm.SQLDB().Exec(
		`INSERT OR IGNORE INTO agent_orientations
		 (agent_id, project_id, address, is_current, created_at, updated_at, created_by)
		 VALUES ('alpha', ?, 'alpha', 1, ?, ?, 'operator')`,
		activationToolProject, now, now,
	); err != nil {
		t.Fatal(err)
	}
	// Orphan scheduler-owned occupancy with a terminal stale attempt, exactly
	// the incident shape that latched the scheduler's global untracked
	// barrier while an unrelated target stayed queued.
	occ, err := mpminternal.RegisterActivationOccupancy(dm, map[string]interface{}{
		"project_id": activationToolProject, "target": "alpha",
		"owner": mpminternal.ActivationSchedulerOwner, "native_session_id": "ses_orphan_alpha",
		"idempotency_key": "orphan-alpha-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	occReceipt, _ := occ["receipt"].(string)
	if _, err := dm.SQLDB().Exec(
		`INSERT INTO activation_requests
		 (id, project_id, requester, target, message_id, reason, idempotency_key, state, epoch, created_at,
		  failure_class, failure_code, failure_source)
		 VALUES ('req-0000000000000a01', ?, 'omega', 'alpha', 'msg-0000000000000a01',
		         'stale fixture', 'stale-alpha-key', 'stale', 1, ?,
		         'launch_ambiguous', 'workspace_binding_mismatch', 'opencode_launcher')`,
		activationToolProject, now-300,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := dm.SQLDB().Exec(
		`INSERT INTO activation_attempts
		 (id, request_id, attempt, claim_epoch, owner, native_session_id, state, created_at,
		  failure_class, failure_code, failure_source)
		 VALUES ('att-0000000000000a01', 'req-0000000000000a01', 1, 1, ?, 'ses_orphan_alpha',
		         'stale', ?, 'launch_ambiguous', 'workspace_binding_mismatch', 'opencode_launcher')`,
		mpminternal.ActivationSchedulerOwner, now-300,
	); err != nil {
		t.Fatal(err)
	}

	req := activationCall(t, dm, "request", activationParams(messageID, "dispatch-blocker-key"))
	if req["success"] != true {
		t.Fatalf("request = %+v", req)
	}
	receipt, _ := req["receipt"].(string)
	status := activationCall(t, dm, "status", map[string]interface{}{"receipt": receipt})
	if status["success"] != true || status["state"] != "queued" {
		t.Fatalf("status = %+v", status)
	}
	barriers := statusBarriers(t, status)
	if !hasString(barriers, "occupancy_unknown") {
		t.Fatalf("dispatch barriers = %v, want occupancy_unknown", barriers)
	}
	if status["dispatch_barrier"] != "occupancy_unknown" || status["barrier"] != "occupancy_unknown" {
		t.Fatalf("dispatch_barrier = %v barrier = %v", status["dispatch_barrier"], status["barrier"])
	}
	if dispatch, ok := status["dispatch_barriers"].([]string); !ok || len(dispatch) != len(barriers) {
		t.Fatalf("dispatch_barriers = %#v", status["dispatch_barriers"])
	}
	if status["dispatch_blocked"] != true {
		t.Fatalf("dispatch_blocked = %v", status["dispatch_blocked"])
	}
	if age, _ := status["dispatch_blocked_age_seconds"].(int64); age < 0 {
		t.Fatalf("dispatch_blocked_age_seconds = %v", status["dispatch_blocked_age_seconds"])
	}
	if since, _ := status["dispatch_blocked_since"].(int64); since <= 0 {
		t.Fatalf("dispatch_blocked_since = %v", status["dispatch_blocked_since"])
	}
	// Admission barriers stay separate and do not claim the dispatch blocker.
	admission := statusAdmissionBarriers(t, status)
	if hasString(admission, "occupancy_unknown") || status["admission_barrier"] == "occupancy_unknown" {
		t.Fatalf("admission barriers conflated dispatch blocker: %v", admission)
	}
	recovery, ok := status["dispatch_recovery"].(map[string]interface{})
	if !ok {
		t.Fatalf("dispatch_recovery missing: %#v", status["dispatch_recovery"])
	}
	if recovery["action"] != "occupancy_reconcile" || recovery["tool"] != "mpm_activation" ||
		recovery["occupancy_receipt"] != occReceipt || recovery["project_id"] != activationToolProject ||
		recovery["forced_release"] != false || recovery["automatic_reconcile"] != true {
		t.Fatalf("dispatch_recovery = %+v", recovery)
	}
}
