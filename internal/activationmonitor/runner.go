package activationmonitor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"
)

// RunOptions configures one live monitor session.
type RunOptions struct {
	Out      io.Writer
	ErrOut   io.Writer
	JSON     bool
	Notify   bool
	Notifier Notifier
	// After is an optional timer hook for deterministic deadline tests. Nil
	// uses time.NewTimer (one bounded wake per pending watchdog deadline; no
	// polling loop).
	After func(time.Duration) <-chan time.Time
}

// waitForChange blocks on the event source until an event, the next watchdog
// deadline or cancellation. Inotify stays the primary event source; the
// deadline timer is armed only when a watchdog deadline is pending, so idle
// monitor state performs no polling.
func (m *Monitor) waitForChange(ctx context.Context, source EventSource, next time.Time, after func(time.Duration) <-chan time.Time) (Change, error) {
	waitCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	type sourceResult struct {
		change Change
		err    error
	}
	resCh := make(chan sourceResult, 1)
	go func() {
		change, err := source.Wait(waitCtx)
		resCh <- sourceResult{change: change, err: err}
	}()
	if next.IsZero() {
		select {
		case res := <-resCh:
			return res.change, res.err
		case <-ctx.Done():
			cancel()
			<-resCh
			return Change{}, ctx.Err()
		}
	}
	delay := next.Sub(m.opts.Now())
	if delay < 0 {
		delay = 0
	}
	var timerC <-chan time.Time
	var stopTimer func()
	if after != nil {
		timerC = after(delay)
	} else {
		timer := time.NewTimer(delay)
		timerC = timer.C
		stopTimer = func() { timer.Stop() }
	}
	defer func() {
		if stopTimer != nil {
			stopTimer()
		}
	}()
	select {
	case res := <-resCh:
		return res.change, res.err
	case <-timerC:
		cancel()
		<-resCh
		return Change{Reason: "watchdog_deadline"}, nil
	case <-ctx.Done():
		cancel()
		<-resCh
		return Change{}, ctx.Err()
	}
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
	deadlineSuspended := false
	for {
		next := m.NextDeadline()
		if deadlineSuspended {
			next = time.Time{}
		}
		change, waitErr := m.waitForChange(ctx, source, next, opts.After)
		if ctx.Err() != nil {
			return nil
		}
		if waitErr != nil {
			if errors.Is(waitErr, context.Canceled) || errors.Is(waitErr, context.DeadlineExceeded) {
				return nil
			}
			return fmt.Errorf("activation monitor: event source: %w", waitErr)
		}
		_ = change // every change, including Missed or watchdog deadline, triggers full authoritative Refresh.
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
				deadlineSuspended = true
				continue
			}
			return fmt.Errorf("activation monitor: reconcile: %w", err)
		}
		unavailableWarned = false
		deadlineSuspended = false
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
