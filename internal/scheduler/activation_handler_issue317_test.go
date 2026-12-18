package scheduler

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	core "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/activationlaunch"
	"github.com/flowbyte-com/mpm-core/projectbinding"
)

func issue317FakeOpenCode(t *testing.T, workspace, stateDir string) string {
	t.Helper()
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
      if [ "$prev" = "--model" ]; then printf '%s' "$a" > "$state_dir/model"; fi
      prev="$a"
    done
    exit 0;;
  *"session.list"*)
    sid=$(cat "$state_dir/session" 2>/dev/null)
    ag=$(cat "$state_dir/agent" 2>/dev/null)
    md=$(cat "$state_dir/model" 2>/dev/null)
    variant="default"
    case "$md" in *"#"*) variant="${md#*#}"; md="${md%%#*}";; esac
    case "$md" in */*) prov="${md%%/*}"; mid="${md#*/}";; *) prov="test"; mid="$md";; esac
    printf '{"data":[{"id":"%s","agent":"%s","model":{"id":"%s","providerID":"%s","variant":"%s"},"outcome":"succeeded","location":{"directory":"%s"},"permissions":[]}]}\n' "$sid" "$ag" "$mid" "$prov" "$variant" "$workspace"
    exit 0;;
esac
exit 42
`
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func writeIssue317LaunchConfig(t *testing.T, path string, cfg activationlaunch.Config) {
	t.Helper()
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestActivationTickHandlerPolicyMismatchRequiresReArm(t *testing.T) {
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
	bin := issue317FakeOpenCode(t, workspace, stateDir)
	cfgPath := filepath.Join(t.TempDir(), "activation-launch.json")
	t.Setenv(activationlaunch.EnvConfigPath, cfgPath)
	cfgV1 := activationlaunch.Config{
		OpenCodeBin: bin,
		Targets: map[string]activationlaunch.Target{"charlie": {
			Workspace: workspace, Agent: "build", TimeoutSeconds: 5,
			ApprovedChoices: []activationlaunch.ModelChoice{
				{Model: "test/model", Variant: "default", Default: true},
			},
		}},
	}
	writeIssue317LaunchConfig(t, cfgPath, cfgV1)
	if _, err := activationlaunch.ArmPilot(dm, cfgV1, activationlaunch.ArmParams{
		MaxTotalLaunches: 1, MinIntervalSeconds: 0, MaxInflight: 1, MaxQueue: 5,
	}); err != nil {
		t.Fatalf("arm v1: %v", err)
	}

	// Edit the live config to a different approved policy without re-arming:
	// the production handler must refuse to claim anything.
	cfgV2 := cfgV1
	cfgV2.Targets = map[string]activationlaunch.Target{"charlie": {
		Workspace: workspace, Agent: "build", TimeoutSeconds: 5,
		ApprovedChoices: []activationlaunch.ModelChoice{
			{Model: "changed/model", Variant: "default", Default: true},
		},
	}}
	writeIssue317LaunchConfig(t, cfgPath, cfgV2)
	handler := NewActivationTickHandler(dm, testLogger())
	handler.now = func() time.Time { return time.Unix(2_000_000_000, 0) }
	if err := handler.TickHandler()(context.Background()); err != nil {
		t.Fatalf("mismatched policy tick: %v", err)
	}
	var state string
	if err := dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, reqID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != core.ActivationStateQueued {
		t.Fatalf("live/armed policy mismatch mutated request state to %q", state)
	}
	var attempts, occupations int
	_ = dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM activation_attempts`).Scan(&attempts)
	_ = dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM activation_occupancy`).Scan(&occupations)
	if attempts != 0 || occupations != 0 {
		t.Fatalf("policy mismatch wrote attempts=%d occupations=%d", attempts, occupations)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "run_args")); !os.IsNotExist(err) {
		t.Fatalf("policy mismatch spawned runtime (run_args err=%v)", err)
	}

	// Re-arm the changed config; the queued request's implicit default now
	// resolves to the new operator-approved model and launches exactly once.
	if _, err := activationlaunch.ArmPilot(dm, cfgV2, activationlaunch.ArmParams{
		MaxTotalLaunches: 1, MinIntervalSeconds: 0, MaxInflight: 1, MaxQueue: 5,
	}); err != nil {
		t.Fatalf("re-arm v2: %v", err)
	}
	if err := handler.TickHandler()(context.Background()); err != nil {
		t.Fatalf("re-armed tick: %v", err)
	}
	if err := dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, reqID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != core.ActivationStateSucceeded {
		t.Fatalf("request state after re-arm = %q, want succeeded", state)
	}
	args, err := os.ReadFile(filepath.Join(stateDir, "run_args"))
	if err != nil || !strings.Contains(string(args), "changed/model") || strings.Contains(string(args), "test/model") {
		t.Fatalf("re-armed launch argv = %q err=%v", args, err)
	}
	var selM, selV, effM, effV string
	if err := dm.SQLDB().QueryRow(
		`SELECT selected_model, selected_variant, effective_model, effective_variant
		   FROM activation_requests WHERE id = ?`, reqID,
	).Scan(&selM, &selV, &effM, &effV); err != nil {
		t.Fatal(err)
	}
	if selM != "changed/model" || selV != "default" || effM != "changed/model" || effV != "default" {
		t.Fatalf("persisted selection/effective = %q/%q %q/%q", selM, selV, effM, effV)
	}
}

func TestActivationTickHandlerRejectsStaleSelectedPairAfterReArm(t *testing.T) {
	dm := core.NewTestDM(t)
	project, reqID := seedSchedulerActivationFixture(t, dm)
	if _, err := dm.SQLDB().Exec(
		`UPDATE activation_requests
		    SET requested_model = 'test/model', requested_variant = 'max',
		        selected_model = 'test/model', selected_variant = 'max'
		  WHERE id = ?`, reqID,
	); err != nil {
		t.Fatal(err)
	}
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
	bin := issue317FakeOpenCode(t, workspace, stateDir)
	cfgPath := filepath.Join(t.TempDir(), "activation-launch.json")
	t.Setenv(activationlaunch.EnvConfigPath, cfgPath)
	cfg := activationlaunch.Config{
		OpenCodeBin: bin,
		Targets: map[string]activationlaunch.Target{"charlie": {
			Workspace: workspace, Agent: "build", TimeoutSeconds: 5,
			ApprovedChoices: []activationlaunch.ModelChoice{
				{Model: "test/model", Variant: "default", Default: true},
			},
		}},
	}
	writeIssue317LaunchConfig(t, cfgPath, cfg)
	if _, err := activationlaunch.ArmPilot(dm, cfg, activationlaunch.ArmParams{
		MaxTotalLaunches: 1, MinIntervalSeconds: 0, MaxInflight: 1, MaxQueue: 5,
	}); err != nil {
		t.Fatalf("arm: %v", err)
	}
	handler := NewActivationTickHandler(dm, testLogger())
	handler.now = func() time.Time { return time.Unix(2_000_000_000, 0) }
	if err := handler.TickHandler()(context.Background()); err != nil {
		t.Fatalf("tick: %v", err)
	}
	var state string
	if err := dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, reqID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != core.ActivationStateUnavailable {
		t.Fatalf("stale selected pair state = %q, want unavailable", state)
	}
	var attempts int
	_ = dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM activation_attempts`).Scan(&attempts)
	if attempts != 0 {
		t.Fatalf("stale selected pair wrote attempts=%d", attempts)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "run_args")); !os.IsNotExist(err) {
		t.Fatalf("stale selected pair spawned runtime (run_args err=%v)", err)
	}
}

