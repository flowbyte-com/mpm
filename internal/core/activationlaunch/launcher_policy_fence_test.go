package activationlaunch

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	core "github.com/flowbyte-com/mpm-core"
)

func writeOperatorLaunchConfig(t *testing.T, path string, cfg Config) {
	t.Helper()
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func armLauncherFixture(t *testing.T, f *launchFixture, cfg Config, path string) {
	t.Helper()
	writeOperatorLaunchConfig(t, path, cfg)
	if _, err := ArmPilot(f.dm, cfg, ArmParams{
		MaxTotalLaunches: 5, MinIntervalSeconds: 0, MaxInflight: 1, MaxQueue: 5,
	}); err != nil {
		t.Fatalf("arm fixture: %v", err)
	}
}

func TestLauncherFreshOperatorPolicyFenceBeforeSpawn(t *testing.T) {
	cases := []struct {
		name       string
		mutate     func(t *testing.T, f *launchFixture, cfgPath string, cfg Config)
		wantDetail string
	}{
		{
			name: "disarm_after_claim_before_spawn",
			mutate: func(t *testing.T, f *launchFixture, _ string, _ Config) {
				if _, err := DisarmPilot(f.dm); err != nil {
					t.Fatal(err)
				}
			},
			wantDetail: "disabled",
		},
		{
			name: "live_config_edit_without_rearm",
			mutate: func(t *testing.T, f *launchFixture, cfgPath string, cfg Config) {
				changed := cfg
				target := changed.Targets["alpha"]
				target.TimeoutSeconds = target.TimeoutSeconds + 1
				changed.Targets = map[string]Target{"alpha": target}
				writeOperatorLaunchConfig(t, cfgPath, changed)
			},
			wantDetail: "current operator launch config",
		},
		{
			name: "live_config_mode_loose_after_claim",
			mutate: func(t *testing.T, f *launchFixture, cfgPath string, _ Config) {
				if err := os.Chmod(cfgPath, 0o644); err != nil {
					t.Fatal(err)
				}
			},
			wantDetail: "current operator launch config",
		},
		{
			name: "rearm_changed_policy_after_claim",
			mutate: func(t *testing.T, f *launchFixture, cfgPath string, cfg Config) {
				changed := cfg
				changed.Targets = map[string]Target{"alpha": {
					Workspace: f.workspace, Agent: "build", TimeoutSeconds: 5,
					ApprovedChoices: []ModelChoice{{Model: "changed/model", Variant: "default", Default: true}},
				}}
				writeOperatorLaunchConfig(t, cfgPath, changed)
				if _, err := ArmPilot(f.dm, changed, ArmParams{
					MaxTotalLaunches: 5, MinIntervalSeconds: 0, MaxInflight: 1, MaxQueue: 5,
				}); err != nil {
					t.Fatal(err)
				}
			},
			wantDetail: "operator approved policy or config digest changed",
		},
		{
			name: "rearm_changed_settings_after_claim",
			mutate: func(t *testing.T, f *launchFixture, _ string, cfg Config) {
				if _, err := ArmPilot(f.dm, cfg, ArmParams{
					MaxTotalLaunches: 7, MinIntervalSeconds: 0, MaxInflight: 1, MaxQueue: 5,
				}); err != nil {
					t.Fatal(err)
				}
			},
			wantDetail: "operator activation settings changed",
		},
		{
			name: "window_expired_after_claim_before_spawn",
			mutate: func(t *testing.T, f *launchFixture, _ string, cfg Config) {
				pastNow := time.Now().Add(-2 * time.Hour)
				if _, err := ArmPilot(f.dm, cfg, ArmParams{
					MaxTotalLaunches: 5, ExpiresAt: pastNow.Add(time.Hour).Unix(),
					MinIntervalSeconds: 0, MaxInflight: 1, MaxQueue: 5, Now: pastNow,
				}); err != nil {
					t.Fatal(err)
				}
			},
			wantDetail: "authority window has expired",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newLaunchFixture(t)
			cfgPath := filepath.Join(t.TempDir(), "activation-launch.json")
			armLauncherFixture(t, f, f.cfg, cfgPath)
			l, err := NewWithConfigPath(f.dm, f.cfg, cfgPath)
			if err != nil {
				t.Fatalf("NewWithConfigPath: %v", err)
			}
			tc.mutate(t, f, cfgPath, f.cfg)
			_, err = l.LaunchActivation(context.Background(), f.req)
			if err == nil || !errors.Is(err, core.ErrActivationLaunchNotStarted) {
				t.Fatalf("fence mutation %s not refused pre-spawn: %v", tc.name, err)
			}
			if !strings.Contains(err.Error(), "operator policy fence") ||
				!strings.Contains(err.Error(), tc.wantDetail) {
				t.Fatalf("fence error %q lacks %q", err.Error(), tc.wantDetail)
			}
			if got := f.read("run_args"); got != "" {
				t.Fatalf("fence mutation %s spawned runtime: %q", tc.name, got)
			}
		})
	}
}
