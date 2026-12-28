// handlers_activation.go — RCN-003B3 S1 activation ledger surface, extended
// by issue #317 with approved model/variant selection provenance and bounded
// remote status readback.
//
// A message is correspondence, not authority. This tool creates a durable,
// assignment-independent activation request only after transactionally
// proving the message is Omega-sent in the fixed project, addressed to the
// orientation-resolved target and still pending. It owns no assignment,
// lease, scheduler claim, runtime launch, remote enablement or generic
// gateway passthrough; issue #317 adds only approved model/variant
// provenance and bounded pilot/request status readback.
package tools

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	mpminternal "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/activationlaunch"
)

const activationRequester = "omega"

var (
	activationRequestIDPattern = regexp.MustCompile(`^req-[0-9a-f]{16}$`)
	activationAttemptIDPattern = regexp.MustCompile(`^att-[0-9a-f]{16}$`)
	activationProjectPattern   = regexp.MustCompile(`^cpj-[0-9a-f]{16}$`)
	activationMessagePattern   = regexp.MustCompile(`^msg-[0-9a-f]{16}$`)
)

var (
	errActivationIdempotencyConflict  = errors.New("idempotency_conflict")
	errActivationBudgetExhausted      = errors.New("budget_exhausted")
	errActivationExpired              = errors.New("expired")
	errActivationQueueFull            = errors.New("queue_full")
	errActivationPolicyUnavailable    = errors.New("selection_unavailable")
	errActivationTargetNotAllowed     = errors.New("target_not_allowed")
	errActivationSelectionUnavailable = errors.New("unsupported_selection")
)

type activationRowQuerier interface {
	QueryRowTracked(query string, args ...interface{}) *sql.Row
}

func activationID(prefix string) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("activation: mint id: %w", err)
	}
	return prefix + hex.EncodeToString(b[:]), nil
}

func activationRefusal(status, detail string) (interface{}, error) {
	return map[string]interface{}{"success": false, "reason": status, "status": status, "detail": detail}, nil
}

func activationBoundedText(params map[string]interface{}, key string, max int) (string, error) {
	v, _ := params[key].(string)
	if len([]byte(v)) < 1 || len([]byte(v)) > max || strings.TrimSpace(v) == "" {
		return "", fmt.Errorf("%s must be 1..%d bytes", key, max)
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return "", fmt.Errorf("%s contains control characters", key)
		}
	}
	return v, nil
}

// activationOptionalText accepts an omitted or nil optional string field.
// A present non-string/empty/control-bearing value is refused rather than
// silently coerced or defaulted.
func activationOptionalText(params map[string]interface{}, key string, max int) (string, bool, error) {
	raw, present := params[key]
	if !present || raw == nil {
		return "", false, nil
	}
	v, ok := raw.(string)
	if !ok {
		return "", true, fmt.Errorf("%s must be a string", key)
	}
	if len([]byte(v)) < 1 || len([]byte(v)) > max || strings.TrimSpace(v) == "" {
		return "", true, fmt.Errorf("%s must be 1..%d bytes", key, max)
	}
	for _, r := range v {
		if r < 0x20 || r == 0x7f {
			return "", true, fmt.Errorf("%s contains control characters", key)
		}
	}
	return v, true, nil
}

// activationEpoch allocates a durable, monotonically increasing epoch inside
// the caller's transaction. It is the immutable fence source (P1).
func activationEpoch(node mpminternal.DBNode) (int64, error) {
	var epoch int64
	err := node.QueryRowTracked(
		`UPDATE activation_epochs SET next_epoch = next_epoch + 1
		  WHERE scope = 'activation' RETURNING next_epoch - 1`,
	).Scan(&epoch)
	if err != nil {
		return 0, fmt.Errorf("activation: allocate epoch: %w", err)
	}
	return epoch, nil
}

func handleMpmActivation(dm mpminternal.CoreDB, _ mpminternal.ActiveContext, payload map[string]interface{}) (interface{}, error) {
	params, err := extractParamsOrFail("mpm_activation", payload)
	if err != nil {
		return nil, err
	}
	action, _ := payload["action"].(string)
	switch action {
	case "request":
		return activationRequest(dm, params)
	case "status":
		return activationStatus(dm, params)
	case "occupancy_register":
		return activationOccupancyCall(dm, params, mpminternal.RegisterActivationOccupancy)
	case "occupancy_release":
		return activationOccupancyCall(dm, params, mpminternal.ReleaseActivationOccupancy)
	case "occupancy_reconcile":
		// The probe reads the runtime's exact session.get report for the
		// recorded native session id and its persisted busy/idle transition
		// state. Unreachable/malformed/incomplete evidence remains a hard
		// barrier (occupancy_unknown); only exact absence or a verified
		// closed-ended session may release stale occupancy.
		return activationOccupancyCall(dm, params, func(d mpminternal.CoreDB, p map[string]interface{}) (map[string]interface{}, error) {
			return mpminternal.ReconcileActivationOccupancy(d, p, mpminternal.DefaultOccupancySessionProbe())
		})
	case "occupancy_status":
		return activationOccupancyCall(dm, params, mpminternal.ActivationOccupancyStatus)
	default:
		return nil, fmt.Errorf("unknown action %q for mpm_activation. Valid actions include request, status, occupancy_register, occupancy_release, occupancy_reconcile, occupancy_status", action)
	}
}

