package activationmonitor

import (
	"context"
	"strings"
	"time"
)

const (
	// DefaultLongRunThreshold is the default elapsed-time threshold for a
	// per-attempt long-run warning.
	DefaultLongRunThreshold = 60 * time.Minute
	// DefaultInactivityThreshold is the default window without observable
	// session activity before an inactivity warning (issue #329: 15 minutes).
	DefaultInactivityThreshold = 15 * time.Minute
	// DefaultReplyGrace is the default grace window after a successful
	// commissioned run before its missing matching reply is flagged.
	DefaultReplyGrace = 5 * time.Minute
	// DefaultTelemetryRefreshInterval throttles repeated read-only runtime
	// telemetry queries. Idle deadlines force one bounded refresh when due.
	DefaultTelemetryRefreshInterval = 30 * time.Second

	TerminalClassSucceeded        = "succeeded"
	TerminalClassGenericFailure   = "generic_failure"
	TerminalClassAmbiguousStale   = "ambiguous_stale"
	TerminalClassConfirmedTimeout = "confirmed_timeout"
	TerminalClassUnknown          = "unknown"

	TimeoutStatusNotApplicable = "not_applicable"
	TimeoutStatusUnavailable   = "unavailable"
	TimeoutStatusNotConfirmed  = "not_confirmed"
	TimeoutStatusConfirmed     = "confirmed"

	// TimeoutEvidenceUnavailable is the explicit statement that the current
	// activation producer does not persist structured timeout evidence. The
	// monitor never infers a timeout from elapsed time or launch config.
	TimeoutEvidenceUnavailable = "producer_does_not_record_timeout_evidence"

	ActivityStatusActive               = "active"
	ActivityStatusObservedInactive     = "observed_inactive"
	ActivityStatusTelemetryUnavailable = "telemetry_unavailable"
	ActivityStatusNotApplicable        = "not_applicable"

	TelemetryStatusAvailable    = "available"
	TelemetryStatusUnavailable  = "unavailable"
	TelemetryStatusNotCollected = "not_collected"

	ReplyStatusNotApplicable       = "not_applicable"
	ReplyStatusDisabled            = "disabled"
	ReplyStatusPendingGrace        = "pending_grace"
	ReplyStatusReplyReceived       = "reply_received"
	ReplyStatusMissingReply        = "missing_reply"
	ReplyStatusEvidenceUnavailable = "evidence_unavailable"

	TelemetrySourceLabel = "opencode session.get (timing metadata only)"
)

// SessionTelemetry is the narrow read-only runtime timing observation used for
// observable session activity. It carries only runtime timing/outcome metadata,
// never session output or prompts.
type SessionTelemetry struct {
	Available  bool
	Source     string
	Reason     string
	Outcome    string
	CreatedAt  int64
	UpdatedAt  int64
	BusyOpen   bool
	IdleClosed bool
}

// SessionTelemetryReader is the existing read-only exact-session runtime
// observation path. Implementations must not launch or mutate a session.
type SessionTelemetryReader interface {
	SessionTelemetry(ctx context.Context, sessionID string) (SessionTelemetry, error)
}

// TimeoutEvidence is explicit, structured timeout confirmation. The current
// producer does not record any (Available=false), so callers must not infer a
// timeout from elapsed time, state alone or launch config. A future producer
// change could supply it without changing this classification boundary.
type TimeoutEvidence struct {
	Available bool
	Confirmed bool
	Source    string
}

// ClassifyTerminal distinguishes a confirmed timeout from generic failure and
// ambiguous stale state. A timeout is reported ONLY when explicit evidence is
// supplied (Confirmed with a non-empty source). Succeeded is never a timeout.
func ClassifyTerminal(state string, ev TimeoutEvidence) (class, timeoutStatus, evidenceNote string) {
	source := sanitizeMetadata(strings.TrimSpace(ev.Source), 128)
	switch state {
	case "succeeded":
		return TerminalClassSucceeded, TimeoutStatusNotApplicable, ""
	case "failed", "stale":
		base := TerminalClassGenericFailure
		if state == "stale" {
			base = TerminalClassAmbiguousStale
		}
		if ev.Confirmed && ev.Available {
			if source == "" {
				return base, TimeoutStatusUnavailable, "timeout_evidence_missing_source"
			}
			return TerminalClassConfirmedTimeout, TimeoutStatusConfirmed, source
		}
		if ev.Confirmed {
			return base, TimeoutStatusUnavailable, "timeout_evidence_inconsistent"
		}
		if ev.Available {
			note := source
			if note == "" {
				note = "explicit_timeout_evidence_not_confirmed"
			}
			return base, TimeoutStatusNotConfirmed, note
		}
		return base, TimeoutStatusUnavailable, TimeoutEvidenceUnavailable
	default:
		return TerminalClassUnknown, TimeoutStatusUnavailable, TimeoutEvidenceUnavailable
	}
}

