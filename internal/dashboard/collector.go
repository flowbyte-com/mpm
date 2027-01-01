package dashboard

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	core "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/activationlaunch"
	"github.com/flowbyte-com/mpm-core/assignment"
	"github.com/flowbyte-com/mpm/internal/activationmonitor"
	"github.com/flowbyte-com/mpm/internal/safetext"
	"github.com/flowbyte-com/mpm/internal/scheduler"
)

const (
	// DefaultMaxList bounds every list section in one dashboard frame.
	DefaultMaxList             = 20
	schedulerStaleAfterSeconds = 300
)

// MonitorInput is the activation monitor observation supplied to Build.
// Update is nil when the monitor could not produce a snapshot; Err carries
// the sanitized reason when one is available.
type MonitorInput struct {
	Update *activationmonitor.Update
	Err    error
}

// CollectorOptions configures the read-only dashboard collector.
type CollectorOptions struct {
	// Now is the display/evaluation clock. Nil uses time.Now.
	Now func() time.Time

	// OpenDB returns a fresh read-only database handle per Build. The
	// collector closes it after the frame is assembled. DB can be injected
	// directly instead (mainly for tests); it is never closed by Build.
	OpenDB func() (core.CoreDB, error)
	DB     core.CoreDB

	// GatewayStatus is the existing gateway status provider adapter.
	GatewayStatus func(context.Context) GatewayView

	// SchedulerStatePath is the scheduler heartbeat file. Empty uses the
	// canonical scheduler.StateFilePath().
	SchedulerStatePath string

	// ObserverLockState probes the existing background-observer lock. Nil
	// uses activationmonitor.ObserverLockActive.
	ObserverLockState func(dbPath string) (bool, error)
	// ObserverDBPath overrides the database path used for the observer
	// probe (mainly for tests with in-memory databases).
	ObserverDBPath string

	// ActivationConfigPath is passed to the existing activation pilot
	// status provider. Empty uses activationlaunch.DefaultConfigPath().
	ActivationConfigPath string

	// MaxList bounds list sections. Zero uses DefaultMaxList.
	MaxList int
}

// Collector builds one read-only dashboard Snapshot from existing providers.
type Collector struct {
	opts CollectorOptions
}

// NewCollector returns a collector with normalized bounds.
func NewCollector(opts CollectorOptions) *Collector {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.MaxList <= 0 {
		opts.MaxList = DefaultMaxList
	}
	if opts.SchedulerStatePath == "" {
		opts.SchedulerStatePath = scheduler.StateFilePath()
	}
	if opts.ObserverLockState == nil {
		opts.ObserverLockState = activationmonitor.ObserverLockActive
	}
	if opts.ActivationConfigPath == "" {
		opts.ActivationConfigPath = activationlaunch.DefaultConfigPath()
	}
	return &Collector{opts: opts}
}

func safeText(raw string, maxBytes int) string {
	text, _, _ := safetext.SanitizeLine(raw, maxBytes)
	return text
}

func safeDetail(err error) string {
	if err == nil {
		return ""
	}
	text := safeText(err.Error(), 240)
	if text == "" {
		return "unavailable"
	}
	return text
}

func formatAge(now time.Time, ts int64) string {
	if ts <= 0 {
		return "unknown"
	}
	sec := now.Unix() - ts
	if sec < 0 {
		sec = 0
	}
	return (time.Duration(sec) * time.Second).String()
}

func displayModel(model, variant string) string {
	model = strings.TrimSpace(model)
	variant = strings.TrimSpace(variant)
	if model == "" {
		return ""
	}
	if variant != "" {
		return model + "#" + variant
	}
	return model
}

