package managed

import (
	"strings"
	"testing"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
)

func TestRemoteBashHelperUnitTextDefaultRuntimeAndStateDirectories(t *testing.T) {
	cfg := &config.Config{RemoteBash: &config.RemoteBash{
		WorkerHelper: "/run/mpm-remote-bash-helper",
		HistoryDir:   "/var/lib/mpm-remote-bash-helper",
	}}
	unit, err := RemoteBashHelperUnitText(cfg, 1000, 1001)
	if err != nil {
		t.Fatalf("render unit: %v", err)
	}
	for _, want := range []string{
		"ExecStart='/usr/local/libexec/mpm-gateway-helper' _remote-bash-helper --config '/etc/mpm-gateway/remote-bash-helper.json' --allowed-uid 1000 --allowed-gid 1001",
		"RuntimeDirectory=mpm-remote-bash-helper",
		"RuntimeDirectoryMode=0755",
		"RuntimeDirectoryPreserve=restart",
		"StateDirectory=mpm-remote-bash-helper",
		"StateDirectoryMode=0700",
		"Restart=always",
		"WantedBy=multi-user.target",
		"After=local-fs.target",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit missing %q:\n%s", want, unit)
		}
	}
	if strings.Contains(unit, "\nUser=") {
		t.Fatalf("helper unit must run as root, not set User=:\n%s", unit)
	}
	// State after reboot is volatile and history is durable and separate.
	if strings.Contains(unit, "StateDirectory=/var/lib/") || strings.Contains(unit, "RuntimeDirectory=/run/") {
		t.Fatalf("systemd directory names must be relative:\n%s", unit)
	}
}

func TestRemoteBashHelperUnitTextCustomPathsLeftToOperator(t *testing.T) {
	cfg := &config.Config{RemoteBash: &config.RemoteBash{
		WorkerHelper: "/srv/mpm/helper",
		HistoryDir:   "/srv/mpm/history",
	}}
	unit, err := RemoteBashHelperUnitText(cfg, 1000, 1000)
	if err != nil {
		t.Fatalf("render unit: %v", err)
	}
	if strings.Contains(unit, "RuntimeDirectory=") || strings.Contains(unit, "StateDirectory=") {
		t.Fatalf("custom paths must not be auto-created through systemd directives:\n%s", unit)
	}
	if strings.Contains(unit, "RuntimeDirectoryPreserve=") {
		t.Fatalf("custom paths must not emit RuntimeDirectoryPreserve:\n%s", unit)
	}
	for _, want := range []string{
		"# worker_helper /srv/mpm/helper is outside /run; provision it root-owned mode 0755 before starting this service.",
		"# history_dir /srv/mpm/history is outside /var/lib; provision it root-owned mode 0700 before starting this service.",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("unit missing provision note %q:\n%s", want, unit)
		}
	}
}

func TestRemoteBashHelperUnitTextNestedRunPathAndDefaultHistoryDir(t *testing.T) {
	cfg := &config.Config{RemoteBash: &config.RemoteBash{
		WorkerHelper: "/run/mpm/helper",
	}}
	unit, err := RemoteBashHelperUnitText(cfg, 1000, 1000)
	if err != nil {
		t.Fatalf("render unit: %v", err)
	}
	if !strings.Contains(unit, "RuntimeDirectory=mpm/helper") {
		t.Fatalf("nested /run path not rendered:\n%s", unit)
	}
	if !strings.Contains(unit, "StateDirectory=mpm-remote-bash-helper") {
		t.Fatalf("default history directory not rendered:\n%s", unit)
	}
}

func TestRemoteBashHelperUnitTextRejectsInvalidInput(t *testing.T) {
	if _, err := RemoteBashHelperUnitText(nil, 1000, 1000); err == nil {
		t.Fatal("nil config accepted")
	}
	if _, err := RemoteBashHelperUnitText(&config.Config{}, 1000, 1000); err == nil {
		t.Fatal("missing remote_bash accepted")
	}
	cfg := &config.Config{RemoteBash: &config.RemoteBash{WorkerHelper: "/run/mpm-remote-bash-helper"}}
	if _, err := RemoteBashHelperUnitText(cfg, 0, 1000); err == nil {
		t.Fatal("zero uid accepted")
	}
	if _, err := RemoteBashHelperUnitText(cfg, 1000, 0); err == nil {
		t.Fatal("zero gid accepted")
	}
	cfg.RemoteBash.WorkerHelper = "run/relative"
	if _, err := RemoteBashHelperUnitText(cfg, 1000, 1000); err == nil {
		t.Fatal("relative worker_helper accepted")
	}
	cfg.RemoteBash.WorkerHelper = "/run/mpm-remote-bash-helper"
	cfg.RemoteBash.HistoryDir = "var/lib/relative"
	if _, err := RemoteBashHelperUnitText(cfg, 1000, 1000); err == nil {
		t.Fatal("relative history_dir accepted")
	}
	cfg.RemoteBash.HistoryDir = "/var/lib/mpm-remote-bash-helper"
	for _, bad := range []string{
		"/run/ok\nExecStart=/bin/sh -c id\n# x",
		"/run/ok\rExecStart=/bin/sh -c id",
	} {
		cfg.RemoteBash.WorkerHelper = bad
		if _, err := RemoteBashHelperUnitText(cfg, 1000, 1000); err == nil {
			t.Fatalf("worker_helper with control characters accepted: %q", bad)
		}
	}
	cfg.RemoteBash.WorkerHelper = "/run/mpm-remote-bash-helper"
	for _, bad := range []string{
		"/var/lib/ok\nExecStart=/bin/sh -c id",
		"/var/lib/ok\rExecStart=/bin/sh -c id",
	} {
		cfg.RemoteBash.HistoryDir = bad
		if _, err := RemoteBashHelperUnitText(cfg, 1000, 1000); err == nil {
			t.Fatalf("history_dir with control characters accepted: %q", bad)
		}
	}
}
