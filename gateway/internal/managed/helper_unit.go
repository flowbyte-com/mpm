package managed

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
)

const (
	// RemoteBashHelperUnitName is the root systemd unit that runs the
	// privileged remote-bash helper at boot.
	RemoteBashHelperUnitName = "mpm-remote-bash-helper.service"

	// DefaultRemoteBashHelperExecutable is the canonical root-owned helper
	// binary installed by explicit provisioning from a verified release.
	DefaultRemoteBashHelperExecutable = "/usr/local/libexec/mpm/mpm-gateway"
	// DefaultRemoteBashHelperConfigPath is the root-owned helper policy copy.
	DefaultRemoteBashHelperConfigPath = "/etc/mpm-gateway/remote-bash-helper.json"
	// DefaultRemoteBashHelperUnitPath is the installed root systemd unit.
	DefaultRemoteBashHelperUnitPath = "/etc/systemd/system/" + RemoteBashHelperUnitName
	// DefaultOmegaControlExecutable is the stable root-owned local operator
	// entry point for routine Omega remote-Bash on/off/status control. It is
	// installed from the verified release beside the helper binary by explicit
	// provision/refresh and is independent of versioned release paths.
	DefaultOmegaControlExecutable = "/usr/local/bin/mpm-omega"
	// DefaultRemoteBashHelperWantsDir is where systemd records enablement.
	DefaultRemoteBashHelperWantsDir = "/etc/systemd/system/multi-user.target.wants"
)

// RemoteBashHelperUnitOptions selects the helper executable and root policy
// path rendered into ExecStart. Empty fields use the canonical defaults.
type RemoteBashHelperUnitOptions struct {
	Executable string
	ConfigPath string
}

// hasASCIIControl reports whether s contains an ASCII control character
// (0x00-0x1f or 0x7f) that could inject unit directives through comments.
func hasASCIIControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// systemdManagedDirectoryName returns the relative directory name for a
// systemd RuntimeDirectory=/StateDirectory= entry when dir is directly below
// base. Paths outside the systemd-managed roots return "" so the rendered unit
// leaves them to explicit operator provisioning instead of creating arbitrary
// root-owned paths.
func systemdManagedDirectoryName(dir, base string) string {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return ""
	}
	prefix := strings.TrimSuffix(base, "/") + "/"
	if !strings.HasPrefix(dir, prefix) {
		return ""
	}
	name := strings.TrimPrefix(dir, prefix)
	if name == "" {
		return ""
	}
	for _, part := range strings.Split(name, "/") {
		if part == "" || part == "." || part == ".." {
			return ""
		}
		for _, r := range part {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '_' || r == '-' || r == '.') {
				return ""
			}
		}
	}
	return name
}

// RemoteBashHelperUnitText renders the operator-installed root systemd unit
// for the privileged remote-bash helper. RuntimeDirectory/StateDirectory only
// cover the documented /run/<name> and /var/lib/<name> locations: they
// recreate the root-owned volatile helper directory (mode 0755) after a host
// reboot clears /run and provision the separate durable history directory
// (mode 0700). Custom paths are left to explicit operator provisioning and
// called out in comments. Rendering the unit performs no installation or
// service change.
func RemoteBashHelperUnitText(cfg *config.Config, allowedUID, allowedGID int) (string, error) {
	return RemoteBashHelperUnitTextWith(cfg, allowedUID, allowedGID, RemoteBashHelperUnitOptions{})
}

