// activation_occupancy.go — RCN-003B3 S2 occupancy primitives.
//
// The smallest supported manual/runtime registration and release path, plus
// evidence-driven stale/crash reconciliation. Identity comes only from the
// operator-registered project + orientation-resolved address and an explicit
// owner/native session id. No authority is inferred from a path, label, PID,
// elapsed time or correspondence. Liveness is an injected probe, never a
// heartbeat heuristic; with no probe the reconciler fails closed.
package internal

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
)

var (
	activationOccupancyIDPattern      = regexp.MustCompile(`^occ-[0-9a-f]{16}$`)
	activationOccupancyProjectPattern = regexp.MustCompile(`^cpj-[0-9a-f]{16}$`)
)

// OccupancyError is a typed refusal. It never partially succeeds.
type OccupancyError struct {
	Code   string
	Detail string
}

func (e *OccupancyError) Error() string { return e.Code + ": " + e.Detail }

// OccupancyErrorCode extracts the typed status from an error, if present.
func OccupancyErrorCode(err error) string {
	var oe *OccupancyError
	if errors.As(err, &oe) {
		return oe.Code
	}
	return ""
}

func occupancyRefuse(code, detail string) error {
	return &OccupancyError{Code: code, Detail: detail}
}

// OccupancySessionState is authoritative liveness evidence for the exact
// owner/session. Heartbeat telemetry is deliberately not a source here.
type OccupancySessionState string

const (
	OccupancySessionActive  OccupancySessionState = "active"
	OccupancySessionAbsent  OccupancySessionState = "absent"
	OccupancySessionEnded   OccupancySessionState = "ended"
	OccupancySessionUnknown OccupancySessionState = "unknown"
)

// OccupancySessionProbe is supplied by the owning runtime. A nil probe, an
// error, or an unknown result all mean "cannot verify" and fail closed.
type OccupancySessionProbe func(projectID, owner, nativeSessionID string) (OccupancySessionState, error)

// occupancyEpochParam accepts the integral numeric shapes that actually
// reach a tool handler: Go integers from internal callers and float64 /
// json.Number from the CLI and MCP JSON boundaries. A bare .(int64)
// assertion made release unreachable for every legitimate JSON caller.
func occupancyEpochParam(v interface{}) (int64, error) {
	refuse := func() (int64, error) {
		return 0, occupancyRefuse("invalid_input", "epoch must be a positive integer")
	}
	var n int64
	switch x := v.(type) {
	case int:
		n = int64(x)
	case int32:
		n = int64(x)
	case int64:
		n = x
	case float32:
		f := float64(x)
		if f != float64(int64(f)) {
			return refuse()
		}
		n = int64(f)
	case float64:
		if x != float64(int64(x)) {
			return refuse()
		}
		n = int64(x)
	case json.Number:
		i, err := x.Int64()
		if err != nil {
			return refuse()
		}
		n = i
	default:
		return refuse()
	}
	if n < 1 {
		return refuse()
	}
	return n, nil
}

func occupancyText(params map[string]interface{}, key string, max int) (string, error) {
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

func occupancyID() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("occupancy: mint id: %w", err)
	}
	return "occ-" + hex.EncodeToString(b[:]), nil
}

func occupancyEpochOnNode(node DBNode) (int64, error) {
	var epoch int64
	err := node.QueryRowTracked(
		`UPDATE activation_epochs SET next_epoch = next_epoch + 1
		  WHERE scope = 'activation' RETURNING next_epoch - 1`,
	).Scan(&epoch)
	if err != nil {
		return 0, fmt.Errorf("occupancy: allocate epoch: %w", err)
	}
	return epoch, nil
}

func occupancyProjectAndTarget(params map[string]interface{}) (string, string, error) {
	projectID, _ := params["project_id"].(string)
	if !activationOccupancyProjectPattern.MatchString(projectID) {
		return "", "", occupancyRefuse("invalid_input", "project_id must be an exact cpj- identifier")
	}
	target, err := occupancyText(params, "target", 64)
	if err != nil {
		return "", "", occupancyRefuse("invalid_input", err.Error())
	}
	return projectID, target, nil
}

