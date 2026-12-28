package activationmonitor

import (
	"context"
	"testing"
	"time"
)

func TestMonitorReadsPersistedConfirmedTimeoutEvidence(t *testing.T) {
	now := time.Unix(1_800_000_600, 0).UTC()
	f := newMonitorFixture(t, now)
	_, attID := f.seedSession("alpha", "ses_timeout_diag", "stale", "stale", "provider/m", "default", now.Add(-5*time.Minute).Unix())
	if _, err := f.dm.SQLDB().Exec(`UPDATE activation_attempts
		SET failure_class = 'launch_ambiguous', failure_code = 'command_deadline_exceeded',
		    failure_source = 'opencode_launcher', timeout_status = 'confirmed',
		    timeout_evidence = 'opencode_launcher:command_deadline_exceeded'
		WHERE id = ?`, attID); err != nil {
		t.Fatal(err)
	}
	mon, err := New(f.dm, Options{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	up, err := mon.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	s := watchdogFindSession(t, up.Snapshot, attID)
	if s.Watchdog.TerminalClass != TerminalClassConfirmedTimeout ||
		s.Watchdog.TimeoutStatus != TimeoutStatusConfirmed ||
		s.Watchdog.TimeoutEvidence != "opencode_launcher:command_deadline_exceeded" {
		t.Fatalf("watchdog = %+v", s.Watchdog)
	}
}

func TestMonitorReadsPersistedNonTimeoutFailureEvidence(t *testing.T) {
	now := time.Unix(1_800_000_700, 0).UTC()
	f := newMonitorFixture(t, now)
	_, attID := f.seedSession("alpha", "ses_exit_diag", "failed", "failed", "provider/m", "default", now.Add(-5*time.Minute).Unix())
	if _, err := f.dm.SQLDB().Exec(`UPDATE activation_attempts
		SET failure_class = 'launch_not_started', failure_code = 'command_exit_failure',
		    failure_source = 'opencode_launcher', timeout_status = 'not_confirmed',
		    timeout_evidence = 'opencode_launcher:command_exit_failure'
		WHERE id = ?`, attID); err != nil {
		t.Fatal(err)
	}
	mon, err := New(f.dm, Options{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	up, err := mon.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	s := watchdogFindSession(t, up.Snapshot, attID)
	if s.Watchdog.TimeoutStatus != TimeoutStatusNotConfirmed ||
		s.Watchdog.TimeoutEvidence != "opencode_launcher:command_exit_failure" {
		t.Fatalf("watchdog = %+v", s.Watchdog)
	}
	if s.Watchdog.TerminalClass == TerminalClassConfirmedTimeout {
		t.Fatalf("non-timeout failure classified as confirmed timeout: %+v", s.Watchdog)
	}
}
