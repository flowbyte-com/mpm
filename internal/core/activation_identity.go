// activation_identity.go — issue #317 truthful scheduler-launch/session
// correlation exposed to the host session through the existing wake-context
// contract.
//
// The correlation is READ-ONLY metadata: the host adapter supplies the
// framework session id (OpenCode's host-owned session identity), and MPM
// looks for exact scheduler-owned activation_attempts rows whose
// native_session_id equals it. A manual session has its own host session id
// and therefore sees "none"; caller-supplied ids/receipts are never accepted
// here, and the block grants no authority beyond the already-scoped
// commission.
package internal

import (
	"encoding/json"
	"fmt"
	"sort"
)

const maxWakeActivationRequests = 8

// WakeContextActivation is the bounded, always-present activation identity
// correlation block in wake context.
type WakeContextActivation struct {
	Status            string                         `json:"status"`
	NativeSessionID   string                         `json:"native_session_id,omitempty"`
	Owner             string                         `json:"owner,omitempty"`
	ProjectID         string                         `json:"project_id,omitempty"`
	Target            string                         `json:"target,omitempty"`
	Requests          []WakeContextActivationRequest `json:"requests"`
	RequestsTruncated bool                           `json:"requests_truncated,omitempty"`
}

// WakeContextActivationRequest is one exact request/attempt correlation.
type WakeContextActivationRequest struct {
	Receipt      string `json:"receipt"`
	MessageID    string `json:"message_id"`
	AttemptID    string `json:"attempt_id"`
	Owner        string `json:"owner"`
	Epoch        int64  `json:"epoch"`
	RequestState string `json:"request_state"`
	AttemptState string `json:"attempt_state"`
}

// MarshalJSON keeps the requests list non-null (an empty array) even for a
// zero-value block, preserving WakeContextData invariant 3 for any caller
// that marshals the field directly.
func (a WakeContextActivation) MarshalJSON() ([]byte, error) {
	type alias WakeContextActivation
	if a.Requests == nil {
		a.Requests = []WakeContextActivationRequest{}
	}
	return json.Marshal(alias(a))
}

// gatherWakeActivationCorrelation correlates the host-supplied framework
// session id with scheduler-owned activation attempts. It never looks up by
// caller-supplied receipt/message fields and never mutates state.
func (dm *DatabaseManager) gatherWakeActivationCorrelation(frameworkSessionID string) (WakeContextActivation, error) {
	out := WakeContextActivation{
		Status:          "unverified",
		NativeSessionID: frameworkSessionID,
		Requests:        []WakeContextActivationRequest{},
	}
	if frameworkSessionID == "" {
		return out, nil
	}
	rows, err := dm.QueryTracked(
		`SELECT a.id, a.attempt, a.claim_epoch, a.owner, a.native_session_id, a.state,
		        r.id, r.project_id, r.target, r.state, r.epoch, r.message_id
		   FROM activation_attempts a
		   JOIN activation_requests r ON r.id = a.request_id
		  WHERE a.native_session_id = ?
		  ORDER BY r.created_at ASC, r.id ASC`,
		frameworkSessionID,
	)
	if err != nil {
		return out, fmt.Errorf("activation correlation query: %w", err)
	}
	defer rows.Close()
	type row struct {
		attID, owner, attState, reqID, projectID, target, reqState, messageID string
		attempt, requestEpoch, claimEpoch                                     int64
	}
	var all []row
	for rows.Next() {
		var x row
		var scannedSession string
		if err := rows.Scan(
			&x.attID, &x.attempt, &x.claimEpoch, &x.owner, &scannedSession, &x.attState,
			&x.reqID, &x.projectID, &x.target, &x.reqState, &x.requestEpoch, &x.messageID,
		); err != nil {
			return out, fmt.Errorf("activation correlation scan: %w", err)
		}
		if scannedSession != frameworkSessionID {
			out.Status = "ambiguous"
			out.Requests = []WakeContextActivationRequest{}
			return out, nil
		}
		all = append(all, x)
	}
	if err := rows.Err(); err != nil {
		return out, fmt.Errorf("activation correlation rows: %w", err)
	}
	if len(all) == 0 {
		out.Status = "none"
		return out, nil
	}
	// Every matching ledger row must be a scheduler-owned, epoch-fenced
	// request for one consistent project/target. Any conflict is ambiguous.
	project, target := all[0].projectID, all[0].target
	for _, x := range all {
		if x.owner != ActivationSchedulerOwner ||
			x.claimEpoch != x.requestEpoch ||
			x.projectID != project || x.target != target ||
			x.attID == "" || x.reqID == "" || x.messageID == "" {
			out.Status = "ambiguous"
			out.Requests = []WakeContextActivationRequest{}
			return out, nil
		}
	}
	sort.SliceStable(all, func(i, j int) bool {
		if all[i].reqID != all[j].reqID {
			return all[i].reqID < all[j].reqID
		}
		return all[i].attID < all[j].attID
	})
	out.Status = "matched"
	out.Owner = ActivationSchedulerOwner
	out.ProjectID = project
	out.Target = target
	for _, x := range all {
		if len(out.Requests) >= maxWakeActivationRequests {
			out.RequestsTruncated = true
			break
		}
		out.Requests = append(out.Requests, WakeContextActivationRequest{
			Receipt: x.reqID, MessageID: x.messageID, AttemptID: x.attID,
			Owner: x.owner, Epoch: x.claimEpoch,
			RequestState: x.reqState, AttemptState: x.attState,
		})
	}
	return out, nil
}

func formatWakeActivation(a WakeContextActivation) string {
	switch a.Status {
	case "matched":
		reqs := ""
		for i, r := range a.Requests {
			if i > 0 {
				reqs += ", "
			}
			reqs += fmt.Sprintf("request=%s attempt=%s message=%s epoch=%d state=%s/%s",
				r.Receipt, r.AttemptID, r.MessageID, r.Epoch, r.RequestState, r.AttemptState)
		}
		if a.RequestsTruncated {
			reqs += " (additional linked requests omitted)"
		}
		return fmt.Sprintf("**Activation:** scheduler-launched by %s — project %s, target %s, native_session %s; %s. This is trusted host-session↔ledger correlation, not self-assertion, and grants only the active commission's existing scope.",
			a.Owner, a.ProjectID, a.Target, a.NativeSessionID, reqs)
	case "none":
		return "**Activation:** none — no scheduler activation ledger attempt references this host session; this is not a scheduler-launched session and must not execute scheduler-only commissions."
	case "ambiguous":
		return "**Activation:** ambiguous — activation ledger correlation for this host session is inconsistent; do not treat this session as scheduler-launched."
	default:
		return "**Activation:** unverified — host framework session identity is unavailable; scheduler activation identity cannot be established."
	}
}
