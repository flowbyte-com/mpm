package internal

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

var activationSeedCounter atomic.Int64

func seedActivationTestProject(t *testing.T, dm CoreDB, project string, orientations map[string]string) {
	t.Helper()
	if _, err := dm.SQLDB().Exec(`INSERT OR IGNORE INTO projects (id) VALUES (?)`, project); err != nil {
		t.Fatalf("insert project %s: %v", project, err)
	}
	now := time.Now().Unix()
	for agent, address := range orientations {
		if _, err := dm.SQLDB().Exec(
			`INSERT OR IGNORE INTO agent_orientations
			 (agent_id, project_id, address, is_current, created_at, updated_at, created_by)
			 VALUES (?, ?, ?, 1, ?, ?, 'operator')`,
			agent, project, address, now, now,
		); err != nil {
			t.Fatalf("insert orientation %s/%s: %v", agent, project, err)
		}
	}
}

func seedActivationTestRequest(t *testing.T, dm CoreDB, project, target string, createdAt int64) activationLedgerRequest {
	t.Helper()
	var epoch int64
	if err := dm.WithTx(func(node DBNode) error {
		return node.QueryRowTracked(
			`UPDATE activation_epochs SET next_epoch = next_epoch + 1
			  WHERE scope = 'activation' RETURNING next_epoch - 1`,
		).Scan(&epoch)
	}); err != nil {
		t.Fatalf("allocate activation epoch: %v", err)
	}
	n := activationSeedCounter.Add(1)
	id := fmt.Sprintf("req-%016x", n)
	msgID := fmt.Sprintf("msg-%016x", n)
	key := fmt.Sprintf("activation-seed-key-%d", n)
	if _, err := dm.SQLDB().Exec(
		`INSERT INTO activation_requests
		 (id, project_id, requester, target, message_id, reason, idempotency_key, state, epoch, created_at)
		 VALUES (?, ?, 'omega', ?, ?, 'scheduled activation', ?, 'queued', ?, ?)`,
		id, project, target, msgID, key, epoch, createdAt,
	); err != nil {
		t.Fatalf("insert activation request %s: %v", id, err)
	}
	return activationLedgerRequest{
		ID: id, ProjectID: project, Target: target, Requester: "omega",
		State: ActivationStateQueued, Epoch: epoch, CreatedAt: createdAt,
	}
}

type recordingActivationLauncher struct {
	mu     sync.Mutex
	calls  []ActivationLaunchRequest
	result ActivationLaunchResult
	err    error
	fn     func(ActivationLaunchRequest) (ActivationLaunchResult, error)
}

func (l *recordingActivationLauncher) LaunchActivation(ctx context.Context, req ActivationLaunchRequest) (ActivationLaunchResult, error) {
	l.mu.Lock()
	l.calls = append(l.calls, req)
	fn := l.fn
	result := l.result
	err := l.err
	l.mu.Unlock()
	if fn != nil {
		return fn(req)
	}
	return result, err
}

func (l *recordingActivationLauncher) callCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.calls)
}

func (l *recordingActivationLauncher) callList() []ActivationLaunchRequest {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]ActivationLaunchRequest, len(l.calls))
	copy(out, l.calls)
	return out
}

func activationTestOptions(launcher ActivationLauncher, now time.Time) ActivationSchedulerOptions {
	return ActivationSchedulerOptions{
		Owner:             ActivationSchedulerOwner,
		MaxInflight:       1,
		MinLaunchInterval: 0,
		MaxQueue:          50,
		TargetAllowlist:   []string{"alpha", "charlie"},
		Now:               func() time.Time { return now },
		Probe:             func(string, string, string) (OccupancySessionState, error) { return OccupancySessionAbsent, nil },
		Launcher:          launcher,
	}
}

