package activationmonitor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	core "github.com/flowbyte-com/mpm-core"
)

type monitorFixture struct {
	t       *testing.T
	dm      *core.DatabaseManager
	project string
	seq     int
	now     time.Time
}

func newMonitorFixture(t *testing.T, now time.Time) *monitorFixture {
	t.Helper()
	dm := core.NewTestDM(t)
	project := "cpj-4444444444444444"
	if _, err := dm.SQLDB().Exec(`INSERT OR IGNORE INTO projects (id) VALUES (?)`, project); err != nil {
		t.Fatalf("seed project: %v", err)
	}
	return &monitorFixture{t: t, dm: dm, project: project, now: now}
}

func (f *monitorFixture) next() int {
	f.seq++
	return f.seq
}

func (f *monitorFixture) seedSession(agent, nativeSession, reqState, attState, model, variant string, createdAt int64) (string, string) {
	f.t.Helper()
	n := f.next()
	reqID := fmt.Sprintf("req-%016x", n)
	attID := fmt.Sprintf("att-%016x", n)
	msgID := fmt.Sprintf("msg-%016x", n+100000)
	key := fmt.Sprintf("monitor-key-%d", n)
	if _, err := f.dm.SQLDB().Exec(
		`INSERT INTO activation_requests
		 (id, project_id, requester, target, message_id, reason, idempotency_key,
		  state, epoch, created_at, selected_model, selected_variant, effective_model, effective_variant)
		 VALUES (?, ?, 'omega', ?, ?, 'monitor fixture', ?, ?, 1, ?, ?, ?, ?, ?)`,
		reqID, f.project, agent, msgID, key, reqState, createdAt,
		model, variant, model, variant,
	); err != nil {
		f.t.Fatalf("seed request %s: %v", reqID, err)
	}
	if _, err := f.dm.SQLDB().Exec(
		`INSERT INTO activation_attempts
		 (id, request_id, attempt, claim_epoch, owner, native_session_id, state, created_at,
		  selected_model, selected_variant, effective_model, effective_variant)
		 VALUES (?, ?, 1, 1, 'mpm-scheduler', ?, ?, ?, ?, ?, ?, ?)`,
		attID, reqID, nativeSession, attState, createdAt, model, variant, model, variant,
	); err != nil {
		f.t.Fatalf("seed attempt %s: %v", attID, err)
	}
	return reqID, attID
}

