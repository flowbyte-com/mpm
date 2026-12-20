package localbash

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func enableForTest(t *testing.T, m *Manager) {
	t.Helper()
	if _, err := m.SetEnabled(true); err != nil {
		t.Fatalf("SetEnabled(true): %v", err)
	}
}

func TestStateDefaultOffTogglePermissionsAndFailClosed(t *testing.T) {
	root := t.TempDir()
	m := New(root)

	st, err := m.State()
	if err != nil {
		t.Fatalf("State: %v", err)
	}
	if st.Enabled {
		t.Fatal("default state must be disabled")
	}
	if _, err := os.Stat(m.wrapperDir()); !os.IsNotExist(err) {
		t.Fatalf("State created bash directory: err=%v", err)
	}

	st, err = m.SetEnabled(true)
	if err != nil || !st.Enabled {
		t.Fatalf("SetEnabled(true) = %+v, %v", st, err)
	}
	dirInfo, err := os.Stat(m.wrapperDir())
	if err != nil || dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("bash dir mode = %v, err=%v", dirInfo.Mode().Perm(), err)
	}
	stateInfo, err := os.Stat(m.statePath())
	if err != nil || stateInfo.Mode().Perm() != 0o600 {
		t.Fatalf("state mode = %v, err=%v", stateInfo.Mode().Perm(), err)
	}
	if st, err = m.State(); err != nil || !st.Enabled {
		t.Fatalf("State after on = %+v, %v", st, err)
	}

	// Corrupt state fails closed for read and execution.
	if err := os.WriteFile(m.statePath(), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := m.State(); err == nil {
		t.Fatal("corrupt state accepted")
	}
	marker := filepath.Join(root, "should-not-exist")
	res, err := m.Run(context.Background(), RunRequest{Command: "touch " + shellQuote(marker)})
	if err == nil {
		t.Fatalf("Run with corrupt state accepted: %+v", res)
	}
	if res.Outcome != OutcomeRefused || res.Reason != ReasonStateInvalid {
		t.Fatalf("corrupt state refusal = %+v", res)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("command executed with corrupt state: err=%v", statErr)
	}

	// Explicit off repairs the corrupt state and disables.
	if st, err := m.SetEnabled(false); err != nil || st.Enabled {
		t.Fatalf("SetEnabled(false) = %+v, %v", st, err)
	}
	if st, err := m.State(); err != nil || st.Enabled {
		t.Fatalf("State after off = %+v, %v", st, err)
	}

	// Wide state permissions fail closed on read and toggle.
	if err := os.Chmod(m.statePath(), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := m.State(); err == nil {
		t.Fatal("non-private state accepted")
	}
	if _, err := m.SetEnabled(true); err == nil {
		t.Fatal("toggle accepted non-private state")
	}
	if err := os.Chmod(m.statePath(), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, err := m.SetEnabled(true); err != nil || !st.Enabled {
		t.Fatalf("toggle after chmod = %+v, %v", st, err)
	}
}

func TestReadOnlySurfacesCreateNoFiles(t *testing.T) {
	root := t.TempDir()
	m := New(root)
	if _, err := m.State(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.History(0); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Status(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(m.wrapperDir()); !os.IsNotExist(err) {
		t.Fatalf("read-only surfaces created bash dir: %v", err)
	}
}

func TestLocalAuthorityRejectsElevation(t *testing.T) {
	if err := checkLocalAuthorityIDs(1000, 1000, 1000, 1000); err != nil {
		t.Fatalf("matching ids rejected: %v", err)
	}
	if err := checkLocalAuthorityIDs(1000, 0, 1000, 1000); err == nil {
		t.Fatal("uid/euid mismatch accepted")
	}
	if err := checkLocalAuthorityIDs(1000, 1000, 1000, 0); err == nil {
		t.Fatal("gid/egid mismatch accepted")
	}
}

func TestHistoryBoundedRotationPermissionsAndConcurrency(t *testing.T) {
	root := t.TempDir()
	m := New(root)
	for i := 0; i < MaxHistoryEntries+5; i++ {
		now := time.Unix(1700000000+int64(i), 0)
		if err := m.recordAttempt(Attempt{
			ID:               fmt.Sprintf("rec-%04d", i),
			StartedAt:        now.Unix(),
			StartedAtRFC3339: now.UTC().Format(time.RFC3339),
			CompletedAt:      now.Unix(),
			Outcome:          OutcomeSuccess,
			Command:          fmt.Sprintf("echo %d", i),
		}); err != nil {
			t.Fatalf("record %d: %v", i, err)
		}
	}
	if info, err := os.Stat(m.historyPath()); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("history mode = %v err=%v", info.Mode().Perm(), err)
	}
	if info, err := os.Stat(m.wrapperDir()); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("bash dir mode = %v err=%v", info.Mode().Perm(), err)
	}
	entries, total, err := m.History(0)
	if err != nil {
		t.Fatalf("History: %v", err)
	}
	if total != MaxHistoryEntries || len(entries) != DefaultHistoryLimit {
		t.Fatalf("total=%d len=%d", total, len(entries))
	}
	if entries[0].ID != "rec-1004" {
		t.Fatalf("newest entry = %s", entries[0].ID)
	}
	all, total, err := m.History(MaxHistoryEntries)
	if err != nil {
		t.Fatal(err)
	}
	if total != MaxHistoryEntries || len(all) != MaxHistoryEntries {
		t.Fatalf("full history total=%d len=%d", total, len(all))
	}
	if all[0].ID != "rec-1004" || all[len(all)-1].ID != "rec-0005" {
		t.Fatalf("rotation bounds wrong: first=%s last=%s", all[0].ID, all[len(all)-1].ID)
	}
	raw, err := os.ReadFile(m.historyPath())
	if err != nil {
		t.Fatal(err)
	}
	for _, forbidden := range []string{`"stdout"`, `"stderr"`, `"output_text"`} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("history persisted forbidden field %s", forbidden)
		}
	}

	// Concurrent writers serialize without losing updates or corrupting JSON.
	var wg sync.WaitGroup
	errs := make(chan error, 24)
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			mm := New(root)
			if err := mm.recordAttempt(Attempt{
				ID: fmt.Sprintf("concurrent-%d", i), StartedAt: time.Now().Unix(),
				StartedAtRFC3339: time.Now().UTC().Format(time.RFC3339),
				Outcome:          OutcomeRefused, Reason: "test",
				Command: "true",
			}); err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent record: %v", err)
	}
	after, total, err := m.History(MaxHistoryEntries)
	if err != nil {
		t.Fatalf("History after concurrency: %v", err)
	}
	if total != MaxHistoryEntries || len(after) != MaxHistoryEntries {
		t.Fatalf("concurrent updates lost: total=%d len=%d", total, len(after))
	}
	seen := map[string]bool{}
	for _, e := range after {
		if strings.HasPrefix(e.ID, "concurrent-") {
			seen[e.ID] = true
		}
	}
	if len(seen) != 24 {
		t.Fatalf("saw %d/24 concurrent entries", len(seen))
	}

	// Insecure history and corrupt history fail closed; read-only History
	// never rewrites or hides the defect.
	if err := os.Chmod(m.historyPath(), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.History(10); err == nil {
		t.Fatal("non-private history accepted")
	}
	if err := os.Chmod(m.historyPath(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.historyPath(), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.History(10); err == nil {
		t.Fatal("corrupt history accepted")
	}
}

func TestRunDisabledRefusalRecordedAndNotExecuted(t *testing.T) {
	root := t.TempDir()
	m := New(root)
	marker := filepath.Join(root, "marker")
	cmd := "touch " + shellQuote(marker)
	res, err := m.Run(context.Background(), RunRequest{Command: cmd})
	if err != nil {
		t.Fatalf("disabled refusal returned error: %v", err)
	}
	if res.Outcome != OutcomeRefused || res.Reason != ReasonDisabled {
		t.Fatalf("disabled result = %+v", res)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("command executed while disabled: %v", statErr)
	}
	entries, total, err := m.History(10)
	if err != nil || total != 1 || len(entries) != 1 {
		t.Fatalf("history total=%d len=%d err=%v", total, len(entries), err)
	}
	if entries[0].Outcome != OutcomeRefused || entries[0].Reason != ReasonDisabled {
		t.Fatalf("disabled history entry = %+v", entries[0])
	}
}

func TestRunExitCodesOutputBoundAndNoRetention(t *testing.T) {
	root := t.TempDir()
	m := New(root)
	enableForTest(t, m)

	// Child exit status is preserved in the result and history.
	res, err := m.Run(context.Background(), RunRequest{Command: "exit 7"})
	if err != nil {
		t.Fatalf("exit 7 run: %v", err)
	}
	if res.Outcome != OutcomeFailed || res.ExitCode == nil || *res.ExitCode != 7 {
		t.Fatalf("exit 7 result = %+v", res)
	}

	// stdout/stderr are bounded together and never retained in history.
	var out, errOut bytes.Buffer
	longCmd := "head -c 5000 /dev/zero | tr '\\0' Q; printf EEEE >&2"
	res, err = m.Run(context.Background(), RunRequest{
		Command: longCmd, MaxOutputBytes: 64, Stdout: &out, Stderr: &errOut,
	})
	if err != nil {
		t.Fatalf("bounded run: %v", err)
	}
	if res.Outcome != OutcomeSuccess || !res.OutputTruncated {
		t.Fatalf("bounded result = %+v", res)
	}
	if out.Len()+errOut.Len() > 64 {
		t.Fatalf("output not bounded: stdout=%d stderr=%d", out.Len(), errOut.Len())
	}
	if out.Len() == 0 {
		t.Fatal("expected bounded stdout output")
	}
	raw, err := os.ReadFile(m.historyPath())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("QQQQ")) {
		t.Fatal("stdout content persisted in history")
	}
	var stored []Attempt
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatalf("history parse: %v", err)
	}
	if len(stored) != 2 || stored[1].Outcome != OutcomeSuccess || stored[1].ExitCode == nil || *stored[1].ExitCode != 0 {
		t.Fatalf("stored history = %+v", stored)
	}
}

