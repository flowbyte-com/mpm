// Package dashboard provides the read-only unified MPM CLI dashboard.
//
// It composes existing status providers and the existing read-only activation
// monitor snapshot. It adds no daemon, database, table or write path. Every
// component carries an explicit state so unavailable, unknown, inactive and
// unhealthy conditions are never conflated.
package dashboard

// State is the explicit health/availability classification of one dashboard
// component.
type State string

const (
	StateHealthy     State = "healthy"
	StateDegraded    State = "degraded"
	StateUnhealthy   State = "unhealthy"
	StateInactive    State = "inactive"
	StateUnknown     State = "unknown"
	StateUnavailable State = "unavailable"
	StateExhausted   State = "exhausted"
	StateExpired     State = "expired"
)

const (
	ComponentStatusHealthy     = "active"
	ComponentStatusInactive    = "inactive"
	ComponentStatusUnknown     = "unknown"
	ComponentStatusUnavailable = "unavailable"
)

const (
	ObserverActive      = "active"
	ObserverInactive    = "inactive"
	ObserverUnknown     = "unknown"
	ObserverUnavailable = "unavailable"
)

const (
	GatewayServiceActive      = "active"
	GatewayServiceInactive    = "inactive"
	GatewayServiceFailed      = "failed"
	GatewayServiceUnknown     = "unknown"
	GatewayServiceUnavailable = "unavailable"

	GatewayReadinessReady       = "ready"
	GatewayReadinessNotReady    = "not_ready"
	GatewayReadinessUnknown     = "unknown"
	GatewayReadinessUnavailable = "unavailable"

	GatewayConnectivityConnected    = "connected"
	GatewayConnectivityDisconnected = "disconnected"
	GatewayConnectivityStale        = "stale"
	GatewayConnectivityUnknown      = "unknown"
	GatewayConnectivityUnavailable  = "unavailable"
)

// GatewayView is the sanitized gateway service, readiness and connectivity
// projection.
type GatewayView struct {
	Status                      State  `json:"status"`
	Service                     string `json:"service"`
	Connectivity                string `json:"connectivity"`
	Readiness                   string `json:"readiness"`
	HealthState                 string `json:"health_state,omitempty"`
	HealthObservation           string `json:"health_observation,omitempty"`
	HealthObservationAgeSeconds *int64 `json:"health_observation_age_seconds,omitempty"`
	HealthObservationReason     string `json:"health_observation_reason,omitempty"`
	HealthObservationSource     string `json:"health_observation_source,omitempty"`
	HealthObservedAt            string `json:"health_observed_at,omitempty"`
	HealthRemediation           string `json:"health_remediation,omitempty"`
	Detail                      string `json:"detail,omitempty"`
}

// SchedulerView is the scheduler daemon health projection read from the
// existing scheduler state heartbeat file.
type SchedulerView struct {
	Status             State  `json:"status"`
	LastTickAt         int64  `json:"last_tick_at,omitempty"`
	LastTickAgeSeconds int64  `json:"last_tick_age_seconds,omitempty"`
	UptimeSeconds      int64  `json:"uptime_seconds,omitempty"`
	TickCount          uint64 `json:"tick_count,omitempty"`
	PID                int    `json:"pid,omitempty"`
	LastError          string `json:"last_error,omitempty"`
	Detail             string `json:"detail,omitempty"`
}

// MonitorHealthView reports the activation monitor data source and the
// independent background notification observer state.
type MonitorHealthView struct {
	Status             State  `json:"status"`
	BackgroundObserver string `json:"background_observer"`
	LastSnapshotAt     string `json:"last_snapshot_at,omitempty"`
	Detail             string `json:"detail,omitempty"`
}

// RunningAgentsView is the bounded list of currently active activation
// attempts.
type RunningAgentsView struct {
	Status State              `json:"status"`
	Count  int                `json:"count"`
	Items  []RunningAgentView `json:"items"`
	Detail string             `json:"detail,omitempty"`
}

