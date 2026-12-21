// Package scheduler implements the universal wake executor for MPM.
//
// The scheduler is the platform-level fix for MPM's opportunistic-fold gap.
// Wakes registered in `scheduled_wakes` are dispatched at their
// `target_time` by a deadline-driven Run loop — NOT by a fixed-period
// poll. The scheduler computes the earliest pending deadline (across
// scheduled_wakes AND scheduled_tasks), sleeps until that deadline
// (bounded above by the system-maintenance interval), and drains all
// currently-due notification-kind wakes atomically.
//
// The scheduler's role is the AUDIT TRAIL. dispatchClaimNextAdHocWake
// stamps dispatched_at and metadata.dispatched_by='mpm-scheduler' on
// each notification-kind wake at target_time, but it does NOT flip
// fired=1. The wake stays in fired=0 (visible to the fold) until the
// notification-kind terminal transition fires — CheckPendingWakes
// (opportunistic fold), explicit ResolveWake, or bounded retirement
// via wake_expiration.go. For system kinds, the terminal transition is
// MarkFired (fired=1) after the registered HandlerFunc completes.
//
// Canonical invariant for scheduled_wakes.fired:
//
//	fired=1 means the wake is TERMINAL — no longer pending for normal
//	delivery. The exact terminal path depends on the wake's kind:
//	  - notification-kind:  fold (CheckPendingWakes), explicit
//	                        ResolveWake, OR bounded retirement via
//	                        wake_expiration.go (7-day retention sweep)
//	  - system-kind:        MarkFired after the scheduler-owned
//	                        HandlerFunc completes
//	fired=0 means the wake is still pending; none of the above
//	terminal transitions have occurred.
//
// dispatched_at != NULL means the scheduler has processed the wake
// (notification-kind only, via the deadline-driven drain). It is the
// AUDIT TRAIL of scheduler activity — it does NOT imply fired=1,
// acknowledgement, or terminal state. See dispatch.go for the
// canonical state machine and the 2026-09-23 release-blocker repair
// that established the split.
//
// Two kinds of latency:
//
//   - In-process (same OS process as the scheduler): a NotifyScheduleChanged
//     channel signal wakes Run() from its deadline sleep. ~immediate.
//
//   - Cross-process (mpm call CLI, mpm-mcp server running as separate OS
//     processes): bounded by `min(interval, time_to_next_deadline)` —
//     the bounded-sleep floor. With the default 60s interval, cross-
//     process wake mutations surface within ≤ 60s without any
//     goroutine-channel handoff. See Run() doc for the full contract.
//
// Two kinds of dispatch:
//
//   - System kinds (snapshot, critic_audit, gc, broadcast, drill,
//     cascade_summary, cascade, cron) are owned by Tick() and run on
//     the maintenance ticker (interval — default 60s). Tick() invokes
//     the registered HandlerFunc for each, then calls MarkFired
//     (fired=1) once the handler returns. For system kinds,
//     fired=1 records "the handler ran" — the terminal transition is
//     internal to the scheduler (the handler completing the lifecycle
//     is itself the terminal event).
//
//   - Notification-kind and untagged wakes are owned by the deadline-
//     driven dispatch path (internal/scheduler/dispatch.go). The
//     scheduler stamps dispatched_at at the deadline — it does NOT
//     flip fired=1. The wake stays pending for the fold.
//
// Three guarantees from the locked architecture (decision 27d7b3c18199e098):
//
//  1. Default kind = notification (backward compat). Existing wakes with
//     no kind tag pass through to the notification dispatch path.
//  2. Concurrent execution. Independent system kinds run in parallel
//     goroutines. Serial would re-introduce the SF2 race failure mode.
//  3. Failure isolation. Non-zero handler exit still marks the wake
//     fired=1 with metadata.last_error. One wake's failure cannot block
//     subsequent wakes.
//
// Singleton enforcement is via flock on a PID file so two scheduler
// instances cannot race on the same wake batch. The atomic UPDATE...
// RETURNING claim in dispatch.go provides exactly-once dispatch
// semantics (the dispatched_at stamp happens at most once per wake)
// even when the opportunistic fold in mpm call / mpm-mcp also runs on
// the same database.
package scheduler

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	_ "github.com/mattn/go-sqlite3"

	mpminternal "github.com/flowbyte-com/mpm-core"

	core "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/mpmcli"
)

// Wake is the projected view of a scheduled_wakes row.
//
// CreatedAt is stored as INTEGER Unix-epoch seconds (see migration
// timestamps_unified_v1).
//
// DispatchedAt records the last time the scheduler's deadline-driven
// dispatch claimed this wake. Zero means the scheduler has not
// attempted delivery yet. Note: DispatchedAt is independent of the wake's
// fired state — the scheduler records its dispatch attempt without
// flipping fired=1, so the normal delivery path
// (mpm continue / mpm wake / read_wake_context / the opportunistic
// <system_wake_notification> fold) can still surface the wake to the
// user/agent. See dispatch.go dispatchClaimNextAdHocWake doc for the
// 2026-09-23 release-blocker repair that established this invariant.
type Wake struct {
	ID           string                 `json:"id"`
	TargetTime   int64                  `json:"target_time"`
	Reason       string                 `json:"reason"`
	TheoryID     string                 `json:"theory_id,omitempty"`
	CreatedBy    string                 `json:"created_by"`
	CreatedAt    int64                  `json:"created_at"`
	DispatchedAt int64                  `json:"dispatched_at,omitempty"`
	Metadata     map[string]interface{} `json:"metadata,omitempty"`
}

// Kind returns the dispatch key for a wake. Reads metadata.kind first;
// falls back to "notification" for any wake without an explicit system kind.
// This is the backward-compat guarantee: pre-scheduler wakes pass through
// to the existing opportunistic fold unchanged.
func (w Wake) Kind() string {
	if k, ok := w.Metadata["kind"].(string); ok && k != "" {
		return k
	}
	return "notification"
}

