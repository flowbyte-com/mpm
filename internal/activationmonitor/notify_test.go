package activationmonitor

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeNotifyScript(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "notify-send")
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+body), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestNewNotifySendUnavailableIsClear(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	if _, err := NewNotifySend(); err == nil || !strings.Contains(err.Error(), "notify-send") ||
		!strings.Contains(err.Error(), "unavailable") {
		t.Fatalf("missing notify-send error = %v", err)
	}
}

func TestNotifySendSanitizesAndBounds(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "notify.log")
	t.Setenv("MPM_NOTIFY_LOG", logPath)
	path := writeNotifyScript(t, `printf '%s\n' "$@" > "$MPM_NOTIFY_LOG"`+"\n")
	n := &NotifySend{Path: path, Timeout: 2 * time.Second}
	ev := Event{
		Title: "Agent report from charlie",
		Body:  `from charlie to omega: sk-1234567890abcdef · Bearer abcdefghijklmnop · {"password":"notifyjsonsecret","token":"notifytoksecret"} · password = "notify spaced secret"`,
	}
	if err := n.Notify(context.Background(), ev); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	if !strings.Contains(got, "MPM Activation Monitor") || !strings.Contains(got, "Agent report from charlie") {
		t.Fatalf("notify args missing app/title:\n%s", got)
	}
	for _, secret := range []string{
		"sk-1234567890abcdef", "Bearer abcdefghijklmnop",
		"notifyjsonsecret", "notifytoksecret", "notify spaced secret",
	} {
		if strings.Contains(got, secret) {
			t.Fatalf("notify body leaked %q:\n%s", secret, got)
		}
	}
	if !strings.Contains(got, "[REDACTED]") {
		t.Fatalf("notify body has no redaction marker:\n%s", got)
	}
}

func TestNotifySendFailureAndTimeoutAreBounded(t *testing.T) {
	path := writeNotifyScript(t, "echo sk-leak >&2\nexit 7\n")
	n := &NotifySend{Path: path, Timeout: 2 * time.Second}
	err := n.Notify(context.Background(), Event{Title: "t", Body: "b"})
	if err == nil || !strings.Contains(err.Error(), "exit 7") || strings.Contains(err.Error(), "sk-leak") {
		t.Fatalf("exit failure error = %v", err)
	}
	slow := writeNotifyScript(t, "sleep 2\n")
	n = &NotifySend{Path: slow, Timeout: 100 * time.Millisecond}
	start := time.Now()
	err = n.Notify(context.Background(), Event{Title: "t", Body: "b"})
	if err == nil || !strings.Contains(err.Error(), "timed out") || time.Since(start) > time.Second {
		t.Fatalf("timeout error=%v elapsed=%s", err, time.Since(start))
	}
}
