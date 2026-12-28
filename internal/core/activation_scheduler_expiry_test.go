package internal

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

func TestActivationSchedulerExpiredWindowRefusesDispatchAndExpiresQueued(t *testing.T) {
	f := newOrientFixture(t)
	seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"charlie": "charlie"})
	now := time.Unix(2_000_000_000, 0)
	req := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-5)
	launcher := &recordingActivationLauncher{result: ActivationLaunchResult{State: ActivationLaunchSucceeded}}
	opts := activationTestOptions(launcher, now)
	opts.ExpiresAt = now.Unix() - 1
	report, err := RunActivationScheduler(context.Background(), f.dm, opts)
	if err != nil {
		t.Fatalf("RunActivationScheduler: %v", err)
	}
	if report.Claimed != 0 || report.Launched != 0 || report.Unavailable != 1 || launcher.callCount() != 0 {
		t.Fatalf("expired dispatch report=%+v calls=%d", report, launcher.callCount())
	}
	if len(report.Outcomes) != 1 || report.Outcomes[0].Reason != ActivationReasonExpired {
		t.Fatalf("expired outcomes = %+v", report.Outcomes)
	}
	var state, code, source string
	if err := f.dm.SQLDB().QueryRow(
		`SELECT state, failure_code, failure_source FROM activation_requests WHERE id = ?`, req.ID,
	).Scan(&state, &code, &source); err != nil {
		t.Fatal(err)
	}
	if state != ActivationStateUnavailable || code != ActivationReasonExpired || source != "activation_scheduler" {
		t.Fatalf("expired queued request = state=%s code=%s source=%s", state, code, source)
	}
	var attempts int
	if err := f.dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM activation_attempts WHERE request_id = ?`, req.ID).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 0 {
		t.Fatalf("expired queued request wrote %d attempts", attempts)
	}
}

func TestActivationSchedulerUnlimitedWindowDispatchesBeyondLegacyFiniteCap(t *testing.T) {
	f := newOrientFixture(t)
	seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"charlie": "charlie"})
	now := time.Unix(2_000_000_000, 0)
	launcher := &recordingActivationLauncher{result: ActivationLaunchResult{State: ActivationLaunchSucceeded}}
	for i := 0; i < 3; i++ {
		seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-int64(3-i))
		opts := activationTestOptions(launcher, now)
		opts.UnlimitedLaunches = true
		opts.MaxTotalLaunches = 0
		opts.ExpiresAt = now.Add(time.Hour).Unix()
		report, err := RunActivationScheduler(context.Background(), f.dm, opts)
		if err != nil {
			t.Fatalf("limitless dispatch %d: %v", i, err)
		}
		if report.Succeeded != 1 || report.Claimed != 1 {
			t.Fatalf("limitless dispatch %d report=%+v", i, report)
		}
	}
	if launcher.callCount() != 3 {
		t.Fatalf("unlimited window launches = %d, want 3", launcher.callCount())
	}
}

func TestActivationSchedulerRunningWorkUnaffectedWhileExpired(t *testing.T) {
	f := newOrientFixture(t)
	seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"charlie": "charlie"})
	now := time.Unix(2_000_000_000, 0)
	seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-2)
	launcher := &recordingActivationLauncher{result: ActivationLaunchResult{State: ActivationLaunchRunning}}
	opts := activationTestOptions(launcher, now)
	opts.ExpiresAt = now.Add(time.Hour).Unix()
	first, err := RunActivationScheduler(context.Background(), f.dm, opts)
	if err != nil || first.Running != 1 {
		t.Fatalf("initial running dispatch report=%+v err=%v", first, err)
	}
	// A second queued request exists when the window expires. The running
	// session is reconciled as still active and is never killed/failed by
	// expiry; the queued request becomes unavailable expired with no launch.
	queued := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-1)
	expiredAt := now.Add(time.Minute)
	optsExpired := activationTestOptions(launcher, expiredAt)
	optsExpired.ExpiresAt = expiredAt.Unix()
	optsExpired.Probe = func(string, string, string) (OccupancySessionState, error) {
		return OccupancySessionActive, nil
	}
	report, err := RunActivationScheduler(context.Background(), f.dm, optsExpired)
	if err != nil {
		t.Fatalf("expired reconcile: %v", err)
	}
	if report.Running != 1 || report.Reconciled != 1 || report.Launched != 0 || launcher.callCount() != 1 {
		t.Fatalf("expired reconcile report=%+v calls=%d", report, launcher.callCount())
	}
	var runningState string
	if err := f.dm.SQLDB().QueryRow(
		`SELECT state FROM activation_requests WHERE state = 'running' LIMIT 1`,
	).Scan(&runningState); err != nil {
		t.Fatalf("running request gone: %v", err)
	}
	var queuedState, code string
	if err := f.dm.SQLDB().QueryRow(
		`SELECT state, failure_code FROM activation_requests WHERE id = ?`, queued.ID,
	).Scan(&queuedState, &code); err != nil {
		t.Fatal(err)
	}
	if queuedState != ActivationStateUnavailable || code != ActivationReasonExpired {
		t.Fatalf("queued at expiry = state=%s code=%s", queuedState, code)
	}
}

func TestActivationSchedulerBoundaryRaceRefusesClaimAndExpiresQueued(t *testing.T) {
	f := newOrientFixture(t)
	seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"charlie": "charlie"})
	active := time.Unix(2_000_000_000, 0)
	expired := active.Add(time.Second)
	req := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", active.Unix()-1)
	launcher := &recordingActivationLauncher{result: ActivationLaunchResult{State: ActivationLaunchSucceeded}}
	var calls atomic.Int64
	// Fresh queued work has no in-flight reconciliation, so the first three
	// clock reads cover the pass guard, group pre-check and now capture;
	// the fourth is the claim transaction re-check at the boundary.
	opts := activationTestOptions(launcher, active)
	opts.Now = func() time.Time {
		if calls.Add(1) >= 4 {
			return expired
		}
		return active
	}
	opts.ExpiresAt = expired.Unix()
	report, err := RunActivationScheduler(context.Background(), f.dm, opts)
	if err != nil {
		t.Fatalf("boundary race run: %v", err)
	}
	if report.Claimed != 0 || report.Launched != 0 || report.Unavailable != 1 || launcher.callCount() != 0 {
		t.Fatalf("boundary race report=%+v calls=%d clockCalls=%d", report, launcher.callCount(), calls.Load())
	}
	var state, code string
	if err := f.dm.SQLDB().QueryRow(
		`SELECT state, failure_code FROM activation_requests WHERE id = ?`, req.ID,
	).Scan(&state, &code); err != nil {
		t.Fatal(err)
	}
	if state != ActivationStateUnavailable || code != ActivationReasonExpired {
		t.Fatalf("boundary race request = state=%s code=%s", state, code)
	}
	var attempts int
	if err := f.dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM activation_attempts WHERE request_id = ?`, req.ID).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 0 {
		t.Fatalf("boundary race wrote %d attempts", attempts)
	}
}

