package activationmonitor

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
)

const (
	// DefaultRecentWindow is how far back a terminal activation attempt is
	// shown as recently completed.
	DefaultRecentWindow = 24 * time.Hour
	// DefaultRecentSessionLimit bounds the recently-completed section.
	DefaultRecentSessionLimit = 20
	// DefaultReportLimit bounds the recent agent-report metadata list.
	DefaultReportLimit = 20
	// DefaultMaxOutputSessions bounds how many sessions have runtime output
	// fetched in one snapshot (active sessions take priority).
	DefaultMaxOutputSessions = 3
	// DefaultOutputRefreshInterval throttles repeated read-only output
	// queries for one active session. Idle monitor state performs no queries.
	DefaultOutputRefreshInterval = 2 * time.Second
	// DefaultOutputFailureBackoff avoids repeatedly spawning a failing
	// read-only runtime query on every database event.
	DefaultOutputFailureBackoff = 30 * time.Second
	// DefaultOutputMaxMessages bounds assistant messages requested per session.
	DefaultOutputMaxMessages = 8
	// DefaultOutputMaxBytes bounds the sanitized session-output excerpt.
	DefaultOutputMaxBytes = 2048

	CompletionScopeNativeOnly = "native_session_outcome_only"
	CommissionedWorkNote      = "native session outcome only; commissioned work is verified only by durable report/review evidence"
	OutputSourceLabel         = "opencode session.message.list (assistant-only, redacted, bounded)"
)

// ErrDatabaseUnavailable reports that the authoritative database path is
// temporarily absent (for example during watched-directory replacement) or
// could not be re-opened read-only. Live callers may keep their event watch
// active and retry on the next filesystem event rather than reporting stale
// rows from an unlinked handle.
var ErrDatabaseUnavailable = errors.New("activation monitor: authoritative database unavailable")

// OutputReader is the existing read-only OpenCode message-stream mechanism.
// *opencode.Inspector satisfies it. Implementations must not launch a
// session or mutate the host store.
type OutputReader interface {
	RecentAssistantMessages(ctx context.Context, sessionID string, maxMessages int) ([]string, error)
}

// Options controls the read-only monitor.
type Options struct {
	RecentWindow          time.Duration
	RecentSessionLimit    int
	ReportLimit           int
	MaxOutputSessions     int
	OutputRefreshInterval time.Duration
	OutputFailureBackoff  time.Duration
	OutputMaxMessages     int
	OutputMaxBytes        int
	OutputReader          OutputReader
	Now                   func() time.Time
	// ReopenDB re-opens the authoritative database read-only after the file
	// identity is replaced or its path disappears and reappears. Nil keeps
	// the supplied handle fixed (unit fixtures / --once).
	ReopenDB func() (core.CoreDB, error)
}

