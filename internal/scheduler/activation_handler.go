// activation_handler.go — RCN-003B3 scheduler-owned activation tick handler.
//
// This is a thin scheduler wrapper around core.RunActivationScheduler. The
// handler is INERT unless the operator explicitly enables it:
//
//	activation.enabled = 0 (default/absent -> off)
//
// When enabled, the production OpenCode launcher is built from the fixed
// operator configuration file (MPM_ACTIVATION_LAUNCH_CONFIG or
// <MPM data root>/activation-launch.json, see core/activationlaunch). A
// missing or invalid config is a fail-closed fault and the handler claims
// nothing. The handler reads its bounded limits from system_config on every
// tick (with env fallback via GetConfigInt):
//
//	activation.enabled                 0 = off (DEFAULT)
//	activation.max_inflight            default 1
//	activation.min_interval_seconds    default 60
//	activation.max_queue               default 50
//	activation.expires_at              durable UTC expiry (0 = legacy none)
//	activation.unlimited_launches      1 = explicit no cumulative count cap
//	                                   within a finite expiry window
//
// The configured target keys are the activation target set; absent or
// invalid config means no target is allowed. A fault is logged and
// swallowed like the other scheduler tick handlers; one broken activation
// configuration cannot stop the scheduler's other work.
package scheduler

import (
	"context"
	"log/slog"
	"time"

	core "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/activationlaunch"
)