// HandlerFunc executes a system wake. Returning a non-nil error marks the
// wake fired with last_error set; it does NOT block subsequent wakes.
//
// ctx is the scheduler's dispatch context: when it is cancelled (SIGTERM,
// shutdown deadline, or per-call timeout), handlers SHOULD observe
// ctx.Done() and return promptly. Handlers that shell out MUST use
// exec.CommandContext(ctx, ...) so subprocesses die when ctx is cancelled
// (F-3, 2026-09-04 residual inventory: pre-fix the goroutine and
// subprocess tree leaked past the dispatch boundary on cancel).
type HandlerFunc func(ctx context.Context, w Wake) error

// Scheduler is the long-running wake executor.
type Scheduler struct {
	launches       core.ActivationWorkers
	activationBusy atomic.Bool
	activationWG   sync.WaitGroup

	db           *sql.DB
	dbPath       string
	log          *slog.Logger
	handlers     map[string]HandlerFunc
	tickHandlers map[string]func(ctx context.Context) error
	mu           sync.RWMutex

	// wakeCh is the in-process notification channel for callers that
	// mutate scheduled_wakes from the SAME process as the scheduler
	// (e.g. the scheduler's own tick handlers like cascade_drain or
	// cascade_wake_reconcile, which insert new wake rows). A non-blocking
	// send wakes Run() from its deadline sleep so the change is observed
	// promptly instead of waiting for the next maintenance tick.
	//
	// Capacity 1 — coalesces bursts of mutations so the scheduler
	// drains the wake queue once per wake-up rather than once per
	// mutation.
	//
	// Cross-process mutation (mpm call, mpm-mcp on a separate OS
	// process) cannot reach this channel and instead relies on the
	// bounded-sleep floor in Run() (see Run doc for the latency
	// bound — `min(interval, time_to_next_deadline)`).
	wakeCh chan struct{}

	// tickCount increments on every ticker fire (including idle ticks).
	// heartbeatEvery controls how often a heartbeat log line is emitted
	// (0 = disabled; default 100 ticks = ~100 min at 60s interval).
	// SetHeartbeat overrides the default at startup.
	tickCount      uint64
	heartbeatEvery uint64

	// lastWakeupWasTick records which select branch fired on the most
	// recent iteration, so the post-select ad-hoc drain only runs
	// after the tick branch (avoids a double drain on the
	// deadline-branch path — that branch already drained inline).
	lastWakeupWasTick atomic.Bool

	// processStartedUnix is captured at New() and persisted to
	// scheduler.state every tick. The CLI's emitSchedulerHealthWarning
	// surfaces 'not running' when process_started_unix is stale — a
	// way to detect a daemon that exited and was replaced without a
	// state-file update (which the atomic-write pattern in state.go
	// makes safe).
	processStartedUnix int64

	// statePath is the scheduler's heartbeat file, captured at New()
	// from StateFilePath(). Empty means "resolve at write time" — the
	// behaviour of a Scheduler built as a struct literal, which only
	// tests do.
	//
	// Why the field exists rather than calling StateFilePath() inside
	// persistState: the heartbeat file is the *daemon instance's* state,
	// the same class of thing as processStartedUnix and tickCount. A
	// Scheduler bound to a given database should write its heartbeat
	// next to that database, not at whatever the ambient environment
	// happens to resolve to at the moment of the write. Resolving lazily
	// meant a test scheduler — or any second scheduler in the same
	// process — overwrote the live daemon's heartbeat, which the CLI
	// reads to decide whether the real scheduler is stalled.
	//
	// Production parity: New() captures StateFilePath() once, so a
	// daemon run under the systemd unit (MPM_WORKSPACE set) writes
	// exactly the path it always did. The lazy fallback preserves the
	// old resolution for any literal-constructed Scheduler.
	statePath string

	// activeUptime accrues cumulative scheduler-active uptime and
	// populates missing memory settling baselines. It is the scheduler's
	// side of the settling clock: this process is the only MPM process
	// whose lifetime is meaningful, so it is the only thing that can
	// define "active". Its monotonic per-process elapsed time means a
	// restart contributes no credit for the wall-clock gap that preceded
	// it. See active_uptime.go.
	activeUptime *activeUptimeAccruer

	// captureBuf/captureMu are test-only fields for capturing slog output.
	// Production code never reads them; tests set them via
	// newTestSchedulerWithCaptureLogger and retrieve via s.captureLogs().
	captureBuf *bytes.Buffer
	captureMu  *sync.Mutex
}

// New returns a Scheduler bound to the given *sql.DB. The caller owns
// the database lifecycle (typically a *DatabaseManager from mpm-core)
// and is responsible for closing it.
//
// Architectural note: scheduler.New does NOT open or own the database.
// Connection lifecycle lives at the construction site so the DatabaseManager
// remains the singleton owner of *sql.DB. This is the F-007 fix — scheduler
// participates in DatabaseManager's connection management rather than
// bypassing it. The sqlopen_owner_test static-analysis guard covers this
// invariant and will fail if any future code opens a separate handle.
func New(db *sql.DB, log *slog.Logger) (*Scheduler, error) {
	if db == nil {
		return nil, fmt.Errorf("db is required (caller must construct via DatabaseManager)")
	}
	if log == nil {
		log = slog.New(slog.NewTextHandler(os.Stderr, nil))
	}
	if err := db.Ping(); err != nil {
		return nil, fmt.Errorf("ping db: %w", err)
	}
	s := &Scheduler{
		db:                 db,
		dbPath:             "<managed-by-DatabaseManager>",
		log:                log,
		handlers:           make(map[string]HandlerFunc),
		tickHandlers:       make(map[string]func(ctx context.Context) error),
		wakeCh:             make(chan struct{}, 1),
		heartbeatEvery:     100, // ~100 min at 60s interval; override with SetHeartbeat
		processStartedUnix: time.Now().Unix(),
		statePath:          StateFilePath(),
		activeUptime:       newActiveUptimeAccruer(nil),
	}
	// Register the notification-expiration sweep as a tick handler so
	// every scheduler tick retires notification-kind wakes whose
	// target_time is more than 7 days in the past. The sweep is
	// bounded (LIMIT 100) and runs in its own transaction so a
	// backlog drains over multiple ticks without ever blocking a
	// single tick. See wake_expiration.go for the full contract.
	s.RegisterTickHandler("notification_expiration", NotificationExpirationTickHandler(context.Background(), db, log))
	// Register the cron-retention sweep (also wake_expiration.go)
	// for the bounded retirement of cron-kind bookkeeping rows.
	// This sweep is cadence-gated (every 60min) inside its own
	// handler, so registering it on every tick is cheap — most
	// calls return immediately without touching the DB.
	s.RegisterTickHandler("cron_retention", CronRetentionTickHandler(context.Background(), db, log))
	return s, nil
}