// RemoteBashHelperUnitTextWith renders the helper unit with explicit
// executable/config paths so provisioning and diagnostics agree on the exact
// installed path instead of a hardcoded default.
func RemoteBashHelperUnitTextWith(cfg *config.Config, allowedUID, allowedGID int, opts RemoteBashHelperUnitOptions) (string, error) {
	if cfg == nil || cfg.RemoteBash == nil {
		return "", fmt.Errorf("remote_bash is not configured")
	}
	rb := cfg.RemoteBash
	if strings.TrimSpace(rb.WorkerHelper) == "" {
		return "", fmt.Errorf("remote_bash.worker_helper is not configured")
	}
	if !filepath.IsAbs(rb.WorkerHelper) || filepath.Clean(rb.WorkerHelper) != rb.WorkerHelper {
		return "", fmt.Errorf("remote_bash.worker_helper must be an absolute clean directory path")
	}
	if hasASCIIControl(rb.WorkerHelper) {
		return "", fmt.Errorf("remote_bash.worker_helper must not contain ASCII control characters")
	}
	if allowedUID <= 0 || allowedGID <= 0 {
		return "", fmt.Errorf("helper systemd unit requires positive gateway-service uid and gid")
	}
	historyDir := strings.TrimSpace(rb.HistoryDir)
	if historyDir == "" {
		historyDir = config.RemoteBashDefaultHistoryDir
	}
	if !filepath.IsAbs(historyDir) || filepath.Clean(historyDir) != historyDir {
		return "", fmt.Errorf("remote_bash.history_dir must be an absolute clean directory path")
	}
	if hasASCIIControl(historyDir) {
		return "", fmt.Errorf("remote_bash.history_dir must not contain ASCII control characters")
	}
	helperExe := strings.TrimSpace(opts.Executable)
	if helperExe == "" {
		helperExe = DefaultRemoteBashHelperExecutable
	}
	if !filepath.IsAbs(helperExe) || filepath.Clean(helperExe) != helperExe {
		return "", fmt.Errorf("helper executable must be an absolute clean file path")
	}
	if hasASCIIControl(helperExe) {
		return "", fmt.Errorf("helper executable must not contain ASCII control characters")
	}
	helperCfg := strings.TrimSpace(opts.ConfigPath)
	if helperCfg == "" {
		helperCfg = DefaultRemoteBashHelperConfigPath
	}
	if !filepath.IsAbs(helperCfg) || filepath.Clean(helperCfg) != helperCfg {
		return "", fmt.Errorf("helper config must be an absolute clean file path")
	}
	if hasASCIIControl(helperCfg) {
		return "", fmt.Errorf("helper config must not contain ASCII control characters")
	}

	var b strings.Builder
	b.WriteString("# Root-owned mpm-gateway privileged remote-bash helper.\n")
	b.WriteString("# Install as " + DefaultRemoteBashHelperUnitPath + " (root-owned mode 0644),\n")
	b.WriteString("# then: systemctl daemon-reload && systemctl enable --now " + RemoteBashHelperUnitName + "\n")
	b.WriteString("# Preferred: sudo mpm gateway remote-bash provision --config <gateway.json>\n")
	b.WriteString("# Runs as root by default; do not add User=. Volatile state under /run is\n")
	b.WriteString("# recreated at boot and defaults off; durable history survives reboot.\n")
	b.WriteString("[Unit]\n")
	b.WriteString("Description=MPM Gateway privileged remote-bash helper (root)\n")
	b.WriteString("After=local-fs.target\n")
	b.WriteString("Wants=local-fs.target\n")
	b.WriteString("\n[Service]\n")
	b.WriteString("Type=simple\n")
	fmt.Fprintf(&b, "ExecStart=%s _remote-bash-helper --config %s --allowed-uid %d --allowed-gid %d\n",
		shellQuote(helperExe), shellQuote(helperCfg), allowedUID, allowedGID)
	b.WriteString("Restart=always\n")
	b.WriteString("RestartSec=2\n")
	if name := systemdManagedDirectoryName(rb.WorkerHelper, "/run"); name != "" {
		fmt.Fprintf(&b, "RuntimeDirectory=%s\nRuntimeDirectoryMode=0755\n", name)
		// Keep volatile authorization state across helper restarts and crash
		// restarts; a clean stop or reboot still clears /run and resets to off.
		b.WriteString("RuntimeDirectoryPreserve=restart\n")
	} else {
		fmt.Fprintf(&b, "# worker_helper %s is outside /run; provision it root-owned mode 0755 before starting this service.\n", rb.WorkerHelper)
	}
	if name := systemdManagedDirectoryName(historyDir, "/var/lib"); name != "" {
		fmt.Fprintf(&b, "StateDirectory=%s\nStateDirectoryMode=0700\n", name)
	} else {
		fmt.Fprintf(&b, "# history_dir %s is outside /var/lib; provision it root-owned mode 0700 before starting this service.\n", historyDir)
	}
	b.WriteString("\n[Install]\n")
	b.WriteString("WantedBy=multi-user.target\n")
	return b.String(), nil
}
