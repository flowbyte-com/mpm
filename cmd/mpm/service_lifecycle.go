package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/flowbyte-com/mpm-core/usererror"
)

const (
	schedulerServiceUnit         = "mpm-scheduler.service"
	telemetryServiceUnit         = "mpm-telemetry.service"
	gatewayServiceUnit           = "mpm-gateway.service"
	activationMonitorServiceUnit = "mpm-activation-monitor.service"
)

// serviceContext isolates the host paths and command runner so tests can use
// disposable HOME/XDG_CONFIG_HOME/PATH fixtures without touching live units.
type serviceContext struct {
	exe        string
	configDir  string
	runCommand func(name string, args ...string) (string, int, error)
}

func defaultServiceContext() serviceContext {
	exe, _ := os.Executable()
	configDir, _ := os.UserConfigDir()
	if configDir == "" {
		configDir = filepath.Join(os.Getenv("HOME"), ".config")
	}
	return serviceContext{exe: exe, configDir: configDir, runCommand: runServiceHostCommand}
}

func runServiceHostCommand(name string, args ...string) (string, int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err == nil {
		return text, 0, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return text, exitErr.ExitCode(), nil
	}
	return text, -1, err
}

type serviceState struct {
	Configured bool   `json:"configured"`
	Installed  bool   `json:"installed"`
	Optional   bool   `json:"optional,omitempty"`
	Unit       string `json:"unit,omitempty"`
	Active     bool   `json:"active"`
	Enabled    bool   `json:"enabled"`
	Ready      bool   `json:"ready"`
	Status     string `json:"status"`
	Detail     string `json:"detail,omitempty"`
	Hint       string `json:"hint,omitempty"`
}

type gatewayServiceState struct {
	serviceState
	MCPReady                    *bool  `json:"mcp_ready,omitempty"`
	TunnelConnected             *bool  `json:"tunnel_connected,omitempty"`
	ProcessPID                  *int   `json:"process_pid,omitempty"`
	HealthState                 string `json:"health_state,omitempty"`
	HealthObservation           string `json:"health_observation,omitempty"`
	HealthObservationAgeSeconds *int64 `json:"health_observation_age_seconds,omitempty"`
	HealthObservationReason     string `json:"health_observation_reason,omitempty"`
	HealthObservationSource     string `json:"health_observation_source,omitempty"`
	HealthObservedAt            string `json:"health_observed_at,omitempty"`
	HealthRemediation           string `json:"health_remediation,omitempty"`
}

type remoteBashHelperService struct {
	Configured        bool     `json:"configured"`
	Ready             bool     `json:"ready"`
	UnitName          string   `json:"unit_name,omitempty"`
	UnitPath          string   `json:"unit_path,omitempty"`
	UnitPresent       bool     `json:"unit_present"`
	UnitEnabled       bool     `json:"unit_enabled"`
	ExecutablePath    string   `json:"helper_executable,omitempty"`
	ExecutablePresent bool     `json:"helper_executable_present"`
	ExecutableStale   bool     `json:"helper_executable_stale"`
	PolicyPath        string   `json:"policy_path,omitempty"`
	PolicyPresent     bool     `json:"policy_present"`
	SocketPath        string   `json:"socket_path,omitempty"`
	SocketPresent     bool     `json:"socket_present"`
	Issues            []string `json:"issues,omitempty"`
	Actionable        []string `json:"actionable,omitempty"`
	ProvisionCommand  string   `json:"provision_command,omitempty"`
}

type servicesReport struct {
	Ready             bool                     `json:"ready"`
	Scheduler         serviceState             `json:"scheduler"`
	Gateway           gatewayServiceState      `json:"gateway"`
	Telemetry         serviceState             `json:"telemetry"`
	ActivationMonitor serviceState             `json:"activation_monitor"`
	RemoteBashHelper  *remoteBashHelperService `json:"remote_bash_helper,omitempty"`
}

func (r *servicesReport) computeReady() {
	ready := true
	if !r.Scheduler.Installed || !r.Scheduler.Ready {
		ready = false
	}
	if r.Telemetry.Installed && !r.Telemetry.Ready {
		ready = false
	}
	if r.Gateway.Configured && !r.Gateway.Ready {
		ready = false
	}
	if r.ActivationMonitor.Installed && !r.ActivationMonitor.Ready {
		ready = false
	}
	if r.Gateway.Configured && (!r.ActivationMonitor.Installed || !r.ActivationMonitor.Ready) {
		ready = false
	}
	if r.RemoteBashHelper != nil && r.RemoteBashHelper.Configured && !r.RemoteBashHelper.Ready {
		ready = false
	}
	r.Ready = ready
}

