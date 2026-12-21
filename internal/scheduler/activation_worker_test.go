package scheduler

import (
	"context"
	"encoding/json"
	"os"
	"sync/atomic"
	"testing"
	"time"
)

func TestActivationDoesNotBlockScheduler(t *testing.T) {
	s := newTestScheduler(t)
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	finished := make(chan struct{})
	var calls atomic.Int32
	s.RegisterActivationHandler(func(ctx context.Context) error {
		if calls.Add(1) == 1 {
			close(started)
			<-ctx.Done()
			close(finished)
		}
		return nil
	})
	fired := make(chan struct{}, 1)
	s.Register("snapshot", func(context.Context, Wake) error {
		select {
		case fired <- struct{}{}:
		default:
		}
		return nil
	})
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, time.Second) }()
	defer func() {
		stopScheduler(t, cancel, done)
		select {
		case <-finished:
		default:
			t.Error("activation did not finish before shutdown")
		}
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("activation did not start")
	}
	seedWake(t, s, "during-activation", time.Now().Add(-time.Second), "snapshot")
	select {
	case <-fired:
	case <-time.After(4 * time.Second):
		t.Fatal("blocked activation stalled wake dispatch")
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		b, err := os.ReadFile(s.statePath)
		var state schedulerState
		if err == nil && json.Unmarshal(b, &state) == nil && state.TickCount >= 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("heartbeat did not advance")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("got %d activation passes while busy", n)
	}
}

// A failed pass must release its slot. Only a later tick may retry the
// scheduler pass; the ledger still decides which requests can launch.
func TestActivationResumesAfterHandlerError(t *testing.T) {
	s := newTestScheduler(t)
	var calls atomic.Int32
	s.RegisterActivationHandler(func(context.Context) error {
		calls.Add(1)
		return context.DeadlineExceeded
	})
	for want := int32(1); want <= 2; want++ {
		s.dispatchTickHandlers(context.Background())
		s.activationWG.Wait()
		if got := calls.Load(); got != want {
			t.Fatalf("got %d passes, want %d", got, want)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	s.dispatchTickHandlers(ctx)
	s.activationWG.Wait()
	if got := calls.Load(); got != 2 {
		t.Fatalf("cancelled tick started pass %d", got)
	}
}
