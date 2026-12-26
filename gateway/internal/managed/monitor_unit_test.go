package managed

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
)

func monitorUnitFixture(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", base)
	unitDir := filepath.Join(base, "systemd", "user")
	if err := os.MkdirAll(unitDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(unitDir, ActivationMonitorUnitName), []byte("[Unit]\nDescription=fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return base
}

func writeMonitorSystemctlStub(t *testing.T, logPath, activeMarker string) {
	t.Helper()
	fakeBin := t.TempDir()
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$MONITOR_STUB_LOG"
case "$*" in
  *"is-active mpm-activation-monitor.service"*)
    if [ -f "$MONITOR_STUB_ACTIVE" ]; then echo active; exit 0; fi
    echo inactive; exit 3;;
  *"is-enabled mpm-activation-monitor.service"*) echo enabled; exit 0;;
  *"restart mpm-activation-monitor.service"*) : > "$MONITOR_STUB_ACTIVE"; exit 0;;
esac
exit 0
`
	stub := filepath.Join(fakeBin, "systemctl")
	if err := os.WriteFile(stub, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MONITOR_STUB_LOG", logPath)
	t.Setenv("MONITOR_STUB_ACTIVE", activeMarker)
	t.Setenv("PATH", fakeBin+":"+os.Getenv("PATH"))
}

func TestActivationMonitorUnitTextBackgroundReadOnlyAndGatewayLifecycle(t *testing.T) {
	cfg := &config.Config{Backend: config.Backend{
		Workspace: "/home/v/.mpm",
		DBPath:    "/home/v/.mpm/src/db/mpm.db",
	}}
	unit, err := ActivationMonitorUnitText(cfg, "/opt/mpm/bin/mpm")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"ExecStart='/opt/mpm/bin/mpm' activation monitor --background --notify",
		`Environment="MPM_WORKSPACE=/home/v/.mpm"`,
		`Environment="MPM_DB_PATH=/home/v/.mpm/src/db/mpm.db"`,
		"PartOf=mpm-gateway.service",
		"WantedBy=mpm-gateway.service",
		"Restart=on-failure",
		"RestartSec=5s",
		"NoNewPrivileges=true",
		"StandardOutput=journal",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("monitor unit missing %q:\n%s", want, unit)
		}
	}
	if strings.Contains(unit, "User=") {
		t.Errorf("monitor unit unexpectedly contains User=:\n%s", unit)
	}
	for _, line := range strings.Split(unit, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "ExecStart=") && strings.Contains(line, "dashboard") {
			t.Errorf("monitor ExecStart must not enter a dashboard: %s", line)
		}
	}
	gateway := &config.Config{Managed: config.Managed{ConfigPath: "/tmp/gateway.json"}}
	if got := UnitText(gateway); !strings.Contains(got, "Wants=mpm-activation-monitor.service") {
		t.Errorf("gateway unit must start the activation monitor with the gateway:\n%s", got)
	}
}

func TestActivationMonitorUnitTextEscapesEnvironmentAndRejectsInvalid(t *testing.T) {
	cfg := &config.Config{Backend: config.Backend{
		Workspace: "/home/v/ws with space%literal",
		DBPath:    "/home/v/ws with space%literal/src/db/mpm.db",
	}}
	unit, err := ActivationMonitorUnitText(cfg, "/opt/mpm/bin/mpm")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(unit, `Environment="MPM_WORKSPACE=/home/v/ws with space%%literal"`) ||
		!strings.Contains(unit, `Environment="MPM_DB_PATH=/home/v/ws with space%%literal/src/db/mpm.db"`) {
		t.Fatalf("environment values not safely quoted/escaped:\n%s", unit)
	}
	if _, err := ActivationMonitorUnitText(nil, "/opt/mpm/bin/mpm"); err == nil {
		t.Fatal("nil config accepted")
	}
	if _, err := ActivationMonitorUnitText(cfg, "relative/mpm"); err == nil {
		t.Fatal("relative mpm executable accepted")
	}
	cfg.Backend.Workspace = "/home/v/bad\nworkspace"
	if _, err := ActivationMonitorUnitText(cfg, "/opt/mpm/bin/mpm"); err == nil {
		t.Fatal("workspace with control character accepted")
	}
}

func TestWriteActivationMonitorUnitInstallsPrivateUserUnit(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := &config.Config{Backend: config.Backend{
		Workspace: "/home/v/.mpm",
		DBPath:    "/home/v/.mpm/src/db/mpm.db",
	}}
	changed, err := writeActivationMonitorUnitIfChanged(cfg, "/opt/mpm/bin/mpm")
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("first unit write did not report a change")
	}
	p := filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "systemd", "user", ActivationMonitorUnitName)
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("monitor unit mode = %04o, want 0600", info.Mode().Perm())
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "activation monitor --background") {
		t.Fatalf("written monitor unit lacks background invocation:\n%s", raw)
	}
	changed, err = writeActivationMonitorUnitIfChanged(cfg, "/opt/mpm/bin/mpm")
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Fatal("identical monitor unit reported a change")
	}
	cfg.Backend.Workspace = "/home/v/other"
	changed, err = writeActivationMonitorUnitIfChanged(cfg, "/opt/mpm/bin/mpm")
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("changed monitor unit content did not report a change")
	}
}

func TestInspectActivationMonitorReportsReadinessFromSystemd(t *testing.T) {
	monitorUnitFixture(t)
	fakeBin := t.TempDir()
	stub := filepath.Join(fakeBin, "systemctl")
	script := "#!/bin/sh\ncase \"$*\" in\n  *is-active*) echo active; exit 0;;\n  *is-enabled*) echo enabled; exit 0;;\nesac\nexit 0\n"
	if err := os.WriteFile(stub, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", fakeBin+":"+os.Getenv("PATH"))
	st := InspectActivationMonitor(&config.Config{})
	if !st.Installed || !st.Active || !st.Ready || !st.Enabled || st.State != "ready" {
		t.Fatalf("monitor status = %+v", st)
	}
}

func TestInspectActivationMonitorInterpretsRealNonzeroStates(t *testing.T) {
	cases := []struct {
		name         string
		activeState  string
		activeCode   string
		enabledState string
		enabledCode  string
		wantState    string
		wantActive   bool
		wantEnabled  bool
		wantReady    bool
	}{
		{"inactive_disabled", "inactive", "3", "disabled", "1", "inactive", false, false, false},
		{"failed_enabled", "failed", "3", "enabled", "0", "failed", false, true, false},
		{"active_disabled", "active", "0", "disabled", "1", "ready", true, false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			monitorUnitFixture(t)
			fakeBin := t.TempDir()
			script := "#!/bin/sh\ncase \"$*\" in\n" +
				"  *is-active*) echo " + tc.activeState + "; exit " + tc.activeCode + ";;\n" +
				"  *is-enabled*) echo " + tc.enabledState + "; exit " + tc.enabledCode + ";;\n" +
				"esac\nexit 0\n"
			if err := os.WriteFile(filepath.Join(fakeBin, "systemctl"), []byte(script), 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", fakeBin+":"+os.Getenv("PATH"))
			st := InspectActivationMonitor(&config.Config{})
			if st.State != tc.wantState || st.Active != tc.wantActive || st.Enabled != tc.wantEnabled || st.Ready != tc.wantReady {
				t.Fatalf("monitor status = %+v, want state=%s active=%v enabled=%v ready=%v",
					st, tc.wantState, tc.wantActive, tc.wantEnabled, tc.wantReady)
			}
			if strings.Contains(st.Detail, "unavailable") || strings.Contains(st.Hint, "check the systemd user session") {
				t.Fatalf("real nonzero systemctl state misreported as unavailable: %+v", st)
			}
			if !tc.wantActive && !strings.Contains(st.Hint, "mpm start") {
				t.Fatalf("inactive/failed monitor hint = %q", st.Hint)
			}
		})
	}
}

func TestInspectActivationMonitorReportsUnavailableOnlyWhenNoStateOutput(t *testing.T) {
	for _, script := range []string{
		"#!/bin/sh\nexit 1\n",
		"#!/bin/sh\necho 'Failed to connect to bus: No such file or directory' >&2\nexit 1\n",
	} {
		monitorUnitFixture(t)
		fakeBin := t.TempDir()
		if err := os.WriteFile(filepath.Join(fakeBin, "systemctl"), []byte(script), 0700); err != nil {
			t.Fatal(err)
		}
		t.Setenv("PATH", fakeBin+":"+os.Getenv("PATH"))
		st := InspectActivationMonitor(&config.Config{})
		if st.State != "unavailable" || !strings.Contains(st.Hint, "check the systemd user session") {
			t.Fatalf("failed systemctl status = %+v (script %q)", st, script)
		}
	}
}

func TestEnsureActivationMonitorDoesNotRestartHealthyMonitor(t *testing.T) {
	monitorUnitFixture(t)
	logPath := filepath.Join(t.TempDir(), "systemctl.log")
	activeMarker := filepath.Join(t.TempDir(), "active")
	if err := os.WriteFile(activeMarker, []byte("active\n"), 0600); err != nil {
		t.Fatal(err)
	}
	writeMonitorSystemctlStub(t, logPath, activeMarker)
	if err := ensureActivationMonitorRunning(&config.Config{}, false); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(logPath)
	log := string(raw)
	if strings.Contains(log, "restart mpm-activation-monitor.service") {
		t.Fatalf("healthy monitor was restarted:\n%s", log)
	}
	if !strings.Contains(log, "enable mpm-activation-monitor.service") {
		t.Fatalf("healthy monitor was not ensured enabled:\n%s", log)
	}
}

func TestEnsureActivationMonitorRestartsWhenUnitChangedOrInactive(t *testing.T) {
	for _, tc := range []struct {
		name        string
		unitChanged bool
		active      bool
	}{
		{"unit_changed", true, true},
		{"inactive", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			monitorUnitFixture(t)
			logPath := filepath.Join(t.TempDir(), "systemctl.log")
			activeMarker := filepath.Join(t.TempDir(), "active")
			if tc.active {
				if err := os.WriteFile(activeMarker, []byte("active\n"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			writeMonitorSystemctlStub(t, logPath, activeMarker)
			if err := ensureActivationMonitorRunning(&config.Config{}, tc.unitChanged); err != nil {
				t.Fatal(err)
			}
			raw, _ := os.ReadFile(logPath)
			if !strings.Contains(string(raw), "restart mpm-activation-monitor.service") {
				t.Fatalf("monitor was not restarted for %s:\n%s", tc.name, raw)
			}
		})
	}
}

func TestStartHealthyGatewayDoesNotRestartActivationMonitor(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(base, "config"))
	ws := filepath.Join(base, "workspace")
	if err := os.MkdirAll(ws, 0755); err != nil {
		t.Fatal(err)
	}
	backend := filepath.Join(base, "mpm-mcp")
	if err := os.WriteFile(backend, []byte("backend fixture"), 0700); err != nil {
		t.Fatal(err)
	}
	h := sha256.Sum256([]byte("backend fixture"))
	cred := filepath.Join(base, "runtime.key")
	if err := os.WriteFile(cred, []byte("key"), 0600); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(base, "manifest.json")
	if err := os.WriteFile(manifest, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(base, "launch-sandbox.py")
	if err := os.WriteFile(launcher, []byte("#!/bin/sh\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cfgPath := filepath.Join(base, "gateway.json")
	o := SetupOptions{
		ConfigPath: cfgPath, SandboxConfig: cfgPath,
		Mode:          config.ModeSyntheticPilot,
		PilotRoot:     ws,
		BackendBinary: backend, BackendSHA256: hex.EncodeToString(h[:]),
		BackendDBPath:  filepath.Join(ws, "src", "db", "mpm.db"),
		BackendSession: "gw-test",
		ExposeAllTools: true,
		TunnelID:       "tunnel_0123456789abcdef0123456789abcdef",
		CredentialRef:  "file:" + cred,
		ManifestPath:   manifest,
		LauncherPath:   launcher,
		UnitName:       "mpm-gateway-test.service",
		RuntimeDir:     filepath.Join(base, "run"),
		LogPath:        filepath.Join(base, "gateway.log"),
		AuditPath:      filepath.Join(ws, "audit", "gateway.log"),
	}
	if err := os.MkdirAll(filepath.Join(os.Getenv("XDG_CONFIG_HOME"), "systemd", "user"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := Setup(o); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(cfg.Managed.RuntimeDir, 0700); err != nil {
		t.Fatal(err)
	}
	cfgRaw, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfgSum := sha256.Sum256(cfgRaw)
	rec, err := json.Marshal(ReadinessRecord{
		ConfigPath: cfgPath, ConfigHash: hex.EncodeToString(cfgSum[:]),
		Unit: cfg.Managed.UnitName, Mode: cfg.Mode, Tools: 1,
		At: time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(readinessPath(cfg), rec, 0600); err != nil {
		t.Fatal(err)
	}
	fakeMpm := filepath.Join(base, "mpm")
	if err := os.WriteFile(fakeMpm, []byte("#!/bin/sh\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := writeActivationMonitorUnitIfChanged(cfg, fakeMpm); err != nil {
		t.Fatal(err)
	}
	oldPath := activationMonitorMPMPath
	activationMonitorMPMPath = func() (string, error) { return fakeMpm, nil }
	defer func() { activationMonitorMPMPath = oldPath }()

	fakeBin := t.TempDir()
	logPath := filepath.Join(base, "systemctl.log")
	script := `#!/bin/sh
printf '%s\n' "$*" >> "$START_STUB_LOG"
case "$*" in
  *"is-active mpm-activation-monitor.service"*) echo active; exit 0;;
  *"is-enabled mpm-activation-monitor.service"*) echo enabled; exit 0;;
  *"is-active mpm-gateway-test.service"*) echo active; exit 0;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(fakeBin, "systemctl"), []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("START_STUB_LOG", logPath)
	t.Setenv("PATH", fakeBin+":"+os.Getenv("PATH"))
	if err := Start(cfg); err != nil {
		t.Fatalf("healthy Start failed: %v", err)
	}
	raw, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	log := string(raw)
	if strings.Contains(log, "restart mpm-activation-monitor.service") {
		t.Fatalf("healthy mpm gateway start restarted the activation monitor:\n%s", log)
	}
	if !strings.Contains(log, "is-active mpm-gateway-test.service") {
		t.Fatalf("start did not inspect gateway state:\n%s", log)
	}
}