// RunningAgentView is one active activation attempt.
type RunningAgentView struct {
	Agent               string `json:"agent"`
	Model               string `json:"model"`
	ModelVariant        string `json:"model_variant,omitempty"`
	State               string `json:"state"`
	Elapsed             string `json:"elapsed"`
	ElapsedSeconds      int64  `json:"elapsed_seconds"`
	StartedAt           int64  `json:"started_at,omitempty"`
	NativeSessionID     string `json:"native_session_id"`
	AttemptID           string `json:"attempt_id"`
	RequestID           string `json:"request_id"`
	ProjectID           string `json:"project_id"`
	CommissionMessageID string `json:"commission_message_id,omitempty"`
	ActivityStatus      string `json:"activity_status,omitempty"`
	LongRunExceeded     bool   `json:"long_run_exceeded"`
}

// CurrentAssignmentsView is the bounded list of live durable assignments.
type CurrentAssignmentsView struct {
	Status    State            `json:"status"`
	Count     int              `json:"count"`
	Truncated bool             `json:"truncated"`
	Items     []AssignmentView `json:"items"`
	Detail    string           `json:"detail,omitempty"`
}

// AssignmentView is one live durable assignment projection (metadata only).
type AssignmentView struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	Recipient string `json:"recipient"`
	Owner     string `json:"owner,omitempty"`
	Role      string `json:"role"`
	State     string `json:"state"`
	Title     string `json:"title"`
	CreatedAt int64  `json:"created_at"`
	Age       string `json:"age"`
}

// QueuedActivationsView is the bounded list of queued activation requests.
type QueuedActivationsView struct {
	Status    State                  `json:"status"`
	Count     int                    `json:"count"`
	Truncated bool                   `json:"truncated"`
	Items     []QueuedActivationView `json:"items"`
	Detail    string                 `json:"detail,omitempty"`
	// Dispatch health is separate from read status and from donor scheduler
	// liveness: a live scheduler may be deferring every queued request.
	DispatchStatus       State    `json:"dispatch_status,omitempty"`
	DispatchBlocker      string   `json:"dispatch_blocker,omitempty"`
	DispatchBarriers     []string `json:"dispatch_barriers,omitempty"`
	DispatchAgeSeconds   int64    `json:"dispatch_age_seconds,omitempty"`
	DispatchAge          string   `json:"dispatch_age,omitempty"`
	DispatchRecovery     string   `json:"dispatch_recovery,omitempty"`
	DispatchRecoveryNote string   `json:"dispatch_recovery_note,omitempty"`
}

// QueuedActivationView is one queued activation request (metadata only).
type QueuedActivationView struct {
	ID                 string   `json:"id"`
	ProjectID          string   `json:"project_id"`
	Target             string   `json:"target"`
	MessageID          string   `json:"message_id"`
	Model              string   `json:"model,omitempty"`
	ModelVariant       string   `json:"model_variant,omitempty"`
	CreatedAt          int64    `json:"created_at"`
	Age                string   `json:"age"`
	DispatchBlockers   []string `json:"dispatch_blockers,omitempty"`
	DispatchBarrier    string   `json:"dispatch_barrier,omitempty"`
	DispatchAgeSeconds int64    `json:"dispatch_age_seconds,omitempty"`
	DispatchAge        string   `json:"dispatch_age,omitempty"`
	DispatchRecovery   string   `json:"dispatch_recovery,omitempty"`
}

// ActivationBudgetView reports the armed pilot limits, lifetime launch budget
// and current concurrency utilisation.
type ActivationBudgetView struct {
	Status                    State  `json:"status"`
	Enabled                   bool   `json:"enabled"`
	EffectiveEnabled          bool   `json:"effective_enabled"`
	Armed                     bool   `json:"armed"`
	ArmedAt                   int64  `json:"armed_at,omitempty"`
	ExpiresAt                 int64  `json:"expires_at,omitempty"`
	ExpiresAtRFC3339          string `json:"expires_at_rfc3339,omitempty"`
	Expired                   bool   `json:"expired"`
	TimeRemainingSeconds      int64  `json:"time_remaining_seconds"`
	UnlimitedLaunches         bool   `json:"unlimited_launches"`
	PolicySource              string `json:"policy_source,omitempty"`
	PolicyValid               bool   `json:"policy_valid"`
	MaxInflight               int    `json:"max_inflight"`
	MaxQueue                  int    `json:"max_queue"`
	MaxTotalLaunches          int64  `json:"max_total_launches"`
	RequestsAdmitted          int64  `json:"requests_admitted"`
	LaunchesPerformed         int64  `json:"launches_performed"`
	Used                      int64  `json:"used"`
	Remaining                 int64  `json:"remaining"`
	Exhausted                 bool   `json:"exhausted"`
	ActiveSessions            int    `json:"active_sessions"`
	ActiveAttempts            int    `json:"active_attempts"`
	ConcurrencyUtilizationPct int    `json:"concurrency_utilization_percent"`
	Detail                    string `json:"detail,omitempty"`
}

