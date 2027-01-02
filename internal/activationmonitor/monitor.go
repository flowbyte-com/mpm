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
	"sync"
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
	// queries for one active session. Idle monitor state performs no
	// queries. Each OpenCode API read boots a standalone CLI/server child,
	// so the display-only excerpt is refreshed at a bounded slow cadence;
	// activity/terminal truth comes from timing telemetry and the ledger.
	DefaultOutputRefreshInterval = 10 * time.Second
	// DefaultOutputFailureBackoff avoids repeatedly spawning a failing
	// read-only runtime query on every database event.
	DefaultOutputFailureBackoff = 30 * time.Second
	// DefaultOutputMaxMessages bounds assistant messages requested per session.
	DefaultOutputMaxMessages = 8
	// DefaultOutputMaxBytes bounds the sanitized session-output excerpt.
	DefaultOutputMaxBytes = 2048
	// DefaultHistorySessions bounds on-demand historical excerpt fetches
	// (number of recent terminal sessions whose output is read at once).
	DefaultHistorySessions = 3
	// MaxHistorySessions bounds a caller-supplied on-demand history request.
	MaxHistorySessions = 10

	// ElapsedStatusRunningSinceLaunch marks an active attempt whose elapsed
	// value is wall-clock time since its recorded launch timestamp.
	ElapsedStatusRunningSinceLaunch = "running_since_launch"
	// ElapsedStatusCompletionTimeNotRecorded marks a terminal attempt: the
	// activation ledger records no completion timestamp, so no truthful run
	// duration can be computed and the monitor never fabricates one.
	ElapsedStatusCompletionTimeNotRecorded = "completion_time_not_recorded"

	HistoryNoteDefault = "historical output excerpts fetched on demand only; bounded and never persisted"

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
	// Watchdog settings (issue #329). Zero values normalize to the documented
	// defaults: long-run 1h, inactivity 15m, reply grace 5m, telemetry refresh
	// throttle 30s.
	LongRunThreshold         time.Duration
	InactivityThreshold      time.Duration
	ReplyGrace               time.Duration
	TelemetryRefreshInterval time.Duration
	TelemetryReader          SessionTelemetryReader
	Now                      func() time.Time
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
	if o.LongRunThreshold <= 0 {
		o.LongRunThreshold = DefaultLongRunThreshold
	}
	if o.InactivityThreshold <= 0 {
		o.InactivityThreshold = DefaultInactivityThreshold
	}
	if o.ReplyGrace <= 0 {
		o.ReplyGrace = DefaultReplyGrace
	}
	if o.TelemetryRefreshInterval <= 0 {
		o.TelemetryRefreshInterval = DefaultTelemetryRefreshInterval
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
	AttemptID                string              `json:"attempt_id"`
	RequestID                string              `json:"request_id"`
	ProjectID                string              `json:"project_id"`
	Requester                string              `json:"requester,omitempty"`
	MessageID                string              `json:"message_id,omitempty"`
	Agent                    string              `json:"agent"`
	Model                    string              `json:"model"`
	ModelVariant             string              `json:"model_variant,omitempty"`
	NativeSessionID          string              `json:"native_session_id"`
	State                    string              `json:"state"`
	RequestState             string              `json:"request_state"`
	Active                   bool                `json:"active"`
	Terminal                 bool                `json:"terminal"`
	TerminalOutcome          *string             `json:"terminal_outcome"`
	NativeSessionTerminal    bool                `json:"native_session_terminal"`
	CompletionScope          string              `json:"completion_scope"`
	CommissionedWorkVerified bool                `json:"commissioned_work_verified"`
	CommissionedWorkNote     string              `json:"commissioned_work_note"`
	StartedAt                int64               `json:"started_at"`
	ElapsedSeconds           int64               `json:"elapsed_seconds"`
	Elapsed                  string              `json:"elapsed"`
	ElapsedStatus            string              `json:"elapsed_status,omitempty"`
	Output                   SessionOutputView   `json:"output"`
	Watchdog                 SessionWatchdogView `json:"watchdog"`

	failureClass    string
	failureCode     string
	failureSource   string
	timeoutStatus   string
	timeoutEvidence string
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
	Replied        bool   `json:"replied"`
}

// HistoryView is the explicit, bounded on-demand historical excerpt result.
// It is never part of the default snapshot or its change signature.
type HistoryView struct {
	Sessions  []SessionView `json:"sessions"`
	Requested int           `json:"requested"`
	Total     int           `json:"total_recent_sessions"`
	Truncated bool          `json:"truncated"`
	Note      string        `json:"note,omitempty"`
}

type Snapshot struct {
	GeneratedAt         int64             `json:"generated_at"`
	GeneratedAtRFC3339  string            `json:"generated_at_rfc3339"`
	RecentWindowSeconds int64             `json:"recent_window_seconds"`
	Watchdog            WatchdogConfig    `json:"watchdog"`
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

	RequestID        string `json:"request_id,omitempty"`
	MessageID        string `json:"message_id,omitempty"`
	Threshold        string `json:"threshold,omitempty"`
	ThresholdSeconds int64  `json:"threshold_seconds,omitempty"`
	Elapsed          string `json:"elapsed,omitempty"`
	ElapsedSeconds   int64  `json:"elapsed_seconds,omitempty"`
	TelemetryStatus  string `json:"telemetry_status,omitempty"`
	TerminalClass    string `json:"terminal_class,omitempty"`
	TimeoutStatus    string `json:"timeout_status,omitempty"`
	TimeoutEvidence  string `json:"timeout_evidence,omitempty"`
	ReplyStatus      string `json:"reply_status,omitempty"`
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

// sqliteSiblingSuffixes are the SQLite sidecar files whose replacement can
// leave a held read-only connection serving a stale snapshot even though the
// main database inode is unchanged.
var sqliteSiblingSuffixes = []string{"-wal", "-shm", "-journal"}

// maxDatabaseReopenAttempts bounds verification retries for one read-only
// reopen when sidecar identities change or their stat fails mid-open.
const maxDatabaseReopenAttempts = 3

// statFile is os.Stat; tests inject deterministic sidecar stat failures.
var statFile = os.Stat

type fileIdentity struct {
	exists bool
	info   os.FileInfo
}

func statFileIdentity(path string) (fileIdentity, error) {
	info, err := statFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// Absent sidecar is a positive observation, not a stat failure.
			return fileIdentity{}, nil
		}
		return fileIdentity{}, fmt.Errorf("%w: stat %s: %v", ErrDatabaseUnavailable, path, err)
	}
	return fileIdentity{exists: true, info: info}, nil
}

