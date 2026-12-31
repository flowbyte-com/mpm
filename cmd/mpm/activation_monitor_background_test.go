package main

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/flowbyte-com/mpm/internal/activationmonitor/testbus"
	"github.com/flowbyte-com/mpm/internal/testenv"
)

type lockedTestBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *lockedTestBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedTestBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func TestActivationMonitorBackgroundServiceNonInteractiveSingleInstanceReadOnly(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := orientWorkspace(t, monitorTestProject)
	db := monitorOpenDB(t, ws)
	now := time.Now().Unix()
	monitorSeedAttempt(t, db, monitorTestProject, "alpha", "running", "running",
		"ses_350_background_baseline", "provider/base", "default", now-30)
	runDir := t.TempDir()

	// Background mode rejects --once; --notify is allowed for automatic
	// desktop notifications with graceful headless degradation.
	cmd := exec.Command(mpmBin, "activation", "monitor", "--background", "--once")
	cmd.Env = testenv.WithExtra(t,
		"MPM_WORKSPACE="+ws, "MPM_SCHEDULER_DISABLED=1", "MPM_LOG=error",
		"PATH=/usr/bin:/bin:/usr/local/go/bin",
		"MPM_OPENCODE_BIN=/nonexistent-opencode-binary-for-tests",
		"XDG_RUNTIME_DIR="+runDir, "TERM=xterm-256color", "NO_COLOR=1",
	)
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("--background --once unexpectedly succeeded: %s", out)
	}
	if !strings.Contains(string(out), "omit --once") {
		t.Fatalf("--background --once refusal missing actionable message: %s", out)
	}

	emptyPath := t.TempDir()
	before := monitorDBDigest(t, ws)
	cmd = exec.Command(mpmBin, "activation", "monitor", "--background", "--notify")
	cmd.Env = testenv.WithExtra(t,
		"MPM_WORKSPACE="+ws, "MPM_SCHEDULER_DISABLED=1", "MPM_LOG=error",
		"PATH="+emptyPath,
		"MPM_OPENCODE_BIN=/nonexistent-opencode-binary-for-tests",
		"XDG_RUNTIME_DIR="+runDir, "TERM=xterm-256color", "NO_COLOR=1",
		"DISPLAY=", "WAYLAND_DISPLAY=", "DBUS_SESSION_BUS_ADDRESS=",
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr lockedTestBuffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	t.Cleanup(func() {
		if !stopped && cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})
	lines := &monitorLineCapture{}
	scanDone := make(chan struct{})
	go func() {
		defer close(scanDone)
		scan := bufio.NewScanner(stdout)
		for scan.Scan() {
			lines.add(scan.Text())
		}
	}()
	monitorWaitFor(t, "background monitor baseline", 5*time.Second, func() bool {
		text := lines.text()
		return strings.Contains(text, "MPM activation monitor — read-only") &&
			strings.Contains(text, "ses_350_background_baseline")
	}, func() string { return "stdout:\n" + lines.text() + "\nstderr:\n" + stderr.String() })
	if text := lines.text(); strings.Contains(text, "MPM activation dashboard") || strings.Contains(text, "\x1b[?1049h") {
		t.Fatalf("background service entered interactive dashboard: %q", text)
	}
	if !strings.Contains(stderr.String(), "continuing read-only background observer without desktop notifications") {
		t.Fatalf("headless automatic --notify did not degrade gracefully: stderr=%q", stderr.String())
	}

	// A second background instance for the same database must fail closed
	// before starting a duplicate observer (systemd singleton + observer lock).
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	second := exec.CommandContext(ctx, mpmBin, "activation", "monitor", "--background", "--notify")
	second.Env = testenv.WithExtra(t,
		"MPM_WORKSPACE="+ws, "MPM_SCHEDULER_DISABLED=1", "MPM_LOG=error",
		"PATH="+emptyPath,
		"MPM_OPENCODE_BIN=/nonexistent-opencode-binary-for-tests",
		"XDG_RUNTIME_DIR="+runDir, "TERM=xterm-256color", "NO_COLOR=1",
		"DISPLAY=", "WAYLAND_DISPLAY=", "DBUS_SESSION_BUS_ADDRESS=",
	)
	secondOut, secondErr := second.CombinedOutput()
	if secondErr == nil {
		t.Fatalf("duplicate background monitor unexpectedly succeeded:\n%s", secondOut)
	}
	if !strings.Contains(string(secondOut), "another activation monitor instance is already running for this database") {
		t.Fatalf("duplicate background monitor error = %v output=%s", secondErr, secondOut)
	}

	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("signal background monitor: %v", err)
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	select {
	case err := <-waitCh:
		stopped = true
		if err != nil {
			t.Fatalf("background monitor exit: %v stderr=%s", err, stderr.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("background monitor did not exit on SIGINT")
	}
	<-scanDone
	if after := monitorDBDigest(t, ws); before != after {
		t.Fatalf("background monitor mutated database state (read-only violation)")
	}
}

func TestActivationMonitorBackgroundNotifyDeliversWhenSessionAvailable(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := orientWorkspace(t, monitorTestProject)
	db := monitorOpenDB(t, ws)
	now := time.Now().Unix()
	monitorSeedAttempt(t, db, monitorTestProject, "alpha", "running", "running",
		"ses_350_notify_baseline", "provider/base", "default", now-30)
	runDir := t.TempDir()
	fakePath := t.TempDir()
	notifyLog := filepath.Join(t.TempDir(), "notify.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"$MPM_TEST_NOTIFY_LOG\"\nprintf '%s\\n' '---' >> \"$MPM_TEST_NOTIFY_LOG\"\n"
	if err := os.WriteFile(filepath.Join(fakePath, "notify-send"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	bus := testbus.Start(t, true)
	cmd := exec.Command(mpmBin, "activation", "monitor", "--background", "--notify")
	cmd.Env = testenv.WithExtra(t,
		"MPM_WORKSPACE="+ws, "MPM_SCHEDULER_DISABLED=1", "MPM_LOG=error",
		"PATH="+fakePath+":/usr/bin:/bin:/usr/local/go/bin",
		"MPM_OPENCODE_BIN=/nonexistent-opencode-binary-for-tests",
		"XDG_RUNTIME_DIR="+runDir, "TERM=xterm-256color", "NO_COLOR=1",
		"DISPLAY=", "WAYLAND_DISPLAY=",
		"DBUS_SESSION_BUS_ADDRESS=unix:path="+bus.Path,
		"MPM_TEST_NOTIFY_LOG="+notifyLog,
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr lockedTestBuffer
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	stopped := false
	t.Cleanup(func() {
		if !stopped && cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	})
	lines := &monitorLineCapture{}
	scanDone := make(chan struct{})
	go func() {
		defer close(scanDone)
		scan := bufio.NewScanner(stdout)
		for scan.Scan() {
			lines.add(scan.Text())
		}
	}()
	monitorWaitFor(t, "background notify baseline", 5*time.Second, func() bool {
		return strings.Contains(lines.text(), "ses_350_notify_baseline")
	}, func() string { return "stdout:\n" + lines.text() + "\nstderr:\n" + stderr.String() })
	monitorSeedReport(t, db, monitorTestProject, "charlie", "omega", "background notify report", "body", time.Now().Unix())
	monitorWaitFor(t, "background notify delivery", 5*time.Second, func() bool {
		return strings.Contains(monitorReadFile(notifyLog), "Agent report from charlie")
	}, func() string { return "notify log:\n" + monitorReadFile(notifyLog) + "\nstderr:\n" + stderr.String() })
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("signal background notify monitor: %v", err)
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	select {
	case err := <-waitCh:
		stopped = true
		if err != nil {
			t.Fatalf("background notify monitor exit: %v stderr=%s", err, stderr.String())
		}
	case <-time.After(3 * time.Second):
		t.Fatalf("background notify monitor did not exit on SIGINT")
	}
	<-scanDone
}
