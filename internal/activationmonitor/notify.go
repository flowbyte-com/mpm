package activationmonitor

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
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

// NewNotifySend locates notify-send on PATH. A clear error is returned when
// the desktop notification capability is unavailable.
func NewNotifySend() (*NotifySend, error) {
	path, err := exec.LookPath("notify-send")
	if err != nil {
		return nil, fmt.Errorf("desktop notifications unavailable: notify-send not found on PATH")
	}
	return &NotifySend{Path: path, Timeout: 3 * time.Second}, nil
}

// Notify sends one event. Title/body are sanitized and byte-bounded before
// the child is started; notify-send output is discarded.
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
	title, _, _ := sanitizeLine(ev.Title, 160)
	body, _, _ := sanitizeText(ev.Body, 512, true)
	if title == "" {
		title = "MPM activation monitor"
	}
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
