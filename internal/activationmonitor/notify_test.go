package activationmonitor

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/flowbyte-com/mpm/internal/activationmonitor/testbus"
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

func TestSessionAwareNotifierSkipsHeadlessAndResumesOnLaterAvailability(t *testing.T) {
	bus := testbus.Start(t, false)
	t.Setenv("DISPLAY", "")
	t.Setenv("WAYLAND_DISPLAY", "")
	t.Setenv("DBUS_SESSION_BUS_ADDRESS", "unix:path="+bus.Path)
	t.Setenv("XDG_RUNTIME_DIR", t.TempDir())

	var delivered []string
	inner := notifierFunc(func(_ context.Context, ev Event) error {
		delivered = append(delivered, ev.ReportID)
		return nil
	})
	var diag bytes.Buffer
	n := &SessionAwareNotifier{Inner: inner, ErrOut: &diag}

	// Pre-login: the user bus exists but has no notification service owner.
	if err := n.Notify(context.Background(), Event{Kind: "report", ReportID: "before-login"}); err != nil {
		t.Fatalf("headless skip returned error: %v", err)
	}
	if len(delivered) != 0 {
		t.Fatalf("headless notifier delivered %v", delivered)
	}
	if !strings.Contains(diag.String(), "desktop notification skipped") ||
		!strings.Contains(diag.String(), "not available on the user session bus") {
		t.Fatalf("missing honest unavailable diagnostic: %q", diag.String())
	}
	if strings.Contains(strings.ToLower(diag.String()), "display confirmed") ||
		strings.Contains(strings.ToLower(diag.String()), "displayed") {
		t.Fatalf("diagnostic overclaimed display confirmation: %q", diag.String())
	}

	// Later desktop login: service owner appears on the same static bus;
	// no process restart or environment change occurs.
	bus.SetOwned(true)
	if err := n.Notify(context.Background(), Event{Kind: "report", ReportID: "after-login"}); err != nil {
		t.Fatalf("available delivery returned error: %v", err)
	}
	if len(delivered) != 1 || delivered[0] != "after-login" {
		t.Fatalf("delivered = %v, want only after-login (no replay of skipped event)", delivered)
	}
	if !strings.Contains(diag.String(), "delivery will resume for new events") {
		t.Fatalf("missing recovery diagnostic: %q", diag.String())
	}
	if strings.Contains(diag.String(), "before-login") {
		t.Fatalf("diagnostic replayed skipped event metadata: %q", diag.String())
	}

	// Disconnect/failure after availability is distinct from intentional skip.
	bus.SetOwned(false)
	if err := n.Notify(context.Background(), Event{Kind: "report", ReportID: "disconnected"}); err != nil {
		t.Fatalf("disconnect skip returned error: %v", err)
	}
	if len(delivered) != 1 {
		t.Fatalf("disconnect delivered %v", delivered)
	}
	bus.SetOwned(true)
	failure := errors.New("notify-send exited unsuccessfully (exit 7)")
	n.Inner = notifierFunc(func(context.Context, Event) error { return failure })
	if err := n.Notify(context.Background(), Event{Kind: "report", ReportID: "delivery-fails"}); err == nil ||
		!strings.Contains(err.Error(), "delivery failed") || errors.Is(err, failure) == false {
		t.Fatalf("delivery failure error = %v", err)
	}
	if strings.Contains(diag.String(), "delivery-fails") {
		t.Fatalf("delivery failure leaked event metadata: %q", diag.String())
	}
	n.Inner = inner
	if err := n.Notify(context.Background(), Event{Kind: "report", ReportID: "after-failure"}); err != nil {
		t.Fatalf("post-failure delivery returned error: %v", err)
	}
	if len(delivered) != 2 || delivered[1] != "after-failure" {
		t.Fatalf("delivered after failure = %v, want no duplicate/replay", delivered)
	}
}

func TestSessionAwareNotifierStartupDiagnosticDoesNotClaimSkip(t *testing.T) {
	var diag bytes.Buffer
	n := &SessionAwareNotifier{
		Probe: func(context.Context) NotificationServiceStatus {
			return NotificationServiceStatus{Reason: "reason-startup"}
		},
		ErrOut: &diag,
	}
	status := n.CheckNow(context.Background())
	if status.Available || status.Reason != "reason-startup" {
		t.Fatalf("CheckNow status = %+v", status)
	}
	if strings.Contains(diag.String(), "skipped") {
		t.Fatalf("startup diagnostic claimed an event was skipped: %q", diag.String())
	}
	if !strings.Contains(diag.String(), "unavailable at startup") ||
		!strings.Contains(diag.String(), "reason-startup") {
		t.Fatalf("missing clear startup diagnostic: %q", diag.String())
	}

	// The first unavailable event still produces its own bounded skip
	// diagnostic after the startup notice.
	if err := n.Notify(context.Background(), Event{Kind: "report", ReportID: "startup-event"}); err != nil {
		t.Fatalf("Notify: %v", err)
	}
	if !strings.Contains(diag.String(), "desktop notification skipped: reason-startup") {
		t.Fatalf("missing first-event skip diagnostic: %q", diag.String())
	}
	if strings.Contains(diag.String(), "startup-event") {
		t.Fatalf("diagnostic leaked event metadata: %q", diag.String())
	}
}

func TestSessionAwareNotifierUnavailableDiagnosticIsRateLimited(t *testing.T) {
	now := time.Unix(1000, 0)
	status := NotificationServiceStatus{Reason: "reason-a"}
	var diag bytes.Buffer
	n := &SessionAwareNotifier{
		Inner: notifierFunc(func(context.Context, Event) error {
			t.Fatal("inner notifier called while unavailable")
			return nil
		}),
		Probe: func(context.Context) NotificationServiceStatus { return status },
		Now:   func() time.Time { return now },
		// Default interval (5m).
		ErrOut: &diag,
	}
	count := func() int { return strings.Count(diag.String(), "desktop notification skipped") }
	for i := 0; i < 5; i++ {
		if err := n.Notify(context.Background(), Event{Kind: "report"}); err != nil {
			t.Fatal(err)
		}
	}
	if count() != 1 {
		t.Fatalf("repeated unavailable diagnostics = %d, want 1: %q", count(), diag.String())
	}
	now = now.Add(time.Minute)
	if err := n.Notify(context.Background(), Event{Kind: "report"}); err != nil {
		t.Fatal(err)
	}
	if count() != 1 {
		t.Fatalf("diagnostic repeated before interval: %q", diag.String())
	}
	now = now.Add(5 * time.Minute)
	if err := n.Notify(context.Background(), Event{Kind: "report"}); err != nil {
		t.Fatal(err)
	}
	if count() != 2 {
		t.Fatalf("diagnostic not repeated after interval: %d %q", count(), diag.String())
	}
	status = NotificationServiceStatus{Reason: "reason-b"}
	if err := n.Notify(context.Background(), Event{Kind: "report"}); err != nil {
		t.Fatal(err)
	}
	if count() != 3 || !strings.Contains(diag.String(), "reason-b") {
		t.Fatalf("reason change not diagnosed immediately: %q", diag.String())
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
