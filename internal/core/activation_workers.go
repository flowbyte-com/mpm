package internal

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// ActivationWorkers belongs to one scheduler daemon. Only the coordinator
// mutates the map. Workers publish completion by closing their own channel
// AFTER the durable outcome and occupancy update. Keep a stable view for
// the entire pass, even if a worker finishes while reconciliation reads.
type ActivationWorkers struct {
	mu   sync.Mutex
	wg   sync.WaitGroup
	live map[string]activationWorker
}

type activationWorker struct {
	project, target, address, workspace string
	done                                chan struct{}
}

// Wait joins outstanding launches after the last coordinator pass on shutdown.
func (w *ActivationWorkers) Wait() {
	w.wg.Wait()
	w.mu.Lock()
	defer w.mu.Unlock()
	for id := range w.live {
		delete(w.live, id)
	}
}

func (w *ActivationWorkers) reap() {
	for id, job := range w.live {
		select {
		case <-job.done:
			delete(w.live, id)
		default:
		}
	}
}

func (w *ActivationWorkers) local(id string) bool {
	if w == nil {
		return false
	}
	_, ok := w.live[id]
	return ok
}

// Compare canonical directories supplied by the operator, never request
// fields. Unknown paths, equal paths and ancestor/child pairs serialize.
func independentWorkspaces(a, b string) bool {
	if !filepath.IsAbs(a) || !filepath.IsAbs(b) {
		return false
	}
	sep := string(filepath.Separator)
	a = strings.TrimSuffix(filepath.Clean(a), sep) + sep
	b = strings.TrimSuffix(filepath.Clean(b), sep) + sep
	return !strings.HasPrefix(a, b) && !strings.HasPrefix(b, a)
}

func (w *ActivationWorkers) barrier(opts ActivationSchedulerOptions, g activationQueuedGroup, address string) (string, string) {
	if w == nil {
		return "", ""
	}
	for id, job := range w.live {
		if job.project == g.ProjectID && (job.target == g.Target || job.address == address) {
			return ActivationReasonTargetInflight, id
		}
		if !independentWorkspaces(job.workspace, opts.Workspaces[g.Target]) {
			return "workspace_busy", id
		}
	}
	if len(w.live) >= opts.MaxInflight {
		return ActivationReasonInflightCap, ""
	}
	return "", ""
}

func (w *ActivationWorkers) start(ctx context.Context, dm CoreDB, opts ActivationSchedulerOptions, claimed *activationClaimedGroup, req ActivationLaunchRequest, now time.Time) {
	if w.live == nil {
		w.live = make(map[string]activationWorker)
	}
	done := make(chan struct{})
	w.live[req.NativeSessionID] = activationWorker{req.ProjectID, req.Target, req.Address, opts.Workspaces[req.Target], done}
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		defer close(done)
		var result ActivationRunReport
		if _, err := finishActivation(ctx, dm, opts, claimed, req, &result, now); err != nil {
			slog.Error("activation worker settlement failed", "target", req.Target, "err", err)
			return
		}
		slog.Info("activation worker finished", "target", req.Target, "succeeded", result.Succeeded, "failed", result.Failed, "stale", result.Stale)
	}()
}

// activationUntrackedObstacle is the scheduler-owned occupied occupancy or
// non-terminal attempt that latches the global untracked barrier because its
// session is not in this daemon's live worker map. It is evidence only; no
// workspace, command or path is inferred for a pre-restart worker.
type activationUntrackedObstacle struct {
	NativeSessionID  string
	OccupancyReceipt string
	ProjectID        string
	Target           string
	Address          string
	Epoch            int64
	CreatedAt        int64
}

// The workspace of a pre-restart worker cannot be reconstructed from the
// current config. Include ambiguous attempts that still hold occupancy.
func (w *ActivationWorkers) untracked(node DBNode, owner string) (*activationUntrackedObstacle, error) {
	rows, err := node.QueryTracked(`SELECT receipt, project_id, target, address, native_session_id, epoch, created_at FROM (
 SELECT o.id AS receipt, o.project_id AS project_id, o.target AS target, o.address AS address,
        o.native_session_id AS native_session_id, o.epoch AS epoch, o.created_at AS created_at
   FROM activation_occupancy o
  WHERE o.owner=? AND o.state='occupied'
 UNION ALL
 SELECT '' AS receipt, r.project_id AS project_id, r.target AS target, '' AS address,
        a.native_session_id AS native_session_id, 0 AS epoch, a.created_at AS created_at
   FROM activation_attempts a
   JOIN activation_requests r ON r.id = a.request_id
  WHERE a.owner=? AND a.state IN ('claimed','running')
) ORDER BY created_at ASC, receipt DESC, native_session_id ASC`, owner, owner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var best *activationUntrackedObstacle
	for rows.Next() {
		var o activationUntrackedObstacle
		if err := rows.Scan(
			&o.OccupancyReceipt, &o.ProjectID, &o.Target, &o.Address,
			&o.NativeSessionID, &o.Epoch, &o.CreatedAt,
		); err != nil {
			return nil, err
		}
		if w.local(o.NativeSessionID) {
			continue
		}
		if best == nil {
			copy := o
			best = &copy
			continue
		}
		// Prefer the occupied occupancy evidence for the same blocking
		// session over an attempt-only row; both latch the same barrier.
		if best.NativeSessionID == o.NativeSessionID && best.OccupancyReceipt == "" && o.OccupancyReceipt != "" {
			copy := o
			best = &copy
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return best, nil
}