// SetHeartbeat overrides the default heartbeat cadence. Pass 0 to disable.
// A heartbeat is a single "scheduler heartbeat" INFO log line every N
// ticks — useful for confirming daemon liveness without journal grep
// gymnastics (silence ≠ stuck when idle).
func (s *Scheduler) SetHeartbeat(every uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.heartbeatEvery = every
}

// NotifyScheduleChanged signals Run() that the wake-mutation state has
// changed in this process (e.g. a tick handler inserted a new wake row).
// Run will wake from its deadline sleep, recompute the earliest pending
// deadline, and re-arm the timer. The send is non-blocking — when the
// channel is already pending, additional signals are coalesced into the
// pending wake-up (no goroutine wait, no queue buildup).
//
// Scope: in-process only. Cross-process writers (mpm call CLI,
// mpm-mcp server running as separate OS processes) cannot reach this
// channel; their mutations are picked up via the bounded-sleep floor in
// Run() within min(interval, time_to_next_deadline) — see the Run doc.
//
// Safe to call before Run() starts (no-op when wakeCh is nil —
// defensive for callers that hand a partially-constructed Scheduler
// to a tick handler).
func (s *Scheduler) NotifyScheduleChanged() {
	if s.wakeCh == nil {
		return
	}
	select {
	case s.wakeCh <- struct{}{}:
	default: // channel already pending — coalesce
	}
}

// Close is a no-op on the scheduler's bound *sql.DB. The DatabaseManager
// owns connection lifecycle; close it at the construction site, not here.
// Kept as part of the public surface for symmetry and to give tests a
// deterministic tear-down without depending on the caller.
func (s *Scheduler) Close() error {
	return nil
}

