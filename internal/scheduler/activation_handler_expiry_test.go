package scheduler

import (
	"context"
	"fmt"
	"testing"
	"time"

	core "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/activationlaunch"
)

func seedHandlerTimeBoundSettings(t *testing.T, dm *core.DatabaseManager, expiresAt int64, unlimited bool, maxLaunches int64) {
	t.Helper()
	unlimitedRaw := "0"
	if unlimited {
		unlimitedRaw = "1"
	}
	for key, raw := range map[string]string{
		activationlaunch.ConfigKeyEnabled:            "1",
		activationlaunch.ConfigKeyMaxTotalLaunches:   fmt.Sprintf("%d", maxLaunches),
		activationlaunch.ConfigKeyExpiresAt:          fmt.Sprintf("%d", expiresAt),
		activationlaunch.ConfigKeyUnlimitedLaunches:  unlimitedRaw,
		activationlaunch.ConfigKeyBudgetBaseRequests: "0",
		activationlaunch.ConfigKeyBudgetBaseLaunches: "0",
	} {
		if _, err := dm.SaveSystemConfig(key, raw, raw, ""); err != nil {
			t.Fatal(err)
		}
	}
}

func TestActivationTickHandlerExpiredWindowExpiresQueuedAndNeverClaims(t *testing.T) {
	dm := core.NewTestDM(t)
	_, reqID := seedSchedulerActivationFixture(t, dm)
	seedHandlerTimeBoundSettings(t, dm, time.Now().Unix()-10, true, 0)
	calls := 0
	h := NewActivationTickHandler(dm, testLogger())
	h.launcher = core.ActivationLauncherFunc(func(context.Context, core.ActivationLaunchRequest) (core.ActivationLaunchResult, error) {
		calls++
		return core.ActivationLaunchResult{State: core.ActivationLaunchSucceeded}, nil
	})
	if err := h.TickHandler()(context.Background()); err != nil {
		t.Fatalf("expired tick: %v", err)
	}
	if calls != 0 {
		t.Fatalf("expired handler invoked launcher %d times", calls)
	}
	var state, code string
	if err := dm.SQLDB().QueryRow(
		`SELECT state, failure_code FROM activation_requests WHERE id = ?`, reqID,
	).Scan(&state, &code); err != nil {
		t.Fatal(err)
	}
	if state != core.ActivationStateUnavailable || code != core.ActivationReasonExpired {
		t.Fatalf("expired queued state=%s code=%s", state, code)
	}
	var attempts int
	if err := dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM activation_attempts`).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 0 {
		t.Fatalf("expired handler wrote %d attempts", attempts)
	}
}

func TestActivationTickHandlerNullAndAmbiguousSettingsRefuseClaim(t *testing.T) {
	cases := []struct {
		name  string
		apply func(t *testing.T, dm *core.DatabaseManager)
	}{
		{
			name: "null_expiry",
			apply: func(t *testing.T, dm *core.DatabaseManager) {
				seedHandlerTimeBoundSettings(t, dm, time.Now().Add(time.Hour).Unix(), true, 0)
				if _, err := dm.SaveSystemConfig(activationlaunch.ConfigKeyExpiresAt, "null", "null", ""); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "empty_expiry",
			apply: func(t *testing.T, dm *core.DatabaseManager) {
				seedHandlerTimeBoundSettings(t, dm, time.Now().Add(time.Hour).Unix(), true, 0)
				if _, err := dm.SaveSystemConfig(activationlaunch.ConfigKeyExpiresAt, "", "", ""); err != nil {
					t.Fatal(err)
				}
			},
		},
		{
			name: "enabled_finite_window_zero_count",
			apply: func(t *testing.T, dm *core.DatabaseManager) {
				seedHandlerTimeBoundSettings(t, dm, time.Now().Add(time.Hour).Unix(), false, 0)
			},
		},
		{
			name: "enabled_zero_count_no_expiry",
			apply: func(t *testing.T, dm *core.DatabaseManager) {
				seedHandlerTimeBoundSettings(t, dm, 0, false, 0)
			},
		},
		{
			name: "enabled_zero_count_expiry_absent",
			apply: func(t *testing.T, dm *core.DatabaseManager) {
				seedHandlerTimeBoundSettings(t, dm, 0, false, 0)
				if _, err := dm.SQLDB().Exec(
					`DELETE FROM system_config WHERE key = ?`, activationlaunch.ConfigKeyExpiresAt,
				); err != nil {
					t.Fatal(err)
				}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dm := core.NewTestDM(t)
			_, reqID := seedSchedulerActivationFixture(t, dm)
			tc.apply(t, dm)
			calls := 0
			h := NewActivationTickHandler(dm, testLogger())
			h.launcher = core.ActivationLauncherFunc(func(context.Context, core.ActivationLaunchRequest) (core.ActivationLaunchResult, error) {
				calls++
				return core.ActivationLaunchResult{State: core.ActivationLaunchSucceeded}, nil
			})
			if err := h.TickHandler()(context.Background()); err != nil {
				t.Fatalf("tick: %v", err)
			}
			if calls != 0 {
				t.Fatalf("ambiguous/null settings invoked launcher %d times", calls)
			}
			var state string
			if err := dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, reqID).Scan(&state); err != nil {
				t.Fatal(err)
			}
			if state != core.ActivationStateQueued {
				t.Fatalf("request state=%s, want queued", state)
			}
			var attempts int
			if err := dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM activation_attempts`).Scan(&attempts); err != nil {
				t.Fatal(err)
			}
			if attempts != 0 {
				t.Fatalf("ambiguous/null settings wrote %d attempts", attempts)
			}
		})
	}
}

