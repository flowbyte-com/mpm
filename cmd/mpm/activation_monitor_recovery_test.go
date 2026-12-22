package main

import (
	"bufio"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/flowbyte-com/mpm/internal/testenv"
	_ "github.com/mattn/go-sqlite3"
)

type monitorLockedText struct {
	mu sync.Mutex
	b  strings.Builder
}

func (m *monitorLockedText) Write(p []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.b.Write(p)
}

func (m *monitorLockedText) String() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.b.String()
}

type monitorProc struct {
	cmd     *exec.Cmd
	lines   *monitorLineCapture
	stderr  *monitorLockedText
	waitCh  chan error
	stopped bool
}

func monitorStartLive(t *testing.T, env []string, args ...string) *monitorProc {
	t.Helper()
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	cmd := exec.Command(mpmBin, args...)
	cmd.Env = env
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &monitorProc{
		cmd: cmd, lines: &monitorLineCapture{}, stderr: &monitorLockedText{},
		waitCh: make(chan error, 1),
	}
	go func() {
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			p.lines.add(sc.Text())
		}
	}()
	go func() {
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			_, _ = p.stderr.Write([]byte(sc.Text() + "\n"))
		}
	}()
	go func() { p.waitCh <- cmd.Wait() }()
	t.Cleanup(func() {
		if !p.stopped && cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})
	return p
}

func (p *monitorProc) stop(t *testing.T, sig os.Signal) error {
	t.Helper()
	p.stopped = true
	if err := p.cmd.Process.Signal(sig); err != nil {
		return err
	}
	select {
	case err := <-p.waitCh:
		return err
	case <-time.After(4 * time.Second):
		_ = p.cmd.Process.Kill()
		return fmt.Errorf("monitor did not exit on %v", sig)
	}
}

func (p *monitorProc) alive(t *testing.T) bool {
	t.Helper()
	select {
	case err := <-p.waitCh:
		t.Fatalf("monitor exited unexpectedly: %v\nstdout=%s\nstderr=%s", err, p.lines.text(), p.stderr.String())
		return false
	default:
	}
	if err := p.cmd.Process.Signal(syscall.Signal(0)); err != nil {
		t.Fatalf("monitor process is not alive: %v\nstdout=%s\nstderr=%s", err, p.lines.text(), p.stderr.String())
		return false
	}
	return true
}

func monitorProcCPUTicks(t *testing.T, pid int) int64 {
	t.Helper()
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		t.Fatalf("read /proc/%d/stat: %v", pid, err)
	}
	// Fields after the parenthesized comm: state is field 3, utime/stime are
	// fields 14/15 (indices 11/12 after splitting after comm).
	s := string(raw)
	i := strings.LastIndex(s, ")")
	if i < 0 {
		t.Fatalf("malformed /proc stat: %q", s)
	}
	fields := strings.Fields(s[i+1:])
	if len(fields) < 13 {
		t.Fatalf("short /proc stat: %q", s)
	}
	var total int64
	for _, idx := range []int{11, 12} {
		var v int64
		if _, err := fmt.Sscanf(fields[idx], "%d", &v); err != nil {
			t.Fatalf("parse stat field: %v", err)
		}
		total += v
	}
	return total
}

func monitorSeedCleanWorkspace(t *testing.T, agent, session string) (string, string) {
	t.Helper()
	ws := orientWorkspace(t, monitorTestProject)
	dbp := filepath.Join(ws, "src", "db", "mpm.db")
	db, err := sql.Open("sqlite3", dbp+"?_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	monitorSeedAttempt(t, db, monitorTestProject, agent, "running", "running",
		session, "provider/"+agent, "default", time.Now().Unix()-10)
	if _, err := db.Exec(`PRAGMA wal_checkpoint(TRUNCATE)`); err != nil {
		t.Fatalf("checkpoint fixture: %v", err)
	}
	return ws, dbp
}

func monitorCopyFile(t *testing.T, src, dst string) {
	t.Helper()
	body, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, body, 0o600); err != nil {
		t.Fatal(err)
	}
}

func monitorFindJSONLine(text, needle string) string {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "{") && strings.Contains(line, needle) {
			return line
		}
	}
	return ""
}

