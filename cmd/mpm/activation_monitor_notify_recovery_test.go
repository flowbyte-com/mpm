package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/flowbyte-com/mpm/internal/activationmonitor/testbus"
	"github.com/flowbyte-com/mpm/internal/testenv"
)

func TestActivationMonitorBackgroundNotifyRecoversAfterDesktopServiceAppears(t *testing.T) {
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	ws := orientWorkspace(t, monitorTestProject)
	db := monitorOpenDB(t, ws)
	now := time.Now().Unix()
	monitorSeedAttempt(t, db, monitorTestProject, "alpha", "running", "running",
		"ses_399_login_baseline", "provider/base", "default", now-30)
	runDir := t.TempDir()
	fakePath := t.TempDir()
	notifyLog := filepath.Join(t.TempDir(), "notify.log")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >> \"$MPM_TEST_NOTIFY_LOG\"\nprintf '%s\\n' '---' >> \"$MPM_TEST_NOTIFY_LOG\"\n"
	if err := os.WriteFile(filepath.Join(fakePath, "notify-send"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	// The monitor process environment has no DISPLAY or WAYLAND_DISPLAY and
	// only a stable user bus address. The bus starts without a notification
	// service owner, like a pre-login systemd user session.
	bus := testbus.Start(t, false)
	env := append(testenv.WithExtra(t,
		"MPM_WORKSPACE="+ws, "MPM_SCHEDULER_DISABLED=1", "MPM_LOG=error",
		"XDG_RUNTIME_DIR="+runDir, "TERM=xterm-256color", "NO_COLOR=1",
		"DISPLAY=", "WAYLAND_DISPLAY=",
		"DBUS_SESSION_BUS_ADDRESS=unix:path="+bus.Path,
		"MPM_TEST_NOTIFY_LOG="+notifyLog,
	), monitorEnvExtras(fakePath+":/usr/bin:/bin:/usr/local/go/bin")...)
	p := monitorStartLive(t, env, "activation", "monitor", "--background", "--notify", "--json")
	p.waitFor(t, "background baseline", 5*time.Second, func() bool {
		return strings.Contains(p.lines.text(), "ses_399_login_baseline")
	})

	// A new event before login is intentionally skipped with a bounded
	// diagnostic and is not replayed later.
	preReport := monitorSeedReport(t, db, monitorTestProject, "charlie", "omega", "pre-login report", "body", time.Now().Unix())
	p.waitFor(t, "pre-login report observed", 5*time.Second, func() bool {
		return strings.Contains(p.lines.text(), preReport)
	})
	p.waitFor(t, "pre-login skip diagnostic", 5*time.Second, func() bool {
		return strings.Contains(p.stderr.String(), "desktop notification skipped") &&
			strings.Contains(p.stderr.String(), "not available on the user session bus")
	})
	if got := monitorReadFile(notifyLog); strings.Contains(got, "Agent report from charlie") {
		t.Fatalf("pre-login report was delivered while service unavailable:\n%s", got)
	}

	// Desktop login later registers the notification service owner on the
	// existing bus. No monitor restart and no environment change occurs.
	bus.SetOwned(true)
	postReport := monitorSeedReport(t, db, monitorTestProject, "delta", "omega", "post-login report", "body", time.Now().Unix())
	p.waitFor(t, "post-login report observed", 5*time.Second, func() bool {
		return strings.Contains(p.lines.text(), postReport)
	})
	p.waitFor(t, "post-login notification restored", 5*time.Second, func() bool {
		return strings.Contains(monitorReadFile(notifyLog), "Agent report from delta")
	})
	if got := monitorReadFile(notifyLog); strings.Contains(got, "Agent report from charlie") {
		t.Fatalf("skipped pre-login report was replayed after recovery:\n%s", got)
	}
	if !strings.Contains(p.stderr.String(), "delivery will resume for new events") {
		t.Fatalf("missing recovery diagnostic: %q", p.stderr.String())
	}

	// A later unrelated reconcile must not duplicate the already-delivered
	// notification, and a newer event still notifies once.
	thirdReport := monitorSeedReport(t, db, monitorTestProject, "echo", "omega", "later report", "body", time.Now().Unix())
	p.waitFor(t, "later report observed", 5*time.Second, func() bool {
		return strings.Contains(p.lines.text(), thirdReport)
	})
	p.waitFor(t, "later notification delivered", 5*time.Second, func() bool {
		return strings.Contains(monitorReadFile(notifyLog), "Agent report from echo")
	})
	if got := monitorReadFile(notifyLog); strings.Count(got, "Agent report from delta") != 1 {
		t.Fatalf("post-login notification duplicated or missing:\n%s", got)
	}
	p.alive(t)
	if err := p.stop(t, os.Interrupt); err != nil {
		t.Fatalf("background notify monitor exit: %v", err)
	}
}
