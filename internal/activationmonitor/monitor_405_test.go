package activationmonitor

import (
	"context"
	"testing"
	"time"
)

// TestMonitor405OutputRefreshThrottleBoundsRuntimeChurn proves the default
// read-only output poll does not spawn a runtime command on every reconcile
// (each event wake) while still refreshing at the bounded default cadence.
// Activity/terminal truth is unaffected: telemetry keeps its own throttle and
// the ledger snapshot stays authoritative.
func TestMonitor405OutputRefreshThrottleBoundsRuntimeChurn(t *testing.T) {
	base := time.Unix(1_800_020_000, 0).UTC()
	now := base
	f := newMonitorFixture(t, base)
	_, attID := f.seedSession("alpha", "ses_405_active", "running", "running",
		"provider/m", "default", base.Add(-30*time.Second).Unix())
	reader := &countingOutputReader{messages: []string{"progress"}}
	telemetry := &watchdogTelemetry{available: true, updated: 100}
	mon, err := New(f.dm, Options{
		Now:                 func() time.Time { return now },
		OutputReader:        reader,
		TelemetryReader:     telemetry,
		LongRunThreshold:    24 * time.Hour,
		InactivityThreshold: 24 * time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Default output refresh cadence must stay bounded well above the old
	// per-event/high-frequency polling that caused continuous CLI/server
	// churn; assert the documented slow cadence itself.
	if DefaultOutputRefreshInterval != 10*time.Second {
		t.Fatalf("DefaultOutputRefreshInterval = %s, want 10s", DefaultOutputRefreshInterval)
	}
	if _, err := mon.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := reader.callCount(); got != 1 {
		t.Fatalf("baseline output reads = %d, want 1", got)
	}
	// Rapid database-event wakes inside the throttle window must not spawn
	// another standalone runtime read.
	for _, d := range []time.Duration{time.Second, 3 * time.Second, 9 * time.Second} {
		now = base.Add(d)
		if _, err := mon.Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
		if got := reader.callCount(); got != 1 {
			t.Fatalf("output reads at +%s = %d, want 1 (throttled)", d, got)
		}
	}
	// At the bounded cadence the excerpt refreshes once, without changing
	// activity/terminal truth.
	now = base.Add(DefaultOutputRefreshInterval)
	up, err := mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if got := reader.callCount(); got != 2 {
		t.Fatalf("output reads at +%s = %d, want 2", DefaultOutputRefreshInterval, got)
	}
	active := up.Snapshot.ActiveSessions[0]
	if active.AttemptID != attID || active.State != "running" || !active.Active {
		t.Fatalf("active session truth changed: %+v", active)
	}
	if active.Watchdog.ActivityStatus != ActivityStatusActive ||
		active.Watchdog.TelemetryStatus != TelemetryStatusAvailable {
		t.Fatalf("watchdog activity truth = %+v", active.Watchdog)
	}
	// Same timestamp returned by the telemetry reader: one bounded call for
	// the whole window (30s telemetry throttle exceeds the 10s window).
	if got := telemetry.callsCount(); got != 1 {
		t.Fatalf("telemetry calls = %d, want 1", got)
	}
}
