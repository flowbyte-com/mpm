package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/flowbyte-com/mpm/internal/testenv"
)

func TestActivationMonitor349BoundedOnceAndHistoryOnDemand(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := orientWorkspace(t, monitorTestProject)
	db := monitorOpenDB(t, ws)
	now := time.Now().Unix()
	for i := 0; i < 18; i++ {
		state := "succeeded"
		if i%3 == 1 {
			state = "failed"
		}
		monitorSeedAttempt(t, db, monitorTestProject, fmt.Sprintf("agent-%02d", i), state, state,
			fmt.Sprintf("ses_349_%02d", i), "provider/model-349", "default", now-int64((i+1)*60))
	}
	for i := 0; i < 20; i++ {
		monitorSeedReport(t, db, monitorTestProject, "bravo", "omega",
			fmt.Sprintf("status %02d", i), "body must never appear", now-int64((i+1)*5))
	}
	secret := "sk-349-cli-secret-1234567890"
	opencode := monitorWriteFakeOpencode(t, `{"data":[{"type":"assistant","content":[{"type":"text","text":"historical progress `+secret+`"}]},{"type":"user","text":"user prompt secret"}]}`)
	before := monitorDBDigest(t, ws)
	env := monitorOrientEnv(t, ws, "/usr/bin:/bin:/usr/local/go/bin", "MPM_OPENCODE_BIN="+opencode)

	humanOut, humanErr, code := orientRun(t, ws, env, "activation", "monitor", "--once")
	if code != 0 {
		t.Fatalf("monitor --once: rc=%d out=%s err=%s", code, humanOut, humanErr)
	}
	for _, want := range []string{
		"MPM activation monitor — read-only",
		"Recently completed sessions: 18",
		"showing latest 5 of 18",
		"Recent agent reports (metadata only; never read or acknowledged): 20",
		"showing latest 5 of 20 metadata rows",
		"historical output excerpts: not queried by default",
	} {
		if !strings.Contains(humanOut, want) {
			t.Errorf("bounded --once output missing %q:\n%s", want, humanOut)
		}
	}
	if strings.Contains(humanOut, secret) || strings.Contains(humanOut, "body must never appear") ||
		strings.Contains(humanOut, "\x1b[") {
		t.Fatalf("bounded --once leaked content/escapes:\n%s", humanOut)
	}
	if len(humanOut) > 6000 || len(strings.Split(strings.TrimRight(humanOut, "\n"), "\n")) > 80 {
		t.Fatalf("bounded --once too large: %d bytes, %d lines", len(humanOut), len(strings.Split(humanOut, "\n")))
	}
	afterHuman := monitorDBDigest(t, ws)
	if before != afterHuman {
		t.Fatalf("monitor --once mutated database state")
	}

	jsonOut, jsonErr, code := orientRun(t, ws, env, "activation", "monitor", "--once", "--json")
	if code != 0 {
		t.Fatalf("monitor --once --json: rc=%d out=%s err=%s", code, jsonOut, jsonErr)
	}
	doc := orientJSON(t, jsonOut)
	recent := doc["recent_sessions"].([]interface{})
	if len(recent) != 18 {
		t.Fatalf("json recent_sessions = %d, want 18", len(recent))
	}
	first := recent[0].(map[string]interface{})
	if first["elapsed"] != "not recorded" || first["elapsed_status"] != "completion_time_not_recorded" {
		t.Fatalf("json terminal elapsed semantics = %+v", first)
	}
	if out, ok := first["output"].(map[string]interface{}); !ok || out["status"] != "not_collected" {
		t.Fatalf("json default recent output = %+v", first["output"])
	}
	if doc["history"] != nil {
		t.Fatalf("json default unexpectedly included history: %v", doc["history"])
	}
	if strings.Contains(jsonOut, secret) || strings.Contains(jsonOut, "\x1b[") {
		t.Fatalf("json --once leaked content/escape: %s", jsonOut)
	}

	histJSON, histErr, code := orientRun(t, ws, env, "activation", "monitor", "--once", "--json", "--history")
	if code != 0 {
		t.Fatalf("monitor --once --json --history: rc=%d out=%s err=%s", code, histJSON, histErr)
	}
	hDoc := orientJSON(t, histJSON)
	historyObj, ok := hDoc["history"].(map[string]interface{})
	if !ok || historyObj == nil {
		t.Fatalf("json --history missing history object: %v", hDoc["history"])
	}
	hSessions := historyObj["sessions"].([]interface{})
	if len(hSessions) != 3 || historyObj["total_recent_sessions"] != float64(18) || historyObj["truncated"] != true {
		t.Fatalf("json history = %+v", historyObj)
	}
	firstHist := hSessions[0].(map[string]interface{})
	hOut := firstHist["output"].(map[string]interface{})
	if hOut["status"] != "available" || hOut["redacted"] != true {
		t.Fatalf("json history output = %+v", hOut)
	}
	if strings.Contains(histJSON, secret) || strings.Contains(histJSON, "\x1b[") {
		t.Fatalf("json --history leaked content/escape: %s", histJSON)
	}

	histHuman, histHumanErr, code := orientRun(t, ws, env, "activation", "monitor", "--once", "--history")
	if code != 0 {
		t.Fatalf("monitor --once --history: rc=%d out=%s err=%s", code, histHuman, histHumanErr)
	}
	if !strings.Contains(histHuman, "Historical output excerpts (on demand): 3 of 18 recent sessions") ||
		strings.Contains(histHuman, secret) || strings.Contains(histHuman, "\x1b[") {
		t.Fatalf("human --history output = %s", histHuman)
	}

	if after := monitorDBDigest(t, ws); before != after {
		t.Fatalf("monitor history/once mutated database state")
	}

	helpOut, helpErr, code := orientRun(t, ws, nil, "activation", "--help")
	if code != 0 {
		t.Fatalf("activation --help rc=%d err=%s", code, helpErr)
	}
	for _, want := range []string{"--history", "dashboard", "single-instance", "deduplicated"} {
		if !strings.Contains(helpOut, want) {
			t.Errorf("activation help missing %q:\n%s", want, helpOut)
		}
	}
}

