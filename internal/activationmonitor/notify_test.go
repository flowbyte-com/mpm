package activationmonitor

import (
	"context"
	"net"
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

func TestDesktopSessionAvailableRejectsHeadlessUserBus(t *testing.T) {
	runDir := t.TempDir()
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: filepath.Join(runDir, "bus"), Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+filepath.Join(runDir, "bus"))
	t.Setenv("XDG_RUNTIME_DIR", runDir)
	if DesktopSessionAvailable() {
		t.Fatal("headless user session with only a session bus was treated as a desktop session")
	}

	t.Setenv("DISPLAY", ":99")
	if !DesktopSessionAvailable() {
		t.Fatal("graphical session with session bus was not treated as available")
	}
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "wayland-0")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "")
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())
	if DesktopSessionAvailable() {
		t.Fatal("WAYLAND_DISPLAY without a reachable session bus was treated as available")
	}

	var called int
	n := SessionAwareNotifier{Inner: notifierFunc(func(context.Context, Event) error {
		called++
		return nil
	})}
	if err := n.Notify(context.Background(), Event{Kind: "report"}); err != nil {
		t.Fatal(err)
	}
	if called != 0 {
		t.Fatalf("headless SessionAwareNotifier invoked inner notifier %d times", called)
	}
}

type notifierFunc func(context.Context, Event) error

func (f notifierFunc) Notify(ctx context.Context, ev Event) error { return f(ctx, ev) }

func TestNotifySendSanitizesAndBounds(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "notify.log")
	t.Setenv("MPM_NOTIFY_LOG", logPath)
	path := writeNotifyScript(t, `printf '%s\n' "$@" > "$MPM_NOTIFY_LOG"`+"\n")
	n := &NotifySend{Path: path, Timeout: 2 * time.Second}
	ev := Event{
		Kind:      "launch",
		Agent:     `charlie sk-1234567890abcdef Bearer abcdefghijklmnop`,
		State:     `running password = "notify spaced secret"`,
		SessionID: `ses_notify {"password":"notifyjsonsecret","token":"notifytoksecret"}`,
	}
	if err := n.Notify(context.Background(), ev); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	if !strings.Contains(got, "MPM Activation Monitor") || !strings.Contains(got, "MPM agent launched: charlie") {
		t.Fatalf("notify args missing app/title:\n%s", got)
	}
	for _, secret := range []string{
		"sk-1234567890abcdef", "abcdefghijklmnop",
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

func TestNotifySendStructuredMetadataOnly(t *testing.T) {
	logPath := filepath.Join(t.TempDir(), "notify.log")
	t.Setenv("MPM_NOTIFY_LOG", logPath)
	path := writeNotifyScript(t, `printf '%s\n' "$@" > "$MPM_NOTIFY_LOG"`+"\n")
	n := &NotifySend{Path: path, Timeout: 2 * time.Second}
	ev := Event{
		Kind:      "report",
		Title:     "FREE_FORM_TITLE_SHOULD_NOT_SEND",
		Body:      "FREE_FORM_BODY_SHOULD_NOT_SEND subject=subjectsecret reference=https://e.test/x?signature=refsecret",
		Sender:    "charlie",
		Recipient: "omega",
		ReportID:  "msg-report-id-only",
	}
	if err := n.Notify(context.Background(), ev); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	if !strings.Contains(got, "Agent report from charlie") ||
		!strings.Contains(got, "from charlie to omega") {
		t.Fatalf("structured report metadata missing:\n%s", got)
	}
	for _, excluded := range []string{
		"FREE_FORM_TITLE_SHOULD_NOT_SEND", "FREE_FORM_BODY_SHOULD_NOT_SEND",
		"subjectsecret", "refsecret", "msg-report-id-only",
	} {
		if strings.Contains(got, excluded) {
			t.Fatalf("notify leaked excluded/free-form data %q:\n%s", excluded, got)
		}
	}

	// Unknown/free-form events fail closed to generic structured text.
	logPath2 := filepath.Join(t.TempDir(), "notify2.log")
	t.Setenv("MPM_NOTIFY_LOG", logPath2)
	if err := n.Notify(context.Background(), Event{
		Kind:  "custom",
		Title: "UNKNOWN_TITLE secret=titleleak",
		Body:  "UNKNOWN_BODY subject=bodyleak",
	}); err != nil {
		t.Fatalf("Notify unknown: %v", err)
	}
	raw2, err := os.ReadFile(logPath2)
	if err != nil {
		t.Fatal(err)
	}
	got2 := string(raw2)
	if strings.Contains(got2, "UNKNOWN_") || strings.Contains(got2, "titleleak") || strings.Contains(got2, "bodyleak") {
		t.Fatalf("unknown free-form event leaked:\n%s", got2)
	}
	if !strings.Contains(got2, "MPM activation monitor") || !strings.Contains(got2, "activation update") {
		t.Fatalf("unknown event missing generic fallback:\n%s", got2)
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
