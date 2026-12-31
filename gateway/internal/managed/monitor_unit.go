package managed

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
)

const (
	// ActivationMonitorUnitName is the user systemd unit that runs the
	// existing read-only activation monitor as a background observer started
	// with the gateway.
	ActivationMonitorUnitName = "mpm-activation-monitor.service"
)

// ActivationMonitorStatus is the read-only readiness view of the background
// activation monitor unit started with the gateway.
type ActivationMonitorStatus struct {
	Unit      string `json:"unit"`
	UnitPath  string `json:"unit_path"`
	Installed bool   `json:"installed"`
	Active    bool   `json:"active"`
	Enabled   bool   `json:"enabled"`
	Ready     bool   `json:"ready"`
	State     string `json:"state"`
	Detail    string `json:"detail,omitempty"`
	Hint      string `json:"hint,omitempty"`
}

func escapeSystemdEnvironmentValue(s string) (string, error) {
	if hasASCIIControl(s) {
		return "", fmt.Errorf("environment value contains an ASCII control character")
	}
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	s = strings.ReplaceAll(s, `%`, `%%`)
	return s, nil
}

func systemdEnvironmentLine(key, value string) (string, error) {
	escaped, err := escapeSystemdEnvironmentValue(value)
	if err != nil {
		return "", fmt.Errorf("%s: %w", key, err)
	}
	return fmt.Sprintf("Environment=\"%s=%s\"\n", key, escaped), nil
}

// activationMonitorMPMPath is a disposable-test seam for the sibling mpm
// executable lookup. Production always resolves the real sibling.
var activationMonitorMPMPath = activationMonitorMPMExecutable

func activationMonitorMPMExecutable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("resolve gateway executable: %w", err)
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	mpm := filepath.Join(filepath.Dir(exe), "mpm")
	info, err := os.Stat(mpm)
	if err != nil {
		return "", fmt.Errorf("sibling mpm executable %s unavailable: %w", mpm, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
		return "", fmt.Errorf("sibling mpm executable %s is not a regular executable", mpm)
	}
	return mpm, nil
}

// ActivationMonitorUnitText renders the background systemd user unit for the
// existing read-only activation monitor. It never enters the TTY dashboard
// (--background), preserves the monitor's read-only/redaction behavior, and is
// tied to the gateway unit lifecycle (Wants/PartOf) with systemd plus the
// monitor's observer lock preventing duplicate instances.
func ActivationMonitorUnitText(cfg *config.Config, mpmExecutable string) (string, error) {
	if cfg == nil {
		return "", fmt.Errorf("gateway config unavailable")
	}
	if !filepath.IsAbs(mpmExecutable) || filepath.Clean(mpmExecutable) != mpmExecutable || hasASCIIControl(mpmExecutable) {
		return "", fmt.Errorf("mpm executable must be an absolute clean path without ASCII control characters")
	}
	workspace := strings.TrimSpace(cfg.Backend.Workspace)
	if workspace == "" {
		workspace = strings.TrimSpace(cfg.Backend.PilotRoot)
	}
	if !filepath.IsAbs(workspace) || filepath.Clean(workspace) != workspace {
		return "", fmt.Errorf("activation monitor requires an absolute workspace path")
	}
	dbPath := strings.TrimSpace(cfg.Backend.DBPath)
	if dbPath == "" {
		dbPath = filepath.Join(workspace, "src", "db", "mpm.db")
	}
	if !filepath.IsAbs(dbPath) || filepath.Clean(dbPath) != dbPath {
		return "", fmt.Errorf("activation monitor requires an absolute database path")
	}
	envWorkspace, err := systemdEnvironmentLine("MPM_WORKSPACE", workspace)
	if err != nil {
		return "", err
	}
	envDB, err := systemdEnvironmentLine("MPM_DB_PATH", dbPath)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("# Read-only MPM activation monitor background observer.\n")
	b.WriteString("# Installed/started with the gateway by `mpm gateway start`; never enters\n")
	b.WriteString("# the interactive TTY dashboard, preserves existing redaction, uses the\n")
	b.WriteString("# monitor observer lock so duplicate instances fail closed, and keeps\n")
	b.WriteString("# automatic --notify desktop notifications by probing the user\n")
	b.WriteString("# session bus notification service at startup and on new events\n")
	b.WriteString("# (late graphical login recovers without restart; headless is\n")
	b.WriteString("# skipped with a bounded diagnostic).\n")
	b.WriteString("[Unit]\n")
	b.WriteString("Description=MPM activation monitor (read-only background observer)\n")
	b.WriteString("PartOf=mpm-gateway.service\n")
	b.WriteString("\n[Service]\n")
	b.WriteString("Type=simple\n")
	fmt.Fprintf(&b, "ExecStart=%s activation monitor --background --notify\n", shellQuote(mpmExecutable))
	b.WriteString(envWorkspace)
	b.WriteString(envDB)
	b.WriteString("Environment=MPM_SCHEDULER_DISABLED=1\n")
	b.WriteString("Restart=on-failure\n")
	b.WriteString("RestartSec=5s\n")
	b.WriteString("NoNewPrivileges=true\n")
	b.WriteString("UMask=0077\n")
	b.WriteString("StandardOutput=journal\n")
	b.WriteString("StandardError=journal\n")
	b.WriteString("SyslogIdentifier=mpm-activation-monitor\n")
	b.WriteString("\n[Install]\n")
	b.WriteString("WantedBy=mpm-gateway.service\n")
	return b.String(), nil
}

// WriteActivationMonitorUnit installs the background activation monitor user
// unit beside the gateway user unit. It resolves the sibling mpm executable
// from the same verified release bundle; installation does not start it.
func WriteActivationMonitorUnit(cfg *config.Config) error {
	_, err := writeActivationMonitorUnitForStart(cfg)
	return err
}