func TestActivationTickHandlerEnabledWithoutArmedBudgetFailsClosed(t *testing.T) {
	dm := core.NewTestDM(t)
	_, reqID := seedSchedulerActivationFixture(t, dm)
	if _, err := dm.SaveSystemConfig(ActivationEnabledKey, "1", "1", ""); err != nil {
		t.Fatal(err)
	}
	launcher := core.ActivationLauncherFunc(func(context.Context, core.ActivationLaunchRequest) (core.ActivationLaunchResult, error) {
		t.Fatal("enabled handler without explicit arm budget invoked launcher")
		return core.ActivationLaunchResult{}, nil
	})
	handler := NewActivationTickHandler(dm, testLogger())
	handler.launcher = launcher
	if err := handler.TickHandler()(context.Background()); err != nil {
		t.Fatalf("tick: %v", err)
	}
	var state string
	if err := dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, reqID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != core.ActivationStateQueued {
		t.Fatalf("enabled-without-budget mutated request state to %q", state)
	}
}

func TestActivationTickHandlerOperatorOnlyConfigChangeRequiresReArm(t *testing.T) {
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
	bin := issue317FakeOpenCode(t, workspace, stateDir)
	cfgPath := filepath.Join(t.TempDir(), "activation-launch.json")
	t.Setenv(activationlaunch.EnvConfigPath, cfgPath)
	cfgV1 := activationlaunch.Config{
		OpenCodeBin: bin,
		Targets: map[string]activationlaunch.Target{"charlie": {
			Workspace: workspace, Agent: "build", TimeoutSeconds: 5,
			ApprovedChoices: []activationlaunch.ModelChoice{
				{Model: "test/model", Variant: "default", Default: true},
			},
		}},
	}
	writeIssue317LaunchConfig(t, cfgPath, cfgV1)
	if _, err := activationlaunch.ArmPilot(dm, cfgV1, activationlaunch.ArmParams{
		MaxTotalLaunches: 1, MinIntervalSeconds: 0, MaxInflight: 1, MaxQueue: 5,
	}); err != nil {
		t.Fatalf("arm: %v", err)
	}
	// Change only timeout_seconds (not the remote-visible approved choices)
	// without re-arming: the full armed-config digest must fail closed.
	cfgV2 := cfgV1
	t2 := cfgV2.Targets["charlie"]
	t2.TimeoutSeconds = 9
	cfgV2.Targets = map[string]activationlaunch.Target{"charlie": t2}
	writeIssue317LaunchConfig(t, cfgPath, cfgV2)
	handler := NewActivationTickHandler(dm, testLogger())
	handler.now = func() time.Time { return time.Unix(2_000_000_000, 0) }
	if err := handler.TickHandler()(context.Background()); err != nil {
		t.Fatalf("tick: %v", err)
	}
	var state string
	if err := dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, reqID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != core.ActivationStateQueued {
		t.Fatalf("operator-only config change mutated request state to %q", state)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "run_args")); !os.IsNotExist(err) {
		t.Fatalf("operator-only config change spawned runtime (run_args err=%v)", err)
	}
}

