package dashboard

import (
	"context"
	"strings"
	"testing"
	"time"

	core "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/activationlaunch"
)

func TestDashboardShowsActivationExpiryAndUnlimitedWindow(t *testing.T) {
	dm := core.NewTestDM(t)
	seedProject(t, dm)
	now := time.Unix(1_800_000_000, 0).UTC()
	seedArmedPilot(t, dm, 0, 2)
	for key, raw := range map[string]string{
		activationlaunch.ConfigKeyMaxTotalLaunches:  "0",
		activationlaunch.ConfigKeyExpiresAt:         "1800003600",
		activationlaunch.ConfigKeyUnlimitedLaunches: "1",
	} {
		if _, err := dm.SQLDB().Exec(
			`INSERT INTO system_config (key, raw_json, content_hash) VALUES (?, ?, '')
			 ON CONFLICT(key) DO UPDATE SET raw_json = excluded.raw_json`, key, raw); err != nil {
			t.Fatal(err)
		}
	}
	collector := NewCollector(CollectorOptions{
		Now:                func() time.Time { return now },
		DB:                 dm,
		SchedulerStatePath: writeSchedulerState(t, `{"last_tick_unix":1799999995,"process_started_unix":1799999000,"tick_count":1,"pid":1,"last_status":"ok"}`),
		GatewayStatus:      func(context.Context) GatewayView { return healthyGateway() },
		ObserverLockState:  func(string) (bool, error) { return true, nil },
		ObserverDBPath:     "test.db",
	})
	snap := collector.Build(context.Background(), MonitorInput{})
	b := snap.ActivationBudget
	if b.Status != StateHealthy || b.Expired || !b.Enabled || !b.UnlimitedLaunches ||
		b.ExpiresAt != 1800003600 || b.TimeRemainingSeconds != 3600 || b.MaxTotalLaunches != 0 ||
		b.ExpiresAtRFC3339 != "2027-01-15T09:00:00Z" {
		t.Fatalf("active unlimited expiry budget = %+v", b)
	}
	full := RenderSnapshot(snap, 140, 0)
	if !strings.Contains(full, "expiry: expires_at=2027-01-15T09:00:00Z remaining=1h0m0s expired=false") ||
		!strings.Contains(full, "max_total_launches=unlimited") ||
		!strings.Contains(full, "budget: unlimited") {
		t.Fatalf("render missing expiry/unlimited:\n%s", full)
	}

	// Once the durable expiry is reached the dashboard reports expired (not
	// healthy or silently disabled) and zero remaining time.
	collector.opts.Now = func() time.Time { return time.Unix(1800003600, 0).UTC() }
	expired := collector.Build(context.Background(), MonitorInput{}).ActivationBudget
	if expired.Status != StateExpired || !expired.Expired || expired.EffectiveEnabled ||
		expired.TimeRemainingSeconds != 0 || expired.Detail == "" {
		t.Fatalf("expired budget = %+v", expired)
	}
}
