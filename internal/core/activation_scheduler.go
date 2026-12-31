// activation_scheduler.go — RCN-003B3 scheduler-owned activation handler.
//
// This is the bounded scheduler side of the activation ledger. It claims
// queued activation requests with an atomic transaction, coalesces pending
// requests for one project/target into one activation session, writes the
// per-attempt ledger rows before launch, registers/verifies runtime
// occupancy through the existing occupancy contract, and reconciles
// in-flight attempts from authoritative runtime evidence after a restart.
//
// It does not create assignments, leases, sessions, tools or schema. Every
// launch goes through the narrow ActivationLauncher seam; the scheduler
// slice leaves the production launcher unconfigured and automatic
// activation disabled by default. No request body or message content is
// ever copied into a launch request or report.
package internal

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

const (
	// ActivationSchedulerOwner is the fixed owner identity used by the
	// scheduler-owned activation handler. It is not caller-supplied.
	ActivationSchedulerOwner = "mpm-scheduler"

	ActivationStateQueued      = "queued"
	ActivationStateClaimed     = "claimed"
	ActivationStateRunning     = "running"
	ActivationStateSucceeded   = "succeeded"
	ActivationStateFailed      = "failed"
	ActivationStateStale       = "stale"
	ActivationStateUnavailable = "unavailable"

	ActivationAttemptStateClaimed   = "claimed"
	ActivationAttemptStateRunning   = "running"
	ActivationAttemptStateSucceeded = "succeeded"
	ActivationAttemptStateFailed    = "failed"
	ActivationAttemptStateStale     = "stale"

	ActivationReasonNotRegistered         = "not_registered"
	ActivationReasonWithdrawn             = "withdrawn"
	ActivationReasonAmbiguousOrientation  = "ambiguous_orientation"
	ActivationReasonOccupancyUnknown      = "occupancy_unknown"
	ActivationReasonManualUnverifiable    = "manual_occupancy_unverifiable"
	ActivationReasonLeaseStale            = "lease_stale"
	ActivationReasonFenced                = "fenced"
	ActivationReasonOccupancyActive       = "occupancy_active"
	ActivationReasonInflightCap           = "inflight_cap"
	ActivationReasonTargetInflight        = "target_inflight"
	ActivationReasonMinInterval           = "min_interval"
	ActivationReasonQueueLimit            = "queue_limit"
	ActivationReasonAmbiguousAttempt      = "ambiguous_attempt"
	ActivationReasonPreLaunchRecovery     = "pre_launch_recovery"
	ActivationReasonSessionEnded          = "session_ended"
	ActivationReasonLaunchFailed          = "launch_failed"
	ActivationReasonLaunchAmbiguous       = "launch_ambiguous"
	ActivationReasonOccupancyRegistration = "occupancy_registration_failed"
	ActivationReasonCancelledBeforeLaunch = "cancelled_before_launch"
	ActivationReasonRetryLimit            = "retry_limit"
	ActivationReasonDisabled              = "disabled"
	ActivationReasonSelectionUnavailable  = "selection_unavailable"
	ActivationReasonBudgetExhausted       = "budget_exhausted"
	ActivationReasonExpired               = "expired"

	ActivationLaunchRunning   = "running"
	ActivationLaunchSucceeded = "succeeded"
	ActivationLaunchFailed    = "failed"
)

// ActivationLaunchRequest is the only data the launcher receives. Message
// bodies, references, commands, models, environments and credentials never
// enter it. OccupancyID/OccupancyEpoch are the scheduler-created occupancy
// fence the production launcher verifies immediately before spawning.
type ActivationLaunchRequest struct {
	ProjectID       string
	Target          string
	Address         string
	Owner           string
	NativeSessionID string
	RequestIDs      []string
	OccupancyID     string
	OccupancyEpoch  int64
	// SelectedModel/SelectedVariant are the exact operator-approved pair
	// bound to the claimed request rows (empty only for legacy rows with no
	// scheduler selection resolver; the production launcher resolves the
	// current config default before verifying the pair).
	SelectedModel   string
	SelectedVariant string
}

// ActivationLaunchDiagnostic is bounded, metadata-only terminal failure
// evidence reported by the launcher (or scheduler for pre-launch/reconcile
// outcomes). It never carries raw command output or model text. Empty old
// rows mean "unknown" and are never inferred as timeout.
type ActivationLaunchDiagnostic struct {
	FailureClass    string
	FailureCode     string
	FailureSource   string
	TimeoutStatus   string
	TimeoutEvidence string
}

const (
	ActivationTimeoutConfirmed     = "confirmed"
	ActivationTimeoutNotConfirmed  = "not_confirmed"
	ActivationTimeoutUnavailable   = "unavailable"
	ActivationTimeoutNotApplicable = "not_applicable"
)

// ActivationLaunchResult is the launcher's reported outcome. Unknown values
// are treated as an ambiguous attempt hard barrier. EffectiveModel and
// EffectiveVariant carry the runtime's own verified model/variant readback
// and are persisted to the exact request/attempt rows. Diagnostic carries
// truthful failure/timeout metadata on failure paths.
type ActivationLaunchResult struct {
	State            string
	EffectiveModel   string
	EffectiveVariant string
	Diagnostic       ActivationLaunchDiagnostic
}

// ActivationLauncher is the controlled launch seam. This slice exercises
// it with isolated fake/controlled implementations; no production launch
// is wired here.
type ActivationLauncher interface {
	LaunchActivation(ctx context.Context, req ActivationLaunchRequest) (ActivationLaunchResult, error)
}

// ActivationLauncherFunc adapts a function to ActivationLauncher.
type ActivationLauncherFunc func(ctx context.Context, req ActivationLaunchRequest) (ActivationLaunchResult, error)

func (f ActivationLauncherFunc) LaunchActivation(ctx context.Context, req ActivationLaunchRequest) (ActivationLaunchResult, error) {
	return f(ctx, req)
}

// ActivationSchedulerOptions are the bounded limits and injected seams for
// one scheduler handler pass. Zero values are normalised to safe defaults
// by RunActivationScheduler.
type ActivationSchedulerOptions struct {
	// The daemon supplies one pool across passes and canonical paths from
	// the same verified operator configuration. Nil keeps synchronous calls.
	Workers           *ActivationWorkers
	Workspaces        map[string]string
	Owner             string
	MaxInflight       int
	MinLaunchInterval time.Duration
	MaxQueue          int
	TargetAllowlist   []string
	Now               func() time.Time
	Probe             OccupancySessionProbe
	Launcher          ActivationLauncher
	// SelectionResolver resolves/validates the group's selected pair against
	// current operator policy. Empty inputs resolve the target default.
	// nil preserves legacy test seams that inject a controlled launcher.
	SelectionResolver func(target, requestedModel, requestedVariant string) (resolvedModel, resolvedVariant string, err error)
	// MaxTotalLaunches > 0 enforces an explicit lifetime launch/admission
	// budget against the durable ledger counts relative to the base counts
	// captured by the local operator arm step. Zero disables only the
	// direct-core seam; the production handler always sets an armed budget
	// or an explicit time-bound UnlimitedLaunches policy and fails closed
	// when neither is present.
	MaxTotalLaunches  int64
	UnlimitedLaunches bool
	// ExpiresAt is the durable absolute UTC expiry of the operator-armed
	// authority window (Unix seconds). Zero means a legacy policy with no
	// time bound. Expiry is enforced at admission and dispatch/claim; an
	// expired window refuses new claims and terminates stale queued rows
	// while already-running sessions are left to finish and reconcile.
	ExpiresAt          int64
	BudgetBaseRequests int64
	BudgetBaseLaunches int64
}

// ActivationOutcome is a bounded metadata-only report item.
type ActivationOutcome struct {
	ProjectID       string   `json:"project_id"`
	Target          string   `json:"target"`
	RequestIDs      []string `json:"request_ids,omitempty"`
	AttemptIDs      []string `json:"attempt_ids,omitempty"`
	NativeSessionID string   `json:"native_session_id,omitempty"`
	State           string   `json:"state"`
	Reason          string   `json:"reason,omitempty"`
	// AgeSeconds is the age of the oldest request in the group at the time
	// of a dispatch deferral, so journals expose how long the actual blocker
	// has held the request (not just the blocker name).
	AgeSeconds int64 `json:"age_seconds,omitempty"`
	// blockerSessionID/blockerReceipt are internal metadata for persisting the
	// actual scheduler-observed blocker; they are not exposed in the outcome
	// JSON/journal surface.
	blockerSessionID string
	blockerReceipt   string
}

// ActivationRunReport is the bounded result of one scheduler handler pass.
type ActivationRunReport struct {
	Claimed     int                 `json:"claimed"`
	Launched    int                 `json:"launched"`
	Running     int                 `json:"running"`
	Succeeded   int                 `json:"succeeded"`
	Failed      int                 `json:"failed"`
	Stale       int                 `json:"stale"`
	Unavailable int                 `json:"unavailable"`
	Deferred    int                 `json:"deferred"`
	Reconciled  int                 `json:"reconciled"`
	Outcomes    []ActivationOutcome `json:"outcomes,omitempty"`
}