// Register attaches a HandlerFunc for the given wake kind. Registering
// overwrites any previous handler for that kind. Adding a new system kind
// is a one-line operation; central dispatch never needs editing.
//
// A kind that belongs to the AGENT's notification surface is REFUSED.
// The agent's kinds are delivered and retired by the opportunistic
// fold; a handler for one of them would execute the same wake twice —
// once by the fold, once by the scheduler.
//
// The refusal is logged rather than silent, and it leaves the kind
// unhandled, so the misconfiguration is visible in the daemon's log
// instead of being discovered as a wake that ran twice.
//
// The boundary is defined in the core module (core.WakeKindAgentOwned)
// because the fold lives there and the two halves must not drift.
func (s *Scheduler) Register(kind string, h HandlerFunc) {
	if core.WakeKindAgentOwned(kind) {
		if s.log != nil {
			s.log.Error("refusing to register a handler for an agent-owned wake kind",
				"kind", kind,
				"reason", "the opportunistic fold delivers and retires this kind; a handler would execute the same wake twice")
		}
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handlers[kind] = h
}

// RegisterTickHandler attaches a function to run on every Tick, after
// ProcessScheduledTasks and the wake dispatch. Tick handlers are not
// gated by wake presence — they fire unconditionally on each Tick so the
// scheduler can drive its own periodic work (e.g. cascade drain).
//
// Tick handlers run sequentially after wake dispatch completes. A handler
// that returns a non-nil error is logged but does not prevent later
// tick handlers from running.
func (s *Scheduler) RegisterTickHandler(name string, fn func(ctx context.Context) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tickHandlers[name] = fn
}

// RegisterActivationHandler schedules one activation pass at a time.
// Only the Run loop submits work. A busy tick is skipped, never queued:
// the next idle tick reloads policy and reconciles the durable ledger.
func (s *Scheduler) RegisterActivationHandler(pass func(context.Context) error) {
	s.RegisterTickHandler("agent_activation", func(ctx context.Context) error {
		if ctx.Err() != nil || !s.activationBusy.CompareAndSwap(false, true) {
			return nil
		}
		s.activationWG.Go(func() {
			defer s.activationBusy.Store(false)
			if ctx.Err() != nil {
				return
			}
			if err := pass(ctx); err != nil {
				s.log.Error("tick handler failed", "handler", "agent_activation", "err", err)
			}
		})
		return nil
	})
}

// QueryDueWakes returns all unfired wakes with target_time <= now.
// Does NOT claim or dispatch them — it is a read-only projection used
// by Tick() to partition system kinds (which Tick() then handles)
// from notification kinds (which the fold handles). Notification
// wakes must remain available for the fold until the user/agent
// acknowledges them.
func (s *Scheduler) QueryDueWakes(now time.Time) ([]Wake, error) {
	// A CORRUPT ROW IS NOT A DUE WAKE. The reader parses the metadata
	// with encoding/json, and a corrupt document fails to parse, so the
	// row would read as kind "notification" — a kind no handler owns, and
	// a scheduler-owned row would be silently reclassified as an
	// ordinary notification. Excluding corrupt rows here means the
	// scheduler never sees a row whose owner it cannot determine, and
	// never executes or settles one.
	rows, err := s.db.Query(
		`SELECT id, target_time, reason, COALESCE(theory_id,''),
		        created_by, created_at, COALESCE(metadata,'')
		 FROM scheduled_wakes
		 WHERE fired = 0 AND target_time <= ?
		   AND NOT `+core.WakeMetadataIsCorrupt+`
		 ORDER BY target_time ASC`,
		now.Unix(),
	)
	if err != nil {
		return nil, fmt.Errorf("query due wakes: %w", err)
	}
	defer rows.Close()

	var out []Wake
	for rows.Next() {
		var w Wake
		var metaJSON string
		if err := rows.Scan(&w.ID, &w.TargetTime, &w.Reason, &w.TheoryID,
			&w.CreatedBy, &w.CreatedAt, &metaJSON); err != nil {
			return nil, fmt.Errorf("scan wake: %w", err)
		}
		if metaJSON != "" {
			_ = json.Unmarshal([]byte(metaJSON), &w.Metadata)
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

// MarkFired records the wake as dispatched. lastError may be empty.
//
// The settlement is delegated to core.MarkWakeFired, which applies the
// substrate's statement-level retry budget.
//
// WHY THE BUDGET MATTERS HERE MORE THAN MOST PLACES
// --------------------------------------------------
// The settlement is the only record that the wake was DELIVERED. It used
// to be a bare pool write, so an ordinary lock contention lost it — and
// a lost settlement is not a lost artifact: the wake stays `fired = 0`,
// the due-wake query selects it again, and the handler runs a SECOND
// time. A broadcast fans out to other agents; a drill spawns a harness.
// Those side effects cannot be un-done.
//
// This does NOT make delivery exactly-once. A crash between the handler
// completing and this settlement landing still re-executes the wake;
// closing that window needs a delivery-state redesign, not a retry
// budget. See docs/dev/issue-178-corrections-phase-1-2026-10-29.md.
func (s *Scheduler) MarkFired(id string, lastError string) error {
	return core.MarkWakeFired(s.db, id, lastError)
}

// Tick runs one scheduler iteration. Pulls due wakes, dispatches each
// according to its kind. Returns the number of system wakes executed.
func (s *Scheduler) Tick(ctx context.Context) (int, error) {
	// PHASE 0 — active-uptime accrual, before ANY wake is queried or
	// dispatched. Ordering is load-bearing: a critic_audit wake fired by
	// this very tick must observe (a) the current global active seconds
	// and (b) a fully populated set of per-memory settling baselines.
	// Accruing afterwards would let an audit read a stale total or find
	// baselines missing, and would award a just-admitted memory credit
	// for time before the scheduler first observed it.
	//
	// Failure is logged, never fatal: a tick that cannot account for
	// uptime must not fabricate it, and must not block wake delivery.
	if s.activeUptime != nil {
		if _, err := s.activeUptime.Accrue(ctx, s.db); err != nil {
			s.log.Error("active uptime accrual failed", "err", err)
		}
	}

	// Tick handlers fire unconditionally on every tick, regardless of
	// wake state. Dispatch happens after wake processing completes.
	defer s.dispatchTickHandlers(ctx)

	// Phase 1: poll scheduled_tasks (Agentic Cron). Any task whose
	// next_run_at has passed gets a standard scheduled_wakes row
	// injected in the same transaction as its next_run_at rollover —
	// so a daemon crash between injection and rollover cannot
	// double-fire. Log only when work actually happened; quiet ticks
	// stay quiet.
	if n, err := core.ProcessScheduledTasks(s.db); err != nil {
		s.log.Error("cron poll failed", "err", err)
	} else if n > 0 {
		s.log.Info("cron injected wakes", "count", n)
	}

	wakes, err := s.QueryDueWakes(time.Now())
	if err != nil {
		return 0, fmt.Errorf("query due: %w", err)
	}
	if len(wakes) == 0 {
		return 0, nil
	}

	// Partition: system kinds get parallel goroutines; notification kinds
	// pass through untouched so mpm-mcp's opportunistic fold handles them.
	systemWakes := make([]Wake, 0, len(wakes))
	for _, w := range wakes {
		if s.hasHandler(w.Kind()) {
			systemWakes = append(systemWakes, w)
		} else {
			s.log.Debug("notification kind, leaving for opportunistic fold",
				"wake_id", w.ID, "kind", w.Kind())
		}
	}

	if len(systemWakes) == 0 {
		return 0, nil
	}

	// Execute system wakes concurrently. Each goroutine is independent —
	// no shared state, no depends_on graph in MVP. Future hardening can
	// add a depends_on registry per wake (e.g., snapshot -> critic_audit).
	var wg sync.WaitGroup
	executed := 0
	var mu sync.Mutex
	// A settlement that fails leaves the wake pending, so the next tick
	// executes its handler AGAIN. That is not a silent condition and it
	// is not the scheduler's normal state: it is collected here and
	// reported by Tick, so the operator sees it in the same place every
	// other tick failure is seen.
	var settlementFailures []error
	for _, w := range systemWakes {
		w := w
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := s.executeOne(ctx, w); err != nil {
				s.log.Error("wake handler failed",
					"wake_id", w.ID, "kind", w.Kind(), "err", err)
				if mErr := s.MarkFired(w.ID, err.Error()); mErr != nil {
					s.log.Error("wake settlement failed — this wake will be EXECUTED AGAIN on the next tick",
						"wake_id", w.ID, "kind", w.Kind(), "err", mErr)
					mu.Lock()
					settlementFailures = append(settlementFailures,
						fmt.Errorf("settle wake %s: %w", w.ID, mErr))
					mu.Unlock()
				}
				return
			}
			if mErr := s.MarkFired(w.ID, ""); mErr != nil {
				s.log.Error("wake settlement failed — this wake will be EXECUTED AGAIN on the next tick",
					"wake_id", w.ID, "kind", w.Kind(), "err", mErr)
				mu.Lock()
				settlementFailures = append(settlementFailures,
					fmt.Errorf("settle wake %s: %w", w.ID, mErr))
				mu.Unlock()
				return
			}
			mu.Lock()
			executed++
			mu.Unlock()
		}()
	}
	wg.Wait()
	if len(settlementFailures) > 0 {
		return executed, fmt.Errorf("tick: %d wake settlement(s) failed; those wakes are still "+
			"pending and their handlers will run again: %w",
			len(settlementFailures), errors.Join(settlementFailures...))
	}
	return executed, nil
}

// dispatchTickHandlers runs all registered tick handlers sequentially.
// A handler that returns a non-nil error is logged but does not prevent
// later tick handlers from running. The handler list is snapshotted
// under the read lock so a handler that re-registers itself cannot
// deadlock against the read lock.
func (s *Scheduler) dispatchTickHandlers(ctx context.Context) {
	s.mu.RLock()
	tickFns := make([]struct {
		name string
		fn   func(ctx context.Context) error
	}, 0, len(s.tickHandlers))
	for name, fn := range s.tickHandlers {
		tickFns = append(tickFns, struct {
			name string
			fn   func(ctx context.Context) error
		}{name, fn})
	}
	s.mu.RUnlock()

	for _, h := range tickFns {
		if err := h.fn(ctx); err != nil {
			s.log.Error("tick handler failed",
				"handler", h.name,
				"err", err)
		}
	}
}

// executeOne runs a single wake's handler under a goroutine, with context
// timeout so a hung handler cannot pin a tick indefinitely.
//
// Logs both an "executing wake" line on entry and a "wake completed" line
// on exit (with duration_ms and err if non-nil). The exit log is the
// trace that proves a handler ran end-to-end — the entry log alone doesn't
// distinguish a fast success from a hung handler killed by ctx.
func (s *Scheduler) executeOne(ctx context.Context, w Wake) error {
	// DISPATCH GATE. A wake whose kind is blocked must not be executed,
	// however it got persisted. The producer-side gate (ScheduleWake in
	// the core module) covers wakes armed from now on; this covers the
	// ones that already exist - created before the gate, by an older
	// binary, or by direct SQL.
	//
	// The refusal is an ERROR on purpose: the caller marks the wake
	// fired with this reason in `last_error`, so the wake is recorded as
	// processed-and-refused (it does NOT retry forever) and the refusal
	// is observable rather than silent.
	if mpminternal.WakeKindBlocked(w.Kind()) {
		return mpminternal.BlockedWakeKindError(w.Kind())
	}
	s.mu.RLock()
	h, ok := s.handlers[w.Kind()]
	s.mu.RUnlock()
	if !ok {
		return fmt.Errorf("no handler registered for kind=%q", w.Kind())
	}
	s.log.Info("executing wake",
		"wake_id", w.ID, "kind", w.Kind(), "reason", truncate(w.Reason, 80))

	start := time.Now()
	done := make(chan error, 1)
	// F-3: pass ctx through to the handler so it can observe cancellation
	// (handlers that respect ctx.Done() return promptly) and so handlers
	// that shell out can use exec.CommandContext(ctx, ...), which
	// propagates cancel to the subprocess tree. Pre-fix, h(w) received
	// no ctx and subprocesses ran with bare exec.Command, leaking the
	// goroutine + subprocess tree past the dispatch boundary on cancel.
	go func() { done <- h(ctx, w) }()
	select {
	case err := <-done:
		elapsed := time.Since(start)
		if err != nil {
			s.log.Error("wake completed",
				"wake_id", w.ID,
				"kind", w.Kind(),
				"duration_ms", elapsed.Milliseconds(),
				"err", err)
		} else {
			s.log.Info("wake completed",
				"wake_id", w.ID,
				"kind", w.Kind(),
				"duration_ms", elapsed.Milliseconds())
		}
		return err
	case <-ctx.Done():
		elapsed := time.Since(start)
		s.log.Error("wake cancelled",
			"wake_id", w.ID,
			"kind", w.Kind(),
			"duration_ms", elapsed.Milliseconds(),
			"err", ctx.Err())
		return fmt.Errorf("handler context cancelled: %w", ctx.Err())
	}
}

func (s *Scheduler) hasHandler(kind string) bool {
	if kind == "notification" {
		return false
	}
	s.mu.RLock()
	_, ok := s.handlers[kind]
	s.mu.RUnlock()
	return ok
}

// computeEarliestDeadline returns the soonest pending deadline that
// the deadline-driven dispatch path can act on.
//
// The deadline arms the timer that fires `dispatchDrainAdHocWakes`
// (scheduler.go:572). That dispatcher only claims notification-kind
// rows (dispatch.go:80-87), so the deadline is the next such row's
// target_time, NOT the next "any fired=0 row" timestamp.
//
// Why this filter matters: unfired scheduled_wakes rows with non-
// notification kinds (cron-injected, cascade_summary, etc.) can pile
// up with target_time in the past while no ad-hoc dispatcher work
// remains. A blanket MIN(fired=0) would return a past timestamp;
// scheduleNextDeadline clamps that to d=0; the timer fires
// immediately; the dispatcher runs once, drains nothing, the cycle
// repeats at zero delay. Result: 100% CPU wedge with no work
// happening.
//
// The filter (`kind IS NULL OR kind=” OR kind='notification'`)
// matches dispatchClaimNextAdHocWake's WHERE clause exactly, so the
// deadline is the soonest moment the dispatcher could possibly
// claim. Returns time.Time{} (zero) when nothing is pending.
//
// The filter is core.WakeNotificationKindFilter, which reads the kind
// through an always-valid-JSON extraction: json_extract() RAISES on
// malformed JSON, so an unguarded call would abort this query on a
// single corrupt metadata row — and this query's error is logged and
// swallowed by scheduleNextDeadline, which then falls back to the
// plain interval. One malformed row would therefore cost the
// scheduler its deadline-driven wake-up for as long as the row
// survives. The always-valid form reads a malformed document as
// untagged (i.e. as a notification) and raises on nothing.
//
// THE CORRUPT ROWS ARE EXCLUDED, and the exclusion is load-bearing.
// This query must match dispatchClaimNextAdHocWake's WHERE clause
// EXACTLY, and the claim does not take a corrupt row. A corrupt row
// that stayed in this query would arm the timer at its (past)
// target_time, the dispatcher would drain nothing, and the cycle
// would repeat at zero delay — the 100% CPU wedge this filter
// exists to prevent. A corrupt row is owned by no partition, so it
// is not a notification, and it is not a deadline.
//
// `now` is currently unused by the SQL but kept in the signature so
// future implementations can substitute server-side clock if the
// database clock drifts.
func (s *Scheduler) computeEarliestDeadline(ctx context.Context, now time.Time) (time.Time, error) {
	var ts sql.NullInt64
	err := s.db.QueryRowContext(ctx, `
		SELECT MIN(t) FROM (
			SELECT target_time AS t FROM scheduled_wakes
			WHERE fired = 0
			  AND `+core.WakeNotificationKindFilter+`
			  AND NOT `+core.WakeMetadataIsCorrupt+`
			UNION ALL
			SELECT next_run_at AS t FROM scheduled_tasks WHERE status = 'active'
		)
	`).Scan(&ts)
	if err != nil {
		return time.Time{}, fmt.Errorf("compute earliest deadline: %w", err)
	}
	if !ts.Valid {
		return time.Time{}, nil
	}
	return time.Unix(ts.Int64, 0), nil
}

// Run is the scheduler's main loop. Blocks until ctx is cancelled.
//
// Loop structure: select on ctx.Done, the in-process wakeCh, the
// ad-hoc deadline timer, and the system maintenance ticker.
//
//   - ctx.Done: shutdown.
//   - wakeCh: in-process wake mutation (same-process writers).
//   - deadlineTimer.C: a pending notification-kind wake is now due;
//     drained via dispatchDrainAdHocWakes.
//   - ticker.C: system maintenance cadence — runs Tick (cron poll +
//     system-kind dispatch + tick handlers).
//
// After every non-shutdown wake-up we recompute the earliest deadline
// and Reset the deadline timer. The deadline sleep is bounded above by
// the `interval` argument (the system maintenance cadence) so cross-
// process wake mutations (mpm call, mpm-mcp) are picked up within
// `min(interval, time_to_next_deadline)` even though those processes
// cannot send to wakeCh.
//
// Latency bounds:
//   - in-process: ~immediate (channel-send latency).
//   - cross-process: bounded by min(interval, time_to_deadline).
//
// `interval` keeps its historical meaning (the system maintenance
// cadence). The default in cmd/mpm-scheduler/main.go is 60s.
func (s *Scheduler) Run(ctx context.Context, interval time.Duration) error {
	if interval < time.Second {
		return errors.New("interval must be >= 1s")
	}
	s.log.Info("scheduler running",
		"interval", interval.String(),
		"db", s.dbPath,
		"mode", "deadline-driven")

	tick := time.NewTicker(interval)
	defer tick.Stop()

	deadlineTimer := time.NewTimer(time.Hour) // dummy; first Reset replaces it
	defer deadlineTimer.Stop()

	// Join the cancelled launcher before the caller closes the DB or singleton lock.
	defer s.launches.Wait()
	defer s.activationWG.Wait()

	// Run once immediately so pre-existing pending work does not wait
	// an interval to be observed. This also seeds scheduler.state.
	s.runOnce(ctx)

	// Initial deadline timer arm (after runOnce so newly-injected cron
	// wakes are visible).
	s.scheduleNextDeadline(ctx, deadlineTimer, interval)

	for {
		// Default false; set only by the tick.C case below so the
		// post-iteration ad-hoc drain runs after the maintenance tick
		// (a long tick may have made earlier deadlines overdue).
		s.lastWakeupWasTick.Store(false)

		select {
		case <-ctx.Done():
			s.log.Info("scheduler stopping", "reason", ctx.Err())
			return nil
		case <-s.wakeCh:
			// in-process mutation — recompute deadline and continue
			s.log.Debug("in-process wake notification — recomputing deadline")
		case <-deadlineTimer.C:
			// ad-hoc deadline elapsed — drain notification-kind wakes
			n, err := dispatchDrainAdHocWakes(ctx, s.db, time.Now(), 100)
			if err != nil {
				s.log.Error("ad-hoc drain failed", "err", err)
			} else if n > 0 {
				s.log.Info("ad-hoc drain executed wakes", "count", n)
			}
		case <-tick.C:
			s.tickCount++
			s.mu.RLock()
			hb := s.heartbeatEvery
			s.mu.RUnlock()
			if hb > 0 && s.tickCount%hb == 0 {
				s.log.Info("scheduler heartbeat",
					"tick", s.tickCount,
					"interval", interval.String())
			}
			if n, err := s.Tick(ctx); err != nil {
				s.log.Error("tick failed", "err", err)
			} else if n > 0 {
				s.log.Info("tick executed system wakes", "count", n)
			}
			s.persistState()
			s.lastWakeupWasTick.Store(true)
		}

		// After every wake-up (except ctx.Done): re-arm the timer AND,
		// if we just ran a maintenance tick, opportunistically drain
		// any ad-hoc wakes that became overdue during the tick (a long
		// Tick may take seconds; a deadline that landed mid-Tick would
		// otherwise wait until the timer fired).
		if s.lastWakeupWasTick.Load() {
			n, err := dispatchDrainAdHocWakes(ctx, s.db, time.Now(), 100)
			if err != nil {
				s.log.Error("post-tick ad-hoc drain failed", "err", err)
			} else if n > 0 {
				s.log.Info("post-tick ad-hoc drain executed wakes", "count", n)
			}
		}
		s.scheduleNextDeadline(ctx, deadlineTimer, interval)
	}
}

// runOnce does an immediate startup sweep: Tick (cron poll + system
// dispatch + tick handlers) and persistState. Called once at scheduler
// start, before the deadline-timer-armed select loop begins. Distinct
// from Tick() only by its inline persistState + log line.
func (s *Scheduler) runOnce(ctx context.Context) {
	if n, err := s.Tick(ctx); err != nil {
		s.log.Error("startup tick failed", "err", err)
	} else if n > 0 {
		s.log.Info("startup tick executed system wakes", "count", n)
	}
	s.persistState()
}

// scheduleNextDeadline recomputes the earliest pending deadline and
// (re)arms the timer. Sleep duration = min(interval, time.Until(earliest))
// when something is pending, else `interval`. d=0 means "fire on the
// next loop iteration" (deadline already past — the drain handler runs
// without further delay).
func (s *Scheduler) scheduleNextDeadline(ctx context.Context, t *time.Timer, interval time.Duration) {
	earliest, err := s.computeEarliestDeadline(ctx, time.Now())
	if err != nil {
		s.log.Error("compute earliest deadline failed", "err", err)
		resetTimer(t, interval)
		return
	}
	var d time.Duration
	if earliest.IsZero() {
		d = interval
	} else {
		d = time.Until(earliest)
		if d <= 0 {
			d = 0 // overdue — fire immediately
		}
		if d > interval {
			d = interval
		}
	}
	resetTimer(t, d)
	if !earliest.IsZero() && d > 0 {
		s.log.Debug("next deadline",
			"delta", d.String(),
			"abs", earliest.UTC().Format(time.RFC3339))
	}
}

// resetTimer safely resets a time.Timer, draining the channel if the
// timer has already fired but the value hasn't yet been read. This is
// the canonical Go pattern documented in the standard library: an
// unserviced timer can deadlock a Reset into spamming zero-delay fires.
func resetTimer(t *time.Timer, d time.Duration) {
	if !t.Stop() {
		select {
		case <-t.C:
		default:
		}
	}
	t.Reset(d)
}

// AcquireLock grabs an exclusive flock on path. Returns the file handle
// (caller must defer Release) or an error if another instance holds it.
func AcquireLock(path string) (*os.File, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("mkdir lock dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open lock file: %w", err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("acquire flock (another scheduler running?): %w", err)
	}
	return f, nil
}

// truncate shortens a string for log output. Used to keep reason fields
// from blowing up logs when they include long URLs or free text.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

// ── Built-in handlers ─────────────────────────────────────────────────────
//
// Each handler is a thin wrapper around an existing CLI tool. Handlers
// return errors; the scheduler translates those into last_error metadata
// and marks fired regardless of outcome (failure isolation).

// SnapshotHandler creates an atomic pre-flight SQLite backup via
// sqlite3 .backup. Replaces pre_critic_snapshot.sh. Writes to the same
// backups/critic-pre/ directory the legacy shell script used.
//
// metadata.label: optional filename suffix (default: epoch). The label
// is restricted to [A-Za-z0-9._-] because it is interpolated into a
// SQL string literal passed to sqlite3; an unconstrained label could
// inject SQL or escape the path. Untrusted labels are dropped to the
// epoch default rather than failing the snapshot.
func SnapshotHandler(ctx context.Context, w Wake) error {
	dbPath := defaultDBPath()
	backupDir := filepath.Join(filepath.Dir(dbPath), "..", "..", "backups", "critic-pre")
	if env := os.Getenv("MPM_BACKUP_DIR"); env != "" {
		backupDir = env
	}
	if err := os.MkdirAll(backupDir, 0o700); err != nil {
		return fmt.Errorf("mkdir backup dir: %w", err)
	}

	label := fmt.Sprintf("%d", time.Now().Unix())
	if l, ok := w.Metadata["label"].(string); ok && l != "" {
		if safe := sanitizeSnapshotLabel(l); safe != "" {
			label = safe
		}
	}
	snapshot := filepath.Join(backupDir, fmt.Sprintf("mpm_pre_critic_%s.db", label))

	// sqlite3 .backup is atomic and WAL-safe; concurrent writers are not blocked.
	// F-3: use exec.CommandContext so the snapshot dies if ctx is cancelled
	// (otherwise the subprocess keeps the SQLite DB write-locked past the
	// daemon's exit window).
	cmd := exec.CommandContext(ctx, "sqlite3", dbPath, fmt.Sprintf(".backup '%s'", snapshot))
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("sqlite3 .backup: %s: %w", strings.TrimSpace(string(out)), err)
	}

	// Verify the snapshot is sane before trusting it as rollback target.
	integ := exec.CommandContext(ctx, "sqlite3", snapshot, "PRAGMA integrity_check;")
	out, err := integ.CombinedOutput()
	if err != nil || strings.TrimSpace(string(out)) != "ok" {
		return fmt.Errorf("integrity_check: %s: %w", strings.TrimSpace(string(out)), err)
	}

	return rotateSnapshots(backupDir, 7)
}

// sanitizeSnapshotLabel restricts a wake-metadata label to a safe
// filename suffix. Returns "" for any input containing characters
// outside [A-Za-z0-9._-] (the snapshot falls back to the epoch
// default in that case rather than failing the snapshot). The
// restriction prevents two injection paths:
//
//  1. SQL injection via the sqlite3 .backup string literal (the
//     label flows into `.backup '...mpm_pre_critic_<label>.db'`).
//  2. Path traversal via ../ (the label becomes part of the
//     destination filename).
//
// Length is capped at 64 chars to keep filenames bounded.
func sanitizeSnapshotLabel(s string) string {
	if len(s) > 64 {
		return ""
	}
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= 'A' && r <= 'Z':
		case r >= '0' && r <= '9':
		case r == '.' || r == '_' || r == '-':
		default:
			return ""
		}
	}
	return s
}