func TestActivationSchedulerClaimCoalesceAndSuccess(t *testing.T) {
	f := newOrientFixture(t)
	seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"charlie": "charlie"})
	now := time.Unix(2_000_000_000, 0)
	first := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-2)
	second := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-1)
	launcher := &recordingActivationLauncher{result: ActivationLaunchResult{State: ActivationLaunchSucceeded}}
	report, err := RunActivationScheduler(context.Background(), f.dm, activationTestOptions(launcher, now))
	if err != nil {
		t.Fatalf("RunActivationScheduler: %v", err)
	}
	if report.Claimed != 1 || report.Launched != 1 || report.Succeeded != 1 {
		t.Fatalf("report = %+v", report)
	}
	calls := launcher.callList()
	if len(calls) != 1 {
		t.Fatalf("launcher calls = %d, want one coalesced activation", len(calls))
	}
	call := calls[0]
	if call.ProjectID != orientProjA || call.Target != "charlie" || call.Address != "charlie" ||
		call.Owner != ActivationSchedulerOwner || call.NativeSessionID == "" || len(call.RequestIDs) != 2 {
		t.Fatalf("launch request = %+v", call)
	}
	if call.RequestIDs[0] != first.ID || call.RequestIDs[1] != second.ID {
		t.Fatalf("coalesced request ids = %v, want [%s %s]", call.RequestIDs, first.ID, second.ID)
	}
	// Both request rows and both attempt rows are retained and terminal.
	for _, r := range []activationLedgerRequest{first, second} {
		var state string
		if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, r.ID).Scan(&state); err != nil {
			t.Fatal(err)
		}
		if state != ActivationStateSucceeded {
			t.Fatalf("request %s state = %q, want succeeded", r.ID, state)
		}
	}
	var attempts int
	if err := f.dm.SQLDB().QueryRow(
		`SELECT COUNT(*) FROM activation_attempts WHERE native_session_id = ? AND owner = ? AND state = 'succeeded'`,
		call.NativeSessionID, ActivationSchedulerOwner,
	).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 2 {
		t.Fatalf("attempt rows sharing coalesced session = %d, want 2", attempts)
	}
	var occState string
	if err := f.dm.SQLDB().QueryRow(
		`SELECT state FROM activation_occupancy WHERE native_session_id = ? AND owner = ?`,
		call.NativeSessionID, ActivationSchedulerOwner,
	).Scan(&occState); err != nil {
		t.Fatal(err)
	}
	if occState != "released" {
		t.Fatalf("occupancy state = %q, want released after successful activation", occState)
	}
	var assignments int
	if err := f.dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM agent_tasks`).Scan(&assignments); err != nil {
		t.Fatal(err)
	}
	if assignments != 0 {
		t.Fatalf("activation handler created %d assignment rows", assignments)
	}
}

func TestActivationSchedulerIneligibleTargets(t *testing.T) {
	f := newOrientFixture(t)
	seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"charlie": "charlie"})
	now := time.Unix(2_000_000_000, 0)
	unregistered := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-3)
	// Withdraw the orientation before the handler runs.
	if _, err := f.dm.SQLDB().Exec(
		`UPDATE agent_orientations SET withdrawn_at = ?, withdrawn_by = 'operator'
		  WHERE agent_id = 'charlie' AND project_id = ?`, now.Unix(), orientProjA,
	); err != nil {
		t.Fatal(err)
	}
	unavailable := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-2)
	// A target outside the allowlist is unavailable too.
	seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"dave": "dave"})
	notAllowed := seedActivationTestRequest(t, f.dm, orientProjA, "dave", now.Unix()-1)
	// Project B has a live orientation for charlie, but project A's is withdrawn.
	seedActivationTestProject(t, f.dm, orientProjB, map[string]string{"charlie": "charlie-b"})
	launcher := &recordingActivationLauncher{result: ActivationLaunchResult{State: ActivationLaunchSucceeded}}
	report, err := RunActivationScheduler(context.Background(), f.dm, activationTestOptions(launcher, now))
	if err != nil {
		t.Fatalf("RunActivationScheduler: %v", err)
	}
	if launcher.callCount() != 0 {
		t.Fatalf("ineligible requests invoked launcher %d times", launcher.callCount())
	}
	if report.Unavailable == 0 || report.Succeeded != 0 {
		t.Fatalf("report = %+v", report)
	}
	for _, tc := range []struct {
		req activationLedgerRequest
	}{
		{unregistered}, {unavailable}, {notAllowed},
	} {
		var state string
		if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, tc.req.ID).Scan(&state); err != nil {
			t.Fatal(err)
		}
		if state != ActivationStateUnavailable {
			t.Fatalf("request %s state = %q, want unavailable", tc.req.ID, state)
		}
	}
	var attempts int
	if err := f.dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM activation_attempts`).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 0 {
		t.Fatalf("ineligible requests wrote %d attempts", attempts)
	}
}