func (r *ActivationRunReport) add(o ActivationOutcome) {
	r.Outcomes = append(r.Outcomes, o)
	switch o.State {
	case ActivationStateRunning:
		r.Running++
	case ActivationStateSucceeded:
		r.Succeeded++
	case ActivationStateFailed:
		r.Failed++
	case ActivationStateStale:
		r.Stale++
	case ActivationStateUnavailable:
		r.Unavailable++
	case "deferred":
		r.Deferred++
	}
}

type activationLedgerRequest struct {
	ID               string
	ProjectID        string
	Target           string
	Requester        string
	State            string
	Epoch            int64
	CreatedAt        int64
	RequestedModel   string
	RequestedVariant string
	SelectedModel    string
	SelectedVariant  string
	EffectiveModel   string
	EffectiveVariant string
}

type activationLedgerAttempt struct {
	ID               string
	RequestID        string
	Attempt          int
	ClaimEpoch       int64
	Owner            string
	NativeSessionID  string
	State            string
	CreatedAt        int64
	SelectedModel    string
	SelectedVariant  string
	EffectiveModel   string
	EffectiveVariant string
}

type activationOccupancyLiveRow struct {
	ID              string
	ProjectID       string
	Target          string
	Address         string
	Owner           string
	NativeSessionID string
	State           string
	Epoch           int64
}

type activationQueuedGroup struct {
	ProjectID       string
	Target          string
	SelectedModel   string
	SelectedVariant string
	Requests        []activationLedgerRequest
}

type activationClaimedGroup struct {
	ProjectID        string
	Target           string
	Address          string
	Owner            string
	NativeSessionID  string
	SelectedModel    string
	SelectedVariant  string
	EffectiveModel   string
	EffectiveVariant string
	Requests         []activationLedgerRequest
	Attempts         []activationLedgerAttempt
	OccupancyID      string
	OccupancyEpoch   int64
	Diagnostic       ActivationLaunchDiagnostic
}

var errActivationClaimConflict = errors.New("activation: claim conflict")
var errActivationWindowExpired = errors.New("activation: authority window expired")

// ErrActivationLaunchNotStarted classifies a launcher refusal that happened
// BEFORE any runtime process was spawned (configuration, identity, workspace
// binding, occupancy fence or pre-spawn agent verification). It is distinct
// from an ambiguous in-flight launch error, which must remain a hard barrier.
var ErrActivationLaunchNotStarted = errors.New("activation: launch did not start")

func truncateDiagnosticField(s string, max int) string {
	return truncateUTF8(strings.TrimSpace(s), max)
}

func normalizeActivationDiagnostic(d ActivationLaunchDiagnostic) ActivationLaunchDiagnostic {
	d.FailureClass = truncateDiagnosticField(d.FailureClass, 64)
	d.FailureCode = truncateDiagnosticField(d.FailureCode, 64)
	d.FailureSource = truncateDiagnosticField(d.FailureSource, 128)
	d.TimeoutStatus = truncateDiagnosticField(d.TimeoutStatus, 32)
	d.TimeoutEvidence = truncateDiagnosticField(d.TimeoutEvidence, 160)
	return d
}

func schedulerActivationDiagnostic(class, code string) ActivationLaunchDiagnostic {
	return normalizeActivationDiagnostic(ActivationLaunchDiagnostic{
		FailureClass:    class,
		FailureCode:     code,
		FailureSource:   "activation_scheduler",
		TimeoutStatus:   ActivationTimeoutNotConfirmed,
		TimeoutEvidence: "activation_scheduler:" + code,
	})
}

func fallbackLaunchErrorDiagnostic(notStarted bool) ActivationLaunchDiagnostic {
	if notStarted {
		return normalizeActivationDiagnostic(ActivationLaunchDiagnostic{
			FailureClass: "prelaunch_refused", FailureCode: "prelaunch_refused",
			FailureSource: "activation_launcher", TimeoutStatus: ActivationTimeoutNotConfirmed,
			TimeoutEvidence: "activation_launcher:prelaunch_refused",
		})
	}
	return normalizeActivationDiagnostic(ActivationLaunchDiagnostic{
		FailureClass: "launch_ambiguous", FailureCode: "ambiguous_launch_error",
		FailureSource: "activation_launcher", TimeoutStatus: ActivationTimeoutUnavailable,
		TimeoutEvidence: "producer_does_not_record_timeout_evidence",
	})
}

