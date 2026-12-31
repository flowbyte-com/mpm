package activationmonitor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// Notifier delivers one monitor event to the desktop. Implementations must
// be bounded and must not persist or log raw session content or credentials.
type Notifier interface {
	Notify(ctx context.Context, ev Event) error
}

// NotifySend invokes the Linux desktop `notify-send` executable directly
// (never through a shell). Each call is bounded by Timeout.
type NotifySend struct {
	Path    string
	Timeout time.Duration
}

// DefaultNotificationDiagnosticInterval bounds repeated unavailable-skip
// diagnostics from a long-running background observer.
const DefaultNotificationDiagnosticInterval = 5 * time.Minute

// SessionAwareNotifier wraps a Notifier for background services. On every new
// event it probes the existing user session bus for the desktop notification
// service (see CheckSessionNotificationService), so a monitor started before
// graphical login can deliver notifications once the service appears, without
// a restart or process-environment change. Unavailable is an intentional skip:
// it returns nil, logs a bounded/rate-limited diagnostic, and never fails the
// read-only observer. A delivery failure after the service is detected is
// returned as an error so it stays distinct from a skip. Skipped events are
// not replayed after recovery; only subsequent new events are delivered.
type SessionAwareNotifier struct {
	Inner Notifier
	// Probe overrides the session-bus probe in tests. Nil uses
	// CheckSessionNotificationService.
	Probe func(context.Context) NotificationServiceStatus
	// ErrOut receives bounded diagnostics. Nil discards them.
	ErrOut io.Writer
	// DiagnosticInterval bounds repeated unavailable diagnostics. Zero uses
	// DefaultNotificationDiagnosticInterval.
	DiagnosticInterval time.Duration
	// Now overrides the clock in tests. Nil uses time.Now.
	Now func() time.Time

	mu            sync.Mutex
	seen          bool
	lastAvailable bool
	lastReason    string
	lastDiag      time.Time
}

// CheckNow probes notification-service availability at startup and records a
// startup availability diagnostic without delivering an event. Startup knows
// no event exists yet, so it logs that notifications are unavailable rather
// than claiming an event was skipped; every later event is still re-checked.
func (n *SessionAwareNotifier) CheckNow(ctx context.Context) NotificationServiceStatus {
	if ctx == nil {
		ctx = context.Background()
	}
	status := n.probe(ctx)
	n.record(status, true)
	return status
}

func (n *SessionAwareNotifier) probe(ctx context.Context) NotificationServiceStatus {
	if n.Probe != nil {
		return n.Probe(ctx)
	}
	return CheckSessionNotificationService(ctx)
}

func (n *SessionAwareNotifier) now() time.Time {
	if n.Now != nil {
		return n.Now()
	}
	return time.Now()
}

func (n *SessionAwareNotifier) diagnosticInterval() time.Duration {
	if n.DiagnosticInterval > 0 {
		return n.DiagnosticInterval
	}
	return DefaultNotificationDiagnosticInterval
}

func (n *SessionAwareNotifier) record(status NotificationServiceStatus, startup bool) {
	now := n.now()
	n.mu.Lock()
	defer n.mu.Unlock()
	if status.Available {
		if n.seen && !n.lastAvailable {
			n.logLocked("activation monitor: desktop notification service is available on the user session bus; delivery will resume for new events\n")
		}
		n.seen = true
		n.lastAvailable = true
		n.lastReason = ""
		return
	}
	reason := strings.TrimSpace(status.Reason)
	if reason == "" {
		reason = "desktop notification service is unavailable"
	}
	if startup {
		if !n.seen || n.lastAvailable || reason != n.lastReason {
			n.logLocked("activation monitor: desktop notifications unavailable at startup: %s; continuing read-only observer and re-checking on new events\n", reason)
		}
		// No event has been skipped yet, so leave lastDiag unset; the first
		// unavailable event still gets its own bounded skip diagnostic.
		n.seen = true
		n.lastAvailable = false
		n.lastReason = reason
		return
	}
	if !n.seen || n.lastAvailable || reason != n.lastReason || n.lastDiag.IsZero() ||
		now.Sub(n.lastDiag) >= n.diagnosticInterval() {
		n.logLocked("activation monitor: desktop notification skipped: %s; continuing read-only observer and re-checking on new events\n", reason)
		n.lastDiag = now
	}
	n.seen = true
	n.lastAvailable = false
	n.lastReason = reason
}