// SessionWatchdogView is the per-session watchdog projection included in JSON
// and human snapshots. All values are structured metadata only.
type SessionWatchdogView struct {
	LongRunThreshold        string `json:"long_run_threshold,omitempty"`
	LongRunThresholdSeconds int64  `json:"long_run_threshold_seconds,omitempty"`
	LongRunExceeded         bool   `json:"long_run_exceeded"`

	InactivityThreshold        string `json:"inactivity_threshold,omitempty"`
	InactivityThresholdSeconds int64  `json:"inactivity_threshold_seconds,omitempty"`
	ActivityStatus             string `json:"activity_status,omitempty"`
	InactivityElapsed          string `json:"inactivity_elapsed,omitempty"`
	InactivitySeconds          int64  `json:"inactivity_seconds,omitempty"`
	TelemetryStatus            string `json:"telemetry_status,omitempty"`
	TelemetrySource            string `json:"telemetry_source,omitempty"`
	TelemetryNote              string `json:"telemetry_note,omitempty"`
	ObservedSessionUpdatedAt   int64  `json:"observed_session_updated_at,omitempty"`

	TerminalClass   string `json:"terminal_class,omitempty"`
	TimeoutStatus   string `json:"timeout_status,omitempty"`
	TimeoutEvidence string `json:"timeout_evidence,omitempty"`

	ReplyGrace                 string `json:"reply_grace,omitempty"`
	ReplyGraceSeconds          int64  `json:"reply_grace_seconds,omitempty"`
	CommissionMessageID        string `json:"commission_message_id,omitempty"`
	ReplyStatus                string `json:"reply_status,omitempty"`
	ReplyEvidence              string `json:"reply_evidence,omitempty"`
	ReplyGraceRemainingSeconds int64  `json:"reply_grace_remaining_seconds,omitempty"`
}

// WatchdogConfig is the snapshot-level summary of configured watchdog alerts.
type WatchdogConfig struct {
	LongRunThreshold           string `json:"long_run_threshold"`
	LongRunThresholdSeconds    int64  `json:"long_run_threshold_seconds"`
	InactivityThreshold        string `json:"inactivity_threshold"`
	InactivityThresholdSeconds int64  `json:"inactivity_threshold_seconds"`
	ReplyGrace                 string `json:"reply_grace"`
	ReplyGraceSeconds          int64  `json:"reply_grace_seconds"`
	TimeoutEvidence            string `json:"timeout_evidence"`
	TimeoutEvidenceNote        string `json:"timeout_evidence_note"`
}

type activityTrack struct {
	anchor           time.Time
	unavailableSince time.Time
	lastAvailable    bool
	lastUpdated      int64
}

type replyTrack struct {
	observedAt time.Time
	baseline   bool
}

type telemetryCacheEntry struct {
	result SessionTelemetry
	at     time.Time
}

type telemetryDeadline struct {
	at  time.Time
	due bool
}

func sessionWatchdogKey(attemptID, suffix string) string {
	return "session:" + attemptID + ":" + suffix
}

func formatDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	return d.String()
}

func durationSeconds(d time.Duration) int64 {
	if d <= 0 {
		return 0
	}
	return int64(d / time.Second)
}

func watchdogConfigFor(opts Options) WatchdogConfig {
	return WatchdogConfig{
		LongRunThreshold:           formatDuration(opts.LongRunThreshold),
		LongRunThresholdSeconds:    durationSeconds(opts.LongRunThreshold),
		InactivityThreshold:        formatDuration(opts.InactivityThreshold),
		InactivityThresholdSeconds: durationSeconds(opts.InactivityThreshold),
		ReplyGrace:                 formatDuration(opts.ReplyGrace),
		ReplyGraceSeconds:          durationSeconds(opts.ReplyGrace),
		TimeoutEvidence:            TimeoutEvidenceUnavailable,
		TimeoutEvidenceNote:        "attempt ledger records failed/stale state only; timeout is never inferred and confirmed_timeout requires explicit producer evidence",
	}
}

func replyEvidenceNote(status, detail string) string {
	if detail != "" {
		return detail
	}
	switch status {
	case ReplyStatusReplyReceived:
		return "exact matching reply present"
	case ReplyStatusMissingReply:
		return "no exact matching reply after grace"
	case ReplyStatusPendingGrace:
		return "grace window in progress"
	case ReplyStatusEvidenceUnavailable:
		return "reply evidence unavailable"
	case ReplyStatusDisabled:
		return "reply watchdog disabled"
	}
	return ""
}