func writeActivationMonitorUnitForStart(cfg *config.Config) (bool, error) {
	mpmExe, err := activationMonitorMPMPath()
	if err != nil {
		return false, err
	}
	return writeActivationMonitorUnitIfChanged(cfg, mpmExe)
}

func writeActivationMonitorUnit(cfg *config.Config, mpmExe string) error {
	_, err := writeActivationMonitorUnitIfChanged(cfg, mpmExe)
	return err
}

func writeActivationMonitorUnitIfChanged(cfg *config.Config, mpmExe string) (bool, error) {
	base, err := os.UserConfigDir()
	if err != nil {
		return false, err
	}
	text, err := ActivationMonitorUnitText(cfg, mpmExe)
	if err != nil {
		return false, err
	}
	dir := filepath.Join(base, "systemd", "user")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return false, err
	}
	p := filepath.Join(dir, ActivationMonitorUnitName)
	if existing, err := os.ReadFile(p); err == nil && string(existing) == text {
		if info, statErr := os.Stat(p); statErr == nil && info.Mode().Perm() == 0600 {
			return false, nil
		}
	}
	if err := os.WriteFile(p, []byte(text), 0600); err != nil {
		return false, err
	}
	if err := os.Chmod(p, 0600); err != nil {
		return false, err
	}
	return true, nil
}

// ensureActivationMonitorRunning enables the monitor unit and restarts it
// only when its unit changed or it is not currently active. A no-op gateway
// start on a healthy host therefore leaves the observer running.
func ensureActivationMonitorRunning(cfg *config.Config, unitChanged bool) error {
	if out, err := systemctlUserRawCommand(cfg, "enable", ActivationMonitorUnitName); err != nil {
		return fmt.Errorf("start: enable activation monitor: %v: %s", err, out)
	}
	current := InspectActivationMonitor(cfg)
	if unitChanged || !current.Active {
		if out, err := systemctlUserRawCommand(cfg, "restart", ActivationMonitorUnitName); err != nil {
			return fmt.Errorf("start: activation monitor: %v: %s", err, out)
		}
	}
	monitor := InspectActivationMonitor(cfg)
	if !monitor.Ready {
		return fmt.Errorf("start: activation monitor not ready: %s (%s)", monitor.Detail, monitor.Hint)
	}
	return nil
}

// InspectActivationMonitor returns the read-only systemd state of the
// background activation monitor unit. It never starts, edits or signals it.
func InspectActivationMonitor(cfg *config.Config) ActivationMonitorStatus {
	base, err := os.UserConfigDir()
	if err != nil {
		return ActivationMonitorStatus{
			Unit: ActivationMonitorUnitName, State: "unavailable",
			Detail: err.Error(), Hint: "user config dir unavailable",
		}
	}
	unitPath := filepath.Join(base, "systemd", "user", ActivationMonitorUnitName)
	st := ActivationMonitorStatus{Unit: ActivationMonitorUnitName, UnitPath: unitPath}
	info, statErr := os.Stat(unitPath)
	if statErr != nil || !info.Mode().IsRegular() {
		st.State = "not_installed"
		st.Detail = "activation monitor user unit is not installed"
		st.Hint = "run `mpm start` or `mpm gateway start` to install/start it with the gateway"
		return st
	}
	st.Installed = true
	activeOut, activeErr := systemctlUserRawCommand(cfg, "is-active", ActivationMonitorUnitName)
	enabledOut, enabledErr := systemctlUserRawCommand(cfg, "is-enabled", ActivationMonitorUnitName)
	activeState := strings.TrimSpace(activeOut)
	enabledState := strings.TrimSpace(enabledOut)
	// systemctl is-active/is-enabled exit non-zero for ordinary states such
	// as inactive/failed/disabled, while still printing the authoritative
	// state. Recognise those states even with a non-zero exit; anything else
	// (including a bus error on stderr with no valid state token) means the
	// user manager itself is unavailable.
	activeKnown := isSystemdActiveState(activeState)
	enabledKnown := isSystemdEnablementState(enabledState)
	if (!activeKnown && (activeState != "" || activeErr != nil)) ||
		(!enabledKnown && (enabledState != "" || enabledErr != nil)) {
		st.State = "unavailable"
		st.Detail = "systemd user manager unavailable: " + firstNonEmptyText(activeOut, enabledOut, activeErr, enabledErr)
		st.Hint = "check the systemd user session"
		return st
	}
	st.Active = activeState == "active"
	st.Enabled = strings.HasPrefix(enabledState, "enabled")
	st.Ready = st.Active
	if st.Active {
		st.State = "ready"
		st.Detail = "active (read-only background observer)"
	} else {
		st.State = activeState
		if st.State == "" {
			st.State = "inactive"
		}
		st.Detail = "activation monitor unit is " + st.State
		st.Hint = "run `mpm start` or `mpm gateway start`"
	}
	return st
}

func isSystemdActiveState(s string) bool {
	switch s {
	case "active", "inactive", "failed", "activating", "deactivating", "reloading", "refreshing", "maintenance":
		return true
	}
	return false
}

func isSystemdEnablementState(s string) bool {
	switch s {
	case "enabled", "enabled-runtime", "linked", "linked-runtime", "masked", "masked-runtime",
		"static", "disabled", "indirect", "generated", "transient", "alias", "bad", "not-found":
		return true
	}
	return false
}

func firstNonEmptyText(out string, out2 string, err1, err2 error) string {
	for _, v := range []string{out, out2} {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	if err1 != nil {
		return err1.Error()
	}
	if err2 != nil {
		return err2.Error()
	}
	return "command failed"
}
