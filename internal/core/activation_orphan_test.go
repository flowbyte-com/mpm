package internal

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

// seedTerminalOrphan stages the issue #398 incident shape: a scheduler-owned
// occupancy left occupied after its owning attempt became terminal (for
// example a stale ambiguous launch), with an optional failure code.
func seedTerminalOrphan(t *testing.T, dm CoreDB, project, target, session, failureCode string) string {
	t.Helper()
	occ, err := RegisterActivationOccupancy(dm, map[string]interface{}{
		"project_id": project, "target": target, "owner": ActivationSchedulerOwner,
		"native_session_id": session, "idempotency_key": "orphan-" + session,
	})
	if err != nil {
		t.Fatalf("register orphan occupancy: %v", err)
	}
	receipt, _ := occ["receipt"].(string)
	now := time.Unix(2_000_000_000, 0)
	req := seedActivationTestRequest(t, dm, project, target, now.Unix()-120)
	if _, err := dm.SQLDB().Exec(
		`UPDATE activation_requests SET state = 'stale', failure_class = 'launch_ambiguous',
		        failure_code = ?, failure_source = 'opencode_launcher'
		  WHERE id = ?`, failureCode, req.ID,
	); err != nil {
		t.Fatalf("mark stale request: %v", err)
	}
	if _, err := dm.SQLDB().Exec(
		`INSERT INTO activation_attempts
		 (id, request_id, attempt, claim_epoch, owner, native_session_id, state, created_at,
		  failure_class, failure_code, failure_source)
		 VALUES (?, ?, 1, ?, ?, ?, 'stale', ?, 'launch_ambiguous', ?, 'opencode_launcher')`,
		fmt.Sprintf("att-%016x", activationSeedCounter.Add(1)), req.ID, req.Epoch, ActivationSchedulerOwner, session,
		now.Unix()-120, failureCode,
	); err != nil {
		t.Fatalf("insert stale attempt: %v", err)
	}
	return receipt
}