// CriticAuditHandler shells out to the mpm-critic binary for one audit
// cycle. Decoupled from internal/critic/ so the scheduler stays a thin
// dispatcher; the critic evolves independently. If the binary isn't on
// PATH, the handler returns an error so the wake is marked fired with
// last_error (failure isolation).
//
// F-3 (2026-09-04 residual inventory): uses the dispatch ctx directly
// (replaces the prior internal 5-minute timeout ctx that masked the
// scheduler's cancel signal — pre-fix, on SIGTERM the subprocess kept
// running for up to 5 minutes past daemon exit).
//
// D4 (2026-10-28): the critic MUST audit the same substrate the
// scheduler is running against.
//
// The handler used to pass MPM_DB_PATH=defaultDBPath() and nothing
// else, so the critic resolved ITS workspace from the inherited
// MPM_WORKSPACE — which is the scheduler's ENVIRONMENT workspace, not
// necessarily the workspace the scheduler actually opened. When the
// scheduler was pointed at another workspace with --db, the critic
// audited a different database than the scheduler dispatched.
//
// The handler now receives the RESOLVED workspace and database path and
// passes BOTH to the subprocess, so the critic cannot resolve anything
// else.
func CriticAuditHandler(ctx context.Context, w Wake) error {
	return NewCriticAuditHandler(defaultWorkspace(), defaultDBPath())(ctx, w)
}