func (a fileIdentity) equal(b fileIdentity) bool {
	if a.exists != b.exists {
		return false
	}
	if !a.exists {
		return true
	}
	return os.SameFile(a.info, b.info)
}

// Monitor reconciles the read-only view and deduplicates event notifications.
type Monitor struct {
	mu             sync.Mutex
	db             core.CoreDB
	dbPath         string
	dbInfo         os.FileInfo
	dbSiblings     map[string]fileIdentity
	dbVerified     bool
	opts           Options
	seen           map[string]struct{}
	outputCache    map[string]outputCacheEntry
	telemetryCache map[string]telemetryCacheEntry
	activity       map[string]*activityTrack
	replyTracks    map[string]*replyTrack
	nextDeadline   time.Time
	initialized    bool
	lastSig        string
	last           Snapshot
}

// New builds a read-only monitor over an existing database handle. It never
// opens or initialises a database itself.
func New(db core.CoreDB, opts Options) (*Monitor, error) {
	if db == nil || db.SQLDB() == nil {
		return nil, errors.New("activation monitor: database is required")
	}
	m := &Monitor{
		db:             db,
		dbPath:         db.DBPath(),
		opts:           opts.normalized(),
		seen:           map[string]struct{}{},
		outputCache:    map[string]outputCacheEntry{},
		telemetryCache: map[string]telemetryCacheEntry{},
		activity:       map[string]*activityTrack{},
		replyTracks:    map[string]*replyTrack{},
	}
	if m.opts.ReopenDB != nil && m.dbPath != "" {
		// The caller opened the initial handle before this monitor existed, so
		// its sidecar identities cannot be verified here. The first
		// observation replaces it through a validated read-only reopen.
		m.dbVerified = false
	} else {
		m.dbVerified = true
	}
	return m, nil
}

// Close releases the currently held read-only database handle. It is safe to
// call multiple times and does not touch any files.
func (m *Monitor) Close() error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.db == nil {
		return nil
	}
	err := m.db.Close()
	m.db = nil
	m.dbInfo = nil
	m.dbSiblings = nil
	m.dbVerified = false
	return err
}

func statMainDatabase(path string) (os.FileInfo, error) {
	info, err := statFile(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %s: %v", ErrDatabaseUnavailable, path, err)
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular database file", ErrDatabaseUnavailable, path)
	}
	return info, nil
}

func (m *Monitor) snapshotSiblingIdentities() (map[string]fileIdentity, error) {
	next := make(map[string]fileIdentity, len(sqliteSiblingSuffixes))
	for _, suffix := range sqliteSiblingSuffixes {
		id, err := statFileIdentity(m.dbPath + suffix)
		if err != nil {
			return nil, err
		}
		next[suffix] = id
	}
	return next, nil
}

func sameSiblingIdentities(a, b map[string]fileIdentity) bool {
	if len(a) != len(b) {
		return false
	}
	for _, suffix := range sqliteSiblingSuffixes {
		ai, aok := a[suffix]
		bi, bok := b[suffix]
		if !aok || !bok || !ai.equal(bi) {
			return false
		}
	}
	return true
}

// selfCreatedSiblingsOnly reports whether the only identity differences
// between pre and post are sidecars that were absent before the read-only open
// and exist after. SQLite may create -shm/-wal itself on a read-only open; a
// sidecar that existed before and changed or disappeared is never self-created.
func selfCreatedSiblingsOnly(pre, post map[string]fileIdentity) bool {
	changed := false
	for _, suffix := range sqliteSiblingSuffixes {
		p, q := pre[suffix], post[suffix]
		if p.exists {
			if !p.equal(q) {
				return false
			}
			continue
		}
		if q.exists {
			changed = true
		}
	}
	return changed
}

func siblingsAllAbsent(ids map[string]fileIdentity) bool {
	for _, suffix := range sqliteSiblingSuffixes {
		if ids[suffix].exists {
			return false
		}
	}
	return true
}

// databaseUsesWAL reads the journal mode through the candidate handle itself.
// A WAL handle opened read-only creates its sidecars; observing them absent
// afterward means they were unlinked during the open and the handle may still
// hold unlinked descriptors.
func databaseUsesWAL(db core.CoreDB) (bool, error) {
	var mode string
	if err := db.SQLDB().QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil {
		return false, fmt.Errorf("%w: read journal mode during re-open: %v", ErrDatabaseUnavailable, err)
	}
	return strings.EqualFold(strings.TrimSpace(mode), "wal"), nil
}

// siblingsChanged reports whether any SQLite sidecar observed at the last
// verified snapshot has since been removed, created or replaced.
func (m *Monitor) siblingsChanged() (bool, error) {
	if m.dbSiblings == nil {
		return true, nil
	}
	current, err := m.snapshotSiblingIdentities()
	if err != nil {
		return false, err
	}
	return !sameSiblingIdentities(m.dbSiblings, current), nil
}

func (m *Monitor) dropDatabase() {
	if m.db != nil {
		_ = m.db.Close()
		m.db = nil
	}
	m.dbInfo = nil
	m.dbSiblings = nil
	m.dbVerified = false
	m.outputCache = map[string]outputCacheEntry{}
	m.telemetryCache = map[string]telemetryCacheEntry{}
	// Reconnect/replacement restarts observation anchors and grace timing at
	// the next successful observation; dedupe seen keys are intentionally
	// retained so already-delivered alerts never repeat across reconnects.
	for _, tr := range m.activity {
		tr.anchor = time.Time{}
		tr.unavailableSince = time.Time{}
		tr.lastAvailable = false
		tr.lastUpdated = 0
	}
	m.replyTracks = map[string]*replyTrack{}
}

