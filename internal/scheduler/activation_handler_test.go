package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	core "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/activationlaunch"
	"github.com/flowbyte-com/mpm-core/projectbinding"
)

var schedulerActivationSeed atomic.Int64

func seedSchedulerActivationFixture(t *testing.T, dm *core.DatabaseManager) (string, string) {
	t.Helper()
	return seedSchedulerTarget(t, dm, "charlie", time.Now().Unix())
}

func seedSchedulerTarget(t *testing.T, dm *core.DatabaseManager, target string, now int64) (string, string) {
	t.Helper()
	project := "cpj-aaaaaaaaaaaaaaaa"
	if _, err := dm.SQLDB().Exec(`INSERT OR IGNORE INTO projects (id) VALUES (?)`, project); err != nil {
		t.Fatal(err)
	}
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

func enableSchedulerActivation(t *testing.T, dm *core.DatabaseManager, budget int64) {
	t.Helper()
	for key, raw := range map[string]string{
		ActivationEnabledKey:                         "1",
		ActivationMaxTotalLaunchesKey:                fmt.Sprintf("%d", budget),
		activationlaunch.ConfigKeyBudgetBaseRequests: "0",
		activationlaunch.ConfigKeyBudgetBaseLaunches: "0",
	} {
		if _, err := dm.SaveSystemConfig(key, raw, raw, ""); err != nil {
			t.Fatal(err)
		}
	}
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
	enableSchedulerActivation(t, dm, 100)
	// No production launcher configuration exists for this fixture.
	t.Setenv(activationlaunch.EnvConfigPath, filepath.Join(t.TempDir(), "absent-activation-launch.json"))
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

// TestActivationTickHandlerProductionLauncherThroughConfig exercises the
// real production-launcher wiring: activation.enabled=1 plus an operator
// config file (no injected launcher), real Scheduler.Tick, real OpenCode
// Runtime subprocess path against a controlled fake opencode executable.
func TestActivationTickHandlerProductionLauncherThroughConfig(t *testing.T) {
	dm := core.NewTestDM(t)
	project, reqID := seedSchedulerActivationFixture(t, dm)
	workspace := t.TempDir()
	id, err := projectbinding.BindingIdentity(workspace)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dm.SQLDB().Exec(
		`INSERT INTO project_bindings (project_id, binding_key, kind, created_at, created_by)
		 VALUES (?, ?, ?, ?, 'operator')`,
		project, id.Key, id.Kind, time.Now().Unix(),
	); err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	bin := filepath.Join(t.TempDir(), "fake-opencode")
	script := `#!/bin/sh
state_dir='` + stateDir + `'
workspace='` + workspace + `'
case "$*" in
  *"debug agents"*) echo '[{"id":"build","mode":"primary","permissions":[]}]'; exit 0;;
  *"run"*)
    pwd > "$state_dir/run_pwd"
    : > "$state_dir/run_args"
    prev=""
    for a in "$@"; do
      printf '%s\n' "$a" >> "$state_dir/run_args"
      if [ "$prev" = "--session" ]; then printf '%s' "$a" > "$state_dir/session"; fi
      if [ "$prev" = "--agent" ]; then printf '%s' "$a" > "$state_dir/agent"; fi
      prev="$a"
    done
    exit 0;;
  *"session.list"*)
    sid=$(cat "$state_dir/session" 2>/dev/null)
    ag=$(cat "$state_dir/agent" 2>/dev/null)
    printf '{"data":[{"id":"%s","agent":"%s","model":{"id":"model","providerID":"test","variant":"default"},"outcome":"succeeded","location":{"directory":"%s"},"permissions":[]}]}\n' "$sid" "$ag" "$workspace"
    exit 0;;
esac
exit 42
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(t.TempDir(), "activation-launch.json")
	cfgBody, err := json.Marshal(activationlaunch.Config{
		OpenCodeBin: bin,
		Targets: map[string]activationlaunch.Target{
			"charlie": {Workspace: workspace, Agent: "build", Model: "test/model", TimeoutSeconds: 5},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfgPath, cfgBody, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(activationlaunch.EnvConfigPath, cfgPath)
	cfgObj := activationlaunch.Config{
		OpenCodeBin: bin,
		Targets: map[string]activationlaunch.Target{
			"charlie": {Workspace: workspace, Agent: "build", Model: "test/model", TimeoutSeconds: 5},
		},
	}
	if _, err := activationlaunch.ArmPilot(dm, cfgObj, activationlaunch.ArmParams{
		MaxTotalLaunches: 100, MinIntervalSeconds: 0, MaxInflight: 1, MaxQueue: 50,
	}); err != nil {
		t.Fatalf("arm production fixture: %v", err)
	}
	handler := NewActivationTickHandler(dm, testLogger())
	handler.now = func() time.Time { return time.Unix(2_000_000_000, 0) }

	s, err := New(dm.SQLDB(), testLogger())
	if err != nil {
		t.Fatalf("scheduler.New: %v", err)
	}
	s.RegisterTickHandler("agent_activation", handler.TickHandler())
	if _, err := s.Tick(context.Background()); err != nil {
		t.Fatalf("scheduler Tick: %v", err)
	}
	var reqState string
	if err := dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, reqID).Scan(&reqState); err != nil {
		t.Fatal(err)
	}
	if reqState != core.ActivationStateSucceeded {
		t.Fatalf("request state = %q, want succeeded", reqState)
	}
	var sessionID string
	if err := dm.SQLDB().QueryRow(`SELECT native_session_id FROM activation_attempts WHERE request_id = ?`, reqID).Scan(&sessionID); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(readTestFile(t, filepath.Join(stateDir, "session"))); got != sessionID {
		t.Fatalf("launch session id = %q, want exact attempt session %q", got, sessionID)
	}
	if got := strings.TrimSpace(readTestFile(t, filepath.Join(stateDir, "run_pwd"))); got != workspace {
		t.Fatalf("launcher cwd = %q, want exact registered workspace %q", got, workspace)
	}
	args := strings.Split(strings.TrimSpace(readTestFile(t, filepath.Join(stateDir, "run_args"))), "\n")
	if len(args) == 0 || args[len(args)-1] != "You are Charlie. Check MPM." {
		t.Fatalf("bootstrap prompt argv = %v", args)
	}
	var attemptState, occState string
	if err := dm.SQLDB().QueryRow(`SELECT state FROM activation_attempts WHERE request_id = ?`, reqID).Scan(&attemptState); err != nil {
		t.Fatal(err)
	}
	if err := dm.SQLDB().QueryRow(`SELECT state FROM activation_occupancy WHERE native_session_id = ?`, sessionID).Scan(&occState); err != nil {
		t.Fatal(err)
	}
	if attemptState != core.ActivationAttemptStateSucceeded || occState != "released" {
		t.Fatalf("attempt=%s occupancy=%s, want succeeded/released", attemptState, occState)
	}
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(b)
}

func TestActivationTickHandlerEnabledThroughRealSchedulerTick(t *testing.T) {
	dm := core.NewTestDM(t)
	project, reqID := seedSchedulerActivationFixture(t, dm)
	enableSchedulerActivation(t, dm, 100)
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
	enableSchedulerActivation(t, dm, 100)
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