// NewCriticAuditHandler returns the critic-audit handler bound to a
// specific workspace and database.
//
// The workspace and the database path are captured at construction —
// the scheduler resolves them once, at startup, and every audit cycle
// then uses exactly those.
func NewCriticAuditHandler(workspace, dbPath string) HandlerFunc {
	return func(ctx context.Context, w Wake) error {
		bin := os.Getenv("MPM_CRITIC_BIN")
		if bin == "" {
			bin = "mpm-critic"
		}
		cmd := exec.CommandContext(ctx, bin)
		// The workspace AND the database are both pinned for the
		// child: MPM_WORKSPACE selects the workspace, MPM_DB_PATH
		// restates the workspace's own database. The critic's
		// resolver requires the two to agree, so a child that
		// somehow resolved a different workspace would refuse to
		// start rather than audit the wrong substrate.
		cmd.Env = append(os.Environ(),
			"MPM_WORKSPACE="+workspace,
			"MPM_DB_PATH="+dbPath)
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("mpm-critic: %s: %w", strings.TrimSpace(string(out)), err)
		}
		return nil
	}
}

// GCHandler triggers the existing gc_run sweep. Reads dry_run and aggressive
// flags from wake metadata so per-cycle tuning is possible.
//
// F-3: uses exec.CommandContext so the mpm subprocess dies on cancel.
func GCHandler(ctx context.Context, w Wake) error {
	dryRun := "true"
	if d, ok := w.Metadata["dry_run"].(bool); ok && !d {
		dryRun = "false"
	}
	args := []string{"call", "gc_run", fmt.Sprintf(`{"dry_run":%s}`, dryRun)}
	if a, ok := w.Metadata["aggressive"].(bool); ok && a {
		args[2] = `{"dry_run":false,"aggressive":true}`
	}
	bin, err := resolveMPMBin()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("mpm call gc_run: %s: %w", strings.TrimSpace(string(out)), err)
	}
	return nil
}