// activationOccupancyCall converts a typed core refusal into the same
// typed shape used by the rest of mpm_activation. Unexpected errors remain
// errors; a refusal is a successful tool response with success=false.
func activationOccupancyCall(dm mpminternal.CoreDB, params map[string]interface{}, fn func(mpminternal.CoreDB, map[string]interface{}) (map[string]interface{}, error)) (interface{}, error) {
	out, err := fn(dm, params)
	if err == nil {
		return out, nil
	}
	var oe *mpminternal.OccupancyError
	if errors.As(err, &oe) {
		return map[string]interface{}{
			"success": false, "status": oe.Code, "reason": oe.Code, "detail": oe.Detail,
		}, nil
	}
	return nil, err
}

type activationStoredSelection struct {
	ID               string
	Epoch            int64
	State            string
	RequestedModel   string
	RequestedVariant string
	SelectedModel    string
	SelectedVariant  string
	EffectiveModel   string
	EffectiveVariant string
	Duplicate        bool
}

// existingActivationReceipt returns the durable receipt bound to a retry key.
// found=true means a matching binding (including the exact requested model
// and variant values); conflict=true means the same key was used for a
// different message/target/reason/selection. Eligibility is deliberately not
// re-checked here: the first accepted request is the authoritative decision.
func existingActivationReceipt(q activationRowQuerier, projectID, key, target, messageID, reason, reqModel, reqVariant string) (*activationStoredSelection, bool, error) {
	var s activationStoredSelection
	var storedTarget, storedMessage, storedReason string
	err := q.QueryRowTracked(
		`SELECT id, target, message_id, reason, epoch, state,
		        requested_model, requested_variant, selected_model, selected_variant,
		        effective_model, effective_variant
		   FROM activation_requests
		  WHERE project_id = ? AND requester = ? AND idempotency_key = ?`,
		projectID, activationRequester, key,
	).Scan(&s.ID, &storedTarget, &storedMessage, &storedReason, &s.Epoch, &s.State,
		&s.RequestedModel, &s.RequestedVariant, &s.SelectedModel, &s.SelectedVariant,
		&s.EffectiveModel, &s.EffectiveVariant)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if storedTarget != target || storedMessage != messageID || storedReason != reason ||
		s.RequestedModel != reqModel || s.RequestedVariant != reqVariant {
		return nil, true, nil
	}
	return &s, true, nil
}

// activationBudgetExhaustedNode computes the armed pilot budget inside a
// write transaction so concurrent admissions cannot overshoot the explicit
// lifetime admitted/launched budget. Unarmed direct-tool fixtures (budget 0)
// remain allowed to queue, but the scheduler refuses to claim without an
// explicit armed budget.
func activationBudgetExhaustedNode(node mpminternal.DBNode, settings activationlaunch.PilotSettings) (bool, error) {
	if settings.UnlimitedLaunches || settings.MaxTotalLaunches <= 0 {
		return false, nil
	}
	var totalRequests, totalLaunches int64
	if err := node.QueryRowTracked(`SELECT COUNT(*) FROM activation_requests`).Scan(&totalRequests); err != nil {
		return false, fmt.Errorf("activation budget: count requests: %w", err)
	}
	if err := node.QueryRowTracked(
		`SELECT COUNT(DISTINCT native_session_id) FROM activation_attempts WHERE owner = ?`,
		mpminternal.ActivationSchedulerOwner,
	).Scan(&totalLaunches); err != nil {
		return false, fmt.Errorf("activation budget: count launches: %w", err)
	}
	reqUsed := totalRequests - settings.BudgetBaseRequests
	if reqUsed < 0 {
		reqUsed = 0
	}
	launchUsed := totalLaunches - settings.BudgetBaseLaunches
	if launchUsed < 0 {
		launchUsed = 0
	}
	used := reqUsed
	if launchUsed > used {
		used = launchUsed
	}
	return used >= settings.MaxTotalLaunches, nil
}