func TestActivationSchedulerOrphanOccupancyReconciliation(t *testing.T) {
	for _, evidence := range []OccupancySessionState{OccupancySessionEnded, OccupancySessionAbsent} {
		evidence := evidence
		t.Run("stale_orphan_released_then_unrelated_target_dispatches_"+string(evidence), func(t *testing.T) {
			f := newOrientFixture(t)
			seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"alpha": "alpha", "charlie": "charlie"})
			session := "ses_mpm_orphan_" + string(evidence)
			receipt := seedTerminalOrphan(t, f.dm, orientProjA, "alpha", session, "workspace_binding_mismatch")
			now := time.Unix(2_000_000_100, 0)
			queued := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-90)
			launcher := &recordingActivationLauncher{result: ActivationLaunchResult{State: ActivationLaunchSucceeded}}
			var workers ActivationWorkers
			defer workers.Wait()
			opts := activationTestOptions(launcher, now)
			opts.Workers = &workers
			opts.MaxInflight = 2
			opts.Workspaces = map[string]string{"alpha": "/work/alpha", "charlie": "/work/charlie"}
			var probes atomic.Int64
			opts.Probe = func(string, string, string) (OccupancySessionState, error) {
				probes.Add(1)
				return evidence, nil
			}
			report, err := RunActivationScheduler(context.Background(), f.dm, opts)
			if err != nil {
				t.Fatal(err)
			}
			workers.Wait()
			if probes.Load() != 1 {
				t.Fatalf("orphan probe calls = %d, want exactly one", probes.Load())
			}
			var occState string
			if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_occupancy WHERE id = ?`, receipt).Scan(&occState); err != nil {
				t.Fatal(err)
			}
			if occState != "stale_released" {
				t.Fatalf("orphan occupancy state = %q, want stale_released", occState)
			}
			if launcher.callCount() != 1 || report.Claimed != 1 || report.Launched != 1 {
				t.Fatalf("unrelated target not dispatched cleanly: calls=%d report=%+v", launcher.callCount(), report)
			}
			var queuedState string
			if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, queued.ID).Scan(&queuedState); err != nil {
				t.Fatal(err)
			}
			if queuedState != ActivationStateSucceeded {
				t.Fatalf("queued target state = %q, want succeeded", queuedState)
			}
			call := launcher.callList()[0]
			if call.Target != "charlie" || len(call.RequestIDs) != 1 || call.RequestIDs[0] != queued.ID {
				t.Fatalf("launch request = %+v, want unrelated queued %s", call, queued.ID)
			}
			if report.Reconciled != 1 {
				t.Fatalf("reconciled count = %d, want 1 (single receipt/count)", report.Reconciled)
			}
			// Exactly one attempt row per request: no duplicate launch/count.
			var attempts int
			if err := f.dm.SQLDB().QueryRow(
				`SELECT COUNT(*) FROM activation_attempts WHERE request_id = ?`, queued.ID,
			).Scan(&attempts); err != nil {
				t.Fatal(err)
			}
			if attempts != 1 {
				t.Fatalf("queued target attempts = %d, want 1", attempts)
			}
			// Repeat pass is idempotent: no second probe, count or release.
			report2, err := RunActivationScheduler(context.Background(), f.dm, opts)
			if err != nil {
				t.Fatal(err)
			}
			workers.Wait()
			if probes.Load() != 1 || report2.Reconciled != 0 || launcher.callCount() != 1 {
				t.Fatalf("repeat reconciliation duplicated work: probes=%d report=%+v calls=%d",
					probes.Load(), report2, launcher.callCount())
			}
		})
	}

	for _, tc := range []struct {
		name  string
		state OccupancySessionState
		err   error
	}{
		{name: "active", state: OccupancySessionActive},
		{name: "unknown", state: OccupancySessionUnknown},
		{name: "probe_error", state: OccupancySessionUnknown, err: context.DeadlineExceeded},
	} {
		tc := tc
		t.Run("orphan_"+tc.name+"_stays_fail_closed_and_blocks_unrelated_target", func(t *testing.T) {
			for _, sameWorkspace := range []bool{false, true} {
				f := newOrientFixture(t)
				seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"alpha": "alpha", "charlie": "charlie"})
				receipt := seedTerminalOrphan(t, f.dm, orientProjA, "alpha", "ses_mpm_orphan_"+tc.name, "workspace_binding_mismatch")
				now := time.Unix(2_000_000_100, 0)
				queued := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-45)
				launcher := &recordingActivationLauncher{result: ActivationLaunchResult{State: ActivationLaunchSucceeded}}
				var workers ActivationWorkers
				defer workers.Wait()
				opts := activationTestOptions(launcher, now)
				opts.Workers = &workers
				opts.MaxInflight = 2
				charlieWS := "/work/charlie"
				if sameWorkspace {
					charlieWS = "/work/alpha"
				}
				opts.Workspaces = map[string]string{"alpha": "/work/alpha", "charlie": charlieWS}
				opts.Probe = func(string, string, string) (OccupancySessionState, error) {
					return tc.state, tc.err
				}
				report, err := RunActivationScheduler(context.Background(), f.dm, opts)
				if err != nil {
					t.Fatal(err)
				}
				workers.Wait()
				if launcher.callCount() != 0 || report.Deferred != 1 {
					t.Fatalf("sameWorkspace=%t: launches=%d report=%+v", sameWorkspace, launcher.callCount(), report)
				}
				if len(report.Outcomes) != 1 || report.Outcomes[0].State != "deferred" ||
					report.Outcomes[0].Reason != ActivationReasonOccupancyUnknown {
					t.Fatalf("sameWorkspace=%t deferral = %+v", sameWorkspace, report.Outcomes)
				}
				if report.Outcomes[0].AgeSeconds <= 0 {
					t.Fatalf("deferral age = %d, want positive", report.Outcomes[0].AgeSeconds)
				}
				var occState string
				if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_occupancy WHERE id = ?`, receipt).Scan(&occState); err != nil {
					t.Fatal(err)
				}
				if occState != "occupied" {
					t.Fatalf("sameWorkspace=%t occupancy = %q, want occupied fail-closed", sameWorkspace, occState)
				}
				var reqState string
				if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, queued.ID).Scan(&reqState); err != nil {
					t.Fatal(err)
				}
				if reqState != ActivationStateQueued {
					t.Fatalf("sameWorkspace=%t queued request state = %q", sameWorkspace, reqState)
				}
				// Repeat pass keeps the same single barrier without duplicate
				// admission/count consumption or launch.
				report2, err := RunActivationScheduler(context.Background(), f.dm, opts)
				if err != nil {
					t.Fatal(err)
				}
				workers.Wait()
				if launcher.callCount() != 0 || report2.Deferred != 1 || report2.Reconciled != 0 {
					t.Fatalf("sameWorkspace=%t repeat report=%+v calls=%d", sameWorkspace, report2, launcher.callCount())
				}
				var attempts int
				if err := f.dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM activation_attempts WHERE request_id = ?`, queued.ID).Scan(&attempts); err != nil {
					t.Fatal(err)
				}
				if attempts != 0 {
					t.Fatalf("sameWorkspace=%t blocked request got %d attempts", sameWorkspace, attempts)
				}
			}
		})
	}
}
