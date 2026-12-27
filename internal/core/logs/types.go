// Package logs is the single read-only projection over MPM's existing
// diagnostic logs. It never writes, rotates, purges, or creates state.
package logs

import (
	"context"
	"database/sql"
	"time"
)

// Source names are a fixed registry. Callers cannot supply paths, units, or
// arbitrary selectors; every source below maps to a fixed existing store.
const (
	SourceAudit        = "audit"
	SourceWatchdog     = "watchdog"
	SourceInvocations  = "invocations"
	SourceActivation   = "activation"
	SourceGateway      = "gateway"
	SourceCoordination = "coordination"
	SourceMirror       = "mirror"
	SourceUpdate       = "update"
	SourceSchedulerLog = "scheduler-journal"
	SourceGatewayLog   = "gateway-journal"
	SourceMonitorLog   = "monitor-journal"
	SourceBashLocal    = "bash-local"
	SourceBashRemote   = "bash-remote"
	SourceTranscripts  = "transcripts"
)

// Fixed identity and storage policy used by the gateway scope. The gateway
// policy owns the same authority; this is the backend defense-in-depth copy.
const (
	FixedOmegaProjectID = "cpj-f2fe1ca0fc4475d6"
	FixedOmegaAgentID   = "omega"
)

// Fixed systemd user units for local-only, bounded journal tails.
const (
	UnitScheduler = "mpm-scheduler.service"
	UnitGateway   = "mpm-gateway.service"
	UnitMonitor   = "mpm-activation-monitor.service"
)

// Severity vocabulary, ordered from least to most severe.
const (
	SeverityDebug    = "debug"
	SeverityInfo     = "info"
	SeverityWarn     = "warn"
	SeverityError    = "error"
	SeverityCritical = "critical"
)

// Source statuses.
const (
	StatusOK          = "ok"
	StatusEmpty       = "empty"
	StatusUnavailable = "unavailable"
	StatusDenied      = "denied"
)

// Bounds. Every field and page is bounded before serialization.
const (
	MaxMessageBytes = 512
	MaxFieldBytes   = 128
	MaxMetaBytes    = 160
	MaxMetadataKeys = 12
	DefaultLimit    = 50
	MaxLimit        = 500
	DefaultMaxBytes = 256 * 1024
	MaxCursorBytes  = 512
	DefaultWindow   = 24 * time.Hour
	DefaultMaxScan  = 5000
)

// Entry is the normalized, redacted diagnostic record. Only allowlisted
// scalar metadata is populated; source content (previews, command text,
// message bodies, transcripts, stack traces, raw payloads) is never copied.
type Entry struct {
	TS        string            `json:"ts"`
	Source    string            `json:"source"`
	ID        string            `json:"id"`
	Severity  string            `json:"severity"`
	Event     string            `json:"event,omitempty"`
	Message   string            `json:"message,omitempty"`
	SessionID string            `json:"session_id,omitempty"`
	ProjectID string            `json:"project_id,omitempty"`
	Agent     string            `json:"agent,omitempty"`
	Scope     string            `json:"scope"`
	Refs      map[string]string `json:"refs,omitempty"`
	Metadata  map[string]string `json:"metadata,omitempty"`
	Redacted  bool              `json:"redacted,omitempty"`
	Truncated bool              `json:"truncated,omitempty"`
}

// SourceStatus reports the truthful outcome for one requested source.
type SourceStatus struct {
	Name      string `json:"name"`
	Status    string `json:"status"`
	Reason    string `json:"reason,omitempty"`
	Scope     string `json:"scope"`
	Matched   int    `json:"matched,omitempty"`
	Returned  int    `json:"returned,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// Response is the machine-readable envelope shared by CLI, MCP and gateway.
type Response struct {
	Success     bool           `json:"success"`
	ReadOnly    bool           `json:"read_only"`
	GeneratedAt string         `json:"generated_at"`
	Sources     []SourceStatus `json:"sources"`
	Entries     []Entry        `json:"entries"`
	Count       int            `json:"count"`
	Limit       int            `json:"limit"`
	HasMore     bool           `json:"has_more"`
	NextCursor  string         `json:"next_cursor,omitempty"`
	Truncated   bool           `json:"truncated"`
}

// Request is a validated query. Since/Until are Unix seconds; zero means the
// default 24h window ending at Now.
type Request struct {
	Sources   []string
	Severity  string
	Since     int64
	Until     int64
	Session   string
	Limit     int
	Cursor    string
	MaxBytes  int
	ProjectID string
	AgentID   string
}

// Options configures fixed storage paths and access scope. Paths are
// populated by trusted callers from documented MPM locations; request
// callers never provide paths.
type Options struct {
	DB               *sql.DB
	WatchdogPath     string
	MirrorPath       string
	UpdatePath       string
	CoordinationPath string
	GatewayAuditPath string
	Workspace        string
	OperatorLocal    bool // allow local-only mirror/update metadata
	AllowJournals    bool // local CLI only; fixed unit whitelist
	GatewayScope     bool // fixed Omega/project/session scope
	FixedProjectID   string
	GatewaySessionID string
	Now              func() time.Time
	MaxScan          int
	DefaultLimit     int
	MaxLimit         int
	JournalRunner    JournalRunner
}

// JournalRunner runs one bounded fixed-unit journal query. Tests inject a
// hermetic implementation; production uses exec.CommandContext.
type JournalRunner func(ctx context.Context, unit string, lines int) (string, error)

// SourceInfo describes a fixed source in the public registry.
type SourceInfo struct {
	Name          string `json:"name"`
	Scope         string `json:"scope"`
	LocalAccess   string `json:"local_access"`
	GatewayAccess string `json:"gateway_access"`
	Description   string `json:"description"`
}