func userUnitPath(configDir, unit string) string {
	return filepath.Join(configDir, "systemd", "user", unit)
}

func unitInstalled(configDir, unit string) bool {
	info, err := os.Stat(userUnitPath(configDir, unit))
	return err == nil && info.Mode().IsRegular()
}

func inspectUserUnitService(ctx serviceContext, name, unit string, optional bool) serviceState {
	st := serviceState{Unit: unit, Optional: optional}
	if !unitInstalled(ctx.configDir, unit) {
		st.Status = "not_installed"
		st.Detail = "unit not installed at " + userUnitPath(ctx.configDir, unit)
		if optional {
			st.Hint = "optional telemetry is not installed; configure/install it only if wanted"
		} else {
			st.Hint = "install the runtime with ./install.sh"
		}
		return st
	}
	st.Installed = true
	st.Configured = true
	activeOut, activeCode, activeErr := ctx.runCommand("systemctl", "--user", "is-active", unit)
	enabledOut, enabledCode, enabledErr := ctx.runCommand("systemctl", "--user", "is-enabled", unit)
	if activeErr != nil || enabledErr != nil {
		st.Status = "unavailable"
		st.Detail = "systemd user manager unavailable: " + firstNonEmpty(
			commandErrText(activeErr, activeOut), commandErrText(enabledErr, enabledOut))
		st.Hint = "run from a login session or enable linger; then run `mpm start`"
		return st
	}
	activeState := strings.TrimSpace(activeOut)
	st.Active = activeCode == 0 && activeState == "active"
	enabledState := strings.TrimSpace(enabledOut)
	st.Enabled = enabledCode == 0 && strings.HasPrefix(enabledState, "enabled")
	if st.Active {
		st.Ready = true
		st.Status = "ready"
		st.Detail = "active"
		if !st.Enabled {
			st.Hint = "run `mpm start` to enable it for reboot/login recovery"
		}
		return st
	}
	st.Status = activeState
	if st.Status == "" {
		st.Status = "inactive"
	}
	st.Detail = "unit is " + st.Status
	if !st.Enabled {
		st.Hint = "run `mpm start` (enables and starts the installed unit)"
	} else {
		st.Hint = "run `mpm start` or `mpm " + name + " start`"
	}
	return st
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return "command failed"
}

func commandErrText(err error, out string) string {
	if err != nil {
		if strings.TrimSpace(out) != "" {
			return fmt.Sprintf("%v: %s", err, strings.TrimSpace(out))
		}
		return err.Error()
	}
	return out
}

type gatewayStatusEnvelope struct {
	UnitActive                  interface{}              `json:"unit_active"`
	ProcessPID                  *int                     `json:"process_pid"`
	MCPReady                    *bool                    `json:"mcp_ready"`
	TunnelConnected             *bool                    `json:"tunnel_connected"`
	HealthState                 string                   `json:"health_state"`
	HealthObservation           string                   `json:"health_observation"`
	HealthObservationAgeSeconds *int64                   `json:"health_observation_age_seconds"`
	HealthObservationReason     string                   `json:"health_observation_reason"`
	HealthObservationSource     string                   `json:"health_observation_source"`
	HealthObservedAt            string                   `json:"health_observed_at"`
	HealthRemediation           string                   `json:"health_remediation"`
	Helper                      *remoteBashHelperService `json:"helper"`
}

func (ctx serviceContext) gatewayBinary() (string, error) {
	if strings.TrimSpace(ctx.exe) == "" {
		return "", fmt.Errorf("running mpm executable path is unavailable")
	}
	return siblingBinaryFrom(ctx.exe, "mpm-gateway")
}

