package activationmonitor

import (
	"context"
	"errors"
	"fmt"
	"io"
)

// RunOptions configures one live monitor session.
type RunOptions struct {
	Out      io.Writer
	ErrOut   io.Writer
	JSON     bool
	Notify   bool
	Notifier Notifier
}

// Run renders the startup snapshot, then waits for event-source changes and
// reconciles authoritative state after every wake-up. It returns nil on
// context cancellation (clean SIGINT/SIGTERM exit). Each new event is
// delivered to the notifier at most once.
func (m *Monitor) Run(ctx context.Context, source EventSource, opts RunOptions) error {
	if m == nil {
		return errors.New("activation monitor: monitor is not configured")
	}
	if source == nil {
		return errors.New("activation monitor: event source is required")
	}
	if opts.Out == nil {
		opts.Out = io.Discard
	}
	if opts.ErrOut == nil {
		opts.ErrOut = io.Discard
	}
	if ctx == nil {
		ctx = context.Background()
	}
	defer func() { _ = source.Close() }()

	update, err := m.Refresh(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("activation monitor: initial reconcile: %w", err)
	}
	if err := writeUpdate(opts.Out, update, opts.JSON); err != nil {
		return fmt.Errorf("activation monitor: render: %w", err)
	}
	unavailableWarned := false
	for {
		change, waitErr := source.Wait(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if waitErr != nil {
			if errors.Is(waitErr, context.Canceled) || errors.Is(waitErr, context.DeadlineExceeded) {
				return nil
			}
			return fmt.Errorf("activation monitor: event source: %w", waitErr)
		}
		_ = change // every change, including Missed, triggers full authoritative Refresh.
		update, err = m.Refresh(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			if errors.Is(err, ErrDatabaseUnavailable) {
				if !unavailableWarned {
					fmt.Fprintf(opts.ErrOut, "activation monitor: %v; waiting for the authoritative database to reappear\n", err)
					unavailableWarned = true
				}
				continue
			}
			return fmt.Errorf("activation monitor: reconcile: %w", err)
		}
		unavailableWarned = false
		if opts.Notify && opts.Notifier != nil {
			for _, ev := range update.Events {
				if err := opts.Notifier.Notify(ctx, ev); err != nil {
					if ctx.Err() != nil {
						return nil
					}
					fmt.Fprintf(opts.ErrOut, "activation monitor: %v\n", err)
				}
			}
		}
		if update.Changed || len(update.Events) > 0 {
			if err := writeUpdate(opts.Out, update, opts.JSON); err != nil {
				return fmt.Errorf("activation monitor: render: %w", err)
			}
		}
	}
}

func writeUpdate(w io.Writer, update Update, jsonOut bool) error {
	if jsonOut {
		return RenderJSON(w, update)
	}
	return RenderHuman(w, update)
}