// ensureDatabase verifies the authoritative path still refers to the same
// regular file as the held read-only handle, and that the sidecar identities
// recorded for that handle still match the filesystem. On atomic replacement,
// disappearance or sidecar change it closes the stale handle (never silently
// reads the old unlinked inode) and re-opens read-only when ReopenDB is
// configured.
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
	if !m.dbVerified || m.db == nil || m.db.SQLDB() == nil {
		m.dropDatabase()
		return m.reopenVerified()
	}
	info, err := statMainDatabase(m.dbPath)
	if err != nil {
		m.dropDatabase()
		return err
	}
	if m.dbInfo == nil || !os.SameFile(m.dbInfo, info) {
		// Main database replaced: close the old handle before reopening.
		m.dropDatabase()
		return m.reopenVerified()
	}
	changed, err := m.siblingsChanged()
	if err != nil {
		// Fail closed on non-ENOENT sidecar stat errors; never treat an
		// unreadable sidecar as absent and serve a possibly stale snapshot.
		return err
	}
	if !changed {
		return nil
	}
	// A WAL/SHM/journal sibling was unlinked, created or replaced while the
	// read-only handle stayed open. SQLite can keep serving the old snapshot
	// through unlinked sidecar descriptors without reporting an error.
	m.dropDatabase()
	return m.reopenVerified()
}

func (m *Monitor) reopenVerified() error {
	newDB, info, sibs, err := m.openVerifiedReadOnly()
	if err != nil {
		m.dropDatabase()
		return err
	}
	m.db = newDB
	m.dbInfo = info
	m.dbSiblings = sibs
	m.dbVerified = true
	return nil
}

// openVerifiedReadOnly opens a read-only handle and proves its sidecar
// identities are stable across the open. Sidecar identities are snapshotted
// before ReopenDB and compared after it, so a sidecar replaced between handle
// open and identity recording can never be recorded as if the handle held it.
// If SQLite created missing sidecars during the open, a second handle is opened
// on the now-existing sidecars and its own pre/post snapshots must match; only
// that confirmation handle is kept. Retries are bounded; on exhaustion the
// observation fails closed.
func (m *Monitor) openVerifiedReadOnly() (core.CoreDB, os.FileInfo, map[string]fileIdentity, error) {
	var lastErr error
	for attempt := 0; attempt < maxDatabaseReopenAttempts; attempt++ {
		preMain, err := statMainDatabase(m.dbPath)
		if err != nil {
			lastErr = err
			continue
		}
		preSibs, err := m.snapshotSiblingIdentities()
		if err != nil {
			lastErr = err
			continue
		}
		candidate, err := m.opts.ReopenDB()
		if err != nil {
			lastErr = fmt.Errorf("%w: re-open read-only database: %v", ErrDatabaseUnavailable, err)
			continue
		}
		if candidate == nil || candidate.SQLDB() == nil {
			if candidate != nil {
				_ = candidate.Close()
			}
			lastErr = fmt.Errorf("%w: re-open returned no database handle", ErrDatabaseUnavailable)
			continue
		}
		postMain, err := statMainDatabase(m.dbPath)
		if err != nil {
			_ = candidate.Close()
			lastErr = err
			continue
		}
		if !os.SameFile(preMain, postMain) {
			_ = candidate.Close()
			lastErr = fmt.Errorf("%w: database path changed during re-open", ErrDatabaseUnavailable)
			continue
		}
		postSibs, err := m.snapshotSiblingIdentities()
		if err != nil {
			_ = candidate.Close()
			lastErr = err
			continue
		}
		if sameSiblingIdentities(preSibs, postSibs) {
			if siblingsAllAbsent(postSibs) {
				wal, err := databaseUsesWAL(candidate)
				if err != nil {
					_ = candidate.Close()
					lastErr = err
					continue
				}
				if wal {
					// A read-only WAL open should leave its -shm/-wal sidecars
					// observable; all-absent WAL means they were unlinked during
					// the open while the handle kept stale descriptors.
					_ = candidate.Close()
					lastErr = fmt.Errorf("%w: SQLite sidecars disappeared during read-only re-open", ErrDatabaseUnavailable)
					continue
				}
			}
			return candidate, postMain, postSibs, nil
		}
		if !selfCreatedSiblingsOnly(preSibs, postSibs) {
			_ = candidate.Close()
			lastErr = fmt.Errorf("%w: SQLite sidecar identities changed during read-only re-open", ErrDatabaseUnavailable)
			continue
		}
		// The read-only open created missing sidecars itself. Open a second
		// handle while the first keeps them alive and require stability across
		// that second open; only the confirmed handle is kept.
		confirmed, err := m.opts.ReopenDB()
		if err != nil {
			_ = candidate.Close()
			lastErr = fmt.Errorf("%w: re-open read-only database: %v", ErrDatabaseUnavailable, err)
			continue
		}
		if confirmed == nil || confirmed.SQLDB() == nil {
			if confirmed != nil {
				_ = confirmed.Close()
			}
			_ = candidate.Close()
			lastErr = fmt.Errorf("%w: re-open returned no database handle", ErrDatabaseUnavailable)
			continue
		}
		confirmMain, err := statMainDatabase(m.dbPath)
		if err != nil {
			_ = confirmed.Close()
			_ = candidate.Close()
			lastErr = err
			continue
		}
		if !os.SameFile(postMain, confirmMain) {
			_ = confirmed.Close()
			_ = candidate.Close()
			lastErr = fmt.Errorf("%w: database path changed during re-open", ErrDatabaseUnavailable)
			continue
		}
		confirmSibs, err := m.snapshotSiblingIdentities()
		if err != nil {
			_ = confirmed.Close()
			_ = candidate.Close()
			lastErr = err
			continue
		}
		if !sameSiblingIdentities(postSibs, confirmSibs) {
			_ = confirmed.Close()
			_ = candidate.Close()
			lastErr = fmt.Errorf("%w: SQLite sidecar identities changed during read-only re-open", ErrDatabaseUnavailable)
			continue
		}
		_ = candidate.Close()
		return confirmed, confirmMain, confirmSibs, nil
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("%w: read-only re-open did not converge", ErrDatabaseUnavailable)
	}
	return nil, nil, nil, lastErr
}