func activationRequest(dm mpminternal.CoreDB, params map[string]interface{}) (interface{}, error) {
	projectID, _ := params["project_id"].(string)
	target, _ := params["target"].(string)
	messageID, _ := params["message_id"].(string)
	if !activationProjectPattern.MatchString(projectID) || !activationMessagePattern.MatchString(messageID) {
		return activationRefusal("invalid_input", "project_id and message_id must be exact durable identifiers")
	}
	t, err := activationBoundedText(params, "target", 64)
	if err != nil {
		return activationRefusal("invalid_input", err.Error())
	}
	target = t
	if strings.EqualFold(target, "omega") {
		return activationRefusal("invalid_input", "omega is the reserved coordinator identity and cannot be activated as a worker target")
	}
	if !activationlaunch.ValidTargetLabel(target) {
		return activationRefusal("invalid_input", "target must be a bounded registered agent label")
	}
	reason, err := activationBoundedText(params, "reason", 128)
	if err != nil {
		return activationRefusal("invalid_input", err.Error())
	}
	key, err := activationBoundedText(params, "idempotency_key", 128)
	if err != nil {
		return activationRefusal("invalid_input", err.Error())
	}
	reqModel, modelPresent, err := activationOptionalText(params, "model", activationlaunch.MaxModelBytes)
	if err != nil {
		return activationRefusal("invalid_input", err.Error())
	}
	reqVariant, variantPresent, err := activationOptionalText(params, "variant", activationlaunch.MaxVariantBytes)
	if err != nil {
		return activationRefusal("invalid_input", err.Error())
	}
	if modelPresent != variantPresent {
		return activationRefusal("unsupported_selection", "model and variant must be supplied together; omit both to use the operator default")
	}
	if modelPresent && (!activationlaunch.ValidModelRef(reqModel) || !activationlaunch.ValidVariant(reqVariant)) {
		return activationRefusal("invalid_input", "model or variant has invalid syntax")
	}

	// A retry is bound to the first accepted request. Look up the durable
	// receipt BEFORE re-validating eligibility or current policy: a later
	// read, orientation or policy change must not turn an idempotent retry
	// into a false refusal.
	stored, found, err := existingActivationReceipt(dm, projectID, key, target, messageID, reason, reqModel, reqVariant)
	if err != nil {
		return nil, fmt.Errorf("activation retry lookup: %w", err)
	}
	if found && stored == nil {
		return activationRefusal("idempotency_conflict", "retry key is bound to a different request")
	}
	if stored != nil {
		return map[string]interface{}{
			"success": true, "receipt": stored.ID, "message_id": messageID,
			"target": target, "project_id": projectID, "epoch": stored.Epoch,
			"state": stored.State, "duplicate": true,
			"requested_model": stored.RequestedModel, "requested_variant": stored.RequestedVariant,
			"selected_model": stored.SelectedModel, "selected_variant": stored.SelectedVariant,
			"effective_model": stored.EffectiveModel, "effective_variant": stored.EffectiveVariant,
		}, nil
	}

	// Policy/settings are resolved authoritatively inside the write
	// transaction below, so a concurrent local re-arm cannot leave this
	// request committing under a superseded approved policy or budget.

	// Resolve the exact recipient through the canonical orientation resolver
	// before the transaction. It is read-only configuration, never caller input.
	orientation, err := mpminternal.ResolveAgentOrientation(dm, mpminternal.OrientationResolveParams{
		AgentID: target, AgentIDSet: true, ProjectID: projectID, ProjectIDSet: true,
	})
	if err != nil || orientation == nil || !orientation.Success || !orientation.ProjectLive || orientation.Address == "" || orientation.AgentID != target {
		return activationRefusal("unavailable", "target is not an operator-registered live address in the fixed project")
	}
	resolvedAddress := orientation.Address

	var receiptID string
	var duplicate bool
	var epoch int64
	outState := "queued"
	outRequestedModel, outRequestedVariant := reqModel, reqVariant
	outSelectedModel, outSelectedVariant := "", ""
	outEffectiveModel, outEffectiveVariant := "", ""
	err = dm.WithTx(func(node mpminternal.DBNode) error {
		// Transactional provenance: exact id, fixed project, Omega sender,
		// resolved exact recipient and pending eligibility.
		var sender, recipient string
		var readAt, ackAt sql.NullInt64
		err := node.QueryRowTracked(
			`SELECT sender, recipient, read_at, acknowledged_at
			   FROM pigeonhole_messages WHERE id = ? AND project_id = ?`,
			messageID, projectID,
		).Scan(&sender, &recipient, &readAt, &ackAt)
		if err == sql.ErrNoRows {
			return fmt.Errorf("provenance_not_found")
		}
		if err != nil {
			return fmt.Errorf("provenance read: %w", err)
		}
		if sender != activationRequester || recipient != resolvedAddress {
			return fmt.Errorf("provenance_mismatch")
		}
		if readAt.Valid || ackAt.Valid {
			return fmt.Errorf("message_not_pending")
		}

		// Authoritative idempotency lookup inside the write transaction: a
		// retry is bound to the first accepted request even if a concurrent
		// request just consumed the final budget slot.
		if stored, found, lerr := existingActivationReceipt(node, projectID, key, target, messageID, reason, reqModel, reqVariant); lerr != nil {
			return fmt.Errorf("retry lookup: %w", lerr)
		} else if found && stored == nil {
			return errActivationIdempotencyConflict
		} else if stored != nil {
			receiptID, epoch, duplicate = stored.ID, stored.Epoch, true
			outState = stored.State
			outRequestedModel, outRequestedVariant = stored.RequestedModel, stored.RequestedVariant
			outSelectedModel, outSelectedVariant = stored.SelectedModel, stored.SelectedVariant
			outEffectiveModel, outEffectiveVariant = stored.EffectiveModel, stored.EffectiveVariant
			return nil
		}

		// Re-read the operator-approved policy and pilot settings through
		// this transaction, then bind the exact selection. A concurrent
		// re-arm commits either before this snapshot (so its new policy/
		// settings are used) or forces WithTx to restart on snapshot
		// contention; a superseded request policy never commits.
		policy, _, perr := activationlaunch.ResolvePolicyForRemoteNode(node, "")
		if perr != nil {
			return errActivationPolicyUnavailable
		}
		selected, serr := policy.ResolveSelection(target, reqModel, reqVariant)
		if serr != nil {
			if strings.Contains(serr.Error(), "not in the operator approved target list") {
				return errActivationTargetNotAllowed
			}
			return errActivationSelectionUnavailable
		}
		settings, serr := activationlaunch.LoadPilotSettingsNode(node)
		if serr != nil {
			return fmt.Errorf("activation settings: %w", serr)
		}
		// Expiry is checked inside the admission transaction using the
		// durable absolute UTC expiry, before any epoch or request row is
		// written. Retries of an existing receipt returned above remain
		// bound to their original decision.
		if activationlaunch.IsActivationExpired(settings, time.Now().UTC().Unix()) {
			return errActivationExpired
		}
		// Atomic explicit budget and queue admission bounds. Refusals roll
		// back this transaction without writing a request row or epoch.
		exhausted, berr := activationBudgetExhaustedNode(node, settings)
		if berr != nil {
			return berr
		}
		if exhausted {
			return errActivationBudgetExhausted
		}
		if settings.MaxQueue > 0 {
			var queued int
			if err := node.QueryRowTracked(
				`SELECT COUNT(*) FROM activation_requests
				  WHERE project_id = ? AND requester = ? AND target = ? AND state = 'queued'`,
				projectID, activationRequester, target,
			).Scan(&queued); err != nil {
				return fmt.Errorf("activation queue check: %w", err)
			}
			if queued >= settings.MaxQueue {
				return errActivationQueueFull
			}
		}

		epoch, err = activationEpoch(node)
		if err != nil {
			return err
		}
		receiptID, err = activationID("req-")
		if err != nil {
			return err
		}
		res, err := node.ExecTracked(
			`INSERT INTO activation_requests
			 (id, project_id, requester, target, message_id, reason, idempotency_key, state, epoch, created_at,
			  requested_model, requested_variant, selected_model, selected_variant)
			 VALUES (?, ?, ?, ?, ?, ?, ?, 'queued', ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(project_id, requester, idempotency_key) DO NOTHING`,
			5, receiptID, projectID, activationRequester, target, messageID, reason, key, epoch, time.Now().Unix(),
			reqModel, reqVariant, selected.Model, selected.Variant,
		)
		if err != nil {
			return fmt.Errorf("insert request: %w", err)
		}
		outSelectedModel, outSelectedVariant = selected.Model, selected.Variant
		inserted, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if inserted == 0 {
			// Same retry key: load the durable receipt and refuse a conflicting
			// binding (including selection). Eligibility changes after the
			// first request do not invalidate the existing receipt.
			stored, found, lerr := existingActivationReceipt(node, projectID, key, target, messageID, reason, reqModel, reqVariant)
			if lerr != nil {
				return fmt.Errorf("retry lookup: %w", lerr)
			}
			if !found || stored == nil {
				return errActivationIdempotencyConflict
			}
			receiptID, epoch, duplicate = stored.ID, stored.Epoch, true
			outState = stored.State
			outRequestedModel, outRequestedVariant = stored.RequestedModel, stored.RequestedVariant
			outSelectedModel, outSelectedVariant = stored.SelectedModel, stored.SelectedVariant
			outEffectiveModel, outEffectiveVariant = stored.EffectiveModel, stored.EffectiveVariant
		}
		return nil
	})
	if err != nil {
		switch {
		case errors.Is(err, errActivationPolicyUnavailable):
			return activationRefusal("selection_unavailable", "operator-approved activation policy is unavailable or invalid; no request written")
		case errors.Is(err, errActivationTargetNotAllowed):
			return activationRefusal("target_not_allowed", "target is not in the operator approved activation targets; no request written")
		case errors.Is(err, errActivationSelectionUnavailable):
			return activationRefusal("unsupported_selection", "model/variant combination is not approved for this target; no request written")
		case errors.Is(err, errActivationBudgetExhausted):
			return activationRefusal("budget_exhausted", "the armed activation pilot lifetime budget is exhausted; no request written")
		case errors.Is(err, errActivationExpired):
			return activationRefusal("expired", "the armed activation authority window has expired; no request written")
		case errors.Is(err, errActivationQueueFull):
			return activationRefusal("queue_full", "the activation queue for this target is at its operator-configured limit; no request written")
		case errors.Is(err, errActivationIdempotencyConflict) || strings.Contains(err.Error(), "idempotency_conflict"):
			return activationRefusal("idempotency_conflict", "retry key is bound to a different request")
		case strings.Contains(err.Error(), "provenance_not_found"):
			return activationRefusal("message_not_found", "request refused; no activation row written")
		case strings.Contains(err.Error(), "provenance_mismatch"):
			return activationRefusal("message_binding_mismatch", "request refused; no activation row written")
		case strings.Contains(err.Error(), "message_not_pending"):
			return activationRefusal("message_not_pending", "request refused; no activation row written")
		default:
			return activationRefusal("activation_failed", "request refused; no activation row written")
		}
	}
	return map[string]interface{}{
		"success": true, "receipt": receiptID, "message_id": messageID,
		"target": target, "project_id": projectID, "epoch": epoch,
		"state": outState, "duplicate": duplicate,
		"requested_model": outRequestedModel, "requested_variant": outRequestedVariant,
		"selected_model": outSelectedModel, "selected_variant": outSelectedVariant,
		"effective_model": outEffectiveModel, "effective_variant": outEffectiveVariant,
	}, nil
}

