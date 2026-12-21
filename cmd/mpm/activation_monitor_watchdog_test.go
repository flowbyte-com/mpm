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

	"github.com/flowbyte-com/mpm/internal/testenv"
	_ "github.com/mattn/go-sqlite3"
)

func watchdogCLIFakeNotify(t *testing.T) (string, string, string) {
	t.Helper()
	fakePath := t.TempDir()
	notifyLog := filepath.Join(t.TempDir(), "notify.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"$MPM_TEST_NOTIFY_LOG\"\nprintf '%s\\n' '---' >> \"$MPM_TEST_NOTIFY_LOG\"\n"
	if err := os.WriteFile(filepath.Join(fakePath, "notify-send"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return fakePath, notifyLog, script
}

func watchdogCLINotifyEnv(t *testing.T, ws, pathValue string, extras ...string) []string {
	t.Helper()
	base := testenv.WithExtra(t, "MPM_WORKSPACE="+ws, "MPM_SCHEDULER_DISABLED=1", "MPM_LOG=error")
	return append(base, monitorEnvExtras(pathValue, extras...)...)
}

func watchdogCLIFakeOpencode(t *testing.T, sessionID string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-opencode")
	payload := fmt.Sprintf(`{"data":{"id":"%s","outcome":"","time":{"created":100,"updated":100}}}`, sessionID)
	script := "#!/bin/sh\ncase \"$*\" in\n" +
		"*\"session.message.list\"*) printf '%s\\n' '{\"data\":[]}'; exit 0;;\n" +
		"*\"session.get\"*) printf '%s\\n' '" + payload + "'; exit 0;;\n" +
		"esac\nexit 2\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func watchdogCLISeedCommission(t *testing.T, db *sql.DB, reqID string, createdAt int64) string {
	t.Helper()
	var messageID, target, requester, projectID string
	if err := db.QueryRow(
		`SELECT message_id, target, requester, project_id FROM activation_requests WHERE id = ?`, reqID,
	).Scan(&messageID, &target, &requester, &projectID); err != nil {
		t.Fatalf("load request commission: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO pigeonhole_messages
		 (id, project_id, sender, recipient, subject, body, idempotency_key, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		messageID, projectID, requester, target,
		"CLI_COMMISSION_SUBJECT_SECRET", "CLI_COMMISSION_BODY_SECRET",
		"wd-cli-commission-"+messageID, createdAt,
	); err != nil {
		t.Fatalf("seed CLI commission: %v", err)
	}
	return messageID
}

func watchdogCLISeedReply(t *testing.T, db *sql.DB, projectID, sender, recipient, replyTo string, createdAt int64) string {
	t.Helper()
	n := monitorSeedSeq.Add(1)
	id := fmt.Sprintf("msg-%016x", n+700000)
	key := fmt.Sprintf("wd-cli-reply-%d", n)
	if _, err := db.Exec(
		`INSERT INTO pigeonhole_messages
		 (id, project_id, sender, recipient, subject, body, reply_to, idempotency_key, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, projectID, sender, recipient,
		"CLI_REPLY_SUBJECT_SECRET", "CLI_REPLY_BODY_SECRET", replyTo, key, createdAt,
	); err != nil {
		t.Fatalf("seed CLI reply: %v", err)
	}
	return id
}

func TestActivationMonitorWatchdogIdleDeadlinesWithoutWritesAndCleanShutdown(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := orientWorkspace(t, monitorTestProject)
	db := monitorOpenDB(t, ws)
	// Seed the active attempt with a start one second ahead so even a slow
	// test startup cannot already cross the 1s long-run threshold at baseline.
	_, attID := monitorSeedAttempt(t, db, monitorTestProject, "alpha", "running", "running",
		"ses_wd_cli_idle", "provider/idle", "default", time.Now().Unix()+1)
	_ = attID
	opencode := watchdogCLIFakeOpencode(t, "ses_wd_cli_idle")
	fakePath, notifyLog, _ := watchdogCLIFakeNotify(t)
	env := watchdogCLINotifyEnv(t, ws, fakePath+":/usr/bin:/bin:/usr/local/go/bin",
		"MPM_OPENCODE_BIN="+opencode, "MPM_TEST_NOTIFY_LOG="+notifyLog)
	before := monitorDBDigest(t, ws)
	p := monitorStartLive(t, env, "activation", "monitor", "--notify", "--json",
		"--long-run", "1s", "--inactivity", "1s", "--reply-grace", "1s")
	monitorWaitFor(t, "watchdog baseline snapshot", 5*time.Second, func() bool {
		return monitorFindJSONLine(p.lines.text(), `"baseline":true`) != ""
	})
	if got := monitorReadFile(notifyLog); strings.Contains(got, "MPM agent") {
		t.Fatalf("baseline notified historical state:\n%s", got)
	}
	// No database writes occur from here; inotify is silent and the deadline
	// timers must fire the long-run and observed-inactivity alerts.
	monitorWaitFor(t, "idle deadline long-run notification", 6*time.Second, func() bool {
		log := monitorReadFile(notifyLog)
		return strings.Contains(log, "MPM agent long run: alpha") &&
			strings.Contains(log, "elapsed=") && strings.Contains(log, "threshold=1s")
	})
	monitorWaitFor(t, "idle deadline inactivity notification", 6*time.Second, func() bool {
		log := monitorReadFile(notifyLog)
		return strings.Contains(log, "MPM agent inactivity: alpha") &&
			strings.Contains(log, "telemetry=available") &&
			strings.Contains(log, "observed_inactivity=true") &&
			strings.Contains(log, "confirmed_hang=false")
	})
	monitorWaitFor(t, "idle deadline JSON events", 4*time.Second, func() bool {
		view := p.lines.text()
		return strings.Contains(view, `"kind":"long_run"`) && strings.Contains(view, `"kind":"inactivity"`)
	})
	if err := p.stop(t, syscall.SIGTERM); err != nil {
		t.Fatalf("clean SIGTERM after idle deadlines: %v\nstderr=%s", err, p.stderr.String())
	}
	log := monitorReadFile(notifyLog)
	if strings.Count(log, "MPM agent long run: alpha") != 1 ||
		strings.Count(log, "MPM agent inactivity: alpha") != 1 {
		t.Fatalf("duplicate or missing idle deadline notifications:\n%s", log)
	}
	if after := monitorDBDigest(t, ws); before != after {
		t.Fatalf("idle deadline watchdog mutated database state\nbefore=%s\nafter=%s", before, after)
	}
	if strings.Contains(p.stderr.String(), "panic") {
		t.Fatalf("monitor stderr panic: %s", p.stderr.String())
	}
}

func TestActivationMonitorWatchdogUnknownTelemetryCLI(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := orientWorkspace(t, monitorTestProject)
	db := monitorOpenDB(t, ws)
	monitorSeedAttempt(t, db, monitorTestProject, "alpha", "running", "running",
		"ses_wd_cli_unknown", "provider/unknown", "default", time.Now().Unix()-5)
	fakePath, notifyLog, _ := watchdogCLIFakeNotify(t)
	env := watchdogCLINotifyEnv(t, ws, fakePath+":/usr/bin:/bin:/usr/local/go/bin",
		"MPM_TEST_NOTIFY_LOG="+notifyLog)
	p := monitorStartLive(t, env, "activation", "monitor", "--notify", "--json",
		"--long-run", "1h", "--inactivity", "300ms", "--reply-grace", "1h")
	monitorWaitFor(t, "unknown telemetry baseline", 5*time.Second, func() bool {
		return monitorFindJSONLine(p.lines.text(), `"activity_status":"telemetry_unavailable"`) != ""
	})
	monitorWaitFor(t, "unknown telemetry deadline notification", 5*time.Second, func() bool {
		log := monitorReadFile(notifyLog)
		return strings.Contains(log, "MPM agent activity unknown: alpha") &&
			strings.Contains(log, "telemetry=unavailable") &&
			strings.Contains(log, "observed_inactivity=false")
	})
	monitorWaitFor(t, "unknown telemetry JSON event", 4*time.Second, func() bool {
		return strings.Contains(p.lines.text(), `"kind":"activity_unknown"`)
	})
	if err := p.stop(t, syscall.SIGTERM); err != nil {
		t.Fatalf("clean SIGTERM after unknown telemetry: %v\nstderr=%s", err, p.stderr.String())
	}
	log := monitorReadFile(notifyLog)
	if strings.Contains(log, "MPM agent inactivity: alpha") {
		t.Fatalf("unavailable telemetry falsely reported observed inactivity:\n%s", log)
	}
	if strings.Count(log, "MPM agent activity unknown: alpha") != 1 {
		t.Fatalf("activity_unknown notification count != 1:\n%s", log)
	}
}

func TestActivationMonitorWatchdogMissingReplyCLI(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := orientWorkspace(t, monitorTestProject)
	db := monitorOpenDB(t, ws)
	reqID, attID := monitorSeedAttempt(t, db, monitorTestProject, "charlie", "running", "running",
		"ses_wd_cli_reply", "provider/reply", "default", time.Now().Unix()-5)
	commission := watchdogCLISeedCommission(t, db, reqID, time.Now().Unix()-4)
	fakePath, notifyLog, _ := watchdogCLIFakeNotify(t)
	env := watchdogCLINotifyEnv(t, ws, fakePath+":/usr/bin:/bin:/usr/local/go/bin",
		"MPM_TEST_NOTIFY_LOG="+notifyLog)
	p := monitorStartLive(t, env, "activation", "monitor", "--notify", "--json",
		"--long-run", "1h", "--inactivity", "1h", "--reply-grace", "300ms")
	monitorWaitFor(t, "reply watchdog baseline", 5*time.Second, func() bool {
		return monitorFindJSONLine(p.lines.text(), `"baseline":true`) != ""
	})
	if got := monitorReadFile(notifyLog); strings.Contains(got, "MPM agent") {
		t.Fatalf("baseline notified historical state:\n%s", got)
	}
	if _, err := db.Exec(`UPDATE activation_attempts SET state='succeeded' WHERE id=?`, attID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE activation_requests SET state='succeeded' WHERE id=?`, reqID); err != nil {
		t.Fatal(err)
	}
	monitorWaitFor(t, "completion notification", 4*time.Second, func() bool {
		return strings.Contains(monitorReadFile(notifyLog), "MPM agent completed: charlie")
	})
	monitorWaitFor(t, "missing reply notification after grace", 4*time.Second, func() bool {
		log := monitorReadFile(notifyLog)
		return strings.Contains(log, "MPM agent reply missing: charlie") &&
			strings.Contains(log, "commission="+commission) &&
			strings.Contains(log, "matching_reply=absent")
	})
	log := monitorReadFile(notifyLog)
	if strings.Contains(log, "CLI_COMMISSION_SUBJECT_SECRET") ||
		strings.Contains(log, "CLI_COMMISSION_BODY_SECRET") {
		t.Fatalf("missing reply notification leaked commission subject/body:\n%s", log)
	}
	var readAt, ackAt interface{}
	if err := db.QueryRow(`SELECT read_at, acknowledged_at FROM pigeonhole_messages WHERE id=?`, commission).Scan(&readAt, &ackAt); err != nil {
		t.Fatal(err)
	}
	if readAt != nil || ackAt != nil {
		t.Fatalf("monitor consumed commission message read_at=%v acknowledged_at=%v", readAt, ackAt)
	}
	// Late matching reply resolves the status without a duplicate alert and
	// without claiming commissioned work verified.
	watchdogCLISeedReply(t, db, monitorTestProject, "charlie", "omega", commission, time.Now().Unix())
	monitorWaitFor(t, "late reply resolved JSON", 4*time.Second, func() bool {
		return strings.Contains(p.lines.text(), `"reply_status":"reply_received"`)
	})
	if err := p.stop(t, syscall.SIGTERM); err != nil {
		t.Fatalf("clean SIGTERM after missing reply: %v\nstderr=%s", err, p.stderr.String())
	}
	log = monitorReadFile(notifyLog)
	if strings.Count(log, "MPM agent reply missing: charlie") != 1 {
		t.Fatalf("missing reply notification count != 1:\n%s", log)
	}
	if !strings.Contains(log, "MPM agent completed: charlie") {
		t.Fatalf("completion notification missing:\n%s", log)
	}
	if strings.Contains(log, "commissioned_work_verified=true") {
		t.Fatalf("reply receipt falsely verified commissioned work:\n%s", log)
	}
}

func TestActivationMonitorWatchdogMissingEvidenceCLI(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := orientWorkspace(t, monitorTestProject)
	db := monitorOpenDB(t, ws)
	reqID, attID := monitorSeedAttempt(t, db, monitorTestProject, "alpha", "running", "running",
		"ses_wd_cli_evidence", "provider/evidence", "default", time.Now().Unix()-5)
	// Deliberately omit the commission pigeonhole row until after grace.
	fakePath, notifyLog, _ := watchdogCLIFakeNotify(t)
	env := watchdogCLINotifyEnv(t, ws, fakePath+":/usr/bin:/bin:/usr/local/go/bin",
		"MPM_TEST_NOTIFY_LOG="+notifyLog)
	p := monitorStartLive(t, env, "activation", "monitor", "--notify", "--json",
		"--long-run", "1h", "--inactivity", "1h", "--reply-grace", "200ms")
	monitorWaitFor(t, "missing evidence baseline", 5*time.Second, func() bool {
		return monitorFindJSONLine(p.lines.text(), `"baseline":true`) != ""
	})
	if _, err := db.Exec(`UPDATE activation_attempts SET state='succeeded' WHERE id=?`, attID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE activation_requests SET state='succeeded' WHERE id=?`, reqID); err != nil {
		t.Fatal(err)
	}
	monitorWaitFor(t, "missing evidence JSON status", 4*time.Second, func() bool {
		return strings.Contains(p.lines.text(), `"reply_status":"evidence_unavailable"`) &&
			strings.Contains(p.lines.text(), `"reply_evidence":"commission_message_unavailable"`)
	})
	// Wait past grace while evidence is unavailable: no missing_reply claim.
	time.Sleep(350 * time.Millisecond)
	if log := monitorReadFile(notifyLog); strings.Contains(log, "MPM agent reply missing") {
		t.Fatalf("missing evidence still claimed missing reply:\n%s", log)
	}
	commission := watchdogCLISeedCommission(t, db, reqID, time.Now().Unix())
	monitorWaitFor(t, "missing reply after evidence restored", 4*time.Second, func() bool {
		log := monitorReadFile(notifyLog)
		return strings.Contains(log, "MPM agent reply missing: alpha") &&
			strings.Contains(log, "commission="+commission)
	})
	if err := p.stop(t, syscall.SIGTERM); err != nil {
		t.Fatalf("clean SIGTERM after evidence restore: %v\nstderr=%s", err, p.stderr.String())
	}
}

func TestActivationMonitorWatchdogTerminalFailureClassificationCLI(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := orientWorkspace(t, monitorTestProject)
	db := monitorOpenDB(t, ws)
	reqID, attID := monitorSeedAttempt(t, db, monitorTestProject, "alpha", "running", "running",
		"ses_wd_cli_failed", "provider/failed", "default", time.Now().Unix()-2*3600)
	fakePath, notifyLog, _ := watchdogCLIFakeNotify(t)
	env := watchdogCLINotifyEnv(t, ws, fakePath+":/usr/bin:/bin:/usr/local/go/bin",
		"MPM_TEST_NOTIFY_LOG="+notifyLog)
	p := monitorStartLive(t, env, "activation", "monitor", "--notify", "--json",
		"--long-run", "1h", "--inactivity", "1h", "--reply-grace", "1h")
	monitorWaitFor(t, "failure classification baseline", 5*time.Second, func() bool {
		return monitorFindJSONLine(p.lines.text(), `"baseline":true`) != ""
	})
	if _, err := db.Exec(`UPDATE activation_attempts SET state='failed' WHERE id=?`, attID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE activation_requests SET state='failed' WHERE id=?`, reqID); err != nil {
		t.Fatal(err)
	}
	monitorWaitFor(t, "classified failure notification", 4*time.Second, func() bool {
		log := monitorReadFile(notifyLog)
		return strings.Contains(log, "MPM agent failed: alpha") &&
			strings.Contains(log, "terminal_class=generic_failure") &&
			strings.Contains(log, "timeout_status=unavailable") &&
			strings.Contains(log, "timeout_evidence=producer_does_not_record_timeout_evidence")
	})
	monitorWaitFor(t, "classified failure JSON", 4*time.Second, func() bool {
		line := monitorFindJSONLine(p.lines.text(), `"terminal_class":"generic_failure"`)
		return line != "" && strings.Contains(line, `"timeout_status":"unavailable"`) &&
			strings.Contains(line, `"timeout_evidence":"producer_does_not_record_timeout_evidence"`)
	})
	if err := p.stop(t, syscall.SIGTERM); err != nil {
		t.Fatalf("clean SIGTERM after failure classification: %v\nstderr=%s", err, p.stderr.String())
	}
	if log := monitorReadFile(notifyLog); strings.Contains(log, "timed out") || strings.Contains(log, "confirmed_timeout") {
		t.Fatalf("failed state without explicit evidence was called timeout:\n%s", log)
	}
}

func TestActivationMonitorWatchdogFlagValidationAndHelp(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := orientWorkspace(t, monitorTestProject)
	env := watchdogCLINotifyEnv(t, ws, "/usr/bin:/bin:/usr/local/go/bin")
	for _, args := range [][]string{
		{"activation", "monitor", "--once", "--long-run", "nope"},
		{"activation", "monitor", "--once", "--inactivity", "0s"},
		{"activation", "monitor", "--once", "--reply-grace=-1m"},
		{"activation", "monitor", "--once", "--long-run"},
	} {
		out, errOut, code := orientRun(t, ws, env, args...)
		if code == 0 {
			t.Fatalf("%v unexpectedly succeeded: %s", args, out)
		}
		if !strings.Contains(errOut, "positive duration") && !strings.Contains(errOut, "requires a value") {
			t.Fatalf("%v unclear error: %s", args, errOut)
		}
	}
	helpOut, helpErr, code := orientRun(t, ws, nil, "activation", "--help")
	if code != 0 {
		t.Fatalf("activation --help rc=%d err=%s", code, helpErr)
	}
	for _, want := range []string{"--long-run", "--inactivity", "--reply-grace", "confirmed_timeout"} {
		if !strings.Contains(helpOut, want) {
			t.Errorf("activation help missing %q", want)
		}
	}
}
