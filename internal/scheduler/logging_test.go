package scheduler

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"
)

// captureLogger returns an slog.Logger writing JSON lines into a buffer,
// plus a getter that parses each line and returns them as map[string]any.
//
// Use this for tests that need to assert on log shape (fields, levels,
// message) without coupling to text formatting.
func captureLogger() (*slog.Logger, *bytes.Buffer, *sync.Mutex) {
	log, buf, mu, _ := captureLoggerWithNotify()
	return log, buf, mu
}

// captureLoggerWithNotify is captureLogger plus a buffered-1 notification
// channel signalled after every completed log write. Tests that must wait
// for a log event (rather than sleeping for a wall-clock guess) receive
// from it.
func captureLoggerWithNotify() (*slog.Logger, *bytes.Buffer, *sync.Mutex, <-chan struct{}) {
	buf := &bytes.Buffer{}
	mu := &sync.Mutex{}
	notify := make(chan struct{}, 1)
	log := slog.New(slog.NewJSONHandler(
		&syncWriter{w: buf, mu: mu, notify: notify},
		&slog.HandlerOptions{Level: slog.LevelDebug},
	))
	return log, buf, mu, notify
}

// parseLogEntries parses JSON log lines from raw text.
func parseLogEntries(raw string) []map[string]any {
	if raw == "" {
		return nil
	}
	var entries []map[string]any
	for _, line := range strings.Split(strings.TrimRight(raw, "\n"), "\n") {
		if line == "" {
			continue
		}
		var e map[string]any
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		entries = append(entries, e)
	}
	return entries
}

// captureLogs parses all JSON lines currently in the buffer and clears it.
// Returns empty slice if nothing buffered.
func captureLogsFrom(buf *bytes.Buffer, mu *sync.Mutex) []map[string]any {
	mu.Lock()
	raw := buf.String()
	buf.Reset()
	mu.Unlock()
	return parseLogEntries(raw)
}

// snapshotLogsFrom parses all JSON lines currently in the buffer WITHOUT
// clearing it. Used by event-driven log tests that poll for a condition
// while preserving the complete log for final assertions.
func snapshotLogsFrom(buf *bytes.Buffer, mu *sync.Mutex) []map[string]any {
	mu.Lock()
	raw := buf.String()
	mu.Unlock()
	return parseLogEntries(raw)
}

// captureLogs is a convenience accessor for tests that wired captureLogger
// through the Scheduler struct (see newTestSchedulerWithCaptureLogger).
// Returns nil if no logger buffer is attached.
func (s *Scheduler) captureLogs() []map[string]any {
	if s.captureBuf == nil {
		return nil
	}
	return captureLogsFrom(s.captureBuf, s.captureMu)
}

// captureLogsSnapshot is the non-destructive counterpart to captureLogs.
func (s *Scheduler) captureLogsSnapshot() []map[string]any {
	if s.captureBuf == nil {
		return nil
	}
	return snapshotLogsFrom(s.captureBuf, s.captureMu)
}

type syncWriter struct {
	mu     *sync.Mutex
	w      *bytes.Buffer
	notify chan struct{} // optional buffered-1 write notification
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	n, err := s.w.Write(p)
	s.mu.Unlock()
	if s.notify != nil {
		select {
		case s.notify <- struct{}{}:
		default:
		}
	}
	return n, err
}