func TestActivationSchedulerOccupancyBarriers(t *testing.T) {
	t.Run("active_occupancy_defers_without_mutation", func(t *testing.T) {
		f := newOrientFixture(t)
		seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"charlie": "charlie"})
		occ, err := RegisterActivationOccupancy(f.dm, map[string]interface{}{
			"project_id": orientProjA, "target": "charlie", "owner": "manual",
			"native_session_id": "ses_manual_active", "idempotency_key": "manual-active",
		})
		if err != nil {
			t.Fatalf("register manual occupancy: %v", err)
		}
		now := time.Unix(2_000_000_000, 0)
		req := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-1)
		launcher := &recordingActivationLauncher{result: ActivationLaunchResult{State: ActivationLaunchSucceeded}}
		opts := activationTestOptions(launcher, now)
		opts.Probe = func(string, string, string) (OccupancySessionState, error) {
			return OccupancySessionActive, nil
		}
		report, err := RunActivationScheduler(context.Background(), f.dm, opts)
		if err != nil {
			t.Fatal(err)
		}
		if launcher.callCount() != 0 || report.Deferred != 1 {
			t.Fatalf("launcher=%d report=%+v", launcher.callCount(), report)
		}
		var reqState, occState string
		if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, req.ID).Scan(&reqState); err != nil {
			t.Fatal(err)
		}
		if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_occupancy WHERE id = ?`, occ["receipt"]).Scan(&occState); err != nil {
			t.Fatal(err)
		}
		if reqState != ActivationStateQueued || occState != "occupied" {
			t.Fatalf("active barrier mutated state: req=%s occ=%s", reqState, occState)
		}
	})

	t.Run("unknown_manual_occupancy_is_unavailable_and_preserved", func(t *testing.T) {
		f := newOrientFixture(t)
		seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"charlie": "charlie"})
		occ, err := RegisterActivationOccupancy(f.dm, map[string]interface{}{
			"project_id": orientProjA, "target": "charlie", "owner": "manual",
			"native_session_id": "ses_manual_unknown", "idempotency_key": "manual-unknown",
		})
		if err != nil {
			t.Fatal(err)
		}
		now := time.Unix(2_000_000_000, 0)
		req := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-1)
		launcher := &recordingActivationLauncher{result: ActivationLaunchResult{State: ActivationLaunchSucceeded}}
		opts := activationTestOptions(launcher, now)
		opts.Probe = func(string, string, string) (OccupancySessionState, error) {
			return OccupancySessionUnknown, fmt.Errorf("runtime unreachable")
		}
		report, err := RunActivationScheduler(context.Background(), f.dm, opts)
		if err != nil {
			t.Fatal(err)
		}
		if launcher.callCount() != 0 || report.Unavailable != 1 {
			t.Fatalf("launcher=%d report=%+v", launcher.callCount(), report)
		}
		if len(report.Outcomes) == 0 || report.Outcomes[0].Reason != ActivationReasonManualUnverifiable {
			t.Fatalf("outcome reason = %+v, want %s", report.Outcomes, ActivationReasonManualUnverifiable)
		}
		var reqState, occState string
		if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, req.ID).Scan(&reqState); err != nil {
			t.Fatal(err)
		}
		if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_occupancy WHERE id = ?`, occ["receipt"]).Scan(&occState); err != nil {
			t.Fatal(err)
		}
		if reqState != ActivationStateUnavailable || occState != "occupied" {
			t.Fatalf("unknown barrier state: req=%s occ=%s", reqState, occState)
		}
	})

	for _, evidence := range []OccupancySessionState{OccupancySessionAbsent, OccupancySessionEnded} {
		t.Run("stale_occupancy_released_then_claim_"+string(evidence), func(t *testing.T) {
			f := newOrientFixture(t)
			seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"charlie": "charlie"})
			occ, err := RegisterActivationOccupancy(f.dm, map[string]interface{}{
				"project_id": orientProjA, "target": "charlie", "owner": "manual",
				"native_session_id": "ses_manual_stale", "idempotency_key": "manual-stale-" + string(evidence),
			})
			if err != nil {
				t.Fatal(err)
			}
			now := time.Unix(2_000_000_000, 0)
			seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-1)
			launcher := &recordingActivationLauncher{result: ActivationLaunchResult{State: ActivationLaunchSucceeded}}
			opts := activationTestOptions(launcher, now)
			opts.Probe = func(string, string, string) (OccupancySessionState, error) { return evidence, nil }
			report, err := RunActivationScheduler(context.Background(), f.dm, opts)
			if err != nil {
				t.Fatal(err)
			}
			if launcher.callCount() != 1 || report.Succeeded != 1 {
				t.Fatalf("launcher=%d report=%+v", launcher.callCount(), report)
			}
			var oldState string
			if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_occupancy WHERE id = ?`, occ["receipt"]).Scan(&oldState); err != nil {
				t.Fatal(err)
			}
			if oldState != "stale_released" {
				t.Fatalf("stale occupancy state = %q, want stale_released", oldState)
			}
		})
	}
}

func TestActivationSchedulerCapsAndInterval(t *testing.T) {
	t.Run("global_inflight_and_per_target", func(t *testing.T) {
		f := newOrientFixture(t)
		seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"alpha": "alpha", "charlie": "charlie"})
		now := time.Unix(2_000_000_000, 0)
		alpha := seedActivationTestRequest(t, f.dm, orientProjA, "alpha", now.Unix()-3)
		charlie := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-2)
		launcher := &recordingActivationLauncher{result: ActivationLaunchResult{State: ActivationLaunchRunning}}
		opts := activationTestOptions(launcher, now)
		opts.MaxInflight = 1
		report, err := RunActivationScheduler(context.Background(), f.dm, opts)
		if err != nil {
			t.Fatal(err)
		}
		if launcher.callCount() != 1 || report.Running != 1 || report.Deferred == 0 {
			t.Fatalf("launcher=%d report=%+v", launcher.callCount(), report)
		}
		// Alpha is now running; charlie stayed queued with no attempt.
		var alphaState, charlieState string
		if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, alpha.ID).Scan(&alphaState); err != nil {
			t.Fatal(err)
		}
		if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, charlie.ID).Scan(&charlieState); err != nil {
			t.Fatal(err)
		}
		if alphaState != ActivationStateRunning || charlieState != ActivationStateQueued {
			t.Fatalf("states alpha=%s charlie=%s", alphaState, charlieState)
		}
		var charlieAttempts int
		if err := f.dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM activation_attempts WHERE request_id = ?`, charlie.ID).Scan(&charlieAttempts); err != nil {
			t.Fatal(err)
		}
		if charlieAttempts != 0 {
			t.Fatalf("deferred target got %d attempts", charlieAttempts)
		}
		// A second tick with alpha still active must not launch charlie.
		opts.Probe = func(string, string, string) (OccupancySessionState, error) { return OccupancySessionActive, nil }
		if _, err := RunActivationScheduler(context.Background(), f.dm, opts); err != nil {
			t.Fatal(err)
		}
		if launcher.callCount() != 1 {
			t.Fatalf("second tick launched despite inflight cap: %d", launcher.callCount())
		}
	})

	t.Run("min_interval_blocks_then_allows_next_launch", func(t *testing.T) {
		f := newOrientFixture(t)
		seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"alpha": "alpha", "charlie": "charlie"})
		now := time.Unix(2_000_000_000, 0)
		seedActivationTestRequest(t, f.dm, orientProjA, "alpha", now.Unix()-2)
		seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-1)
		launcher := &recordingActivationLauncher{result: ActivationLaunchResult{State: ActivationLaunchSucceeded}}
		opts := activationTestOptions(launcher, now)
		opts.MaxInflight = 5
		opts.MinLaunchInterval = 60 * time.Second
		report, err := RunActivationScheduler(context.Background(), f.dm, opts)
		if err != nil {
			t.Fatal(err)
		}
		if launcher.callCount() != 1 || report.Deferred == 0 {
			t.Fatalf("min interval did not gate second launch: calls=%d report=%+v", launcher.callCount(), report)
		}
		now = now.Add(61 * time.Second)
		opts.Now = func() time.Time { return now }
		report, err = RunActivationScheduler(context.Background(), f.dm, opts)
		if err != nil {
			t.Fatal(err)
		}
		if launcher.callCount() != 2 || report.Succeeded != 1 {
			t.Fatalf("interval elapsed but launch did not run: calls=%d report=%+v", launcher.callCount(), report)
		}
	})

	t.Run("bounded_coalescing_leaves_excess_queued", func(t *testing.T) {
		f := newOrientFixture(t)
		seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"charlie": "charlie"})
		now := time.Unix(2_000_000_000, 0)
		r1 := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-3)
		r2 := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-2)
		r3 := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-1)
		launcher := &recordingActivationLauncher{result: ActivationLaunchResult{State: ActivationLaunchSucceeded}}
		opts := activationTestOptions(launcher, now)
		opts.MaxQueue = 2
		report, err := RunActivationScheduler(context.Background(), f.dm, opts)
		if err != nil {
			t.Fatal(err)
		}
		if report.Succeeded != 1 || launcher.callCount() != 1 {
			t.Fatalf("report=%+v calls=%d", report, launcher.callCount())
		}
		if got := launcher.callList()[0].RequestIDs; len(got) != 2 || got[0] != r1.ID || got[1] != r2.ID {
			t.Fatalf("first coalesced ids = %v, want [%s %s]", got, r1.ID, r2.ID)
		}
		var state string
		if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, r3.ID).Scan(&state); err != nil {
			t.Fatal(err)
		}
		if state != ActivationStateQueued {
			t.Fatalf("excess request state = %q, want queued", state)
		}
	})
}