func TestActivationSchedulerBoundaryRaceAfterClaimRefusesLaunchAndReleasesOccupancy(t *testing.T) {
	f := newOrientFixture(t)
	seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"charlie": "charlie"})
	active := time.Unix(2_000_000_000, 0)
	expired := active.Add(time.Second)
	req := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", active.Unix()-1)
	launcher := &recordingActivationLauncher{result: ActivationLaunchResult{State: ActivationLaunchSucceeded}}
	var calls atomic.Int64
	// Calls: pass guard, group pre-check, now capture, claim-tx check are
	// active; the pre-launch fence inside finishActivation is expired.
	opts := activationTestOptions(launcher, active)
	opts.Now = func() time.Time {
		if calls.Add(1) >= 5 {
			return expired
		}
		return active
	}
	opts.ExpiresAt = expired.Unix()
	report, err := RunActivationScheduler(context.Background(), f.dm, opts)
	if err != nil {
		t.Fatalf("post-claim boundary race run: %v", err)
	}
	if report.Unavailable != 1 || report.Launched != 0 || launcher.callCount() != 0 {
		t.Fatalf("post-claim race report=%+v calls=%d clockCalls=%d", report, launcher.callCount(), calls.Load())
	}
	var state, code string
	if err := f.dm.SQLDB().QueryRow(
		`SELECT state, failure_code FROM activation_requests WHERE id = ?`, req.ID,
	).Scan(&state, &code); err != nil {
		t.Fatal(err)
	}
	if state != ActivationStateUnavailable || code != ActivationReasonExpired {
		t.Fatalf("post-claim race request = state=%s code=%s", state, code)
	}
	var occState string
	if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_occupancy LIMIT 1`).Scan(&occState); err != nil {
		t.Fatal(err)
	}
	if occState != "released" {
		t.Fatalf("post-claim race occupancy = %s, want released", occState)
	}
}