// BroadcastHandler triggers an active-dissemination broadcast to receiving
// agents via mpm ops broadcast. Used for high-priority cross-agent pushes.
//
// F-3: uses exec.CommandContext so the mpm subprocess dies on cancel.
func BroadcastHandler(ctx context.Context, w Wake) error {
	target := ""
	if t, ok := w.Metadata["target"].(string); ok {
		target = t
	}
	args := []string{"ops", "broadcast"}
	if target != "" {
		args = append(args, "--target", target)
	}
	bin, err := resolveMPMBin()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, bin, args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("mpm ops broadcast: %s: %w", strings.TrimSpace(string(out)), err)
	}
	return nil
}

// ── Helpers ──────────────────────────────────────────────────────────────

// defaultWorkspace is the workspace this scheduler process is serving.
//
// It is the ENVIRONMENT's workspace — the one the CLI, the MCP server
// and the scheduler all agree on. The scheduler's own --db flag can
// select a different one; when it does, the resolved workspace is
// threaded through the handlers explicitly rather than re-derived here.
func defaultWorkspace() string {
	return mpmcli.ResolveWorkspace()
}

// defaultDBPath is the canonical database of the workspace this process
// is serving.
//
// D4 (2026-10-28): MPM_DB_PATH is NO LONGER read here.
//
// It used to be, and the value it returned was passed to the critic
// subprocess as MPM_DB_PATH. That was how the critic could end up
// auditing a different substrate than the scheduler dispatched against:
// the raw env value was forwarded verbatim, unvalidated, and the
// critic's own Dir(Dir(Dir(path))) derivation then decided what it
// really meant.
//
// The value passed to a child is now the CANONICAL database of the
// RESOLVED workspace — computed once, by config.ResolveTarget, and
// pinned for the child's environment.
func defaultDBPath() string {
	// Workspace-relative, never cwd-relative.
	//
	// This used to probe the current directory for src/db/mpm.db and use it
	// if it happened to exist — the same ghost-DB shape config.GetWorkspace()
	// removed after the 2026-07-21 incident (lesson 59fe3f8ff3e1549e). Under
	// a systemd user unit the working directory is the runtime root, so the
	// probe usually returned the right answer by luck; run the scheduler by
	// hand from a source checkout and it resolved to the checkout's DB
	// instead, so the critic audited a different substrate than the one the
	// scheduler was running against.
	return filepath.Join(defaultWorkspace(), "src", "db", "mpm.db")
}

// rotateSnapshots keeps the most recent N snapshots in dir and deletes
// older ones. Used by SnapshotHandler so the backup directory doesn't
// grow unbounded.
func rotateSnapshots(dir string, keep int) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	type snap struct {
		path  string
		mtime time.Time
	}
	var snaps []snap
	for _, e := range entries {
		if e.IsDir() || !strings.HasPrefix(e.Name(), "mpm_pre_critic_") {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		snaps = append(snaps, snap{
			path:  filepath.Join(dir, e.Name()),
			mtime: fi.ModTime(),
		})
	}
	if len(snaps) <= keep {
		return nil
	}
	// Sort newest first.
	for i := 0; i < len(snaps); i++ {
		for j := i + 1; j < len(snaps); j++ {
			if snaps[j].mtime.After(snaps[i].mtime) {
				snaps[i], snaps[j] = snaps[j], snaps[i]
			}
		}
	}
	for _, s := range snaps[keep:] {
		_ = os.Remove(s.path)
	}
	return nil
}