// RegisterActivationOccupancy registers one occupied runtime address. A retry
// with the same idempotency key returns the stored receipt; a different
// binding conflicts; a second live occupant of the same registered address is
// refused. The same path serves manual and runtime starts.
func RegisterActivationOccupancy(dm CoreDB, params map[string]interface{}) (map[string]interface{}, error) {
	projectID, target, err := occupancyProjectAndTarget(params)
	if err != nil {
		return nil, err
	}
	owner, err := occupancyText(params, "owner", 128)
	if err != nil {
		return nil, occupancyRefuse("invalid_input", err.Error())
	}
	nativeSessionID, err := occupancyText(params, "native_session_id", 128)
	if err != nil {
		return nil, occupancyRefuse("invalid_input", err.Error())
	}
	key, err := occupancyText(params, "idempotency_key", 128)
	if err != nil {
		return nil, occupancyRefuse("invalid_input", err.Error())
	}

	// The runtime address is the operator-registered, project-qualified
	// orientation address — never a caller-supplied path or label alone.
	orientation, err := ResolveAgentOrientation(dm, OrientationResolveParams{
		AgentID: target, AgentIDSet: true, ProjectID: projectID, ProjectIDSet: true,
	})
	if err != nil || orientation == nil || !orientation.Success || !orientation.ProjectLive || orientation.Address == "" {
		return nil, occupancyRefuse("occupancy_unverifiable", "target is not an operator-registered live address in the fixed project")
	}
	address := orientation.Address

	var storedID, storedTarget, storedAddress, storedOwner, storedSession, storedState string
	var storedEpoch int64
	err = dm.QueryRowTracked(
		`SELECT id, target, address, owner, native_session_id, state, epoch
		   FROM activation_occupancy WHERE project_id = ? AND idempotency_key = ?`,
		projectID, key,
	).Scan(&storedID, &storedTarget, &storedAddress, &storedOwner, &storedSession, &storedState, &storedEpoch)
	if err == nil {
		if storedTarget != target || storedAddress != address || storedOwner != owner || storedSession != nativeSessionID {
			return nil, occupancyRefuse("idempotency_conflict", "retry key is bound to a different occupancy")
		}
		return map[string]interface{}{
			"success": true, "receipt": storedID, "project_id": projectID,
			"target": target, "address": address, "owner": owner,
			"native_session_id": nativeSessionID, "epoch": storedEpoch,
			"state": storedState, "duplicate": true,
		}, nil
	}
	if err != sql.ErrNoRows {
		return nil, fmt.Errorf("occupancy retry lookup: %w", err)
	}

	var receipt string
	var epoch int64
	var duplicate bool
	err = dm.WithTx(func(node DBNode) error {
		var e error
		epoch, e = occupancyEpochOnNode(node)
		if e != nil {
			return e
		}
		receipt, e = occupancyID()
		if e != nil {
			return e
		}
		res, e := node.ExecTracked(
			`INSERT INTO activation_occupancy
			 (id, project_id, target, address, owner, native_session_id, idempotency_key, epoch, state, created_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, 'occupied', ?)
			 ON CONFLICT(project_id, idempotency_key) DO NOTHING`,
			5, receipt, projectID, target, address, owner, nativeSessionID, key, epoch, time.Now().Unix(),
		)
		if e != nil {
			if strings.Contains(e.Error(), "UNIQUE constraint failed") {
				return occupancyRefuse("occupancy_busy", "registered runtime address is already occupied")
			}
			return fmt.Errorf("occupancy insert: %w", e)
		}
		inserted, e := res.RowsAffected()
		if e != nil {
			return e
		}
		if inserted == 0 {
			// Concurrent retry won: load its durable receipt, never invent one.
			if e := node.QueryRowTracked(
				`SELECT id, target, address, owner, native_session_id, state, epoch
				   FROM activation_occupancy WHERE project_id = ? AND idempotency_key = ?`,
				projectID, key,
			).Scan(&receipt, &storedTarget, &storedAddress, &storedOwner, &storedSession, &storedState, &storedEpoch); e != nil {
				return fmt.Errorf("occupancy concurrent retry lookup: %w", e)
			}
			if storedTarget != target || storedAddress != address || storedOwner != owner || storedSession != nativeSessionID {
				return occupancyRefuse("idempotency_conflict", "retry key is bound to a different occupancy")
			}
			epoch, duplicate = storedEpoch, true
			return nil
		}
		// Write-path read-back assertion: INSERT alone proves nothing.
		var readBack string
		if e := node.QueryRowTracked(
			`SELECT id FROM activation_occupancy WHERE id = ? AND project_id = ? AND state = 'occupied'`,
			receipt, projectID,
		).Scan(&readBack); e != nil {
			return fmt.Errorf("occupancy read-back: %w", e)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"success": true, "receipt": receipt, "project_id": projectID,
		"target": target, "address": address, "owner": owner,
		"native_session_id": nativeSessionID, "epoch": epoch,
		"state": "occupied", "duplicate": duplicate,
	}, nil
}

func occupancyRow(dm CoreDB, projectID, receipt string) (id, target, address, owner, session, state, reason string, epoch int64, found bool, err error) {
	if !activationOccupancyIDPattern.MatchString(receipt) {
		return "", "", "", "", "", "", "", 0, false, occupancyRefuse("invalid_input", "receipt must be an occ- identifier")
	}
	err = dm.QueryRowTracked(
		`SELECT id, target, address, owner, native_session_id, state, reason, epoch
		   FROM activation_occupancy WHERE id = ? AND project_id = ?`,
		receipt, projectID,
	).Scan(&id, &target, &address, &owner, &session, &state, &reason, &epoch)
	if err == sql.ErrNoRows {
		return "", "", "", "", "", "", "", 0, false, nil
	}
	if err != nil {
		return "", "", "", "", "", "", "", 0, false, fmt.Errorf("occupancy row: %w", err)
	}
	return id, target, address, owner, session, state, reason, epoch, true, nil
}

// ReleaseActivationOccupancy releases only by exact owner, session, project
// and epoch. A stale owner or epoch is refused; a repeated release is
// idempotent and does not rewrite history.
func ReleaseActivationOccupancy(dm CoreDB, params map[string]interface{}) (map[string]interface{}, error) {
	projectID, _ := params["project_id"].(string)
	if !activationOccupancyProjectPattern.MatchString(projectID) {
		return nil, occupancyRefuse("invalid_input", "project_id must be an exact cpj- identifier")
	}
	receipt, _ := params["receipt"].(string)
	owner, err := occupancyText(params, "owner", 128)
	if err != nil {
		return nil, occupancyRefuse("invalid_input", err.Error())
	}
	session, err := occupancyText(params, "native_session_id", 128)
	if err != nil {
		return nil, occupancyRefuse("invalid_input", err.Error())
	}
	reason, _ := params["reason"].(string)
	if len([]byte(reason)) > 128 {
		return nil, occupancyRefuse("invalid_input", "reason must be at most 128 bytes")
	}
	epoch, err := occupancyEpochParam(params["epoch"])
	if err != nil {
		return nil, err
	}

	_, _, _, curOwner, curSession, curState, _, curEpoch, found, err := occupancyRow(dm, projectID, receipt)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, occupancyRefuse("not_found", "no occupancy with that id in the project")
	}
	if curState != "occupied" {
		return map[string]interface{}{
			"success": true, "receipt": receipt, "state": curState, "duplicate": true,
		}, nil
	}
	if curOwner != owner || curSession != session {
		return nil, occupancyRefuse("occupancy_not_owner", "release requires the exact registering owner and session")
	}
	if curEpoch != epoch {
		return nil, occupancyRefuse("occupancy_fenced", "release epoch is stale")
	}

	changed := false
	err = dm.WithTx(func(node DBNode) error {
		res, e := node.ExecTracked(
			`UPDATE activation_occupancy
			    SET state = 'released', released_at = ?, reason = ?
			  WHERE id = ? AND project_id = ? AND state = 'occupied'
			    AND epoch = ? AND owner = ? AND native_session_id = ?`,
			5, time.Now().Unix(), reason, receipt, projectID, epoch, owner, session,
		)
		if e != nil {
			return e
		}
		n, e := res.RowsAffected()
		if e != nil {
			return e
		}
		changed = n == 1
		if changed {
			var readBack string
			if e := node.QueryRowTracked(
				`SELECT id FROM activation_occupancy WHERE id = ? AND project_id = ? AND state = 'released'`,
				receipt, projectID,
			).Scan(&readBack); e != nil {
				return fmt.Errorf("occupancy release read-back: %w", e)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !changed {
		return nil, occupancyRefuse("occupancy_fenced", "occupancy changed concurrently; nothing released")
	}
	return map[string]interface{}{
		"success": true, "receipt": receipt, "state": "released", "duplicate": false,
	}, nil
}

// ReconcileActivationOccupancy releases only an occupancy whose owning
// session is authoritatively absent or ended. An active session is a
// blocker; an unknown/unreachable result is a hard barrier. The decision is
// idempotent and the prior record is retained with a stale_released state.
func ReconcileActivationOccupancy(dm CoreDB, params map[string]interface{}, probe OccupancySessionProbe) (map[string]interface{}, error) {
	projectID, _ := params["project_id"].(string)
	if !activationOccupancyProjectPattern.MatchString(projectID) {
		return nil, occupancyRefuse("invalid_input", "project_id must be an exact cpj- identifier")
	}
	receipt, _ := params["receipt"].(string)
	reason, _ := params["reason"].(string)
	if len([]byte(reason)) > 128 {
		return nil, occupancyRefuse("invalid_input", "reason must be at most 128 bytes")
	}
	if probe == nil {
		return nil, occupancyRefuse("occupancy_unknown", "no authoritative session evidence probe is configured")
	}

	id, _, _, owner, session, state, _, epoch, found, err := occupancyRow(dm, projectID, receipt)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, occupancyRefuse("not_found", "no occupancy with that id in the project")
	}
	if state != "occupied" {
		return map[string]interface{}{
			"success": true, "receipt": id, "state": state, "duplicate": true,
		}, nil
	}

	evidence, err := probe(projectID, owner, session)
	if err != nil || evidence == OccupancySessionUnknown {
		return nil, occupancyRefuse("occupancy_unknown", "owner liveness cannot be established; no release attempted")
	}
	if evidence == OccupancySessionActive {
		return nil, occupancyRefuse("occupancy_active", "owner session is authoritative active; no release attempted")
	}
	if evidence != OccupancySessionAbsent && evidence != OccupancySessionEnded {
		return nil, occupancyRefuse("occupancy_unknown", "unrecognised session evidence; no release attempted")
	}

	changed := false
	err = dm.WithTx(func(node DBNode) error {
		res, e := node.ExecTracked(
			`UPDATE activation_occupancy
			    SET state = 'stale_released', released_at = ?, reason = ?
			  WHERE id = ? AND project_id = ? AND state = 'occupied' AND epoch = ?`,
			5, time.Now().Unix(), reason, id, projectID, epoch,
		)
		if e != nil {
			return e
		}
		n, e := res.RowsAffected()
		if e != nil {
			return e
		}
		changed = n == 1
		if changed {
			var readBack string
			if e := node.QueryRowTracked(
				`SELECT id FROM activation_occupancy WHERE id = ? AND project_id = ? AND state = 'stale_released'`,
				id, projectID,
			).Scan(&readBack); e != nil {
				return fmt.Errorf("occupancy reconcile read-back: %w", e)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !changed {
		return map[string]interface{}{
			"success": true, "receipt": id, "state": "stale_released", "duplicate": true,
		}, nil
	}
	return map[string]interface{}{
		"success": true, "receipt": id, "state": "stale_released", "duplicate": false,
	}, nil
}

// ActivationOccupancyStatus is a bounded read-only projection: no body,
// command, path, model, environment or credential is returned.
func ActivationOccupancyStatus(dm CoreDB, params map[string]interface{}) (map[string]interface{}, error) {
	projectID, _ := params["project_id"].(string)
	if !activationOccupancyProjectPattern.MatchString(projectID) {
		return nil, occupancyRefuse("invalid_input", "project_id must be an exact cpj- identifier")
	}
	receipt, _ := params["receipt"].(string)
	id, target, address, owner, session, state, _, epoch, found, err := occupancyRow(dm, projectID, receipt)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, occupancyRefuse("not_found", "no occupancy with that id in the project")
	}
	return map[string]interface{}{
		"success": true, "receipt": id, "project_id": projectID,
		"target": target, "address": address, "owner": owner,
		"native_session_id": session, "epoch": epoch, "state": state,
	}, nil
}