// RecentSessionsView is the bounded recent terminal session outcome list.
type RecentSessionsView struct {
	Status State               `json:"status"`
	Count  int                 `json:"count"`
	Items  []RecentSessionView `json:"items"`
	Detail string              `json:"detail,omitempty"`
}

// RecentSessionView is one recently terminal activation attempt, including
// only available structured failure reasons (never raw logs or prompts).
type RecentSessionView struct {
	Agent                    string   `json:"agent"`
	Model                    string   `json:"model"`
	ModelVariant             string   `json:"model_variant,omitempty"`
	NativeSessionID          string   `json:"native_session_id"`
	State                    string   `json:"state"`
	Outcome                  string   `json:"outcome"`
	FailureReason            string   `json:"failure_reason,omitempty"`
	TerminalClass            string   `json:"terminal_class,omitempty"`
	TimeoutStatus            string   `json:"timeout_status,omitempty"`
	TimeoutEvidence          string   `json:"timeout_evidence,omitempty"`
	ReplyStatus              string   `json:"reply_status,omitempty"`
	ReplyEvidence            string   `json:"reply_evidence,omitempty"`
	FailureReasons           []string `json:"failure_reasons,omitempty"`
	Elapsed                  string   `json:"elapsed"`
	ElapsedSeconds           int64    `json:"elapsed_seconds"`
	AttemptID                string   `json:"attempt_id"`
	RequestID                string   `json:"request_id"`
	ProjectID                string   `json:"project_id"`
	CompletionScope          string   `json:"completion_scope"`
	CommissionedWorkVerified bool     `json:"commissioned_work_verified"`
}

// OmegaCorrespondenceView is the bounded outstanding Omega correspondence
// metadata projection. It never contains subjects, bodies or references and
// never consumes or acknowledges messages.
type OmegaCorrespondenceView struct {
	Status      State              `json:"status"`
	Outstanding int                `json:"outstanding"`
	Truncated   bool               `json:"truncated"`
	Items       []OmegaMessageView `json:"items"`
	Detail      string             `json:"detail,omitempty"`
}

// OmegaMessageView is one outstanding message involving Omega, metadata only.
type OmegaMessageView struct {
	ID        string `json:"id"`
	ProjectID string `json:"project_id"`
	Direction string `json:"direction"`
	Sender    string `json:"sender"`
	Recipient string `json:"recipient"`
	CreatedAt int64  `json:"created_at"`
	Age       string `json:"age"`
	Read      bool   `json:"read"`
	Acked     bool   `json:"acknowledged"`
}

// Snapshot is one complete read-only dashboard frame. The same value drives
// the interactive TUI, the human --once renderer and the --json envelope.
type Snapshot struct {
	Success             bool                    `json:"success"`
	Command             string                  `json:"command"`
	ReadOnly            bool                    `json:"read_only"`
	GeneratedAt         int64                   `json:"generated_at"`
	GeneratedAtRFC3339  string                  `json:"generated_at_rfc3339"`
	Gateway             GatewayView             `json:"gateway"`
	Scheduler           SchedulerView           `json:"scheduler"`
	ActivationMonitor   MonitorHealthView       `json:"activation_monitor"`
	RunningAgents       RunningAgentsView       `json:"running_agents"`
	CurrentAssignments  CurrentAssignmentsView  `json:"current_assignments"`
	QueuedActivations   QueuedActivationsView   `json:"queued_activations"`
	ActivationBudget    ActivationBudgetView    `json:"activation_budget"`
	RecentSessions      RecentSessionsView      `json:"recent_sessions"`
	OmegaCorrespondence OmegaCorrespondenceView `json:"omega_correspondence"`
}