func TestSanitizeBeforePersistenceSuppressesSecretsAndControls(t *testing.T) {
	root := t.TempDir()
	m := New(root)
	enableForTest(t, m)

	secret := "supersecretvalue42"
	cmd := "MY_TOKEN='" + secret + "' true; printf '%s' 'sk-0123456789abcdef' >/dev/null"
	if _, err := m.Run(context.Background(), RunRequest{Command: cmd}); err != nil {
		t.Fatalf("secret run: %v", err)
	}
	raw, err := os.ReadFile(m.historyPath())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(secret)) || bytes.Contains(raw, []byte("0123456789abcdef")) {
		t.Fatalf("raw secret persisted in history: %s", raw)
	}
	entries, _, err := m.History(10)
	if err != nil || len(entries) == 0 {
		t.Fatalf("History: %v %+v", err, entries)
	}
	if !entries[0].CommandRedacted || !strings.Contains(entries[0].Command, "[REDACTED]") {
		t.Fatalf("entry not marked redacted: %+v", entries[0])
	}

	// Unterminated quoted credential suppresses through line end.
	unterminated, _, _ := SanitizeCommand("--password=\"never-leak-this")
	if strings.Contains(unterminated, "never-leak-this") {
		t.Fatalf("unterminated secret leaked: %q", unterminated)
	}

	// Terminal/control escapes are stripped and command storage is bounded.
	withESC := "echo \x1b[31mred\x1b[0m password=line-secret"
	clean, redacted, _ := SanitizeCommand(withESC)
	if strings.Contains(clean, "\x1b") || strings.Contains(clean, "line-secret") || !redacted {
		t.Fatalf("escape/secret not sanitized: %q redacted=%v", clean, redacted)
	}
	long := "echo " + strings.Repeat("a", MaxCommandBytes*2)
	bounded, _, truncated := SanitizeCommand(long)
	if !truncated || len(bounded) > MaxCommandBytes || !strings.Contains(bounded, "…") {
		t.Fatalf("long command not bounded: len=%d truncated=%v", len(bounded), truncated)
	}
}