func TestActivationTickHandlerCurrentPolicyFenceAfterClaimBeforeLaunch(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(t *testing.T, dm *core.DatabaseManager, cfgPath string, cfg activationlaunch.Config) error
	}{
		{
			name: "disarm_after_claim",
			mutate: func(t *testing.T, dm *core.DatabaseManager, _ string, _ activationlaunch.Config) error {
				_, err := activationlaunch.DisarmPilot(dm)
				return err
			},
		},
		{
			name: "live_config_change_after_claim",
			mutate: func(t *testing.T, dm *core.DatabaseManager, cfgPath string, cfg activationlaunch.Config) error {
				changed := cfg
				target := changed.Targets["charlie"]
				target.TimeoutSeconds = target.TimeoutSeconds + 1
				changed.Targets = map[string]activationlaunch.Target{"charlie": target}
				writeIssue317LaunchConfig(t, cfgPath, changed)
				return nil
			},
		},
		{
			name: "rearm_policy_change_after_claim",
			mutate: func(t *testing.T, dm *core.DatabaseManager, cfgPath string, cfg activationlaunch.Config) error {
				changed := cfg
				changed.Targets = map[string]activationlaunch.Target{"charlie": {
					Workspace: cfg.Targets["charlie"].Workspace, Agent: "build", TimeoutSeconds: 5,
					ApprovedChoices: []activationlaunch.ModelChoice{{Model: "changed/model", Variant: "default", Default: true}},
				}}
				writeIssue317LaunchConfig(t, cfgPath, changed)
				_, err := activationlaunch.ArmPilot(dm, changed, activationlaunch.ArmParams{
					MaxTotalLaunches: 5, MinIntervalSeconds: 0, MaxInflight: 1, MaxQueue: 5,
				})
				return err
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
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
			bin := issue317FakeOpenCode(t, workspace, stateDir)
			cfgPath := filepath.Join(t.TempDir(), "activation-launch.json")
			t.Setenv(activationlaunch.EnvConfigPath, cfgPath)
			cfg := activationlaunch.Config{
				OpenCodeBin: bin,
				Targets: map[string]activationlaunch.Target{"charlie": {
					Workspace: workspace, Agent: "build", TimeoutSeconds: 5,
					ApprovedChoices: []activationlaunch.ModelChoice{
						{Model: "test/model", Variant: "default", Default: true},
					},
				}},
			}
			writeIssue317LaunchConfig(t, cfgPath, cfg)
			if _, err := activationlaunch.ArmPilot(dm, cfg, activationlaunch.ArmParams{
				MaxTotalLaunches: 5, MinIntervalSeconds: 0, MaxInflight: 1, MaxQueue: 5,
			}); err != nil {
				t.Fatalf("arm: %v", err)
			}
			realLauncher, err := activationlaunch.NewWithConfigPath(dm, cfg, cfgPath)
			if err != nil {
				t.Fatalf("NewWithConfigPath: %v", err)
			}
			mutated := false
			wrapper := core.ActivationLauncherFunc(func(ctx context.Context, req core.ActivationLaunchRequest) (core.ActivationLaunchResult, error) {
				if !mutated {
					mutated = true
					if merr := tc.mutate(t, dm, cfgPath, cfg); merr != nil {
						t.Fatalf("mutation %s failed: %v", tc.name, merr)
					}
				}
				return realLauncher.LaunchActivation(ctx, req)
			})
			handler := NewActivationTickHandler(dm, testLogger())
			handler.launcher = wrapper
			handler.probe = func(string, string, string) (core.OccupancySessionState, error) {
				return core.OccupancySessionAbsent, nil
			}
			handler.now = func() time.Time { return time.Unix(2_000_000_000, 0) }
			if err := handler.TickHandler()(context.Background()); err != nil {
				t.Fatalf("tick: %v", err)
			}
			if !mutated {
				t.Fatal("mutation hook between claim and launch never ran")
			}
			var reqState string
			if err := dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, reqID).Scan(&reqState); err != nil {
				t.Fatal(err)
			}
			var attState, sessionID string
			if err := dm.SQLDB().QueryRow(`SELECT state, native_session_id FROM activation_attempts WHERE request_id = ?`, reqID).Scan(&attState, &sessionID); err != nil {
				t.Fatal(err)
			}
			var occState string
			if err := dm.SQLDB().QueryRow(`SELECT state FROM activation_occupancy WHERE native_session_id = ?`, sessionID).Scan(&occState); err != nil {
				t.Fatal(err)
			}
			if reqState != core.ActivationStateFailed || attState != core.ActivationAttemptStateFailed || occState != "released" {
				t.Fatalf("fence refusal states req=%s att=%s occ=%s, want failed/failed/released", reqState, attState, occState)
			}
			if _, err := os.Stat(filepath.Join(stateDir, "run_args")); !os.IsNotExist(err) {
				t.Fatalf("policy fence change %s spawned runtime (run_args err=%v)", tc.name, err)
			}
		})
	}
}