// Build assembles one authoritative read-only snapshot. Provider failures are
// reported per component as explicit unavailable/unknown states; Build itself
// does not abort because one component is down.
func (c *Collector) Build(ctx context.Context, input MonitorInput) Snapshot {
	if c == nil {
		c = NewCollector(CollectorOptions{})
	}
	if ctx == nil {
		ctx = context.Background()
	}
	now := c.opts.Now().UTC()

	snap := Snapshot{
		Success:            true,
		Command:            "dashboard",
		ReadOnly:           true,
		GeneratedAt:        now.Unix(),
		GeneratedAtRFC3339: now.Format(time.RFC3339),
		Gateway:            c.gateway(ctx),
		Scheduler:          c.scheduler(now),
	}

	db, closeDB, dbErr := c.acquireDB()
	if closeDB != nil {
		defer closeDB()
	}

	snap.ActivationMonitor = c.monitorHealth(input, db, dbErr)
	snap.RunningAgents = c.runningAgents(input, dbErr)
	snap.RecentSessions = c.recentSessions(input, dbErr)

	if dbErr != nil {
		detail := safeDetail(dbErr)
		snap.CurrentAssignments = CurrentAssignmentsView{Status: StateUnavailable, Items: []AssignmentView{}, Detail: detail}
		snap.QueuedActivations = QueuedActivationsView{Status: StateUnavailable, Items: []QueuedActivationView{}, Detail: detail}
		snap.ActivationBudget = c.budgetWithoutDB(input, detail)
		snap.OmegaCorrespondence = OmegaCorrespondenceView{Status: StateUnavailable, Items: []OmegaMessageView{}, Detail: detail}
		return snap
	}

	snap.CurrentAssignments = c.assignments(db, now)
	snap.QueuedActivations = c.queuedActivations(ctx, db, now)
	snap.ActivationBudget = c.budget(db, input)
	snap.OmegaCorrespondence = c.omegaCorrespondence(ctx, db, now)
	return snap
}

func (c *Collector) acquireDB() (core.CoreDB, func(), error) {
	if c.opts.DB != nil {
		if c.opts.DB.SQLDB() == nil {
			return nil, nil, errors.New("database handle is unavailable")
		}
		return c.opts.DB, nil, nil
	}
	if c.opts.OpenDB == nil {
		return nil, nil, errors.New("database provider is not configured")
	}
	db, err := c.opts.OpenDB()
	if err != nil {
		return nil, nil, err
	}
	if db == nil || db.SQLDB() == nil {
		if db != nil {
			_ = db.Close()
		}
		return nil, nil, errors.New("database is unavailable")
	}
	return db, func() { _ = db.Close() }, nil
}

func (c *Collector) gateway(ctx context.Context) GatewayView {
	if c.opts.GatewayStatus == nil {
		return unavailableGateway("gateway status provider is not configured")
	}
	view := c.opts.GatewayStatus(ctx)
	// Defense in depth: the adapter already sanitizes, but the collector
	// guarantees no unsanitized dynamic string can reach a renderer.
	view.HealthState = safeText(view.HealthState, 32)
	view.HealthObservation = safeText(view.HealthObservation, 160)
	view.HealthObservationReason = safeText(view.HealthObservationReason, 160)
	view.HealthObservationSource = safeText(view.HealthObservationSource, 64)
	view.HealthObservedAt = safeText(view.HealthObservedAt, 64)
	view.HealthRemediation = safeText(view.HealthRemediation, 200)
	view.Detail = safeText(view.Detail, 240)
	if view.Service == "" {
		view.Service = GatewayServiceUnknown
	}
	if view.Connectivity == "" {
		view.Connectivity = GatewayConnectivityUnknown
	}
	if view.Readiness == "" {
		view.Readiness = GatewayReadinessUnknown
	}
	if view.Status == "" {
		view.Status = StateUnknown
	}
	return view
}

func unavailableGateway(detail string) GatewayView {
	return GatewayView{
		Status:       StateUnavailable,
		Service:      GatewayServiceUnavailable,
		Connectivity: GatewayConnectivityUnavailable,
		Readiness:    GatewayReadinessUnavailable,
		Detail:       safeText(detail, 240),
	}
}

