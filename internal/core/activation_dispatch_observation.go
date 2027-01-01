// activation_dispatch_observation.go — persist the scheduler's actual
// dispatch deferrals that a read-only projection cannot derive from the
// durable ledger alone.
//
// The global untracked barrier (recovered non-local claimed/running attempt or
// occupied occupancy) and workspace_busy both depend on the scheduler's
// in-process live worker map. Status and the dashboard read the persisted
// observation instead of inventing worker ownership from database rows, and
// validate that a recorded blocking session is still present before surfacing
// it. The observation is bounded metadata only (reason, session id, occupancy
// receipt, timestamp) and is refreshed on every completed pass.
package internal

import (
	"context"
	"fmt"
)

const activationReasonWorkspaceBusy = "workspace_busy"

type persistedActivationDispatchObservation struct {
	requestID string
	reason    string
	sessionID string
	receipt   string
}

func persistActivationDispatchObservations(ctx context.Context, dm CoreDB, outcomes []ActivationOutcome, observedAt int64) error {
	if ctx == nil {
		ctx = context.Background()
	}
	var pending []persistedActivationDispatchObservation
	for _, o := range outcomes {
		if o.State != "deferred" {
			continue
		}
		if o.Reason != ActivationReasonOccupancyUnknown && o.Reason != activationReasonWorkspaceBusy {
			continue
		}
		for _, id := range o.RequestIDs {
			if id == "" {
				continue
			}
			pending = append(pending, persistedActivationDispatchObservation{
				requestID: id,
				reason:    o.Reason,
				sessionID: o.blockerSessionID,
				receipt:   o.blockerReceipt,
			})
		}
	}
	err := dm.WithTx(func(node DBNode) error {
		if _, err := node.ExecTracked(
			`UPDATE activation_requests
			    SET dispatch_reason = '', dispatch_blocker_session = '',
			        dispatch_blocker_receipt = '', dispatch_observed_at = 0
			  WHERE state = 'queued'
			    AND (dispatch_reason <> '' OR dispatch_blocker_session <> ''
			         OR dispatch_blocker_receipt <> '' OR dispatch_observed_at <> 0)`,
			5,
		); err != nil {
			return err
		}
		var wrote []persistedActivationDispatchObservation
		for _, p := range pending {
			res, err := node.ExecTracked(
				`UPDATE activation_requests
				    SET dispatch_reason = ?, dispatch_blocker_session = ?,
				        dispatch_blocker_receipt = ?, dispatch_observed_at = ?
				  WHERE id = ? AND state = 'queued'`,
				5, p.reason, p.sessionID, p.receipt, observedAt, p.requestID,
			)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n == 1 {
				wrote = append(wrote, p)
			}
		}
		tx := node.Tx()
		if tx == nil {
			return fmt.Errorf("activation dispatch observation read-back: transaction unavailable")
		}
		for _, p := range wrote {
			var reason, session, receipt string
			var at int64
			if err := tx.QueryRowContext(ctx,
				`SELECT dispatch_reason, dispatch_blocker_session, dispatch_blocker_receipt, dispatch_observed_at
				   FROM activation_requests WHERE id = ?`, p.requestID,
			).Scan(&reason, &session, &receipt, &at); err != nil {
				return fmt.Errorf("activation dispatch observation read-back %s: %w", p.requestID, err)
			}
			if reason != p.reason || session != p.sessionID || receipt != p.receipt || at != observedAt {
				return fmt.Errorf("activation dispatch observation read-back mismatch for %s", p.requestID)
			}
		}
		var observed int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM activation_requests WHERE state = 'queued' AND dispatch_reason <> ''`,
		).Scan(&observed); err != nil {
			return fmt.Errorf("activation dispatch observation count read-back: %w", err)
		}
		if observed != len(wrote) {
			return fmt.Errorf("activation dispatch observation count = %d, want %d", observed, len(wrote))
		}
		return nil
	})
	return err
}
