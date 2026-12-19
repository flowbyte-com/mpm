package activationmonitor

import "context"

// Change is one filesystem wake-up for the monitor's reconciliation loop.
// Missed is true when the kernel reported queue overflow or the watch was
// invalidated/re-armed, so authoritative state must be fully reconciled.
type Change struct {
	Missed bool
	Reason string
}

// EventSource blocks until the monitored database may have changed or the
// context is cancelled. InotifyWatcher is the production Linux source;
// isolated tests inject controlled event sources.
type EventSource interface {
	Wait(ctx context.Context) (Change, error)
	Close() error
}
