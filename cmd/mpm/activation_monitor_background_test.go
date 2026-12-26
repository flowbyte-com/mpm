package main

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/flowbyte-com/mpm/internal/testenv"
)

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

	// Background mode rejects interactive/notification combinations.
	for _, args := range [][]string{
		{"activation", "monitor", "--background", "--once"},
		{"activation", "monitor", "--background", "--notify"},
	} {
		cmd := exec.Command(mpmBin, args...)
		cmd.Env = testenv.WithExtra(t,
			"MPM_WORKSPACE="+ws, "MPM_SCHEDULER_DISABLED=1", "MPM_LOG=error",
			"PATH=/usr/bin:/bin:/usr/local/go/bin",
			"MPM_OPENCODE_BIN=/nonexistent-opencode-binary-for-tests",
			"XDG_RUNTIME_DIR="+runDir, "TERM=xterm-256color", "NO_COLOR=1",
		)
		out, err := cmd.CombinedOutput()
		if err == nil {
			t.Fatalf("%v unexpectedly succeeded: %s", args, out)
		}
		if !strings.Contains(string(out), "omit --once and --notify") {
			t.Fatalf("%v refusal missing actionable message: %s", args, out)
		}
	}

	before := monitorDBDigest(t, ws)
	cmd := exec.Command(mpmBin, "activation", "monitor", "--background")
	cmd.Env = testenv.WithExtra(t,
		"MPM_WORKSPACE="+ws, "MPM_SCHEDULER_DISABLED=1", "MPM_LOG=error",
		"PATH=/usr/bin:/bin:/usr/local/go/bin",
		"MPM_OPENCODE_BIN=/nonexistent-opencode-binary-for-tests",
		"XDG_RUNTIME_DIR="+runDir, "TERM=xterm-256color", "NO_COLOR=1",
	)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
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

	// A second background instance for the same database must fail closed
	// before starting a duplicate observer (systemd singleton + observer lock).
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	second := exec.CommandContext(ctx, mpmBin, "activation", "monitor", "--background")
	second.Env = testenv.WithExtra(t,
		"MPM_WORKSPACE="+ws, "MPM_SCHEDULER_DISABLED=1", "MPM_LOG=error",
		"PATH=/usr/bin:/bin:/usr/local/go/bin",
		"MPM_OPENCODE_BIN=/nonexistent-opencode-binary-for-tests",
		"XDG_RUNTIME_DIR="+runDir, "TERM=xterm-256color", "NO_COLOR=1",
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