// Snapshot builds the current read-only view without modifying dedupe state.
func (m *Monitor) Snapshot(ctx context.Context) (Snapshot, error) {
	if m == nil {
		return Snapshot{}, errors.New("activation monitor: monitor is not configured")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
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

// History fetches bounded, sanitized assistant excerpts for the latest
// recently-completed sessions on explicit demand. It never runs as part of
// the default reconcile path, never writes state, and never persists output.
func (m *Monitor) History(ctx context.Context, limit int) (HistoryView, error) {
	if m == nil {
		return HistoryView{}, errors.New("activation monitor: monitor is not configured")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if limit <= 0 {
		limit = DefaultHistorySessions
	}
	if limit > MaxHistorySessions {
		limit = MaxHistorySessions
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	view, err := m.historyLocked(ctx, limit)
	if err == nil || m.opts.ReopenDB == nil || errors.Is(err, ErrDatabaseUnavailable) || ctx.Err() != nil {
		return view, err
	}
	m.dropDatabase()
	if reopenErr := m.ensureDatabase(); reopenErr != nil {
		return HistoryView{}, reopenErr
	}
	return m.historyLocked(ctx, limit)
}

func (m *Monitor) historyLocked(ctx context.Context, limit int) (HistoryView, error) {
	if err := m.ensureDatabase(); err != nil {
		return HistoryView{}, err
	}
	now := m.opts.Now().UTC()
	_, recent, err := m.querySessions(ctx, now)
	if err != nil {
		return HistoryView{}, err
	}
	total := len(recent)
	take := limit
	if take > total {
		take = total
	}
	for i := 0; i < take; i++ {
		recent[i].Output = m.fetchOutput(ctx, now, recent[i].NativeSessionID)
	}
	return HistoryView{
		Sessions:  recent[:take],
		Requested: limit,
		Total:     total,
		Truncated: total > take,
		Note:      HistoryNoteDefault,
	}, nil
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
	m.enrichWatchdog(ctx, now, active, recent)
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
		Watchdog:            watchdogConfigFor(m.opts),
		ActiveSessions:      active,
		RecentSessions:      recent,
		RecentAgentReports:  reports,
	}, nil
}

// Refresh reconciles authoritative state, updates duplicate suppression and
// returns the changed snapshot and any new events. The first Refresh is the
// startup baseline: it marks existing records as seen and emits no events.
func (m *Monitor) Refresh(ctx context.Context) (Update, error) {
	if m == nil {
		return Update{}, errors.New("activation monitor: monitor is not configured")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.refreshLocked(ctx)
}

func (m *Monitor) refreshLocked(ctx context.Context) (Update, error) {
	snap, err := m.snapshotOnce(ctx)
	if err != nil {
		return Update{}, err
	}
	events := make([]Event, 0)
	baseline := !m.initialized
	now := m.opts.Now().UTC()
	if baseline {
		m.markBaselineSeen(snap)
		m.initialized = true
	} else {
		events = m.collectEvents(snap)
		events = append(events, m.collectWatchdogEvents(snap, now)...)
	}
	m.nextDeadline = m.computeNextDeadline(snap, now)
	sig := snapshotSignature(snap)
	changed := baseline || sig != m.lastSig || len(events) > 0
	m.last = snap
	m.lastSig = sig
	return Update{Snapshot: snap, Events: events, Baseline: baseline, Changed: changed}, nil
}

// NextDeadline reports the next absolute watchdog deadline the live runner
// should arm a timer for, or the zero time when no deadline is pending.
func (m *Monitor) NextDeadline() time.Time {
	if m == nil {
		return time.Time{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.nextDeadline
}

func (m *Monitor) markBaselineSeen(snap Snapshot) {
	all := append(append([]SessionView{}, snap.ActiveSessions...), snap.RecentSessions...)
	for _, s := range all {
		m.seen[sessionLaunchKey(s.AttemptID)] = struct{}{}
		if key := sessionTerminalKey(s); key != "" {
			m.seen[key] = struct{}{}
		}
		if s.Active && s.Watchdog.LongRunExceeded {
			// Silent startup: an already-exceeded long-run condition is
			// historical and must not notify after the baseline.
			m.seen[sessionWatchdogKey(s.AttemptID, "long_run")] = struct{}{}
		}
		if s.Terminal && s.State == "succeeded" {
			// Silent startup: historical successful runs do not trigger a
			// missing-reply alert after the baseline.
			m.seen[sessionWatchdogKey(s.AttemptID, "missing_reply")] = struct{}{}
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
					Body:            sessionEventBody(s, kind),
					AttemptID:       s.AttemptID,
					RequestID:       s.RequestID,
					MessageID:       s.MessageID,
					Agent:           s.Agent,
					State:           s.State,
					SessionID:       s.NativeSessionID,
					TerminalClass:   s.Watchdog.TerminalClass,
					TimeoutStatus:   s.Watchdog.TimeoutStatus,
					TimeoutEvidence: s.Watchdog.TimeoutEvidence,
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
		// Report notifications carry structured sender/recipient metadata only:
		// free-form subject/reference and message bodies never enter events.
		push(Event{
			Key: key, Kind: "report",
			Title:    "Agent report from " + safeLabel(r.Sender, 64),
			Body:     "from " + safeLabel(r.Sender, 64) + " to " + safeLabel(r.Recipient, 64),
			ReportID: r.ID, Sender: r.Sender, Recipient: r.Recipient,
		})
	}
	return events
}

func (m *Monitor) collectWatchdogEvents(snap Snapshot, now time.Time) []Event {
	events := make([]Event, 0)
	push := func(ev Event) {
		if ev.Key == "" {
			return
		}
		if _, ok := m.seen[ev.Key]; ok {
			return
		}
		m.seen[ev.Key] = struct{}{}
		events = append(events, ev)
	}
	sessions := append(append([]SessionView{}, snap.ActiveSessions...), snap.RecentSessions...)
	for _, s := range sessions {
		if s.AttemptID == "" {
			continue
		}
		agent := safeLabel(s.Agent, 64)
		if s.Active {
			if s.Watchdog.LongRunExceeded {
				key := sessionWatchdogKey(s.AttemptID, "long_run")
				if _, seen := m.seen[key]; !seen {
					threshold := m.opts.LongRunThreshold
					elapsed := time.Duration(s.ElapsedSeconds) * time.Second
					push(Event{
						Key:              key,
						Kind:             "long_run",
						Title:            "MPM agent long run: " + agent,
						Body:             "agent=" + agent + " · state=" + safeLabel(s.State, 32) + " · session=" + safeLabel(s.NativeSessionID, 128) + " · elapsed=" + formatDuration(elapsed) + " · threshold=" + formatDuration(threshold) + " · note=elapsed runtime threshold exceeded; session still active",
						AttemptID:        s.AttemptID,
						RequestID:        s.RequestID,
						MessageID:        s.MessageID,
						Agent:            s.Agent,
						State:            s.State,
						SessionID:        s.NativeSessionID,
						Threshold:        formatDuration(threshold),
						ThresholdSeconds: durationSeconds(threshold),
						Elapsed:          formatDuration(elapsed),
						ElapsedSeconds:   s.ElapsedSeconds,
					})
				}
			}
			tr := m.activity[s.AttemptID]
			switch s.Watchdog.ActivityStatus {
			case ActivityStatusObservedInactive:
				key := sessionWatchdogKey(s.AttemptID, "inactivity")
				if _, seen := m.seen[key]; !seen {
					threshold := m.opts.InactivityThreshold
					elapsed := time.Duration(s.Watchdog.InactivitySeconds) * time.Second
					if tr != nil && !tr.anchor.IsZero() {
						elapsed = now.Sub(tr.anchor)
					}
					push(Event{
						Key:              key,
						Kind:             "inactivity",
						Title:            "MPM agent inactivity: " + agent,
						Body:             "agent=" + agent + " · state=" + safeLabel(s.State, 32) + " · session=" + safeLabel(s.NativeSessionID, 128) + " · inactivity_elapsed=" + formatDuration(elapsed) + " · threshold=" + formatDuration(threshold) + " · telemetry=available · observed_inactivity=true · note=no observable session activity; quiet work or CI waits may be legitimate; not a confirmed hang",
						AttemptID:        s.AttemptID,
						RequestID:        s.RequestID,
						MessageID:        s.MessageID,
						Agent:            s.Agent,
						State:            s.State,
						SessionID:        s.NativeSessionID,
						Threshold:        formatDuration(threshold),
						ThresholdSeconds: durationSeconds(threshold),
						Elapsed:          formatDuration(elapsed),
						ElapsedSeconds:   int64(elapsed / time.Second),
						TelemetryStatus:  TelemetryStatusAvailable,
					})
				}
			case ActivityStatusTelemetryUnavailable:
				key := sessionWatchdogKey(s.AttemptID, "activity_unknown")
				if _, seen := m.seen[key]; seen {
					continue
				}
				if tr == nil || tr.lastAvailable || tr.unavailableSince.IsZero() ||
					now.Sub(tr.unavailableSince) < m.opts.InactivityThreshold {
					continue
				}
				threshold := m.opts.InactivityThreshold
				elapsed := now.Sub(tr.unavailableSince)
				push(Event{
					Key:              key,
					Kind:             "activity_unknown",
					Title:            "MPM agent activity unknown: " + agent,
					Body:             "agent=" + agent + " · state=" + safeLabel(s.State, 32) + " · session=" + safeLabel(s.NativeSessionID, 128) + " · telemetry=unavailable · unknown_for=" + formatDuration(elapsed) + " · threshold=" + formatDuration(threshold) + " · observed_inactivity=false · note=session telemetry unavailable; inactivity cannot be observed; no hang claimed",
					AttemptID:        s.AttemptID,
					RequestID:        s.RequestID,
					MessageID:        s.MessageID,
					Agent:            s.Agent,
					State:            s.State,
					SessionID:        s.NativeSessionID,
					Threshold:        formatDuration(threshold),
					ThresholdSeconds: durationSeconds(threshold),
					Elapsed:          formatDuration(elapsed),
					ElapsedSeconds:   int64(elapsed / time.Second),
					TelemetryStatus:  TelemetryStatusUnavailable,
				})
			}
			continue
		}
		if s.Terminal && s.State == "succeeded" && s.RequestState == "succeeded" &&
			s.Watchdog.ReplyStatus == ReplyStatusMissingReply {
			key := sessionWatchdogKey(s.AttemptID, "missing_reply")
			if _, seen := m.seen[key]; seen {
				continue
			}
			threshold := m.opts.ReplyGrace
			var elapsed time.Duration
			if tr := m.replyTracks[s.AttemptID]; tr != nil && !tr.observedAt.IsZero() {
				elapsed = now.Sub(tr.observedAt)
			} else {
				elapsed = threshold
			}
			push(Event{
				Key:              key,
				Kind:             "missing_reply",
				Title:            "MPM agent reply missing: " + agent,
				Body:             "agent=" + agent + " · state=" + safeLabel(s.State, 32) + " · session=" + safeLabel(s.NativeSessionID, 128) + " · commission=" + safeLabel(s.MessageID, 64) + " · grace=" + formatDuration(threshold) + " · matching_reply=absent · reply_status=" + ReplyStatusMissingReply + " · commissioned_work_verified=false · note=no exact matching reply after grace; receipt of a reply alone does not verify the work",
				AttemptID:        s.AttemptID,
				RequestID:        s.RequestID,
				MessageID:        s.MessageID,
				Agent:            s.Agent,
				State:            s.State,
				SessionID:        s.NativeSessionID,
				Threshold:        formatDuration(threshold),
				ThresholdSeconds: durationSeconds(threshold),
				Elapsed:          formatDuration(elapsed),
				ElapsedSeconds:   int64(elapsed / time.Second),
				TerminalClass:    s.Watchdog.TerminalClass,
				ReplyStatus:      s.Watchdog.ReplyStatus,
			})
		}
	}
	return events
}

func (m *Monitor) computeNextDeadline(snap Snapshot, now time.Time) time.Time {
	var next time.Time
	consider := func(t time.Time) {
		if t.IsZero() {
			return
		}
		if next.IsZero() || t.Before(next) {
			next = t
		}
	}
	sessions := append(append([]SessionView{}, snap.ActiveSessions...), snap.RecentSessions...)
	for _, s := range sessions {
		if s.AttemptID == "" {
			continue
		}
		if s.Active {
			if m.opts.LongRunThreshold > 0 && s.StartedAt > 0 {
				key := sessionWatchdogKey(s.AttemptID, "long_run")
				if _, seen := m.seen[key]; !seen {
					t := time.Unix(s.StartedAt, 0).UTC().Add(m.opts.LongRunThreshold)
					if t.Before(now) {
						t = now
					}
					consider(t)
				}
			}
			if m.opts.InactivityThreshold > 0 {
				if tr := m.activity[s.AttemptID]; tr != nil {
					if tr.lastAvailable && !tr.anchor.IsZero() {
						if _, seen := m.seen[sessionWatchdogKey(s.AttemptID, "inactivity")]; !seen {
							t := tr.anchor.Add(m.opts.InactivityThreshold)
							if t.Before(now) {
								t = now
							}
							consider(t)
						}
					} else if !tr.lastAvailable && !tr.unavailableSince.IsZero() {
						if _, seen := m.seen[sessionWatchdogKey(s.AttemptID, "activity_unknown")]; !seen {
							t := tr.unavailableSince.Add(m.opts.InactivityThreshold)
							if t.Before(now) {
								t = now
							}
							consider(t)
						}
					}
				}
			}
			continue
		}
		if s.Terminal && s.State == "succeeded" && s.RequestState == "succeeded" &&
			s.Watchdog.ReplyStatus == ReplyStatusPendingGrace {
			if _, seen := m.seen[sessionWatchdogKey(s.AttemptID, "missing_reply")]; !seen {
				if tr := m.replyTracks[s.AttemptID]; tr != nil && !tr.observedAt.IsZero() {
					t := tr.observedAt.Add(m.opts.ReplyGrace)
					if t.Before(now) {
						t = now
					}
					consider(t)
				}
			}
		}
	}
	return next
}

func (m *Monitor) enrichWatchdog(ctx context.Context, now time.Time, active, recent []SessionView) {
	for i := range active {
		m.enrichSessionWatchdog(ctx, now, &active[i])
	}
	for i := range recent {
		m.enrichSessionWatchdog(ctx, now, &recent[i])
	}
}

func (m *Monitor) enrichSessionWatchdog(ctx context.Context, now time.Time, s *SessionView) {
	wd := SessionWatchdogView{
		LongRunThreshold:           formatDuration(m.opts.LongRunThreshold),
		LongRunThresholdSeconds:    durationSeconds(m.opts.LongRunThreshold),
		InactivityThreshold:        formatDuration(m.opts.InactivityThreshold),
		InactivityThresholdSeconds: durationSeconds(m.opts.InactivityThreshold),
		ReplyGrace:                 formatDuration(m.opts.ReplyGrace),
		ReplyGraceSeconds:          durationSeconds(m.opts.ReplyGrace),
		CommissionMessageID:        sanitizeMetadata(s.MessageID, 64),
	}
	if s.Active {
		wd.LongRunExceeded = s.StartedAt > 0 &&
			now.Sub(time.Unix(s.StartedAt, 0).UTC()) >= m.opts.LongRunThreshold
		m.observeActivity(ctx, now, s, &wd)
	} else {
		wd.ActivityStatus = ActivityStatusNotApplicable
		wd.TelemetryStatus = TelemetryStatusNotCollected
		ev := TimeoutEvidence{}
		if s.failureClass != "" || s.failureCode != "" || s.failureSource != "" ||
			s.timeoutStatus != "" || s.timeoutEvidence != "" {
			ev.Available = true
			ev.Confirmed = s.timeoutStatus == "confirmed"
			ev.Source = firstNonEmpty(s.timeoutEvidence, s.failureSource, s.failureClass)
		}
		wd.TerminalClass, wd.TimeoutStatus, wd.TimeoutEvidence =
			ClassifyTerminal(s.State, ev)
		m.evaluateReplyWatchdog(ctx, now, s, &wd)
	}
	s.Watchdog = wd
}

func (m *Monitor) observeActivity(ctx context.Context, now time.Time, s *SessionView, wd *SessionWatchdogView) {
	if m.opts.InactivityThreshold <= 0 {
		wd.ActivityStatus = ActivityStatusNotApplicable
		wd.TelemetryStatus = TelemetryStatusUnavailable
		wd.TelemetryNote = "inactivity watchdog disabled"
		return
	}
	tr := m.activity[s.AttemptID]
	if tr == nil {
		tr = &activityTrack{}
		m.activity[s.AttemptID] = tr
	}
	var deadline time.Time
	if tr.lastAvailable && !tr.anchor.IsZero() {
		deadline = tr.anchor.Add(m.opts.InactivityThreshold)
	} else if !tr.lastAvailable && !tr.unavailableSince.IsZero() {
		deadline = tr.unavailableSince.Add(m.opts.InactivityThreshold)
	}
	res := m.fetchTelemetry(ctx, now, s.NativeSessionID, deadline)
	if res.Available {
		if !tr.lastAvailable || tr.anchor.IsZero() {
			tr.anchor = now
		} else if res.UpdatedAt > 0 && tr.lastUpdated > 0 && res.UpdatedAt != tr.lastUpdated {
			// Observable activity changed since the previous observation. Anchor
			// conservatively at observation time so we never falsely claim
			// inactivity; resolution is bounded by the telemetry throttle.
			tr.anchor = now
		}
		tr.lastAvailable = true
		tr.lastUpdated = res.UpdatedAt
		tr.unavailableSince = time.Time{}
		elapsed := now.Sub(tr.anchor)
		wd.ActivityStatus = ActivityStatusActive
		if elapsed >= m.opts.InactivityThreshold {
			wd.ActivityStatus = ActivityStatusObservedInactive
		}
		wd.InactivityElapsed = formatDuration(elapsed)
		wd.InactivitySeconds = int64(elapsed / time.Second)
		wd.TelemetryStatus = TelemetryStatusAvailable
		wd.TelemetrySource = sanitizeMetadata(firstNonEmpty(res.Source, TelemetrySourceLabel), 128)
		wd.ObservedSessionUpdatedAt = res.UpdatedAt
		wd.TelemetryNote = "observable activity is the runtime session updated timestamp"
		return
	}
	if tr.lastAvailable || tr.unavailableSince.IsZero() {
		tr.unavailableSince = now
	}
	tr.lastAvailable = false
	tr.lastUpdated = 0
	elapsed := now.Sub(tr.unavailableSince)
	wd.ActivityStatus = ActivityStatusTelemetryUnavailable
	wd.InactivityElapsed = formatDuration(elapsed)
	wd.InactivitySeconds = int64(elapsed / time.Second)
	wd.TelemetryStatus = TelemetryStatusUnavailable
	wd.TelemetrySource = sanitizeMetadata(firstNonEmpty(res.Source, TelemetrySourceLabel), 128)
	reason := sanitizeMetadata(res.Reason, 64)
	if reason == "" {
		reason = "unavailable"
	}
	wd.TelemetryNote = "session telemetry unavailable (" + reason + "); inactivity cannot be observed"
}

func (m *Monitor) fetchTelemetry(ctx context.Context, now time.Time, sessionID string, deadline time.Time) SessionTelemetry {
	if entry, ok := m.telemetryCache[sessionID]; ok {
		dueDeadline := !deadline.IsZero() && !now.Before(deadline) && entry.at.Before(deadline)
		if now.Sub(entry.at) < m.opts.TelemetryRefreshInterval && !dueDeadline {
			return entry.result
		}
	}
	var res SessionTelemetry
	if m.opts.TelemetryReader == nil {
		res = SessionTelemetry{Available: false, Source: TelemetrySourceLabel, Reason: "reader_unavailable"}
	} else if sanitizeMetadata(sessionID, 128) == "" {
		res = SessionTelemetry{Available: false, Source: TelemetrySourceLabel, Reason: "no_session_id"}
	} else {
		got, err := m.opts.TelemetryReader.SessionTelemetry(ctx, sessionID)
		if err != nil {
			res = SessionTelemetry{Available: false, Source: TelemetrySourceLabel, Reason: "query_failed"}
		} else if !got.Available {
			res = got
			if res.Source == "" {
				res.Source = TelemetrySourceLabel
			}
			if res.Reason == "" {
				res.Reason = "unavailable"
			}
		} else if got.UpdatedAt <= 0 {
			res = SessionTelemetry{Available: false, Source: firstNonEmpty(got.Source, TelemetrySourceLabel), Reason: "metadata_missing"}
		} else {
			res = got
			if res.Source == "" {
				res.Source = TelemetrySourceLabel
			}
			res.Outcome = sanitizeMetadata(res.Outcome, 32)
		}
	}
	m.telemetryCache[sessionID] = telemetryCacheEntry{result: res, at: now}
	return res
}

func (m *Monitor) evaluateReplyWatchdog(ctx context.Context, now time.Time, s *SessionView, wd *SessionWatchdogView) {
	if m.opts.ReplyGrace <= 0 {
		wd.ReplyStatus = ReplyStatusDisabled
		wd.ReplyEvidence = replyEvidenceNote(ReplyStatusDisabled, "")
		return
	}
	if !s.Terminal || s.State != "succeeded" || s.RequestState != "succeeded" {
		wd.ReplyStatus = ReplyStatusNotApplicable
		return
	}
	// The grace window starts at the first observation of the successful
	// commissioned run, even if reply evidence is temporarily unavailable.
	tr := m.replyTracks[s.AttemptID]
	if tr == nil {
		tr = &replyTrack{observedAt: now, baseline: !m.initialized}
		m.replyTracks[s.AttemptID] = tr
	}
	evidence, detail := m.lookupReplyEvidence(ctx, *s)
	switch evidence {
	case "reply_received":
		wd.ReplyStatus = ReplyStatusReplyReceived
		if detail != "" {
			detail += "; receipt alone does not verify the work"
		}
		wd.ReplyEvidence = detail
		return
	case "evidence_unavailable":
		wd.ReplyStatus = ReplyStatusEvidenceUnavailable
		wd.ReplyEvidence = detail
		return
	}
	deadline := tr.observedAt.Add(m.opts.ReplyGrace)
	if now.Before(deadline) {
		wd.ReplyStatus = ReplyStatusPendingGrace
		wd.ReplyEvidence = replyEvidenceNote(ReplyStatusPendingGrace, detail)
		wd.ReplyGraceRemainingSeconds = durationSeconds(deadline.Sub(now))
		return
	}
	wd.ReplyStatus = ReplyStatusMissingReply
	wd.ReplyEvidence = replyEvidenceNote(ReplyStatusMissingReply, detail)
}

// lookupReplyEvidence matches the exact commission message, project and
// expected sender/recipient. It returns "reply_received", "missing_pending"
// (confirmed no matching reply yet) or "evidence_unavailable".
func (m *Monitor) lookupReplyEvidence(ctx context.Context, s SessionView) (string, string) {
	commissionID := strings.TrimSpace(s.MessageID)
	if commissionID == "" {
		return "evidence_unavailable", "commission_message_id_missing"
	}
	var sender, recipient string
	err := m.db.SQLDB().QueryRowContext(ctx,
		`SELECT sender, recipient FROM pigeonhole_messages WHERE id = ? AND project_id = ?`,
		commissionID, s.ProjectID,
	).Scan(&sender, &recipient)
	if err != nil {
		if ctx.Err() != nil {
			return "evidence_unavailable", "query_cancelled"
		}
		if errors.Is(err, sql.ErrNoRows) {
			return "evidence_unavailable", "commission_message_unavailable"
		}
		return "evidence_unavailable", "commission_query_failed"
	}
	expectedSender := strings.TrimSpace(s.Requester)
	if expectedSender == "" {
		expectedSender = "omega"
	}
	expectedRecipient := strings.TrimSpace(s.Agent)
	if !strings.EqualFold(strings.TrimSpace(sender), expectedSender) ||
		!strings.EqualFold(strings.TrimSpace(recipient), expectedRecipient) {
		return "evidence_unavailable", "commission_identity_mismatch"
	}
	var replyID string
	err = m.db.SQLDB().QueryRowContext(ctx,
		`SELECT id FROM pigeonhole_messages
		  WHERE project_id = ? AND reply_to = ? AND lower(sender) = lower(?)
		    AND lower(recipient) = lower(?) AND id <> ?
		  ORDER BY created_at ASC, id ASC LIMIT 1`,
		s.ProjectID, commissionID, expectedRecipient, expectedSender, commissionID,
	).Scan(&replyID)
	if err != nil {
		if ctx.Err() != nil {
			return "evidence_unavailable", "query_cancelled"
		}
		if errors.Is(err, sql.ErrNoRows) {
			return "missing_reply", "no exact matching reply"
		}
		return "evidence_unavailable", "reply_query_failed"
	}
	return "reply_received", "matching_reply_id=" + sanitizeMetadata(replyID, 64)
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
		if s.Watchdog.TerminalClass != "" {
			parts = append(parts, "terminal_class="+safeLabel(s.Watchdog.TerminalClass, 32))
		}
		if s.Watchdog.TimeoutStatus != "" {
			parts = append(parts, "timeout_status="+safeLabel(s.Watchdog.TimeoutStatus, 32))
		}
		if s.Watchdog.TimeoutEvidence != "" {
			parts = append(parts, "timeout_evidence="+safeLabel(s.Watchdog.TimeoutEvidence, 128))
		}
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
	clone.Watchdog = WatchdogConfig{}
	clone.ActiveSessions = append([]SessionView{}, s.ActiveSessions...)
	clone.RecentSessions = append([]SessionView{}, s.RecentSessions...)
	clone.RecentAgentReports = append([]AgentReportView{}, s.RecentAgentReports...)
	clearWatchdogTransient := func(v *SessionView) {
		v.Watchdog.InactivityElapsed = ""
		v.Watchdog.InactivitySeconds = 0
		v.Watchdog.ReplyGraceRemainingSeconds = 0
	}
	for i := range clone.ActiveSessions {
		clone.ActiveSessions[i].Elapsed = ""
		clone.ActiveSessions[i].ElapsedSeconds = 0
		clearWatchdogTransient(&clone.ActiveSessions[i])
	}
	for i := range clone.RecentSessions {
		clone.RecentSessions[i].Elapsed = ""
		clone.RecentSessions[i].ElapsedSeconds = 0
		clearWatchdogTransient(&clone.RecentSessions[i])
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
	query := `SELECT a.id, a.request_id, r.project_id, r.requester, r.message_id, r.target,
	                 a.native_session_id, a.state, r.state, a.created_at,
	                 a.selected_model, a.selected_variant,
	                 a.effective_model, a.effective_variant,
	                 r.requested_model, r.requested_variant,
	                 r.selected_model, r.selected_variant,
	                 r.effective_model, r.effective_variant,
	                 COALESCE(a.failure_class,''), COALESCE(a.failure_code,''),
	                 COALESCE(a.failure_source,''), COALESCE(a.timeout_status,''),
	                 COALESCE(a.timeout_evidence,'')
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
		var requester string
		if err := rows.Scan(&v.AttemptID, &v.RequestID, &v.ProjectID, &requester, &messageID, &v.Agent,
			&v.NativeSessionID, &v.State, &v.RequestState, &v.StartedAt,
			&attModel, &attVariant, &attEffModel, &attEffVariant,
			&reqModel, &reqVariant, &reqSelModel, &reqSelVariant, &reqEffModel, &reqEffVariant,
			&v.failureClass, &v.failureCode, &v.failureSource, &v.timeoutStatus, &v.timeoutEvidence); err != nil {
			return nil, nil, fmt.Errorf("activation monitor: scan session: %w", err)
		}
		rawState, rawRequestState := v.State, v.RequestState
		v.MessageID = sanitizeMetadata(messageID, 64)
		v.AttemptID = sanitizeMetadata(v.AttemptID, 64)
		v.RequestID = sanitizeMetadata(v.RequestID, 64)
		v.ProjectID = sanitizeMetadata(v.ProjectID, 64)
		v.Requester = sanitizeMetadata(requester, 64)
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
		if v.Active {
			v.ElapsedStatus = ElapsedStatusRunningSinceLaunch
			v.ElapsedSeconds = elapsedSeconds(now, v.StartedAt)
			v.Elapsed = formatElapsed(v.ElapsedSeconds)
		} else {
			// The activation ledger records only created_at; no completion
			// timestamp exists. Reporting wall-clock time since launch as a
			// terminal duration grows forever and misrepresents run time.
			v.ElapsedStatus = ElapsedStatusCompletionTimeNotRecorded
			v.ElapsedSeconds = 0
			v.Elapsed = "not recorded"
		}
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
	query := `SELECT m.id, m.project_id, m.sender, m.recipient, m.subject,
	                 COALESCE(m.reference, ''), COALESCE(m.reply_to, ''), m.created_at,
	                 CASE WHEN EXISTS (
	                   SELECT 1 FROM pigeonhole_messages reply
	                    WHERE reply.project_id = m.project_id
	                      AND reply.reply_to = m.id
	                      AND lower(reply.sender) IN ('omega', 'operator')
	                 ) THEN 1 ELSE 0 END
	            FROM pigeonhole_messages m
	           WHERE m.created_at >= ?
	             AND lower(m.sender) NOT IN ('omega', 'operator')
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
		var replied int
		if err := rows.Scan(&r.ID, &r.ProjectID, &r.Sender, &r.Recipient,
			&r.Subject, &r.Reference, &r.ReplyTo, &r.CreatedAt, &replied); err != nil {
			return nil, fmt.Errorf("activation monitor: scan report: %w", err)
		}
		r.Replied = replied != 0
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
	// Historical/terminal session excerpts are never fetched by the default
	// reconcile path. They are explicit/on-demand (HistoryView or dashboard
	// history toggle) so idle refreshes cannot backfill transcripts or churn
	// the snapshot signature with historical output status changes.
	for i := range recent {
		recent[i].Output = SessionOutputView{
			Status: "not_collected",
			Note:   "historical output not queried by default; fetch on demand with --history or dashboard history",
		}
	}
}

func (m *Monitor) fetchOutput(ctx context.Context, now time.Time, sessionID string) SessionOutputView {
	if sessionID == "" {
		return SessionOutputView{Status: "unavailable", Note: "session has no native session id"}
	}
	if m.opts.OutputReader == nil {
		return SessionOutputView{
			Status: "unavailable",
			Note:   "read-only OpenCode runtime session output reader is unavailable",
		}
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