func TestActivationMonitorRecoversFromAtomicDatabaseReplacement(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws, dbp := monitorSeedCleanWorkspace(t, "alpha", "ses_old_db")
	fakePath := t.TempDir()
	notifyLog := filepath.Join(t.TempDir(), "notify.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"$MPM_TEST_NOTIFY_LOG\"\nprintf '%s\\n' '---' >> \"$MPM_TEST_NOTIFY_LOG\"\n"
	if err := os.WriteFile(filepath.Join(fakePath, "notify-send"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	env := append(testenv.WithExtra(t, "MPM_WORKSPACE="+ws, "MPM_SCHEDULER_DISABLED=1", "MPM_LOG=error"),
		monitorEnvExtras(fakePath+":/usr/bin:/bin:/usr/local/go/bin", "MPM_TEST_NOTIFY_LOG="+notifyLog)...)
	p := monitorStartLive(t, env, "activation", "monitor", "--notify", "--json")
	monitorWaitFor(t, "baseline old session", 5*time.Second, func() bool {
		return strings.Contains(p.lines.text(), "ses_old_db")
	})
	if got := monitorReadFile(notifyLog); strings.Contains(got, "ses_old_db") || strings.Contains(got, "MPM agent launched") {
		t.Fatalf("startup notified baseline/replaced history:\n%s", got)
	}

	// Build a replacement database with a new session and atomically replace
	// the watched database file, removing the old WAL/SHM siblings.
	_, replacementDB := monitorSeedCleanWorkspace(t, "charlie", "ses_new_db")
	tmp := dbp + ".replacement"
	monitorCopyFile(t, replacementDB, tmp)
	if err := os.Rename(tmp, dbp); err != nil {
		t.Fatalf("atomic replace: %v", err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		_ = os.Remove(dbp + suffix)
	}
	monitorWaitFor(t, "reconciled new database identity", 5*time.Second, func() bool {
		line := monitorFindJSONLine(p.lines.text(), "ses_new_db")
		return line != "" && !strings.Contains(line, "ses_old_db")
	})
	monitorWaitFor(t, "new database launch notification", 4*time.Second, func() bool {
		log := monitorReadFile(notifyLog)
		return strings.Contains(log, "MPM agent launched: charlie") && strings.Contains(log, "ses_new_db")
	})
	p.alive(t)

	// A later write through the replacement DB must be observed through the
	// re-opened read-only handle and the still-active directory watch.
	con, err := sql.Open("sqlite3", dbp+"?_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	var reqID string
	if err := con.QueryRow(`SELECT request_id FROM activation_attempts WHERE native_session_id='ses_new_db'`).Scan(&reqID); err != nil {
		con.Close()
		t.Fatal(err)
	}
	if _, err := con.Exec(`UPDATE activation_attempts SET state='succeeded' WHERE native_session_id='ses_new_db'`); err != nil {
		con.Close()
		t.Fatal(err)
	}
	if _, err := con.Exec(`UPDATE activation_requests SET state='succeeded' WHERE id=?`, reqID); err != nil {
		con.Close()
		t.Fatal(err)
	}
	_ = con.Close()
	monitorWaitFor(t, "post-replacement state change", 5*time.Second, func() bool {
		return strings.Contains(p.lines.text(), `"terminal_outcome":"succeeded"`) &&
			strings.Contains(p.lines.text(), "ses_new_db")
	})
	monitorWaitFor(t, "completion notification after replacement", 4*time.Second, func() bool {
		return strings.Contains(monitorReadFile(notifyLog), "MPM agent completed: charlie")
	})
	p.alive(t)
	if err := p.stop(t, os.Interrupt); err != nil {
		t.Fatalf("clean SIGINT after replacement: %v\nstderr=%s", err, p.stderr.String())
	}
	log := monitorReadFile(notifyLog)
	if strings.Count(log, "MPM agent launched: charlie") != 1 ||
		strings.Count(log, "MPM agent completed: charlie") != 1 {
		t.Fatalf("unexpected replacement notification counts:\n%s", log)
	}
	if strings.Contains(log, "ses_old_db") || strings.Contains(log, "MPM agent launched: alpha") {
		t.Fatalf("baseline/replaced session was notified:\n%s", log)
	}
}

func TestActivationMonitorRecoversFromWatchedDirectoryReappearance(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws, dbp := monitorSeedCleanWorkspace(t, "alpha", "ses_dir_old")
	dbDir := filepath.Dir(dbp)
	fakePath := t.TempDir()
	notifyLog := filepath.Join(t.TempDir(), "notify.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"$MPM_TEST_NOTIFY_LOG\"\nprintf '%s\\n' '---' >> \"$MPM_TEST_NOTIFY_LOG\"\n"
	if err := os.WriteFile(filepath.Join(fakePath, "notify-send"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	env := append(testenv.WithExtra(t, "MPM_WORKSPACE="+ws, "MPM_SCHEDULER_DISABLED=1", "MPM_LOG=error"),
		monitorEnvExtras(fakePath+":/usr/bin:/bin:/usr/local/go/bin", "MPM_TEST_NOTIFY_LOG="+notifyLog)...)
	p := monitorStartLive(t, env, "activation", "monitor", "--notify", "--json")
	monitorWaitFor(t, "baseline directory session", 5*time.Second, func() bool {
		return strings.Contains(p.lines.text(), "ses_dir_old")
	})

	// Move the watched directory away, reproducing Charlie's watch_dir case.
	moved := dbDir + ".moved"
	if err := os.Rename(dbDir, moved); err != nil {
		t.Fatalf("move watched dir: %v", err)
	}
	monitorWaitFor(t, "database unavailable diagnostic", 4*time.Second, func() bool {
		return strings.Contains(p.stderr.String(), "authoritative database unavailable")
	})
	p.alive(t)
	if _, err := os.Stat(dbDir); !os.IsNotExist(err) {
		t.Fatalf("monitor recreated/left database directory after move: %v", err)
	}
	// No busy loop while the directory is absent: idle CPU ticks must be
	// negligible while blocked waiting for the ancestor watch event.
	cpu1 := monitorProcCPUTicks(t, p.cmd.Process.Pid)
	time.Sleep(400 * time.Millisecond)
	cpu2 := monitorProcCPUTicks(t, p.cmd.Process.Pid)
	if cpu2-cpu1 > 2 {
		t.Fatalf("monitor busy-looped while watched dir missing: cpu delta=%d", cpu2-cpu1)
	}
	if strings.Contains(monitorReadFile(notifyLog), "ses_dir_old") ||
		strings.Contains(monitorReadFile(notifyLog), "MPM agent launched") {
		t.Fatalf("unexpected stale notification while directory missing:\n%s", monitorReadFile(notifyLog))
	}

	// Recreate the directory with a new authoritative fixture (directory
	// replacement, including its lock files), then verify watch re-arm,
	// read-only reopen and reconciliation.
	_, replacementDB := monitorSeedCleanWorkspace(t, "charlie", "ses_dir_new")
	repDir := filepath.Dir(replacementDB)
	if err := os.Rename(repDir, dbDir); err != nil {
		t.Fatalf("recreate watched dir: %v", err)
	}
	monitorWaitFor(t, "reconciled recreated directory database", 5*time.Second, func() bool {
		line := monitorFindJSONLine(p.lines.text(), "ses_dir_new")
		return line != "" && !strings.Contains(line, "ses_dir_old")
	})
	monitorWaitFor(t, "recreated database launch notification", 4*time.Second, func() bool {
		log := monitorReadFile(notifyLog)
		return strings.Contains(log, "MPM agent launched: charlie") && strings.Contains(log, "ses_dir_new")
	})
	p.alive(t)
	if err := p.stop(t, syscall.SIGTERM); err != nil {
		t.Fatalf("clean SIGTERM after directory recreation: %v\nstderr=%s", err, p.stderr.String())
	}
	log := monitorReadFile(notifyLog)
	if strings.Count(log, "MPM agent launched: charlie") != 1 ||
		strings.Contains(log, "MPM agent launched: alpha") ||
		strings.Contains(log, "ses_dir_old") {
		t.Fatalf("unexpected directory recovery notifications:\n%s", log)
	}
}

// TestActivationMonitorRecoversFromReplacedWALAndSHMAfterReopen is the
// deterministic regression for the atomic-replacement timing where the
// read-only handle has already reopened the replacement database when the
// old WAL/SHM sidecars disappear. The main database inode never changes, but
// the held handle's unlinked sidecar descriptors keep serving the old
// snapshot; the monitor must reopen on sidecar replacement.
func TestActivationMonitorRecoversFromReplacedWALAndSHMAfterReopen(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws, dbp := monitorSeedCleanWorkspace(t, "alpha", "ses_sidecar_old")
	fakePath := t.TempDir()
	notifyLog := filepath.Join(t.TempDir(), "notify.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"$MPM_TEST_NOTIFY_LOG\"\nprintf '%s\\n' '---' >> \"$MPM_TEST_NOTIFY_LOG\"\n"
	if err := os.WriteFile(filepath.Join(fakePath, "notify-send"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	env := append(testenv.WithExtra(t, "MPM_WORKSPACE="+ws, "MPM_SCHEDULER_DISABLED=1", "MPM_LOG=error"),
		monitorEnvExtras(fakePath+":/usr/bin:/bin:/usr/local/go/bin", "MPM_TEST_NOTIFY_LOG="+notifyLog)...)
	p := monitorStartLive(t, env, "activation", "monitor", "--notify", "--json")
	monitorWaitFor(t, "baseline sidecar session", 5*time.Second, func() bool {
		return strings.Contains(p.lines.text(), "ses_sidecar_old")
	})

	// Atomic main-file replacement with old siblings removed.
	_, replacementDB := monitorSeedCleanWorkspace(t, "charlie", "ses_sidecar_new")
	tmp := dbp + ".replacement"
	monitorCopyFile(t, replacementDB, tmp)
	if err := os.Rename(tmp, dbp); err != nil {
		t.Fatalf("atomic replace: %v", err)
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		_ = os.Remove(dbp + suffix)
	}
	monitorWaitFor(t, "reconciled sidecar replacement", 5*time.Second, func() bool {
		line := monitorFindJSONLine(p.lines.text(), "ses_sidecar_new")
		return line != "" && !strings.Contains(line, "ses_sidecar_old")
	})
	monitorWaitFor(t, "sidecar replacement launch notification", 4*time.Second, func() bool {
		log := monitorReadFile(notifyLog)
		return strings.Contains(log, "MPM agent launched: charlie") &&
			strings.Contains(log, "ses_sidecar_new")
	})

	// Remove the sidecars the reopened read-only handle now holds, then drive
	// a post-replacement update through a fresh writer-created WAL/SHM pair.
	for _, suffix := range []string{"-wal", "-shm"} {
		_ = os.Remove(dbp + suffix)
	}
	con, err := sql.Open("sqlite3", dbp+"?_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	var reqID string
	if err := con.QueryRow(`SELECT request_id FROM activation_attempts WHERE native_session_id='ses_sidecar_new'`).Scan(&reqID); err != nil {
		con.Close()
		t.Fatal(err)
	}
	if _, err := con.Exec(`UPDATE activation_attempts SET state='succeeded' WHERE native_session_id='ses_sidecar_new'`); err != nil {
		con.Close()
		t.Fatal(err)
	}
	if _, err := con.Exec(`UPDATE activation_requests SET state='succeeded' WHERE id=?`, reqID); err != nil {
		con.Close()
		t.Fatal(err)
	}
	_ = con.Close()
	monitorWaitFor(t, "post-sidecar-replacement state change", 5*time.Second, func() bool {
		return strings.Contains(p.lines.text(), `"terminal_outcome":"succeeded"`) &&
			strings.Contains(p.lines.text(), "ses_sidecar_new")
	})
	monitorWaitFor(t, "completion notification after sidecar replacement", 4*time.Second, func() bool {
		return strings.Contains(monitorReadFile(notifyLog), "MPM agent completed: charlie")
	})
	p.alive(t)
	if err := p.stop(t, os.Interrupt); err != nil {
		t.Fatalf("clean SIGINT after sidecar replacement: %v\nstderr=%s", err, p.stderr.String())
	}
	log := monitorReadFile(notifyLog)
	if strings.Count(log, "MPM agent launched: charlie") != 1 ||
		strings.Count(log, "MPM agent completed: charlie") != 1 {
		t.Fatalf("unexpected sidecar replacement notification counts:\n%s", log)
	}
	if strings.Contains(log, "ses_sidecar_old") || strings.Contains(log, "MPM agent launched: alpha") {
		t.Fatalf("baseline/replaced sidecar session was notified:\n%s", log)
	}
}

func TestActivationMonitorRedactionMatrixCLI(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := orientWorkspace(t, monitorTestProject)
	db := monitorOpenDB(t, ws)
	now := time.Now().Unix()
	monitorSeedAttempt(t, db, monitorTestProject, "alpha", "running", "running",
		"ses_redact_cli", "provider/redact", "default", now-10)
	monitorSeedReport(t, db, monitorTestProject, "charlie", "omega",
		`{"password":"subjsecret","token":"subjtoken"}`, "body sentinel",
		now-5)
	// Add a reference with a JSON credential; update helper inserts null ref,
	// so set it explicitly after seeding.
	reportID := monitorSeedReport(t, db, monitorTestProject, "charlie", "omega",
		"second report", "body sentinel 2", now-4)
	if _, err := db.Exec(`UPDATE pigeonhole_messages SET reference=? WHERE id=?`,
		`{"api_key":"refsecret"}`, reportID); err != nil {
		t.Fatal(err)
	}
	payload := `{"data":[{"type":"user","text":"USER_PROMPT_SENTINEL password=userpromptsecret"},{"type":"assistant","content":[{"type":"text","text":"PLAIN_TEXT_OK\nAuthorization: Basic dXNlcjpwYXNzd29yZA==\nAuthorization: Digest username=\"u\", response=\"deadbeefsecret\"\nJSON {\"password\":\"hunter2secret\",\"api_key\":\"keysecret123\",\"token\":\"toksecret456\"}\npassword = \"my spaced passphrase\"\nSECRET_VALUE=topsecretvalue\naws_secret_access_key = wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY\nURL https://e.test/x?token=querysecret&ok=1\nESC \u001b[31mred\u001b[0m OSC \u001b]0;title\u0007 C1 \u009b32mgreen OSC52 \u001b]52;c;c2VjcmV0\u0007\nBIDI \u202eoverride text"}]}]}`
	// The payload contains literal control escapes only via JSON decoding in
	// the fake runtime; construct the JSON with actual escape sequences.
	opencode := monitorWriteFakeOpencode(t, payload)
	env := append(testenv.WithExtra(t, "MPM_WORKSPACE="+ws, "MPM_SCHEDULER_DISABLED=1", "MPM_LOG=error"),
		monitorEnvExtras("/usr/bin:/bin:/usr/local/go/bin", "MPM_OPENCODE_BIN="+opencode)...)
	secrets := []string{
		"dXNlcjpwYXNzd29yZA==", "deadbeefsecret", "hunter2secret", "keysecret123",
		"toksecret456", "my spaced passphrase", "topsecretvalue",
		"wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY", "querysecret",
		"c2VjcmV0", "override", "subjsecret", "subjtoken", "refsecret",
		"userpromptsecret", "USER_PROMPT_SENTINEL", "\u202e", "]0;title", "]52;c;c2VjcmV0",
	}
	for _, mode := range []struct {
		name string
		args []string
	}{
		{"json", []string{"activation", "monitor", "--once", "--json"}},
		{"human", []string{"activation", "monitor", "--once"}},
	} {
		out, errOut, code := orientRun(t, ws, env, mode.args...)
		if code != 0 {
			t.Fatalf("monitor %s rc=%d err=%s", mode.name, code, errOut)
		}
		if !strings.Contains(out, "PLAIN_TEXT_OK") {
			t.Errorf("%s output missed benign text:\n%s", mode.name, out)
		}
		if !strings.Contains(out, "[REDACTED]") {
			t.Errorf("%s output has no redaction marker:\n%s", mode.name, out)
		}
		for _, secret := range secrets {
			if strings.Contains(out, secret) {
				t.Errorf("%s output leaked %q", mode.name, secret)
			}
		}
	}
}

func TestActivationMonitorNotificationRedactionMatrix(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := orientWorkspace(t, monitorTestProject)
	// Start with an empty fixture (no historical records to notify).
	fakePath := t.TempDir()
	notifyLog := filepath.Join(t.TempDir(), "notify.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"$MPM_TEST_NOTIFY_LOG\"\nprintf '%s\\n' '---' >> \"$MPM_TEST_NOTIFY_LOG\"\n"
	if err := os.WriteFile(filepath.Join(fakePath, "notify-send"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	env := append(testenv.WithExtra(t, "MPM_WORKSPACE="+ws, "MPM_SCHEDULER_DISABLED=1", "MPM_LOG=error"),
		monitorEnvExtras(fakePath+":/usr/bin:/bin:/usr/local/go/bin", "MPM_TEST_NOTIFY_LOG="+notifyLog)...)
	p := monitorStartLive(t, env, "activation", "monitor", "--notify", "--json")
	monitorWaitFor(t, "empty monitor startup", 5*time.Second, func() bool {
		return monitorFindJSONLine(p.lines.text(), `"baseline":true`) != ""
	})

	db := monitorOpenDB(t, ws)
	// Free-form subject/reference contain both review-round credential shapes.
	reportID := monitorSeedReport(t, db, monitorTestProject,
		"charlie sk-notifysender123456", "omega token=notifrecipientsecret",
		`FREE_FORM_SUBJECT_MARKER {"password":"subjsecret","signing_key":"subjsigningsecret"} ?key=subjkeysecret`,
		"BODY_SENTINEL", time.Now().Unix())
	if _, err := db.Exec(`UPDATE pigeonhole_messages SET reference=? WHERE id=?`,
		`FREE_FORM_REF_MARKER https://e.test/x?signature=refsigsecret&X-Amz-Signature=refamzsecret&token=reftokensecret`, reportID); err != nil {
		t.Fatal(err)
	}
	monitorWaitFor(t, "redacted report notification", 4*time.Second, func() bool {
		return strings.Contains(monitorReadFile(notifyLog), "Agent report from charlie")
	})
	log := monitorReadFile(notifyLog)
	for _, secret := range []string{
		"sk-notifysender123456", "notifrecipientsecret", "subjsecret", "subjsigningsecret",
		"subjkeysecret", "refsigsecret", "refamzsecret", "reftokensecret",
		"FREE_FORM_SUBJECT_MARKER", "FREE_FORM_REF_MARKER", "BODY_SENTINEL",
	} {
		if strings.Contains(log, secret) {
			t.Errorf("notification leaked %q:\n%s", secret, log)
		}
	}
	if !strings.Contains(log, "[REDACTED]") {
		t.Errorf("structured notification metadata was not sanitized:\n%s", log)
	}

	// Negative control: ordinary readable structured metadata appears in the
	// JSON view, while free-form subject/reference stay out of notifications.
	ordinarySubject := "ordinary status subject"
	ordinaryRef := "https://example.test/x?page=2"
	ordinaryID := monitorSeedReport(t, db, monitorTestProject, "bravo", "omega",
		ordinarySubject, "ordinary body", time.Now().Unix())
	if _, err := db.Exec(`UPDATE pigeonhole_messages SET reference=? WHERE id=?`,
		ordinaryRef, ordinaryID); err != nil {
		t.Fatal(err)
	}
	monitorWaitFor(t, "ordinary report notification", 4*time.Second, func() bool {
		return strings.Contains(monitorReadFile(notifyLog), "Agent report from bravo")
	})
	log = monitorReadFile(notifyLog)
	if !strings.Contains(log, "from bravo to omega") {
		t.Errorf("ordinary structured notification metadata missing:\n%s", log)
	}
	if strings.Contains(log, ordinarySubject) || strings.Contains(log, ordinaryRef) ||
		strings.Contains(log, "ordinary body") {
		t.Errorf("free-form report fields reached notification:\n%s", log)
	}
	monitorWaitFor(t, "ordinary metadata visible in JSON view", 4*time.Second, func() bool {
		view := p.lines.text()
		return strings.Contains(view, ordinarySubject) && strings.Contains(view, ordinaryRef)
	})
	if err := p.stop(t, syscall.SIGTERM); err != nil {
		t.Fatalf("clean SIGTERM: %v\nstderr=%s", err, p.stderr.String())
	}
}

func TestActivationMonitorSecondRoundRedactionMatrixCLI(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := orientWorkspace(t, monitorTestProject)
	db := monitorOpenDB(t, ws)
	now := time.Now().Unix()
	monitorSeedAttempt(t, db, monitorTestProject, "alpha", "running", "running",
		"ses_second_round", "provider/redact", "default", now-10)
	reportID := monitorSeedReport(t, db, monitorTestProject, "charlie", "omega",
		`ordinary subject {"signing_key":"subjsigningsecret"} ?key=subjquerykeysecret&ok=1`,
		"body sentinel", now-5)
	if _, err := db.Exec(`UPDATE pigeonhole_messages SET reference=? WHERE id=?`,
		`ordinary-ref https://e.test/x?signature=refsigsecret&X-Amz-Signature=refamzsecret&page=2`, reportID); err != nil {
		t.Fatal(err)
	}
	payload := `{"data":[{"type":"user","text":"USER_PROMPT_SENTINEL password=userpromptsecret"},{"type":"assistant","content":[{"type":"text","text":"PLAIN_TEXT_OK\nURLKEY https://e.test/x?key=querykeysecret&ok=1\nURLSIG https://e.test/x?sig=sigsecret123456&ok=1\nURLSIGNATURE https://e.test/x?signature=signaturesecret123456&ok=1\nURLAMZ https://s3.example/x?X-Amz-Signature=amzsigsecret123456&X-Amz-Credential=amzcredsecret\nSIGNING_KEY=signingkeysecret\nENCRYPTION_KEY=encryptionkeysecret\nKEY=plainkeysecret SIG=sigvarbsecret SIGNATURE=signaturevarsecret\nJSON {\"signing_key\":\"jsonsigningkeysecret\",\"signature\":\"jsonsignaturesecret\"}\nFLAG --api-key cliflagsecret --format json\nUSERINFO https://user:userinfopass@example.test/path\nGOOGLE AIzaSyA1234567890abcdefghijklmnopqrstuv\nYAML password: |\n  blockyamlsecret\nORDINARY {\"status\":\"ok\",\"model\":\"provider/model\"} https://example.test/search?q=hello&page=2 --verbose monkey=banana"}]}]}`
	opencode := monitorWriteFakeOpencode(t, payload)
	env := append(testenv.WithExtra(t, "MPM_WORKSPACE="+ws, "MPM_SCHEDULER_DISABLED=1", "MPM_LOG=error"),
		monitorEnvExtras("/usr/bin:/bin:/usr/local/go/bin", "MPM_OPENCODE_BIN="+opencode)...)
	secrets := []string{
		"querykeysecret", "sigsecret123456", "signaturesecret123456",
		"amzsigsecret123456", "amzcredsecret", "signingkeysecret",
		"encryptionkeysecret", "plainkeysecret", "sigvarbsecret",
		"signaturevarsecret", "jsonsigningkeysecret", "jsonsignaturesecret",
		"cliflagsecret", "userinfopass", "AIzaSyA1234567890abcdefghijklmnopqrstuv",
		"blockyamlsecret", "subjsigningsecret", "subjquerykeysecret",
		"refsigsecret", "refamzsecret", "userpromptsecret", "USER_PROMPT_SENTINEL",
	}
	for _, mode := range []struct {
		name string
		args []string
	}{
		{"json", []string{"activation", "monitor", "--once", "--json"}},
		{"human", []string{"activation", "monitor", "--once"}},
	} {
		out, errOut, code := orientRun(t, ws, env, mode.args...)
		if code != 0 {
			t.Fatalf("monitor %s rc=%d err=%s", mode.name, code, errOut)
		}
		if !strings.Contains(out, "[REDACTED]") {
			t.Errorf("%s output has no redaction marker:\n%s", mode.name, out)
		}
		for _, secret := range secrets {
			if strings.Contains(out, secret) {
				t.Errorf("%s output leaked %q", mode.name, secret)
			}
		}
		for _, keep := range []string{
			"PLAIN_TEXT_OK", "provider/model", "https://example.test/search?q=hello",
			"--format json", "monkey=banana", "ordinary subject", "ordinary-ref", "page=2",
		} {
			if !strings.Contains(out, keep) {
				t.Errorf("%s output lost ordinary readable text %q:\n%s", mode.name, keep, out)
			}
		}
	}
}
