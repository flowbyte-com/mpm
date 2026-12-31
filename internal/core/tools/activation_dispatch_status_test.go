package tools

import (
	"context"
	"fmt"
	"sync"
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

func seedRecoveredNonterminalActivation(t *testing.T, dm *mpminternal.DatabaseManager, project, target, session string, createdAt int64) string {
	t.Helper()
	occ, err := mpminternal.RegisterActivationOccupancy(dm, map[string]interface{}{
		"project_id": project, "target": target,
		"owner": mpminternal.ActivationSchedulerOwner, "native_session_id": session,
		"idempotency_key": "recovered-" + session,
	})
	if err != nil {
		t.Fatal(err)
	}
	receipt, _ := occ["receipt"].(string)
	epoch, _ := occ["epoch"].(int64)
	if _, err := dm.SQLDB().Exec(
		`INSERT INTO activation_requests
		 (id, project_id, requester, target, message_id, reason, idempotency_key, state, epoch, created_at)
		 VALUES ('req-0000000000000c01', ?, 'omega', ?, 'msg-0000000000000d01',
		         'recovered running fixture', 'recovered-key', 'running', ?, ?)`,
		project, target, epoch, createdAt,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := dm.SQLDB().Exec(
		`INSERT INTO activation_attempts
		 (id, request_id, attempt, claim_epoch, owner, native_session_id, state, created_at)
		 VALUES ('att-0000000000000c01', 'req-0000000000000c01', 1, ?, ?, ?, 'running', ?)`,
		epoch, mpminternal.ActivationSchedulerOwner, session, createdAt,
	); err != nil {
		t.Fatal(err)
	}
	return receipt
}

func seedQueuedActivationRow(t *testing.T, dm *mpminternal.DatabaseManager, project, target string, n int, createdAt int64) string {
	t.Helper()
	id := fmt.Sprintf("req-%016x", 0xc100+n)
	att := fmt.Sprintf("att-%016x", 0xc100+n)
	_ = att
	msg := fmt.Sprintf("msg-%016x", 0xd100+n)
	key := fmt.Sprintf("queued-dispatch-%d", n)
	if _, err := dm.SQLDB().Exec(
		`INSERT INTO activation_requests
		 (id, project_id, requester, target, message_id, reason, idempotency_key, state, epoch, created_at)
		 VALUES (?, ?, 'omega', ?, ?, 'queued fixture', ?, 'queued', 2, ?)`,
		id, project, target, msg, key, createdAt,
	); err != nil {
		t.Fatal(err)
	}
	return id
}

func deferredActivationOutcome(report mpminternal.ActivationRunReport) (mpminternal.ActivationOutcome, bool) {
	for _, o := range report.Outcomes {
		if o.State == "deferred" {
			return o, true
		}
	}
	return mpminternal.ActivationOutcome{}, false
}

func TestActivationQueuedStatusReportsRecoveredNonterminalUntrackedBarrier(t *testing.T) {
	for _, probeState := range []mpminternal.OccupancySessionState{mpminternal.OccupancySessionActive, mpminternal.OccupancySessionUnknown} {
		t.Run(string(probeState), func(t *testing.T) {
			dm, messageID, cfg := armedActivationFixture(t, activationlaunch.ArmParams{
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
			occReceipt := seedRecoveredNonterminalActivation(t, dm, activationToolProject, "alpha", "ses_recovered_alpha", now-300)
			req := activationCall(t, dm, "request", activationParams(messageID, "recovered-unrelated-"+string(probeState)))
			receipt, _ := req["receipt"].(string)

			var workers mpminternal.ActivationWorkers
			defer workers.Wait()
			opts := mpminternal.ActivationSchedulerOptions{
				Workers: &workers, Owner: mpminternal.ActivationSchedulerOwner, MaxInflight: 2,
				MinLaunchInterval: 0, MaxQueue: 5, TargetAllowlist: []string{"alpha", "charlie"},
				Now: time.Now,
				Workspaces: map[string]string{
					"alpha": cfg.Targets["alpha"].Workspace, "charlie": cfg.Targets["charlie"].Workspace,
				},
				Probe: func(string, string, string) (mpminternal.OccupancySessionState, error) {
					return probeState, nil
				},
				Launcher: mpminternal.ActivationLauncherFunc(func(context.Context, mpminternal.ActivationLaunchRequest) (mpminternal.ActivationLaunchResult, error) {
					t.Fatal("recovered untracked barrier must not launch unrelated queued target")
					return mpminternal.ActivationLaunchResult{}, nil
				}),
				MaxTotalLaunches: 10,
			}
			report, err := mpminternal.RunActivationScheduler(context.Background(), dm, opts)
			if err != nil {
				t.Fatalf("scheduler pass: %v", err)
			}
			deferred, found := deferredActivationOutcome(report)
			if report.Deferred != 1 || !found || deferred.Reason != mpminternal.ActivationReasonOccupancyUnknown {
				t.Fatalf("scheduler outcome = %+v", report)
			}
			var occState, attState string
			if err := dm.SQLDB().QueryRow(`SELECT state FROM activation_occupancy WHERE id = ?`, occReceipt).Scan(&occState); err != nil {
				t.Fatal(err)
			}
			if err := dm.SQLDB().QueryRow(`SELECT state FROM activation_attempts WHERE id = 'att-0000000000000c01'`).Scan(&attState); err != nil {
				t.Fatal(err)
			}
			if occState != "occupied" || attState != "running" {
				t.Fatalf("recovered active/unknown obstacle was released: occupancy=%s attempt=%s", occState, attState)
			}

			status := activationCall(t, dm, "status", map[string]interface{}{"receipt": receipt})
			barriers := statusBarriers(t, status)
			if !hasString(barriers, "occupancy_unknown") || status["dispatch_barrier"] != "occupancy_unknown" || status["dispatch_blocked"] != true {
				t.Fatalf("status dispatch projection = %+v barriers=%v", status, barriers)
			}
			recovery, ok := status["dispatch_recovery"].(map[string]interface{})
			if !ok {
				t.Fatalf("dispatch_recovery missing: %#v", status["dispatch_recovery"])
			}
			if recovery["action"] != "occupancy_reconcile" || recovery["occupancy_receipt"] != occReceipt ||
				recovery["project_id"] != activationToolProject || recovery["forced_release"] != false {
				t.Fatalf("dispatch_recovery = %+v", recovery)
			}

			// A stale persisted observation must drop once the recorded
			// blocking session is no longer occupied/claimed/running; the
			// projection never reports a barrier the durable ledger no
			// longer supports.
			if _, err := dm.SQLDB().Exec(`UPDATE activation_occupancy SET state = 'stale_released' WHERE id = ?`, occReceipt); err != nil {
				t.Fatal(err)
			}
			if _, err := dm.SQLDB().Exec(`UPDATE activation_attempts SET state = 'stale' WHERE id = 'att-0000000000000c01'`); err != nil {
				t.Fatal(err)
			}
			after := activationCall(t, dm, "status", map[string]interface{}{"receipt": receipt})
			if hasString(statusBarriers(t, after), "occupancy_unknown") {
				t.Fatalf("stale persisted observation still surfaces: %+v", after)
			}
			if _, exists := after["dispatch_recovery"]; exists {
				t.Fatalf("stale dispatch_recovery still surfaces: %+v", after)
			}
		})
	}
}

func TestActivationQueuedStatusSameTargetRecoveredStaysFailClosed(t *testing.T) {
	dm, _, cfg := armedActivationFixture(t, activationlaunch.ArmParams{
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
	occReceipt := seedRecoveredNonterminalActivation(t, dm, activationToolProject, "alpha", "ses_recovered_same", now-300)
	queued := seedQueuedActivationRow(t, dm, activationToolProject, "alpha", 1, now-45)
	var workers mpminternal.ActivationWorkers
	defer workers.Wait()
	opts := mpminternal.ActivationSchedulerOptions{
		Workers: &workers, Owner: mpminternal.ActivationSchedulerOwner, MaxInflight: 2,
		MinLaunchInterval: 0, MaxQueue: 5, TargetAllowlist: []string{"alpha", "charlie"},
		Now: time.Now,
		Workspaces: map[string]string{
			"alpha": cfg.Targets["alpha"].Workspace, "charlie": cfg.Targets["charlie"].Workspace,
		},
		Probe: func(string, string, string) (mpminternal.OccupancySessionState, error) {
			return mpminternal.OccupancySessionActive, nil
		},
		Launcher: mpminternal.ActivationLauncherFunc(func(context.Context, mpminternal.ActivationLaunchRequest) (mpminternal.ActivationLaunchResult, error) {
			t.Fatal("active recovered occupancy must not launch")
			return mpminternal.ActivationLaunchResult{}, nil
		}),
		MaxTotalLaunches: 10,
	}
	report, err := mpminternal.RunActivationScheduler(context.Background(), dm, opts)
	if err != nil {
		t.Fatalf("scheduler pass: %v", err)
	}
	deferred, found := deferredActivationOutcome(report)
	if report.Deferred != 1 || !found || deferred.Reason != mpminternal.ActivationReasonOccupancyActive {
		t.Fatalf("same-target scheduler outcome = %+v", report)
	}
	status := activationCall(t, dm, "status", map[string]interface{}{"receipt": queued})
	barriers := statusBarriers(t, status)
	if !hasString(barriers, "occupancy_active") || hasString(barriers, "occupancy_unknown") {
		t.Fatalf("same-target barriers = %v", barriers)
	}
	var occState string
	if err := dm.SQLDB().QueryRow(`SELECT state FROM activation_occupancy WHERE id = ?`, occReceipt).Scan(&occState); err != nil {
		t.Fatal(err)
	}
	if occState != "occupied" {
		t.Fatalf("same-target active occupancy state = %q, want occupied", occState)
	}
}

func TestActivationQueuedStatusWorkspaceBusyFromLiveLocalWorker(t *testing.T) {
	dm, _, cfg := armedActivationFixture(t, activationlaunch.ArmParams{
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
	alphaReq := seedQueuedActivationRow(t, dm, activationToolProject, "alpha", 2, now-60)
	charlieReq := seedQueuedActivationRow(t, dm, activationToolProject, "charlie", 3, now-30)
	_ = alphaReq
	release := make(chan struct{})
	var once sync.Once
	releaseFn := func() { once.Do(func() { close(release) }) }
	defer releaseFn()
	started := make(chan struct{})
	launcher := mpminternal.ActivationLauncherFunc(func(ctx context.Context, req mpminternal.ActivationLaunchRequest) (mpminternal.ActivationLaunchResult, error) {
		if req.Target == "alpha" {
			close(started)
			<-release
			return mpminternal.ActivationLaunchResult{State: mpminternal.ActivationLaunchSucceeded}, nil
		}
		t.Errorf("unexpected launch for %s", req.Target)
		return mpminternal.ActivationLaunchResult{State: mpminternal.ActivationLaunchFailed}, nil
	})
	var workers mpminternal.ActivationWorkers
	opts := mpminternal.ActivationSchedulerOptions{
		Workers: &workers, Owner: mpminternal.ActivationSchedulerOwner, MaxInflight: 2,
		MinLaunchInterval: 0, MaxQueue: 5, TargetAllowlist: []string{"alpha", "charlie"},
		Now: time.Now,
		// Same workspace for both targets so the live local alpha worker
		// produces workspace_busy (not the global untracked barrier).
		Workspaces: map[string]string{
			"alpha": cfg.Targets["alpha"].Workspace, "charlie": cfg.Targets["alpha"].Workspace,
		},
		Probe: func(string, string, string) (mpminternal.OccupancySessionState, error) {
			return mpminternal.OccupancySessionAbsent, nil
		},
		Launcher: launcher, MaxTotalLaunches: 10,
	}
	report, err := mpminternal.RunActivationScheduler(context.Background(), dm, opts)
	if err != nil {
		t.Fatalf("scheduler pass: %v", err)
	}
	deferred, found := deferredActivationOutcome(report)
	if report.Launched != 1 || report.Deferred != 1 || !found || deferred.Reason != "workspace_busy" {
		t.Fatalf("workspace_busy scheduler report = %+v", report)
	}
	status := activationCall(t, dm, "status", map[string]interface{}{"receipt": charlieReq})
	barriers := statusBarriers(t, status)
	if !hasString(barriers, "workspace_busy") || hasString(barriers, "occupancy_unknown") {
		t.Fatalf("live local worker projection = %v", barriers)
	}
	if status["dispatch_barrier"] != "workspace_busy" {
		t.Fatalf("dispatch_barrier = %v, want workspace_busy", status["dispatch_barrier"])
	}
	releaseFn()
	workers.Wait()
}
