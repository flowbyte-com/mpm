package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type fakeServiceHost struct {
	configDir   string
	exe         string
	gatewayExe  string
	unitDir     string
	calls       []string
	active      map[string]bool
	gatewayOK   bool
	helperReady bool
	gatewayOut  string
}

func newFakeServiceHost(t *testing.T) *fakeServiceHost {
	t.Helper()
	base := t.TempDir()
	configDir := filepath.Join(base, "config")
	binDir := filepath.Join(base, "bin")
	unitDir := filepath.Join(configDir, "systemd", "user")
	for _, d := range []string{unitDir, binDir, filepath.Join(configDir, "mpm", "gateway")} {
		if err := os.MkdirAll(d, 0755); err != nil {
			t.Fatal(err)
		}
	}
	exe := filepath.Join(binDir, "mpm")
	gatewayExe := filepath.Join(binDir, "mpm-gateway")
	for _, p := range []string{exe, gatewayExe} {
		if err := os.WriteFile(p, []byte("#!/bin/sh\nexit 0\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(configDir, "mpm", "gateway", "gateway.json"), []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	h := &fakeServiceHost{
		configDir: configDir, exe: exe, gatewayExe: gatewayExe, unitDir: unitDir,
		active: map[string]bool{}, gatewayOK: false, helperReady: true,
	}
	h.gatewayOut = h.gatewayStatusJSON()
	return h
}

func (h *fakeServiceHost) installUnit(name string) {
	if err := os.WriteFile(filepath.Join(h.unitDir, name), []byte("[Unit]\nDescription=fixture\n"), 0644); err != nil {
		panic(err)
	}
}

func (h *fakeServiceHost) gatewayStatusJSON() string {
	helperReady := h.helperReady
	issues := []string{}
	actionable := []string{}
	if !helperReady {
		issues = append(issues, "helper binary is stale (sha256 stale, expected verified release binary current)")
		actionable = append(actionable, "refresh the helper binary from the verified release: sudo mpm gateway remote-bash provision")
	}
	healthState := "unavailable"
	healthObservation := "unavailable: gateway service is not active"
	healthAge := "null"
	healthReason := "gateway service is not active"
	healthSource := ""
	healthObservedAt := ""
	healthRemediation := "start the gateway service if remote connectivity is wanted; unit state alone does not report tunnel connectivity"
	if h.gatewayOK {
		healthState = "observed_connected"
		healthObservation = "observed connected: fresh health endpoint snapshot"
		healthAge = "2"
		healthReason = "fresh health endpoint snapshot"
		healthSource = "tunnel_health"
		healthObservedAt = "2026-12-31T17:40:36Z"
		healthRemediation = ""
	}
	return `{"unit_active":"` + map[bool]string{true: "active", false: "inactive"}[h.gatewayOK] +
		`","process_pid":` + map[bool]string{true: "123", false: "null"}[h.gatewayOK] +
		`,"mcp_ready":` + map[bool]string{true: "true", false: "false"}[h.gatewayOK] +
		`,"tunnel_connected":` + map[bool]string{true: "true", false: "false"}[h.gatewayOK] +
		`,"health_state":"` + healthState + `","health_observation":"` + healthObservation +
		`","health_observation_age_seconds":` + healthAge +
		`,"health_observation_reason":"` + healthReason + `","health_observation_source":"` + healthSource +
		`","health_observed_at":"` + healthObservedAt + `","health_remediation":"` + healthRemediation +
		`","helper":{"configured":true,"ready":` +
		map[bool]string{true: "true", false: "false"}[h.helperReady] +
		`,"unit_path":"/etc/systemd/system/mpm-remote-bash-helper.service","unit_present":true,"unit_enabled":true,` +
		`"helper_executable":"/usr/local/libexec/mpm/mpm-gateway","helper_executable_present":true,"helper_executable_stale":` +
		map[bool]string{true: "false", false: "true"}[h.helperReady] +
		`,"policy_path":"/etc/mpm-gateway/remote-bash-helper.json","policy_present":true,"socket_present":true,` +
		`"issues":[` + quoteJSONList(issues) + `],"actionable":[` + quoteJSONList(actionable) +
		`],"provision_command":"sudo mpm gateway remote-bash provision"}}`
}

func quoteJSONList(vals []string) string {
	parts := make([]string, 0, len(vals))
	for _, v := range vals {
		parts = append(parts, `"`+strings.ReplaceAll(v, `"`, `\"`)+`"`)
	}
	return strings.Join(parts, ",")
}

func (h *fakeServiceHost) context() serviceContext {
	run := func(name string, args ...string) (string, int, error) {
		h.calls = append(h.calls, name+" "+strings.Join(args, " "))
		if name == "systemctl" {
			// args: --user <verb> <unit>
			if len(args) >= 3 && args[0] == "--user" {
				verb, unit := args[1], args[2]
				switch verb {
				case "is-active":
					if h.active[unit] {
						return "active\n", 0, nil
					}
					return "inactive\n", 3, nil
				case "is-enabled":
					if _, err := os.Stat(filepath.Join(h.unitDir, unit)); err == nil {
						return "enabled\n", 0, nil
					}
					return "disabled\n", 1, nil
				case "enable", "start":
					h.active[unit] = true
					return "", 0, nil
				}
			}
			return "", 0, nil
		}
		if name == h.gatewayExe {
			verb := ""
			if len(args) > 0 {
				verb = args[0]
			}
			switch verb {
			case "status":
				return h.gatewayStatusJSON(), 0, nil
			case "start", "restart":
				h.gatewayOK = true
				h.active[activationMonitorServiceUnit] = true
				return `{"success":true,"command":"` + verb + `"}`, 0, nil
			}
		}
		return "", 0, nil
	}
	return serviceContext{exe: h.exe, configDir: h.configDir, runCommand: run}
}

func TestCollectServicesReadsDisposableUnitsAndGatewayReadiness(t *testing.T) {
	h := newFakeServiceHost(t)
	h.installUnit(schedulerServiceUnit)
	h.installUnit(activationMonitorServiceUnit)
	h.active[schedulerServiceUnit] = true
	h.active[activationMonitorServiceUnit] = true
	h.gatewayOK = true
	report := collectServices(h.context())
	if !report.Ready {
		t.Fatalf("ready fixture reported not ready: %+v", report)
	}
	if !report.Scheduler.Installed || !report.Scheduler.Ready || report.Scheduler.Status != "ready" {
		t.Fatalf("scheduler = %+v", report.Scheduler)
	}
	if report.Telemetry.Installed || report.Telemetry.Status != "not_installed" || !report.Telemetry.Optional {
		t.Fatalf("optional telemetry = %+v", report.Telemetry)
	}
	if !report.Gateway.Configured || !report.Gateway.Ready || report.Gateway.Status != "ready" {
		t.Fatalf("gateway = %+v", report.Gateway)
	}
	if report.Gateway.HealthState != "observed_connected" || report.Gateway.HealthObservationAgeSeconds == nil ||
		*report.Gateway.HealthObservationAgeSeconds != 2 || report.Gateway.HealthObservationSource != "tunnel_health" {
		t.Fatalf("gateway health projection = %+v", report.Gateway)
	}
	if report.Gateway.TunnelConnected == nil || !*report.Gateway.TunnelConnected {
		t.Fatalf("gateway tunnel_connected = %v, want true", report.Gateway.TunnelConnected)
	}
	if label := gatewayServiceLabel(report.Gateway); !strings.Contains(label, "tunnel=observed_connected") || !strings.Contains(label, "observation_age=2s") {
		t.Fatalf("gateway label = %q", label)
	}
	if !report.ActivationMonitor.Installed || !report.ActivationMonitor.Ready {
		t.Fatalf("activation monitor = %+v", report.ActivationMonitor)
	}
	if report.RemoteBashHelper == nil || !report.RemoteBashHelper.Ready {
		t.Fatalf("helper = %+v", report.RemoteBashHelper)
	}
}

func TestInspectGatewayServiceReportsDistinctHealthStates(t *testing.T) {
	cases := []struct {
		name       string
		healthJSON string
		wantState  string
		wantConn   *bool
		wantAge    *int64
		wantHint   string
	}{
		{
			name:       "stale is not disconnect",
			healthJSON: `"tunnel_connected":null,"health_state":"stale","health_observation":"stale: health observation is 1223s old (limit 30s)","health_observation_age_seconds":1223,"health_observation_reason":"health observation is 1223s old (limit 30s)","health_observation_source":"tunnel_health","health_observed_at":"2026-12-31T17:23:44Z","health_remediation":"do not treat a stale observation as disconnected or restart solely on it"`,
			wantState:  "stale",
			wantConn:   nil,
			wantAge:    int64PtrTest(1223),
			wantHint:   "restart solely",
		},
		{
			name:       "observed disconnected",
			healthJSON: `"tunnel_connected":false,"health_state":"observed_disconnected","health_observation":"observed disconnected: health reports tunnel not ready","health_observation_age_seconds":2,"health_observation_reason":"health reports tunnel not ready","health_observation_source":"tunnel_health","health_observed_at":"2026-12-31T17:40:36Z","health_remediation":"inspect tunnel-client logs and mpm gateway doctor"`,
			wantState:  "observed_disconnected",
			wantConn:   boolPtrTest(false),
			wantAge:    int64PtrTest(2),
			wantHint:   "tunnel-client",
		},
		{
			name:       "unknown missing evidence",
			healthJSON: `"tunnel_connected":null,"health_state":"unknown","health_observation":"unknown: health endpoint unreachable","health_observation_age_seconds":null,"health_observation_reason":"health endpoint unreachable","health_observation_source":"","health_observed_at":"","health_remediation":"do not infer disconnect from missing evidence"`,
			wantState:  "unknown",
			wantConn:   nil,
			wantAge:    nil,
			wantHint:   "do not infer disconnect",
		},
		{
			name:       "unavailable absent observation",
			healthJSON: `"tunnel_connected":null,"health_state":"unavailable","health_observation":"unavailable: no health observation","health_observation_age_seconds":null,"health_observation_reason":"no health observation","health_observation_source":"","health_observed_at":"","health_remediation":"do not infer disconnect from absent evidence"`,
			wantState:  "unavailable",
			wantConn:   nil,
			wantAge:    nil,
			wantHint:   "absent evidence",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newFakeServiceHost(t)
			gatewayJSON := `{"unit_active":"active","process_pid":123,"mcp_ready":true,` + tc.healthJSON + `,"helper":{"configured":true,"ready":true}}`
			ctx := h.context()
			baseRun := ctx.runCommand
			ctx.runCommand = func(name string, args ...string) (string, int, error) {
				if name == h.gatewayExe && len(args) > 0 && args[0] == "status" {
					return gatewayJSON, 0, nil
				}
				return baseRun(name, args...)
			}
			st, _ := inspectGatewayService(ctx)
			if !st.Active || !st.Ready || st.Status != "ready" {
				t.Fatalf("service state = %+v", st)
			}
			if st.HealthState != tc.wantState {
				t.Fatalf("health_state = %q, want %q", st.HealthState, tc.wantState)
			}
			if (st.TunnelConnected == nil) != (tc.wantConn == nil) ||
				(st.TunnelConnected != nil && *st.TunnelConnected != *tc.wantConn) {
				t.Fatalf("tunnel_connected = %v, want %v", st.TunnelConnected, tc.wantConn)
			}
			if (st.HealthObservationAgeSeconds == nil) != (tc.wantAge == nil) ||
				(st.HealthObservationAgeSeconds != nil && *st.HealthObservationAgeSeconds != *tc.wantAge) {
				t.Fatalf("health age = %v, want %v", st.HealthObservationAgeSeconds, tc.wantAge)
			}
			if !strings.Contains(st.Detail, "health_state="+tc.wantState) {
				t.Fatalf("detail = %q", st.Detail)
			}
			label := gatewayServiceLabel(st)
			if !strings.Contains(label, "tunnel="+tc.wantState) || !strings.Contains(label, tc.wantHint) {
				t.Fatalf("label = %q, want state %q and %q", label, tc.wantState, tc.wantHint)
			}
		})
	}
}

func boolPtrTest(v bool) *bool    { return &v }
func int64PtrTest(v int64) *int64 { return &v }

func TestStartConfiguredServicesEnablesStartsAndNeverEscalates(t *testing.T) {
	h := newFakeServiceHost(t)
	h.installUnit(schedulerServiceUnit)
	h.installUnit(telemetryServiceUnit)
	h.installUnit(activationMonitorServiceUnit)
	res := startConfiguredServices(h.context())
	if !res.Success {
		t.Fatalf("start fixture should succeed: %+v", res)
	}
	joined := strings.Join(h.calls, "\n")
	for _, want := range []string{
		"systemctl --user enable mpm-scheduler.service",
		"systemctl --user start mpm-scheduler.service",
		"systemctl --user enable mpm-telemetry.service",
		"systemctl --user start mpm-telemetry.service",
		h.gatewayExe + " start --json",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("start calls missing %q:\n%s", want, joined)
		}
	}
	for _, line := range h.calls {
		if strings.Contains(line, "sudo") {
			t.Fatalf("mpm start attempted privilege escalation: %s", line)
		}
	}
	if !res.Services.Ready || res.Services.Scheduler.Status != "ready" || res.Services.Gateway.Status != "ready" || !res.Services.ActivationMonitor.Ready {
		t.Fatalf("final services not ready: %+v", res.Services)
	}
}