const (
	ActivationEnabledKey          = activationlaunch.ConfigKeyEnabled
	ActivationMaxInflightKey      = activationlaunch.ConfigKeyMaxInflight
	ActivationMinIntervalKey      = activationlaunch.ConfigKeyMinIntervalSeconds
	ActivationMaxQueueKey         = activationlaunch.ConfigKeyMaxQueue
	ActivationMaxTotalLaunchesKey = activationlaunch.ConfigKeyMaxTotalLaunches
	defaultActivationMaxInflight  = activationlaunch.DefaultMaxInflight
	defaultActivationMinInterval  = activationlaunch.DefaultMinIntervalSeconds
	defaultActivationMaxQueue     = activationlaunch.DefaultMaxQueue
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

// NewActivationTickHandler constructs the activation handler. Tests may
// inject a controlled launcher; production leaves launcher nil so each
// enabled tick builds the production OpenCode launcher from fixed operator
// configuration and fails closed if that configuration is unavailable.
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

// TickHandler runs a synchronous pass. Daemons use RegisterAgentActivation.
func (h *ActivationTickHandler) TickHandler() func(ctx context.Context) error {
	return h.workerTickHandler(nil)
}

// RegisterAgentActivation connects the daemon to one launch pool. Run joins
// the coordinator first, then its children before closing the database.
func (s *Scheduler) RegisterAgentActivation(h *ActivationTickHandler) {
	s.RegisterActivationHandler(h.workerTickHandler(&s.launches))
}

func (h *ActivationTickHandler) workerTickHandler(workers *core.ActivationWorkers) func(context.Context) error {
	return func(ctx context.Context) error {
		if h == nil || h.dm == nil {
			return nil
		}
		if h.dm.GetConfigInt(ActivationEnabledKey, 0) == 0 {
			// OFF MEANS OFF. Return before reading requests or touching
			// occupancy/launcher state.
			return nil
		}
		workspaces := make(map[string]string)
		launcher := h.launcher
		allowlist := h.allowlist
		var selectionResolver func(target, requestedModel, requestedVariant string) (string, string, error)
		if launcher == nil {
			cfgPath := activationlaunch.DefaultConfigPath()
			cfg, cfgErr := activationlaunch.LoadConfig(cfgPath)
			if cfgErr != nil {
				h.logger.Error("activation handler is enabled but its launcher configuration is unavailable; refusing to claim",
					"config_path", cfgPath, "err", cfgErr)
				return nil
			}
			// Production claiming requires the operator-armed sanitised policy
			// snapshot (written only by `mpm activation arm`). A legacy/manual
			// enabled flag without an arm snapshot, or a live config edited
			// without re-arming, fails closed rather than silently launching
			// under an unauthorised or stale policy.
			armed, present, aerr := activationlaunch.LoadArmedPolicy(h.dm)
			if aerr != nil {
				h.logger.Error("activation handler could not read the armed operator policy; refusing to claim", "err", aerr)
				return nil
			}
			if !present {
				h.logger.Error("activation handler is enabled without an operator-armed policy snapshot; run `mpm activation arm`; refusing to claim")
				return nil
			}
			configMatches, matchErr := activationlaunch.ConfigMatchesArmed(h.dm, cfg, armed)
			if matchErr != nil {
				h.logger.Error("activation handler could not verify the armed operator configuration; refusing to claim", "err", matchErr)
				return nil
			}
			if !configMatches {
				h.logger.Error("activation launch config differs from the armed operator configuration; run `mpm activation arm` to re-arm; refusing to claim",
					"config_path", cfgPath)
				return nil
			}
			pcfg := cfg.Policy()
			selectionResolver = func(target, requestedModel, requestedVariant string) (string, string, error) {
				ch, err := pcfg.ResolveSelection(target, requestedModel, requestedVariant)
				return ch.Model, ch.Variant, err
			}
			prodLauncher, newErr := activationlaunch.NewWithConfigPath(h.dm, cfg, cfgPath)
			if newErr != nil {
				h.logger.Error("activation handler could not initialize its production launcher; refusing to claim",
					"config_path", cfgPath, "err", newErr)
				return nil
			}
			launcher = prodLauncher
			// The narrow configured target keys are the production allowlist.
			allowlist = cfg.TargetNames()
			for name, target := range cfg.Targets {
				workspaces[name] = target.Workspace
			}
		}
		settings, settingsErr := activationlaunch.LoadPilotSettingsChecked(h.dm)
		if settingsErr != nil {
			h.logger.Error("activation handler settings are malformed or ambiguous; refusing to claim", "err", settingsErr)
			return nil
		}
		if !settings.UnlimitedLaunches && settings.MaxTotalLaunches <= 0 {
			h.logger.Error("activation handler is enabled without an explicit bounded lifetime launch budget or time-bound unlimited policy; run `mpm activation arm`; refusing to claim")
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
		if len(allowlist) == 0 {
			allowlist = []string{"alpha", "charlie"}
		}
		opts := core.ActivationSchedulerOptions{
			Workers:            workers,
			Workspaces:         workspaces,
			Owner:              core.ActivationSchedulerOwner,
			MaxInflight:        maxInflight,
			MinLaunchInterval:  time.Duration(minIntervalSec) * time.Second,
			MaxQueue:           maxQueue,
			TargetAllowlist:    allowlist,
			Now:                nowFn,
			Probe:              probe,
			Launcher:           launcher,
			SelectionResolver:  selectionResolver,
			MaxTotalLaunches:   settings.MaxTotalLaunches,
			UnlimitedLaunches:  settings.UnlimitedLaunches,
			ExpiresAt:          settings.ExpiresAt,
			BudgetBaseRequests: settings.BudgetBaseRequests,
			BudgetBaseLaunches: settings.BudgetBaseLaunches,
		}
		report, err := core.RunActivationScheduler(ctx, h.dm, opts)
		if err != nil {
			h.logger.Error("activation handler pass failed", "err", err)
			return nil
		}
		for _, o := range report.Outcomes {
			if o.State != "deferred" {
				continue
			}
			// Actual per-request dispatch deferral with its age, separate
			// from admission limits. Scheduler liveness does not imply
			// dispatch health.
			h.logger.Warn("activation dispatch deferred",
				"target", o.Target,
				"project_id", o.ProjectID,
				"request_ids", o.RequestIDs,
				"reason", o.Reason,
				"age_seconds", o.AgeSeconds)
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
