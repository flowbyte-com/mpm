package activationmonitor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

type watchdogClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *watchdogClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *watchdogClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

type watchdogTelemetry struct {
	mu        sync.Mutex
	calls     int
	available bool
	updated   int64
	source    string
	reason    string
	err       error
}

func (w *watchdogTelemetry) SessionTelemetry(context.Context, string) (SessionTelemetry, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.calls++
	if w.err != nil {
		return SessionTelemetry{}, w.err
	}
	if !w.available {
		reason := w.reason
		if reason == "" {
			reason = "unavailable"
		}
		return SessionTelemetry{Available: false, Source: w.source, Reason: reason}, nil
	}
	source := w.source
	if source == "" {
		source = "test telemetry"
	}
	return SessionTelemetry{
		Available: true,
		Source:    source,
		Outcome:   "running",
		UpdatedAt: w.updated,
	}, nil
}

func (w *watchdogTelemetry) setAvailable(available bool, updated int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.available = available
	w.updated = updated
	w.err = nil
}

func (w *watchdogTelemetry) callsCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.calls
}

func (f *monitorFixture) watchdogCommissionForRequest(reqID string, createdAt int64) string {
	f.t.Helper()
	var messageID, target, requester string
	if err := f.dm.SQLDB().QueryRow(
		`SELECT message_id, target, requester FROM activation_requests WHERE id = ?`, reqID,
	).Scan(&messageID, &target, &requester); err != nil {
		f.t.Fatalf("load request commission: %v", err)
	}
	f.watchdogInsertMessageWithID(messageID, requester, target, "", createdAt)
	return messageID
}

