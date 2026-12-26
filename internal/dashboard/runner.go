package dashboard

import (
	"context"
	"errors"
	"io"
	"sync"
	"time"

	"github.com/flowbyte-com/mpm/internal/activationmonitor"
)

// DefaultRefreshInterval is the bounded external-state refresh cadence while
// a live dashboard is open. Database-driven activation state remains
// event-driven through the existing activation monitor loop; this timer only
// refreshes service-level state that is not represented in the database
// (scheduler heartbeat and gateway status).
const DefaultRefreshInterval = 10 * time.Second

// Runner owns one live dashboard event loop. It reuses the existing
// activation monitor RunLoop (inotify events + watchdog deadlines) for
// activation state and refreshes the remaining components on each event plus
// a slow bounded cadence.
type Runner struct {
	Collector       *Collector
	Monitor         *activationmonitor.Monitor
	Source          activationmonitor.EventSource
	MonitorErr      error
	RefreshInterval time.Duration
	ErrOut          io.Writer
}

// Run emits complete snapshots until ctx is cancelled or emit returns an
// error. It returns nil on clean cancellation.
func (r *Runner) Run(ctx context.Context, emit func(Snapshot) error) error {
	if r == nil || r.Collector == nil {
		return errors.New("dashboard: collector is not configured")
	}
	if emit == nil {
		return errors.New("dashboard: emit callback is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	state := runnerState{err: r.MonitorErr}
	var emitMu sync.Mutex

	build := func() Snapshot {
		u, merr := state.snapshot()
		return r.Collector.Build(runCtx, MonitorInput{Update: u, Err: merr})
	}
	emitSnapshot := func() error {
		emitMu.Lock()
		defer emitMu.Unlock()
		// Build and emit are serialized so concurrent event/ticker
		// refreshes never race a single collector.
		return emit(build())
	}

	monitor := r.Monitor
	source := r.Source

	// Without an event source the monitor cannot run its event loop; take
	// one authoritative snapshot and let the bounded refresh cadence keep
	// the other components live.
	if monitor != nil && source == nil {
		u, err := monitor.Refresh(runCtx)
		if err != nil {
			state.setError(err)
		} else {
			state.setUpdate(u)
		}
		monitor = nil
	}

	var monitorDone chan error
	if monitor != nil {
		monitorDone = make(chan error, 1)
		go func() {
			monitorDone <- monitor.RunLoop(runCtx, source, activationmonitor.RunOptions{
				ErrOut: r.ErrOut,
				OnEveryRefresh: func(u activationmonitor.Update) error {
					state.setHealthyUpdate(u)
					return emitSnapshot()
				},
				OnUnavailable: func(err error) {
					state.setError(err)
					_ = emitSnapshot()
				},
			}, nil)
		}()
	} else {
		// No monitor loop will produce the initial frame; emit one now so
		// degraded dashboards render immediately.
		if err := emitSnapshot(); err != nil {
			return err
		}
	}

	interval := r.RefreshInterval
	if interval <= 0 {
		interval = DefaultRefreshInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-monitorDone:
			monitorDone = nil
			if err != nil && ctx.Err() == nil && runCtx.Err() == nil {
				state.setError(err)
				if emitErr := emitSnapshot(); emitErr != nil {
					return emitErr
				}
			}
		case <-ticker.C:
			if err := emitSnapshot(); err != nil {
				return err
			}
		}
	}
}

// runnerState holds the latest activation-monitor observation shared between
// the monitor loop callbacks and snapshot builds. Every critical section is a
// deferred-unlock helper so the live loop cannot leak the lock on an early
// return.
type runnerState struct {
	mu     sync.Mutex
	update *activationmonitor.Update
	err    error
}

func (s *runnerState) snapshot() (*activationmonitor.Update, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.update, s.err
}

func (s *runnerState) setUpdate(u activationmonitor.Update) {
	copyU := u
	s.mu.Lock()
	defer s.mu.Unlock()
	s.update = &copyU
}

func (s *runnerState) setHealthyUpdate(u activationmonitor.Update) {
	copyU := u
	s.mu.Lock()
	defer s.mu.Unlock()
	s.update = &copyU
	s.err = nil
}

func (s *runnerState) setError(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.err = err
}