func activationQueuedBarriers(dm mpminternal.CoreDB, projectID, target, selectedModel, selectedVariant string, settings activationlaunch.PilotSettings, policy activationlaunch.ApprovedPolicy, policyValid bool) []string {
	barriers := make([]string, 0, 4)
	if !settings.Enabled {
		barriers = append(barriers, "disabled")
	}
	if activationlaunch.IsActivationExpired(settings, time.Now().UTC().Unix()) {
		barriers = append(barriers, "expired")
	}
	if !policyValid {
		barriers = append(barriers, "policy_unavailable")
	} else if _, ok := policy.Targets[target]; !ok {
		barriers = append(barriers, "target_not_allowed")
	} else if selectedModel == "" && selectedVariant == "" {
		// Legacy pre-selection rows resolve the current target default at
		// claim. Mirror that here; report unavailable only when no valid
		// current default exists.
		def, err := policy.ResolveSelection(target, "", "")
		if err != nil || !activationlaunch.ValidModelRef(def.Model) || !activationlaunch.ValidVariant(def.Variant) {
			barriers = append(barriers, "selection_unavailable")
		}
	} else if selectedModel == "" || selectedVariant == "" {
		barriers = append(barriers, "selection_unavailable")
	} else if _, err := policy.RevalidateSelection(target, selectedModel, selectedVariant); err != nil {
		barriers = append(barriers, "selection_unavailable")
	}
	if settings.UnlimitedLaunches {
		// Explicit time-bound policy: no cumulative count ceiling within
		// the finite window. Admission/dispatch expiry remains the bound.
	} else if settings.MaxTotalLaunches <= 0 {
		barriers = append(barriers, "budget_unset")
	} else if budget, err := activationlaunch.ReadPilotBudget(dm, settings); err == nil {
		// Mirror the scheduler claim fence (claimActivationGroupTx): an
		// already-admitted request is dispatch-blocked by the lifetime budget
		// only once scheduler launches reach the cap, or admitted requests
		// exceed the cap (failing closed on an admission bypass). Saturation
		// at admitted == cap is reported by activationAdmissionBarriers and
		// must not falsely block the last permitted queued launch.
		if budget.LaunchesPerformed >= settings.MaxTotalLaunches || budget.RequestsAdmitted > settings.MaxTotalLaunches {
			barriers = append(barriers, "budget_exhausted")
		}
	}
	orientation, err := mpminternal.ResolveAgentOrientation(dm, mpminternal.OrientationResolveParams{
		AgentID: target, AgentIDSet: true, ProjectID: projectID, ProjectIDSet: true,
	})
	if err != nil || orientation == nil || !orientation.Success || !orientation.ProjectLive || orientation.Address == "" || orientation.AgentID != target {
		barriers = append(barriers, "not_registered")
	} else {
		var liveOcc int
		if err := dm.QueryRowTracked(
			`SELECT COUNT(*) FROM activation_occupancy WHERE project_id = ? AND address = ? AND state = 'occupied'`,
			projectID, orientation.Address,
		).Scan(&liveOcc); err == nil && liveOcc > 0 {
			barriers = append(barriers, "occupancy_active")
		}
	}
	var activeTarget int
	if err := dm.QueryRowTracked(
		`SELECT COUNT(*) FROM activation_requests
		  WHERE project_id = ? AND target = ? AND state IN ('claimed','running')`,
		projectID, target,
	).Scan(&activeTarget); err == nil && activeTarget > 0 {
		barriers = append(barriers, "target_inflight")
	}
	var activeSessions int
	if err := dm.QueryRowTracked(
		`SELECT COUNT(DISTINCT a.native_session_id)
		   FROM activation_attempts a
		   JOIN activation_requests r ON r.id = a.request_id
		  WHERE r.state IN ('claimed','running') AND a.state IN ('claimed','running')`,
	).Scan(&activeSessions); err == nil && activeSessions >= settings.MaxInflight {
		barriers = append(barriers, "inflight_cap")
	}
	if settings.MinIntervalSeconds > 0 {
		var last int64
		if err := dm.QueryRowTracked(
			`SELECT COALESCE(MAX(created_at), 0) FROM activation_attempts WHERE owner = ?`,
			mpminternal.ActivationSchedulerOwner,
		).Scan(&last); err == nil && last > 0 && time.Now().Unix()-last < int64(settings.MinIntervalSeconds) {
			barriers = append(barriers, "min_interval")
		}
	}
	var queued int
	if err := dm.QueryRowTracked(
		`SELECT COUNT(*) FROM activation_requests
		  WHERE project_id = ? AND requester = ? AND target = ? AND state = 'queued'`,
		projectID, activationRequester, target,
	).Scan(&queued); err == nil && settings.MaxQueue > 0 && queued > settings.MaxQueue {
		barriers = append(barriers, "queue_limit")
	}
	return barriers
}