func (c *Collector) scheduler(now time.Time) SchedulerView {
	path := c.opts.SchedulerStatePath
	if strings.TrimSpace(path) == "" {
		return SchedulerView{Status: StateUnavailable, Detail: "scheduler state path is unavailable"}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return SchedulerView{Status: StateInactive, Detail: "scheduler state file not found (daemon not running or no heartbeat yet)"}
		}
		return SchedulerView{Status: StateUnavailable, Detail: safeDetail(fmt.Errorf("read scheduler state: %w", err))}
	}
	var state struct {
		LastTickUnix       int64  `json:"last_tick_unix"`
		ProcessStartedUnix int64  `json:"process_started_unix"`
		TickCount          uint64 `json:"tick_count"`
		PID                int    `json:"pid"`
		LastStatus         string `json:"last_status"`
		LastError          string `json:"last_error"`
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return SchedulerView{Status: StateUnknown, Detail: "scheduler state file is unreadable or corrupt"}
	}
	out := SchedulerView{
		LastTickAt: state.LastTickUnix,
		TickCount:  state.TickCount,
		PID:        state.PID,
		LastError:  safeText(state.LastError, 160),
	}
	if state.LastTickUnix > 0 {
		if state.LastTickUnix <= now.Unix() {
			out.LastTickAgeSeconds = now.Unix() - state.LastTickUnix
		}
	}
	if state.ProcessStartedUnix > 0 && state.ProcessStartedUnix <= now.Unix() {
		out.UptimeSeconds = now.Unix() - state.ProcessStartedUnix
	}
	switch {
	case strings.EqualFold(strings.TrimSpace(state.LastStatus), "error"):
		out.Status = StateUnhealthy
		out.Detail = "scheduler reported an error"
	case state.LastTickUnix <= 0:
		out.Status = StateUnknown
		out.Detail = "scheduler has not recorded a tick"
	case out.LastTickAgeSeconds > schedulerStaleAfterSeconds:
		out.Status = StateUnhealthy
		out.Detail = fmt.Sprintf("scheduler heartbeat stalled (last tick %ds ago; threshold %ds)", out.LastTickAgeSeconds, schedulerStaleAfterSeconds)
	default:
		out.Status = StateHealthy
	}
	return out
}

func (c *Collector) monitorHealth(input MonitorInput, db core.CoreDB, dbErr error) MonitorHealthView {
	out := MonitorHealthView{
		Status:             StateUnknown,
		BackgroundObserver: ObserverUnknown,
	}
	switch {
	case input.Err != nil:
		out.Status = StateUnavailable
		out.Detail = safeDetail(input.Err)
	case input.Update != nil:
		out.Status = StateHealthy
		if dbErr != nil {
			out.Status = StateDegraded
			out.Detail = "supplementary dashboard database read unavailable: " + safeDetail(dbErr)
		}
	case input.Update == nil:
		out.Status = StateUnknown
		out.Detail = "no activation monitor snapshot yet"
	}
	if input.Update != nil {
		out.LastSnapshotAt = safeText(input.Update.Snapshot.GeneratedAtRFC3339, 64)
	}

	dbPath := c.opts.ObserverDBPath
	if dbPath == "" && db != nil {
		dbPath = db.DBPath()
	}
	if dbPath == "" {
		if dbErr != nil {
			out.BackgroundObserver = ObserverUnavailable
		}
		return out
	}
	active, err := c.opts.ObserverLockState(dbPath)
	if err != nil {
		out.BackgroundObserver = ObserverUnknown
		if out.Detail == "" {
			out.Detail = "background observer state unavailable: " + safeDetail(err)
		}
		return out
	}
	if active {
		out.BackgroundObserver = ObserverActive
	} else {
		out.BackgroundObserver = ObserverInactive
	}
	return out
}

func (c *Collector) onlineStatus(input MonitorInput, dbErr error) (State, string) {
	if input.Err != nil {
		return StateUnavailable, safeDetail(input.Err)
	}
	if input.Update == nil {
		return StateUnknown, "no activation monitor snapshot yet"
	}
	if dbErr != nil {
		return StateDegraded, "supplementary dashboard database read unavailable: " + safeDetail(dbErr)
	}
	return StateHealthy, ""
}