func TestStartConfiguredServicesRestartsActiveUnreadyGatewayAndReportsBlockedHelper(t *testing.T) {
	h := newFakeServiceHost(t)
	h.installUnit(schedulerServiceUnit)
	h.installUnit(activationMonitorServiceUnit)
	h.active[schedulerServiceUnit] = true
	h.active[activationMonitorServiceUnit] = true
	h.gatewayOK = true
	h.helperReady = false
	// Gateway reports active but not ready on the initial inspection.
	h.gatewayOut = `{"unit_active":"active","process_pid":123,"mcp_ready":false,"tunnel_connected":true,` +
		`"health_observation":"observed","helper":{"configured":true,"ready":false,` +
		`"helper_executable":"/usr/local/libexec/mpm/mpm-gateway","helper_executable_present":true,` +
		`"helper_executable_stale":true,"policy_path":"/etc/mpm-gateway/remote-bash-helper.json",` +
		`"policy_present":true,"socket_present":true,"issues":["helper binary is stale"],` +
		`"actionable":["refresh the helper binary from the verified release: sudo mpm gateway remote-bash provision"],` +
		`"provision_command":"sudo mpm gateway remote-bash provision"}}`
	// After restart, gateway is ready but the helper remains blocked.
	run := h.context().runCommand
	ctx := h.context()
	ctx.runCommand = func(name string, args ...string) (string, int, error) {
		if name == h.gatewayExe && len(args) > 0 && args[0] == "restart" {
			h.calls = append(h.calls, name+" "+strings.Join(args, " "))
			h.gatewayOK = true
			h.active[activationMonitorServiceUnit] = true
			return `{"success":true}`, 0, nil
		}
		if name == h.gatewayExe && len(args) > 0 && args[0] == "status" {
			h.calls = append(h.calls, name+" "+strings.Join(args, " "))
			// first status before restart is active_not_ready; later ones ready
			if strings.Contains(strings.Join(h.calls, "\n"), "restart --json") {
				return `{"unit_active":"active","process_pid":123,"mcp_ready":true,"tunnel_connected":true,"health_observation":"observed","helper":{"configured":true,"ready":false,"helper_executable":"/usr/local/libexec/mpm/mpm-gateway","helper_executable_present":true,"helper_executable_stale":true,"policy_path":"/etc/mpm-gateway/remote-bash-helper.json","policy_present":true,"socket_present":true,"issues":["helper binary is stale"],"actionable":["refresh the helper binary from the verified release: sudo mpm gateway remote-bash provision"],"provision_command":"sudo mpm gateway remote-bash provision"}}`, 0, nil
			}
			return h.gatewayOut, 0, nil
		}
		return run(name, args...)
	}
	res := startConfiguredServices(ctx)
	if res.Success {
		t.Fatalf("blocked helper should make start unsuccessful: %+v", res)
	}
	joined := strings.Join(h.calls, "\n")
	if !strings.Contains(joined, h.gatewayExe+" restart --json") {
		t.Fatalf("active-unready gateway was not restarted:\n%s", joined)
	}
	for _, line := range h.calls {
		if strings.Contains(line, "sudo") {
			t.Fatalf("start escalated privileges: %s", line)
		}
	}
	errText := strings.Join(res.Errors, "\n")
	for _, want := range []string{"remote-bash helper not ready", "sudo mpm gateway remote-bash provision"} {
		if !strings.Contains(errText, want) {
			t.Errorf("helper error missing %q: %s", want, errText)
		}
	}
}