// activationAdmissionBarriers reports reasons a NEW request for this target
// would be refused at admission right now. Queue saturation is an admission
// barrier at queued >= max_queue; it is deliberately separate from the
// dispatch barriers of an already-queued request (which can still be claimed
// when exactly at the admission cap).
func activationAdmissionBarriers(dm mpminternal.CoreDB, projectID, target string, settings activationlaunch.PilotSettings, policy activationlaunch.ApprovedPolicy, policyValid bool) []string {
	barriers := make([]string, 0, 3)
	if activationlaunch.IsActivationExpired(settings, time.Now().UTC().Unix()) {
		barriers = append(barriers, "expired")
	}
	if !policyValid {
		barriers = append(barriers, "policy_unavailable")
	} else if _, ok := policy.Targets[target]; !ok {
		barriers = append(barriers, "target_not_allowed")
	}
	if !settings.UnlimitedLaunches && settings.MaxTotalLaunches > 0 {
		if budget, err := activationlaunch.ReadPilotBudget(dm, settings); err == nil && budget.Exhausted {
			barriers = append(barriers, "budget_exhausted")
		}
	}
	orientation, err := mpminternal.ResolveAgentOrientation(dm, mpminternal.OrientationResolveParams{
		AgentID: target, AgentIDSet: true, ProjectID: projectID, ProjectIDSet: true,
	})
	if err != nil || orientation == nil || !orientation.Success || !orientation.ProjectLive || orientation.Address == "" || orientation.AgentID != target {
		barriers = append(barriers, "not_registered")
	}
	if settings.MaxQueue > 0 {
		var queued int
		if err := dm.QueryRowTracked(
			`SELECT COUNT(*) FROM activation_requests
			  WHERE project_id = ? AND requester = ? AND target = ? AND state = 'queued'`,
			projectID, activationRequester, target,
		).Scan(&queued); err == nil && queued >= settings.MaxQueue {
			barriers = append(barriers, "queue_limit")
		}
	}
	return barriers
}