func inspectGatewayService(ctx serviceContext) (gatewayServiceState, *remoteBashHelperService) {
	st := gatewayServiceState{serviceState: serviceState{Unit: gatewayServiceUnit}}
	configPath := filepath.Join(ctx.configDir, "mpm", "gateway", "gateway.json")
	if info, err := os.Stat(configPath); err != nil || !info.Mode().IsRegular() {
		st.Status = "not_configured"
		st.Detail = "gateway config not present at " + configPath
		st.Hint = "run `mpm gateway setup` only if the gateway is wanted"
		return st, nil
	}
	st.Configured = true
	st.Installed = unitInstalled(ctx.configDir, gatewayServiceUnit)
	gw, err := ctx.gatewayBinary()
	if err != nil {
		st.Status = "unavailable"
		st.Detail = err.Error()
		st.Hint = "reinstall the runtime bundle so mpm-gateway sits beside mpm"
		return st, nil
	}
	out, code, runErr := ctx.runCommand(gw, "status", "--json")
	if runErr != nil {
		st.Status = "unavailable"
		st.Detail = "gateway status unavailable: " + commandErrText(runErr, out)
		st.Hint = "check `mpm gateway doctor` and the runtime bundle"
		return st, nil
	}
	if code != 0 {
		st.Status = "unavailable"
		st.Detail = "gateway status failed: " + strings.TrimSpace(out)
		st.Hint = "run `mpm gateway doctor`"
		return st, nil
	}
	var doc gatewayStatusEnvelope
	if err := json.Unmarshal([]byte(out), &doc); err != nil {
		st.Status = "unavailable"
		st.Detail = "gateway status returned invalid JSON: " + err.Error()
		st.Hint = "check the installed mpm-gateway release"
		return st, nil
	}
	st.MCPReady = doc.MCPReady
	st.TunnelConnected = doc.TunnelConnected
	st.ProcessPID = doc.ProcessPID
	st.HealthState = doc.HealthState
	st.HealthObservation = doc.HealthObservation
	st.HealthObservationAgeSeconds = doc.HealthObservationAgeSeconds
	st.HealthObservationReason = doc.HealthObservationReason
	st.HealthObservationSource = doc.HealthObservationSource
	st.HealthObservedAt = doc.HealthObservedAt
	st.HealthRemediation = doc.HealthRemediation
	if st.HealthState == "" {
		st.HealthState = "unknown"
	}
	activeState := ""
	if s, ok := doc.UnitActive.(string); ok {
		activeState = strings.TrimSpace(s)
	}
	st.Active = activeState == "active"
	if st.Active {
		st.Installed = true
	}
	st.Ready = st.Active && doc.MCPReady != nil && *doc.MCPReady
	mcp := "unknown"
	if doc.MCPReady != nil {
		mcp = fmt.Sprintf("%v", *doc.MCPReady)
	}
	tunnel := "unknown"
	if doc.TunnelConnected != nil {
		tunnel = fmt.Sprintf("%v", *doc.TunnelConnected)
	}
	pid := "unknown"
	if doc.ProcessPID != nil {
		pid = fmt.Sprintf("%d", *doc.ProcessPID)
	}
	age := "unknown"
	if doc.HealthObservationAgeSeconds != nil {
		age = fmt.Sprintf("%ds", *doc.HealthObservationAgeSeconds)
	}
	switch {
	case st.Ready:
		st.Status = "ready"
		st.Detail = fmt.Sprintf("unit_active=%s mcp_ready=%s tunnel_connected=%s health_state=%s observation_age=%s pid=%s",
			activeState, mcp, tunnel, st.HealthState, age, pid)
	case st.Active:
		st.Status = "active_not_ready"
		st.Detail = fmt.Sprintf("unit_active=%s mcp_ready=%s tunnel_connected=%s health_state=%s observation_age=%s pid=%s",
			activeState, mcp, tunnel, st.HealthState, age, pid)
		st.Hint = "readiness record is missing or stale; run `mpm gateway restart` or `mpm start`"
	default:
		st.Status = activeState
		if st.Status == "" {
			st.Status = "inactive"
		}
		st.Detail = fmt.Sprintf("unit_active=%s mcp_ready=%s tunnel_connected=%s health_state=%s health=%s",
			activeState, mcp, tunnel, st.HealthState, doc.HealthObservation)
		st.Hint = "run `mpm start` or `mpm gateway start`"
	}
	var helper *remoteBashHelperService
	if doc.Helper != nil && doc.Helper.Configured {
		helper = doc.Helper
		if len(helper.Actionable) == 0 && !helper.Ready && helper.ProvisionCommand != "" {
			helper.Actionable = []string{helper.ProvisionCommand}
		}
	}
	return st, helper
}

func collectServices(ctx serviceContext) servicesReport {
	report := servicesReport{
		Scheduler: inspectUserUnitService(ctx, "scheduler", schedulerServiceUnit, false),
		Telemetry: inspectUserUnitService(ctx, "telemetry", telemetryServiceUnit, true),
	}
	gateway, helper := inspectGatewayService(ctx)
	report.Gateway = gateway
	report.RemoteBashHelper = helper
	monitor := inspectUserUnitService(ctx, "activation monitor", activationMonitorServiceUnit, !gateway.Configured)
	switch monitor.Status {
	case "not_installed":
		if gateway.Configured {
			monitor.Optional = false
			monitor.Hint = "auto-starts with the gateway; run `mpm start` or `mpm gateway start`"
		} else {
			monitor.Hint = "auto-starts with the gateway; not configured yet"
		}
	case "inactive", "active_not_ready", "unavailable":
		if gateway.Configured {
			monitor.Hint = "run `mpm start` or `mpm gateway start` to start/restart it with the gateway"
		} else {
			monitor.Hint = "run `mpm start`"
		}
	}
	report.ActivationMonitor = monitor
	report.computeReady()
	return report
}

