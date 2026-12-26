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
	// InitialHistory is explicit on-demand historical excerpts to include
	// in the startup baseline output only (never re-pushed on later updates).
	InitialHistory *HistoryView
	// After is an optional timer hook for deterministic deadline tests. Nil
	// uses time.NewTimer (one bounded wake per pending watchdog deadline; no
	// polling loop).
	After func(time.Duration) <-chan time.Time
	// OnEveryRefresh, when set, is invoked after every successful reconcile
	// (including the startup baseline), even when the activation snapshot is
	// unchanged. Composite dashboards use it to refresh derived state that is
	// not part of this monitor's own change signature (queued requests,
	// budget, assignments, correspondence). Nil preserves existing behaviour.
	OnEveryRefresh func(Update) error
	// OnUnavailable, when set, is invoked when the authoritative database is
	// transiently unavailable and deadlines are suspended. Nil keeps only
	// the stderr warning behaviour.
	OnUnavailable func(error)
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

// Run renders the concise startup snapshot, then waits for event-source
// changes and reconciles authoritative state after every wake-up. JSON mode
// still emits one JSON object per update; non-TTY human output appends only
// concise real transitions (never repeats the full historical snapshot).
// It returns nil on context cancellation (clean SIGINT/SIGTERM exit). Each
// new event is delivered to the notifier at most once.
func (m *Monitor) Run(ctx context.Context, source EventSource, opts RunOptions) error {
	out := opts.Out
	if out == nil {
		out = io.Discard
	}
	first := true
	return m.RunLoop(ctx, source, opts, func(update Update) error {
		if opts.JSON {
			var history *HistoryView
			if first {
				history = opts.InitialHistory
			}
			if err := RenderJSONWithOptions(out, update, RenderOptions{History: history}); err != nil {
				return fmt.Errorf("activation monitor: render: %w", err)
			}
		} else if first {
			if err := RenderHumanWithOptions(out, update, RenderOptions{History: opts.InitialHistory}); err != nil {
				return fmt.Errorf("activation monitor: render: %w", err)
			}
		} else if len(update.Events) > 0 {
			if err := RenderTransitions(out, update); err != nil {
				return fmt.Errorf("activation monitor: render: %w", err)
			}
		}
		first = false
		return nil
	})
}

// RunLoop is the shared event-driven reconcile loop. onUpdate is called for
// the startup baseline and then only when the snapshot changed or new events
// exist. It owns source.Close and delivers new events to opts.Notifier at
// most once. Dashboard and stream front-ends share this loop.
func (m *Monitor) RunLoop(ctx context.Context, source EventSource, opts RunOptions, onUpdate func(Update) error) error {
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
	if onUpdate != nil {
		if err := onUpdate(update); err != nil {
			return err
		}
	}
	if opts.OnEveryRefresh != nil {
		if err := opts.OnEveryRefresh(update); err != nil {
			return err
		}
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
				if opts.OnUnavailable != nil {
					opts.OnUnavailable(err)
				}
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
			if onUpdate != nil {
				if err := onUpdate(update); err != nil {
					return err
				}
			}
		}
		if opts.OnEveryRefresh != nil {
			if err := opts.OnEveryRefresh(update); err != nil {
				return err
			}
		}
	}
}