func TestActivationTickHandlerUnlimitedWindowDispatchesAndMalformedExpiryFailsClosed(t *testing.T) {
	t.Run("unlimited_window", func(t *testing.T) {
		dm := core.NewTestDM(t)
		_, reqID := seedSchedulerActivationFixture(t, dm)
		seedHandlerTimeBoundSettings(t, dm, time.Now().Add(time.Hour).Unix(), true, 0)
		calls := 0
		h := NewActivationTickHandler(dm, testLogger())
		h.launcher = core.ActivationLauncherFunc(func(context.Context, core.ActivationLaunchRequest) (core.ActivationLaunchResult, error) {
			calls++
			return core.ActivationLaunchResult{State: core.ActivationLaunchSucceeded}, nil
		})
		if err := h.TickHandler()(context.Background()); err != nil {
			t.Fatalf("unlimited tick: %v", err)
		}
		var state string
		if err := dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, reqID).Scan(&state); err != nil {
			t.Fatal(err)
		}
		if calls != 1 || state != core.ActivationStateSucceeded {
			t.Fatalf("unlimited handler calls=%d state=%s", calls, state)
		}
	})
	t.Run("malformed_expiry", func(t *testing.T) {
		dm := core.NewTestDM(t)
		_, reqID := seedSchedulerActivationFixture(t, dm)
		seedHandlerTimeBoundSettings(t, dm, time.Now().Add(time.Hour).Unix(), true, 0)
		if _, err := dm.SaveSystemConfig(activationlaunch.ConfigKeyExpiresAt, "not-a-number", "not-a-number", ""); err != nil {
			t.Fatal(err)
		}
		calls := 0
		h := NewActivationTickHandler(dm, testLogger())
		h.launcher = core.ActivationLauncherFunc(func(context.Context, core.ActivationLaunchRequest) (core.ActivationLaunchResult, error) {
			calls++
			return core.ActivationLaunchResult{State: core.ActivationLaunchSucceeded}, nil
		})
		if err := h.TickHandler()(context.Background()); err != nil {
			t.Fatalf("malformed tick: %v", err)
		}
		var state string
		if err := dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, reqID).Scan(&state); err != nil {
			t.Fatal(err)
		}
		if calls != 0 || state != core.ActivationStateQueued {
			t.Fatalf("malformed handler calls=%d state=%s", calls, state)
		}
	})
}