func normalizeActivationOptions(o ActivationSchedulerOptions) ActivationSchedulerOptions {
	if o.Owner == "" {
		o.Owner = ActivationSchedulerOwner
	}
	if o.MaxInflight <= 0 {
		o.MaxInflight = 1
	}
	if o.MaxQueue <= 0 {
		o.MaxQueue = 50
	}
	if len(o.TargetAllowlist) == 0 {
		o.TargetAllowlist = []string{"alpha", "charlie"}
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	return o
}

// RunActivationScheduler performs one bounded scheduler pass:
//  1. reconcile in-flight requests/attempts from authoritative evidence;
//  2. claim eligible queued requests (coalesced per project/target) within caps;
//  3. register occupancy, write the attempt running state before launch, and
//     invoke the injected launcher seam;
//  4. record the fenced terminal outcome and release occupancy where safe.
func RunActivationScheduler(ctx context.Context, dm CoreDB, opts ActivationSchedulerOptions) (ActivationRunReport, error) {
	var report ActivationRunReport
	if dm == nil {
		return report, errors.New("activation scheduler: database is required")
	}
	opts = normalizeActivationOptions(opts)
	if opts.Launcher == nil {
		return report, errors.New("activation scheduler: no launcher is configured; refusing to claim")
	}
	if opts.ExpiresAt < 0 {
		return report, errors.New("activation scheduler: expires_at must not be negative")
	}
	if opts.UnlimitedLaunches && opts.ExpiresAt <= 0 {
		return report, errors.New("activation scheduler: unlimited launches require a time-bound expiry")
	}
	if opts.UnlimitedLaunches && opts.MaxTotalLaunches != 0 {
		return report, errors.New("activation scheduler: unlimited launches conflict with max_total_launches")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return report, nil
	}

	if w := opts.Workers; w != nil {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.reap()
	}
	if err := reconcileActivationInFlight(ctx, dm, opts, &report); err != nil {
		return report, err
	}
	if err := reconcileOrphanActivationOccupancy(ctx, dm, opts, &report); err != nil {
		return report, err
	}
	if err := ctx.Err(); err != nil {
		return report, nil
	}
	// The authority window is checked against the durable absolute expiry at
	// every dispatch pass (including after restart/reboot). Once expired,
	// no queued row may be claimed: stale queued work is terminally marked
	// unavailable with reason expired so a later re-arm cannot silently
	// replay it. Already-running sessions were reconciled above and remain
	// unaffected by expiry.
	if opts.ExpiresAt > 0 && opts.Now().UTC().Unix() >= opts.ExpiresAt {
		expired, err := expireQueuedActivationRequests(dm)
		if err != nil {
			return report, err
		}
		for _, r := range expired {
			report.add(ActivationOutcome{
				ProjectID: r.ProjectID, Target: r.Target, RequestIDs: []string{r.ID},
				State: ActivationStateUnavailable, Reason: ActivationReasonExpired,
			})
		}
		return report, nil
	}

	groups, err := loadQueuedActivationGroups(dm, opts.MaxQueue)
	if err != nil {
		return report, err
	}
	allowed := make(map[string]bool, len(opts.TargetAllowlist))
	for _, t := range opts.TargetAllowlist {
		allowed[t] = true
	}
	for _, g := range groups {
		if err := ctx.Err(); err != nil {
			return report, nil
		}
		if !allowed[g.Target] || strings.EqualFold(g.Target, "omega") {
			if err := markQueuedRequestsUnavailable(dm, g.Requests, ActivationReasonNotRegistered); err != nil {
				if errors.Is(err, errActivationClaimConflict) {
					continue
				}
				return report, err
			}
			report.add(ActivationOutcome{
				ProjectID: g.ProjectID, Target: g.Target, RequestIDs: activationRequestIDs(g.Requests),
				State: ActivationStateUnavailable, Reason: ActivationReasonNotRegistered,
			})
			continue
		}
		if opts.SelectionResolver != nil {
			rm, rv, serr := opts.SelectionResolver(g.Target, g.SelectedModel, g.SelectedVariant)
			if serr != nil || (g.SelectedModel != "" && (rm != g.SelectedModel || rv != g.SelectedVariant)) {
				if err := markQueuedRequestsUnavailable(dm, g.Requests, ActivationReasonSelectionUnavailable); err != nil {
					if errors.Is(err, errActivationClaimConflict) {
						continue
					}
					return report, err
				}
				report.add(ActivationOutcome{
					ProjectID: g.ProjectID, Target: g.Target, RequestIDs: activationRequestIDs(g.Requests),
					State: ActivationStateUnavailable, Reason: ActivationReasonSelectionUnavailable,
				})
				continue
			}
			g.SelectedModel, g.SelectedVariant = rm, rv
		}
		address, reason, ok, err := resolveActivationAddress(dm, g.ProjectID, g.Target)
		if err != nil {
			return report, err
		}
		if !ok {
			if err := markQueuedRequestsUnavailable(dm, g.Requests, reason); err != nil {
				if errors.Is(err, errActivationClaimConflict) {
					continue
				}
				return report, err
			}
			report.add(ActivationOutcome{
				ProjectID: g.ProjectID, Target: g.Target, RequestIDs: activationRequestIDs(g.Requests),
				State: ActivationStateUnavailable, Reason: reason,
			})
			continue
		}
		if handled, err := processActivationGroup(ctx, dm, opts, g, address, &report); err != nil {
			return report, err
		} else if !handled {
			// Another concurrent handler claimed the queued rows; nothing
			// was written by this pass for this group.
			continue
		}
	}
	if err := persistActivationDispatchObservations(ctx, dm, report.Outcomes, opts.Now().UTC().Unix()); err != nil {
		return report, err
	}
	return report, nil
}

func activationQueuedGroupAgeSeconds(g activationQueuedGroup, now time.Time) int64 {
	var oldest int64
	for _, r := range g.Requests {
		if r.CreatedAt > 0 && (oldest == 0 || r.CreatedAt < oldest) {
			oldest = r.CreatedAt
		}
	}
	if oldest <= 0 || now.Unix() <= oldest {
		return 0
	}
	return now.Unix() - oldest
}

func activationRequestIDs(reqs []activationLedgerRequest) []string {
	out := make([]string, 0, len(reqs))
	for _, r := range reqs {
		out = append(out, r.ID)
	}
	return out
}

func activationAttemptIDs(atts []activationLedgerAttempt) []string {
	out := make([]string, 0, len(atts))
	for _, a := range atts {
		out = append(out, a.ID)
	}
	return out
}

// expireQueuedActivationRequests terminates all queued requests when the
// armed authority window has expired. It is scheduler-owned and fenced by
// exact state read-back; claimed/running rows are intentionally untouched so
// already-running sessions may finish and reconcile normally.
func expireQueuedActivationRequests(dm CoreDB) ([]activationLedgerRequest, error) {
	var out []activationLedgerRequest
	err := dm.WithTx(func(node DBNode) error {
		out = nil
		rows, err := node.QueryTracked(
			`SELECT id, project_id, target, requester, epoch, created_at
			   FROM activation_requests
			  WHERE state = 'queued'
			  ORDER BY created_at ASC, id ASC`)
		if err != nil {
			return err
		}
		for rows.Next() {
			var r activationLedgerRequest
			if err := rows.Scan(&r.ID, &r.ProjectID, &r.Target, &r.Requester, &r.Epoch, &r.CreatedAt); err != nil {
				rows.Close()
				return err
			}
			r.State = ActivationStateQueued
			out = append(out, r)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, r := range out {
			res, err := node.ExecTracked(
				`UPDATE activation_requests
				    SET state = 'unavailable', failure_class = 'prelaunch_unavailable',
				        failure_code = ?, failure_source = 'activation_scheduler',
				        timeout_status = ?, timeout_evidence = ?
				  WHERE id = ? AND project_id = ? AND epoch = ? AND state = 'queued'`,
				5, ActivationReasonExpired, ActivationTimeoutNotConfirmed,
				"activation_scheduler:"+ActivationReasonExpired,
				r.ID, r.ProjectID, r.Epoch,
			)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 {
				return errActivationClaimConflict
			}
			var state, code string
			if err := node.QueryRowTracked(
				`SELECT state, failure_code FROM activation_requests WHERE id = ?`, r.ID,
			).Scan(&state, &code); err != nil {
				return err
			}
			if state != ActivationStateUnavailable || code != ActivationReasonExpired {
				return fmt.Errorf("activation scheduler: expired read-back mismatch for %s", r.ID)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func loadQueuedActivationGroups(dm CoreDB, maxPerGroup int) ([]activationQueuedGroup, error) {
	rows, err := dm.QueryTracked(
		`SELECT id, project_id, target, requester, epoch, created_at,
		        requested_model, requested_variant, selected_model, selected_variant,
		        effective_model, effective_variant
		   FROM activation_requests
		  WHERE requester = 'omega' AND state = 'queued'
		  ORDER BY created_at ASC, id ASC`)
	if err != nil {
		return nil, fmt.Errorf("activation scheduler: load queued requests: %w", err)
	}
	defer rows.Close()
	byKey := map[string]*activationQueuedGroup{}
	var order []string
	for rows.Next() {
		var r activationLedgerRequest
		if err := rows.Scan(
			&r.ID, &r.ProjectID, &r.Target, &r.Requester, &r.Epoch, &r.CreatedAt,
			&r.RequestedModel, &r.RequestedVariant, &r.SelectedModel, &r.SelectedVariant,
			&r.EffectiveModel, &r.EffectiveVariant,
		); err != nil {
			return nil, fmt.Errorf("activation scheduler: scan queued request: %w", err)
		}
		r.State = ActivationStateQueued
		key := r.ProjectID + "\x00" + r.Target + "\x00" + r.SelectedModel + "\x00" + r.SelectedVariant
		g := byKey[key]
		if g == nil {
			g = &activationQueuedGroup{
				ProjectID: r.ProjectID, Target: r.Target,
				SelectedModel: r.SelectedModel, SelectedVariant: r.SelectedVariant,
			}
			byKey[key] = g
			order = append(order, key)
		}
		if len(g.Requests) < maxPerGroup {
			g.Requests = append(g.Requests, r)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("activation scheduler: queued requests: %w", err)
	}
	out := make([]activationQueuedGroup, 0, len(order))
	for _, key := range order {
		out = append(out, *byKey[key])
	}
	return out, nil
}

func resolveActivationAddress(dm CoreDB, projectID, target string) (string, string, bool, error) {
	orientation, err := ResolveAgentOrientation(dm, OrientationResolveParams{
		AgentID: target, AgentIDSet: true, ProjectID: projectID, ProjectIDSet: true,
	})
	if err != nil {
		return "", "", false, fmt.Errorf("activation scheduler: resolve orientation: %w", err)
	}
	if orientation == nil || !orientation.Success || !orientation.ProjectLive || orientation.Address == "" || orientation.AgentID != target {
		reason := ActivationReasonNotRegistered
		if orientation != nil {
			switch orientation.Status {
			case OrientationWithdrawnProject:
				reason = ActivationReasonWithdrawn
			case OrientationAmbiguousAgent, OrientationAmbiguousProject:
				reason = ActivationReasonAmbiguousOrientation
			}
		}
		return "", reason, false, nil
	}
	return orientation.Address, "", true, nil
}

func markQueuedRequestsUnavailable(dm CoreDB, reqs []activationLedgerRequest, reason string) error {
	if len(reqs) == 0 {
		return nil
	}
	diag := schedulerActivationDiagnostic("prelaunch_unavailable", reason)
	return dm.WithTx(func(node DBNode) error {
		for _, r := range reqs {
			res, err := node.ExecTracked(
				`UPDATE activation_requests
				    SET state = 'unavailable', failure_class = ?, failure_code = ?,
				        failure_source = ?, timeout_status = ?, timeout_evidence = ?
				  WHERE id = ? AND project_id = ? AND epoch = ? AND state = 'queued'`,
				5, diag.FailureClass, diag.FailureCode, diag.FailureSource, diag.TimeoutStatus, diag.TimeoutEvidence,
				r.ID, r.ProjectID, r.Epoch,
			)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 {
				return errActivationClaimConflict
			}
			var state string
			if err := node.QueryRowTracked(
				`SELECT state FROM activation_requests WHERE id = ?`, r.ID,
			).Scan(&state); err != nil {
				return err
			}
			if state != ActivationStateUnavailable {
				return fmt.Errorf("activation scheduler: unavailable read-back mismatch for %s", r.ID)
			}
		}
		return nil
	})
}

func occupancyAtAddress(dm CoreDB, projectID, address string) (*activationOccupancyLiveRow, error) {
	var o activationOccupancyLiveRow
	err := dm.QueryRowTracked(
		`SELECT id, project_id, target, address, owner, native_session_id, state, epoch
		   FROM activation_occupancy
		  WHERE project_id = ? AND address = ? AND state = 'occupied'
		  ORDER BY created_at ASC LIMIT 1`,
		projectID, address,
	).Scan(&o.ID, &o.ProjectID, &o.Target, &o.Address, &o.Owner, &o.NativeSessionID, &o.State, &o.Epoch)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("activation scheduler: live occupancy lookup: %w", err)
	}
	return &o, nil
}

func liveOccupancyForSession(dm CoreDB, projectID, owner, sessionID string) ([]activationOccupancyLiveRow, error) {
	rows, err := dm.QueryTracked(
		`SELECT id, project_id, target, address, owner, native_session_id, state, epoch
		   FROM activation_occupancy
		  WHERE project_id = ? AND owner = ? AND native_session_id = ? AND state = 'occupied'
		  ORDER BY created_at ASC`,
		projectID, owner, sessionID,
	)
	if err != nil {
		return nil, fmt.Errorf("activation scheduler: session occupancy lookup: %w", err)
	}
	defer rows.Close()
	var out []activationOccupancyLiveRow
	for rows.Next() {
		var o activationOccupancyLiveRow
		if err := rows.Scan(&o.ID, &o.ProjectID, &o.Target, &o.Address, &o.Owner, &o.NativeSessionID, &o.State, &o.Epoch); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func processActivationGroup(ctx context.Context, dm CoreDB, opts ActivationSchedulerOptions, g activationQueuedGroup, address string, report *ActivationRunReport) (bool, error) {
	// Boundary re-check: the window may have expired after a previous group
	// in this same pass. No claim may happen after expiry; queued rows become
	// terminally unavailable rather than replayable on a later re-arm.
	if opts.ExpiresAt > 0 && opts.Now().UTC().Unix() >= opts.ExpiresAt {
		if err := markQueuedRequestsUnavailable(dm, g.Requests, ActivationReasonExpired); err != nil {
			if errors.Is(err, errActivationClaimConflict) {
				return false, nil
			}
			return false, err
		}
		report.add(ActivationOutcome{
			ProjectID: g.ProjectID, Target: g.Target, RequestIDs: activationRequestIDs(g.Requests),
			State: ActivationStateUnavailable, Reason: ActivationReasonExpired,
		})
		return true, nil
	}
	if reason, blocker := opts.Workers.barrier(opts, g, address); reason != "" {
		report.add(ActivationOutcome{
			ProjectID: g.ProjectID, Target: g.Target, RequestIDs: activationRequestIDs(g.Requests),
			State: "deferred", Reason: reason, AgeSeconds: activationQueuedGroupAgeSeconds(g, opts.Now()),
			blockerSessionID: blocker,
		})
		return true, nil
	}
	// A live occupancy on the registered address must be authoritatively
	// reconciled before this target can be claimed. Active is a temporary
	// blocker (defer); unknown/unverifiable is fail-closed unavailable.
	occ, err := occupancyAtAddress(dm, g.ProjectID, address)
	if err != nil {
		return false, err
	}
	if occ != nil {
		_, rerr := ReconcileActivationOccupancy(dm, map[string]interface{}{
			"project_id": g.ProjectID,
			"receipt":    occ.ID,
			"reason":     "scheduler occupancy verification",
		}, opts.Probe)
		if rerr != nil {
			code := OccupancyErrorCode(rerr)
			switch code {
			case "occupancy_active":
				report.add(ActivationOutcome{
					ProjectID: g.ProjectID, Target: g.Target, RequestIDs: activationRequestIDs(g.Requests),
					State: "deferred", Reason: ActivationReasonOccupancyActive,
					AgeSeconds: activationQueuedGroupAgeSeconds(g, opts.Now()),
				})
				return true, nil
			case "occupancy_unknown", "occupancy_unverifiable", "occupancy_fenced":
				reason := code
				if code == "occupancy_unknown" && occ.Owner != opts.Owner {
					reason = ActivationReasonManualUnverifiable
				}
				if err := markQueuedRequestsUnavailable(dm, g.Requests, reason); err != nil {
					if errors.Is(err, errActivationClaimConflict) {
						return false, nil
					}
					return false, err
				}
				report.add(ActivationOutcome{
					ProjectID: g.ProjectID, Target: g.Target, RequestIDs: activationRequestIDs(g.Requests),
					State: ActivationStateUnavailable, Reason: reason,
				})
				return true, nil
			case "not_found":
				// Row disappeared between lookup and reconcile; re-check in
				// the claim transaction below.
			default:
				if code == "" {
					return false, rerr
				}
				if err := markQueuedRequestsUnavailable(dm, g.Requests, code); err != nil {
					if errors.Is(err, errActivationClaimConflict) {
						return false, nil
					}
					return false, err
				}
				report.add(ActivationOutcome{
					ProjectID: g.ProjectID, Target: g.Target, RequestIDs: activationRequestIDs(g.Requests),
					State: ActivationStateUnavailable, Reason: code,
				})
				return true, nil
			}
		}
	}

	now := opts.Now()
	nowUnix := now.Unix()
	// Reconcile probe state may release stale occupancy; the claim
	// transaction re-checks occupancy under the write lock.
	claimed, handled, reason, blocker, err := claimActivationGroupTx(ctx, dm, opts, g, address, nowUnix)
	if errors.Is(err, errActivationWindowExpired) {
		if merr := markQueuedRequestsUnavailable(dm, g.Requests, ActivationReasonExpired); merr != nil {
			if errors.Is(merr, errActivationClaimConflict) {
				return false, nil
			}
			return false, merr
		}
		report.add(ActivationOutcome{
			ProjectID: g.ProjectID, Target: g.Target, RequestIDs: activationRequestIDs(g.Requests),
			State: ActivationStateUnavailable, Reason: ActivationReasonExpired,
		})
		return true, nil
	}
	if err != nil {
		return false, err
	}
	if !handled {
		return false, nil
	}
	if claimed == nil {
		out := ActivationOutcome{
			ProjectID: g.ProjectID, Target: g.Target, RequestIDs: activationRequestIDs(g.Requests),
			State: "deferred", Reason: reason,
			AgeSeconds: activationQueuedGroupAgeSeconds(g, opts.Now()),
		}
		if blocker != nil {
			out.blockerSessionID = blocker.NativeSessionID
			out.blockerReceipt = blocker.OccupancyReceipt
		}
		report.add(out)
		return true, nil
	}
	report.Claimed++

	// Register occupancy before launch. Registration is idempotent on the
	// exact session key; any typed refusal is a definite pre-launch failure.
	occOut, regErr := RegisterActivationOccupancy(dm, map[string]interface{}{
		"project_id":        claimed.ProjectID,
		"target":            claimed.Target,
		"owner":             claimed.Owner,
		"native_session_id": claimed.NativeSessionID,
		"idempotency_key":   "activation:" + claimed.NativeSessionID,
	})
	if regErr != nil {
		code := OccupancyErrorCode(regErr)
		if code == "" {
			return true, fmt.Errorf("activation scheduler: register occupancy: %w", regErr)
		}
		stateReason := code
		switch code {
		case "occupancy_unverifiable":
			stateReason = ActivationReasonNotRegistered
		case "occupancy_busy":
			stateReason = ActivationReasonOccupancyUnknown
		}
		claimed.Diagnostic = schedulerActivationDiagnostic("prelaunch_failure", stateReason)
		if err := activationFinalizeGroup(dm, claimed, ActivationStateUnavailable, ActivationAttemptStateFailed, false, stateReason, now); err != nil {
			return true, err
		}
		report.add(ActivationOutcome{
			ProjectID: claimed.ProjectID, Target: claimed.Target,
			RequestIDs: activationRequestIDs(claimed.Requests), AttemptIDs: activationAttemptIDs(claimed.Attempts),
			NativeSessionID: claimed.NativeSessionID, State: ActivationStateUnavailable, Reason: stateReason,
		})
		return true, nil
	}
	claimed.OccupancyID, _ = occOut["receipt"].(string)
	claimed.OccupancyEpoch, _ = occOut["epoch"].(int64)

	// Write the running state BEFORE invoking the launcher. A crash after
	// this point is reconciled as a launched/ambiguous attempt.
	if err := activationMarkRunning(dm, claimed, now); err != nil {
		// Pre-launch failure: release the occupancy we just acquired in
		// the same terminal transaction where possible.
		claimed.Diagnostic = schedulerActivationDiagnostic("prelaunch_failure", ActivationReasonFenced)
		if ferr := activationFinalizeGroup(dm, claimed, ActivationStateFailed, ActivationAttemptStateFailed, true, ActivationReasonFenced, now); ferr != nil {
			return true, ferr
		}
		report.add(ActivationOutcome{
			ProjectID: claimed.ProjectID, Target: claimed.Target,
			RequestIDs: activationRequestIDs(claimed.Requests), AttemptIDs: activationAttemptIDs(claimed.Attempts),
			NativeSessionID: claimed.NativeSessionID, State: ActivationStateFailed, Reason: ActivationReasonFenced,
		})
		return true, nil
	}
	if err := ctx.Err(); err != nil {
		claimed.Diagnostic = schedulerActivationDiagnostic("launch_not_started", ActivationReasonCancelledBeforeLaunch)
		if ferr := activationFinalizeGroup(dm, claimed, ActivationStateFailed, ActivationAttemptStateFailed, true, ActivationReasonCancelledBeforeLaunch, now); ferr != nil {
			return true, ferr
		}
		report.add(ActivationOutcome{
			ProjectID: claimed.ProjectID, Target: claimed.Target,
			RequestIDs: activationRequestIDs(claimed.Requests), AttemptIDs: activationAttemptIDs(claimed.Attempts),
			NativeSessionID: claimed.NativeSessionID, State: ActivationStateFailed, Reason: ActivationReasonCancelledBeforeLaunch,
		})
		return true, nil
	}

	launchReq := ActivationLaunchRequest{
		ProjectID:       claimed.ProjectID,
		Target:          claimed.Target,
		Address:         claimed.Address,
		Owner:           claimed.Owner,
		NativeSessionID: claimed.NativeSessionID,
		RequestIDs:      activationRequestIDs(claimed.Requests),
		OccupancyID:     claimed.OccupancyID,
		OccupancyEpoch:  claimed.OccupancyEpoch,
		SelectedModel:   claimed.SelectedModel,
		SelectedVariant: claimed.SelectedVariant,
	}
	if opts.Workers != nil && opts.MaxInflight > 1 {
		opts.Workers.start(ctx, dm, opts, claimed, launchReq, now)
		report.Launched++
		report.add(ActivationOutcome{ProjectID: g.ProjectID, Target: g.Target, RequestIDs: launchReq.RequestIDs, NativeSessionID: launchReq.NativeSessionID, State: ActivationStateRunning, Reason: "dispatched"})
		return true, nil
	}
	return finishActivation(ctx, dm, opts, claimed, launchReq, report, now)
}

func finishActivation(ctx context.Context, dm CoreDB, opts ActivationSchedulerOptions, claimed *activationClaimedGroup, launchReq ActivationLaunchRequest, report *ActivationRunReport, now time.Time) (bool, error) {
	// Last-moment dispatch fence (including asynchronous worker start): if
	// the durable window expired after claim and before the launcher was
	// invoked, release the exact-owner occupancy and mark the unstarted
	// request/attempt unavailable without invoking the launcher. The
	// production launcher repeats this check immediately before spawn.
	if opts.ExpiresAt > 0 && opts.Now().UTC().Unix() >= opts.ExpiresAt {
		claimed.Diagnostic = schedulerActivationDiagnostic("prelaunch_unavailable", ActivationReasonExpired)
		if err := activationFinalizeGroup(dm, claimed, ActivationStateUnavailable, ActivationAttemptStateFailed, true, ActivationReasonExpired, opts.Now()); err != nil {
			return true, err
		}
		report.add(ActivationOutcome{
			ProjectID: claimed.ProjectID, Target: claimed.Target,
			RequestIDs: activationRequestIDs(claimed.Requests), AttemptIDs: activationAttemptIDs(claimed.Attempts),
			NativeSessionID: claimed.NativeSessionID, State: ActivationStateUnavailable, Reason: ActivationReasonExpired,
		})
		return true, nil
	}
	result, launchErr := safeLaunchActivation(ctx, opts.Launcher, launchReq)
	report.Launched++
	if launchErr != nil {
		diag := normalizeActivationDiagnostic(result.Diagnostic)
		if errors.Is(launchErr, ErrActivationLaunchNotStarted) {
			if diag.FailureClass == "" {
				diag = fallbackLaunchErrorDiagnostic(true)
			}
			claimed.Diagnostic = diag
			// The launcher refused before spawning anything. This is a
			// definitive pre-launch failure: fail the request/attempt and
			// release the exact-owner occupancy, with no retry loop.
			if err := activationFinalizeGroup(dm, claimed, ActivationStateFailed, ActivationAttemptStateFailed, true, ActivationReasonLaunchFailed, now); err != nil {
				return true, err
			}
			report.add(ActivationOutcome{
				ProjectID: claimed.ProjectID, Target: claimed.Target,
				RequestIDs: activationRequestIDs(claimed.Requests), AttemptIDs: activationAttemptIDs(claimed.Attempts),
				NativeSessionID: claimed.NativeSessionID, State: ActivationStateFailed, Reason: ActivationReasonLaunchFailed,
			})
			return true, nil
		}
		if diag.FailureClass == "" {
			diag = fallbackLaunchErrorDiagnostic(false)
		}
		claimed.Diagnostic = diag
		// The launcher may have started a process/session before failing.
		// Ambiguous attempt: hard barrier, no auto retry/reuse, occupancy
		// remains occupied to block blind relaunch until operator action.
		if err := activationFinalizeGroup(dm, claimed, ActivationStateStale, ActivationAttemptStateStale, false, ActivationReasonLaunchAmbiguous, now); err != nil {
			return true, err
		}
		report.add(ActivationOutcome{
			ProjectID: claimed.ProjectID, Target: claimed.Target,
			RequestIDs: activationRequestIDs(claimed.Requests), AttemptIDs: activationAttemptIDs(claimed.Attempts),
			NativeSessionID: claimed.NativeSessionID, State: ActivationStateStale, Reason: ActivationReasonLaunchAmbiguous,
		})
		return true, nil
	}
	claimed.EffectiveModel = result.EffectiveModel
	claimed.EffectiveVariant = result.EffectiveVariant
	claimed.Diagnostic = normalizeActivationDiagnostic(result.Diagnostic)
	switch result.State {
	case ActivationLaunchSucceeded:
		if err := activationFinalizeGroup(dm, claimed, ActivationStateSucceeded, ActivationAttemptStateSucceeded, true, "activation succeeded", now); err != nil {
			return true, err
		}
		report.add(ActivationOutcome{
			ProjectID: claimed.ProjectID, Target: claimed.Target,
			RequestIDs: activationRequestIDs(claimed.Requests), AttemptIDs: activationAttemptIDs(claimed.Attempts),
			NativeSessionID: claimed.NativeSessionID, State: ActivationStateSucceeded, Reason: "launched",
		})
	case ActivationLaunchFailed:
		if claimed.Diagnostic.FailureClass == "" {
			claimed.Diagnostic = normalizeActivationDiagnostic(ActivationLaunchDiagnostic{
				FailureClass: "runtime_reported_failure", FailureCode: "failed",
				FailureSource: "opencode_session_state", TimeoutStatus: ActivationTimeoutNotConfirmed,
				TimeoutEvidence: "opencode_session_state:failed",
			})
		}
		if err := activationFinalizeGroup(dm, claimed, ActivationStateFailed, ActivationAttemptStateFailed, true, ActivationReasonLaunchFailed, now); err != nil {
			return true, err
		}
		report.add(ActivationOutcome{
			ProjectID: claimed.ProjectID, Target: claimed.Target,
			RequestIDs: activationRequestIDs(claimed.Requests), AttemptIDs: activationAttemptIDs(claimed.Attempts),
			NativeSessionID: claimed.NativeSessionID, State: ActivationStateFailed, Reason: ActivationReasonLaunchFailed,
		})
	case ActivationLaunchRunning:
		if err := activationRecordEffective(dm, claimed); err != nil {
			return true, err
		}
		report.add(ActivationOutcome{
			ProjectID: claimed.ProjectID, Target: claimed.Target,
			RequestIDs: activationRequestIDs(claimed.Requests), AttemptIDs: activationAttemptIDs(claimed.Attempts),
			NativeSessionID: claimed.NativeSessionID, State: ActivationStateRunning, Reason: "launched",
		})
	default:
		if claimed.Diagnostic.FailureClass == "" {
			claimed.Diagnostic = fallbackLaunchErrorDiagnostic(false)
		}
		if err := activationFinalizeGroup(dm, claimed, ActivationStateStale, ActivationAttemptStateStale, false, ActivationReasonLaunchAmbiguous, now); err != nil {
			return true, err
		}
		report.add(ActivationOutcome{
			ProjectID: claimed.ProjectID, Target: claimed.Target,
			RequestIDs: activationRequestIDs(claimed.Requests), AttemptIDs: activationAttemptIDs(claimed.Attempts),
			NativeSessionID: claimed.NativeSessionID, State: ActivationStateStale, Reason: ActivationReasonLaunchAmbiguous,
		})
	}
	return true, nil
}

func safeLaunchActivation(ctx context.Context, launcher ActivationLauncher, req ActivationLaunchRequest) (res ActivationLaunchResult, err error) {
	defer func() {
		if r := recover(); r != nil {
			res = ActivationLaunchResult{}
			err = fmt.Errorf("activation launcher panicked")
		}
	}()
	return launcher.LaunchActivation(ctx, req)
}

func claimActivationGroupTx(ctx context.Context, dm CoreDB, opts ActivationSchedulerOptions, g activationQueuedGroup, address string, nowUnix int64) (*activationClaimedGroup, bool, string, *activationUntrackedObstacle, error) {
	var claimed *activationClaimedGroup
	var deferredReason string
	var deferredBlocker *activationUntrackedObstacle
	err := dm.WithTx(func(node DBNode) error {
		claimed = nil
		deferredReason = ""
		deferredBlocker = nil
		// Re-check expiry inside the claim transaction using the current
		// clock so a race at the boundary cannot admit a new dispatch.
		if opts.ExpiresAt > 0 && opts.Now().UTC().Unix() >= opts.ExpiresAt {
			return errActivationWindowExpired
		}
		// Re-read queued requests in the write transaction. Coalescing is
		// bounded by MaxQueue and by the exact selected model/variant pair
		// so one launch never silently applies one request's selection to a
		// different request. Legacy empty-selection rows are eligible for
		// the resolved default group.
		rows, err := node.QueryTracked(
			`SELECT id, project_id, target, requester, epoch, created_at,
			        requested_model, requested_variant, selected_model, selected_variant,
			        effective_model, effective_variant
			   FROM activation_requests
			  WHERE requester = 'omega' AND project_id = ? AND target = ? AND state = 'queued'
			    AND ((selected_model = ? AND selected_variant = ?)
			         OR (selected_model = '' AND selected_variant = '' AND ? <> ''))
			  ORDER BY created_at ASC, id ASC LIMIT ?`,
			g.ProjectID, g.Target, g.SelectedModel, g.SelectedVariant, g.SelectedModel, opts.MaxQueue,
		)
		if err != nil {
			return err
		}
		var reqs []activationLedgerRequest
		for rows.Next() {
			var r activationLedgerRequest
			if err := rows.Scan(
				&r.ID, &r.ProjectID, &r.Target, &r.Requester, &r.Epoch, &r.CreatedAt,
				&r.RequestedModel, &r.RequestedVariant, &r.SelectedModel, &r.SelectedVariant,
				&r.EffectiveModel, &r.EffectiveVariant,
			); err != nil {
				rows.Close()
				return err
			}
			r.State = ActivationStateQueued
			reqs = append(reqs, r)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if len(reqs) == 0 {
			return errActivationClaimConflict
		}

		if !opts.UnlimitedLaunches && opts.MaxTotalLaunches > 0 {
			var totalRequests, totalLaunches int64
			if err := node.QueryRowTracked(
				`SELECT COUNT(*) FROM activation_requests`,
			).Scan(&totalRequests); err != nil {
				return err
			}
			if err := node.QueryRowTracked(
				`SELECT COUNT(DISTINCT native_session_id) FROM activation_attempts WHERE owner = ?`,
				opts.Owner,
			).Scan(&totalLaunches); err != nil {
				return err
			}
			reqUsed := totalRequests - opts.BudgetBaseRequests
			if reqUsed < 0 {
				reqUsed = 0
			}
			launchUsed := totalLaunches - opts.BudgetBaseLaunches
			if launchUsed < 0 {
				launchUsed = 0
			}
			// Admission accepts at most MaxTotalLaunches requests (reqUsed is
			// allowed to equal the cap at claim time). Launches are separately
			// bounded: once the number of scheduler launches reaches the cap,
			// no further claim is admitted. reqUsed > cap indicates a bypass
			// of admission and fails closed.
			if launchUsed >= opts.MaxTotalLaunches || reqUsed > opts.MaxTotalLaunches {
				deferredReason = ActivationReasonBudgetExhausted
				return errActivationClaimConflict
			}
		}

		var activeTarget int
		if err := node.QueryRowTracked(
			`SELECT COUNT(*) FROM activation_requests
			  WHERE project_id = ? AND target = ? AND state IN ('claimed','running')`,
			g.ProjectID, g.Target,
		).Scan(&activeTarget); err != nil {
			return err
		}
		if activeTarget > 0 {
			deferredReason = ActivationReasonTargetInflight
			return errActivationClaimConflict
		}

		var activeSessions int
		if err := node.QueryRowTracked(
			`SELECT COUNT(DISTINCT a.native_session_id)
			   FROM activation_attempts a
			   JOIN activation_requests r ON r.id = a.request_id
			  WHERE r.state IN ('claimed','running') AND a.state IN ('claimed','running')`,
		).Scan(&activeSessions); err != nil {
			return err
		}
		// Recovered sessions may belong to a different workspace snapshot.
		// Do not overlap them until ordinary reconciliation resolves ownership.
		if opts.Workers != nil && opts.MaxInflight > 1 {
			obstacle, err := opts.Workers.untracked(node, opts.Owner)
			if err != nil {
				return err
			}
			if obstacle != nil {
				deferredReason = ActivationReasonOccupancyUnknown
				deferredBlocker = obstacle
				return errActivationClaimConflict
			}
		}
		if activeSessions >= opts.MaxInflight {
			deferredReason = ActivationReasonInflightCap
			return errActivationClaimConflict
		}

		if opts.MinLaunchInterval > 0 {
			var last int64
			if err := node.QueryRowTracked(
				`SELECT COALESCE(MAX(created_at), 0) FROM activation_attempts WHERE owner = ?`,
				opts.Owner,
			).Scan(&last); err != nil {
				return err
			}
			intervalSec := int64((opts.MinLaunchInterval + time.Second - 1) / time.Second)
			if intervalSec < 1 {
				intervalSec = 1
			}
			if last > 0 && nowUnix-last < intervalSec {
				deferredReason = ActivationReasonMinInterval
				return errActivationClaimConflict
			}
		}

		var liveOcc int
		if err := node.QueryRowTracked(
			`SELECT COUNT(*) FROM activation_occupancy
			  WHERE project_id = ? AND address = ? AND state = 'occupied'`,
			g.ProjectID, address,
		).Scan(&liveOcc); err != nil {
			return err
		}
		if liveOcc > 0 {
			deferredReason = ActivationReasonOccupancyActive
			return errActivationClaimConflict
		}

		for _, r := range reqs {
			var attempts int
			if err := node.QueryRowTracked(
				`SELECT COUNT(*) FROM activation_attempts WHERE request_id = ?`, r.ID,
			).Scan(&attempts); err != nil {
				return err
			}
			if attempts >= 1 {
				deferredReason = ActivationReasonRetryLimit
				return errActivationClaimConflict
			}
		}

		sessionID, err := mintActivationSessionID()
		if err != nil {
			return err
		}
		at := make([]activationLedgerAttempt, 0, len(reqs))
		for _, r := range reqs {
			attID, err := mintActivationAttemptID()
			if err != nil {
				return err
			}
			if _, err := node.ExecTracked(
				`INSERT INTO activation_attempts
				 (id, request_id, attempt, claim_epoch, owner, native_session_id, state, created_at,
				  selected_model, selected_variant)
				 VALUES (?, ?, 1, ?, ?, ?, 'claimed', ?, ?, ?)`,
				5, attID, r.ID, r.Epoch, opts.Owner, sessionID, nowUnix,
				g.SelectedModel, g.SelectedVariant,
			); err != nil {
				return err
			}
			res, err := node.ExecTracked(
				`UPDATE activation_requests SET state = 'claimed', selected_model = ?, selected_variant = ?
				  WHERE id = ? AND project_id = ? AND epoch = ? AND state = 'queued'`,
				5, g.SelectedModel, g.SelectedVariant, r.ID, r.ProjectID, r.Epoch,
			)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 {
				return errActivationClaimConflict
			}
			// Write-path read-back assertions for both rows.
			var reqState, reqSelectedModel, reqSelectedVariant, attState, attSession string
			var attEpoch int64
			if err := node.QueryRowTracked(
				`SELECT state, selected_model, selected_variant FROM activation_requests WHERE id = ? AND epoch = ?`,
				r.ID, r.Epoch,
			).Scan(&reqState, &reqSelectedModel, &reqSelectedVariant); err != nil {
				return err
			}
			if reqState != ActivationStateClaimed || reqSelectedModel != g.SelectedModel || reqSelectedVariant != g.SelectedVariant {
				return fmt.Errorf("activation scheduler: request read-back mismatch %s=%s/%s/%s", r.ID, reqState, reqSelectedModel, reqSelectedVariant)
			}
			if err := node.QueryRowTracked(
				`SELECT state, native_session_id, claim_epoch, selected_model, selected_variant FROM activation_attempts WHERE id = ?`,
				attID,
			).Scan(&attState, &attSession, &attEpoch, &reqSelectedModel, &reqSelectedVariant); err != nil {
				return err
			}
			if attState != ActivationAttemptStateClaimed || attSession != sessionID || attEpoch != r.Epoch ||
				reqSelectedModel != g.SelectedModel || reqSelectedVariant != g.SelectedVariant {
				return fmt.Errorf("activation scheduler: attempt read-back mismatch for %s", attID)
			}
			at = append(at, activationLedgerAttempt{
				ID: attID, RequestID: r.ID, Attempt: 1, ClaimEpoch: r.Epoch,
				Owner: opts.Owner, NativeSessionID: sessionID, State: ActivationAttemptStateClaimed, CreatedAt: nowUnix,
				SelectedModel: g.SelectedModel, SelectedVariant: g.SelectedVariant,
			})
		}
		claimed = &activationClaimedGroup{
			ProjectID: g.ProjectID, Target: g.Target, Address: address,
			Owner: opts.Owner, NativeSessionID: sessionID, Requests: reqs, Attempts: at,
			SelectedModel: g.SelectedModel, SelectedVariant: g.SelectedVariant,
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, errActivationClaimConflict) {
			if deferredReason != "" {
				return nil, true, deferredReason, deferredBlocker, nil
			}
			return nil, false, "", nil, nil
		}
		return nil, false, "", nil, err
	}
	return claimed, true, "", nil, nil
}

func activationMarkRunning(dm CoreDB, g *activationClaimedGroup, now time.Time) error {
	return dm.WithTx(func(node DBNode) error {
		for _, r := range g.Requests {
			res, err := node.ExecTracked(
				`UPDATE activation_requests SET state = 'running'
				  WHERE id = ? AND project_id = ? AND epoch = ? AND state = 'claimed'`,
				5, r.ID, r.ProjectID, r.Epoch,
			)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 {
				return errActivationClaimConflict
			}
		}
		for _, a := range g.Attempts {
			res, err := node.ExecTracked(
				`UPDATE activation_attempts SET state = 'running'
				  WHERE id = ? AND request_id = ? AND claim_epoch = ? AND state = 'claimed'`,
				5, a.ID, a.RequestID, a.ClaimEpoch,
			)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 {
				return errActivationClaimConflict
			}
		}
		for _, r := range g.Requests {
			var state string
			if err := node.QueryRowTracked(`SELECT state FROM activation_requests WHERE id = ?`, r.ID).Scan(&state); err != nil {
				return err
			}
			if state != ActivationStateRunning {
				return fmt.Errorf("activation scheduler: running read-back %s=%s", r.ID, state)
			}
		}
		for _, a := range g.Attempts {
			var state string
			if err := node.QueryRowTracked(`SELECT state FROM activation_attempts WHERE id = ?`, a.ID).Scan(&state); err != nil {
				return err
			}
			if state != ActivationAttemptStateRunning {
				return fmt.Errorf("activation scheduler: attempt running read-back %s=%s", a.ID, state)
			}
		}
		return nil
	})
}

func activationFinalizeGroup(dm CoreDB, g *activationClaimedGroup, reqState, attState string, release bool, reason string, now time.Time) error {
	diag := normalizeActivationDiagnostic(g.Diagnostic)
	return dm.WithTx(func(node DBNode) error {
		for _, r := range g.Requests {
			res, err := node.ExecTracked(
				`UPDATE activation_requests
				    SET state = ?, failure_class = ?, failure_code = ?, failure_source = ?,
				        timeout_status = ?, timeout_evidence = ?
				  WHERE id = ? AND project_id = ? AND epoch = ?
				    AND state IN ('queued','claimed','running')`,
				5, reqState, diag.FailureClass, diag.FailureCode, diag.FailureSource,
				diag.TimeoutStatus, diag.TimeoutEvidence, r.ID, r.ProjectID, r.Epoch,
			)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 {
				var current string
				if qerr := node.QueryRowTracked(
					`SELECT state FROM activation_requests WHERE id = ? AND project_id = ? AND epoch = ?`,
					r.ID, r.ProjectID, r.Epoch,
				).Scan(&current); qerr != nil {
					return fmt.Errorf("activation scheduler: fenced request write refused for %s", r.ID)
				}
				if current != reqState {
					return fmt.Errorf("activation scheduler: fenced request write refused for %s (state %s)", r.ID, current)
				}
			}
		}
		for _, a := range g.Attempts {
			res, err := node.ExecTracked(
				`UPDATE activation_attempts
				    SET state = ?, failure_class = ?, failure_code = ?, failure_source = ?,
				        timeout_status = ?, timeout_evidence = ?
				  WHERE id = ? AND request_id = ? AND claim_epoch = ?
				    AND state IN ('claimed','running')`,
				5, attState, diag.FailureClass, diag.FailureCode, diag.FailureSource,
				diag.TimeoutStatus, diag.TimeoutEvidence, a.ID, a.RequestID, a.ClaimEpoch,
			)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n != 1 {
				var current string
				if qerr := node.QueryRowTracked(
					`SELECT state FROM activation_attempts WHERE id = ? AND request_id = ? AND claim_epoch = ?`,
					a.ID, a.RequestID, a.ClaimEpoch,
				).Scan(&current); qerr != nil {
					return fmt.Errorf("activation scheduler: fenced attempt write refused for %s", a.ID)
				}
				if current != attState {
					return fmt.Errorf("activation scheduler: fenced attempt write refused for %s (state %s)", a.ID, current)
				}
			}
		}
		if g.EffectiveModel != "" || g.EffectiveVariant != "" {
			for _, r := range g.Requests {
				if _, err := node.ExecTracked(
					`UPDATE activation_requests SET effective_model = ?, effective_variant = ?
					  WHERE id = ? AND project_id = ? AND epoch = ?`,
					5, g.EffectiveModel, g.EffectiveVariant, r.ID, r.ProjectID, r.Epoch,
				); err != nil {
					return err
				}
			}
			for _, a := range g.Attempts {
				if _, err := node.ExecTracked(
					`UPDATE activation_attempts SET effective_model = ?, effective_variant = ?
					  WHERE id = ? AND request_id = ? AND claim_epoch = ?`,
					5, g.EffectiveModel, g.EffectiveVariant, a.ID, a.RequestID, a.ClaimEpoch,
				); err != nil {
					return err
				}
			}
		}
		if release && g.OccupancyID != "" {
			res, err := node.ExecTracked(
				`UPDATE activation_occupancy
				    SET state = 'released', released_at = ?, reason = ?
				  WHERE id = ? AND project_id = ? AND state = 'occupied'
				    AND epoch = ? AND owner = ? AND native_session_id = ?`,
				5, now.Unix(), truncateActivationReason(reason), g.OccupancyID, g.ProjectID,
				g.OccupancyEpoch, g.Owner, g.NativeSessionID,
			)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n == 1 {
				var state string
				if err := node.QueryRowTracked(
					`SELECT state FROM activation_occupancy WHERE id = ?`, g.OccupancyID,
				).Scan(&state); err != nil {
					return err
				}
				if state != "released" {
					return fmt.Errorf("activation scheduler: occupancy release read-back %s=%s", g.OccupancyID, state)
				}
			} else {
				var state string
				err := node.QueryRowTracked(
					`SELECT state FROM activation_occupancy WHERE id = ? AND project_id = ?`,
					g.OccupancyID, g.ProjectID,
				).Scan(&state)
				if err == sql.ErrNoRows || state == "released" || state == "stale_released" {
					// Idempotent/race: already released is not an error.
				} else if err != nil {
					return err
				} else {
					return fmt.Errorf("activation scheduler: occupancy release refused (%s)", state)
				}
			}
		}
		for _, r := range g.Requests {
			var state, fclass, fcode, fsrc, tstatus, tevidence string
			if err := node.QueryRowTracked(`SELECT state, failure_class, failure_code, failure_source, timeout_status, timeout_evidence FROM activation_requests WHERE id = ?`, r.ID).Scan(&state, &fclass, &fcode, &fsrc, &tstatus, &tevidence); err != nil {
				return err
			}
			if state != reqState {
				return fmt.Errorf("activation scheduler: request finalize read-back %s=%s", r.ID, state)
			}
			if fclass != diag.FailureClass || fcode != diag.FailureCode || fsrc != diag.FailureSource || tstatus != diag.TimeoutStatus || tevidence != diag.TimeoutEvidence {
				return fmt.Errorf("activation scheduler: request diagnostic read-back mismatch for %s", r.ID)
			}
		}
		for _, a := range g.Attempts {
			var state, fclass, fcode, fsrc, tstatus, tevidence string
			if err := node.QueryRowTracked(`SELECT state, failure_class, failure_code, failure_source, timeout_status, timeout_evidence FROM activation_attempts WHERE id = ?`, a.ID).Scan(&state, &fclass, &fcode, &fsrc, &tstatus, &tevidence); err != nil {
				return err
			}
			if state != attState {
				return fmt.Errorf("activation scheduler: attempt finalize read-back %s=%s", a.ID, state)
			}
			if fclass != diag.FailureClass || fcode != diag.FailureCode || fsrc != diag.FailureSource || tstatus != diag.TimeoutStatus || tevidence != diag.TimeoutEvidence {
				return fmt.Errorf("activation scheduler: attempt diagnostic read-back mismatch for %s", a.ID)
			}
			if g.EffectiveModel != "" || g.EffectiveVariant != "" {
				var em, ev string
				if err := node.QueryRowTracked(
					`SELECT effective_model, effective_variant FROM activation_attempts WHERE id = ?`, a.ID,
				).Scan(&em, &ev); err != nil {
					return err
				}
				if em != g.EffectiveModel || ev != g.EffectiveVariant {
					return fmt.Errorf("activation scheduler: attempt effective read-back mismatch for %s", a.ID)
				}
			}
		}
		return nil
	})
}

// activationRecordEffective persists the launcher's verified effective
// model/variant readback for a still-running attempt without changing state.
func activationRecordEffective(dm CoreDB, g *activationClaimedGroup) error {
	if g.EffectiveModel == "" && g.EffectiveVariant == "" {
		return nil
	}
	return dm.WithTx(func(node DBNode) error {
		for _, r := range g.Requests {
			if _, err := node.ExecTracked(
				`UPDATE activation_requests SET effective_model = ?, effective_variant = ?
				  WHERE id = ? AND project_id = ? AND epoch = ?`,
				5, g.EffectiveModel, g.EffectiveVariant, r.ID, r.ProjectID, r.Epoch,
			); err != nil {
				return err
			}
			var em, ev string
			if err := node.QueryRowTracked(
				`SELECT effective_model, effective_variant FROM activation_requests WHERE id = ?`, r.ID,
			).Scan(&em, &ev); err != nil {
				return err
			}
			if em != g.EffectiveModel || ev != g.EffectiveVariant {
				return fmt.Errorf("activation scheduler: running request effective read-back mismatch for %s", r.ID)
			}
		}
		for _, a := range g.Attempts {
			if _, err := node.ExecTracked(
				`UPDATE activation_attempts SET effective_model = ?, effective_variant = ?
				  WHERE id = ? AND request_id = ? AND claim_epoch = ?`,
				5, g.EffectiveModel, g.EffectiveVariant, a.ID, a.RequestID, a.ClaimEpoch,
			); err != nil {
				return err
			}
			var em, ev string
			if err := node.QueryRowTracked(
				`SELECT effective_model, effective_variant FROM activation_attempts WHERE id = ?`, a.ID,
			).Scan(&em, &ev); err != nil {
				return err
			}
			if em != g.EffectiveModel || ev != g.EffectiveVariant {
				return fmt.Errorf("activation scheduler: running attempt effective read-back mismatch for %s", a.ID)
			}
		}
		return nil
	})
}

func truncateActivationReason(reason string) string {
	if len([]byte(reason)) <= 128 {
		return reason
	}
	return string([]byte(reason)[:128])
}

func mintActivationSessionID() (string, error) {
	var b [10]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("activation scheduler: mint session id: %w", err)
	}
	return "ses_mpm" + hex.EncodeToString(b[:]), nil
}

func mintActivationAttemptID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("activation scheduler: mint attempt id: %w", err)
	}
	return "att-" + hex.EncodeToString(b[:]), nil
}

type activationInFlightRow struct {
	Req activationLedgerRequest
	Att activationLedgerAttempt
}

// reconcileActivationInFlight reconciles non-terminal requests/attempts by
// the durable (request_id, attempt, native_session_id, claim_epoch) tuple
// and authoritative runtime evidence. It never launches or retries.
func reconcileActivationInFlight(ctx context.Context, dm CoreDB, opts ActivationSchedulerOptions, report *ActivationRunReport) error {
	rows, err := dm.QueryTracked(
		`SELECT r.id, r.project_id, r.target, r.requester, r.state, r.epoch, r.created_at,
		        a.id, a.attempt, a.claim_epoch, a.owner, a.native_session_id, a.state, a.created_at
		   FROM activation_requests r
		   JOIN activation_attempts a ON a.request_id = r.id
		  WHERE r.requester = 'omega'
		    AND r.state IN ('claimed','running')
		    AND a.state IN ('claimed','running')
		  ORDER BY a.owner ASC, a.native_session_id ASC, r.project_id ASC, r.created_at ASC, r.id ASC`)
	if err != nil {
		return fmt.Errorf("activation scheduler: load in-flight attempts: %w", err)
	}
	defer rows.Close()
	var all []activationInFlightRow
	for rows.Next() {
		var x activationInFlightRow
		if err := rows.Scan(
			&x.Req.ID, &x.Req.ProjectID, &x.Req.Target, &x.Req.Requester, &x.Req.State, &x.Req.Epoch, &x.Req.CreatedAt,
			&x.Att.ID, &x.Att.Attempt, &x.Att.ClaimEpoch, &x.Att.Owner, &x.Att.NativeSessionID, &x.Att.State, &x.Att.CreatedAt,
		); err != nil {
			return fmt.Errorf("activation scheduler: scan in-flight attempt: %w", err)
		}
		x.Att.RequestID = x.Req.ID
		all = append(all, x)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("activation scheduler: in-flight rows: %w", err)
	}
	type groupKey struct{ owner, session, project string }
	groups := map[groupKey][]activationInFlightRow{}
	var order []groupKey
	for _, x := range all {
		k := groupKey{x.Att.Owner, x.Att.NativeSessionID, x.Req.ProjectID}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], x)
	}
	sort.SliceStable(order, func(i, j int) bool {
		if order[i].owner != order[j].owner {
			return order[i].owner < order[j].owner
		}
		if order[i].session != order[j].session {
			return order[i].session < order[j].session
		}
		return order[i].project < order[j].project
	})
	for _, k := range order {
		if err := ctx.Err(); err != nil {
			return nil
		}
		if opts.Workers.local(k.session) {
			continue
		}
		if err := reconcileActivationGroupRows(dm, opts, groups[k], report); err != nil {
			return err
		}
	}
	return nil
}

func reconcileActivationGroupRows(dm CoreDB, opts ActivationSchedulerOptions, rows []activationInFlightRow, report *ActivationRunReport) error {
	if len(rows) == 0 {
		return nil
	}
	first := rows[0]
	owner := first.Att.Owner
	session := first.Att.NativeSessionID
	project := first.Req.ProjectID
	target := first.Req.Target
	reqIDs := make([]string, 0, len(rows))
	attIDs := make([]string, 0, len(rows))
	allRequested := make([]activationLedgerRequest, 0, len(rows))
	allAttempts := make([]activationLedgerAttempt, 0, len(rows))
	hasRunning := false
	for _, x := range rows {
		reqIDs = append(reqIDs, x.Req.ID)
		attIDs = append(attIDs, x.Att.ID)
		allRequested = append(allRequested, x.Req)
		allAttempts = append(allAttempts, x.Att)
		if x.Att.State == ActivationAttemptStateRunning {
			hasRunning = true
		}
	}
	base := ActivationOutcome{
		ProjectID: project, Target: target, RequestIDs: reqIDs, AttemptIDs: attIDs,
		NativeSessionID: session,
	}
	// Foreign owner rows are not ours to mutate; leave them as a barrier.
	if owner != opts.Owner {
		base.State = ActivationStateStale
		base.Reason = ActivationReasonFenced
		report.add(base)
		return nil
	}
	// Epoch fence: a mismatched attempt is a hard barrier. Do not write
	// through the mismatched epoch; leave the rows and occupancy intact.
	for _, x := range rows {
		if x.Att.ClaimEpoch != x.Req.Epoch {
			base.State = ActivationStateStale
			base.Reason = ActivationReasonFenced
			report.add(base)
			return nil
		}
	}

	live, err := liveOccupancyForSession(dm, project, owner, session)
	if err != nil {
		return err
	}
	if len(live) > 1 {
		// Ambiguous occupancy ownership: fail closed as a hard barrier.
		diagGroup := &activationClaimedGroup{
			ProjectID: project, Target: target, Owner: owner, NativeSessionID: session,
			Requests: allRequested, Attempts: allAttempts,
			Diagnostic: schedulerActivationDiagnostic("fenced", ActivationReasonFenced),
		}
		if err := activationFinalizeGroup(dm, diagGroup, ActivationStateStale, ActivationAttemptStateStale, false, ActivationReasonFenced, opts.Now()); err != nil {
			return err
		}
		base.State = ActivationStateStale
		base.Reason = ActivationReasonFenced
		report.add(base)
		report.Reconciled++
		return nil
	}
	var occ *activationOccupancyLiveRow
	if len(live) == 1 {
		o := live[0]
		occ = &o
	}
	group := &activationClaimedGroup{
		ProjectID: project, Target: target, Owner: owner, NativeSessionID: session,
		Requests: allRequested, Attempts: allAttempts,
	}
	if occ != nil {
		group.OccupancyID = occ.ID
		group.OccupancyEpoch = occ.Epoch
		group.Address = occ.Address
	}

	if !hasRunning {
		// The launcher had not been invoked yet (state is written BEFORE
		// the launcher). This is an unambiguous pre-launch recovery: fail
		// the request/attempt and release any occupancy acquired before the
		// crash. No retry/relaunch is attempted.
		group.Diagnostic = schedulerActivationDiagnostic("prelaunch_recovery", ActivationReasonPreLaunchRecovery)
		if err := activationFinalizeGroup(dm, group, ActivationStateFailed, ActivationAttemptStateFailed, occ != nil, ActivationReasonPreLaunchRecovery, opts.Now()); err != nil {
			return err
		}
		base.State = ActivationStateFailed
		base.Reason = ActivationReasonPreLaunchRecovery
		report.add(base)
		report.Reconciled++
		return nil
	}

	evidence := OccupancySessionUnknown
	if opts.Probe == nil {
		evidence = OccupancySessionUnknown
	} else {
		st, perr := opts.Probe(project, owner, session)
		if perr != nil {
			evidence = OccupancySessionUnknown
		} else {
			evidence = st
		}
	}
	switch evidence {
	case OccupancySessionActive:
		// Still active (or an open busy epoch after crash/shutdown): keep
		// the request/attempt/occupancy intact and retry reconciliation on
		// a later tick. No release, no relaunch.
		base.State = ActivationStateRunning
		base.Reason = ActivationReasonOccupancyActive
		report.add(base)
		report.Reconciled++
		return nil
	case OccupancySessionUnknown, "":
		// Unknown/error is a hard barrier: preserve state and occupancy,
		// report the barrier, and try again on a later tick only through
		// authoritative evidence.
		base.State = ActivationStateRunning
		base.Reason = ActivationReasonOccupancyUnknown
		report.add(base)
		report.Reconciled++
		return nil
	case OccupancySessionAbsent:
		// A running launch whose exact session is absent is an AMBIGUOUS
		// attempt: the request/attempt become terminal stale and are never
		// retried. The exact-owner occupancy is then released through the
		// authoritative-evidence contract (a second probe still fail-closes
		// on active/unknown evidence), so an absent orphan can no longer
		// latch the global untracked barrier forever.
		group.Diagnostic = schedulerActivationDiagnostic("launch_ambiguous", ActivationReasonAmbiguousAttempt)
		if err := activationFinalizeGroup(dm, group, ActivationStateStale, ActivationAttemptStateStale, false, ActivationReasonAmbiguousAttempt, opts.Now()); err != nil {
			return err
		}
		if occ != nil {
			if _, rerr := ReconcileActivationOccupancy(dm, map[string]interface{}{
				"project_id": project,
				"receipt":    occ.ID,
				"reason":     "ambiguous absent session occupancy release",
			}, opts.Probe); rerr != nil {
				switch OccupancyErrorCode(rerr) {
				case "occupancy_active", "occupancy_unknown", "occupancy_unverifiable", "occupancy_fenced", "not_found":
					// Evidence changed or cannot be re-established: stay
					// fail-closed and keep occupancy occupied.
				default:
					return rerr
				}
			}
		}
		base.State = ActivationStateStale
		base.Reason = ActivationReasonAmbiguousAttempt
		report.add(base)
		report.Reconciled++
		return nil
	case OccupancySessionEnded:
		// The exact session reached a closed terminal transition. Activation
		// outcome succeeded; release the exact-owner occupancy in the same
		// fenced transaction.
		group.Diagnostic = ActivationLaunchDiagnostic{}
		if err := activationFinalizeGroup(dm, group, ActivationStateSucceeded, ActivationAttemptStateSucceeded, occ != nil, ActivationReasonSessionEnded, opts.Now()); err != nil {
			return err
		}
		base.State = ActivationStateSucceeded
		base.Reason = ActivationReasonSessionEnded
		report.add(base)
		report.Reconciled++
		return nil
	default:
		base.State = ActivationStateRunning
		base.Reason = ActivationReasonOccupancyUnknown
		report.add(base)
		report.Reconciled++
		return nil
	}
}