func (c *Collector) runningAgents(input MonitorInput, dbErr error) RunningAgentsView {
	status, detail := c.onlineStatus(input, dbErr)
	out := RunningAgentsView{Status: status, Detail: detail, Items: []RunningAgentView{}}
	if input.Err != nil || input.Update == nil {
		return out
	}
	now := c.opts.Now().UTC()
	for _, s := range input.Update.Snapshot.ActiveSessions {
		elapsedSec := s.ElapsedSeconds
		elapsed := s.Elapsed
		if s.StartedAt > 0 {
			elapsedSec = now.Unix() - s.StartedAt
			if elapsedSec < 0 {
				elapsedSec = 0
			}
			elapsed = (time.Duration(elapsedSec) * time.Second).String()
		}
		out.Items = append(out.Items, RunningAgentView{
			Agent:               safeText(s.Agent, 64),
			Model:               safeText(s.Model, 160),
			ModelVariant:        safeText(s.ModelVariant, 64),
			State:               safeText(s.State, 32),
			Elapsed:             elapsed,
			ElapsedSeconds:      elapsedSec,
			StartedAt:           s.StartedAt,
			NativeSessionID:     safeText(s.NativeSessionID, 128),
			AttemptID:           safeText(s.AttemptID, 64),
			RequestID:           safeText(s.RequestID, 64),
			ProjectID:           safeText(s.ProjectID, 64),
			CommissionMessageID: safeText(s.MessageID, 64),
			ActivityStatus:      safeText(s.Watchdog.ActivityStatus, 32),
			LongRunExceeded:     s.Watchdog.LongRunExceeded,
		})
	}
	out.Count = len(out.Items)
	return out
}

func (c *Collector) recentSessions(input MonitorInput, dbErr error) RecentSessionsView {
	status, detail := c.onlineStatus(input, dbErr)
	out := RecentSessionsView{Status: status, Detail: detail, Items: []RecentSessionView{}}
	if input.Err != nil || input.Update == nil {
		return out
	}
	for _, s := range input.Update.Snapshot.RecentSessions {
		outcome := ""
		if s.TerminalOutcome != nil {
			outcome = *s.TerminalOutcome
		}
		item := RecentSessionView{
			Agent:                    safeText(s.Agent, 64),
			Model:                    safeText(s.Model, 160),
			ModelVariant:             safeText(s.ModelVariant, 64),
			NativeSessionID:          safeText(s.NativeSessionID, 128),
			State:                    safeText(s.State, 32),
			Outcome:                  safeText(outcome, 32),
			TerminalClass:            safeText(s.Watchdog.TerminalClass, 32),
			TimeoutStatus:            safeText(s.Watchdog.TimeoutStatus, 32),
			TimeoutEvidence:          safeText(s.Watchdog.TimeoutEvidence, 128),
			ReplyStatus:              safeText(s.Watchdog.ReplyStatus, 32),
			ReplyEvidence:            safeText(s.Watchdog.ReplyEvidence, 128),
			Elapsed:                  s.Elapsed,
			ElapsedSeconds:           s.ElapsedSeconds,
			AttemptID:                safeText(s.AttemptID, 64),
			RequestID:                safeText(s.RequestID, 64),
			ProjectID:                safeText(s.ProjectID, 64),
			CompletionScope:          safeText(s.CompletionScope, 64),
			CommissionedWorkVerified: s.CommissionedWorkVerified,
		}
		if item.State != "succeeded" {
			var reasons []string
			if item.TerminalClass != "" {
				reasons = append(reasons, "terminal_class="+item.TerminalClass)
			}
			if item.TimeoutStatus != "" {
				reasons = append(reasons, "timeout_status="+item.TimeoutStatus)
			}
			if item.TimeoutEvidence != "" {
				reasons = append(reasons, "timeout_evidence="+item.TimeoutEvidence)
			}
			if len(reasons) == 0 {
				reasons = append(reasons, "reason_not_recorded")
			}
			item.FailureReasons = reasons
			item.FailureReason = strings.Join(reasons, " ")
		}
		out.Items = append(out.Items, item)
	}
	out.Count = len(out.Items)
	return out
}

