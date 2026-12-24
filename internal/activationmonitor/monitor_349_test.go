package activationmonitor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	tea "github.com/charmbracelet/bubbletea"
)

type countingOutputReader struct {
	mu         sync.Mutex
	calls      int
	sessionIDs []string
	messages   []string
}

func (r *countingOutputReader) RecentAssistantMessages(_ context.Context, sessionID string, _ int) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls++
	r.sessionIDs = append(r.sessionIDs, sessionID)
	return append([]string(nil), r.messages...), nil
}

func (r *countingOutputReader) callCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls
}

func (r *countingOutputReader) calledFor(sessionID string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, id := range r.sessionIDs {
		if id == sessionID {
			n++
		}
	}
	return n
}

// seedReportWhileMonitorReads retries a test-fixture INSERT while the live
// monitor is mid-reconcile; the monitor is read-only, but the fixture shares
// one SQLite connection and can observe a transient table lock while rows are
// open. Production writers have their own busy handling; this keeps the test
// deterministic without pausing or mutating the monitor.
func (f *monitorFixture) seedReportWhileMonitorReads(sender, recipient, subject, body string, createdAt int64) string {
	for attempt := 0; attempt < 200; attempt++ {
		id, key := "", ""
		n := f.next()
		id = fmt.Sprintf("msg-%016x", n+200000)
		key = fmt.Sprintf("report-key-%d", n)
		_, err := f.dm.SQLDB().Exec(
			`INSERT INTO pigeonhole_messages
			 (id, project_id, sender, recipient, subject, body, idempotency_key, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			id, f.project, sender, recipient, subject, body, key, createdAt,
		)
		if err == nil {
			return id
		}
		if !strings.Contains(err.Error(), "locked") {
			f.t.Fatalf("seed report while monitor reads: %v", err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	f.t.Fatalf("seed report while monitor reads: database stayed locked")
	return ""
}

func TestMonitor349IdleHistoricalFixtureBoundedStartupAndTransitions(t *testing.T) {
	now := time.Unix(1_800_003_000, 0).UTC()
	f := newMonitorFixture(t, now)
	// 18 recently terminal sessions, no active work.
	for i := 0; i < 18; i++ {
		state := "succeeded"
		switch i % 3 {
		case 1:
			state = "failed"
		case 2:
			state = "stale"
		}
		f.seedSession(fmt.Sprintf("agent-%02d", i), fmt.Sprintf("ses-349-%02d", i),
			state, state, "provider/model-349", "default", now.Add(-time.Duration(i+1)*time.Minute).Unix())
	}
	// 20 incoming agent-report metadata rows.
	for i := 0; i < 20; i++ {
		f.seedReport("bravo", "omega", fmt.Sprintf("status %02d", i), "body never read",
			now.Add(-time.Duration(i+1)*5*time.Second).Unix())
	}
	reader := &countingOutputReader{messages: []string{"historical output must not be fetched by default"}}
	mon, err := New(f.dm, Options{
		Now:                 func() time.Time { return now },
		OutputReader:        reader,
		LongRunThreshold:    24 * time.Hour,
		InactivityThreshold: 24 * time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	src := newFakeSource()
	notifier := newRecordingNotifier()
	out, errOut := &lockedBuffer{}, &lockedBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runDone := make(chan error, 1)
	go func() {
		runDone <- mon.Run(ctx, src, RunOptions{
			Out: out, ErrOut: errOut, Notify: true, Notifier: notifier,
		})
	}()
	waitFor(t, func() bool {
		s := out.String()
		return strings.Contains(s, "MPM activation monitor — read-only") && strings.Contains(s, "Recently completed sessions: 18")
	})
	startup := out.String()
	if reader.callCount() != 0 {
		t.Fatalf("default idle startup queried historical runtime output %d times, want 0", reader.callCount())
	}
	if got := notifier.snapshot(); len(got) != 0 {
		t.Fatalf("historical baseline notified: %+v", got)
	}
	for _, want := range []string{
		"Active sessions: 0",
		"Recently completed sessions: 18",
		"showing latest 5 of 18",
		"Recent agent reports (metadata only; never read or acknowledged): 20",
		"showing latest 5 of 20 metadata rows",
		"historical output excerpts: not queried by default",
		"ses-349-00", "status 00", "status 04",
	} {
		if !strings.Contains(startup, want) {
			t.Errorf("bounded startup missing %q:\n%s", want, startup)
		}
	}
	for _, absent := range []string{"ses-349-05", "status 05", "status 19"} {
		if strings.Contains(startup, absent) {
			t.Errorf("bounded startup unexpectedly printed bounded-out row %q:\n%s", absent, startup)
		}
	}
	if strings.Contains(startup, "historical output must not be fetched by default") {
		t.Fatalf("default startup printed historical runtime output:\n%s", startup)
	}
	if len(startup) > 6000 || len(strings.Split(strings.TrimRight(startup, "\n"), "\n")) > 80 {
		t.Fatalf("bounded startup too large: %d bytes, %d lines", len(startup), len(strings.Split(startup, "\n")))
	}

	// Repeated idle/historical-only filesystem wakeups must not replay the
	// snapshot or grow scrollback. Then one real new report must still update
	// promptly and append exactly one concise transition.
	before := out.String()
	for i := 0; i < 8; i++ {
		src.ch <- Change{Missed: i%2 == 0, Reason: "repeated_idle_wakeup"}
	}
	newReport := f.seedReportWhileMonitorReads("bravo", "omega", "new real report", "new body secret", now.Unix())
	src.ch <- Change{}
	waitEvent(t, notifier.ch, "report")
	waitFor(t, func() bool { return strings.Contains(out.String(), "transition: report from=bravo to=omega") })
	after := out.String()
	if strings.Count(after, "MPM activation monitor — read-only") != 1 ||
		strings.Count(after, "Recently completed sessions: 18") != 1 ||
		strings.Count(after, "Recent agent reports (metadata only") != 1 {
		t.Fatalf("repeated idle wakeups replayed the full snapshot:\n%s", after)
	}
	if strings.Count(after, "transition: report from=bravo to=omega") != 1 {
		t.Fatalf("real report transition count != 1:\n%s", after)
	}
	if len(after)-len(before) > 512 {
		t.Fatalf("idle wakeups grew output by %d bytes:\n%s", len(after)-len(before), after[len(before):])
	}
	if reader.callCount() != 0 {
		t.Fatalf("idle wakeups queried runtime output: calls=%d", reader.callCount())
	}
	if got := notifier.snapshot(); len(got) != 1 || got[0].ReportID != newReport {
		t.Fatalf("report notifications = %+v", got)
	}
	if strings.Contains(after, "new body secret") {
		t.Fatalf("transition leaked report body:\n%s", after)
	}

	cancel()
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("Run returned %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not exit")
	}
}

func TestMonitor349TerminalDurationTruthfulAndActiveElapsed(t *testing.T) {
	base := time.Unix(1_800_004_000, 0).UTC()
	now := base
	f := newMonitorFixture(t, base)
	_, activeAtt := f.seedSession("alpha", "ses-349-active", "running", "running",
		"provider/a", "default", base.Add(-90*time.Second).Unix())
	_, terminalAtt := f.seedSession("charlie", "ses-349-terminal", "succeeded", "succeeded",
		"provider/t", "default", base.Add(-3600*time.Second).Unix())
	_ = activeAtt
	_ = terminalAtt
	reader := &countingOutputReader{messages: []string{"x"}}
	mon, err := New(f.dm, Options{
		Now:                 func() time.Time { return now },
		OutputReader:        reader,
		LongRunThreshold:    24 * time.Hour,
		InactivityThreshold: 24 * time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	up, err := mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(up.Snapshot.ActiveSessions) != 1 || len(up.Snapshot.RecentSessions) != 1 {
		t.Fatalf("snapshot active=%d recent=%d", len(up.Snapshot.ActiveSessions), len(up.Snapshot.RecentSessions))
	}
	active := up.Snapshot.ActiveSessions[0]
	if active.ElapsedStatus != ElapsedStatusRunningSinceLaunch || active.ElapsedSeconds != 90 {
		t.Fatalf("active elapsed = %+v", active)
	}
	terminal := up.Snapshot.RecentSessions[0]
	if terminal.ElapsedStatus != ElapsedStatusCompletionTimeNotRecorded ||
		terminal.ElapsedSeconds != 0 || terminal.Elapsed != "not recorded" {
		t.Fatalf("terminal elapsed fabricated duration: %+v", terminal)
	}
	if terminal.Output.Status != "not_collected" || !strings.Contains(terminal.Output.Note, "on demand") {
		t.Fatalf("terminal output status = %+v", terminal.Output)
	}
	if reader.callCount() != 1 || reader.calledFor("ses-349-terminal") != 0 {
		// Only the active session may be queried; terminal history must not.
		t.Fatalf("output reader calls = %d terminal=%d, want 1 active-only", reader.callCount(), reader.calledFor("ses-349-terminal"))
	}

	now = base.Add(time.Hour)
	up2, err := mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	terminal2 := up2.Snapshot.RecentSessions[0]
	if terminal2.ElapsedStatus != ElapsedStatusCompletionTimeNotRecorded ||
		terminal2.ElapsedSeconds != 0 || terminal2.Elapsed != "not recorded" {
		t.Fatalf("terminal elapsed grew with wall clock: %+v", terminal2)
	}
	active2 := up2.Snapshot.ActiveSessions[0]
	if active2.ElapsedSeconds <= active.ElapsedSeconds {
		t.Fatalf("active elapsed did not advance: %d -> %d", active.ElapsedSeconds, active2.ElapsedSeconds)
	}
	// Elapsed-only changes must not churn the snapshot signature.
	if up2.Changed || len(up2.Events) != 0 {
		t.Fatalf("elapsed-only reconcile reported changed=%v events=%+v", up2.Changed, up2.Events)
	}
	if reader.calledFor("ses-349-terminal") != 0 {
		t.Fatalf("elapsed-only reconcile queried terminal history: calls=%d", reader.calledFor("ses-349-terminal"))
	}
}

func TestMonitor349HistoryOnDemandBoundedRedactedAndNotPushed(t *testing.T) {
	now := time.Unix(1_800_005_000, 0).UTC()
	f := newMonitorFixture(t, now)
	for i := 0; i < 5; i++ {
		f.seedSession(fmt.Sprintf("agent-%d", i), fmt.Sprintf("ses-history-%d", i),
			"succeeded", "succeeded", "provider/h", "default", now.Add(-time.Duration(i+1)*time.Minute).Unix())
	}
	secret := "sk-historysecret1234567890"
	reader := &countingOutputReader{messages: []string{
		"visible progress " + secret + " " + strings.Repeat("y", 5000),
	}}
	mon, err := New(f.dm, Options{
		Now:                 func() time.Time { return now },
		OutputReader:        reader,
		OutputMaxBytes:      512,
		LongRunThreshold:    24 * time.Hour,
		InactivityThreshold: 24 * time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	up, err := mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if reader.callCount() != 0 {
		t.Fatalf("default Refresh queried history output: calls=%d", reader.callCount())
	}
	for _, s := range up.Snapshot.RecentSessions {
		if s.Output.Status != "not_collected" || s.Output.Text != "" {
			t.Fatalf("default recent output = %+v", s.Output)
		}
	}

	history, err := mon.History(context.Background(), 3)
	if err != nil {
		t.Fatal(err)
	}
	if reader.callCount() != 3 {
		t.Fatalf("on-demand history calls = %d, want 3", reader.callCount())
	}
	if len(history.Sessions) != 3 || history.Total != 5 || !history.Truncated || history.Requested != 3 {
		t.Fatalf("history view = %+v", history)
	}
	for _, s := range history.Sessions {
		out := s.Output
		if out.Status != "available" || !out.Redacted || !out.Truncated ||
			!utf8.ValidString(out.Text) || len(out.Text) > 512 ||
			strings.Contains(out.Text, secret) || strings.Contains(out.Text, "\x1b[") {
			t.Fatalf("history output = %+v", out)
		}
	}
	var human strings.Builder
	if err := RenderHumanWithOptions(&human, up, RenderOptions{History: &history}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(human.String(), "Historical output excerpts (on demand): 3 of 5") ||
		strings.Contains(human.String(), "not queried by default") ||
		!strings.Contains(human.String(), "historical output excerpts: requested (bounded excerpts below)") ||
		strings.Contains(human.String(), secret) {
		t.Fatalf("human history render = %s", human.String())
	}
	var jsonBuf strings.Builder
	if err := RenderJSONWithOptions(&jsonBuf, up, RenderOptions{History: &history}); err != nil {
		t.Fatal(err)
	}
	var decoded map[string]interface{}
	if err := json.Unmarshal([]byte(jsonBuf.String()), &decoded); err != nil {
		t.Fatalf("history json decode: %v", err)
	}
	if decoded["history"] == nil || strings.Contains(jsonBuf.String(), secret) {
		t.Fatalf("history json missing/leaked: %s", jsonBuf.String())
	}

	// A later default refresh still does not query or push history excerpts.
	up2, err := mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if reader.callCount() != 3 {
		t.Fatalf("post-history default refresh queried history: calls=%d", reader.callCount())
	}
	for _, s := range up2.Snapshot.RecentSessions {
		if s.Output.Status != "not_collected" || s.Output.Text != "" {
			t.Fatalf("history leaked into default snapshot: %+v", s.Output)
		}
	}
}

func TestMonitor349ObserverRestartDoesNotReplayNotifications(t *testing.T) {
	now := time.Unix(1_800_006_000, 0).UTC()
	f := newMonitorFixture(t, now)
	f.seedReport("alpha", "omega", "baseline historical", "body", now.Add(-time.Minute).Unix())

	mon1, err := New(f.dm, Options{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if up, err := mon1.Refresh(context.Background()); err != nil || !up.Baseline || len(up.Events) != 0 {
		t.Fatalf("first baseline = %+v err=%v", up, err)
	}
	firstID := f.seedReport("bravo", "omega", "new report one", "body", now.Unix())
	up, err := mon1.Refresh(context.Background())
	if err != nil || len(up.Events) != 1 || up.Events[0].ReportID != firstID {
		t.Fatalf("first new report = %+v err=%v", up, err)
	}

	// Reopen/recreate the observer over the same authoritative state: the
	// startup baseline must be silent and must not replay already-seen rows.
	mon2, err := New(f.dm, Options{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	up, err = mon2.Refresh(context.Background())
	if err != nil || len(up.Events) != 0 {
		t.Fatalf("reopened baseline replayed notifications: %+v err=%v", up.Events, err)
	}
	up, err = mon2.Refresh(context.Background())
	if err != nil || len(up.Events) != 0 {
		t.Fatalf("reopened duplicate reconcile replayed notifications: %+v err=%v", up.Events, err)
	}
	secondID := f.seedReport("bravo", "omega", "new report two", "body", now.Add(time.Second).Unix())
	now = now.Add(time.Second)
	up, err = mon2.Refresh(context.Background())
	if err != nil || len(up.Events) != 1 || up.Events[0].ReportID != secondID {
		t.Fatalf("post-reopen new report = %+v err=%v", up.Events, err)
	}
}

func TestMonitor349ObserverLockSingleInstance(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	dbPath := filepath.Join(t.TempDir(), "mpm.db")
	first, err := AcquireObserverLock(dbPath)
	if err != nil {
		t.Fatalf("first lock: %v", err)
	}
	if _, err := os.Stat(dbPath); !os.IsNotExist(err) {
		t.Fatalf("observer lock created database: %v", err)
	}
	if _, err := AcquireObserverLock(dbPath); !errors.Is(err, ErrObserverAlreadyRunning) {
		t.Fatalf("second lock error = %v, want ErrObserverAlreadyRunning", err)
	}
	other, err := AcquireObserverLock(filepath.Join(filepath.Dir(dbPath), "other.db"))
	if err != nil {
		t.Fatalf("disjoint scope lock: %v", err)
	}
	_ = other.Release()
	if err := first.Release(); err != nil {
		t.Fatalf("release: %v", err)
	}
	again, err := AcquireObserverLock(dbPath)
	if err != nil {
		t.Fatalf("reacquire: %v", err)
	}
	_ = again.Release()
}

func TestMonitor349DashboardBoundedAttentionAndHistoryOnDemand(t *testing.T) {
	now := time.Unix(1_800_007_000, 0).UTC()
	secret := "sk-dashboardsecret1234567890"
	snap := Snapshot{
		GeneratedAt:         now.Unix(),
		GeneratedAtRFC3339:  now.Format(time.RFC3339),
		RecentWindowSeconds: int64(24 * time.Hour / time.Second),
		ActiveSessions: []SessionView{{
			Agent: "alpha", State: "running", Elapsed: "2m0s", ElapsedSeconds: 120,
			ElapsedStatus: ElapsedStatusRunningSinceLaunch, Model: "provider/a",
			NativeSessionID: "ses_dash_active", CompletionScope: CompletionScopeNativeOnly,
			Watchdog: SessionWatchdogView{ActivityStatus: ActivityStatusActive, TelemetryStatus: TelemetryStatusAvailable},
		}},
	}
	for i := 0; i < 18; i++ {
		outcome := "succeeded"
		if i%4 == 1 {
			outcome = "failed"
		}
		s := SessionView{
			Agent: fmt.Sprintf("agent-%02d", i), State: outcome,
			Elapsed: "not recorded", ElapsedStatus: ElapsedStatusCompletionTimeNotRecorded,
			NativeSessionID: fmt.Sprintf("ses_dash_%02d", i), TerminalOutcome: &outcome, Terminal: true,
			CompletionScope: CompletionScopeNativeOnly,
			Watchdog: SessionWatchdogView{
				TerminalClass: TerminalClassSucceeded, TimeoutStatus: TimeoutStatusNotApplicable,
				ReplyStatus: ReplyStatusReplyReceived,
			},
		}
		if i == 0 {
			s.Watchdog.TerminalClass = TerminalClassGenericFailure
			s.Watchdog.TimeoutStatus = TimeoutStatusUnavailable
		}
		if i == 2 {
			s.Watchdog.ReplyStatus = ReplyStatusMissingReply
			s.Watchdog.CommissionMessageID = "msg-commission-missing"
		}
		if i == 3 {
			s.Watchdog.ReplyStatus = ReplyStatusEvidenceUnavailable
		}
		snap.RecentSessions = append(snap.RecentSessions, s)
	}
	for i := 0; i < 20; i++ {
		subject := fmt.Sprintf("status %02d", i)
		r := AgentReportView{
			ID: fmt.Sprintf("msg-rep-%02d", i), Sender: "bravo", Recipient: "omega",
			Subject: subject, Elapsed: "10s", CreatedAt: now.Unix() - int64(i),
		}
		if i == 0 {
			r.Subject = "QUESTION — operator authority required"
		}
		if i == 1 {
			r.Subject = "BLOCKED — awaiting answer"
			r.Replied = true // answered, not outstanding
		}
		snap.RecentAgentReports = append(snap.RecentAgentReports, r)
	}

	out := renderDashboardView(snap, dashboardViewState{}, 200, 30)
	for _, want := range []string{
		"MPM activation dashboard — read-only",
		"Active agents: 1", "agent=alpha state=running elapsed=2m0s",
		"Attention: 3 (outstanding questions/blocked=1 missing reports=1 active watchdog alerts=0 reply evidence unavailable=1)",
		"question report from=bravo to=omega", "QUESTION — operator authority required",
		"missing report agent=agent-02", "commission=msg-commission-missing",
		"reply evidence unavailable agent=agent-03 session=ses_dash_03 (not claimed missing)",
		"Recent terminal outcomes: 18", "outcome=failed", "elapsed=not recorded (completion time not recorded)",
		"commissioned_work_verified=false",
		"Agent correspondence summary: 20 recent metadata rows",
		"(showing latest 3 of 20 metadata rows)",
		"press h",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("dashboard missing %q:\n%s", want, out)
		}
	}
	attentionPart := out
	if idx := strings.Index(out, "Attention:"); idx >= 0 {
		attentionPart = out[idx:]
		if next := strings.Index(attentionPart, "Recent terminal outcomes:"); next >= 0 {
			attentionPart = attentionPart[:next]
		}
	}
	if strings.Contains(attentionPart, "BLOCKED — awaiting answer") {
		t.Fatalf("answered blocked report shown as outstanding attention:\n%s", attentionPart)
	}
	if !strings.Contains(out, "classification=blocked replied=true") {
		t.Fatalf("correspondence summary did not show answered blocked metadata:\n%s", out)
	}
	lines := strings.Split(strings.TrimRight(out, "\n"), "\n")
	if len(lines) > 30 || !strings.HasPrefix(out, "MPM activation dashboard — read-only") {
		t.Fatalf("dashboard exceeded terminal height or lost header: %d lines\n%s", len(lines), out)
	}
	if strings.Contains(out, "\x1b") || strings.Contains(out, secret) {
		t.Fatalf("dashboard contained ANSI or secret:\n%s", out)
	}

	history := &HistoryView{
		Total: 18, Requested: 3, Truncated: true,
		Sessions: []SessionView{{
			Agent: "agent-00", NativeSessionID: "ses_dash_00", State: "succeeded",
			Output: SessionOutputView{
				Status: "available", Source: OutputSourceLabel,
				Text: "visible history line " + secret + "\nsecond line", Redacted: true, Bytes: 80, MessageCount: 1,
			},
		}},
	}
	outHist := renderDashboardView(snap, dashboardViewState{history: history, historyVisible: true}, 120, 40)
	if !strings.Contains(outHist, "Historical excerpts (on demand): 1 of 18 recent sessions") ||
		!strings.Contains(outHist, "visible history line") ||
		!strings.Contains(outHist, "REDACTED") ||
		strings.Contains(outHist, secret) || strings.Contains(outHist, "\x1b") {
		t.Fatalf("dashboard history render = %s", outHist)
	}
	if len(strings.Split(strings.TrimRight(outHist, "\n"), "\n")) > 40 || strings.Contains(outHist, "\x1b") {
		t.Fatalf("dashboard history exceeded height or leaked ANSI:\n%s", outHist)
	}
	outErr := renderDashboardView(snap, dashboardViewState{historyVisible: true, historyErr: "boom " + secret}, 120, 40)
	if strings.Contains(outErr, secret) || !strings.Contains(outErr, "unavailable") {
		t.Fatalf("dashboard history error leaked secret:\n%s", outErr)
	}
}

func TestMonitor349DashboardAttentionActiveAlertsOnly(t *testing.T) {
	now := time.Unix(1_800_007_500, 0).UTC()
	snap := Snapshot{
		GeneratedAt:         now.Unix(),
		GeneratedAtRFC3339:  now.Format(time.RFC3339),
		RecentWindowSeconds: int64(24 * time.Hour / time.Second),
		ActiveSessions: []SessionView{
			{
				Agent: "alpha", State: "running", Elapsed: "2h0m0s", ElapsedSeconds: 7200,
				NativeSessionID: "ses_active_only_1", CompletionScope: CompletionScopeNativeOnly,
				Watchdog: SessionWatchdogView{
					LongRunExceeded:   true,
					ActivityStatus:    ActivityStatusObservedInactive,
					InactivityElapsed: "12m0s",
					TelemetryStatus:   TelemetryStatusAvailable,
				},
			},
			{
				Agent: "beta", State: "running", Elapsed: "5m0s", ElapsedSeconds: 300,
				NativeSessionID: "ses_active_only_2", CompletionScope: CompletionScopeNativeOnly,
				Watchdog: SessionWatchdogView{
					ActivityStatus:  ActivityStatusTelemetryUnavailable,
					TelemetryStatus: TelemetryStatusUnavailable,
				},
			},
		},
	}
	out := renderDashboardView(snap, dashboardViewState{}, 120, 40)
	for _, want := range []string{
		"Attention: 3 (outstanding questions/blocked=0 missing reports=0 active watchdog alerts=3 reply evidence unavailable=0)",
		"active alert agent=alpha condition=long_run_exceeded elapsed=2h0m0s",
		"active alert agent=alpha condition=observed_inactive inactivity_elapsed=12m0s",
		"active alert agent=beta condition=telemetry_unavailable (not inactivity; no hang claimed)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("active-only attention missing %q:\n%s", want, out)
		}
	}
	attention := out[strings.Index(out, "Attention:"):]
	if end := strings.Index(attention, "Recent terminal outcomes:"); end >= 0 {
		attention = attention[:end]
	}
	if strings.Contains(attention, "(none)") {
		t.Fatalf("active-only attention rendered as none:\n%s", attention)
	}
}

func TestMonitor349DashboardAttentionMixedWithActiveAlerts(t *testing.T) {
	now := time.Unix(1_800_007_600, 0).UTC()
	snap := Snapshot{
		GeneratedAt:         now.Unix(),
		GeneratedAtRFC3339:  now.Format(time.RFC3339),
		RecentWindowSeconds: int64(24 * time.Hour / time.Second),
		ActiveSessions: []SessionView{{
			Agent: "alpha", State: "running", Elapsed: "2h0m0s", ElapsedSeconds: 7200,
			NativeSessionID: "ses_mixed_active", CompletionScope: CompletionScopeNativeOnly,
			Watchdog: SessionWatchdogView{
				LongRunExceeded: true,
				ActivityStatus:  ActivityStatusActive,
				TelemetryStatus: TelemetryStatusAvailable,
			},
		}},
		RecentSessions: []SessionView{
			{
				Agent: "beta", State: "succeeded", NativeSessionID: "ses_mixed_missing",
				CompletionScope: CompletionScopeNativeOnly,
				Watchdog: SessionWatchdogView{
					ReplyStatus:         ReplyStatusMissingReply,
					CommissionMessageID: "msg-commission-mixed",
				},
			},
			{
				Agent: "gamma", State: "failed", NativeSessionID: "ses_mixed_evidence",
				CompletionScope: CompletionScopeNativeOnly,
				Watchdog: SessionWatchdogView{
					ReplyStatus: ReplyStatusEvidenceUnavailable,
				},
			},
		},
		RecentAgentReports: []AgentReportView{{
			ID: "msg-rep-mixed", Sender: "delta", Recipient: "omega",
			Subject: "QUESTION — authority required", Elapsed: "5s",
		}},
	}
	out := renderDashboardView(snap, dashboardViewState{}, 120, 40)
	for _, want := range []string{
		"Attention: 4 (outstanding questions/blocked=1 missing reports=1 active watchdog alerts=1 reply evidence unavailable=1)",
		"question report from=delta to=omega",
		"missing report agent=beta session=ses_mixed_missing commission=msg-commission-mixed",
		"active alert agent=alpha condition=long_run_exceeded elapsed=2h0m0s",
		"… (1 more attention items bounded; use --once --json for full metadata)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("mixed attention missing %q:\n%s", want, out)
		}
	}
}

func TestMonitor349DashboardModelHistoryOnDemandAndQuit(t *testing.T) {
	now := time.Unix(1_800_008_000, 0).UTC()
	f := newMonitorFixture(t, now)
	reqID, attID := f.seedSession("alpha", "ses_dash_model", "running", "running",
		"provider/m", "default", now.Add(-5*time.Second).Unix())
	_, _ = reqID, attID
	f.seedSession("charlie", "ses_dash_model_history", "succeeded", "succeeded",
		"provider/m", "default", now.Add(-10*time.Minute).Unix())
	reader := &countingOutputReader{messages: []string{"excerpt visible"}}
	mon, err := New(f.dm, Options{Now: func() time.Time { return now }, OutputReader: reader})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mon.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	updates := make(chan Update, 1)
	updates <- Update{Snapshot: mustSnapshot(t, mon, now), Baseline: true}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	model := NewDashboardModel(mon, updates, ctx, DashboardOptions{})
	if cmd := model.Init(); cmd == nil {
		t.Fatal("dashboard Init returned nil")
	}
	baselineCalls := reader.callCount()
	model.Update(dashboardUpdateMsg{update: Update{Snapshot: mustSnapshot(t, mon, now), Baseline: true}})
	if !strings.Contains(model.View(), "MPM activation dashboard — read-only") {
		t.Fatalf("dashboard view before history = %s", model.View())
	}
	if reader.callCount() != baselineCalls {
		t.Fatalf("dashboard fetched history before request: calls=%d baseline=%d", reader.callCount(), baselineCalls)
	}
	// h opens on-demand history and triggers one bounded fetch command.
	_, cmd := model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'h'}})
	if cmd == nil || !model.historyVisible || !model.historyLoading {
		t.Fatalf("history key state visible=%v loading=%v cmd=%v", model.historyVisible, model.historyLoading, cmd)
	}
	msg, ok := cmd().(dashboardHistoryMsg)
	if !ok {
		t.Fatalf("history command message = %T", msg)
	}
	model.Update(msg)
	if model.history == nil || model.historyLoading || reader.callCount() != baselineCalls+1 {
		t.Fatalf("loaded history=%v loading=%v calls=%d baseline=%d", model.history, model.historyLoading, reader.callCount(), baselineCalls)
	}
	view := model.View()
	if !strings.Contains(view, "Historical excerpts (on demand)") || !strings.Contains(view, "excerpt visible") {
		t.Fatalf("dashboard history view = %s", view)
	}
	// h hides without another fetch.
	_, cmd = model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'h'}})
	if cmd != nil || model.historyVisible || reader.callCount() != baselineCalls+1 {
		t.Fatalf("hide history cmd=%v visible=%v calls=%d", cmd, model.historyVisible, reader.callCount())
	}
	_, quitCmd := model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if !model.quitting || quitCmd == nil {
		t.Fatalf("quit model quitting=%v cmd=%v", model.quitting, quitCmd)
	}
	if _, closedCmd := model.Update(dashboardClosedMsg{}); closedCmd == nil || !model.quitting {
		t.Fatalf("closed update did not quit: %+v", closedCmd)
	}
}

func TestMonitor349ReportRepliedMetadataOnly(t *testing.T) {
	now := time.Unix(1_800_009_000, 0).UTC()
	f := newMonitorFixture(t, now)
	questionID := f.seedReport("bravo", "omega", "QUESTION — authority required",
		"question body secret", now.Add(-30*time.Second).Unix())
	answeredID := f.seedReport("charlie", "omega", "BLOCKED — decision pending",
		"blocked body secret", now.Add(-20*time.Second).Unix())
	answerID := f.seedReport("omega", "bravo", "ANSWER — approved",
		"answer body must never appear", now.Unix())
	if _, err := f.dm.SQLDB().Exec(`UPDATE pigeonhole_messages SET reply_to = ? WHERE id = ?`, answeredID, answerID); err != nil {
		t.Fatal(err)
	}
	mon, err := New(f.dm, Options{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	up, err := mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	reports := up.Snapshot.RecentAgentReports
	if len(reports) != 2 {
		t.Fatalf("reports = %+v", reports)
	}
	byID := map[string]AgentReportView{}
	for _, r := range reports {
		byID[r.ID] = r
		if strings.Contains(r.Subject, "secret") || strings.Contains(r.Subject, "body") {
			t.Fatalf("report metadata leaked content: %+v", r)
		}
	}
	if byID[questionID].Replied || !byID[answeredID].Replied {
		t.Fatalf("replied flags = question=%v answered=%v", byID[questionID].Replied, byID[answeredID].Replied)
	}
	var readAt, ackAt interface{}
	if err := f.dm.SQLDB().QueryRow(`SELECT read_at, acknowledged_at FROM pigeonhole_messages WHERE id = ?`, questionID).Scan(&readAt, &ackAt); err != nil {
		t.Fatal(err)
	}
	if readAt != nil || ackAt != nil {
		t.Fatalf("monitor marked report read/ack: %v/%v", readAt, ackAt)
	}
}