func (f *monitorFixture) watchdogInsertMessageWithID(id, sender, recipient, replyTo string, createdAt int64) {
	f.t.Helper()
	var reply interface{}
	if replyTo != "" {
		reply = replyTo
	}
	key := "wd-key-" + id + "-" + strings.TrimSpace(replyTo) + fmt.Sprintf("-%d", createdAt)
	if _, err := f.dm.SQLDB().Exec(
		`INSERT INTO pigeonhole_messages
		 (id, project_id, sender, recipient, subject, body, reply_to, idempotency_key, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, f.project, sender, recipient,
		"SYNTHETIC_SUBJECT_SECRET_MARKER", "SYNTHETIC_BODY_SECRET_MARKER",
		reply, key, createdAt,
	); err != nil {
		f.t.Fatalf("seed watchdog message %s: %v", id, err)
	}
}

func (f *monitorFixture) watchdogSeedMessage(sender, recipient, replyTo string, createdAt int64) string {
	f.t.Helper()
	n := f.next()
	id := fmt.Sprintf("msg-%016x", n+500000)
	f.watchdogInsertMessageWithID(id, sender, recipient, replyTo, createdAt)
	return id
}

func watchdogFindSession(t *testing.T, snap Snapshot, attemptID string) SessionView {
	t.Helper()
	for _, s := range append(append([]SessionView{}, snap.ActiveSessions...), snap.RecentSessions...) {
		if s.AttemptID == attemptID {
			return s
		}
	}
	t.Fatalf("attempt %s not present in snapshot", attemptID)
	return SessionView{}
}

func watchdogEventsOfKind(events []Event, kind string) []Event {
	var out []Event
	for _, ev := range events {
		if ev.Kind == kind {
			out = append(out, ev)
		}
	}
	return out
}

func TestClassifyTerminalTimeoutEvidenceBoundary(t *testing.T) {
	cases := []struct {
		name     string
		state    string
		ev       TimeoutEvidence
		class    string
		timeout  string
		evidence string
	}{
		{"succeeded", "succeeded", TimeoutEvidence{}, TerminalClassSucceeded, TimeoutStatusNotApplicable, ""},
		{"failed_no_evidence", "failed", TimeoutEvidence{}, TerminalClassGenericFailure, TimeoutStatusUnavailable, TimeoutEvidenceUnavailable},
		{"stale_no_evidence", "stale", TimeoutEvidence{}, TerminalClassAmbiguousStale, TimeoutStatusUnavailable, TimeoutEvidenceUnavailable},
		{"failed_unconfirmed_evidence", "failed", TimeoutEvidence{Available: true, Source: "launcher_timer"}, TerminalClassGenericFailure, TimeoutStatusNotConfirmed, "launcher_timer"},
		{"failed_confirmed_missing_source", "failed", TimeoutEvidence{Available: true, Confirmed: true}, TerminalClassGenericFailure, TimeoutStatusUnavailable, "timeout_evidence_missing_source"},
		{"failed_confirmed_but_unavailable", "failed", TimeoutEvidence{Confirmed: true, Source: "unverified_claim"}, TerminalClassGenericFailure, TimeoutStatusUnavailable, "timeout_evidence_inconsistent"},
		{"failed_confirmed_explicit", "failed", TimeoutEvidence{Available: true, Confirmed: true, Source: "launcher_timeout"}, TerminalClassConfirmedTimeout, TimeoutStatusConfirmed, "launcher_timeout"},
		{"stale_confirmed_explicit", "stale", TimeoutEvidence{Available: true, Confirmed: true, Source: "runtime_timeout"}, TerminalClassConfirmedTimeout, TimeoutStatusConfirmed, "runtime_timeout"},
		{"unknown_state", "claimed", TimeoutEvidence{}, TerminalClassUnknown, TimeoutStatusUnavailable, TimeoutEvidenceUnavailable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			class, status, evidence := ClassifyTerminal(tc.state, tc.ev)
			if class != tc.class || status != tc.timeout || evidence != tc.evidence {
				t.Fatalf("ClassifyTerminal(%q, %+v) = (%q,%q,%q), want (%q,%q,%q)",
					tc.state, tc.ev, class, status, evidence, tc.class, tc.timeout, tc.evidence)
			}
		})
	}
}

func TestWatchdogLongRunDeadlineDeterministicClockWithoutWrites(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	clock := &watchdogClock{now: now}
	f := newMonitorFixture(t, now)
	reqID, attID := f.seedSession("alpha", "ses_wd_long", "running", "running", "provider/m", "default", now.Unix())
	_ = reqID
	telem := &watchdogTelemetry{available: true, updated: 100}
	mon, err := New(f.dm, Options{
		Now:                      clock.Now,
		TelemetryReader:          telem,
		LongRunThreshold:         10 * time.Minute,
		InactivityThreshold:      20 * time.Minute,
		ReplyGrace:               5 * time.Minute,
		TelemetryRefreshInterval: 30 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	before := monitorStateDigest(t, f.dm)
	up, err := mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !up.Baseline || len(up.Events) != 0 {
		t.Fatalf("baseline = %+v", up)
	}
	s := watchdogFindSession(t, up.Snapshot, attID)
	if s.Watchdog.LongRunExceeded || s.Watchdog.LongRunThresholdSeconds != 600 || s.Watchdog.InactivityThresholdSeconds != 1200 ||
		s.Watchdog.LongRunThreshold != "10m0s" || s.Watchdog.InactivityThreshold != "20m0s" {
		t.Fatalf("baseline watchdog = %+v", s.Watchdog)
	}
	if got := mon.NextDeadline(); !got.Equal(now.Add(10 * time.Minute)) {
		t.Fatalf("initial NextDeadline = %s, want %s", got, now.Add(10*time.Minute))
	}

	clock.Advance(9*time.Minute + 59*time.Second)
	up, err = mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(watchdogEventsOfKind(up.Events, "long_run")) != 0 {
		t.Fatalf("early long_run event = %+v", up.Events)
	}
	if got := mon.NextDeadline(); !got.Equal(now.Add(10 * time.Minute)) {
		t.Fatalf("pre-deadline NextDeadline = %s, want %s", got, now.Add(10*time.Minute))
	}

	clock.Advance(time.Second)
	up, err = mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	longEvents := watchdogEventsOfKind(up.Events, "long_run")
	if len(longEvents) != 1 {
		t.Fatalf("long_run events = %+v", up.Events)
	}
	ev := longEvents[0]
	if ev.AttemptID != attID || ev.Agent != "alpha" || ev.SessionID != "ses_wd_long" ||
		ev.Threshold != "10m0s" || ev.ThresholdSeconds != 600 || ev.Elapsed != "10m0s" || ev.ElapsedSeconds != 600 ||
		!strings.Contains(ev.Body, "threshold=10m0s") || !strings.Contains(ev.Body, "session still active") {
		t.Fatalf("long_run event = %+v", ev)
	}
	title, body := notificationPayload(ev)
	if title != "MPM agent long run: alpha" ||
		!strings.Contains(body, "elapsed=10m0s") || !strings.Contains(body, "threshold=10m0s") ||
		!strings.Contains(body, "session_still_active=true") {
		t.Fatalf("long_run notification = %q / %q", title, body)
	}
	if got := mon.NextDeadline(); !got.Equal(now.Add(20 * time.Minute)) {
		t.Fatalf("post-long-run NextDeadline = %s, want inactivity %s", got, now.Add(20*time.Minute))
	}
	// Same-clock re-refresh and a later duplicate filesystem wake must not
	// duplicate the notification or cause repeated telemetry subprocess calls.
	calls := telem.callsCount()
	up, err = mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(up.Events) != 0 {
		t.Fatalf("duplicate long_run emitted: %+v", up.Events)
	}
	if telem.callsCount() != calls {
		t.Fatalf("telemetry queried on same-clock refresh: %d -> %d", calls, telem.callsCount())
	}
	clock.Advance(time.Second)
	up, err = mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(watchdogEventsOfKind(up.Events, "long_run")) != 0 {
		t.Fatalf("long_run duplicated later: %+v", up.Events)
	}
	after := monitorStateDigest(t, f.dm)
	if before != after {
		t.Fatalf("watchdog mutated state\nbefore=%s\nafter=%s", before, after)
	}
}

func TestWatchdogLongRunBaselineSilentForHistoricalExceeded(t *testing.T) {
	now := time.Unix(1_800_000_100, 0).UTC()
	clock := &watchdogClock{now: now}
	f := newMonitorFixture(t, now)
	_, attID := f.seedSession("alpha", "ses_wd_hist", "running", "running", "provider/m", "default", now.Add(-2*time.Hour).Unix())
	telem := &watchdogTelemetry{available: true, updated: 100}
	mon, err := New(f.dm, Options{
		Now:                 clock.Now,
		TelemetryReader:     telem,
		LongRunThreshold:    time.Hour,
		InactivityThreshold: 15 * time.Minute,
		ReplyGrace:          5 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	up, err := mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !up.Baseline || len(up.Events) != 0 {
		t.Fatalf("historical baseline emitted: %+v", up)
	}
	if s := watchdogFindSession(t, up.Snapshot, attID); !s.Watchdog.LongRunExceeded {
		t.Fatalf("historical long-run not shown exceeded: %+v", s.Watchdog)
	}
	if got := mon.NextDeadline(); !got.Equal(now.Add(15 * time.Minute)) {
		t.Fatalf("historical long-run armed immediate deadline %s, want inactivity %s", got, now.Add(15*time.Minute))
	}
	up, err = mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(up.Events) != 0 {
		t.Fatalf("historical baseline warned later: %+v", up.Events)
	}
}

func TestWatchdogInactivityObservedVsUnavailableTelemetry(t *testing.T) {
	now := time.Unix(1_800_000_200, 0).UTC()
	clock := &watchdogClock{now: now}
	f := newMonitorFixture(t, now)
	_, attID := f.seedSession("alpha", "ses_wd_inactive", "running", "running", "provider/m", "default", now.Unix())
	telem := &watchdogTelemetry{available: true, updated: 100}
	mon, err := New(f.dm, Options{
		Now:                      clock.Now,
		TelemetryReader:          telem,
		LongRunThreshold:         24 * time.Hour,
		InactivityThreshold:      15 * time.Minute,
		ReplyGrace:               5 * time.Minute,
		TelemetryRefreshInterval: 30 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	before := monitorStateDigest(t, f.dm)
	up, err := mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(up.Events) != 0 {
		t.Fatalf("baseline events = %+v", up.Events)
	}
	if got := mon.NextDeadline(); !got.Equal(now.Add(15 * time.Minute)) {
		t.Fatalf("baseline deadline = %s", got)
	}

	// Observable update changes the session updated timestamp: activity
	// resets the inactivity anchor conservatively at observation time.
	clock.Advance(10 * time.Minute)
	telem.setAvailable(true, 101)
	up, err = mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	s := watchdogFindSession(t, up.Snapshot, attID)
	if s.Watchdog.ActivityStatus != ActivityStatusActive || s.Watchdog.TelemetryStatus != TelemetryStatusAvailable ||
		s.Watchdog.ObservedSessionUpdatedAt != 101 {
		t.Fatalf("observed activity watchdog = %+v", s.Watchdog)
	}
	if got := mon.NextDeadline(); !got.Equal(now.Add(25 * time.Minute)) {
		t.Fatalf("post-activity deadline = %s, want %s", got, now.Add(25*time.Minute))
	}

	clock.Advance(14 * time.Minute)
	up, err = mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(up.Events) != 0 {
		t.Fatalf("premature inactivity event = %+v", up.Events)
	}
	clock.Advance(time.Minute)
	up, err = mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	inactive := watchdogEventsOfKind(up.Events, "inactivity")
	if len(inactive) != 1 {
		t.Fatalf("inactivity events = %+v", up.Events)
	}
	ev := inactive[0]
	if ev.AttemptID != attID || ev.Threshold != "15m0s" || ev.Elapsed != "15m0s" ||
		!strings.Contains(ev.Body, "telemetry=available") || !strings.Contains(ev.Body, "observed_inactivity=true") ||
		!strings.Contains(ev.Body, "not a confirmed hang") {
		t.Fatalf("inactivity event = %+v", ev)
	}
	title, body := notificationPayload(ev)
	if title != "MPM agent inactivity: alpha" || !strings.Contains(body, "telemetry=available") ||
		!strings.Contains(body, "confirmed_hang=false") || strings.Contains(body, "output") {
		t.Fatalf("inactivity notification = %q / %q", title, body)
	}
	if got := mon.NextDeadline(); !got.Equal(now.Add(24 * time.Hour)) {
		t.Fatalf("post-inactivity deadline = %s, want long-run %s", got, now.Add(24*time.Hour))
	}
	calls := telem.callsCount()
	up, err = mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(up.Events) != 0 || telem.callsCount() != calls {
		t.Fatalf("duplicate inactivity or telemetry query: events=%+v calls=%d->%d", up.Events, calls, telem.callsCount())
	}
	if after := monitorStateDigest(t, f.dm); before != after {
		t.Fatalf("inactivity watchdog mutated state")
	}

	t.Run("unavailable_telemetry_distinct_and_recovers", func(t *testing.T) {
		now := time.Unix(1_800_000_300, 0).UTC()
		clock := &watchdogClock{now: now}
		f := newMonitorFixture(t, now)
		_, attID := f.seedSession("alpha", "ses_wd_unknown", "running", "running", "provider/m", "default", now.Unix())
		telem := &watchdogTelemetry{available: false, reason: "session_not_found"}
		mon, err := New(f.dm, Options{
			Now:                 clock.Now,
			TelemetryReader:     telem,
			LongRunThreshold:    24 * time.Hour,
			InactivityThreshold: 15 * time.Minute,
			ReplyGrace:          5 * time.Minute,
		})
		if err != nil {
			t.Fatal(err)
		}
		up, err := mon.Refresh(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(up.Events) != 0 {
			t.Fatalf("baseline unknown telemetry events = %+v", up.Events)
		}
		if s := watchdogFindSession(t, up.Snapshot, attID); s.Watchdog.ActivityStatus != ActivityStatusTelemetryUnavailable ||
			s.Watchdog.TelemetryStatus != TelemetryStatusUnavailable ||
			!strings.Contains(s.Watchdog.TelemetryNote, "session_not_found") {
			t.Fatalf("unknown telemetry watchdog = %+v", s.Watchdog)
		}
		if got := mon.NextDeadline(); !got.Equal(now.Add(15 * time.Minute)) {
			t.Fatalf("unknown telemetry deadline = %s", got)
		}
		clock.Advance(15 * time.Minute)
		up, err = mon.Refresh(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(watchdogEventsOfKind(up.Events, "inactivity")) != 0 {
			t.Fatalf("unavailable telemetry falsely claimed observed inactivity: %+v", up.Events)
		}
		unknown := watchdogEventsOfKind(up.Events, "activity_unknown")
		if len(unknown) != 1 {
			t.Fatalf("activity_unknown events = %+v", up.Events)
		}
		ev := unknown[0]
		if ev.TelemetryStatus != TelemetryStatusUnavailable || !strings.Contains(ev.Body, "observed_inactivity=false") ||
			!strings.Contains(ev.Body, "no hang claimed") {
			t.Fatalf("activity_unknown event = %+v", ev)
		}
		title, body := notificationPayload(ev)
		if title != "MPM agent activity unknown: alpha" || !strings.Contains(body, "telemetry=unavailable") ||
			!strings.Contains(body, "confirmed_hang=false") {
			t.Fatalf("activity_unknown notification = %q / %q", title, body)
		}
		up, err = mon.Refresh(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(up.Events) != 0 {
			t.Fatalf("activity_unknown duplicated: %+v", up.Events)
		}

		// Telemetry recovers: the anchor resets at recovery time, then observed
		// inactivity is reported honestly after a full window.
		clock.Advance(time.Minute)
		telem.setAvailable(true, 900)
		up, err = mon.Refresh(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(up.Events) != 0 {
			t.Fatalf("telemetry recovery emitted: %+v", up.Events)
		}
		if s := watchdogFindSession(t, up.Snapshot, attID); s.Watchdog.ActivityStatus != ActivityStatusActive {
			t.Fatalf("recovered telemetry status = %+v", s.Watchdog)
		}
		if got := mon.NextDeadline(); !got.Equal(now.Add(31 * time.Minute)) {
			t.Fatalf("recovered deadline = %s, want %s", got, now.Add(31*time.Minute))
		}
		clock.Advance(15 * time.Minute)
		up, err = mon.Refresh(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(watchdogEventsOfKind(up.Events, "inactivity")) != 1 {
			t.Fatalf("recovered observed inactivity = %+v", up.Events)
		}
	})

	t.Run("telemetry_error_text_never_leaks", func(t *testing.T) {
		now := time.Unix(1_800_000_350, 0).UTC()
		clock := &watchdogClock{now: now}
		f := newMonitorFixture(t, now)
		f.seedSession("alpha", "ses_wd_err", "running", "running", "provider/m", "default", now.Unix())
		telem := &watchdogTelemetry{err: errors.New("sk-watchdog-secret-error")}
		mon, err := New(f.dm, Options{Now: clock.Now, TelemetryReader: telem})
		if err != nil {
			t.Fatal(err)
		}
		up, err := mon.Refresh(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		rendered := renderToString(t, up, true) + renderToString(t, up, false)
		if strings.Contains(rendered, "sk-watchdog-secret-error") || !strings.Contains(rendered, "query_failed") {
			t.Fatalf("telemetry error leak/classification:\n%s", rendered)
		}
	})
}

func TestWatchdogTerminalClassificationTransitions(t *testing.T) {
	now := time.Unix(1_800_000_400, 0).UTC()
	clock := &watchdogClock{now: now}
	f := newMonitorFixture(t, now)
	reqID, attID := f.seedSession("alpha", "ses_wd_fail", "running", "running", "provider/m", "default", now.Add(-2*time.Hour).Unix())
	telem := &watchdogTelemetry{available: true, updated: 100}
	mon, err := New(f.dm, Options{
		Now:                 clock.Now,
		TelemetryReader:     telem,
		LongRunThreshold:    time.Hour,
		InactivityThreshold: 15 * time.Minute,
		ReplyGrace:          5 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	up, err := mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(up.Events) != 0 {
		t.Fatalf("baseline events = %+v", up.Events)
	}
	if _, err := f.dm.SQLDB().Exec(`UPDATE activation_attempts SET state='failed' WHERE id=?`, attID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.dm.SQLDB().Exec(`UPDATE activation_requests SET state='failed' WHERE id=?`, reqID); err != nil {
		t.Fatal(err)
	}
	up, err = mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	failures := watchdogEventsOfKind(up.Events, "failure")
	if len(failures) != 1 {
		t.Fatalf("failure events = %+v", up.Events)
	}
	ev := failures[0]
	if ev.TerminalClass != TerminalClassGenericFailure || ev.TimeoutStatus != TimeoutStatusUnavailable ||
		ev.TimeoutEvidence != TimeoutEvidenceUnavailable ||
		!strings.Contains(ev.Body, "terminal_class=generic_failure") ||
		!strings.Contains(ev.Body, "timeout_status=unavailable") ||
		!strings.Contains(ev.Body, "timeout_evidence="+TimeoutEvidenceUnavailable) {
		t.Fatalf("failure classification event = %+v", ev)
	}
	title, body := notificationPayload(ev)
	if title != "MPM agent failed: alpha" || strings.Contains(title, "timed out") ||
		!strings.Contains(body, "terminal_class=generic_failure") || !strings.Contains(body, "timeout_status=unavailable") {
		t.Fatalf("failure notification = %q / %q", title, body)
	}
	recent := watchdogFindSession(t, up.Snapshot, attID)
	if recent.Watchdog.TerminalClass != TerminalClassGenericFailure ||
		recent.Watchdog.TimeoutStatus != TimeoutStatusUnavailable ||
		recent.Watchdog.TimeoutEvidence != TimeoutEvidenceUnavailable {
		t.Fatalf("failed snapshot watchdog = %+v", recent.Watchdog)
	}
	_ = renderToString(t, up, false)

	// Ambiguous stale state is distinct from failure and never called timeout.
	staleReq, staleAtt := f.seedSession("bravo", "ses_wd_stale", "running", "running", "provider/m", "default", now.Unix())
	up, err = mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(watchdogEventsOfKind(up.Events, "launch")) != 1 {
		t.Fatalf("live stale launch events = %+v", up.Events)
	}
	if _, err := f.dm.SQLDB().Exec(`UPDATE activation_attempts SET state='stale' WHERE id=?`, staleAtt); err != nil {
		t.Fatal(err)
	}
	if _, err := f.dm.SQLDB().Exec(`UPDATE activation_requests SET state='stale' WHERE id=?`, staleReq); err != nil {
		t.Fatal(err)
	}
	up, err = mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	stales := watchdogEventsOfKind(up.Events, "failure")
	if len(stales) != 1 || stales[0].TerminalClass != TerminalClassAmbiguousStale {
		t.Fatalf("stale event = %+v", up.Events)
	}
	title, body = notificationPayload(stales[0])
	if title != "MPM agent state ambiguous: bravo" || !strings.Contains(body, "terminal_class=ambiguous_stale") ||
		strings.Contains(title, "timed out") {
		t.Fatalf("stale notification = %q / %q", title, body)
	}
}

func TestWatchdogMissingReplyExactCommissionGraceAndLateReply(t *testing.T) {
	now := time.Unix(1_800_000_500, 0).UTC()
	clock := &watchdogClock{now: now}
	f := newMonitorFixture(t, now)
	reqID, attID := f.seedSession("charlie", "ses_wd_reply", "running", "running", "provider/m", "default", now.Unix())
	commission := f.watchdogCommissionForRequest(reqID, now.Unix())
	// Unrelated mail that must not satisfy the exact commission match:
	// another commission's reply, a wrong sender and a wrong recipient.
	otherCommission := f.watchdogSeedMessage("omega", "charlie", "", now.Unix()-5)
	_ = f.watchdogSeedMessage("charlie", "omega", otherCommission, now.Unix()-4)
	_ = f.watchdogSeedMessage("bravo", "omega", commission, now.Unix()-3)
	_ = f.watchdogSeedMessage("charlie", "bravo", commission, now.Unix()-2)

	mon, err := New(f.dm, Options{
		Now:                 clock.Now,
		LongRunThreshold:    24 * time.Hour,
		InactivityThreshold: 24 * time.Hour,
		ReplyGrace:          5 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	up, err := mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(up.Events) != 0 {
		t.Fatalf("baseline events = %+v", up.Events)
	}
	if _, err := f.dm.SQLDB().Exec(`UPDATE activation_attempts SET state='succeeded' WHERE id=?`, attID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.dm.SQLDB().Exec(`UPDATE activation_requests SET state='succeeded' WHERE id=?`, reqID); err != nil {
		t.Fatal(err)
	}
	up, err = mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(watchdogEventsOfKind(up.Events, "missing_reply")) != 0 {
		t.Fatalf("missing_reply before grace = %+v", up.Events)
	}
	s := watchdogFindSession(t, up.Snapshot, attID)
	if s.Watchdog.ReplyStatus != ReplyStatusPendingGrace || s.Watchdog.CommissionMessageID != commission ||
		s.Watchdog.ReplyGraceSeconds != 300 {
		t.Fatalf("pending reply watchdog = %+v", s.Watchdog)
	}
	if got := mon.NextDeadline(); !got.Equal(now.Add(5 * time.Minute)) {
		t.Fatalf("reply grace deadline = %s, want %s", got, now.Add(5*time.Minute))
	}
	clock.Advance(4*time.Minute + 59*time.Second)
	up, err = mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(watchdogEventsOfKind(up.Events, "missing_reply")) != 0 {
		t.Fatalf("missing_reply before grace elapsed = %+v", up.Events)
	}
	clock.Advance(time.Second)
	up, err = mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	missing := watchdogEventsOfKind(up.Events, "missing_reply")
	if len(missing) != 1 {
		t.Fatalf("missing_reply events = %+v", up.Events)
	}
	ev := missing[0]
	if ev.AttemptID != attID || ev.MessageID != commission || ev.Agent != "charlie" || ev.Threshold != "5m0s" ||
		!strings.Contains(ev.Body, "commission="+commission) ||
		!strings.Contains(ev.Body, "commissioned_work_verified=false") ||
		!strings.Contains(ev.Body, "receipt of a reply alone does not verify the work") {
		t.Fatalf("missing_reply event = %+v", ev)
	}
	title, body := notificationPayload(ev)
	if title != "MPM agent reply missing: charlie" || !strings.Contains(body, "commission="+commission) ||
		!strings.Contains(body, "matching_reply=absent") || !strings.Contains(body, "grace=5m0s") ||
		strings.Contains(body, "SYNTHETIC_SUBJECT_SECRET_MARKER") || strings.Contains(body, "SYNTHETIC_BODY_SECRET_MARKER") {
		t.Fatalf("missing_reply notification = %q / %q", title, body)
	}
	up, err = mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(watchdogEventsOfKind(up.Events, "missing_reply")) != 0 {
		t.Fatalf("missing_reply duplicated: %+v", up.Events)
	}

	// Late matching reply after the alert resolves the status without a
	// duplicate alert; receipt alone never verifies commissioned work.
	clock.Advance(time.Minute)
	replyID := f.watchdogSeedMessage("charlie", "omega", commission, clock.Now().Unix())
	up, err = mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(watchdogEventsOfKind(up.Events, "missing_reply")) != 0 {
		t.Fatalf("late reply re-emitted missing_reply: %+v", up.Events)
	}
	s = watchdogFindSession(t, up.Snapshot, attID)
	if s.Watchdog.ReplyStatus != ReplyStatusReplyReceived ||
		!strings.Contains(s.Watchdog.ReplyEvidence, replyID) {
		t.Fatalf("late reply watchdog = %+v", s.Watchdog)
	}
	if s.CommissionedWorkVerified {
		t.Fatal("reply receipt falsely verified commissioned work")
	}

	t.Run("early_and_within_grace_replies", func(t *testing.T) {
		now := time.Unix(1_800_000_600, 0).UTC()
		clock := &watchdogClock{now: now}
		f := newMonitorFixture(t, now)
		reqEarly, attEarly := f.seedSession("alpha", "ses_wd_early", "running", "running", "provider/m", "default", now.Unix())
		commEarly := f.watchdogCommissionForRequest(reqEarly, now.Unix())
		f.watchdogSeedMessage("alpha", "omega", commEarly, now.Unix()) // early reply before success
		reqGrace, attGrace := f.seedSession("bravo", "ses_wd_grace", "running", "running", "provider/m", "default", now.Unix())
		commGrace := f.watchdogCommissionForRequest(reqGrace, now.Unix())
		mon, err := New(f.dm, Options{
			Now:                 clock.Now,
			LongRunThreshold:    24 * time.Hour,
			InactivityThreshold: 24 * time.Hour,
			ReplyGrace:          5 * time.Minute,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := mon.Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
		for _, pair := range [][2]string{{reqEarly, attEarly}, {reqGrace, attGrace}} {
			if _, err := f.dm.SQLDB().Exec(`UPDATE activation_attempts SET state='succeeded' WHERE id=?`, pair[1]); err != nil {
				t.Fatal(err)
			}
			if _, err := f.dm.SQLDB().Exec(`UPDATE activation_requests SET state='succeeded' WHERE id=?`, pair[0]); err != nil {
				t.Fatal(err)
			}
		}
		up, err := mon.Refresh(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if s := watchdogFindSession(t, up.Snapshot, attEarly); s.Watchdog.ReplyStatus != ReplyStatusReplyReceived {
			t.Fatalf("early reply not recognized: %+v", s.Watchdog)
		}
		if s := watchdogFindSession(t, up.Snapshot, attGrace); s.Watchdog.ReplyStatus != ReplyStatusPendingGrace {
			t.Fatalf("grace reply pending state = %+v", s.Watchdog)
		}
		clock.Advance(2 * time.Minute)
		f.watchdogSeedMessage("bravo", "omega", commGrace, clock.Now().Unix())
		up, err = mon.Refresh(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if s := watchdogFindSession(t, up.Snapshot, attGrace); s.Watchdog.ReplyStatus != ReplyStatusReplyReceived {
			t.Fatalf("within-grace reply not recognized: %+v", s.Watchdog)
		}
		clock.Advance(10 * time.Minute)
		up, err = mon.Refresh(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(watchdogEventsOfKind(up.Events, "missing_reply")) != 0 {
			t.Fatalf("satisfied replies produced missing_reply: %+v", up.Events)
		}
	})

	t.Run("unavailable_commission_evidence", func(t *testing.T) {
		now := time.Unix(1_800_000_700, 0).UTC()
		clock := &watchdogClock{now: now}
		f := newMonitorFixture(t, now)
		reqID, attID := f.seedSession("charlie", "ses_wd_evidence", "running", "running", "provider/m", "default", now.Unix())
		mon, err := New(f.dm, Options{
			Now:                 clock.Now,
			LongRunThreshold:    24 * time.Hour,
			InactivityThreshold: 24 * time.Hour,
			ReplyGrace:          5 * time.Minute,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := mon.Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
		if _, err := f.dm.SQLDB().Exec(`UPDATE activation_attempts SET state='succeeded' WHERE id=?`, attID); err != nil {
			t.Fatal(err)
		}
		if _, err := f.dm.SQLDB().Exec(`UPDATE activation_requests SET state='succeeded' WHERE id=?`, reqID); err != nil {
			t.Fatal(err)
		}
		// Observe the successful run immediately so the grace window starts
		// then, while commission evidence is still unavailable.
		up, err := mon.Refresh(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if s := watchdogFindSession(t, up.Snapshot, attID); s.Watchdog.ReplyStatus != ReplyStatusEvidenceUnavailable {
			t.Fatalf("initial unavailable evidence watchdog = %+v", s.Watchdog)
		}
		clock.Advance(5 * time.Minute)
		up, err = mon.Refresh(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(watchdogEventsOfKind(up.Events, "missing_reply")) != 0 {
			t.Fatalf("missing commission evidence still emitted missing_reply: %+v", up.Events)
		}
		s := watchdogFindSession(t, up.Snapshot, attID)
		if s.Watchdog.ReplyStatus != ReplyStatusEvidenceUnavailable ||
			s.Watchdog.ReplyEvidence != "commission_message_unavailable" {
			t.Fatalf("unavailable evidence watchdog = %+v", s.Watchdog)
		}
		// Once the exact commission record is available, confirmed absence
		// after the elapsed grace is reported.
		commission := f.watchdogCommissionForRequest(reqID, now.Unix())
		up, err = mon.Refresh(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		missing := watchdogEventsOfKind(up.Events, "missing_reply")
		if len(missing) != 1 || missing[0].MessageID != commission {
			t.Fatalf("restored evidence missing_reply = %+v", up.Events)
		}
	})

	t.Run("coalesced_requests_exact_commissions", func(t *testing.T) {
		now := time.Unix(1_800_000_800, 0).UTC()
		clock := &watchdogClock{now: now}
		f := newMonitorFixture(t, now)
		req1, att1 := f.seedSession("charlie", "ses_wd_coalesced", "running", "running", "provider/m", "default", now.Unix())
		req2, att2 := f.seedSession("charlie", "ses_wd_coalesced", "running", "running", "provider/m", "default", now.Unix())
		comm1 := f.watchdogCommissionForRequest(req1, now.Unix())
		comm2 := f.watchdogCommissionForRequest(req2, now.Unix())
		if comm1 == comm2 {
			t.Fatal("coalesced fixture commissions are not distinct")
		}
		mon, err := New(f.dm, Options{
			Now:                 clock.Now,
			LongRunThreshold:    24 * time.Hour,
			InactivityThreshold: 24 * time.Hour,
			ReplyGrace:          5 * time.Minute,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := mon.Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
		for _, pair := range [][2]string{{req1, att1}, {req2, att2}} {
			if _, err := f.dm.SQLDB().Exec(`UPDATE activation_attempts SET state='succeeded' WHERE id=?`, pair[1]); err != nil {
				t.Fatal(err)
			}
			if _, err := f.dm.SQLDB().Exec(`UPDATE activation_requests SET state='succeeded' WHERE id=?`, pair[0]); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := mon.Refresh(context.Background()); err != nil {
			t.Fatal(err)
		}
		f.watchdogSeedMessage("charlie", "omega", comm1, clock.Now().Unix())
		clock.Advance(5 * time.Minute)
		up, err := mon.Refresh(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		missing := watchdogEventsOfKind(up.Events, "missing_reply")
		if len(missing) != 1 || missing[0].MessageID != comm2 || missing[0].AttemptID != att2 {
			t.Fatalf("coalesced missing_reply = %+v", missing)
		}
		if s := watchdogFindSession(t, up.Snapshot, att1); s.Watchdog.ReplyStatus != ReplyStatusReplyReceived {
			t.Fatalf("coalesced replied attempt status = %+v", s.Watchdog)
		}
		if s := watchdogFindSession(t, up.Snapshot, att2); s.Watchdog.ReplyStatus != ReplyStatusMissingReply {
			t.Fatalf("coalesced missing attempt status = %+v", s.Watchdog)
		}
		f.watchdogSeedMessage("charlie", "omega", comm2, clock.Now().Unix())
		up, err = mon.Refresh(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(watchdogEventsOfKind(up.Events, "missing_reply")) != 0 {
			t.Fatalf("coalesced late reply duplicated missing_reply: %+v", up.Events)
		}
		if s := watchdogFindSession(t, up.Snapshot, att2); s.Watchdog.ReplyStatus != ReplyStatusReplyReceived {
			t.Fatalf("coalesced late reply status = %+v", s.Watchdog)
		}
	})
}

func TestWatchdogRunDeadlinesReconciliationDedupeAndCleanShutdown(t *testing.T) {
	now := time.Unix(1_800_000_900, 0).UTC()
	clock := &watchdogClock{now: now}
	f := newMonitorFixture(t, now)
	_, attID := f.seedSession("alpha", "ses_wd_runner", "running", "running", "provider/m", "default", now.Unix())
	telem := &watchdogTelemetry{available: true, updated: 100}
	mon, err := New(f.dm, Options{
		Now:                 clock.Now,
		TelemetryReader:     telem,
		LongRunThreshold:    10 * time.Minute,
		InactivityThreshold: time.Hour,
		ReplyGrace:          5 * time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	src := newFakeSource()
	notifier := newRecordingNotifier()
	out, errOut := &lockedBuffer{}, &lockedBuffer{}
	afterCh := make(chan time.Duration, 8)
	timerCh := make(chan chan time.Time, 8)
	after := func(d time.Duration) <-chan time.Time {
		c := make(chan time.Time, 1)
		afterCh <- d
		timerCh <- c
		return c
	}
	ctx, cancel := context.WithCancel(context.Background())
	runDone := make(chan error, 1)
	go func() {
		runDone <- mon.Run(ctx, src, RunOptions{
			Out: out, ErrOut: errOut, JSON: true, Notify: true, Notifier: notifier, After: after,
		})
	}()
	waitFor(t, func() bool { return strings.Contains(out.String(), "ses_wd_runner") })
	nextTimer := func() (time.Duration, chan time.Time) {
		select {
		case d := <-afterCh:
			select {
			case c := <-timerCh:
				return d, c
			case <-time.After(time.Second):
				t.Fatal("timer channel not armed")
			}
		case <-time.After(time.Second):
			t.Fatal("deadline timer not armed")
		}
		return 0, nil
	}
	d1, t1 := nextTimer()
	if d1 != 10*time.Minute {
		t.Fatalf("first deadline delay = %s, want 10m", d1)
	}
	clock.Advance(10 * time.Minute)
	t1 <- clock.Now()
	ev := waitEvent(t, notifier.ch, "long_run")
	if ev.AttemptID != attID {
		t.Fatalf("deadline event = %+v", ev)
	}
	d2, _ := nextTimer()
	if d2 != 50*time.Minute {
		t.Fatalf("second deadline delay = %s, want remaining inactivity 50m", d2)
	}
	// A missed-event/filesystem reconciliation wake must not duplicate the
	// already delivered deadline notification; it re-arms the next deadline.
	src.ch <- Change{Missed: true, Reason: "inotify_queue_overflow"}
	d3, _ := nextTimer()
	if d3 != 50*time.Minute {
		t.Fatalf("post-reconcile deadline delay = %s, want 50m", d3)
	}
	if got := notifier.snapshot(); len(got) != 1 || got[0].Kind != "long_run" {
		t.Fatalf("duplicate notification after reconcile: %+v", got)
	}
	cancel()
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("Run returned %v on cancellation", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not exit on cancellation")
	}
	select {
	case <-src.closed:
	default:
		t.Fatal("Run did not close event source")
	}
}
