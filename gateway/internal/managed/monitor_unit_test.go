package managed

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
)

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
		"ExecStart='/opt/mpm/bin/mpm' activation monitor --background",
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
	for _, unwanted := range []string{"--notify", "User="} {
		if strings.Contains(unit, unwanted) {
			t.Errorf("monitor unit unexpectedly contains %q:\n%s", unwanted, unit)
		}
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
	if err := writeActivationMonitorUnit(cfg, "/opt/mpm/bin/mpm"); err != nil {
		t.Fatal(err)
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
}

func TestInspectActivationMonitorReportsReadinessFromSystemd(t *testing.T) {
	base := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", base)
	unitDir := filepath.Join(base, "systemd", "user")
	if err := os.MkdirAll(unitDir, 0700); err != nil {
		t.Fatal(err)
	}
	unitPath := filepath.Join(unitDir, ActivationMonitorUnitName)
	if err := os.WriteFile(unitPath, []byte("[Unit]\nDescription=fixture\n"), 0600); err != nil {
		t.Fatal(err)
	}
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