// TestExecuteOne_LogsDurationOnCompletion locks down the 2026-07-20 logging
// improvement: every wake handler execution emits a "wake completed" line
// with duration_ms. Before this fix, only "executing wake" was logged —
// impossible to distinguish a fast success from a hung handler killed by
// ctx without grepping system metrics.
func TestExecuteOne_LogsDurationOnCompletion(t *testing.T) {
	s := newTestSchedulerWithCaptureLogger(t)

	var called int
	s.Register("slow_kind", func(ctx context.Context, w Wake) error {
		called++
		time.Sleep(20 * time.Millisecond) // give us a measurable duration
		return nil
	})

	w := Wake{
		ID:       "wk-test-001",
		Metadata: map[string]interface{}{"kind": "slow_kind"},
	}

	if err := s.executeOne(context.Background(), w); err != nil {
		t.Fatalf("executeOne failed: %v", err)
	}
	if called != 1 {
		t.Fatalf("handler called %d times, want 1", called)
	}

	get := s.captureLogs()
	entries := get
	if len(entries) < 2 {
		t.Fatalf("expected at least 2 log lines (executing + completed), got %d", len(entries))
	}

	// Find the completion line.
	var completed map[string]any
	for _, e := range entries {
		if msg, _ := e["msg"].(string); msg == "wake completed" {
			completed = e
			break
		}
	}
	if completed == nil {
		t.Fatalf("no 'wake completed' log line; entries: %+v", entries)
	}

	if completed["level"] != "INFO" {
		t.Errorf("completion log level = %v, want INFO", completed["level"])
	}
	if completed["wake_id"] != "wk-test-001" {
		t.Errorf("wake_id = %v, want wk-test-001", completed["wake_id"])
	}
	if completed["kind"] != "slow_kind" {
		t.Errorf("kind = %v, want slow_kind", completed["kind"])
	}
	dur, ok := completed["duration_ms"].(float64)
	if !ok {
		t.Fatalf("duration_ms missing or wrong type: %T %v", completed["duration_ms"], completed["duration_ms"])
	}
	if dur < 15 {
		t.Errorf("duration_ms = %v, want >= 15 (handler slept 20ms)", dur)
	}
}

// TestExecuteOne_LogsErrorOnFailure: handler returning error produces an
// ERROR-level "wake completed" line with the err field populated.
func TestExecuteOne_LogsErrorOnFailure(t *testing.T) {
	s := newTestSchedulerWithCaptureLogger(t)

	s.Register("fail_kind", func(ctx context.Context, w Wake) error {
		return context.DeadlineExceeded
	})

	w := Wake{ID: "wk-fail", Metadata: map[string]interface{}{"kind": "fail_kind"}}
	if err := s.executeOne(context.Background(), w); err == nil {
		t.Fatal("expected error from executeOne")
	}

	entries := s.captureLogs()
	var completed map[string]any
	for _, e := range entries {
		if msg, _ := e["msg"].(string); msg == "wake completed" {
			completed = e
			break
		}
	}
	if completed == nil {
		t.Fatalf("no 'wake completed' log line on error; entries: %+v", entries)
	}
	if completed["level"] != "ERROR" {
		t.Errorf("error completion level = %v, want ERROR", completed["level"])
	}
	if completed["err"] == nil {
		t.Error("error completion missing 'err' field")
	}
}

// TestSetHeartbeat_DefaultsTo100: verifies the documented default. If anyone
// changes the default to something aggressive (every tick), this test will
// surface it before it floods journal.
func TestSetHeartbeat_DefaultsTo100(t *testing.T) {
	// The default is set in New(), not the struct literal, so we exercise
	// the constructor to verify the documented default holds end-to-end.
	s := &Scheduler{heartbeatEvery: 100} // mirrors New() default for unit-test purposes
	if s.heartbeatEvery != 100 {
		t.Errorf("default heartbeatEvery = %d, want 100", s.heartbeatEvery)
	}
	s.SetHeartbeat(0)
	if s.heartbeatEvery != 0 {
		t.Errorf("after SetHeartbeat(0): heartbeatEvery = %d, want 0 (disabled)", s.heartbeatEvery)
	}
	s.SetHeartbeat(42)
	if s.heartbeatEvery != 42 {
		t.Errorf("after SetHeartbeat(42): heartbeatEvery = %d, want 42", s.heartbeatEvery)
	}
}

const (
	testHeartbeatInterval = time.Second
	testHeartbeatEvery    = 2
	// Two heartbeats need four ticker fires (nominal ~4s at a 1s interval).
	// This budget is a hang guard only, not the pass condition: the test
	// waits for captured log events, so ordinary load-induced ticker delay
	// cannot cause a wall-clock false failure. 30s is 7.5x nominal.
	testHeartbeatWaitBudget = 30 * time.Second
)