func (n *SessionAwareNotifier) logLocked(format string, args ...any) {
	if n.ErrOut == nil {
		return
	}
	_, _ = fmt.Fprintf(n.ErrOut, format, args...)
}

func (n *SessionAwareNotifier) Notify(ctx context.Context, ev Event) error {
	if n == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	status := n.probe(ctx)
	n.record(status, false)
	if !status.Available || n.Inner == nil {
		return nil
	}
	if err := n.Inner.Notify(ctx, ev); err != nil {
		// notify-send completion only proves the child command succeeded or
		// failed; it is not confirmation that a display rendered the
		// notification, so the error stays a delivery failure diagnostic.
		return fmt.Errorf("desktop notification delivery failed: %w", err)
	}
	return nil
}

// NewNotifySend locates notify-send on PATH. A clear error is returned when
// the desktop notification capability is unavailable.
func NewNotifySend() (*NotifySend, error) {
	path, err := exec.LookPath("notify-send")
	if err != nil {
		return nil, fmt.Errorf("desktop notifications unavailable: notify-send not found on PATH")
	}
	return &NotifySend{Path: path, Timeout: 3 * time.Second}, nil
}

// notificationPayload builds the desktop notification strictly from
// structured, safe event metadata. Free-form subject, reference, title/body
// fields and session output are intentionally excluded.
func notificationPayload(ev Event) (title, body string) {
	switch ev.Kind {
	case "launch", "completion", "failure":
		verb := "launched"
		switch ev.Kind {
		case "completion":
			verb = "completed"
		case "failure":
			verb = "failed"
			switch ev.TerminalClass {
			case TerminalClassAmbiguousStale:
				verb = "state ambiguous"
			case TerminalClassConfirmedTimeout:
				verb = "timed out"
			}
		}
		agent := safeLabel(ev.Agent, 64)
		title = "MPM agent " + verb + ": " + agent
		parts := make([]string, 0, 8)
		if strings.TrimSpace(ev.Agent) != "" {
			parts = append(parts, "agent="+safeLabel(ev.Agent, 64))
		}
		if strings.TrimSpace(ev.State) != "" {
			parts = append(parts, "state="+safeLabel(ev.State, 32))
		}
		if strings.TrimSpace(ev.SessionID) != "" {
			parts = append(parts, "session="+safeLabel(ev.SessionID, 128))
		}
		if ev.Kind == "completion" || ev.Kind == "failure" {
			parts = append(parts, "completion_scope="+CompletionScopeNativeOnly, "commissioned_work_verified=false")
			if strings.TrimSpace(ev.TerminalClass) != "" {
				parts = append(parts, "terminal_class="+safeLabel(ev.TerminalClass, 32))
			}
			if strings.TrimSpace(ev.TimeoutStatus) != "" {
				parts = append(parts, "timeout_status="+safeLabel(ev.TimeoutStatus, 32))
			}
			if strings.TrimSpace(ev.TimeoutEvidence) != "" {
				parts = append(parts, "timeout_evidence="+safeLabel(ev.TimeoutEvidence, 128))
			}
		}
		if len(parts) == 0 {
			parts = append(parts, "activation state changed")
		}
		body = strings.Join(parts, " · ")
	case "long_run":
		agent := safeLabel(ev.Agent, 64)
		title = "MPM agent long run: " + agent
		parts := []string{"agent=" + agent}
		if strings.TrimSpace(ev.State) != "" {
			parts = append(parts, "state="+safeLabel(ev.State, 32))
		}
		if strings.TrimSpace(ev.SessionID) != "" {
			parts = append(parts, "session="+safeLabel(ev.SessionID, 128))
		}
		if strings.TrimSpace(ev.Elapsed) != "" {
			parts = append(parts, "elapsed="+safeLabel(ev.Elapsed, 32))
		}
		if strings.TrimSpace(ev.Threshold) != "" {
			parts = append(parts, "threshold="+safeLabel(ev.Threshold, 32))
		}
		parts = append(parts, "session_still_active=true")
		body = strings.Join(parts, " · ")
	case "inactivity":
		agent := safeLabel(ev.Agent, 64)
		title = "MPM agent inactivity: " + agent
		parts := []string{"agent=" + agent}
		if strings.TrimSpace(ev.State) != "" {
			parts = append(parts, "state="+safeLabel(ev.State, 32))
		}
		if strings.TrimSpace(ev.SessionID) != "" {
			parts = append(parts, "session="+safeLabel(ev.SessionID, 128))
		}
		if strings.TrimSpace(ev.Elapsed) != "" {
			parts = append(parts, "inactivity="+safeLabel(ev.Elapsed, 32))
		}
		if strings.TrimSpace(ev.Threshold) != "" {
			parts = append(parts, "threshold="+safeLabel(ev.Threshold, 32))
		}
		parts = append(parts, "telemetry=available", "observed_inactivity=true", "confirmed_hang=false")
		body = strings.Join(parts, " · ")
	case "activity_unknown":
		agent := safeLabel(ev.Agent, 64)
		title = "MPM agent activity unknown: " + agent
		parts := []string{"agent=" + agent}
		if strings.TrimSpace(ev.State) != "" {
			parts = append(parts, "state="+safeLabel(ev.State, 32))
		}
		if strings.TrimSpace(ev.SessionID) != "" {
			parts = append(parts, "session="+safeLabel(ev.SessionID, 128))
		}
		parts = append(parts, "telemetry=unavailable", "observed_inactivity=false")
		if strings.TrimSpace(ev.Elapsed) != "" {
			parts = append(parts, "unknown_for="+safeLabel(ev.Elapsed, 32))
		}
		if strings.TrimSpace(ev.Threshold) != "" {
			parts = append(parts, "threshold="+safeLabel(ev.Threshold, 32))
		}
		parts = append(parts, "confirmed_hang=false")
		body = strings.Join(parts, " · ")
	case "missing_reply":
		agent := safeLabel(ev.Agent, 64)
		title = "MPM agent reply missing: " + agent
		parts := []string{"agent=" + agent}
		if strings.TrimSpace(ev.State) != "" {
			parts = append(parts, "state="+safeLabel(ev.State, 32))
		}
		if strings.TrimSpace(ev.SessionID) != "" {
			parts = append(parts, "session="+safeLabel(ev.SessionID, 128))
		}
		if strings.TrimSpace(ev.Threshold) != "" {
			parts = append(parts, "grace="+safeLabel(ev.Threshold, 32))
		}
		if strings.TrimSpace(ev.MessageID) != "" {
			parts = append(parts, "commission="+safeLabel(ev.MessageID, 64))
		}
		parts = append(parts, "matching_reply=absent", "commissioned_work_verified=false")
		body = strings.Join(parts, " · ")
	case "report":
		sender := safeLabel(ev.Sender, 64)
		recipient := safeLabel(ev.Recipient, 64)
		title = "Agent report from " + sender
		body = "from " + sender + " to " + recipient
	default:
		// Unknown/free-form event kinds fail closed to generic structured text.
		title = "MPM activation monitor"
		body = "activation update"
	}
	sanitizedTitle, _, _ := sanitizeLine(title, 160)
	sanitizedBody, _, _ := sanitizeText(body, 512, false)
	if sanitizedTitle == "" {
		sanitizedTitle = "MPM activation monitor"
	}
	if sanitizedBody == "" {
		sanitizedBody = "activation update"
	}
	return sanitizedTitle, sanitizedBody
}

