package dashboard

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	core "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm/internal/activationmonitor"
)

type fakeEventSource struct {
	ch     chan activationmonitor.Change
	closed bool
	mu     sync.Mutex
}

func newFakeEventSource() *fakeEventSource {
	return &fakeEventSource{ch: make(chan activationmonitor.Change, 4)}
}

func (f *fakeEventSource) Wait(ctx context.Context) (activationmonitor.Change, error) {
	select {
	case c := <-f.ch:
		return c, nil
	case <-ctx.Done():
		return activationmonitor.Change{}, ctx.Err()
	}
}

func (f *fakeEventSource) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.closed {
		f.closed = true
	}
	return nil
}

func waitSnapshot(t *testing.T, ch <-chan Snapshot, timeout time.Duration, pred func(Snapshot) bool) Snapshot {
	t.Helper()
	deadline := time.After(timeout)
	for {
		select {
		case snap, ok := <-ch:
			if !ok {
				t.Fatal("snapshot channel closed before expected state")
			}
			if pred(snap) {
				return snap
			}
		case <-deadline:
			t.Fatal("timed out waiting for expected dashboard snapshot")
		}
	}
}

func TestRunnerEventDrivenRefreshUsesActivationMonitorEvents(t *testing.T) {
	dm := core.NewTestDM(t)
	seedProject(t, dm)
	now := time.Unix(1_800_000_000, 0).UTC()
	seedActivation(t, dm, 1, "alpha", "running", "running", "ses_active", "provider/model-a", "default", now.Unix()-30)

	mon, err := activationmonitor.New(dm, activationmonitor.Options{Now: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("monitor: %v", err)
	}
	defer mon.Close()
	source := newFakeEventSource()
	collector := NewCollector(CollectorOptions{
		Now:                func() time.Time { return now },
		DB:                 dm,
		SchedulerStatePath: writeSchedulerState(t, fmt.Sprintf(`{"last_tick_unix":%d,"process_started_unix":%d,"last_status":"ok"}`, now.Unix()-2, now.Unix()-100)),
		GatewayStatus:      func(context.Context) GatewayView { return healthyGateway() },
		ObserverLockState:  func(string) (bool, error) { return false, nil },
	})
	runner := &Runner{
		Collector:       collector,
		Monitor:         mon,
		Source:          source,
		RefreshInterval: time.Hour, // prove event-driven refresh, not the ticker
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	snaps := make(chan Snapshot, 8)
	done := make(chan error, 1)
	go func() {
		done <- runner.Run(ctx, func(s Snapshot) error {
			select {
			case snaps <- s:
			case <-ctx.Done():
			}
			return nil
		})
	}()

	first := waitSnapshot(t, snaps, 3*time.Second, func(s Snapshot) bool {
		return s.RunningAgents.Status == StateHealthy && s.RunningAgents.Count == 1
	})
	if first.Gateway.Status != StateHealthy || first.ActivationMonitor.Status != StateHealthy {
		t.Fatalf("baseline snapshot = %+v", first)
	}

	// Add a queued activation directly and wake the existing event source.
	seedActivation(t, dm, 2, "bravo", "queued", "", "", "provider/model-b", "default", now.Unix()-5)
	source.ch <- activationmonitor.Change{Reason: "test_event"}
	second := waitSnapshot(t, snaps, 3*time.Second, func(s Snapshot) bool {
		return s.QueuedActivations.Status == StateHealthy && s.QueuedActivations.Count == 1
	})
	if second.QueuedActivations.Items[0].Target != "bravo" {
		t.Fatalf("queued snapshot = %+v", second.QueuedActivations)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("runner returned error on clean cancel: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("runner did not exit on context cancellation")
	}
}

func TestRunnerDegradedInitialSnapshotAndBoundedRefresh(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	var mu sync.Mutex
	gw := StateUnavailable
	collector := NewCollector(CollectorOptions{
		Now:                func() time.Time { return now },
		OpenDB:             func() (core.CoreDB, error) { return nil, errors.New("db down") },
		SchedulerStatePath: writeSchedulerState(t, fmt.Sprintf(`{"last_tick_unix":%d,"process_started_unix":%d,"last_status":"ok"}`, now.Unix()-2, now.Unix()-100)),
		GatewayStatus: func(context.Context) GatewayView {
			mu.Lock()
			defer mu.Unlock()
			if gw == StateUnavailable {
				return GatewayView{Status: StateUnavailable, Service: GatewayServiceUnavailable,
					Connectivity: GatewayConnectivityUnavailable, Readiness: GatewayReadinessUnavailable}
			}
			return healthyGateway()
		},
		ObserverLockState: func(string) (bool, error) { return false, nil },
	})
	runner := &Runner{
		Collector:       collector,
		MonitorErr:      errors.New("database unavailable"),
		RefreshInterval: 20 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	snaps := make(chan Snapshot, 8)
	done := make(chan error, 1)
	go func() {
		done <- runner.Run(ctx, func(s Snapshot) error {
			snaps <- s
			return nil
		})
	}()
	first := waitSnapshot(t, snaps, 2*time.Second, func(s Snapshot) bool {
		return s.Gateway.Status == StateUnavailable && s.ActivationMonitor.Status == StateUnavailable
	})
	if first.Scheduler.Status != StateHealthy {
		t.Fatalf("degraded snapshot should still show scheduler: %+v", first.Scheduler)
	}
	mu.Lock()
	gw = StateHealthy
	mu.Unlock()
	waitSnapshot(t, snaps, 2*time.Second, func(s Snapshot) bool {
		return s.Gateway.Status == StateHealthy
	})
	cancel()
	<-done
}
