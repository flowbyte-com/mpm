package activationmonitor

import (
	"context"
	"strings"
	"testing"
	"time"
)

// TestMonitorQuestionReportsArePromptMetadataOnlyDedupAndReadOnly verifies
// the unattended question contract's monitor side against existing behavior:
// QUESTION / OPERATOR REQUIRED / BLOCKED reports are ordinary durable agent
// correspondence to omega, so they trigger the metadata-only report event
// once, never expose subject/body/reference, never mark read/acknowledged,
// and never create activation state.
func TestMonitorQuestionReportsArePromptMetadataOnlyDedupAndReadOnly(t *testing.T) {
	now := time.Unix(1_800_001_000, 0).UTC()
	f := newMonitorFixture(t, now)
	f.seedSession("alpha", "ses_question_baseline", "running", "running",
		"provider/question", "default", now.Add(-30*time.Second).Unix())

	mon, err := New(f.dm, Options{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mon.Refresh(context.Background()); err != nil {
		t.Fatalf("baseline refresh: %v", err)
	}

	commissionID := f.seedReport("omega", "bravo", "commission", "commission body",
		now.Add(-20*time.Second).Unix())
	statuses := []string{
		"QUESTION — operator authority required",
		"OPERATOR REQUIRED — approve scoped action",
		"BLOCKED — waits for operator decision",
	}
	reportIDs := make([]string, 0, len(statuses))
	secrets := []string{
		"BODY_SECRET_QUESTION_1", "BODY_SECRET_QUESTION_2", "BODY_SECRET_QUESTION_3",
		"questionbodypassword", "questionrefsecret",
	}
	for i, subject := range statuses {
		id := f.seedReport("bravo", "omega", subject,
			"question evidence options authority resume "+secrets[i]+" password=questionbodypassword",
			now.Add(time.Duration(i+1)*time.Second).Unix())
		if _, err := f.dm.SQLDB().Exec(
			`UPDATE pigeonhole_messages SET reply_to = ?, reference = ? WHERE id = ?`,
			commissionID, "https://example.test/question?signature=questionrefsecret", id,
		); err != nil {
			t.Fatalf("bind question reply/reference: %v", err)
		}
		reportIDs = append(reportIDs, id)
	}

	before := monitorStateDigest(t, f.dm)
	up, err := mon.Refresh(context.Background())
	if err != nil {
		t.Fatalf("refresh questions: %v", err)
	}
	if len(up.Events) != len(statuses) {
		t.Fatalf("question events = %+v, want %d", up.Events, len(statuses))
	}
	saw := map[string]bool{}
	for _, ev := range up.Events {
		if ev.Kind != "report" || ev.Sender != "bravo" || ev.Recipient != "omega" {
			t.Fatalf("question event = %+v", ev)
		}
		title, body := notificationPayload(ev)
		if title != "Agent report from bravo" || body != "from bravo to omega" {
			t.Fatalf("question notification = %q / %q", title, body)
		}
		combined := ev.Title + "\n" + ev.Body + "\n" + title + "\n" + body
		for _, excluded := range append(append(append([]string{}, statuses...), secrets...), reportIDs...) {
			if strings.Contains(combined, excluded) {
				t.Fatalf("question event/notification leaked %q: %+v", excluded, ev)
			}
		}
		saw[ev.ReportID] = true
	}
	for _, id := range reportIDs {
		if !saw[id] {
			t.Fatalf("question report %s missing from events: %+v", id, up.Events)
		}
	}
	// Duplicate reconciles must not emit the same durable report again.
	for i := 0; i < 3; i++ {
		dup, err := mon.Refresh(context.Background())
		if err != nil {
			t.Fatalf("duplicate refresh %d: %v", i, err)
		}
		if len(dup.Events) != 0 {
			t.Fatalf("duplicate question events = %+v", dup.Events)
		}
	}
	after := monitorStateDigest(t, f.dm)
	if before != after {
		t.Fatalf("monitor mutated durable state while observing questions\nbefore=%s\nafter=%s", before, after)
	}
	for _, id := range reportIDs {
		assertQuestionUnreadUnacked(t, f, id)
	}
	var requestCount int
	if err := f.dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM activation_requests`).Scan(&requestCount); err != nil {
		t.Fatal(err)
	}
	if requestCount != 1 {
		t.Fatalf("monitor created activation requests: count=%d", requestCount)
	}
}

// TestMonitorQuestionMissedAndDuplicateEvents exercises the runner path:
// a missed inotify event still reconciles the durable question report once,
// repeated duplicate events are suppressed, and cancellation remains clean.
func TestMonitorQuestionMissedAndDuplicateEvents(t *testing.T) {
	now := time.Unix(1_800_001_100, 0).UTC()
	f := newMonitorFixture(t, now)
	f.seedSession("alpha", "ses_question_missed", "running", "running",
		"provider/question", "default", now.Add(-10*time.Second).Unix())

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
		runDone <- mon.Run(ctx, src, RunOptions{
			Out: out, ErrOut: errOut, Notify: true, Notifier: notifier,
		})
	}()
	waitFor(t, func() bool { return strings.Contains(out.String(), "ses_question_missed") })
	if got := notifier.snapshot(); len(got) != 0 {
		t.Fatalf("baseline notified historical state: %+v", got)
	}

	firstID := f.seedReport("bravo", "omega", "QUESTION — operator authority required",
		"durable question body secret-missed", now.Unix())
	// Simulate an inotify queue overflow/missed wake after the durable write.
	src.ch <- Change{Missed: true, Reason: "inotify_queue_overflow"}
	waitFor(t, func() bool { return len(notifier.snapshot()) == 1 })
	ev := notifier.snapshot()[0]
	if ev.Kind != "report" || ev.ReportID != firstID || ev.Sender != "bravo" || ev.Recipient != "omega" {
		t.Fatalf("missed question notification = %+v", ev)
	}
	if strings.Contains(ev.Title+ev.Body, "QUESTION") || strings.Contains(ev.Title+ev.Body, "secret-missed") {
		t.Fatalf("missed question notification leaked free-form content: %+v", ev)
	}

	// Several duplicate filesystem wake-ups must not repeat the notification.
	src.ch <- Change{Missed: true, Reason: "inotify_queue_overflow"}
	src.ch <- Change{}
	secondID := f.seedReport("bravo", "omega", "BLOCKED — awaiting operator",
		"durable blocked body secret-blocked", now.Unix())
	src.ch <- Change{}
	waitFor(t, func() bool { return len(notifier.snapshot()) == 2 })
	src.ch <- Change{}
	waitFor(t, func() bool {
		events := notifier.snapshot()
		return len(events) == 2 && events[1].ReportID == secondID
	})
	if got := notifier.snapshot(); len(got) != 2 {
		t.Fatalf("duplicate question notifications = %+v", got)
	}
	for _, id := range []string{firstID, secondID} {
		assertQuestionUnreadUnacked(t, f, id)
	}
	var requestCount int
	if err := f.dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM activation_requests`).Scan(&requestCount); err != nil {
		t.Fatal(err)
	}
	if requestCount != 1 {
		t.Fatalf("monitor created activation requests on missed/duplicate events: count=%d", requestCount)
	}

	cancel()
	select {
	case err := <-runDone:
		if err != nil {
			t.Fatalf("Run returned %v on cancellation", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not exit on context cancellation")
	}
}

// TestMonitorCleanQuestionExitIsNotCommissionedCompletion pins the distinction
// between a native clean exit and commissioned completion: a question report
// remains pending metadata, the completion event is explicitly native-only,
// and an omega answer alone creates no activation/resume row.
func TestMonitorCleanQuestionExitIsNotCommissionedCompletion(t *testing.T) {
	now := time.Unix(1_800_001_200, 0).UTC()
	clock := now
	f := newMonitorFixture(t, now)
	commissionID := f.seedReport("omega", "bravo", "commission for bravo", "commission body",
		now.Add(-20*time.Second).Unix())
	reqID, attID := f.seedSession("bravo", "ses_question_exit", "running", "running",
		"provider/question", "default", now.Add(-10*time.Second).Unix())
	if _, err := f.dm.SQLDB().Exec(
		`UPDATE activation_requests SET message_id = ? WHERE id = ?`, commissionID, reqID,
	); err != nil {
		t.Fatal(err)
	}

	mon, err := New(f.dm, Options{Now: func() time.Time { return clock }})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := mon.Refresh(context.Background()); err != nil {
		t.Fatalf("baseline refresh: %v", err)
	}

	questionID := f.seedReport("bravo", "omega", "QUESTION — operator authority required",
		"question evidence options authority resume BODY_SECRET_EXIT", now.Unix())
	if _, err := f.dm.SQLDB().Exec(
		`UPDATE pigeonhole_messages SET reply_to = ? WHERE id = ?`, commissionID, questionID,
	); err != nil {
		t.Fatal(err)
	}
	up, err := mon.Refresh(context.Background())
	if err != nil {
		t.Fatalf("question refresh: %v", err)
	}
	if len(up.Events) != 1 || up.Events[0].Kind != "report" || up.Events[0].ReportID != questionID {
		t.Fatalf("question event = %+v", up.Events)
	}

	// The agent saves durable state and exits cleanly while the question is
	// still unanswered. Native exit marks the attempt succeeded, which the
	// monitor must report only as a native outcome.
	clock = now.Add(time.Second)
	if _, err := f.dm.SQLDB().Exec(`UPDATE activation_attempts SET state='succeeded' WHERE id=?`, attID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.dm.SQLDB().Exec(`UPDATE activation_requests SET state='succeeded' WHERE id=?`, reqID); err != nil {
		t.Fatal(err)
	}
	up, err = mon.Refresh(context.Background())
	if err != nil {
		t.Fatalf("exit refresh: %v", err)
	}
	if len(up.Events) != 1 || up.Events[0].Kind != "completion" {
		t.Fatalf("clean question exit events = %+v", up.Events)
	}
	ev := up.Events[0]
	if !strings.Contains(ev.Body, "completion_scope="+CompletionScopeNativeOnly) ||
		!strings.Contains(ev.Body, "commissioned_work_verified=false") {
		t.Fatalf("clean exit event blurred completion boundary: %+v", ev)
	}
	title, body := notificationPayload(ev)
	if title != "MPM agent completed: bravo" ||
		!strings.Contains(body, "completion_scope="+CompletionScopeNativeOnly) ||
		!strings.Contains(body, "commissioned_work_verified=false") {
		t.Fatalf("clean exit notification = %q / %q", title, body)
	}

	// Omega's durable answer is correspondence only: it is not an incoming
	// agent report and it does not auto-create an activation/resume row.
	answerID := f.seedReport("omega", "bravo", "ANSWER — approved within authority",
		"answer body does not activate", now.Add(2*time.Second).Unix())
	if _, err := f.dm.SQLDB().Exec(
		`UPDATE pigeonhole_messages SET reply_to = ? WHERE id = ?`, questionID, answerID,
	); err != nil {
		t.Fatal(err)
	}
	up, err = mon.Refresh(context.Background())
	if err != nil {
		t.Fatalf("answer refresh: %v", err)
	}
	if len(up.Events) != 0 {
		t.Fatalf("omega answer produced incoming report/activation event: %+v", up.Events)
	}
	assertQuestionUnreadUnacked(t, f, questionID)
	var reqCount, attCount int
	if err := f.dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM activation_requests`).Scan(&reqCount); err != nil {
		t.Fatal(err)
	}
	if err := f.dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM activation_attempts`).Scan(&attCount); err != nil {
		t.Fatal(err)
	}
	if reqCount != 1 || attCount != 1 {
		t.Fatalf("answer auto-created activation rows: requests=%d attempts=%d", reqCount, attCount)
	}
}

func assertQuestionUnreadUnacked(t *testing.T, f *monitorFixture, id string) {
	t.Helper()
	var readAt, ackAt interface{}
	if err := f.dm.SQLDB().QueryRow(
		`SELECT read_at, acknowledged_at FROM pigeonhole_messages WHERE id = ?`, id,
	).Scan(&readAt, &ackAt); err != nil {
		t.Fatalf("read disposition for %s: %v", id, err)
	}
	if readAt != nil || ackAt != nil {
		t.Fatalf("question %s was marked read_at=%v acknowledged_at=%v", id, readAt, ackAt)
	}
}
