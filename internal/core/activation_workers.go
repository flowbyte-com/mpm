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

func (w *ActivationWorkers) barrier(opts ActivationSchedulerOptions, g activationQueuedGroup, address string) string {
	if w == nil {
		return ""
	}
	for _, job := range w.live {
		if job.project == g.ProjectID && (job.target == g.Target || job.address == address) {
			return ActivationReasonTargetInflight
		}
		if !independentWorkspaces(job.workspace, opts.Workspaces[g.Target]) {
			return "workspace_busy"
		}
	}
	if len(w.live) >= opts.MaxInflight {
		return ActivationReasonInflightCap
	}
	return ""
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

// The workspace of a pre-restart worker cannot be reconstructed from the
// current config. Include ambiguous attempts that still hold occupancy.
func (w *ActivationWorkers) untracked(node DBNode, owner string) (bool, error) {
	rows, err := node.QueryTracked(`SELECT native_session_id FROM activation_occupancy
 WHERE owner=? AND state='occupied'
 UNION SELECT native_session_id FROM activation_attempts
 WHERE owner=? AND state IN ('claimed','running')`, owner, owner)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return false, err
		}
		if !w.local(id) {
			return true, nil
		}
	}
	return false, rows.Err()
}