func (c *Collector) assignments(db core.CoreDB, now time.Time) CurrentAssignmentsView {
	out := CurrentAssignmentsView{Status: StateHealthy, Items: []AssignmentView{}}
	store := assignment.NewStore(db)
	limit := c.opts.MaxList
	// The existing Inbox filter ANDs multiple States, so ask once per live
	// state and merge the bounded results in the collector.
	liveStates := []string{"enqueued", "delivered", "acknowledged", "accepted", "in_progress"}
	var rows []*assignment.Assignment
	for _, state := range liveStates {
		found, err := store.Inbox(assignment.InboxQuery{States: []string{state}, Limit: limit + 1})
		if err != nil {
			out.Status = StateUnavailable
			out.Detail = safeDetail(err)
			return out
		}
		rows = append(rows, found...)
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].CreatedAt != rows[j].CreatedAt {
			return rows[i].CreatedAt > rows[j].CreatedAt
		}
		return rows[i].ID > rows[j].ID
	})
	if len(rows) > limit {
		rows = rows[:limit]
		out.Truncated = true
	}
	for _, a := range rows {
		if a == nil {
			continue
		}
		out.Items = append(out.Items, AssignmentView{
			ID:        safeText(a.ID, 64),
			ProjectID: safeText(a.ProjectID, 64),
			Recipient: safeText(a.Recipient, 64),
			Owner:     safeText(a.Owner, 64),
			Role:      safeText(a.Role, 32),
			State:     safeText(a.State, 32),
			Title:     safeText(a.Title, 120),
			CreatedAt: a.CreatedAt,
			Age:       formatAge(now, a.CreatedAt),
		})
	}
	out.Count = len(out.Items)
	return out
}

