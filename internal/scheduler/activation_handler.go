// activation_handler.go — RCN-003B3 scheduler-owned activation tick handler.
//
// This is a thin scheduler wrapper around core.RunActivationScheduler. The
// handler is INERT unless the operator explicitly enables it:
//
//	activation.enabled = 0 (default/absent -> off)
//
// Even when enabled, this slice ships NO production launcher: a missing
// launcher is a fail-closed fault and the handler claims nothing. Controlled
// launch and end-to-end enablement are subsequent slices. The handler reads
// its bounded limits from system_config on every tick (with env fallback via
// GetConfigInt):
//
//	activation.enabled                 0 = off (DEFAULT)
//	activation.max_inflight            default 1
//	activation.min_interval_seconds    default 60
//	activation.max_queue               default 50
//
// A fault is logged and swallowed like the other scheduler tick handlers;
// one broken activation configuration cannot stop the scheduler's other work.
package scheduler

import (
	"context"
	"log/slog"
	"time"

	core "github.com/flowbyte-com/mpm-core"
)

const (
	ActivationEnabledKey         = "activation.enabled"
	ActivationMaxInflightKey     = "activation.max_inflight"
	ActivationMinIntervalKey     = "activation.min_interval_seconds"
	ActivationMaxQueueKey        = "activation.max_queue"
	defaultActivationMaxInflight = 1
	defaultActivationMinInterval = 60
	defaultActivationMaxQueue    = 50
)

// ActivationTickHandler runs one bounded activation handler pass per tick
// when enabled.
type ActivationTickHandler struct {
	dm        *core.DatabaseManager
	logger    *slog.Logger
	launcher  core.ActivationLauncher
	probe     core.OccupancySessionProbe
	now       func() time.Time
	allowlist []string
}

// NewActivationTickHandler constructs the activation handler. It has no
// launcher in this slice, so enabling the config without a subsequent
// controlled-launch slice still fails closed.
func NewActivationTickHandler(dm *core.DatabaseManager, logger *slog.Logger) *ActivationTickHandler {
	if logger == nil {
		logger = slog.Default()
	}
	return &ActivationTickHandler{
		dm:        dm,
		logger:    logger,
		probe:     core.DefaultOccupancySessionProbe(),
		now:       time.Now,
		allowlist: []string{"alpha", "charlie"},
	}
}

// TickHandler returns the function suitable for Scheduler.RegisterTickHandler.
func (h *ActivationTickHandler) TickHandler() func(ctx context.Context) error {
	return func(ctx context.Context) error {
		if h == nil || h.dm == nil {
			return nil
		}
		if h.dm.GetConfigInt(ActivationEnabledKey, 0) == 0 {
			// OFF MEANS OFF. Return before reading requests or touching
			// occupancy/launcher state.
			return nil
		}
		if h.launcher == nil {
			h.logger.Error("activation handler is enabled but no launcher is configured; refusing to claim",
				"reason", "controlled launch is not wired in this slice")
			return nil
		}
		maxInflight := h.dm.GetConfigInt(ActivationMaxInflightKey, defaultActivationMaxInflight)
		if maxInflight < 1 {
			maxInflight = defaultActivationMaxInflight
		}
		minIntervalSec := h.dm.GetConfigInt(ActivationMinIntervalKey, defaultActivationMinInterval)
		if minIntervalSec < 0 {
			minIntervalSec = defaultActivationMinInterval
		}
		maxQueue := h.dm.GetConfigInt(ActivationMaxQueueKey, defaultActivationMaxQueue)
		if maxQueue < 1 {
			maxQueue = defaultActivationMaxQueue
		}
		nowFn := h.now
		if nowFn == nil {
			nowFn = time.Now
		}
		probe := h.probe
		if probe == nil {
			probe = core.DefaultOccupancySessionProbe()
		}
		allowlist := h.allowlist
		if len(allowlist) == 0 {
			allowlist = []string{"alpha", "charlie"}
		}
		opts := core.ActivationSchedulerOptions{
			Owner:             core.ActivationSchedulerOwner,
			MaxInflight:       maxInflight,
			MinLaunchInterval: time.Duration(minIntervalSec) * time.Second,
			MaxQueue:          maxQueue,
			TargetAllowlist:   allowlist,
			Now:               nowFn,
			Probe:             probe,
			Launcher:          h.launcher,
		}
		report, err := core.RunActivationScheduler(ctx, h.dm, opts)
		if err != nil {
			h.logger.Error("activation handler pass failed", "err", err)
			return nil
		}
		if report.Claimed > 0 || report.Reconciled > 0 || report.Deferred > 0 ||
			report.Unavailable > 0 || report.Stale > 0 || report.Failed > 0 ||
			report.Succeeded > 0 || report.Running > 0 {
			h.logger.Info("activation handler pass finished",
				"claimed", report.Claimed,
				"launched", report.Launched,
				"running", report.Running,
				"succeeded", report.Succeeded,
				"failed", report.Failed,
				"stale", report.Stale,
				"unavailable", report.Unavailable,
				"deferred", report.Deferred,
				"reconciled", report.Reconciled)
		}
		return nil
	}
}