func waitForPIDFile(t *testing.T, path string) int {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		data, err := os.ReadFile(path)
		if err == nil {
			if n, convErr := strconv.Atoi(strings.TrimSpace(string(data))); convErr == nil && n > 0 {
				return n
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("pid file %s not written", path)
	return 0
}

func processAlive(pid int) bool {
	if err := syscall.Kill(pid, 0); err != nil {
		return false
	}
	stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err == nil {
		fields := strings.Fields(string(stat))
		if len(fields) > 2 && fields[2] == "Z" {
			return false
		}
	}
	return true
}

func waitProcessGone(t *testing.T, pid int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if !processAlive(pid) {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("process %d survived cleanup", pid)
}

func TestRunTimeoutCancellationAndProcessGroupCleanup(t *testing.T) {
	root := t.TempDir()
	m := New(root)
	m.WaitDelay = 100 * time.Millisecond
	enableForTest(t, m)

	// A descendant ignores SIGTERM so cleanup must reach the whole group.
	for _, tc := range []struct {
		name    string
		timeout time.Duration
		cancel  bool
		outcome string
	}{
		{name: "timeout", timeout: 250 * time.Millisecond, outcome: OutcomeTimeout},
		{name: "cancel", timeout: 5 * time.Second, cancel: true, outcome: OutcomeCancelled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pidFile := filepath.Join(t.TempDir(), "child.pid")
			cmd := fmt.Sprintf("trap '' TERM; sleep 30 & echo $! > %s; wait", shellQuote(pidFile))
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req := RunRequest{Command: cmd, Timeout: tc.timeout, MaxOutputBytes: 256}
			type runOut struct {
				res RunResult
				err error
			}
			done := make(chan runOut, 1)
			start := time.Now()
			go func() {
				res, err := m.Run(ctx, req)
				done <- runOut{res, err}
			}()
			pid := waitForPIDFile(t, pidFile)
			if tc.cancel {
				cancel()
			}
			var got runOut
			select {
			case got = <-done:
			case <-time.After(4 * time.Second):
				t.Fatal("run did not return after timeout/cancel")
			}
			if got.err != nil {
				t.Fatalf("run error: %v", got.err)
			}
			if got.res.Outcome != tc.outcome || !got.res.ProcessGroupCleaned {
				t.Fatalf("result = %+v", got.res)
			}
			if time.Since(start) > 3*time.Second {
				t.Fatalf("run took too long: %s", time.Since(start))
			}
			waitProcessGone(t, pid)
		})
	}
}

func TestRunFailsClosedOnAuditFailureAndShellElevation(t *testing.T) {
	root := t.TempDir()
	m := New(root)
	enableForTest(t, m)

	// Corrupt history blocks execution before the command starts.
	if err := os.WriteFile(m.historyPath(), []byte("{broken"), 0o600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(root, "audit-marker")
	res, err := m.Run(context.Background(), RunRequest{Command: "touch " + shellQuote(marker)})
	if err == nil {
		t.Fatalf("audit failure did not refuse: %+v", res)
	}
	if res.Outcome != OutcomeRefused || res.Reason != ReasonAuditAvailable {
		t.Fatalf("audit refusal = %+v", res)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("command executed despite audit failure: %v", statErr)
	}

	// Restore valid history, then reject a setuid shell before running it.
	if err := os.Remove(m.historyPath()); err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(t.TempDir(), "bash")
	if err := os.WriteFile(fake, []byte("#!/bin/sh\ntouch "+shellQuote(marker)+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(fake, 0o755|os.ModeSetuid); err != nil {
		t.Skipf("cannot set setuid bit in this environment: %v", err)
	}
	m.BashPath = fake
	res, err = m.Run(context.Background(), RunRequest{Command: "true"})
	if err == nil || res.Outcome != OutcomeFailed || res.Reason != ReasonShellUnavail {
		t.Fatalf("setuid bash result=%+v err=%v", res, err)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("setuid shell was executed: %v", statErr)
	}
	entries, _, herr := m.History(10)
	if herr != nil || len(entries) == 0 || entries[0].Outcome != OutcomeFailed || entries[0].Reason != ReasonShellUnavail {
		t.Fatalf("shell failure history = %+v err=%v", entries, herr)
	}
}

func TestRunEmptyCommandRefused(t *testing.T) {
	m := New(t.TempDir())
	enableForTest(t, m)
	res, err := m.Run(context.Background(), RunRequest{Command: "   "})
	if err == nil || res.Outcome != OutcomeRefused || res.Reason != ReasonEmptyCommand {
		t.Fatalf("empty command result=%+v err=%v", res, err)
	}
	entries, _, herr := m.History(10)
	if herr != nil || len(entries) != 1 || entries[0].Reason != ReasonEmptyCommand {
		t.Fatalf("empty refusal history=%+v err=%v", entries, herr)
	}
}

func TestRunHistoryPermissionErrorFailsClosed(t *testing.T) {
	root := t.TempDir()
	m := New(root)
	enableForTest(t, m)
	marker := filepath.Join(root, "perm-marker")
	// Create history then make it insecure; run must refuse before executing.
	if _, err := m.Run(context.Background(), RunRequest{Command: "true"}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(m.historyPath(), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := m.Run(context.Background(), RunRequest{Command: "touch " + shellQuote(marker)})
	if err == nil || res.Outcome != OutcomeRefused || res.Reason != ReasonAuditAvailable {
		t.Fatalf("insecure history result=%+v err=%v", res, err)
	}
	if _, statErr := os.Stat(marker); !os.IsNotExist(statErr) {
		t.Fatalf("command ran with insecure history: %v", statErr)
	}
	info, statErr := os.Stat(m.historyPath())
	if statErr != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("preflight modified insecure history: info=%v err=%v", info, statErr)
	}
}