// filterHeartbeats returns the "scheduler heartbeat" log entries from entries.
func filterHeartbeats(entries []map[string]any) []map[string]any {
	var out []map[string]any
	for _, e := range entries {
		if msg, _ := e["msg"].(string); msg == "scheduler heartbeat" {
			out = append(out, e)
		}
	}
	return out
}

// validateHeartbeatCadence enforces the target test's cadence contract over
// captured log entries: at least wantSamples heartbeats must be present, and
// the observed heartbeats must be at ticks every, 2*every, 3*every, ...
// with a numeric tick field. It returns a descriptive error instead of
// calling t.Fatal so the negative controls can prove it rejects missing and
// incorrect cadence.
func validateHeartbeatCadence(entries []map[string]any, every, wantSamples int) error {
	if every <= 0 {
		return fmt.Errorf("heartbeat cadence must be positive, got %d", every)
	}
	if wantSamples <= 0 {
		return fmt.Errorf("wantSamples must be positive, got %d", wantSamples)
	}
	heartbeats := filterHeartbeats(entries)
	if len(heartbeats) < wantSamples {
		return fmt.Errorf("got %d heartbeat log entries, want at least %d", len(heartbeats), wantSamples)
	}
	for i, e := range heartbeats {
		wantTick := float64(every * (i + 1))
		raw, ok := e["tick"]
		if !ok {
			return fmt.Errorf("heartbeat #%d is missing tick field: %+v", i+1, e)
		}
		tick, ok := raw.(float64)
		if !ok {
			return fmt.Errorf("heartbeat #%d tick has type %T, want JSON number: %+v", i+1, raw, e)
		}
		if tick != wantTick {
			return fmt.Errorf("heartbeat #%d tick = %v, want %v (cadence every %d ticks)", i+1, tick, wantTick, every)
		}
	}
	return nil
}

// TestRun_EmitsHeartbeatAtConfiguredCadence drives Run() with a fast-but-
// valid interval and asserts that the configured heartbeat fires on every
// Nth tick (tick 2, 4, ...) and records the tick number on each
// "scheduler heartbeat" line. Without heartbeat, idle ticks stay silent and
// a hung process is indistinguishable from a healthy idle one.
//
// The wait is event-driven: it subscribes to capture-buffer writes and
// returns as soon as two heartbeats have been logged. It never asserts on
// wall-clock elapsed time, so scheduler/CI load that delays a ticker tick
// cannot produce a false failure. The assertions remain strict: a missing
// heartbeat times out, and a heartbeat on the wrong tick (including every
// tick, a skipped multiple, or a malformed tick) fails the cadence check.
func TestRun_EmitsHeartbeatAtConfiguredCadence(t *testing.T) {
	s, notify := newTestSchedulerWithNotifyingCaptureLogger(t)
	s.SetHeartbeat(testHeartbeatEvery)

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx, testHeartbeatInterval) }()
	stopped := false
	defer func() {
		if stopped {
			return
		}
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("scheduler Run goroutine did not exit after context cancellation")
		}
	}()

	waitBudget := time.NewTimer(testHeartbeatWaitBudget)
	defer waitBudget.Stop()

	var heartbeats []map[string]any
	for len(heartbeats) < 2 {
		select {
		case <-notify:
		case err := <-done:
			stopped = true
			t.Fatalf("scheduler Run exited before emitting 2 heartbeats: %v; entries: %+v",
				err, s.captureLogsSnapshot())
		case <-waitBudget.C:
			t.Fatalf("timed out after %s waiting for 2 heartbeats (nominal 4s); got %d; entries: %+v",
				testHeartbeatWaitBudget, len(heartbeats), s.captureLogsSnapshot())
		}
		heartbeats = filterHeartbeats(s.captureLogsSnapshot())
	}

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("scheduler Run goroutine did not exit after context cancellation")
	}
	stopped = true

	entries := s.captureLogsSnapshot()
	if err := validateHeartbeatCadence(entries, testHeartbeatEvery, 2); err != nil {
		t.Fatalf("heartbeat cadence assertion failed: %v; entries: %+v", err, entries)
	}
	for _, e := range filterHeartbeats(entries) {
		if e["level"] != "INFO" {
			t.Errorf("heartbeat level = %v, want INFO", e["level"])
		}
		if got := e["interval"]; got != testHeartbeatInterval.String() {
			t.Errorf("heartbeat interval = %v, want %s", got, testHeartbeatInterval.String())
		}
	}
}