type startServiceResult struct {
	Success  bool           `json:"success"`
	Services servicesReport `json:"services"`
	Actions  []string       `json:"actions,omitempty"`
	Errors   []string       `json:"errors,omitempty"`
}

func runUnitEnableStart(ctx serviceContext, unit string, actions *[]string, errs *[]string) {
	enableOut, enableCode, enableErr := ctx.runCommand("systemctl", "--user", "enable", unit)
	if enableErr != nil || enableCode != 0 {
		*errs = append(*errs, fmt.Sprintf("systemctl --user enable %s failed: %s", unit, commandErrText(enableErr, enableOut)))
	} else {
		*actions = append(*actions, "enabled "+unit)
	}
	startOut, startCode, startErr := ctx.runCommand("systemctl", "--user", "start", unit)
	if startErr != nil || startCode != 0 {
		*errs = append(*errs, fmt.Sprintf("systemctl --user start %s failed: %s", unit, commandErrText(startErr, startOut)))
	} else {
		*actions = append(*actions, "started "+unit)
	}
}

func startConfiguredServices(ctx serviceContext) startServiceResult {
	initial := collectServices(ctx)
	res := startServiceResult{Actions: []string{}, Errors: []string{}}

	if initial.Scheduler.Installed {
		runUnitEnableStart(ctx, schedulerServiceUnit, &res.Actions, &res.Errors)
	}
	if initial.Telemetry.Installed {
		runUnitEnableStart(ctx, telemetryServiceUnit, &res.Actions, &res.Errors)
	}
	if initial.ActivationMonitor.Installed && !initial.Gateway.Configured {
		runUnitEnableStart(ctx, activationMonitorServiceUnit, &res.Actions, &res.Errors)
	}
	if initial.Gateway.Configured {
		if gw, err := ctx.gatewayBinary(); err != nil {
			res.Errors = append(res.Errors, "gateway: "+err.Error())
		} else {
			verb := "start"
			if initial.Gateway.Active && !initial.Gateway.Ready {
				verb = "restart"
			}
			out, code, runErr := ctx.runCommand(gw, verb, "--json")
			if runErr != nil || code != 0 {
				msg := strings.TrimSpace(out)
				if runErr != nil {
					msg = commandErrText(runErr, out)
				}
				res.Errors = append(res.Errors, fmt.Sprintf("gateway %s failed: %s", verb, msg))
			} else {
				res.Actions = append(res.Actions, "gateway "+verb)
			}
		}
	}
	final := collectServices(ctx)
	res.Services = final
	if (final.Gateway.Configured || final.ActivationMonitor.Installed) && !final.ActivationMonitor.Ready {
		detail := final.ActivationMonitor.Detail
		if detail == "" {
			detail = final.ActivationMonitor.Status
		}
		hint := final.ActivationMonitor.Hint
		res.Errors = append(res.Errors, fmt.Sprintf("activation monitor not ready: %s%s", detail, serviceHintSuffix(hint)))
	}
	if final.RemoteBashHelper != nil && final.RemoteBashHelper.Configured && !final.RemoteBashHelper.Ready {
		detail := strings.Join(final.RemoteBashHelper.Issues, "; ")
		hint := strings.Join(final.RemoteBashHelper.Actionable, "; ")
		if hint == "" {
			hint = final.RemoteBashHelper.ProvisionCommand
		}
		res.Errors = append(res.Errors, fmt.Sprintf("remote-bash helper not ready: %s remediate explicitly as root: %s", detail, hint))
	}
	res.Success = final.Ready && len(res.Errors) == 0
	return res
}

func serviceStateLabel(st serviceState) string {
	switch st.Status {
	case "ready":
		return "ready (active)"
	case "active_not_ready":
		return "active but not ready"
	case "not_installed":
		if st.Optional {
			return "optional, not installed"
		}
		return "not installed"
	case "not_configured":
		return "not configured"
	case "unavailable":
		return "unavailable"
	case "inactive":
		return "inactive"
	default:
		return st.Status
	}
}