func (f *monitorFixture) seedReport(sender, recipient, subject, body string, createdAt int64) string {
	f.t.Helper()
	n := f.next()
	id := fmt.Sprintf("msg-%016x", n+200000)
	key := fmt.Sprintf("report-key-%d", n)
	if _, err := f.dm.SQLDB().Exec(
		`INSERT INTO pigeonhole_messages
		 (id, project_id, sender, recipient, subject, body, idempotency_key, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		id, f.project, sender, recipient, subject, body, key, createdAt,
	); err != nil {
		f.t.Fatalf("seed report %s: %v", id, err)
	}
	return id
}

func TestMonitorSnapshotDisplaysSessionFieldsAndCompletionScope(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	f := newMonitorFixture(t, now)
	f.seedSession("alpha", "ses_running_alpha", "running", "running", "provider/model-a", "max", now.Add(-125*time.Second).Unix())
	f.seedSession("charlie", "ses_done_charlie", "succeeded", "succeeded", "provider/model-b", "default", now.Add(-time.Hour).Unix())
	f.seedSession("charlie", "ses_old_charlie", "failed", "failed", "provider/model-b", "default", now.Add(-48*time.Hour).Unix())
	reportID := f.seedReport("charlie", "omega", "completion report sk-1234567890abcdef", "sensitive body must not be read", now.Add(-30*time.Second).Unix())
	f.seedReport("omega", "alpha", "commission for alpha", "task body", now.Add(-20*time.Second).Unix())

	mon, err := New(f.dm, Options{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	up, err := mon.Refresh(context.Background())
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if !up.Baseline || len(up.Events) != 0 {
		t.Fatalf("startup refresh baseline=%v events=%+v", up.Baseline, up.Events)
	}
	if len(up.Snapshot.ActiveSessions) != 1 || len(up.Snapshot.RecentSessions) != 1 {
		t.Fatalf("sessions active=%d recent=%d", len(up.Snapshot.ActiveSessions), len(up.Snapshot.RecentSessions))
	}
	active := up.Snapshot.ActiveSessions[0]
	if active.Agent != "alpha" || active.Model != "provider/model-a" || active.ModelVariant != "max" ||
		active.NativeSessionID != "ses_running_alpha" || active.State != "running" || !active.Active ||
		active.Terminal || active.TerminalOutcome != nil || active.ElapsedSeconds != 125 ||
		active.CompletionScope != CompletionScopeNativeOnly || active.CommissionedWorkVerified {
		t.Fatalf("active session = %+v", active)
	}
	if active.CommissionedWorkNote == "" {
		t.Fatal("active session omitted commissioned-work distinction note")
	}
	recent := up.Snapshot.RecentSessions[0]
	if recent.Agent != "charlie" || recent.State != "succeeded" || !recent.Terminal ||
		recent.TerminalOutcome == nil || *recent.TerminalOutcome != "succeeded" ||
		!recent.NativeSessionTerminal || recent.CommissionedWorkVerified ||
		recent.CompletionScope != CompletionScopeNativeOnly {
		t.Fatalf("recent session = %+v", recent)
	}
	if len(up.Snapshot.RecentAgentReports) != 1 {
		t.Fatalf("reports = %+v", up.Snapshot.RecentAgentReports)
	}
	report := up.Snapshot.RecentAgentReports[0]
	if report.ID != reportID || report.Sender != "charlie" || report.Recipient != "omega" ||
		strings.Contains(report.Subject, "sk-1234567890abcdef") || strings.Contains(report.Subject, "sensitive body") {
		t.Fatalf("report metadata = %+v", report)
	}
	rendered := renderToString(t, up, false)
	for _, want := range []string{
		"Active sessions: 1", "agent=alpha", "provider/model-a#max",
		"ses_running_alpha", "terminal outcome: succeeded", "commissioned_work_verified=false",
		"Recent agent reports",
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("human view missing %q:\n%s", want, rendered)
		}
	}
	if strings.Contains(rendered, "sk-1234567890abcdef") || strings.Contains(rendered, "sensitive body must not be read") {
		t.Fatalf("human view leaked secret/body:\n%s", rendered)
	}
}

func renderToString(t *testing.T, up Update, jsonOut bool) string {
	t.Helper()
	var b strings.Builder
	if jsonOut {
		if err := RenderJSON(&b, up); err != nil {
			t.Fatal(err)
		}
	} else if err := RenderHuman(&b, up); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

type fakeSource struct {
	ch     chan Change
	closed chan struct{}
	once   sync.Once
}

func newFakeSource() *fakeSource {
	return &fakeSource{ch: make(chan Change, 8), closed: make(chan struct{})}
}

func (f *fakeSource) Wait(ctx context.Context) (Change, error) {
	select {
	case c := <-f.ch:
		return c, nil
	case <-ctx.Done():
		return Change{}, ctx.Err()
	case <-f.closed:
		return Change{}, context.Canceled
	}
}

func (f *fakeSource) Close() error {
	f.once.Do(func() { close(f.closed) })
	return nil
}

type recordingNotifier struct {
	mu     sync.Mutex
	events []Event
	ch     chan Event
}

func newRecordingNotifier() *recordingNotifier {
	return &recordingNotifier{ch: make(chan Event, 16)}
}

func (n *recordingNotifier) Notify(_ context.Context, ev Event) error {
	n.mu.Lock()
	n.events = append(n.events, ev)
	n.mu.Unlock()
	select {
	case n.ch <- ev:
	default:
	}
	return nil
}

func (n *recordingNotifier) snapshot() []Event {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]Event(nil), n.events...)
}

func waitEvent(t *testing.T, ch <-chan Event, kind string) Event {
	t.Helper()
	select {
	case ev := <-ch:
		if ev.Kind != kind {
			t.Fatalf("event kind = %q, want %q (%+v)", ev.Kind, kind, ev)
		}
		return ev
	case <-time.After(2 * time.Second):
		t.Fatalf("timed out waiting for %s event", kind)
		return Event{}
	}
}

func TestMonitorEventsAndDuplicateSuppression(t *testing.T) {
	now := time.Unix(1_800_000_100, 0).UTC()
	f := newMonitorFixture(t, now)
	reqID, attID := f.seedSession("alpha", "ses_launch_baseline", "queued", "claimed", "provider/base", "default", now.Add(-5*time.Second).Unix())
	// The baseline attempt is running by the time the monitor starts.
	if _, err := f.dm.SQLDB().Exec(`UPDATE activation_requests SET state='running' WHERE id=?`, reqID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.dm.SQLDB().Exec(`UPDATE activation_attempts SET state='running' WHERE id=?`, attID); err != nil {
		t.Fatal(err)
	}
	mon, err := New(f.dm, Options{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mon.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	// Existing baseline attempt must not produce a launch notification.
	up, err := mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(up.Events) != 0 {
		t.Fatalf("baseline re-refresh emitted events: %+v", up.Events)
	}

	// New attempt -> launch once; later reconciles stay quiet.
	newReq, newAtt := f.seedSession("charlie", "ses_new_charlie", "running", "running", "provider/new", "max", now.Unix())
	up, err = mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(up.Events) != 1 || up.Events[0].Kind != "launch" || up.Events[0].AttemptID != newAtt ||
		up.Events[0].Key != sessionLaunchKey(newAtt) || up.Events[0].SessionID != "ses_new_charlie" {
		t.Fatalf("launch events = %+v", up.Events)
	}
	for _, want := range []string{"agent=charlie", "model=provider/new#max", "session=ses_new_charlie", "state=running"} {
		if !strings.Contains(up.Events[0].Body, want) {
			t.Fatalf("launch event body missing %q: %q", want, up.Events[0].Body)
		}
	}
	for i := 0; i < 3; i++ {
		up, err = mon.Refresh(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(up.Events) != 0 {
			t.Fatalf("duplicate reconcile %d emitted events: %+v", i, up.Events)
		}
	}

	// Completion -> exactly one completion event, no re-notify on duplicate refresh/events.
	if _, err := f.dm.SQLDB().Exec(`UPDATE activation_attempts SET state='succeeded' WHERE id=?`, newAtt); err != nil {
		t.Fatal(err)
	}
	if _, err := f.dm.SQLDB().Exec(`UPDATE activation_requests SET state='succeeded' WHERE id=?`, newReq); err != nil {
		t.Fatal(err)
	}
	up, err = mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(up.Events) != 1 || up.Events[0].Kind != "completion" || up.Events[0].AttemptID != newAtt ||
		!strings.Contains(up.Events[0].Body, "completion_scope=native_session_outcome_only") ||
		!strings.Contains(up.Events[0].Body, "commissioned_work_verified=false") {
		t.Fatalf("completion events = %+v", up.Events)
	}
	up, err = mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(up.Events) != 0 {
		t.Fatalf("duplicate completion emitted: %+v", up.Events)
	}

	// Failure transition on another attempt.
	failReq, failAtt := f.seedSession("charlie", "ses_fail_charlie", "running", "running", "provider/fail", "default", now.Unix())
	up, err = mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var sawLaunch, sawFailure bool
	for _, ev := range up.Events {
		if ev.Kind == "launch" && ev.AttemptID == failAtt {
			sawLaunch = true
		}
	}
	if !sawLaunch {
		t.Fatalf("new attempt launch events = %+v", up.Events)
	}
	if _, err := f.dm.SQLDB().Exec(`UPDATE activation_attempts SET state='failed' WHERE id=?`, failAtt); err != nil {
		t.Fatal(err)
	}
	if _, err := f.dm.SQLDB().Exec(`UPDATE activation_requests SET state='failed' WHERE id=?`, failReq); err != nil {
		t.Fatal(err)
	}
	up, err = mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, ev := range up.Events {
		if ev.Kind == "failure" && ev.AttemptID == failAtt {
			sawFailure = true
		}
	}
	if !sawFailure {
		t.Fatalf("failure event missing: %+v", up.Events)
	}

	// Incoming agent report -> report event once; omega-sent message excluded.
	reportID := f.seedReport("charlie", "omega", "status report", "secret body 123", now.Unix())
	f.seedReport("omega", "alpha", "omega task", "not a report", now.Unix())
	up, err = mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(up.Events) != 1 || up.Events[0].Kind != "report" || up.Events[0].ReportID != reportID ||
		strings.Contains(up.Events[0].Body, "secret body 123") {
		t.Fatalf("report events = %+v", up.Events)
	}
	up, err = mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(up.Events) != 0 {
		t.Fatalf("duplicate report emitted: %+v", up.Events)
	}
}

func TestMonitorMissedEventRecoveryAndCleanShutdown(t *testing.T) {
	now := time.Unix(1_800_000_200, 0).UTC()
	f := newMonitorFixture(t, now)
	reqID, attID := f.seedSession("alpha", "ses_missed_alpha", "running", "running", "provider/missed", "default", now.Add(-10*time.Second).Unix())

	mon, err := New(f.dm, Options{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	src := newFakeSource()
	notifier := newRecordingNotifier()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out, errOut := &lockedBuffer{}, &lockedBuffer{}
	runDone := make(chan error, 1)
	go func() {
		runDone <- mon.Run(ctx, src, RunOptions{Out: out, ErrOut: errOut, Notify: true, Notifier: notifier})
	}()
	// Wait until startup snapshot has rendered. `waitFor` uses a short bounded
	// wait conditioned on the in-memory buffer, not a fixed sleep.
	waitFor(t, func() bool { return strings.Contains(out.String(), "ses_missed_alpha") })
	if got := notifier.snapshot(); len(got) != 0 {
		t.Fatalf("startup baseline notified existing session: %+v", got)
	}

	// Mutate authoritative state WITHOUT sending a filesystem event: this is
	// what an inotify queue overflow/missed wake produces. Then deliver the
	// missed indication; the full authoritative reconcile must notice.
	if _, err := f.dm.SQLDB().Exec(`UPDATE activation_attempts SET state='failed' WHERE id=?`, attID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.dm.SQLDB().Exec(`UPDATE activation_requests SET state='failed' WHERE id=?`, reqID); err != nil {
		t.Fatal(err)
	}
	src.ch <- Change{Missed: true, Reason: "inotify_queue_overflow"}
	ev := waitEvent(t, notifier.ch, "failure")
	if ev.AttemptID != attID || ev.SessionID != "ses_missed_alpha" {
		t.Fatalf("missed-event notification = %+v", ev)
	}
	waitFor(t, func() bool { return strings.Contains(out.String(), "terminal outcome: failed") })
	// A second spurious missed wake must not duplicate the failure notification.
	src.ch <- Change{Missed: true, Reason: "inotify_queue_overflow"}
	waitFor(t, func() bool { return strings.Contains(out.String(), "terminal outcome: failed") })
	if got := notifier.snapshot(); len(got) != 1 {
		t.Fatalf("duplicate missed-event notifications = %+v", got)
	}

	// Clean shutdown on context cancellation: Run returns nil and closes source.
	cancel()
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("Run returned %v on cancellation", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not exit on context cancellation")
	}
	select {
	case <-src.closed:
	default:
		t.Fatal("Run did not close the event source")
	}
}

func TestMonitorOutputRedactionBoundsAndUnavailable(t *testing.T) {
	now := time.Unix(1_800_000_300, 0).UTC()
	f := newMonitorFixture(t, now)
	f.seedSession("alpha", "ses_output_alpha", "running", "running", "provider/output", "max", now.Add(-2*time.Second).Unix())

	secret := "sk-supersecret1234567890"
	reader := &fakeOutputReader{
		messages: []string{
			"older " + strings.Repeat("x", 5000),
			"printed credential " + secret + " and Bearer abcdefghijklmnop and api_key=anothersecret",
			"working on it",
		},
		withANSI: true,
	}
	mon, err := New(f.dm, Options{
		Now:                   func() time.Time { return now },
		OutputReader:          reader,
		OutputMaxBytes:        512,
		OutputRefreshInterval: 1 * time.Nanosecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	up, err := mon.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out := up.Snapshot.ActiveSessions[0].Output
	if out.Status != "available" || !out.Redacted || !out.Truncated ||
		len(out.Text) > 512 || !utf8.ValidString(out.Text) ||
		strings.Contains(out.Text, secret) || strings.Contains(out.Text, "anothersecret") ||
		strings.Contains(out.Text, "abcdefghijklmnop") || strings.Contains(out.Text, "\x1b[") {
		t.Fatalf("sanitized output = %+v", out)
	}
	if !strings.Contains(out.Text, "working on it") && !strings.Contains(out.Text, "REDACTED") {
		t.Fatalf("output lost all recent content: %q", out.Text)
	}

	// Runtime read failure is reported generically and does not leak the
	// underlying error string (which could contain arbitrary runtime output).
	failNow := now.Add(10 * time.Second)
	f2 := newMonitorFixture(t, failNow)
	f2.seedSession("alpha", "ses_output_fail", "running", "running", "provider/output", "max", failNow.Add(-2*time.Second).Unix())
	monFail, err := New(f2.dm, Options{
		Now:          func() time.Time { return failNow },
		OutputReader: &fakeOutputReader{err: errors.New("sk-leak-from-error-message")},
	})
	if err != nil {
		t.Fatal(err)
	}
	upFail, err := monFail.Refresh(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	failOut := upFail.Snapshot.ActiveSessions[0].Output
	if failOut.Status != "unavailable" || strings.Contains(failOut.Note, "sk-leak-from-error-message") {
		t.Fatalf("failure output did not stay generic: %+v", failOut)
	}
}

type fakeOutputReader struct {
	messages []string
	withANSI bool
	err      error
}

func (f *fakeOutputReader) RecentAssistantMessages(context.Context, string, int) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	msgs := append([]string(nil), f.messages...)
	if f.withANSI {
		for i := range msgs {
			msgs[i] = "\x1b[31m" + msgs[i] + "\x1b[0m"
		}
	}
	return msgs, nil
}

func TestMonitorReadOnlyDoesNotMutateCorrespondenceOrLedger(t *testing.T) {
	now := time.Unix(1_800_000_400, 0).UTC()
	f := newMonitorFixture(t, now)
	reqID, attID := f.seedSession("alpha", "ses_readonly_alpha", "running", "running", "provider/ro", "default", now.Add(-1*time.Minute).Unix())
	reportID := f.seedReport("charlie", "omega", "unread report", "body", now.Add(-20*time.Second).Unix())
	before := monitorStateDigest(t, f.dm)

	mon, err := New(f.dm, Options{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mon.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := mon.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	rendered := renderToString(t, Update{Snapshot: mustSnapshot(t, mon, now)}, false)
	if !strings.Contains(rendered, "ses_readonly_alpha") || !strings.Contains(rendered, reportID) {
		t.Fatalf("snapshot missing fixture rows:\n%s", rendered)
	}
	after := monitorStateDigest(t, f.dm)
	if before != after {
		t.Fatalf("monitor mutated state\nbefore=%s\nafter=%s", before, after)
	}
	var readAt, ackAt interface{}
	if err := f.dm.SQLDB().QueryRow(`SELECT read_at, acknowledged_at FROM pigeonhole_messages WHERE id=?`, reportID).Scan(&readAt, &ackAt); err != nil {
		t.Fatal(err)
	}
	if readAt != nil || ackAt != nil {
		t.Fatalf("monitor consumed message read_at=%v acknowledged_at=%v", readAt, ackAt)
	}
	var attState, reqState string
	if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_attempts WHERE id=?`, attID).Scan(&attState); err != nil {
		t.Fatal(err)
	}
	if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id=?`, reqID).Scan(&reqState); err != nil {
		t.Fatal(err)
	}
	if attState != "running" || reqState != "running" {
		t.Fatalf("monitor changed ledger states %q/%q", reqState, attState)
	}
}

func mustSnapshot(t *testing.T, mon *Monitor, now time.Time) Snapshot {
	t.Helper()
	s, err := mon.Snapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func monitorStateDigest(t *testing.T, dm *core.DatabaseManager) string {
	t.Helper()
	tables := []string{"activation_requests", "activation_attempts", "activation_occupancy",
		"pigeonhole_messages", "session_handoffs", "scheduled_wakes", "tool_invocations", "system_config"}
	var b strings.Builder
	for _, table := range tables {
		rows, err := dm.SQLDB().Query(`SELECT * FROM "` + table + `" ORDER BY 1`)
		if err != nil {
			t.Fatalf("digest query %s: %v", table, err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]interface{}, len(cols))
			ptrs := make([]interface{}, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			raw, _ := json.Marshal(vals)
			fmt.Fprintf(&b, "%s:%s\n", table, raw)
		}
		rows.Close()
	}
	return b.String()
}

type lockedBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatal("condition not met within 2s")
}
