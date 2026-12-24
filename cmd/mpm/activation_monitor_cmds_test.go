package main

import (
	"bufio"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/flowbyte-com/mpm/internal/testenv"
	_ "github.com/mattn/go-sqlite3"
)

const monitorTestProject = "cpj-3232323232323232"

var monitorSeedSeq atomic.Int64

func monitorOpenDB(t *testing.T, ws string) *sql.DB {
	t.Helper()
	path := filepath.Join(ws, "src", "db", "mpm.db")
	db, err := sql.Open("sqlite3", path+"?_busy_timeout=5000&_foreign_keys=on")
	if err != nil {
		t.Fatalf("open monitor fixture db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func monitorSeedAttempt(t *testing.T, db *sql.DB, project, agent, reqState, attState, session, model, variant string, createdAt int64) (string, string) {
	t.Helper()
	n := monitorSeedSeq.Add(1)
	reqID := fmt.Sprintf("req-%016x", n)
	attID := fmt.Sprintf("att-%016x", n)
	msgID := fmt.Sprintf("msg-%016x", n+0x500000)
	key := fmt.Sprintf("monitor-cli-key-%d", n)
	if _, err := db.Exec(
		`INSERT INTO activation_requests
		 (id, project_id, requester, target, message_id, reason, idempotency_key,
		  state, epoch, created_at, selected_model, selected_variant, effective_model, effective_variant)
		 VALUES (?, ?, 'omega', ?, ?, 'monitor cli fixture', ?, ?, 1, ?, ?, ?, ?, ?)`,
		reqID, project, agent, msgID, key, reqState, createdAt, model, variant, model, variant,
	); err != nil {
		t.Fatalf("seed request: %v", err)
	}
	if _, err := db.Exec(
		`INSERT INTO activation_attempts
		 (id, request_id, attempt, claim_epoch, owner, native_session_id, state, created_at,
		  selected_model, selected_variant, effective_model, effective_variant)
		 VALUES (?, ?, 1, 1, 'mpm-scheduler', ?, ?, ?, ?, ?, ?, ?)`,
		attID, reqID, session, attState, createdAt, model, variant, model, variant,
	); err != nil {
		t.Fatalf("seed attempt: %v", err)
	}
	return reqID, attID
}

func monitorSeedReport(t *testing.T, db *sql.DB, project, sender, recipient, subject, body string, createdAt int64) string {
	t.Helper()
	n := monitorSeedSeq.Add(1)
	id := fmt.Sprintf("msg-%016x", n+0x600000)
	key := fmt.Sprintf("monitor-report-key-%d", n)
	if _, err := db.Exec(
		`INSERT INTO pigeonhole_messages
		 (id, project_id, sender, recipient, subject, body, idempotency_key, created_at)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		id, project, sender, recipient, subject, body, key, createdAt,
	); err != nil {
		t.Fatalf("seed report: %v", err)
	}
	return id
}

func monitorDBDigest(t *testing.T, ws string) string {
	t.Helper()
	path := filepath.Join(ws, "src", "db", "mpm.db")
	db, err := sql.Open("sqlite3", "file:"+path+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tables := []string{"activation_requests", "activation_attempts", "activation_occupancy",
		"pigeonhole_messages", "session_handoffs", "scheduled_wakes", "tool_invocations", "system_config"}
	h := sha256.New()
	for _, table := range tables {
		rows, err := db.Query(`SELECT * FROM "` + table + `" ORDER BY 1`)
		if err != nil {
			t.Fatalf("digest %s: %v", table, err)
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
			h.Write([]byte(table + ":" + string(raw) + "\n"))
		}
		rows.Close()
	}
	return hex.EncodeToString(h.Sum(nil))
}

func monitorWriteFakeOpencode(t *testing.T, payload string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fake-opencode")
	script := "#!/bin/sh\ncase \"$*\" in\n*\"session.message.list\"*)\ncat <<'EOF'\n" +
		payload + "\nEOF\n    exit 0;;\nesac\nexit 2\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func monitorEnvExtras(pathValue string, extras ...string) []string {
	out := []string{
		"PATH=" + pathValue,
		"MPM_OPENCODE_BIN=/nonexistent-opencode-binary-for-tests",
	}
	return append(out, extras...)
}

func monitorOrientEnv(t *testing.T, ws, pathValue string, extras ...string) []string {
	t.Helper()
	return append(testenv.WithExtra(t, "MPM_WORKSPACE="+ws, "MPM_SCHEDULER_DISABLED=1", "MPM_LOG=error"),
		monitorEnvExtras(pathValue, extras...)...)
}

func TestActivationMonitorOnceReadOnlyJSONAndHelp(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := orientWorkspace(t, monitorTestProject)
	db := monitorOpenDB(t, ws)
	now := time.Now().Unix()
	reqID, attID := monitorSeedAttempt(t, db, monitorTestProject, "alpha", "running", "running",
		"ses_once_alpha", "provider/model-a", "max", now-90)
	_, _ = reqID, attID
	doneReq, doneAtt := monitorSeedAttempt(t, db, monitorTestProject, "charlie", "succeeded", "succeeded",
		"ses_once_charlie", "provider/model-b", "default", now-3600)
	_, _ = doneReq, doneAtt
	reportID := monitorSeedReport(t, db, monitorTestProject, "charlie", "omega",
		"report sk-cli-secret-1234567890", "body must never appear", now-30)
	_ = monitorSeedReport(t, db, monitorTestProject, "omega", "alpha", "omega commission", "not a report", now-20)
	secret := "sk-cli-secret-1234567890"
	opencode := monitorWriteFakeOpencode(t, `{"data":[{"type":"assistant","content":[{"type":"text","text":"recent progress `+secret+`"},{"type":"tool","name":"bash"}]},{"type":"user","text":"user prompt secret"}]}`)
	before := monitorDBDigest(t, ws)
	env := monitorOrientEnv(t, ws, "/usr/bin:/bin:/usr/local/go/bin")

	out, errOut, code := orientRun(t, ws, append(env, "MPM_OPENCODE_BIN="+opencode), "activation", "monitor", "--once", "--json")
	if code != 0 {
		t.Fatalf("monitor --once --json: rc=%d out=%s err=%s", code, out, errOut)
	}
	envMap := orientJSON(t, out)
	if envMap["success"] != true || envMap["command"] != "monitor" || envMap["read_only"] != true {
		t.Fatalf("monitor json envelope = %+v", envMap)
	}
	active := envMap["active_sessions"].([]interface{})
	if len(active) != 1 {
		t.Fatalf("active_sessions = %+v", active)
	}
	sess := active[0].(map[string]interface{})
	if sess["agent"] != "alpha" || sess["model"] != "provider/model-a" || sess["model_variant"] != "max" ||
		sess["native_session_id"] != "ses_once_alpha" || sess["state"] != "running" ||
		sess["completion_scope"] != "native_session_outcome_only" ||
		sess["commissioned_work_verified"] != false || sess["terminal_outcome"] != nil {
		t.Fatalf("active session json = %+v", sess)
	}
	output := sess["output"].(map[string]interface{})
	if output["status"] != "available" || output["redacted"] != true ||
		!strings.Contains(output["text"].(string), "recent progress") ||
		strings.Contains(out, secret) || strings.Contains(output["text"].(string), "user prompt secret") {
		t.Fatalf("session output json = %+v (stdout leaked secret=%v)", output, strings.Contains(out, secret))
	}
	recent := envMap["recent_sessions"].([]interface{})
	if len(recent) != 1 || recent[0].(map[string]interface{})["terminal_outcome"] != "succeeded" {
		t.Fatalf("recent_sessions = %+v", recent)
	}
	reports := envMap["recent_agent_reports"].([]interface{})
	if len(reports) != 1 {
		t.Fatalf("recent_agent_reports = %+v", reports)
	}
	rep := reports[0].(map[string]interface{})
	if rep["id"] != reportID || strings.Contains(out, secret) || strings.Contains(out, "body must never appear") {
		t.Fatalf("report json leaked content: %+v", rep)
	}
	after := monitorDBDigest(t, ws)
	if before != after {
		t.Fatalf("monitor --once mutated database state\nbefore=%s\nafter=%s", before, after)
	}

	humanOut, humanErr, code := orientRun(t, ws, env, "activation", "monitor", "--once")
	if code != 0 {
		t.Fatalf("monitor --once human: rc=%d out=%s err=%s", code, humanOut, humanErr)
	}
	for _, want := range []string{
		"MPM activation monitor — read-only", "agent=alpha", "provider/model-a#max",
		"ses_once_alpha", "terminal outcome: succeeded", "commissioned_work_verified=false",
		"Recent agent reports", "body must never appear",
	} {
		if want == "body must never appear" {
			if strings.Contains(humanOut, want) {
				t.Fatalf("human monitor leaked report body")
			}
			continue
		}
		if !strings.Contains(humanOut, want) {
			t.Errorf("human monitor missing %q:\n%s", want, humanOut)
		}
	}

	helpOut, helpErr, code := orientRun(t, ws, nil, "activation", "--help")
	if code != 0 {
		t.Fatalf("activation --help rc=%d err=%s", code, helpErr)
	}
	for _, want := range []string{"monitor", "--notify", "--once", "read-only", "inotify", "commissioned"} {
		if !strings.Contains(helpOut, want) {
			t.Errorf("activation help missing %q:\n%s", want, helpOut)
		}
	}

	// A missing database must fail closed without creating one.
	empty := t.TempDir()
	_, missingErr, missCode := orientRun(t, empty, nil, "activation", "monitor", "--once")
	if missCode == 0 || strings.Contains(missingErr, "panic") {
		t.Fatalf("monitor on missing DB: rc=%d stderr=%s", missCode, missingErr)
	}
	if _, err := os.Stat(filepath.Join(empty, "src", "db", "mpm.db")); !os.IsNotExist(err) {
		t.Fatalf("monitor created a missing database: %v", err)
	}
}

type monitorLineCapture struct {
	mu    sync.Mutex
	lines []string
}

func (c *monitorLineCapture) add(line string) {
	c.mu.Lock()
	c.lines = append(c.lines, line)
	c.mu.Unlock()
}

func (c *monitorLineCapture) text() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return strings.Join(c.lines, "\n")
}

func monitorWaitFor(t *testing.T, label string, timeout time.Duration, cond func() bool, diagnostics ...func() string) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	msg := fmt.Sprintf("timed out waiting for %s", label)
	for _, diagnostic := range diagnostics {
		if diagnostic != nil {
			msg += "\n" + diagnostic()
		}
	}
	t.Fatal(msg)
}

func (p *monitorProc) waitFor(t *testing.T, label string, timeout time.Duration, cond func() bool) {
	t.Helper()
	monitorWaitFor(t, label, timeout, cond, func() string {
		return fmt.Sprintf("monitor stdout:\n%s\nmonitor stderr:\n%s", p.lines.text(), p.stderr.String())
	})
}

func monitorReadFile(path string) string {
	b, _ := os.ReadFile(path)
	return string(b)
}

func TestActivationMonitorLiveNotificationsDedupeAndCleanShutdown(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := orientWorkspace(t, monitorTestProject)
	db := monitorOpenDB(t, ws)
	now := time.Now().Unix()
	_, baselineAtt := monitorSeedAttempt(t, db, monitorTestProject, "alpha", "running", "running",
		"ses_cli_baseline", "provider/base", "default", now-120)
	if baselineAtt == "" {
		t.Fatal("baseline attempt not seeded")
	}

	fakePath := t.TempDir()
	notifyLog := filepath.Join(t.TempDir(), "notify.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"$MPM_TEST_NOTIFY_LOG\"\nprintf '%s\\n' '---' >> \"$MPM_TEST_NOTIFY_LOG\"\n"
	if err := os.WriteFile(filepath.Join(fakePath, "notify-send"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(mpmBin, "activation", "monitor", "--notify")
	cmd.Env = append(testenv.WithExtra(t, "MPM_WORKSPACE="+ws, "MPM_SCHEDULER_DISABLED=1", "MPM_LOG=error"),
		monitorEnvExtras(fakePath+":/usr/bin:/bin:/usr/local/go/bin", "MPM_TEST_NOTIFY_LOG="+notifyLog)...)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	procDone := false
	t.Cleanup(func() {
		if !procDone && cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})
	lines := &monitorLineCapture{}
	scanDone := make(chan struct{})
	go func() {
		defer close(scanDone)
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			lines.add(sc.Text())
		}
	}()

	// Startup snapshot: baseline session visible, no baseline notification.
	monitorWaitFor(t, "startup snapshot", 5*time.Second, func() bool {
		return strings.Contains(lines.text(), "Active sessions: 1") &&
			strings.Contains(lines.text(), "ses_cli_baseline")
	})
	if got := monitorReadFile(notifyLog); strings.Contains(got, "ses_cli_baseline") ||
		strings.Contains(got, "MPM agent launched") {
		t.Fatalf("startup notified baseline state:\n%s", got)
	}

	// Live launch: inotify event should trigger a notification promptly.
	launchAt := time.Now()
	liveReq, liveAtt := monitorSeedAttempt(t, db, monitorTestProject, "charlie", "running", "running",
		"ses_cli_live", "provider/live", "max", time.Now().Unix())
	monitorWaitFor(t, "launch notification", 4*time.Second, func() bool {
		log := monitorReadFile(notifyLog)
		return strings.Contains(log, "MPM agent launched: charlie") &&
			strings.Contains(log, "ses_cli_live")
	})
	if elapsed := time.Since(launchAt); elapsed > 3*time.Second {
		t.Fatalf("launch notification took %s (want immediate inotify)", elapsed)
	}
	monitorWaitFor(t, "live session in view", 4*time.Second, func() bool {
		return strings.Contains(lines.text(), "ses_cli_live")
	})

	// Live completion -> one completion notification.
	if _, err := db.Exec(`UPDATE activation_attempts SET state='succeeded' WHERE id=?`, liveAtt); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE activation_requests SET state='succeeded' WHERE id=?`, liveReq); err != nil {
		t.Fatal(err)
	}
	monitorWaitFor(t, "completion notification", 4*time.Second, func() bool {
		return strings.Contains(monitorReadFile(notifyLog), "MPM agent completed: charlie")
	})

	// Generate repeated database-change events that do not change the
	// authoritative completion state; dedupe must keep one completion.
	for i := 0; i < 4; i++ {
		if _, err := db.Exec(`UPDATE activation_requests SET reason=? WHERE id=?`, fmt.Sprintf("duplicate-event-%d", i), liveReq); err != nil {
			t.Fatal(err)
		}
	}
	// An incoming agent report also flushes/orders the preceding events.
	reportID := monitorSeedReport(t, db, monitorTestProject, "charlie", "omega",
		"completion report", "secret report body sentinel", time.Now().Unix())
	monitorWaitFor(t, "report notification", 4*time.Second, func() bool {
		return strings.Contains(monitorReadFile(notifyLog), "Agent report from charlie")
	})
	log := monitorReadFile(notifyLog)
	if strings.Count(log, "MPM agent completed: charlie") != 1 {
		t.Fatalf("completion notification duplicated:\n%s", log)
	}
	if strings.Count(log, "MPM agent launched: charlie") != 1 {
		t.Fatalf("launch notification duplicated:\n%s", log)
	}
	if strings.Count(log, "Agent report from charlie") != 1 {
		t.Fatalf("report notification duplicated:\n%s", log)
	}
	if strings.Contains(log, "secret report body sentinel") || strings.Contains(log, reportID) ||
		strings.Contains(log, "completion report") {
		t.Fatalf("report notification leaked free-form body/subject or id-only metadata unexpectedly:\n%s", log)
	}
	if strings.Contains(log, "MPM agent launched: alpha") || strings.Contains(log, "ses_cli_baseline") {
		t.Fatalf("baseline session was notified:\n%s", log)
	}

	// Omega-authored correspondence is not an incoming agent report.
	monitorSeedReport(t, db, monitorTestProject, "omega", "alpha", "omega task sentinel", "task body", time.Now().Unix())
	monitorSeedReport(t, db, monitorTestProject, "charlie", "omega", "second report", "body 2", time.Now().Unix())
	monitorWaitFor(t, "second report notification", 4*time.Second, func() bool {
		return strings.Count(monitorReadFile(notifyLog), "Agent report from charlie") >= 2
	})
	log = monitorReadFile(notifyLog)
	if strings.Contains(log, "omega task sentinel") || strings.Contains(log, "second report") {
		t.Fatalf("omega-authored or free-form subject reached notifications:\n%s", log)
	}

	// Clean shutdown on SIGINT: exit 0 promptly, close stdout.
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("signal monitor: %v", err)
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	select {
	case err := <-waitCh:
		procDone = true
		if err != nil {
			t.Fatalf("monitor did not exit cleanly on SIGINT: %v\nstderr=%s\nstdout=%s", err, stderr.String(), lines.text())
		}
	case <-time.After(4 * time.Second):
		t.Fatalf("monitor did not exit on SIGINT\nstdout=%s\nstderr=%s", lines.text(), stderr.String())
	}
	<-scanDone
}

func TestActivationMonitorNotifySendUnavailableFailsClearly(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := orientWorkspace(t, monitorTestProject)
	emptyPath := t.TempDir()
	cmd := exec.Command(mpmBin, "activation", "monitor", "--notify")
	cmd.Env = append(testenv.WithExtra(t, "MPM_WORKSPACE="+ws, "MPM_SCHEDULER_DISABLED=1", "MPM_LOG=error"),
		monitorEnvExtras(emptyPath)...)
	var out, errOut strings.Builder
	cmd.Stdout = &out
	cmd.Stderr = &errOut
	err := cmd.Run()
	if err == nil {
		t.Fatal("monitor --notify succeeded without notify-send")
	}
	combined := out.String() + errOut.String()
	if !strings.Contains(combined, "notify-send") || !strings.Contains(combined, "unavailable") {
		t.Fatalf("unavailable notification diagnostic unclear: %s", combined)
	}
}
