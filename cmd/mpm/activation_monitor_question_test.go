package main

import (
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// monitorSeedQuestion inserts one durable agent correspondence row with
// explicit reply/reference metadata in a single write so the live monitor
// sees the complete report when it reconciles the resulting inotify event.
func monitorSeedQuestion(t *testing.T, db *sql.DB, project, sender, recipient, subject, body, replyTo, reference string, createdAt int64) string {
	t.Helper()
	n := monitorSeedSeq.Add(1)
	id := fmt.Sprintf("msg-%016x", n+0x700000)
	key := fmt.Sprintf("monitor-question-key-%d", n)
	var replyArg, refArg interface{}
	if replyTo != "" {
		replyArg = replyTo
	}
	if reference != "" {
		refArg = reference
	}
	if _, err := db.Exec(
		`INSERT INTO pigeonhole_messages
		 (id, project_id, sender, recipient, subject, body, reference, reply_to, idempotency_key, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, project, sender, recipient, subject, body, refArg, replyArg, key, createdAt,
	); err != nil {
		t.Fatalf("seed question report: %v", err)
	}
	return id
}

func monitorNotificationBlocks(log string) []string {
	parts := strings.Split(log, "---\n")
	// Ignore the trailing partial segment: a notification is only ready once
	// the fake notifier has written its terminator after all argv lines.
	parts = parts[:len(parts)-1]
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		if strings.TrimSpace(part) != "" {
			out = append(out, part)
		}
	}
	return out
}

func monitorNotificationCount(log, needle string) int {
	count := 0
	for _, block := range monitorNotificationBlocks(log) {
		if strings.Contains(block, needle) {
			count++
		}
	}
	return count
}

func monitorNotificationBlock(t *testing.T, log, needle string) string {
	t.Helper()
	for _, block := range monitorNotificationBlocks(log) {
		if strings.Contains(block, needle) {
			return block
		}
	}
	t.Fatalf("missing notification %q in log:\n%s", needle, log)
	return ""
}

func monitorAssertQuestionPending(t *testing.T, db *sql.DB, id string) {
	t.Helper()
	var readAt, ackAt interface{}
	if err := db.QueryRow(`SELECT read_at, acknowledged_at FROM pigeonhole_messages WHERE id = ?`, id).Scan(&readAt, &ackAt); err != nil {
		t.Fatalf("question disposition %s: %v", id, err)
	}
	if readAt != nil || ackAt != nil {
		t.Fatalf("question %s was consumed: read_at=%v acknowledged_at=%v", id, readAt, ackAt)
	}
}

func monitorAssertActivationCounts(t *testing.T, db *sql.DB, requests, attempts int) {
	t.Helper()
	var gotReq, gotAtt int
	if err := db.QueryRow(`SELECT COUNT(*) FROM activation_requests`).Scan(&gotReq); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(`SELECT COUNT(*) FROM activation_attempts`).Scan(&gotAtt); err != nil {
		t.Fatal(err)
	}
	if gotReq != requests || gotAtt != attempts {
		t.Fatalf("activation rows requests=%d attempts=%d, want %d/%d", gotReq, gotAtt, requests, attempts)
	}
}

// TestActivationMonitorPromptQuestionFixtureNotificationAndResumeBoundary is
// the isolated live fixture for issue #338 F7: a QUESTION durable report
// reply to the exact commission triggers an immediate metadata-only desktop
// notification (inotify, not polling), duplicate filesystem writes do not
// duplicate it, it never consumes or leaks mailbox content, a clean native
// exit remains native-only rather than commissioned completion, and an omega
// answer alone does not activate/resume anything.
func TestActivationMonitorPromptQuestionFixtureNotificationAndResumeBoundary(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := orientWorkspace(t, monitorTestProject)
	db := monitorOpenDB(t, ws)
	now := time.Now().Unix()

	commissionID := monitorSeedReport(t, db, monitorTestProject, "omega", "bravo",
		"commission for bravo", "commission body", now-20)
	reqID, attID := monitorSeedAttempt(t, db, monitorTestProject, "bravo", "running", "running",
		"ses_question_fixture", "provider/question", "default", now-15)
	if _, err := db.Exec(`UPDATE activation_requests SET message_id = ? WHERE id = ?`, commissionID, reqID); err != nil {
		t.Fatal(err)
	}

	fakePath := t.TempDir()
	notifyLog := filepath.Join(t.TempDir(), "notify.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"$MPM_TEST_NOTIFY_LOG\"\nprintf '%s\\n' '---' >> \"$MPM_TEST_NOTIFY_LOG\"\n"
	if err := os.WriteFile(filepath.Join(fakePath, "notify-send"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	env := monitorOrientEnv(t, ws, fakePath+":/usr/bin:/bin:/usr/local/go/bin", "MPM_TEST_NOTIFY_LOG="+notifyLog)
	p := monitorStartLive(t, env, "activation", "monitor", "--notify", "--json")
	monitorWaitFor(t, "baseline snapshot", 5*time.Second, func() bool {
		view := p.lines.text()
		return strings.Contains(view, "ses_question_fixture") &&
			monitorFindJSONLine(view, `"baseline":true`) != ""
	})
	if log := monitorReadFile(notifyLog); strings.Contains(log, "Agent report") ||
		strings.Contains(log, "MPM agent") || strings.Contains(log, "ses_question_fixture") {
		t.Fatalf("startup notified historical state:\n%s", log)
	}

	// Agent sends a durable QUESTION report replying to the exact commission.
	subject := "QUESTION — operator authority required"
	body := "question evidence options authority resume BODY_SECRET_QUESTION password=questionbodysecret"
	questionID := monitorSeedQuestion(t, db, monitorTestProject, "bravo", "omega",
		subject, body, commissionID,
		"https://example.test/question?signature=questionrefsecret", time.Now().Unix())
	askAt := time.Now()
	monitorWaitFor(t, "prompt question notification", 4*time.Second, func() bool {
		return monitorNotificationCount(monitorReadFile(notifyLog), "Agent report from bravo") == 1
	})
	if elapsed := time.Since(askAt); elapsed > 3*time.Second {
		t.Fatalf("question notification took %s (want immediate inotify)", elapsed)
	}
	questionBlock := monitorNotificationBlock(t, monitorReadFile(notifyLog), "Agent report from bravo")
	if !strings.Contains(questionBlock, "from bravo to omega") {
		t.Fatalf("question notification missing structured metadata:\n%s", questionBlock)
	}
	for _, leaked := range []string{
		subject, "QUESTION", "BODY_SECRET_QUESTION", "questionbodysecret",
		"questionrefsecret", questionID, "commission for bravo",
	} {
		if strings.Contains(questionBlock, leaked) {
			t.Fatalf("question notification leaked %q:\n%s", leaked, questionBlock)
		}
	}
	monitorAssertQuestionPending(t, db, questionID)
	monitorAssertActivationCounts(t, db, 1, 1)

	// Duplicate filesystem writes that change no authoritative report state
	// must not repeat the notification; a distinct report acts as an ordered
	// barrier proving the duplicates were reconciled.
	for i := 0; i < 4; i++ {
		if _, err := db.Exec(`UPDATE activation_requests SET reason = ? WHERE id = ?`,
			fmt.Sprintf("duplicate-monitor-event-%d", i), reqID); err != nil {
			t.Fatal(err)
		}
	}
	monitorSeedReport(t, db, monitorTestProject, "delta", "omega",
		"status from delta", "delta body", time.Now().Unix())
	monitorWaitFor(t, "barrier report notification", 4*time.Second, func() bool {
		return monitorNotificationCount(monitorReadFile(notifyLog), "Agent report from delta") == 1
	})
	if count := monitorNotificationCount(monitorReadFile(notifyLog), "Agent report from bravo"); count != 1 {
		t.Fatalf("duplicate filesystem events repeated question notification %d times:\n%s", count, monitorReadFile(notifyLog))
	}
	monitorAssertQuestionPending(t, db, questionID)

	// The agent exits cleanly while the question is unanswered. The native
	// exit is notified only as a native outcome, explicitly not commissioned
	// completion.
	if _, err := db.Exec(`UPDATE activation_attempts SET state = 'succeeded' WHERE id = ?`, attID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE activation_requests SET state = 'succeeded' WHERE id = ?`, reqID); err != nil {
		t.Fatal(err)
	}
	monitorWaitFor(t, "clean-exit native completion notification", 4*time.Second, func() bool {
		return monitorNotificationCount(monitorReadFile(notifyLog), "MPM agent completed: bravo") == 1
	})
	completionBlock := monitorNotificationBlock(t, monitorReadFile(notifyLog), "MPM agent completed: bravo")
	for _, want := range []string{
		"completion_scope=native_session_outcome_only",
		"commissioned_work_verified=false",
	} {
		if !strings.Contains(completionBlock, want) {
			t.Fatalf("clean-exit completion notification missing %q:\n%s", want, completionBlock)
		}
	}
	monitorAssertQuestionPending(t, db, questionID)
	monitorAssertActivationCounts(t, db, 1, 1)

	// Omega's durable answer (reply to the question) is correspondence only:
	// the monitor does not treat it as an incoming agent report, does not
	// acknowledge the question, and does not create/resume an activation.
	answerID := monitorSeedQuestion(t, db, monitorTestProject, "omega", "bravo",
		"ANSWER — approved within existing authority", "answer body does not activate",
		questionID, "", time.Now().Unix())
	monitorSeedReport(t, db, monitorTestProject, "delta", "omega",
		"second status from delta", "delta body 2", time.Now().Unix())
	monitorWaitFor(t, "answer barrier report notification", 4*time.Second, func() bool {
		return monitorNotificationCount(monitorReadFile(notifyLog), "Agent report from delta") == 2
	})
	log := monitorReadFile(notifyLog)
	if strings.Contains(log, "ANSWER —") || strings.Contains(log, "answer body does not activate") {
		t.Fatalf("omega answer reached agent-report notifications:\n%s", log)
	}
	if strings.Contains(log, answerID) {
		t.Fatalf("notification leaked omega answer id:\n%s", log)
	}
	monitorAssertQuestionPending(t, db, questionID)
	monitorAssertActivationCounts(t, db, 1, 1)

	if err := p.stop(t, syscall.SIGTERM); err != nil {
		t.Fatalf("clean SIGTERM: %v\nstderr=%s", err, p.stderr.String())
	}
}