func TestActivationMonitor349SingleObserverAndNoReplayOnReopen(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := orientWorkspace(t, monitorTestProject)
	db := monitorOpenDB(t, ws)
	now := time.Now().Unix()
	monitorSeedAttempt(t, db, monitorTestProject, "alpha", "running", "running",
		"ses_349_lock_baseline", "provider/base", "default", now-30)
	fakePath := t.TempDir()
	notifyLog := filepath.Join(t.TempDir(), "notify.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"$MPM_TEST_NOTIFY_LOG\"\nprintf '%s\\n' '---' >> \"$MPM_TEST_NOTIFY_LOG\"\n"
	if err := os.WriteFile(filepath.Join(fakePath, "notify-send"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	runDir := t.TempDir()
	env := append(testenv.WithExtra(t,
		"MPM_WORKSPACE="+ws,
		"MPM_SCHEDULER_DISABLED=1",
		"MPM_LOG=error",
		"XDG_RUNTIME_DIR="+runDir,
	), monitorEnvExtras(fakePath+":/usr/bin:/bin:/usr/local/go/bin", "MPM_TEST_NOTIFY_LOG="+notifyLog)...)
	startObserver := func() (*exec.Cmd, *bufio.Scanner, *monitorLineCapture, chan error) {
		cmd := exec.Command(mpmBin, "activation", "monitor", "--notify")
		cmd.Env = env
		stdout, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		cmd.Stderr = &strings.Builder{}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		lines := &monitorLineCapture{}
		scan := bufio.NewScanner(stdout)
		done := make(chan error, 1)
		go func() {
			for scan.Scan() {
				lines.add(scan.Text())
			}
			done <- scan.Err()
		}()
		return cmd, scan, lines, done
	}
	first, _, firstLines, firstScanDone := startObserver()
	firstStopped := false
	t.Cleanup(func() {
		if !firstStopped && first.Process != nil {
			_ = first.Process.Kill()
		}
	})
	monitorWaitFor(t, "first observer startup", 5*time.Second, func() bool {
		return strings.Contains(firstLines.text(), "ses_349_lock_baseline")
	})

	// A second observer for the same database scope must fail closed before
	// starting a duplicate notification loop.
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	second := exec.CommandContext(ctx, mpmBin, "activation", "monitor", "--notify")
	second.Env = env
	secondOut, secondErr := second.CombinedOutput()
	if secondErr == nil {
		t.Fatalf("duplicate observer unexpectedly succeeded:\n%s", secondOut)
	}
	if !strings.Contains(string(secondOut), "another notification observer is already running") {
		t.Fatalf("duplicate observer error = %v output=%s", secondErr, secondOut)
	}
	if strings.Contains(firstLines.text(), "second observer") {
		t.Fatalf("unexpected output: %s", firstLines.text())
	}

	// Clean shutdown of the first observer.
	if err := first.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("signal first observer: %v", err)
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- first.Wait() }()
	select {
	case err := <-waitCh:
		firstStopped = true
		if err != nil {
			t.Fatalf("first observer exit: %v lines=%s", err, firstLines.text())
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("first observer did not exit on SIGINT")
	}
	<-firstScanDone

	// Reopen a fresh observer: baseline state must be silent (no replay of
	// existing history or startup notifications).
	reopened, _, reopenedLines, reopenedDone := startObserver()
	reopenedStopped := false
	t.Cleanup(func() {
		if !reopenedStopped && reopened.Process != nil {
			_ = reopened.Process.Kill()
		}
	})
	monitorWaitFor(t, "reopened observer startup", 5*time.Second, func() bool {
		return strings.Contains(reopenedLines.text(), "ses_349_lock_baseline")
	})
	if log := monitorReadFile(notifyLog); strings.Contains(log, "ses_349_lock_baseline") ||
		strings.Contains(log, "MPM agent launched") {
		t.Fatalf("reopened observer replayed notifications:\n%s", log)
	}
	if err := reopened.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("signal reopened observer: %v", err)
	}
	reopenWait := make(chan error, 1)
	go func() { reopenWait <- reopened.Wait() }()
	select {
	case err := <-reopenWait:
		reopenedStopped = true
		if err != nil {
			t.Fatalf("reopened observer exit: %v lines=%s", err, reopenedLines.text())
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("reopened observer did not exit on SIGINT")
	}
	<-reopenedDone
}

func TestActivationMonitor349TTYDashboardBoundedAndHistoryKey(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := orientWorkspace(t, monitorTestProject)
	db := monitorOpenDB(t, ws)
	now := time.Now().Unix()
	for i := 0; i < 18; i++ {
		monitorSeedAttempt(t, db, monitorTestProject, fmt.Sprintf("agent-%02d", i), "succeeded", "succeeded",
			fmt.Sprintf("ses_tty_%02d", i), "provider/model-tty", "default", now-int64((i+1)*60))
	}
	for i := 0; i < 20; i++ {
		monitorSeedReport(t, db, monitorTestProject, "bravo", "omega",
			fmt.Sprintf("status %02d", i), "body must never appear", now-int64((i+1)*5))
	}
	secret := "sk-tty-history-secret-1234567890"
	opencode := monitorWriteFakeOpencode(t, `{"data":[{"type":"assistant","content":[{"type":"text","text":"tty history `+secret+`"}]}]}`)
	env := append(testenv.WithExtra(t, "MPM_WORKSPACE="+ws, "MPM_SCHEDULER_DISABLED=1", "MPM_LOG=error", "TERM=xterm-256color", "NO_COLOR=1"),
		monitorEnvExtras("/usr/bin:/bin:/usr/local/go/bin", "MPM_OPENCODE_BIN="+opencode)...)

	cmd := exec.Command(mpmBin, "activation", "monitor")
	cmd.Env = env
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 24, Cols: 100})
	if err != nil {
		t.Skipf("pseudo-terminal unavailable: %v", err)
	}
	defer ptmx.Close()
	var mu sync.Mutex
	var screen strings.Builder
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		buf := make([]byte, 4096)
		for {
			n, err := ptmx.Read(buf)
			if n > 0 {
				chunk := string(buf[:n])
				mu.Lock()
				screen.WriteString(chunk)
				mu.Unlock()
				// Answer the terminal capability queries bubbletea/lipgloss
				// send at startup so the PTY behaves like a real terminal.
				if strings.Contains(chunk, "\x1b[6n") {
					_, _ = ptmx.Write([]byte("\x1b[1;1R"))
				}
				if strings.Contains(chunk, "\x1b]11;?") {
					_, _ = ptmx.Write([]byte("\x1b]11;rgb:0000/0000/0000\x1b\\"))
				}
			}
			if err != nil {
				return
			}
		}
	}()
	view := func() string {
		mu.Lock()
		defer mu.Unlock()
		return screen.String()
	}
	wait := func(label string, timeout time.Duration, cond func(string) bool) string {
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			if s := view(); cond(s) {
				return s
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s; view=%q", label, view())
		return ""
	}
	wait("dashboard render", 5*time.Second, func(s string) bool {
		return strings.Contains(s, "MPM activation dashboard — read-only") && strings.Contains(s, "Active agents: 0")
	})
	startup := view()
	if strings.Contains(startup, secret) || strings.Contains(startup, "ses_tty_17") {
		t.Fatalf("dashboard startup leaked secret or unrequested history: %q", startup)
	}
	if _, err := ptmx.Write([]byte("h")); err != nil {
		t.Fatalf("press h: %v", err)
	}
	hist := wait("dashboard history", 5*time.Second, func(s string) bool {
		return strings.Contains(s, "Historical excerpts (on demand): 3 of 18") && strings.Contains(s, "tty history")
	})
	if strings.Contains(hist, secret) {
		t.Fatalf("dashboard history leaked secret: %q", hist)
	}
	if _, err := ptmx.Write([]byte("q")); err != nil {
		t.Fatalf("press q: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("dashboard exit: %v", err)
		}
	case <-time.After(4 * time.Second):
		t.Fatalf("dashboard did not exit on q: %q", view())
	}
	<-readDone
}

func TestActivationMonitor349TTYNotifyRemainsObserver(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := orientWorkspace(t, monitorTestProject)
	db := monitorOpenDB(t, ws)
	now := time.Now().Unix()
	monitorSeedAttempt(t, db, monitorTestProject, "alpha", "running", "running",
		"ses_349_tty_notify_baseline", "provider/base", "default", now-30)
	fakePath := t.TempDir()
	notifyLog := filepath.Join(t.TempDir(), "notify.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"$MPM_TEST_NOTIFY_LOG\"\nprintf '%s\\n' '---' >> \"$MPM_TEST_NOTIFY_LOG\"\n"
	if err := os.WriteFile(filepath.Join(fakePath, "notify-send"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	runDir := t.TempDir()
	env := append(testenv.WithExtra(t,
		"MPM_WORKSPACE="+ws,
		"MPM_SCHEDULER_DISABLED=1",
		"MPM_LOG=error",
		"TERM=xterm-256color",
		"NO_COLOR=1",
		"XDG_RUNTIME_DIR="+runDir,
	), monitorEnvExtras(fakePath+":/usr/bin:/bin:/usr/local/go/bin", "MPM_TEST_NOTIFY_LOG="+notifyLog)...)

	cmd := exec.Command(mpmBin, "activation", "monitor", "--notify")
	cmd.Env = env
	ptmx, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: 24, Cols: 100})
	if err != nil {
		t.Skipf("pseudo-terminal unavailable: %v", err)
	}
	defer ptmx.Close()
	var mu sync.Mutex
	var screen strings.Builder
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		buf := make([]byte, 4096)
		for {
			n, readErr := ptmx.Read(buf)
			if n > 0 {
				chunk := string(buf[:n])
				mu.Lock()
				screen.WriteString(chunk)
				mu.Unlock()
				// Answer package-level terminal capability queries so the PTY
				// behaves like a real terminal before the observer starts.
				if strings.Contains(chunk, "\x1b[6n") {
					_, _ = ptmx.Write([]byte("\x1b[1;1R"))
				}
				if strings.Contains(chunk, "\x1b]11;?") {
					_, _ = ptmx.Write([]byte("\x1b]11;rgb:0000/0000/0000\x1b\\"))
				}
			}
			if readErr != nil {
				return
			}
		}
	}()
	view := func() string {
		mu.Lock()
		defer mu.Unlock()
		return screen.String()
	}
	wait := func(label string, timeout time.Duration, cond func(string) bool) string {
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			if s := view(); cond(s) {
				return s
			}
			time.Sleep(15 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s; view=%q", label, view())
		return ""
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	exited := false
	t.Cleanup(func() {
		if !exited && cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})
	startup := wait("TTY observer startup", 5*time.Second, func(s string) bool {
		return strings.Contains(s, "MPM activation monitor — read-only") &&
			strings.Contains(s, "ses_349_tty_notify_baseline")
	})
	if strings.Contains(startup, "MPM activation dashboard") || strings.Contains(startup, "\x1b[?1049h") {
		t.Fatalf("TTY --notify entered the dashboard:\n%q", startup)
	}
	if log := monitorReadFile(notifyLog); strings.Contains(log, "ses_349_tty_notify_baseline") ||
		strings.Contains(log, "MPM agent launched") {
		t.Fatalf("TTY --notify replayed baseline notifications:\n%s", log)
	}
	// The dashboard quit key must not stop the independent observer.
	if _, err := ptmx.Write([]byte("q")); err != nil {
		t.Fatalf("write q: %v", err)
	}
	select {
	case err := <-done:
		exited = true
		t.Fatalf("TTY --notify exited on q: %v view=%q", err, view())
	case <-time.After(500 * time.Millisecond):
	}
	monitorSeedReport(t, db, monitorTestProject, "charlie", "omega", "TTY report", "body", time.Now().Unix())
	monitorWaitFor(t, "TTY observer report notification", 5*time.Second, func() bool {
		return strings.Contains(monitorReadFile(notifyLog), "Agent report from charlie")
	})
	wait("TTY observer transition", 5*time.Second, func(s string) bool {
		return strings.Contains(s, "transition: report from=charlie to=omega")
	})
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("signal TTY observer: %v", err)
	}
	select {
	case err := <-done:
		exited = true
		if err != nil {
			t.Fatalf("TTY observer exit: %v view=%q", err, view())
		}
	case <-time.After(4 * time.Second):
		t.Fatalf("TTY observer did not exit on SIGINT: %q", view())
	}
	<-readDone
}
