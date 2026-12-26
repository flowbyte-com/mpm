package activationmonitor

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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

// DesktopSessionAvailable reports whether a user desktop notification session
// appears available: a graphical display session (DISPLAY or WAYLAND_DISPLAY)
// plus a reachable session bus. A headless systemd user session commonly has
// a per-user bus but no display, so the bus alone is not sufficient; headless
// services degrade gracefully by skipping notifications rather than invoking
// notify-send on every event and logging failures.
func DesktopSessionAvailable() bool {
	display := strings.TrimSpace(os.Getenv("DISPLAY")) != "" ||
		strings.TrimSpace(os.Getenv("WAYLAND_DISPLAY")) != ""
	if !display {
		return false
	}
	if strings.TrimSpace(os.Getenv("DBUS_SESSION_BUS_ADDRESS")) != "" {
		return true
	}
	if dir := strings.TrimSpace(os.Getenv("XDG_RUNTIME_DIR")); dir != "" {
		if st, err := os.Stat(filepath.Join(dir, "bus")); err == nil && st.Mode()&os.ModeSocket != 0 {
			return true
		}
	}
	return false
}

// SessionAwareNotifier wraps a Notifier for background services: it skips
// notifications while no user desktop session is available and resumes
// automatically if a session becomes available later. It never fails the
// monitor loop for headless operation.
type SessionAwareNotifier struct {
	Inner Notifier
}

func (n SessionAwareNotifier) Notify(ctx context.Context, ev Event) error {
	if !DesktopSessionAvailable() || n.Inner == nil {
		return nil
	}
	return n.Inner.Notify(ctx, ev)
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
