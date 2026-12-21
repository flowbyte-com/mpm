package scheduler

import (
	"context"
	"encoding/json"
	"github.com/flowbyte-com/mpm-core/activationlaunch"
	"github.com/flowbyte-com/mpm-core/projectbinding"
	"os"
	"path/filepath"
	"testing"
	"time"

	core "github.com/flowbyte-com/mpm-core"
)

// Simulate separate maintenance ticks with the first session still active.
// A session absent from the runtime index during startup must never be
// reconciled out from under its owning worker.
func TestParallelActivationAcrossTicks(t *testing.T) {
	dm := core.NewTestDM(t)
	now := time.Unix(2000000000, 0)
	names := []string{"alpha", "charlie", "third"}
	for i, name := range names {
		seedSchedulerTarget(t, dm, name, now.Unix()-10+int64(i))
	}
	ctx, cancel := context.WithCancel(context.Background())
	var workers core.ActivationWorkers
	defer workers.Wait()
	defer cancel()
	started := make(chan string, 5)
	release := make(chan struct{})
	opts := core.ActivationSchedulerOptions{
		Workers: &workers, Owner: core.ActivationSchedulerOwner, MaxInflight: 2, MaxQueue: 5,
		TargetAllowlist: names, MinLaunchInterval: time.Minute, MaxTotalLaunches: 4,
		Workspaces: map[string]string{"alpha": "/repo", "charlie": "/other", "third": "/third"},
		Now:        func() time.Time { return now },
		Probe: func(string, string, string) (core.OccupancySessionState, error) {
			t.Error("probed an owned session")
			return core.OccupancySessionAbsent, nil
		},
		Launcher: core.ActivationLauncherFunc(func(ctx context.Context, r core.ActivationLaunchRequest) (core.ActivationLaunchResult, error) {
			started <- r.Target
			select {
			case <-release:
				return core.ActivationLaunchResult{State: core.ActivationLaunchSucceeded}, nil
			case <-ctx.Done():
				return core.ActivationLaunchResult{}, ctx.Err()
			}
		}),
	}
	tick := func(want int) {
		t.Helper()
		r, err := core.RunActivationScheduler(ctx, dm, opts)
		if err != nil || r.Launched != want {
			t.Fatalf("expected %d launches, got %+v err=%v", want, r, err)
		}
	}
	expect := func(want string) {
		t.Helper()
		select {
		case got := <-started:
			if got != want {
				t.Fatalf("started %s, want %s", got, want)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("missing %s", want)
		}
	}
	tick(1)
	expect("alpha")
	now = now.Add(59 * time.Second)
	tick(0)
	now = now.Add(time.Second)
	tick(1)
	expect("charlie")
	now = now.Add(time.Minute)
	tick(0)
	var running int
	if err := dm.SQLDB().QueryRow("SELECT count(*) FROM activation_requests WHERE state='running'").Scan(&running); err != nil || running != 2 {
		t.Fatalf("running=%d err=%v", running, err)
	}
	close(release)
	workers.Wait()
	tick(1)
	expect("third")
	workers.Wait()
	var successful int
	if err := dm.SQLDB().QueryRow("SELECT count(*) FROM activation_requests WHERE state='succeeded'").Scan(&successful); err != nil || successful != 3 {
		t.Fatalf("succeeded=%d err=%v", successful, err)
	}
}

func TestParallelActivationWorkspaceAndCancellation(t *testing.T) {
	dm := core.NewTestDM(t)
	_, first := seedSchedulerTarget(t, dm, "alpha", 1)
	_, other := seedSchedulerTarget(t, dm, "charlie", 2)
	ctx, cancel := context.WithCancel(context.Background())
	var workers core.ActivationWorkers
	defer workers.Wait()
	defer cancel()
	started := make(chan struct{}, 2)
	opts := core.ActivationSchedulerOptions{Workers: &workers, MaxInflight: 2,
		Workspaces: map[string]string{"alpha": "/one", "charlie": "/one/nested"},
		Launcher: core.ActivationLauncherFunc(func(ctx context.Context, r core.ActivationLaunchRequest) (core.ActivationLaunchResult, error) {
			started <- struct{}{}
			<-ctx.Done()
			return core.ActivationLaunchResult{}, ctx.Err()
		})}
	for _, p := range []string{"/one/nested", "/one", "/", ""} {
		opts.Workspaces["charlie"] = p
		r, err := core.RunActivationScheduler(ctx, dm, opts)
		if err != nil || r.Deferred != 1 {
			t.Fatalf("path %q: %+v %v", p, r, err)
		}
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("first worker did not launch")
	}
	cancel()
	workers.Wait()
	for id, want := range map[string]string{first: "stale", other: "queued"} {
		var state string
		if err := dm.SQLDB().QueryRow("SELECT state FROM activation_requests WHERE id=?", id).Scan(&state); err != nil || state != want {
			t.Fatalf("state=%q want=%q err=%v", state, want, err)
		}
	}
}
func TestParallelActivationDaemon(t *testing.T) {
	dm := core.NewTestDM(t)
	base := t.TempDir()
	bin := filepath.Join(base, "opencode")
	// Both subprocesses must be in their respective working directories
	// before either can finish. No provider calls or live sessions.
	script := `#!/bin/sh
case "$*" in
 *"debug agents"*) echo '[{"id":"build","mode":"primary","permissions":[]}]';;
 *"run"*)
    prev=""
    for arg in "$@"; do
      if [ "$prev" = "--session" ]; then printf '%s' "$arg" > session; fi
      prev="$arg"
    done
    while [ ! -s ../alpha/session ] || [ ! -s ../charlie/session ]; do sleep 0.05; done;;
 *"session.list"*)
    printf '{"data":['
    sep=""
    for dir in "${0%/*}/alpha" "${0%/*}/charlie"; do
      printf '%s{"id":"%s","agent":"build","model":{"id":"model","providerID":"test","variant":"default"},"outcome":"succeeded","location":{"directory":"%s"},"permissions":[]}' "$sep" "$(cat "$dir/session")" "$dir"
      sep=","
    done
    printf ']}\n';;
 *) exit 42;;
esac
`
	if err := os.WriteFile(bin, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	cfg := activationlaunch.Config{OpenCodeBin: bin, Targets: map[string]activationlaunch.Target{}}
	ids := map[string]string{}
	for _, target := range []string{"alpha", "charlie"} {
		project, id := seedSchedulerTarget(t, dm, target, time.Now().Unix())
		ids[target] = id
		workspace := filepath.Join(base, target)
		if err := os.Mkdir(workspace, 0700); err != nil {
			t.Fatal(err)
		}
		binding, err := projectbinding.BindingIdentity(workspace)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := dm.SQLDB().Exec("INSERT INTO project_bindings (project_id,binding_key,kind,created_at,created_by) VALUES (?,?,?,?,'operator')", project, binding.Key, binding.Kind, time.Now().Unix()); err != nil {
			t.Fatal(err)
		}
		cfg.Targets[target] = activationlaunch.Target{Workspace: workspace, Agent: "build", Model: "test/model", TimeoutSeconds: 5}
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(base, "activation-launch.json")
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(activationlaunch.EnvConfigPath, path)
	if _, err := activationlaunch.ArmPilot(dm, cfg, activationlaunch.ArmParams{MaxTotalLaunches: 2, MaxQueue: 2, MaxInflight: 2}); err != nil {
		t.Fatal(err)
	}
	s, err := New(dm.SQLDB(), testLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.RegisterAgentActivation(NewActivationTickHandler(dm, testLogger()))
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if _, err := s.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	s.activationWG.Wait()
	s.launches.Wait()
	for target, id := range ids {
		var sid, state string
		if err := dm.SQLDB().QueryRow("SELECT native_session_id,state FROM activation_attempts WHERE request_id=?", id).Scan(&sid, &state); err != nil {
			t.Fatal(err)
		}
		if state != "succeeded" || sid != readTestFile(t, filepath.Join(base, target, "session")) {
			t.Fatalf("%s: unexpected %s (%s)", target, state, sid)
		}
	}
}

func TestParallelActivationRestartBarrier(t *testing.T) {
	dm := core.NewTestDM(t)
	seedSchedulerTarget(t, dm, "alpha", 1)
	ctx := context.Background()
	opts := core.ActivationSchedulerOptions{MaxInflight: 2, Launcher: core.ActivationLauncherFunc(func(context.Context, core.ActivationLaunchRequest) (core.ActivationLaunchResult, error) {
		return core.ActivationLaunchResult{State: core.ActivationLaunchRunning}, nil
	})}
	if r, err := core.RunActivationScheduler(ctx, dm, opts); err != nil || r.Running != 1 {
		t.Fatalf("seed: %+v %v", r, err)
	}
	seedSchedulerTarget(t, dm, "charlie", 2)
	opts.Workers = &core.ActivationWorkers{}
	defer opts.Workers.Wait()
	opts.Workspaces = map[string]string{"alpha": "/first", "charlie": "/second"}
	evidence := core.OccupancySessionUnknown
	opts.Probe = func(string, string, string) (core.OccupancySessionState, error) { return evidence, nil }
	if r, err := core.RunActivationScheduler(ctx, dm, opts); err != nil || r.Launched != 0 || r.Deferred != 1 {
		t.Fatalf("recovery: %+v %v", r, err)
	}
	evidence = core.OccupancySessionEnded
	if r, err := core.RunActivationScheduler(ctx, dm, opts); err != nil || r.Launched != 1 || r.Reconciled != 1 {
		t.Fatalf("after recovery: %+v %v", r, err)
	}
}
