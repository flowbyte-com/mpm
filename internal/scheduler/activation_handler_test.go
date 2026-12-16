package scheduler

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	core "github.com/flowbyte-com/mpm-core"
)

var schedulerActivationSeed atomic.Int64

func seedSchedulerActivationFixture(t *testing.T, dm *core.DatabaseManager) (string, string) {
	t.Helper()
	project := "cpj-aaaaaaaaaaaaaaaa"
	target := "charlie"
	if _, err := dm.SQLDB().Exec(`INSERT OR IGNORE INTO projects (id) VALUES (?)`, project); err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	if _, err := dm.SQLDB().Exec(
		`INSERT OR IGNORE INTO agent_orientations
		 (agent_id, project_id, address, is_current, created_at, updated_at, created_by)
		 VALUES (?, ?, ?, 1, ?, ?, 'operator')`,
		target, project, target, now, now,
	); err != nil {
		t.Fatal(err)
	}
	var epoch int64
	if err := dm.WithTx(func(node core.DBNode) error {
		return node.QueryRowTracked(
			`UPDATE activation_epochs SET next_epoch = next_epoch + 1
			  WHERE scope = 'activation' RETURNING next_epoch - 1`,
		).Scan(&epoch)
	}); err != nil {
		t.Fatal(err)
	}
	n := schedulerActivationSeed.Add(1)
	reqID := fmt.Sprintf("req-%016x", n)
	msgID := fmt.Sprintf("msg-%016x", n)
	if _, err := dm.SQLDB().Exec(
		`INSERT INTO activation_requests
		 (id, project_id, requester, target, message_id, reason, idempotency_key, state, epoch, created_at)
		 VALUES (?, ?, 'omega', ?, ?, 'scheduler activation', ?, 'queued', ?, ?)`,
		reqID, project, target, msgID, fmt.Sprintf("activation-tick-key-%d", n), epoch, now,
	); err != nil {
		t.Fatal(err)
	}
	return project, reqID
}

func TestActivationTickHandlerDisabledByDefault(t *testing.T) {
	dm := core.NewTestDM(t)
	_, reqID := seedSchedulerActivationFixture(t, dm)
	launcher := core.ActivationLauncherFunc(func(context.Context, core.ActivationLaunchRequest) (core.ActivationLaunchResult, error) {
		t.Fatal("disabled activation handler invoked launcher")
		return core.ActivationLaunchResult{}, nil
	})
	h := NewActivationTickHandler(dm, testLogger())
	h.launcher = launcher
	if err := h.TickHandler()(context.Background()); err != nil {
		t.Fatalf("disabled tick: %v", err)
	}
	var state string
	if err := dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, reqID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != core.ActivationStateQueued {
		t.Fatalf("disabled handler changed request state to %q", state)
	}
	var attempts int
	if err := dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM activation_attempts`).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 0 {
		t.Fatalf("disabled handler created %d attempts", attempts)
	}
}

func TestActivationTickHandlerEnabledWithoutLauncherFailsClosed(t *testing.T) {
	dm := core.NewTestDM(t)
	_, reqID := seedSchedulerActivationFixture(t, dm)
	if _, err := dm.SaveSystemConfig(ActivationEnabledKey, "1", "1", ""); err != nil {
		t.Fatal(err)
	}
	h := NewActivationTickHandler(dm, testLogger())
	if err := h.TickHandler()(context.Background()); err != nil {
		t.Fatalf("enabled nil-launcher tick: %v", err)
	}
	var state string
	if err := dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, reqID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != core.ActivationStateQueued {
		t.Fatalf("nil launcher changed request state to %q", state)
	}
	var attempts int
	if err := dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM activation_attempts`).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 0 {
		t.Fatalf("nil launcher created %d attempts", attempts)
	}
}

func TestActivationTickHandlerEnabledThroughRealSchedulerTick(t *testing.T) {
	dm := core.NewTestDM(t)
	project, reqID := seedSchedulerActivationFixture(t, dm)
	if _, err := dm.SaveSystemConfig(ActivationEnabledKey, "1", "1", ""); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	var got core.ActivationLaunchRequest
	launcher := core.ActivationLauncherFunc(func(_ context.Context, req core.ActivationLaunchRequest) (core.ActivationLaunchResult, error) {
		calls.Add(1)
		got = req
		return core.ActivationLaunchResult{State: core.ActivationLaunchSucceeded}, nil
	})
	handler := NewActivationTickHandler(dm, testLogger())
	handler.launcher = launcher
	handler.probe = func(string, string, string) (core.OccupancySessionState, error) {
		return core.OccupancySessionAbsent, nil
	}
	handler.now = func() time.Time { return time.Unix(2_000_000_000, 0) }

	s, err := New(dm.SQLDB(), testLogger())
	if err != nil {
		t.Fatalf("scheduler.New: %v", err)
	}
	s.RegisterTickHandler("agent_activation", handler.TickHandler())
	if _, err := s.Tick(context.Background()); err != nil {
		t.Fatalf("scheduler Tick: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("launcher calls = %d, want 1", calls.Load())
	}
	if got.ProjectID != project || got.Target != "charlie" || got.Address != "charlie" ||
		got.Owner != core.ActivationSchedulerOwner || len(got.RequestIDs) != 1 || got.RequestIDs[0] != reqID {
		t.Fatalf("launch request = %+v", got)
	}
	var state string
	if err := dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, reqID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != core.ActivationStateSucceeded {
		t.Fatalf("request state = %q, want succeeded", state)
	}
}

func TestActivationTickHandlerConcurrentTicksSingleLaunch(t *testing.T) {
	path := filepath.Join(t.TempDir(), "scheduler-activation.db")
	dm, err := core.NewDatabaseManager(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := dm.InitSchema(); err != nil {
		t.Fatal(err)
	}
	defer dm.Close()
	_, reqID := seedSchedulerActivationFixture(t, dm)
	if _, err := dm.SaveSystemConfig(ActivationEnabledKey, "1", "1", ""); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	launcher := core.ActivationLauncherFunc(func(context.Context, core.ActivationLaunchRequest) (core.ActivationLaunchResult, error) {
		calls.Add(1)
		return core.ActivationLaunchResult{State: core.ActivationLaunchSucceeded}, nil
	})
	handler := NewActivationTickHandler(dm, testLogger())
	handler.launcher = launcher
	handler.probe = func(string, string, string) (core.OccupancySessionState, error) {
		return core.OccupancySessionAbsent, nil
	}
	handler.now = func() time.Time { return time.Unix(2_000_000_000, 0) }
	tick := handler.TickHandler()

	const workers = 4
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- tick(context.Background())
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("concurrent tick: %v", err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("concurrent ticks launched %d times, want 1", calls.Load())
	}
	var state string
	if err := dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, reqID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != core.ActivationStateSucceeded {
		t.Fatalf("request state = %q, want succeeded", state)
	}
}