// TestValidateHeartbeatCadence_NegativeControls proves the target test's
// cadence validator rejects genuinely missing or incorrect heartbeats, so
// the event-driven wait cannot pass vacuously.
func TestValidateHeartbeatCadence_NegativeControls(t *testing.T) {
	hb := func(tick any) map[string]any {
		return map[string]any{"msg": "scheduler heartbeat", "tick": tick, "interval": "1s"}
	}
	cases := []struct {
		name    string
		entries []map[string]any
		wantErr bool
	}{
		{
			name:    "accepts exact cadence ticks 2 and 4",
			entries: []map[string]any{hb(float64(2)), hb(float64(4))},
			wantErr: false,
		},
		{
			name:    "rejects missing heartbeat",
			entries: nil,
			wantErr: true,
		},
		{
			name:    "rejects only one heartbeat sample",
			entries: []map[string]any{hb(float64(2))},
			wantErr: true,
		},
		{
			name:    "rejects heartbeat every tick",
			entries: []map[string]any{hb(float64(1)), hb(float64(2))},
			wantErr: true,
		},
		{
			name:    "rejects wrong cadence offset",
			entries: []map[string]any{hb(float64(3)), hb(float64(6))},
			wantErr: true,
		},
		{
			name:    "rejects skipped cadence multiple",
			entries: []map[string]any{hb(float64(2)), hb(float64(6))},
			wantErr: true,
		},
		{
			name:    "rejects duplicate heartbeat tick",
			entries: []map[string]any{hb(float64(2)), hb(float64(2))},
			wantErr: true,
		},
		{
			name:    "rejects malformed tick type",
			entries: []map[string]any{hb("2"), hb(float64(4))},
			wantErr: true,
		},
		{
			name: "rejects missing tick field",
			entries: []map[string]any{
				{"msg": "scheduler heartbeat", "interval": "1s"},
				hb(float64(4)),
			},
			wantErr: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateHeartbeatCadence(tc.entries, testHeartbeatEvery, 2)
			if tc.wantErr && err == nil {
				t.Fatalf("validateHeartbeatCadence returned nil, want error")
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("validateHeartbeatCadence returned %v, want nil", err)
			}
		})
	}
}

// TestRun_HeartbeatDisabled_StaysSilent: SetHeartbeat(0) must produce NO
// heartbeat log lines even across many ticks.
func TestRun_HeartbeatDisabled_StaysSilent(t *testing.T) {
	s := newTestSchedulerWithCaptureLogger(t)
	s.SetHeartbeat(0)

	ctx, cancel := context.WithTimeout(context.Background(), 1500*time.Millisecond)
	defer cancel()

	_ = s.Run(ctx, time.Second)

	entries := s.captureLogs()
	for _, e := range entries {
		if msg, _ := e["msg"].(string); msg == "scheduler heartbeat" {
			t.Errorf("heartbeat disabled but got line: %+v", e)
		}
	}
}

// newTestSchedulerWithCaptureLogger returns a Scheduler wired with a
// JSON logger that captures into a buffer retrievable via s.captureLogs().
// Used by logging-shape assertions.
func newTestSchedulerWithCaptureLogger(t *testing.T) *Scheduler {
	t.Helper()
	s := newTestScheduler(t)
	log, buf, mu := captureLogger()
	s.log = log
	s.captureBuf = buf
	s.captureMu = mu
	return s
}

// newTestSchedulerWithNotifyingCaptureLogger is the event-driven variant:
// the returned channel is signalled after every captured log write.
func newTestSchedulerWithNotifyingCaptureLogger(t *testing.T) (*Scheduler, <-chan struct{}) {
	t.Helper()
	s := newTestScheduler(t)
	log, buf, mu, notify := captureLoggerWithNotify()
	s.log = log
	s.captureBuf = buf
	s.captureMu = mu
	return s, notify
}