func (c *Collector) queuedActivations(ctx context.Context, db core.CoreDB, now time.Time) QueuedActivationsView {
	out := QueuedActivationsView{Status: StateHealthy, DispatchStatus: StateHealthy, Items: []QueuedActivationView{}}
	limit := c.opts.MaxList
	sqlDB := db.SQLDB()
	if sqlDB == nil {
		out.Status = StateUnavailable
		out.Detail = "read-only database handle is unavailable"
		return out
	}
	settings, settingsErr := activationlaunch.LoadPilotSettingsChecked(db)
	policy, _, policyErr := activationlaunch.ResolvePolicyForRemote(db, c.opts.ActivationConfigPath)
	policyValid := settingsErr == nil && policyErr == nil && policy.Validate() == nil
	dispatchSeen := map[string]bool{}
	dispatchInfoErr := settingsErr != nil || policyErr != nil
	rows, err := sqlDB.QueryContext(ctx,
		`SELECT id, project_id, target, message_id, created_at,
		        COALESCE(NULLIF(selected_model, ''), requested_model),
		        COALESCE(NULLIF(selected_variant, ''), requested_variant)
		   FROM activation_requests
		  WHERE state = 'queued'
		  ORDER BY created_at ASC, id ASC
		  LIMIT ?`, limit+1)
	if err != nil {
		out.Status = StateUnavailable
		out.Detail = safeDetail(fmt.Errorf("queued activations: %w", err))
		return out
	}
	defer rows.Close()
	total := 0
	if err := sqlDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM activation_requests WHERE state = 'queued'`).Scan(&total); err != nil {
		out.Status = StateUnavailable
		out.Detail = safeDetail(fmt.Errorf("queued activation count: %w", err))
		return out
	}
	for rows.Next() {
		var id, project, target, messageID, model, variant string
		var created int64
		if err := rows.Scan(&id, &project, &target, &messageID, &created, &model, &variant); err != nil {
			out.Status = StateUnavailable
			out.Detail = safeDetail(fmt.Errorf("scan queued activation: %w", err))
			return out
		}
		item := QueuedActivationView{
			ID:           safeText(id, 64),
			ProjectID:    safeText(project, 64),
			Target:       safeText(target, 64),
			MessageID:    safeText(messageID, 64),
			Model:        safeText(model, 160),
			ModelVariant: safeText(variant, 64),
			CreatedAt:    created,
			Age:          formatAge(now, created),
		}
		if !dispatchInfoErr {
			barriers, orphans := activationlaunch.QueuedDispatchObstructions(ctx, db, item.ID, project, target, model, variant, settings, policy, policyValid, now.UTC().Unix())
			if len(barriers) > 0 {
				item.DispatchBlockers = barriers
				item.DispatchBarrier = barriers[0]
				if created > 0 && now.UTC().Unix() > created {
					item.DispatchAgeSeconds = now.UTC().Unix() - created
				}
				item.DispatchAge = formatAge(now, created)
				if len(out.DispatchBarriers) == 0 {
					out.DispatchBlocker = barriers[0]
				}
				for _, b := range barriers {
					if !dispatchSeen[b] {
						dispatchSeen[b] = true
						out.DispatchBarriers = append(out.DispatchBarriers, b)
					}
				}
				if item.DispatchAgeSeconds > out.DispatchAgeSeconds {
					out.DispatchAgeSeconds = item.DispatchAgeSeconds
					out.DispatchAge = item.DispatchAge
				}
				if hasDashboardString(barriers, "occupancy_unknown") {
					item.DispatchRecovery = "occupancy_reconcile"
					if out.DispatchRecovery == "" && len(orphans) > 0 {
						out.DispatchRecovery = "occupancy_reconcile receipt=" + safeText(orphans[0].Receipt, 32)
						out.DispatchRecoveryNote = "scheduler retries exact-session evidence reconciliation each tick; persistent occupancy_unknown requires exact-session verification (no forced release)"
					}
				}
				out.DispatchStatus = StateDegraded
			}
		}
		out.Items = append(out.Items, item)
	}
	if err := rows.Err(); err != nil {
		out.Status = StateUnavailable
		out.Detail = safeDetail(fmt.Errorf("queued activations rows: %w", err))
		return out
	}
	out.Count = total
	out.Truncated = total > len(out.Items)
	if dispatchInfoErr && total > 0 {
		out.DispatchStatus = StateUnknown
		if out.DispatchRecoveryNote == "" {
			out.DispatchRecoveryNote = "activation settings or policy unavailable; dispatch blockers cannot be projected"
		}
	}
	return out
}

func hasDashboardString(items []string, want string) bool {
	for _, item := range items {
		if item == want {
			return true
		}
	}
	return false
}

func (c *Collector) budgetWithoutDB(input MonitorInput, detail string) ActivationBudgetView {
	activeAttempts, activeSessions := activeCounts(input)
	return ActivationBudgetView{
		Status:         StateUnavailable,
		ActiveAttempts: activeAttempts,
		ActiveSessions: activeSessions,
		Detail:         detail,
	}
}

func activeCounts(input MonitorInput) (attempts int, sessions int) {
	if input.Err != nil || input.Update == nil {
		return 0, 0
	}
	seen := map[string]struct{}{}
	for _, s := range input.Update.Snapshot.ActiveSessions {
		attempts++
		key := s.NativeSessionID
		if key == "" {
			key = "attempt:" + s.AttemptID
		}
		seen[key] = struct{}{}
	}
	return attempts, len(seen)
}

func (c *Collector) budget(db core.CoreDB, input MonitorInput) ActivationBudgetView {
	out := ActivationBudgetView{Status: StateUnavailable}
	out.ActiveAttempts, out.ActiveSessions = activeCounts(input)

	status, err := activationlaunch.BuildPilotStatusAt(db, c.opts.ActivationConfigPath, activationlaunch.ApprovedPolicy{}, "", c.opts.Now())
	if err != nil {
		out.Detail = safeDetail(fmt.Errorf("activation budget: %w", err))
		return out
	}
	out.Enabled = status.Enabled
	out.EffectiveEnabled = status.EffectiveEnabled
	out.Armed = status.ArmedAt > 0
	out.ArmedAt = status.ArmedAt
	out.ExpiresAt = status.ExpiresAt
	if status.ExpiresAt > 0 {
		out.ExpiresAtRFC3339 = time.Unix(status.ExpiresAt, 0).UTC().Format(time.RFC3339)
	}
	out.Expired = status.Expired
	out.TimeRemainingSeconds = status.TimeRemainingSeconds
	out.UnlimitedLaunches = status.UnlimitedLaunches
	out.PolicySource = safeText(status.PolicySource, 64)
	out.PolicyValid = status.PolicyValid
	out.MaxInflight = status.MaxInflight
	out.MaxQueue = status.MaxQueue
	out.MaxTotalLaunches = status.MaxTotalLaunches
	out.RequestsAdmitted = status.Budget.RequestsAdmitted
	out.LaunchesPerformed = status.Budget.LaunchesPerformed
	out.Used = status.Budget.Used
	out.Remaining = status.Budget.Remaining
	out.Exhausted = status.Budget.Exhausted
	if out.MaxInflight > 0 {
		out.ConcurrencyUtilizationPct = out.ActiveSessions * 100 / out.MaxInflight
	}
	switch {
	case !out.Armed:
		out.Status = StateInactive
		out.Detail = "activation pilot is not armed"
	case !out.Enabled:
		out.Status = StateInactive
		out.Detail = "activation pilot is disabled"
	case out.Expired:
		out.Status = StateExpired
		out.Detail = "activation authority window is expired"
	case out.Exhausted:
		out.Status = StateExhausted
		out.Detail = "armed lifetime launch budget is exhausted"
	default:
		out.Status = StateHealthy
	}
	return out
}

func (c *Collector) omegaCorrespondence(ctx context.Context, db core.CoreDB, now time.Time) OmegaCorrespondenceView {
	out := OmegaCorrespondenceView{Status: StateHealthy, Items: []OmegaMessageView{}}
	limit := c.opts.MaxList
	sqlDB := db.SQLDB()
	if sqlDB == nil {
		out.Status = StateUnavailable
		out.Detail = "read-only database handle is unavailable"
		return out
	}
	total := 0
	if err := sqlDB.QueryRowContext(ctx, `SELECT COUNT(*) FROM pigeonhole_messages
		  WHERE (lower(sender) = 'omega' OR lower(recipient) = 'omega')
		    AND acknowledged_at IS NULL`).Scan(&total); err != nil {
		out.Status = StateUnavailable
		out.Detail = safeDetail(fmt.Errorf("omega correspondence count: %w", err))
		return out
	}
	rows, err := sqlDB.QueryContext(ctx,
		`SELECT id, project_id, sender, recipient, created_at, read_at
		   FROM pigeonhole_messages
		  WHERE (lower(sender) = 'omega' OR lower(recipient) = 'omega')
		    AND acknowledged_at IS NULL
		  ORDER BY created_at DESC, id DESC
		  LIMIT ?`, limit+1)
	if err != nil {
		out.Status = StateUnavailable
		out.Detail = safeDetail(fmt.Errorf("omega correspondence: %w", err))
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id, project, sender, recipient string
		var created int64
		var readAt sql.NullInt64
		if err := rows.Scan(&id, &project, &sender, &recipient, &created, &readAt); err != nil {
			out.Status = StateUnavailable
			out.Detail = safeDetail(fmt.Errorf("scan omega correspondence: %w", err))
			return out
		}
		direction := "to_omega"
		if strings.EqualFold(strings.TrimSpace(sender), "omega") {
			direction = "from_omega"
		}
		out.Items = append(out.Items, OmegaMessageView{
			ID:        safeText(id, 64),
			ProjectID: safeText(project, 64),
			Direction: direction,
			Sender:    safeText(sender, 64),
			Recipient: safeText(recipient, 64),
			CreatedAt: created,
			Age:       formatAge(now, created),
			Read:      readAt.Valid,
			Acked:     false,
		})
	}
	if err := rows.Err(); err != nil {
		out.Status = StateUnavailable
		out.Detail = safeDetail(fmt.Errorf("omega correspondence rows: %w", err))
		return out
	}
	out.Outstanding = total
	out.Truncated = total > len(out.Items)
	return out
}