func TestActivationSchedulerArbitraryTargetLabelsAndBounds(t *testing.T) {
	f := newOrientFixture(t)
	names := []string{"echo", "gamma", "operator"}
	orientations := map[string]string{"omega": "omega"}
	for _, name := range names {
		orientations[name] = name
	}
	seedActivationTestProject(t, f.dm, orientProjA, orientations)
	now := time.Unix(2_000_000_000, 0)
	reqs := map[string]activationLedgerRequest{}
	for i, name := range names {
		reqs[name] = seedActivationTestRequest(t, f.dm, orientProjA, name, now.Unix()-int64(len(names)-i))
	}
	// The reserved coordinator identity is refused even if a direct caller
	// mistakenly includes it in the allowlist.
	reqs["omega"] = seedActivationTestRequest(t, f.dm, orientProjA, "omega", now.Unix())
	launcher := &recordingActivationLauncher{result: ActivationLaunchResult{State: ActivationLaunchRunning}}
	opts := activationTestOptions(launcher, now)
	opts.TargetAllowlist = append(append([]string{}, names...), "omega")
	opts.MaxInflight = 2
	report, err := RunActivationScheduler(context.Background(), f.dm, opts)
	if err != nil {
		t.Fatalf("RunActivationScheduler: %v", err)
	}
	if launcher.callCount() != 2 || report.Running != 2 || report.Deferred == 0 {
		t.Fatalf("arbitrary-target bound pass: calls=%d report=%+v", launcher.callCount(), report)
	}
	for _, call := range launcher.callList() {
		if call.Target != call.Address || !optsContains(opts.TargetAllowlist, call.Target) {
			t.Fatalf("launch attribution = %+v", call)
		}
	}
	var operatorState string
	if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, reqs["operator"].ID).Scan(&operatorState); err != nil {
		t.Fatal(err)
	}
	var operatorAttempts int
	if err := f.dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM activation_attempts WHERE request_id = ?`, reqs["operator"].ID).Scan(&operatorAttempts); err != nil {
		t.Fatal(err)
	}
	if operatorState != ActivationStateQueued || operatorAttempts != 0 {
		t.Fatalf("deferred operator state=%s attempts=%d", operatorState, operatorAttempts)
	}
	var omegaState string
	if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, reqs["omega"].ID).Scan(&omegaState); err != nil {
		t.Fatal(err)
	}
	var omegaAttempts int
	if err := f.dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM activation_attempts WHERE request_id = ?`, reqs["omega"].ID).Scan(&omegaAttempts); err != nil {
		t.Fatal(err)
	}
	if omegaState != ActivationStateUnavailable || omegaAttempts != 0 {
		t.Fatalf("reserved omega state=%s attempts=%d", omegaState, omegaAttempts)
	}
}