func activationFirstBarrier(barriers []string) string {
	if len(barriers) == 0 {
		return ""
	}
	return barriers[0]
}

func activationStatus(dm mpminternal.CoreDB, params map[string]interface{}) (interface{}, error) {
	receipt := ""
	receiptPresent := false
	if raw, present := params["receipt"]; present && raw != nil {
		s, ok := raw.(string)
		if !ok {
			return activationRefusal("invalid_input", "receipt must be a string")
		}
		if s != "" {
			receipt, receiptPresent = s, true
		} else {
			receiptPresent = true
		}
	}
	if receiptPresent && receipt != "" && !activationRequestIDPattern.MatchString(receipt) {
		return activationRefusal("invalid_input", "receipt must be a req- identifier")
	}
	projectFilter := ""
	if raw, present := params["project_id"]; present && raw != nil {
		s, ok := raw.(string)
		if !ok {
			return activationRefusal("invalid_input", "project_id must be a string")
		}
		if s != "" {
			if !activationProjectPattern.MatchString(s) {
				return activationRefusal("invalid_input", "project_id must be an exact cpj- identifier")
			}
			projectFilter = s
		}
	}

	settings, settingsErr := activationlaunch.LoadPilotSettingsChecked(dm)
	if settingsErr != nil {
		return activationRefusal("settings_unavailable", "armed activation settings are malformed or ambiguous")
	}
	nowUnix := time.Now().UTC().Unix()
	expired := activationlaunch.IsActivationExpired(settings, nowUnix)
	policy, source, policyErr := activationlaunch.ResolvePolicyForRemote(dm, "")
	policyValid := policyErr == nil && policy.Validate() == nil
	pilotOut := map[string]interface{}{
		"enabled":                settings.Enabled,
		"effective_enabled":      settings.Enabled && !expired && policyValid,
		"expired":                expired,
		"expires_at":             settings.ExpiresAt,
		"expires_at_rfc3339":     activationExpiresAtRFC3339(settings.ExpiresAt),
		"time_remaining_seconds": activationlaunch.ActivationTimeRemainingSeconds(settings, nowUnix),
		"unlimited_launches":     settings.UnlimitedLaunches,
		"policy_source":          source,
		"policy_valid":           policyValid,
		"max_inflight":           settings.MaxInflight,
		"min_interval_seconds":   settings.MinIntervalSeconds,
		"max_queue":              settings.MaxQueue,
		"max_total_launches":     settings.MaxTotalLaunches,
		"armed_at":               settings.ArmedAt,
	}
	if budget, berr := activationlaunch.ReadPilotBudget(dm, settings); berr == nil {
		pilotOut["budget"] = budget
	} else {
		return nil, berr
	}
	var approved interface{} = map[string]interface{}{}
	if policyValid {
		approved = policy.Targets
	}
	if receipt == "" {
		return map[string]interface{}{
			"success":          true,
			"scope":            "pilot",
			"pilot":            pilotOut,
			"approved_choices": approved,
			"policy_error":     activationSafePolicyError(policyErr),
		}, nil
	}

	var projectID, target, messageID, state string
	var epoch int64
	var requestedModel, requestedVariant, selectedModel, selectedVariant, effectiveModel, effectiveVariant string
	query := `SELECT project_id, target, message_id, state, epoch,
	        requested_model, requested_variant, selected_model, selected_variant,
	        effective_model, effective_variant
	   FROM activation_requests r WHERE id = ?`
	args := []interface{}{receipt}
	if projectFilter != "" {
		query += ` AND project_id = ?`
		args = append(args, projectFilter)
	}
	err := dm.QueryRowTracked(query, args...).Scan(&projectID, &target, &messageID, &state, &epoch,
		&requestedModel, &requestedVariant, &selectedModel, &selectedVariant,
		&effectiveModel, &effectiveVariant)
	if err == sql.ErrNoRows {
		return activationRefusal("not_found", "no activation request with that receipt")
	}
	if err != nil {
		return nil, fmt.Errorf("activation status: %w", err)
	}
	rows, err := dm.QueryTracked(
		`SELECT id, attempt, claim_epoch, owner, native_session_id, state, created_at,
		        selected_model, selected_variant, effective_model, effective_variant
		   FROM activation_attempts WHERE request_id = ? ORDER BY attempt ASC, created_at ASC`,
		receipt,
	)
	if err != nil {
		return nil, fmt.Errorf("activation status attempts: %w", err)
	}
	defer rows.Close()
	attemptCount := 0
	attemptRecords := make([]map[string]interface{}, 0, 1)
	latestAttemptID, latestSession, latestOwner, latestState := "", "", "", ""
	for rows.Next() {
		var id, owner, session, attState string
		var attempt int
		var claimEpoch, createdAt int64
		var attSelModel, attSelVariant, attEffModel, attEffVariant string
		if err := rows.Scan(&id, &attempt, &claimEpoch, &owner, &session, &attState, &createdAt,
			&attSelModel, &attSelVariant, &attEffModel, &attEffVariant); err != nil {
			return nil, fmt.Errorf("activation status attempt scan: %w", err)
		}
		attemptCount++
		latestAttemptID, latestSession, latestOwner, latestState = id, session, owner, attState
		if len(attemptRecords) < 16 {
			attemptRecords = append(attemptRecords, map[string]interface{}{
				"attempt_id": id, "attempt": attempt, "claim_epoch": claimEpoch,
				"owner": owner, "native_session_id": session, "state": attState,
				"created_at":     createdAt,
				"selected_model": attSelModel, "selected_variant": attSelVariant,
				"effective_model": attEffModel, "effective_variant": attEffVariant,
			})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("activation status attempts rows: %w", err)
	}
	out := map[string]interface{}{
		"success": true, "scope": "request",
		"receipt": receipt, "project_id": projectID,
		"target": target, "message_id": messageID, "state": state,
		"epoch": epoch, "attempts": attemptCount,
		"attempt_records":           attemptRecords,
		"attempt_records_truncated": attemptCount > len(attemptRecords),
		"requested_model":           requestedModel, "requested_variant": requestedVariant,
		"selected_model": selectedModel, "selected_variant": selectedVariant,
		"effective_model": effectiveModel, "effective_variant": effectiveVariant,
		"native_session_id": latestSession, "attempt_id": latestAttemptID,
		"owner": latestOwner, "attempt_state": latestState,
		"pilot": pilotOut, "approved_choices": approved,
		"completion_scope":           "native_session_outcome_only",
		"commissioned_work_verified": false,
	}
	if state == "queued" {
		barriers := activationQueuedBarriers(dm, projectID, target, selectedModel, selectedVariant, settings, policy, policyValid)
		admissionBarriers := activationAdmissionBarriers(dm, projectID, target, settings, policy, policyValid)
		out["barriers"] = barriers
		out["barrier"] = activationFirstBarrier(barriers)
		out["admission_barriers"] = admissionBarriers
		out["admission_barrier"] = activationFirstBarrier(admissionBarriers)
	}
	if policyErr != nil {
		out["policy_error"] = activationSafePolicyError(policyErr)
	}
	return out, nil
}

func activationExpiresAtRFC3339(expiresAt int64) string {
	if expiresAt <= 0 {
		return ""
	}
	return time.Unix(expiresAt, 0).UTC().Format(time.RFC3339)
}

func activationSafePolicyError(err error) string {
	if err == nil {
		return ""
	}
	// Never expose filesystem paths or raw config contents through remote
	// status. The class is enough to act on; the operator CLI reports the
	// precise local error.
	return "operator activation policy is unavailable or invalid"
}

// claimActivation is the scheduler-owned fencing primitive tested in S1. It
// is deliberately NOT exposed as a tool action: no agent-facing surface can
// claim a launch. A replayed owner/epoch returns the existing attempt; a stale
// epoch or different owner is refused.
func claimActivation(dm mpminternal.CoreDB, receipt, owner, nativeSessionID string) (map[string]interface{}, error) {
	if !activationRequestIDPattern.MatchString(receipt) || owner == "" || nativeSessionID == "" {
		return nil, fmt.Errorf("claim: invalid input")
	}
	var result map[string]interface{}
	err := dm.WithTx(func(node mpminternal.DBNode) error {
		var state string
		var epoch int64
		if err := node.QueryRowTracked(
			`SELECT state, epoch FROM activation_requests WHERE id = ?`, receipt,
		).Scan(&state, &epoch); err != nil {
			return fmt.Errorf("claim: request lookup: %w", err)
		}
		if state == "succeeded" || state == "failed" {
			return fmt.Errorf("claim_terminal")
		}
		var existingID, existingOwner, existingSession string
		var existingAttempt int
		err := node.QueryRowTracked(
			`SELECT id, owner, native_session_id, attempt FROM activation_attempts
			  WHERE request_id = ? AND claim_epoch = ?`, receipt, epoch,
		).Scan(&existingID, &existingOwner, &existingSession, &existingAttempt)
		if err == nil {
			if existingOwner != owner || existingSession != nativeSessionID {
				return fmt.Errorf("claim_epoch_taken")
			}
			result = map[string]interface{}{"attempt": existingAttempt, "claim_epoch": epoch, "duplicate": true}
			return nil
		}
		if err != sql.ErrNoRows {
			return fmt.Errorf("claim: attempt lookup: %w", err)
		}
		var attempt int
		if err := node.QueryRowTracked(
			`SELECT COALESCE(MAX(attempt), 0) + 1 FROM activation_attempts WHERE request_id = ?`, receipt,
		).Scan(&attempt); err != nil {
			return fmt.Errorf("claim: attempt number: %w", err)
		}
		id, err := activationID("att-")
		if err != nil {
			return err
		}
		if _, err := node.ExecTracked(
			`INSERT INTO activation_attempts
			 (id, request_id, attempt, claim_epoch, owner, native_session_id, state, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, 'claimed', ?)`,
			5, id, receipt, attempt, epoch, owner, nativeSessionID, time.Now().Unix(),
		); err != nil {
			return fmt.Errorf("claim: insert attempt: %w", err)
		}
		res, err := node.ExecTracked(
			`UPDATE activation_requests SET state = 'claimed' WHERE id = ? AND epoch = ?`, 5, receipt, epoch,
		)
		if err != nil {
			return fmt.Errorf("claim: update request: %w", err)
		}
		changed, _ := res.RowsAffected()
		if changed != 1 {
			return fmt.Errorf("claim_epoch_taken")
		}
		result = map[string]interface{}{"attempt": attempt, "claim_epoch": epoch, "duplicate": false}
		return nil
	})
	return result, err
}

// completeActivation fences the outcome write: a stale epoch is refused and
// cannot change a newer attempt's state.
func completeActivation(dm mpminternal.CoreDB, receipt string, attempt int, epoch int64, state string) (bool, error) {
	valid := map[string]bool{"running": true, "succeeded": true, "failed": true, "stale": true}
	if !valid[state] {
		return false, fmt.Errorf("complete: invalid state")
	}
	changed := false
	err := dm.WithTx(func(node mpminternal.DBNode) error {
		res, err := node.ExecTracked(
			`UPDATE activation_attempts SET state = ?
			  WHERE request_id = ? AND attempt = ? AND claim_epoch = ?`,
			5, state, receipt, attempt, epoch,
		)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		changed = n == 1
		return nil
	})
	return changed, err
}