// gatewayServiceLabel renders the gateway service state together with the
// distinct tunnel health observation, age and reason so human `mpm status` /
// `mpm start` output never collapses stale or missing evidence into a
// definite disconnect.
func gatewayServiceLabel(g gatewayServiceState) string {
	label := serviceStateLabel(g.serviceState)
	if !g.Configured || g.HealthState == "" {
		return label
	}
	parts := []string{"tunnel=" + g.HealthState}
	if g.HealthObservationAgeSeconds != nil {
		parts = append(parts, fmt.Sprintf("observation_age=%ds", *g.HealthObservationAgeSeconds))
	}
	if g.HealthObservationReason != "" {
		parts = append(parts, "reason="+g.HealthObservationReason)
	}
	label += " (" + strings.Join(parts, ", ") + ")"
	if g.HealthRemediation != "" && g.HealthState != "observed_connected" {
		label += "; " + g.HealthRemediation
	}
	return label
}

func remoteBashHelperLabel(h *remoteBashHelperService) string {
	if h == nil || !h.Configured {
		return "not configured"
	}
	if h.Ready {
		return "ready"
	}
	return "blocked"
}

func writeServicesText(out *os.File, report servicesReport, actions, errs []string) {
	fmt.Fprintln(out, "Services")
	fmt.Fprintf(out, "  scheduler    %s%s\n", serviceStateLabel(report.Scheduler), serviceHintSuffix(report.Scheduler.Hint))
	fmt.Fprintf(out, "  gateway      %s%s\n", gatewayServiceLabel(report.Gateway), serviceHintSuffix(report.Gateway.Hint))
	fmt.Fprintf(out, "  telemetry    %s%s\n", serviceStateLabel(report.Telemetry), serviceHintSuffix(report.Telemetry.Hint))
	fmt.Fprintf(out, "  monitor      %s%s\n", serviceStateLabel(report.ActivationMonitor), serviceHintSuffix(report.ActivationMonitor.Hint))
	if report.RemoteBashHelper != nil && report.RemoteBashHelper.Configured {
		fmt.Fprintf(out, "  remote-bash  %s\n", remoteBashHelperLabel(report.RemoteBashHelper))
		for _, issue := range report.RemoteBashHelper.Issues {
			fmt.Fprintf(out, "    issue: %s\n", issue)
		}
		for _, hint := range report.RemoteBashHelper.Actionable {
			fmt.Fprintf(out, "    fix:   %s\n", hint)
		}
	} else {
		fmt.Fprintf(out, "  remote-bash  optional, not configured\n")
	}
	for _, a := range actions {
		fmt.Fprintf(out, "  action: %s\n", a)
	}
	for _, e := range errs {
		fmt.Fprintf(out, "  error:  %s\n", e)
	}
}

func serviceHintSuffix(hint string) string {
	if strings.TrimSpace(hint) == "" {
		return ""
	}
	return " — " + hint
}

func printStartHelp() int {
	fmt.Println("Usage: mpm start [--json|-j]")
	fmt.Println("Recover/start configured MPM services using existing systemd units (no new supervisor).")
	fmt.Println("  - ensures installed mpm-scheduler/mpm-telemetry user units are enabled and started")
	fmt.Println("  - starts/recovers the configured gateway through `mpm gateway start` (or restart when active but not ready)")
	fmt.Println("  - includes the read-only background activation monitor auto-started/controlled with the gateway")
	fmt.Println("  - reports missing/stale privileged remote-bash helper diagnostics with explicit root remediation; never escalates privilege")
	fmt.Println("  - leaves optional telemetry absent if not installed")
	return 0
}

func handleStart(args []string) int {
	for _, a := range args {
		if a == "help" || a == "-h" || a == "--help" {
			return printStartHelp()
		}
	}
	jsonOut := false
	for _, a := range args {
		switch a {
		case "--json", "-j":
			jsonOut = true
		case "--":
			// no positional arguments are accepted
			continue
		default:
			usererror.Error("mpm start: unknown argument %q (usage: mpm start [--json|-j])", a)
			return 1
		}
	}
	ctx := defaultServiceContext()
	res := startConfiguredServices(ctx)
	if jsonOut {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(res); err != nil {
			return usererror.Error("json encode failed: %v", err)
		}
		if !res.Success {
			return 1
		}
		return 0
	}
	writeServicesText(os.Stdout, res.Services, res.Actions, res.Errors)
	if res.Success {
		fmt.Println("start: configured services ready")
		return 0
	}
	fmt.Println("start: not all configured services are ready")
	return 1
}