func TestWriteServicesTextRendersReadinessAndHints(t *testing.T) {
	tmp, err := os.CreateTemp("", "mpm-start-text-*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	report := servicesReport{
		Scheduler:         serviceState{Installed: true, Configured: true, Status: "ready", Ready: true},
		Gateway:           gatewayServiceState{serviceState: serviceState{Configured: true, Status: "inactive", Hint: "run `mpm start`"}},
		Telemetry:         serviceState{Optional: true, Status: "not_installed"},
		ActivationMonitor: serviceState{Installed: true, Configured: true, Ready: true, Status: "ready"},
		RemoteBashHelper: &remoteBashHelperService{
			Configured: true, Ready: false,
			Issues:     []string{"helper binary is stale"},
			Actionable: []string{"sudo mpm gateway remote-bash provision"},
		},
	}
	writeServicesText(tmp, report, []string{"enabled mpm-scheduler.service"}, []string{"gateway start failed"})
	tmp.Sync()
	raw, err := os.ReadFile(tmp.Name())
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	for _, want := range []string{
		"Services",
		"scheduler", "ready (active)",
		"gateway", "inactive", "run `mpm start`",
		"telemetry", "optional, not installed",
		"monitor", "ready (active)",
		"remote-bash", "blocked", "helper binary is stale", "sudo mpm gateway remote-bash provision",
		"action: enabled mpm-scheduler.service", "error:  gateway start failed",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("service text missing %q:\n%s", want, text)
		}
	}
}