func optsContains(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func TestActivationSchedulerFailureAndHardBarriers(t *testing.T) {
	t.Run("launcher_failed_releases_occupancy_and_does_not_retry", func(t *testing.T) {
		f := newOrientFixture(t)
		seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"charlie": "charlie"})
		now := time.Unix(2_000_000_000, 0)
		req := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-1)
		launcher := &recordingActivationLauncher{result: ActivationLaunchResult{State: ActivationLaunchFailed}}
		opts := activationTestOptions(launcher, now)
		report, err := RunActivationScheduler(context.Background(), f.dm, opts)
		if err != nil {
			t.Fatal(err)
		}
		if report.Failed != 1 || launcher.callCount() != 1 {
			t.Fatalf("report=%+v calls=%d", report, launcher.callCount())
		}
		if _, err := RunActivationScheduler(context.Background(), f.dm, opts); err != nil {
			t.Fatal(err)
		}
		if launcher.callCount() != 1 {
			t.Fatalf("failed request retried: calls=%d", launcher.callCount())
		}
		var reqState, attState, occState string
		if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, req.ID).Scan(&reqState); err != nil {
			t.Fatal(err)
		}
		if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_attempts WHERE request_id = ?`, req.ID).Scan(&attState); err != nil {
			t.Fatal(err)
		}
		if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_occupancy WHERE target = 'charlie' ORDER BY created_at DESC LIMIT 1`).Scan(&occState); err != nil {
			t.Fatal(err)
		}
		if reqState != ActivationStateFailed || attState != ActivationAttemptStateFailed || occState != "released" {
			t.Fatalf("states req=%s att=%s occ=%s", reqState, attState, occState)
		}
	})

	t.Run("launcher_not_started_fails_and_releases_occupancy", func(t *testing.T) {
		f := newOrientFixture(t)
		seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"charlie": "charlie"})
		now := time.Unix(2_000_000_000, 0)
		req := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-1)
		launcher := &recordingActivationLauncher{err: fmt.Errorf("%w: pre-spawn identity refusal", ErrActivationLaunchNotStarted)}
		opts := activationTestOptions(launcher, now)
		report, err := RunActivationScheduler(context.Background(), f.dm, opts)
		if err != nil {
			t.Fatal(err)
		}
		if report.Failed != 1 || launcher.callCount() != 1 {
			t.Fatalf("report=%+v calls=%d", report, launcher.callCount())
		}
		var reqState, attState, occState string
		if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, req.ID).Scan(&reqState); err != nil {
			t.Fatal(err)
		}
		if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_attempts WHERE request_id = ?`, req.ID).Scan(&attState); err != nil {
			t.Fatal(err)
		}
		if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_occupancy WHERE target = 'charlie' ORDER BY created_at DESC LIMIT 1`).Scan(&occState); err != nil {
			t.Fatal(err)
		}
		if reqState != ActivationStateFailed || attState != ActivationAttemptStateFailed || occState != "released" {
			t.Fatalf("not-started states req=%s att=%s occ=%s", reqState, attState, occState)
		}
	})

	t.Run("launcher_error_is_ambiguous_stale_no_retry_and_orphan_occupancy_released", func(t *testing.T) {
		f := newOrientFixture(t)
		seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"charlie": "charlie"})
		now := time.Unix(2_000_000_000, 0)
		req := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-1)
		launcher := &recordingActivationLauncher{err: fmt.Errorf("runtime lost after spawn")}
		opts := activationTestOptions(launcher, now)
		report, err := RunActivationScheduler(context.Background(), f.dm, opts)
		if err != nil {
			t.Fatal(err)
		}
		if report.Stale != 1 || launcher.callCount() != 1 {
			t.Fatalf("report=%+v calls=%d", report, launcher.callCount())
		}
		if _, err := RunActivationScheduler(context.Background(), f.dm, opts); err != nil {
			t.Fatal(err)
		}
		if launcher.callCount() != 1 {
			t.Fatalf("ambiguous attempt auto-retried: calls=%d", launcher.callCount())
		}
		var reqState, attState, occState string
		if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, req.ID).Scan(&reqState); err != nil {
			t.Fatal(err)
		}
		if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_attempts WHERE request_id = ?`, req.ID).Scan(&attState); err != nil {
			t.Fatal(err)
		}
		if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_occupancy WHERE target = 'charlie' ORDER BY created_at DESC LIMIT 1`).Scan(&occState); err != nil {
			t.Fatal(err)
		}
		// The attempt is a terminal stale hard barrier and is never retried.
		// The orphaned occupancy now releases on the next pass's authoritative
		// absent-session evidence (issue #398) instead of latching the global
		// untracked barrier forever.
		if reqState != ActivationStateStale || attState != ActivationAttemptStateStale || occState != "stale_released" {
			t.Fatalf("hard barrier states req=%s att=%s occ=%s", reqState, attState, occState)
		}
	})

	t.Run("launcher_panic_is_ambiguous_hard_barrier", func(t *testing.T) {
		f := newOrientFixture(t)
		seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"charlie": "charlie"})
		now := time.Unix(2_000_000_000, 0)
		req := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-1)
		launcher := &recordingActivationLauncher{fn: func(ActivationLaunchRequest) (ActivationLaunchResult, error) {
			panic("launcher panic")
		}}
		opts := activationTestOptions(launcher, now)
		report, err := RunActivationScheduler(context.Background(), f.dm, opts)
		if err != nil {
			t.Fatal(err)
		}
		if report.Stale != 1 {
			t.Fatalf("panic outcome report = %+v", report)
		}
		var reqState, attState, occState string
		if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, req.ID).Scan(&reqState); err != nil {
			t.Fatal(err)
		}
		if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_attempts WHERE request_id = ?`, req.ID).Scan(&attState); err != nil {
			t.Fatal(err)
		}
		if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_occupancy WHERE target = 'charlie' ORDER BY created_at DESC LIMIT 1`).Scan(&occState); err != nil {
			t.Fatal(err)
		}
		if reqState != ActivationStateStale || attState != ActivationAttemptStateStale || occState != "occupied" {
			t.Fatalf("panic hard barrier states req=%s att=%s occ=%s", reqState, attState, occState)
		}
	})
}

