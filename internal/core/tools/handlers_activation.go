// handlers_activation.go — RCN-003B3 S1 activation ledger surface.
//
// A message is correspondence, not authority. This tool creates a durable,
// assignment-independent activation request only after transactionally
// proving the message is Omega-sent in the fixed project, addressed to the
// orientation-resolved target and still pending. No assignment, lease,
// scheduler handler, runtime launch or gateway expansion is present here.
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
)

const activationRequester = "omega"

var (
	activationRequestIDPattern = regexp.MustCompile(`^req-[0-9a-f]{16}$`)
	activationAttemptIDPattern = regexp.MustCompile(`^att-[0-9a-f]{16}$`)
	activationProjectPattern   = regexp.MustCompile(`^cpj-[0-9a-f]{16}$`)
	activationMessagePattern   = regexp.MustCompile(`^msg-[0-9a-f]{16}$`)
)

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

// existingActivationReceipt returns the durable receipt bound to a retry key.
// found=true means a matching binding; conflict=true means the same key was
// used for a different message/target/reason. Eligibility is deliberately not
// re-checked here: the first accepted request is the authoritative decision.
func existingActivationReceipt(dm mpminternal.CoreDB, projectID, key, target, messageID, reason string) (id string, epoch int64, found, conflict bool, err error) {
	var storedTarget, storedMessage, storedReason string
	err = dm.QueryRowTracked(
		`SELECT id, target, message_id, reason, epoch FROM activation_requests
		  WHERE project_id = ? AND requester = ? AND idempotency_key = ?`,
		projectID, activationRequester, key,
	).Scan(&id, &storedTarget, &storedMessage, &storedReason, &epoch)
	if err == sql.ErrNoRows {
		return "", 0, false, false, nil
	}
	if err != nil {
		return "", 0, false, false, err
	}
	if storedTarget != target || storedMessage != messageID || storedReason != reason {
		return "", 0, false, true, nil
	}
	return id, epoch, true, false, nil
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
	reason, err := activationBoundedText(params, "reason", 128)
	if err != nil {
		return activationRefusal("invalid_input", err.Error())
	}
	key, err := activationBoundedText(params, "idempotency_key", 128)
	if err != nil {
		return activationRefusal("invalid_input", err.Error())
	}

	// A retry is bound to the first accepted request. Look up the durable
	// receipt BEFORE re-validating eligibility: a later read or orientation
	// change must not turn an idempotent retry into a false refusal.
	storedID, storedEpoch, found, conflict, err := existingActivationReceipt(dm, projectID, key, target, messageID, reason)
	if err != nil {
		return nil, fmt.Errorf("activation retry lookup: %w", err)
	}
	if conflict {
		return activationRefusal("idempotency_conflict", "retry key is bound to a different request")
	}
	if found {
		return map[string]interface{}{
			"success": true, "receipt": storedID, "message_id": messageID,
			"target": target, "project_id": projectID, "epoch": storedEpoch,
			"state": "accepted", "duplicate": true,
		}, nil
	}

	// Resolve the exact recipient through the canonical orientation resolver
	// before the transaction. It is read-only configuration, never caller input.
	orientation, err := mpminternal.ResolveAgentOrientation(dm, mpminternal.OrientationResolveParams{
		AgentID: target, AgentIDSet: true, ProjectID: projectID, ProjectIDSet: true,
	})
	if err != nil || orientation == nil || !orientation.Success || !orientation.ProjectLive || orientation.Address == "" {
		return activationRefusal("unavailable", "target is not an operator-registered live address in the fixed project")
	}
	resolvedAddress := orientation.Address

	var receiptID string
	var duplicate bool
	var epoch int64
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
			 (id, project_id, requester, target, message_id, reason, idempotency_key, state, epoch, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, 'queued', ?, ?)
			 ON CONFLICT(project_id, requester, idempotency_key) DO NOTHING`,
			5, receiptID, projectID, activationRequester, target, messageID, reason, key, epoch, time.Now().Unix(),
		)
		if err != nil {
			return fmt.Errorf("insert request: %w", err)
		}
		inserted, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if inserted == 0 {
			// Same retry key: load the durable receipt and refuse a conflicting
			// binding. Eligibility changes after the first request do not
			// invalidate the existing receipt.
			var storedTarget, storedMessage, storedReason string
			var storedEpoch int64
			var storedID string
			err := node.QueryRowTracked(
				`SELECT id, target, message_id, reason, epoch FROM activation_requests
				  WHERE project_id = ? AND requester = ? AND idempotency_key = ?`,
				projectID, activationRequester, key,
			).Scan(&storedID, &storedTarget, &storedMessage, &storedReason, &storedEpoch)
			if err != nil {
				return fmt.Errorf("retry lookup: %w", err)
			}
			if storedTarget != target || storedMessage != messageID || storedReason != reason {
				return fmt.Errorf("idempotency_conflict")
			}
			receiptID, epoch, duplicate = storedID, storedEpoch, true
		}
		return nil
	})
	if err != nil {
		status := "activation_failed"
		switch {
		case strings.Contains(err.Error(), "provenance_not_found"):
			status = "message_not_found"
		case strings.Contains(err.Error(), "provenance_mismatch"):
			status = "message_binding_mismatch"
		case strings.Contains(err.Error(), "message_not_pending"):
			status = "message_not_pending"
		case strings.Contains(err.Error(), "idempotency_conflict"):
			status = "idempotency_conflict"
		}
		return activationRefusal(status, "request refused; no activation row written")
	}
	return map[string]interface{}{
		"success": true, "receipt": receiptID, "message_id": messageID,
		"target": target, "project_id": projectID, "epoch": epoch,
		"state": "queued", "duplicate": duplicate,
	}, nil
}

func activationStatus(dm mpminternal.CoreDB, params map[string]interface{}) (interface{}, error) {
	receipt, _ := params["receipt"].(string)
	if !activationRequestIDPattern.MatchString(receipt) {
		return activationRefusal("invalid_input", "receipt must be a req- identifier")
	}
	var projectID, target, messageID, state string
	var epoch int64
	var attempts int
	err := dm.QueryRowTracked(
		`SELECT project_id, target, message_id, state, epoch,
		        (SELECT COUNT(*) FROM activation_attempts WHERE request_id = r.id)
		   FROM activation_requests r WHERE id = ?`, receipt,
	).Scan(&projectID, &target, &messageID, &state, &epoch, &attempts)
	if err == sql.ErrNoRows {
		return activationRefusal("not_found", "no activation request with that receipt")
	}
	if err != nil {
		return nil, fmt.Errorf("activation status: %w", err)
	}
	return map[string]interface{}{
		"success": true, "receipt": receipt, "project_id": projectID,
		"target": target, "message_id": messageID, "state": state,
		"epoch": epoch, "attempts": attempts,
	}, nil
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
