package main

// cmd/mpm/dashboard_cmds.go — issue #375 unified read-only live dashboard.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	core "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/usererror"
	"github.com/flowbyte-com/mpm/internal/activationmonitor"
	"github.com/flowbyte-com/mpm/internal/dashboard"
	"github.com/flowbyte-com/mpm/internal/safetext"
)

const gatewayDashboardStatusTimeout = 5 * time.Second

type dashboardFlags struct {
	once bool
	json bool
}

func parseDashboardFlags(args []string) (*dashboardFlags, error) {
	f := &dashboardFlags{}
	for _, arg := range args {
		switch arg {
		case "--once":
			f.once = true
		case "--json", "-j":
			f.json = true
		default:
			return nil, fmt.Errorf("unknown argument: %s", arg)
		}
	}
	return f, nil
}

func handleDashboard(args []string) int {
	f, err := parseDashboardFlags(args)
	if err != nil {
		usererror.Error("mpm dashboard: %v", err)
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if f.once {
		snap := buildDashboardSnapshotOnce(ctx)
		if f.json {
			if err := dashboard.RenderJSON(os.Stdout, snap); err != nil {
				usererror.Error("mpm dashboard: %v", err)
				return 1
			}
			return 0
		}
		fmt.Fprintln(os.Stdout, dashboard.RenderSnapshot(snap, 0, 0))
		return 0
	}
	if f.json {
		return runDashboardJSONLive(ctx)
	}
	if !isatty(os.Stdout) || !isatty(os.Stdin) {
		// Non-interactive without --once: emit one bounded frame and exit.
		snap := buildDashboardSnapshotOnce(ctx)
		fmt.Fprintln(os.Stdout, dashboard.RenderSnapshot(snap, 0, 0))
		return 0
	}
	return runDashboardTUI(ctx)
}

func dashboardMonitorOptions() activationmonitor.Options {
	opts := activationmonitor.Options{Now: time.Now}
	if reader := newActivationMonitorRuntimeReader(); reader != nil {
		opts.OutputReader = reader
		opts.TelemetryReader = reader
	}
	return opts
}

func newDashboardCollector() *dashboard.Collector {
	return dashboard.NewCollector(dashboard.CollectorOptions{
		Now:                time.Now,
		SchedulerStatePath: schedulerStatePath(),
		ObserverLockState:  activationmonitor.ObserverLockActive,
		OpenDB: func() (core.CoreDB, error) {
			dm, err := getDBReadOnly()
			if err != nil {
				return nil, err
			}
			return dm, nil
		},
		GatewayStatus: readGatewayDashboardStatus,
	})
}

func buildDashboardSnapshotOnce(ctx context.Context) dashboard.Snapshot {
	collector := newDashboardCollector()
	input := dashboard.MonitorInput{}
	ro, err := getDBReadOnly()
	if err != nil {
		input.Err = err
	} else if ro == nil {
		input.Err = errors.New("database unavailable")
	} else {
		mon, merr := activationmonitor.New(ro, dashboardMonitorOptions())
		if merr != nil {
			_ = ro.Close()
			input.Err = merr
		} else {
			u, rerr := mon.Refresh(ctx)
			if rerr != nil {
				input.Err = rerr
			} else {
				input.Update = &u
			}
			_ = mon.Close()
		}
	}
	return collector.Build(ctx, input)
}

func newDashboardLiveRunner() (*dashboard.Runner, func()) {
	runner := &dashboard.Runner{
		Collector:       newDashboardCollector(),
		RefreshInterval: dashboard.DefaultRefreshInterval,
		ErrOut:          os.Stderr,
	}
	ro, err := getDBReadOnly()
	if err != nil || ro == nil {
		if err == nil {
			err = errors.New("database unavailable")
		}
		runner.MonitorErr = err
		return runner, func() {}
	}
	opts := dashboardMonitorOptions()
	opts.ReopenDB = func() (core.CoreDB, error) {
		dm, rerr := getDBReadOnly()
		if rerr != nil {
			return nil, rerr
		}
		return dm, nil
	}
	mon, err := activationmonitor.New(ro, opts)
	if err != nil {
		_ = ro.Close()
		runner.MonitorErr = err
		return runner, func() {}
	}
	watcher, err := activationmonitor.NewInotifyWatcher(ro.DBPath())
	if err != nil {
		_ = mon.Close()
		runner.MonitorErr = err
		return runner, func() {}
	}
	runner.Monitor = mon
	runner.Source = watcher
	return runner, func() { _ = mon.Close() }
}

func runDashboardJSONLive(ctx context.Context) int {
	runner, cleanup := newDashboardLiveRunner()
	defer cleanup()
	err := runner.Run(ctx, func(s dashboard.Snapshot) error {
		return dashboard.RenderJSON(os.Stdout, s)
	})
	if err != nil && ctx.Err() == nil && !errors.Is(err, context.Canceled) {
		usererror.Error("mpm dashboard: %v", err)
		return 1
	}
	return 0
}

func runDashboardTUI(ctx context.Context) int {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	runner, cleanup := newDashboardLiveRunner()
	defer cleanup()

	updates := make(chan dashboard.Snapshot, 1)
	runnerDone := make(chan error, 1)
	go func() {
		runnerDone <- runner.Run(runCtx, func(s dashboard.Snapshot) error {
			select {
			case updates <- s:
			case <-runCtx.Done():
				return nil
			}
			return nil
		})
		close(updates)
	}()

	model := dashboard.NewModel(updates, runCtx, dashboard.ModelOptions{})
	prog := tea.NewProgram(model, tea.WithAltScreen(), tea.WithContext(runCtx))
	_, runErr := prog.Run()
	cancel()
	runnerErr := <-runnerDone

	if runErr != nil && !errors.Is(runErr, tea.ErrProgramKilled) && !errors.Is(runErr, context.Canceled) {
		usererror.Error("mpm dashboard: %v", runErr)
		return 1
	}
	if runnerErr != nil && !errors.Is(runnerErr, context.Canceled) && ctx.Err() == nil {
		usererror.Error("mpm dashboard: %v", runnerErr)
		return 1
	}
	return 0
}

func readGatewayDashboardStatus(ctx context.Context) dashboard.GatewayView {
	unavailable := func(detail string) dashboard.GatewayView {
		clean, _, _ := safetext.SanitizeLine(detail, 240)
		return dashboard.GatewayView{
			Status:       dashboard.StateUnavailable,
			Service:      dashboard.GatewayServiceUnavailable,
			Connectivity: dashboard.GatewayConnectivityUnavailable,
			Readiness:    dashboard.GatewayReadinessUnavailable,
			Detail:       clean,
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return unavailable("gateway status unavailable: cannot determine mpm executable path")
	}
	path, err := resolveGatewayExecutable(exe, []string{"status", "--json"})
	if err != nil {
		return unavailable(sanitizeDashboardText("gateway status provider unavailable: "+err.Error(), 240))
	}
	statusCtx, cancel := context.WithTimeout(ctx, gatewayDashboardStatusTimeout)
	defer cancel()
	cmd := exec.CommandContext(statusCtx, path, "status", "--json")
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(statusCtx.Err(), context.DeadlineExceeded) {
			return unavailable("gateway status command timed out")
		}
		if msg := sanitizeDashboardText(stderr.String(), 160); msg != "" {
			return unavailable("gateway status command failed: " + msg)
		}
		return unavailable("gateway status command failed")
	}
	return mapGatewayStatusOutput(stdout.Bytes())
}

// mapGatewayStatusOutput maps the existing sanitised gateway status JSON
// object onto explicit dashboard states. It never copies arbitrary fields.
func mapGatewayStatusOutput(raw []byte) dashboard.GatewayView {
	unknown := func(detail string) dashboard.GatewayView {
		clean, _, _ := safetext.SanitizeLine(detail, 240)
		return dashboard.GatewayView{
			Status:       dashboard.StateUnknown,
			Service:      dashboard.GatewayServiceUnknown,
			Connectivity: dashboard.GatewayConnectivityUnknown,
			Readiness:    dashboard.GatewayReadinessUnknown,
			Detail:       clean,
		}
	}
	var doc struct {
		UnitActive                  *string `json:"unit_active"`
		MCPReady                    *bool   `json:"mcp_ready"`
		TunnelConnected             *bool   `json:"tunnel_connected"`
		HealthState                 *string `json:"health_state"`
		HealthObservation           *string `json:"health_observation"`
		HealthObservationAgeSeconds *int64  `json:"health_observation_age_seconds"`
		HealthObservationReason     *string `json:"health_observation_reason"`
		HealthObservationSource     *string `json:"health_observation_source"`
		HealthObservedAt            *string `json:"health_observed_at"`
		HealthRemediation           *string `json:"health_remediation"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return unknown("gateway status output is not valid JSON")
	}
	view := dashboard.GatewayView{
		Service:      dashboard.GatewayServiceUnknown,
		Connectivity: dashboard.GatewayConnectivityUnknown,
		Readiness:    dashboard.GatewayReadinessUnknown,
	}
	if doc.UnitActive != nil {
		raw := strings.ToLower(strings.TrimSpace(*doc.UnitActive))
		switch raw {
		case "active", "inactive", "failed":
			view.Service = raw
		case "":
			view.Service = dashboard.GatewayServiceUnknown
		default:
			view.Service = dashboard.GatewayServiceUnknown
		}
	}
	if doc.MCPReady != nil {
		if *doc.MCPReady {
			view.Readiness = dashboard.GatewayReadinessReady
		} else {
			view.Readiness = dashboard.GatewayReadinessNotReady
		}
	}
	healthState := ""
	if doc.HealthState != nil {
		healthState = strings.ToLower(strings.TrimSpace(*doc.HealthState))
		view.HealthState = sanitizeDashboardText(healthState, 32)
	}
	switch healthState {
	case "observed_connected":
		view.Connectivity = dashboard.GatewayConnectivityConnected
	case "observed_disconnected":
		view.Connectivity = dashboard.GatewayConnectivityDisconnected
	case "stale":
		view.Connectivity = dashboard.GatewayConnectivityStale
	case "unknown":
		view.Connectivity = dashboard.GatewayConnectivityUnknown
	case "unavailable":
		view.Connectivity = dashboard.GatewayConnectivityUnavailable
	case "":
		// Legacy provider fallback: true is positive evidence, but a false
		// boolean without an explicit observed_disconnected health_state is
		// not enough to claim a current disconnect.
		if doc.TunnelConnected != nil && *doc.TunnelConnected {
			view.Connectivity = dashboard.GatewayConnectivityConnected
		} else {
			view.Connectivity = dashboard.GatewayConnectivityUnknown
		}
	default:
		view.Connectivity = dashboard.GatewayConnectivityUnknown
	}
	if doc.HealthObservation != nil {
		view.HealthObservation = sanitizeDashboardText(*doc.HealthObservation, 160)
	}
	if doc.HealthObservationAgeSeconds != nil {
		v := *doc.HealthObservationAgeSeconds
		view.HealthObservationAgeSeconds = &v
	}
	if doc.HealthObservationReason != nil {
		view.HealthObservationReason = sanitizeDashboardText(*doc.HealthObservationReason, 160)
	}
	if doc.HealthObservationSource != nil {
		view.HealthObservationSource = sanitizeDashboardText(*doc.HealthObservationSource, 64)
	}
	if doc.HealthObservedAt != nil {
		view.HealthObservedAt = sanitizeDashboardText(*doc.HealthObservedAt, 64)
	}
	if doc.HealthRemediation != nil {
		view.HealthRemediation = sanitizeDashboardText(*doc.HealthRemediation, 200)
	}
	detail := func(base, remediation string) string {
		if remediation != "" {
			base += "; " + remediation
		}
		return sanitizeDashboardText(base, 240)
	}
	switch view.Service {
	case dashboard.GatewayServiceInactive:
		view.Status = dashboard.StateInactive
		view.Detail = "gateway service is inactive"
	case dashboard.GatewayServiceFailed:
		view.Status = dashboard.StateUnhealthy
		view.Detail = "gateway service is failed"
	case dashboard.GatewayServiceActive:
		switch {
		case view.Readiness == dashboard.GatewayReadinessNotReady:
			view.Status = dashboard.StateUnhealthy
			view.Detail = "gateway service is active but MCP readiness is not ready"
		case view.Connectivity == dashboard.GatewayConnectivityDisconnected:
			view.Status = dashboard.StateUnhealthy
			view.Detail = detail("gateway service is active but tunnel connectivity is observed disconnected", view.HealthRemediation)
		case view.Readiness == dashboard.GatewayReadinessReady && view.Connectivity == dashboard.GatewayConnectivityConnected:
			view.Status = dashboard.StateHealthy
		case view.Connectivity == dashboard.GatewayConnectivityStale:
			view.Status = dashboard.StateDegraded
			view.Detail = detail("gateway service is active but tunnel connectivity observation is stale (not observed disconnected)", view.HealthRemediation)
		case view.Connectivity == dashboard.GatewayConnectivityUnavailable:
			view.Status = dashboard.StateDegraded
			view.Detail = detail("gateway service is active but tunnel connectivity observation is unavailable (not observed disconnected)", view.HealthRemediation)
		case view.Connectivity == dashboard.GatewayConnectivityUnknown:
			view.Status = dashboard.StateDegraded
			view.Detail = detail("gateway service is active but tunnel connectivity is unknown (not observed disconnected)", view.HealthRemediation)
		default:
			view.Status = dashboard.StateDegraded
			view.Detail = "gateway service is active but readiness or connectivity is unknown"
		}
	default:
		view.Status = dashboard.StateUnknown
		view.Detail = "gateway service state is unknown"
	}
	return view
}

func sanitizeDashboardText(raw string, maxBytes int) string {
	clean, _, _ := safetext.SanitizeLine(raw, maxBytes)
	return clean
}

func printDashboardHelp() int {
	fmt.Println(`mpm dashboard — read-only unified live view of the MPM runtime

  mpm dashboard            live terminal dashboard (TTY); emits one frame and
                           exits when stdout/stdin is not a terminal
  mpm dashboard --once     render one bounded snapshot and exit
  mpm dashboard --json     stream one JSON snapshot per update (live)
  mpm dashboard --once --json
                           emit one structured JSON snapshot and exit

The dashboard is strictly read-only: it never manages service lifecycles,
mutates activation state, or reads/acknowledges correspondence bodies. It
composes the existing activation monitor (event-driven), gateway status
provider, scheduler heartbeat and activation budget/ledger status.

Sections: gateway service/connectivity/readiness; scheduler and activation
monitor health; running agents; current assignments; queued activations;
activation budget (expiry, time remaining, optional unlimited-count and
concurrency utilisation); recent terminal sessions with
available structured failure reasons; outstanding Omega correspondence
(metadata only).

States are explicit: healthy, degraded, unhealthy, inactive, unknown,
unavailable (and exhausted for an armed lifetime budget).`)
	return 0
}