func TestStartConfiguredServicesStartsInstalledActivationMonitorWithoutGateway(t *testing.T) {
	h := newFakeServiceHost(t)
	if err := os.Remove(filepath.Join(h.configDir, "mpm", "gateway", "gateway.json")); err != nil {
		t.Fatal(err)
	}
	h.installUnit(schedulerServiceUnit)
	h.installUnit(activationMonitorServiceUnit)
	res := startConfiguredServices(h.context())
	if !res.Success {
		t.Fatalf("monitor-only start fixture should succeed: %+v", res)
	}
	joined := strings.Join(h.calls, "\n")
	for _, want := range []string{
		"systemctl --user enable mpm-activation-monitor.service",
		"systemctl --user start mpm-activation-monitor.service",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("monitor start calls missing %q:\n%s", want, joined)
		}
	}
	if !res.Services.ActivationMonitor.Ready {
		t.Fatalf("monitor not ready: %+v", res.Services.ActivationMonitor)
	}
}

func TestCollectServicesRequiresMandatoryScheduler(t *testing.T) {
	h := newFakeServiceHost(t)
	h.installUnit(activationMonitorServiceUnit)
	h.active[activationMonitorServiceUnit] = true
	h.gatewayOK = true
	report := collectServices(h.context())
	if report.Ready {
		t.Fatalf("services without the non-optional scheduler must not be ready: %+v", report)
	}
	if report.Scheduler.Installed || report.Scheduler.Status != "not_installed" {
		t.Fatalf("scheduler fixture = %+v", report.Scheduler)
	}
}

func TestHandleStartRejectsUnknownArgumentsBeforeSideEffects(t *testing.T) {
	for _, args := range [][]string{{"--typo"}, {"bogus"}, {"--json", "extra"}} {
		if code := handleStart(args); code == 0 {
			t.Fatalf("handleStart(%v) accepted an unknown argument", args)
		}
	}
}

func TestCollectServicesReportsMonitorNotReadyWhenGatewayConfigured(t *testing.T) {
	h := newFakeServiceHost(t)
	h.gatewayOK = true
	report := collectServices(h.context())
	if report.Ready {
		t.Fatalf("gateway configured without activation monitor should not report overall ready: %+v", report)
	}
	if report.ActivationMonitor.Installed || report.ActivationMonitor.Ready {
		t.Fatalf("monitor should be reported missing: %+v", report.ActivationMonitor)
	}
	if !strings.Contains(report.ActivationMonitor.Hint, "auto-starts with the gateway") {
		t.Fatalf("monitor hint missing gateway lifecycle guidance: %+v", report.ActivationMonitor)
	}
}