func TestActivationTickHandlerRefusesUnsafeLiveConfigFile(t *testing.T) {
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
	bin := issue317FakeOpenCode(t, workspace, stateDir)
	cfgPath := filepath.Join(t.TempDir(), "activation-launch.json")
	t.Setenv(activationlaunch.EnvConfigPath, cfgPath)
	cfg := activationlaunch.Config{
		OpenCodeBin: bin,
		Targets: map[string]activationlaunch.Target{"charlie": {
			Workspace: workspace, Agent: "build", TimeoutSeconds: 5,
			ApprovedChoices: []activationlaunch.ModelChoice{
				{Model: "test/model", Variant: "default", Default: true},
			},
		}},
	}
	writeIssue317LaunchConfig(t, cfgPath, cfg)
	if _, err := activationlaunch.ArmPilot(dm, cfg, activationlaunch.ArmParams{
		MaxTotalLaunches: 5, MinIntervalSeconds: 0, MaxInflight: 1, MaxQueue: 5,
	}); err != nil {
		t.Fatalf("arm: %v", err)
	}
	// Loosen permissions after arming: the production handler's shared
	// LoadConfig path must refuse and claim nothing.
	if err := os.Chmod(cfgPath, 0o644); err != nil {
		t.Fatal(err)
	}
	handler := NewActivationTickHandler(dm, testLogger())
	if err := handler.TickHandler()(context.Background()); err != nil {
		t.Fatalf("tick: %v", err)
	}
	var state string
	if err := dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, reqID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	var attempts int
	_ = dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM activation_attempts`).Scan(&attempts)
	if state != core.ActivationStateQueued || attempts != 0 {
		t.Fatalf("unsafe live config claimed: state=%s attempts=%d", state, attempts)
	}
	if _, err := os.Stat(filepath.Join(stateDir, "run_args")); !os.IsNotExist(err) {
		t.Fatalf("unsafe live config launched runtime (run_args err=%v)", err)
	}
}