func (o Options) normalized() Options {
	if o.RecentWindow <= 0 {
		o.RecentWindow = DefaultRecentWindow
	}
	if o.RecentSessionLimit <= 0 {
		o.RecentSessionLimit = DefaultRecentSessionLimit
	}
	if o.ReportLimit <= 0 {
		o.ReportLimit = DefaultReportLimit
	}
	if o.MaxOutputSessions <= 0 {
		o.MaxOutputSessions = DefaultMaxOutputSessions
	}
	if o.OutputRefreshInterval < 0 {
		o.OutputRefreshInterval = 0
	}
	if o.OutputRefreshInterval == 0 {
		o.OutputRefreshInterval = DefaultOutputRefreshInterval
	}
	if o.OutputFailureBackoff <= 0 {
		o.OutputFailureBackoff = DefaultOutputFailureBackoff
	}
	if o.OutputMaxMessages <= 0 {
		o.OutputMaxMessages = DefaultOutputMaxMessages
	}
	if o.OutputMaxBytes <= 0 {
		o.OutputMaxBytes = DefaultOutputMaxBytes
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

type SessionOutputView struct {
	Status       string `json:"status"`
	Source       string `json:"source,omitempty"`
	Text         string `json:"text,omitempty"`
	Bytes        int    `json:"bytes"`
	Truncated    bool   `json:"truncated"`
	Redacted     bool   `json:"redacted"`
	MessageCount int    `json:"message_count,omitempty"`
	Note         string `json:"note,omitempty"`
}

type SessionView struct {
	AttemptID                string            `json:"attempt_id"`
	RequestID                string            `json:"request_id"`
	ProjectID                string            `json:"project_id"`
	MessageID                string            `json:"message_id,omitempty"`
	Agent                    string            `json:"agent"`
	Model                    string            `json:"model"`
	ModelVariant             string            `json:"model_variant,omitempty"`
	NativeSessionID          string            `json:"native_session_id"`
	State                    string            `json:"state"`
	RequestState             string            `json:"request_state"`
	Active                   bool              `json:"active"`
	Terminal                 bool              `json:"terminal"`
	TerminalOutcome          *string           `json:"terminal_outcome"`
	NativeSessionTerminal    bool              `json:"native_session_terminal"`
	CompletionScope          string            `json:"completion_scope"`
	CommissionedWorkVerified bool              `json:"commissioned_work_verified"`
	CommissionedWorkNote     string            `json:"commissioned_work_note"`
	StartedAt                int64             `json:"started_at"`
	ElapsedSeconds           int64             `json:"elapsed_seconds"`
	Elapsed                  string            `json:"elapsed"`
	Output                   SessionOutputView `json:"output"`
}

type AgentReportView struct {
	ID             string `json:"id"`
	ProjectID      string `json:"project_id"`
	Sender         string `json:"sender"`
	Recipient      string `json:"recipient"`
	Subject        string `json:"subject"`
	Reference      string `json:"reference,omitempty"`
	ReplyTo        string `json:"reply_to,omitempty"`
	CreatedAt      int64  `json:"created_at"`
	ElapsedSeconds int64  `json:"elapsed_seconds"`
	Elapsed        string `json:"elapsed"`
}

type Snapshot struct {
	GeneratedAt         int64             `json:"generated_at"`
	GeneratedAtRFC3339  string            `json:"generated_at_rfc3339"`
	RecentWindowSeconds int64             `json:"recent_window_seconds"`
	ActiveSessions      []SessionView     `json:"active_sessions"`
	RecentSessions      []SessionView     `json:"recent_sessions"`
	RecentAgentReports  []AgentReportView `json:"recent_agent_reports"`
}

type Event struct {
	Key       string `json:"key"`
	Kind      string `json:"kind"`
	Title     string `json:"title"`
	Body      string `json:"body"`
	AttemptID string `json:"attempt_id,omitempty"`
	ReportID  string `json:"report_id,omitempty"`
	Agent     string `json:"agent,omitempty"`
	State     string `json:"state,omitempty"`
	SessionID string `json:"native_session_id,omitempty"`
	Sender    string `json:"sender,omitempty"`
	Recipient string `json:"recipient,omitempty"`
}

type Update struct {
	Snapshot Snapshot
	Events   []Event
	Baseline bool
	Changed  bool
}

type outputCacheEntry struct {
	view SessionOutputView
	at   time.Time
	ok   bool
}

// Monitor reconciles the read-only view and deduplicates event notifications.
type Monitor struct {
	db          core.CoreDB
	dbPath      string
	dbInfo      os.FileInfo
	opts        Options
	seen        map[string]struct{}
	outputCache map[string]outputCacheEntry
	initialized bool
	lastSig     string
	last        Snapshot
}

// New builds a read-only monitor over an existing database handle. It never
// opens or initialises a database itself.
func New(db core.CoreDB, opts Options) (*Monitor, error) {
	if db == nil || db.SQLDB() == nil {
		return nil, errors.New("activation monitor: database is required")
	}
	m := &Monitor{
		db:          db,
		dbPath:      db.DBPath(),
		opts:        opts.normalized(),
		seen:        map[string]struct{}{},
		outputCache: map[string]outputCacheEntry{},
	}
	if m.opts.ReopenDB != nil && m.dbPath != "" {
		if info, err := os.Stat(m.dbPath); err == nil {
			m.dbInfo = info
		}
	}
	return m, nil
}

// Close releases the currently held read-only database handle. It is safe to
// call multiple times and does not touch any files.
func (m *Monitor) Close() error {
	if m == nil || m.db == nil {
		return nil
	}
	err := m.db.Close()
	m.db = nil
	m.dbInfo = nil
	return err
}

func (m *Monitor) dropDatabase() {
	if m.db != nil {
		_ = m.db.Close()
		m.db = nil
	}
	m.dbInfo = nil
	m.outputCache = map[string]outputCacheEntry{}
}

// ensureDatabase verifies the authoritative path still refers to the same
// regular file as the held read-only handle. On atomic replacement or
// disappearance it closes the stale handle (never silently reads the old
// unlinked inode) and re-opens read-only when ReopenDB is configured.
func (m *Monitor) ensureDatabase() error {
	if m.opts.ReopenDB == nil {
		if m.db == nil || m.db.SQLDB() == nil {
			return fmt.Errorf("%w: database handle is unavailable", ErrDatabaseUnavailable)
		}
		return nil
	}
	if m.dbPath == "" {
		return fmt.Errorf("%w: database path is unknown", ErrDatabaseUnavailable)
	}
	info, err := os.Stat(m.dbPath)
	if err != nil {
		m.dropDatabase()
		return fmt.Errorf("%w: %s: %v", ErrDatabaseUnavailable, m.dbPath, err)
	}
	if !info.Mode().IsRegular() {
		m.dropDatabase()
		return fmt.Errorf("%w: %s is not a regular database file", ErrDatabaseUnavailable, m.dbPath)
	}
	if m.db != nil && m.dbInfo != nil && os.SameFile(m.dbInfo, info) && m.db.SQLDB() != nil {
		return nil
	}
	m.dropDatabase()
	newDB, err := m.opts.ReopenDB()
	if err != nil {
		return fmt.Errorf("%w: re-open read-only database: %v", ErrDatabaseUnavailable, err)
	}
	if newDB == nil || newDB.SQLDB() == nil {
		if newDB != nil {
			_ = newDB.Close()
		}
		return fmt.Errorf("%w: re-open returned no database handle", ErrDatabaseUnavailable)
	}
	openedInfo, statErr := os.Stat(m.dbPath)
	if statErr != nil || !os.SameFile(info, openedInfo) {
		// The path changed again while we were opening it. Fail closed for
		// this event; the watch will report the next change and retry.
		_ = newDB.Close()
		return fmt.Errorf("%w: database path changed during re-open", ErrDatabaseUnavailable)
	}
	m.db = newDB
	m.dbPath = newDB.DBPath()
	m.dbInfo = openedInfo
	return nil
}

// Snapshot builds the current read-only view without modifying dedupe state.
func (m *Monitor) Snapshot(ctx context.Context) (Snapshot, error) {
	if m == nil {
		return Snapshot{}, errors.New("activation monitor: monitor is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	snap, err := m.snapshotOnce(ctx)
	if err == nil || m.opts.ReopenDB == nil || errors.Is(err, ErrDatabaseUnavailable) || ctx.Err() != nil {
		return snap, err
	}
	// A query failed on the current handle. If the path was replaced or the
	// handle became stale, force one read-only re-open and retry once.
	m.dropDatabase()
	if reopenErr := m.ensureDatabase(); reopenErr != nil {
		return Snapshot{}, reopenErr
	}
	return m.snapshotOnce(ctx)
}

func (m *Monitor) snapshotOnce(ctx context.Context) (Snapshot, error) {
	if err := m.ensureDatabase(); err != nil {
		return Snapshot{}, err
	}
	now := m.opts.Now().UTC()
	active, recent, err := m.querySessions(ctx, now)
	if err != nil {
		return Snapshot{}, err
	}
	reports, err := m.queryReports(ctx, now)
	if err != nil {
		return Snapshot{}, err
	}
	m.enrichOutput(ctx, now, active, recent)
	if active == nil {
		active = []SessionView{}
	}
	if recent == nil {
		recent = []SessionView{}
	}
	if reports == nil {
		reports = []AgentReportView{}
	}
	return Snapshot{
		GeneratedAt:         now.Unix(),
		GeneratedAtRFC3339:  now.Format(time.RFC3339),
		RecentWindowSeconds: int64(m.opts.RecentWindow / time.Second),
		ActiveSessions:      active,
		RecentSessions:      recent,
		RecentAgentReports:  reports,
	}, nil
}

// Refresh reconciles authoritative state, updates duplicate suppression and
// returns the changed snapshot and any new events. The first Refresh is the
// startup baseline: it marks existing records as seen and emits no events.
func (m *Monitor) Refresh(ctx context.Context) (Update, error) {
	snap, err := m.Snapshot(ctx)
	if err != nil {
		return Update{}, err
	}
	events := make([]Event, 0)
	baseline := !m.initialized
	if baseline {
		m.markBaselineSeen(snap)
		m.initialized = true
	} else {
		events = m.collectEvents(snap)
	}
	sig := snapshotSignature(snap)
	changed := baseline || sig != m.lastSig || len(events) > 0
	m.last = snap
	m.lastSig = sig
	return Update{Snapshot: snap, Events: events, Baseline: baseline, Changed: changed}, nil
}

func (m *Monitor) markBaselineSeen(snap Snapshot) {
	for _, s := range append(append([]SessionView{}, snap.ActiveSessions...), snap.RecentSessions...) {
		m.seen[sessionLaunchKey(s.AttemptID)] = struct{}{}
		if key := sessionTerminalKey(s); key != "" {
			m.seen[key] = struct{}{}
		}
	}
	for _, r := range snap.RecentAgentReports {
		m.seen[reportKey(r.ID)] = struct{}{}
	}
}

func (m *Monitor) collectEvents(snap Snapshot) []Event {
	events := make([]Event, 0)
	push := func(ev Event) {
		if _, ok := m.seen[ev.Key]; ok {
			return
		}
		m.seen[ev.Key] = struct{}{}
		events = append(events, ev)
	}
	sessions := append(append([]SessionView{}, snap.ActiveSessions...), snap.RecentSessions...)
	sort.SliceStable(sessions, func(i, j int) bool {
		if sessions[i].StartedAt != sessions[j].StartedAt {
			return sessions[i].StartedAt < sessions[j].StartedAt
		}
		return sessions[i].AttemptID < sessions[j].AttemptID
	})
	for _, s := range sessions {
		if s.AttemptID == "" {
			continue
		}
		launchKey := sessionLaunchKey(s.AttemptID)
		if _, seen := m.seen[launchKey]; !seen {
			push(Event{
				Key: launchKey, Kind: "launch",
				Title:     "MPM agent launched: " + safeLabel(s.Agent, 64),
				Body:      sessionEventBody(s, "launch"),
				AttemptID: s.AttemptID, Agent: s.Agent, State: s.State, SessionID: s.NativeSessionID,
			})
		}
		if s.Terminal {
			key := sessionTerminalKey(s)
			if _, seen := m.seen[key]; !seen {
				kind := "completion"
				title := "MPM agent completed: " + safeLabel(s.Agent, 64)
				if s.State == "failed" || s.State == "stale" {
					kind = "failure"
					title = "MPM agent failed: " + safeLabel(s.Agent, 64)
				}
				push(Event{
					Key: key, Kind: kind, Title: title,
					Body:      sessionEventBody(s, kind),
					AttemptID: s.AttemptID, Agent: s.Agent, State: s.State, SessionID: s.NativeSessionID,
				})
			}
		}
	}
	reports := append([]AgentReportView{}, snap.RecentAgentReports...)
	sort.SliceStable(reports, func(i, j int) bool {
		if reports[i].CreatedAt != reports[j].CreatedAt {
			return reports[i].CreatedAt < reports[j].CreatedAt
		}
		return reports[i].ID < reports[j].ID
	})
	for _, r := range reports {
		key := reportKey(r.ID)
		if _, seen := m.seen[key]; seen {
			continue
		}
		subject := safeLabel(r.Subject, 160)
		body := fmt.Sprintf("from %s to %s: %s", safeLabel(r.Sender, 64), safeLabel(r.Recipient, 64), subject)
		if r.Reference != "" {
			body += " · ref " + safeLabel(r.Reference, 200)
		}
		push(Event{
			Key: key, Kind: "report",
			Title:    "Agent report from " + safeLabel(r.Sender, 64),
			Body:     body,
			ReportID: r.ID, Sender: r.Sender, Recipient: r.Recipient,
		})
	}
	return events
}

func sessionLaunchKey(attemptID string) string { return "session:" + attemptID + ":launch" }

func sessionTerminalKey(s SessionView) string {
	if !s.Terminal || s.State == "" {
		return ""
	}
	return "session:" + s.AttemptID + ":terminal:" + s.State
}

func reportKey(id string) string { return "report:" + id }

func sessionEventBody(s SessionView, kind string) string {
	parts := []string{
		"agent=" + safeLabel(s.Agent, 64),
		"model=" + safeLabel(modelRef(s.Model, s.ModelVariant), 160),
		"session=" + safeLabel(s.NativeSessionID, 128),
		"state=" + safeLabel(s.State, 32),
	}
	switch kind {
	case "completion", "failure":
		parts = append(parts, "completion_scope="+CompletionScopeNativeOnly, "commissioned_work_verified=false")
	}
	return strings.Join(parts, " · ")
}

func modelRef(model, variant string) string {
	model = strings.TrimSpace(model)
	variant = strings.TrimSpace(variant)
	if model == "" {
		return "(model not recorded)"
	}
	if variant != "" {
		return model + "#" + variant
	}
	return model
}

func safeLabel(raw string, maxBytes int) string {
	text, _, _ := sanitizeLine(raw, maxBytes)
	if text == "" {
		return "(unknown)"
	}
	return text
}

func snapshotSignature(s Snapshot) string {
	clone := s
	clone.GeneratedAt = 0
	clone.GeneratedAtRFC3339 = ""
	clone.ActiveSessions = append([]SessionView{}, s.ActiveSessions...)
	clone.RecentSessions = append([]SessionView{}, s.RecentSessions...)
	clone.RecentAgentReports = append([]AgentReportView{}, s.RecentAgentReports...)
	for i := range clone.ActiveSessions {
		clone.ActiveSessions[i].Elapsed = ""
		clone.ActiveSessions[i].ElapsedSeconds = 0
	}
	for i := range clone.RecentSessions {
		clone.RecentSessions[i].Elapsed = ""
		clone.RecentSessions[i].ElapsedSeconds = 0
	}
	for i := range clone.RecentAgentReports {
		clone.RecentAgentReports[i].Elapsed = ""
		clone.RecentAgentReports[i].ElapsedSeconds = 0
	}
	body, _ := json.Marshal(clone)
	return string(body)
}

// querySessions reads only activation_attempts/activation_requests and builds
// the active and recently completed session views. It never reads message
// content or mutates ledger state.
func (m *Monitor) querySessions(ctx context.Context, now time.Time) ([]SessionView, []SessionView, error) {
	query := `SELECT a.id, a.request_id, r.project_id, r.message_id, r.target,
	                 a.native_session_id, a.state, r.state, a.created_at,
	                 a.selected_model, a.selected_variant,
	                 a.effective_model, a.effective_variant,
	                 r.requested_model, r.requested_variant,
	                 r.selected_model, r.selected_variant,
	                 r.effective_model, r.effective_variant
	            FROM activation_attempts a
	            JOIN activation_requests r ON r.id = a.request_id
	           WHERE a.state IN ('claimed','running')
	              OR (a.state IN ('succeeded','failed','stale') AND a.created_at >= ?)
	           ORDER BY a.created_at DESC, a.id DESC`
	rows, err := queryRowsRetry(ctx, m.db.SQLDB(), query, now.Add(-m.opts.RecentWindow).Unix())
	if err != nil {
		return nil, nil, fmt.Errorf("activation monitor: query sessions: %w", err)
	}
	defer rows.Close()
	active := make([]SessionView, 0)
	recent := make([]SessionView, 0)
	for rows.Next() {
		var v SessionView
		var attModel, attVariant, attEffModel, attEffVariant string
		var reqModel, reqVariant, reqSelModel, reqSelVariant, reqEffModel, reqEffVariant string
		var messageID string
		if err := rows.Scan(&v.AttemptID, &v.RequestID, &v.ProjectID, &messageID, &v.Agent,
			&v.NativeSessionID, &v.State, &v.RequestState, &v.StartedAt,
			&attModel, &attVariant, &attEffModel, &attEffVariant,
			&reqModel, &reqVariant, &reqSelModel, &reqSelVariant, &reqEffModel, &reqEffVariant); err != nil {
			return nil, nil, fmt.Errorf("activation monitor: scan session: %w", err)
		}
		rawState, rawRequestState := v.State, v.RequestState
		v.MessageID = sanitizeMetadata(messageID, 64)
		v.AttemptID = sanitizeMetadata(v.AttemptID, 64)
		v.RequestID = sanitizeMetadata(v.RequestID, 64)
		v.ProjectID = sanitizeMetadata(v.ProjectID, 64)
		v.Agent = sanitizeMetadata(v.Agent, 64)
		v.Model = sanitizeMetadata(firstNonEmpty(attEffModel, reqEffModel, attModel, reqSelModel, reqModel), 256)
		v.ModelVariant = sanitizeMetadata(firstNonEmpty(attEffVariant, reqEffVariant, attVariant, reqSelVariant, reqVariant), 64)
		v.NativeSessionID = sanitizeMetadata(v.NativeSessionID, 128)
		v.State = sanitizeMetadata(rawState, 32)
		v.RequestState = sanitizeMetadata(rawRequestState, 32)
		v.Active = rawState == "claimed" || rawState == "running"
		v.Terminal = !v.Active
		v.NativeSessionTerminal = v.Terminal
		v.CompletionScope = CompletionScopeNativeOnly
		v.CommissionedWorkVerified = false
		v.CommissionedWorkNote = CommissionedWorkNote
		if v.Terminal {
			outcome := v.State
			v.TerminalOutcome = &outcome
		}
		v.ElapsedSeconds = elapsedSeconds(now, v.StartedAt)
		v.Elapsed = formatElapsed(v.ElapsedSeconds)
		v.Output = SessionOutputView{Status: "not_collected"}
		if v.Active {
			active = append(active, v)
		} else if len(recent) < m.opts.RecentSessionLimit {
			recent = append(recent, v)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, nil, fmt.Errorf("activation monitor: sessions rows: %w", err)
	}
	sort.SliceStable(active, func(i, j int) bool {
		if active[i].StartedAt != active[j].StartedAt {
			return active[i].StartedAt < active[j].StartedAt
		}
		return active[i].AttemptID < active[j].AttemptID
	})
	sort.SliceStable(recent, func(i, j int) bool {
		if recent[i].StartedAt != recent[j].StartedAt {
			return recent[i].StartedAt > recent[j].StartedAt
		}
		return recent[i].AttemptID > recent[j].AttemptID
	})
	return active, recent, nil
}

func (m *Monitor) queryReports(ctx context.Context, now time.Time) ([]AgentReportView, error) {
	query := `SELECT id, project_id, sender, recipient, subject,
	                 COALESCE(reference, ''), COALESCE(reply_to, ''), created_at
	            FROM pigeonhole_messages
	           WHERE created_at >= ?
	             AND lower(sender) NOT IN ('omega', 'operator')
	           ORDER BY created_at DESC, id DESC
	           LIMIT ?`
	rows, err := queryRowsRetry(ctx, m.db.SQLDB(), query,
		now.Add(-m.opts.RecentWindow).Unix(), m.opts.ReportLimit)
	if err != nil {
		return nil, fmt.Errorf("activation monitor: query reports: %w", err)
	}
	defer rows.Close()
	out := make([]AgentReportView, 0)
	for rows.Next() {
		var r AgentReportView
		if err := rows.Scan(&r.ID, &r.ProjectID, &r.Sender, &r.Recipient,
			&r.Subject, &r.Reference, &r.ReplyTo, &r.CreatedAt); err != nil {
			return nil, fmt.Errorf("activation monitor: scan report: %w", err)
		}
		// Only metadata is retained. Every displayed string is sanitized and
		// bounded; message bodies are never selected.
		r.ID = sanitizeMetadata(r.ID, 64)
		r.ProjectID = sanitizeMetadata(r.ProjectID, 64)
		r.Sender = sanitizeMetadata(r.Sender, 64)
		r.Recipient = sanitizeMetadata(r.Recipient, 64)
		r.Subject = sanitizeMetadata(r.Subject, 160)
		if r.Reference != "" {
			r.Reference = sanitizeMetadata(r.Reference, 256)
		}
		if r.ReplyTo != "" {
			r.ReplyTo = sanitizeMetadata(r.ReplyTo, 64)
		}
		r.ElapsedSeconds = elapsedSeconds(now, r.CreatedAt)
		r.Elapsed = formatElapsed(r.ElapsedSeconds)
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("activation monitor: reports rows: %w", err)
	}
	return out, nil
}

func (m *Monitor) enrichOutput(ctx context.Context, now time.Time, active, recent []SessionView) {
	if len(active) == 0 && len(recent) == 0 {
		return
	}
	budget := m.opts.MaxOutputSessions
	// Active sessions take priority for fresh read-only output.
	for i := range active {
		view := SessionOutputView{Status: "not_collected"}
		if m.opts.OutputReader == nil {
			view.Status = "unavailable"
			view.Note = "read-only OpenCode runtime session output reader is unavailable"
		} else if budget > 0 {
			view = m.fetchOutput(ctx, now, active[i].NativeSessionID)
			budget--
		} else {
			view.Status = "not_collected"
			view.Note = "output display cap reached for this refresh"
		}
		active[i].Output = view
	}
	// Recently completed sessions show their final output only when it was
	// observed/cached while active, or within a small remaining fetch budget
	// starting at monitor launch/one-shot view.
	for i := range recent {
		sid := recent[i].NativeSessionID
		if sid != "" {
			if entry, ok := m.outputCache[sid]; ok {
				recent[i].Output = entry.view
				if entry.view.Status == "available" || entry.view.Status == "empty" {
					recent[i].Output.Note = "last observed session output (terminal session)"
				}
				continue
			}
		}
		view := SessionOutputView{Status: "not_collected"}
		if m.opts.OutputReader == nil {
			view.Status = "unavailable"
			view.Note = "read-only OpenCode runtime session output reader is unavailable"
		} else if budget > 0 {
			view = m.fetchOutput(ctx, now, sid)
			budget--
		} else {
			view.Note = "output display cap reached for this refresh"
		}
		recent[i].Output = view
	}
}

func (m *Monitor) fetchOutput(ctx context.Context, now time.Time, sessionID string) SessionOutputView {
	if sessionID == "" {
		return SessionOutputView{Status: "unavailable", Note: "session has no native session id"}
	}
	if entry, ok := m.outputCache[sessionID]; ok {
		age := now.Sub(entry.at)
		if entry.ok {
			if m.opts.OutputRefreshInterval > 0 && age < m.opts.OutputRefreshInterval {
				return entry.view
			}
		} else if age < m.opts.OutputFailureBackoff {
			return entry.view
		}
	}
	msgs, err := m.opts.OutputReader.RecentAssistantMessages(ctx, sessionID, m.opts.OutputMaxMessages)
	if err != nil {
		view := SessionOutputView{
			Status: "unavailable",
			Source: OutputSourceLabel,
			Note:   "recent output unavailable (read-only runtime query failed; raw output is not retained)",
		}
		m.outputCache[sessionID] = outputCacheEntry{view: view, at: now, ok: false}
		return view
	}
	raw := strings.Join(msgs, "\n\n")
	if strings.TrimSpace(raw) == "" {
		view := SessionOutputView{Status: "empty", Source: OutputSourceLabel, Note: "no assistant output observed"}
		m.outputCache[sessionID] = outputCacheEntry{view: view, at: now, ok: true}
		return view
	}
	text, redacted, truncated := sanitizeText(raw, m.opts.OutputMaxBytes, true)
	view := SessionOutputView{
		Status:       "available",
		Source:       OutputSourceLabel,
		Text:         text,
		Bytes:        len(text),
		Truncated:    truncated,
		Redacted:     redacted,
		MessageCount: len(msgs),
	}
	m.outputCache[sessionID] = outputCacheEntry{view: view, at: now, ok: true}
	return view
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

func elapsedSeconds(now time.Time, startedAt int64) int64 {
	if startedAt <= 0 {
		return 0
	}
	sec := now.Unix() - startedAt
	if sec < 0 {
		return 0
	}
	return sec
}

func formatElapsed(sec int64) string {
	if sec < 0 {
		sec = 0
	}
	return (time.Duration(sec) * time.Second).String()
}

// queryRowsRetry performs a SELECT with a tiny bounded retry solely for
// transient SQLITE_BUSY from concurrent WAL readers. It never writes.
func queryRowsRetry(ctx context.Context, db *sql.DB, query string, args ...any) (*sql.Rows, error) {
	if db == nil {
		return nil, errors.New("database handle is nil")
	}
	backoff := 20 * time.Millisecond
	var lastErr error
	for attempt := 0; attempt < 4; attempt++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rows, err := db.QueryContext(ctx, query, args...)
		if err == nil {
			return rows, nil
		}
		lastErr = err
		if !core.IsBusyError(err) {
			return nil, err
		}
		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
		backoff *= 2
	}
	return nil, lastErr
}