func TestActivationSchedulerRestartReconciliation(t *testing.T) {
	newRestartFixture := func(t *testing.T) (string, activationLedgerRequest, ActivationLaunchRequest) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "activation-scheduler.db")
		dm, err := NewDatabaseManager(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := dm.InitSchema(); err != nil {
			t.Fatal(err)
		}
		seedActivationTestProject(t, dm, orientProjA, map[string]string{"charlie": "charlie"})
		now := time.Unix(2_000_000_000, 0)
		req := seedActivationTestRequest(t, dm, orientProjA, "charlie", now.Unix()-1)
		launcher := &recordingActivationLauncher{result: ActivationLaunchResult{State: ActivationLaunchRunning}}
		opts := activationTestOptions(launcher, now)
		if _, err := RunActivationScheduler(context.Background(), dm, opts); err != nil {
			dm.Close()
			t.Fatal(err)
		}
		calls := launcher.callList()
		if len(calls) != 1 {
			dm.Close()
			t.Fatalf("initial launcher calls = %d", len(calls))
		}
		if err := dm.Close(); err != nil {
			t.Fatal(err)
		}
		return path, req, calls[0]
	}
	runRecovery := func(t *testing.T, path string, evidence OccupancySessionState, probeErr error) (ActivationRunReport, activationLedgerRequest) {
		t.Helper()
		dm, err := NewDatabaseManager(path)
		if err != nil {
			t.Fatal(err)
		}
		defer dm.Close()
		var req activationLedgerRequest
		if err := dm.SQLDB().QueryRow(
			`SELECT id, project_id, target, epoch, created_at FROM activation_requests LIMIT 1`,
		).Scan(&req.ID, &req.ProjectID, &req.Target, &req.Epoch, &req.CreatedAt); err != nil {
			t.Fatal(err)
		}
		launcher := &recordingActivationLauncher{result: ActivationLaunchResult{State: ActivationLaunchSucceeded}}
		opts := activationTestOptions(launcher, time.Unix(2_000_000_100, 0))
		opts.Probe = func(string, string, string) (OccupancySessionState, error) { return evidence, probeErr }
		report, err := RunActivationScheduler(context.Background(), dm, opts)
		if err != nil {
			t.Fatal(err)
		}
		if launcher.callCount() != 0 {
			t.Fatalf("recovery invoked launcher %d times", launcher.callCount())
		}
		return report, req
	}
	stateOf := func(t *testing.T, path string) (reqState, attState, occState string) {
		t.Helper()
		dm, err := NewDatabaseManager(path)
		if err != nil {
			t.Fatal(err)
		}
		defer dm.Close()
		if err := dm.SQLDB().QueryRow(`SELECT state FROM activation_requests LIMIT 1`).Scan(&reqState); err != nil {
			t.Fatal(err)
		}
		if err := dm.SQLDB().QueryRow(`SELECT state FROM activation_attempts LIMIT 1`).Scan(&attState); err != nil {
			t.Fatal(err)
		}
		if err := dm.SQLDB().QueryRow(`SELECT state FROM activation_occupancy LIMIT 1`).Scan(&occState); err != nil && err != sql.ErrNoRows {
			t.Fatal(err)
		}
		return
	}

	t.Run("active_unknown_preserve_running", func(t *testing.T) {
		for _, evidence := range []OccupancySessionState{OccupancySessionActive, OccupancySessionUnknown} {
			path, _, _ := newRestartFixture(t)
			report, _ := runRecovery(t, path, evidence, nil)
			rs, as, os := stateOf(t, path)
			if rs != ActivationStateRunning || as != ActivationAttemptStateRunning || os != "occupied" {
				t.Fatalf("evidence %s changed state: req=%s att=%s occ=%s", evidence, rs, as, os)
			}
			if report.Running != 1 || report.Reconciled != 1 {
				t.Fatalf("report = %+v", report)
			}
		}
	})

	t.Run("ended_reconciles_success_and_releases", func(t *testing.T) {
		path, _, _ := newRestartFixture(t)
		report, _ := runRecovery(t, path, OccupancySessionEnded, nil)
		rs, as, os := stateOf(t, path)
		if rs != ActivationStateSucceeded || as != ActivationAttemptStateSucceeded || os != "released" {
			t.Fatalf("ended recovery states req=%s att=%s occ=%s", rs, as, os)
		}
		if report.Succeeded != 1 || report.Reconciled != 1 {
			t.Fatalf("report = %+v", report)
		}
	})

	t.Run("absent_is_ambiguous_stale_and_releases_orphan_occupancy", func(t *testing.T) {
		path, _, _ := newRestartFixture(t)
		report, _ := runRecovery(t, path, OccupancySessionAbsent, nil)
		rs, as, os := stateOf(t, path)
		if rs != ActivationStateStale || as != ActivationAttemptStateStale || os != "stale_released" {
			t.Fatalf("absent recovery states req=%s att=%s occ=%s", rs, as, os)
		}
		if report.Stale != 1 || report.Reconciled != 1 {
			t.Fatalf("report = %+v", report)
		}
	})

	t.Run("pre_launch_claimed_recovery_fails_without_launch", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "prelaunch.db")
		dm, err := NewDatabaseManager(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := dm.InitSchema(); err != nil {
			t.Fatal(err)
		}
		seedActivationTestProject(t, dm, orientProjA, map[string]string{"charlie": "charlie"})
		now := time.Unix(2_000_000_000, 0)
		req := seedActivationTestRequest(t, dm, orientProjA, "charlie", now.Unix()-1)
		if _, err := dm.SQLDB().Exec(`UPDATE activation_requests SET state = 'claimed' WHERE id = ?`, req.ID); err != nil {
			t.Fatal(err)
		}
		if _, err := dm.SQLDB().Exec(
			`INSERT INTO activation_attempts (id, request_id, attempt, claim_epoch, owner, native_session_id, state, created_at)
			 VALUES ('att-00000000000000aa', ?, 1, ?, 'mpm-scheduler', 'ses_mpm_prelaunch', 'claimed', ?)`,
			req.ID, req.Epoch, now.Unix(),
		); err != nil {
			t.Fatal(err)
		}
		if err := dm.Close(); err != nil {
			t.Fatal(err)
		}
		report, _ := runRecovery(t, path, OccupancySessionAbsent, nil)
		rs, as, _ := stateOf(t, path)
		// No occupancy row exists for this pre-launch crash, so stateOf on
		// occupancy would fail; check just requests/attempts.
		if rs != ActivationStateFailed || as != ActivationAttemptStateFailed {
			t.Fatalf("pre-launch recovery states req=%s att=%s", rs, as)
		}
		if report.Failed != 1 {
			t.Fatalf("report = %+v", report)
		}
	})

	t.Run("epoch_fence_mismatch_refuses_mutation", func(t *testing.T) {
		path, _, _ := newRestartFixture(t)
		dm, err := NewDatabaseManager(path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := dm.SQLDB().Exec(`UPDATE activation_attempts SET claim_epoch = claim_epoch + 100`); err != nil {
			t.Fatal(err)
		}
		dm.Close()
		report, _ := runRecovery(t, path, OccupancySessionEnded, nil)
		rs, as, os := stateOf(t, path)
		if rs != ActivationStateRunning || os != "occupied" {
			t.Fatalf("fenced recovery mutated state req=%s occ=%s", rs, os)
		}
		if as != ActivationAttemptStateRunning {
			t.Fatalf("fenced recovery mutated attempt state: %s", as)
		}
		if report.Stale != 1 {
			t.Fatalf("report = %+v", report)
		}
	})
}