// Notify sends one structured-metadata event. Free-form Event.Title/Body are
// ignored; the metadata is sanitized and byte-bounded before the child is
// started, and notify-send output is discarded.
func (n *NotifySend) Notify(ctx context.Context, ev Event) error {
	if n == nil || strings.TrimSpace(n.Path) == "" {
		return errors.New("desktop notifications unavailable: notify-send is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	timeout := n.Timeout
	if timeout <= 0 {
		timeout = 3 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	title, body := notificationPayload(ev)
	args := []string{
		"-a", "MPM Activation Monitor",
		"-u", "normal",
		"--",
		title,
		body,
	}
	cmd := exec.CommandContext(runCtx, n.Path, args...)
	// Leave Stdout/Stderr nil (the child gets the null device): using a
	// non-*os.File io.Discard here would create a pipe that a surviving
	// descendant could hold open past the timeout.
	cmd.WaitDelay = 100 * time.Millisecond
	err := cmd.Run()
	if err != nil {
		if runCtx.Err() == context.DeadlineExceeded {
			return errors.New("notify-send timed out")
		}
		if runCtx.Err() == context.Canceled && ctx.Err() != nil {
			return ctx.Err()
		}
		// Never include notify-send's stderr (it could echo arbitrary
		// notification text or environment data).
		if exitErr, ok := err.(*exec.ExitError); ok {
			return fmt.Errorf("notify-send exited unsuccessfully (exit %d)", exitErr.ExitCode())
		}
		return errors.New("notify-send could not be started")
	}
	return nil
}