func TestActivationSchedulerRetryLimitRefusesQueuedRequestWithAttempt(t *testing.T) {
	f := newOrientFixture(t)
	seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"charlie": "charlie"})
	now := time.Unix(2_000_000_000, 0)
	req := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-1)
	if _, err := f.dm.SQLDB().Exec(
		`INSERT INTO activation_attempts (id, request_id, attempt, claim_epoch, owner, native_session_id, state, created_at)
		 VALUES ('att-00000000000000bb', ?, 1, ?, 'mpm-scheduler', 'ses_mpm_old', 'failed', ?)`,
		req.ID, req.Epoch, now.Unix(),
	); err != nil {
		t.Fatal(err)
	}
	launcher := &recordingActivationLauncher{result: ActivationLaunchResult{State: ActivationLaunchSucceeded}}
	report, err := RunActivationScheduler(context.Background(), f.dm, activationTestOptions(launcher, now))
	if err != nil {
		t.Fatal(err)
	}
	if launcher.callCount() != 0 || report.Deferred != 1 {
		t.Fatalf("retry limit not enforced: calls=%d report=%+v", launcher.callCount(), report)
	}
	if len(report.Outcomes) == 0 || report.Outcomes[0].Reason != ActivationReasonRetryLimit {
		t.Fatalf("outcomes = %+v, want retry_limit", report.Outcomes)
	}
}

func TestActivationSchedulerConcurrentTicksSingleLaunch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "concurrent.db")
	dm, err := NewDatabaseManager(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := dm.InitSchema(); err != nil {
		t.Fatal(err)
	}
	seedActivationTestProject(t, dm, orientProjA, map[string]string{"charlie": "charlie"})
	now := time.Unix(2_000_000_000, 0)
	seedActivationTestRequest(t, dm, orientProjA, "charlie", now.Unix()-1)
	defer dm.Close()

	launcher := &recordingActivationLauncher{result: ActivationLaunchResult{State: ActivationLaunchSucceeded}}
	opts := activationTestOptions(launcher, now)
	const workers = 4
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := RunActivationScheduler(context.Background(), dm, opts)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent RunActivationScheduler: %v", err)
		}
	}
	if launcher.callCount() != 1 {
		t.Fatalf("concurrent ticks launched %d times, want 1", launcher.callCount())
	}
	var attempts int
	if err := dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM activation_attempts`).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 {
		t.Fatalf("concurrent ticks created %d attempts, want 1", attempts)
	}
}
