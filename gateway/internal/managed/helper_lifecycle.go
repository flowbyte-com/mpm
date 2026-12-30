package managed

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
	"github.com/flowbyte-com/mpm-gateway/internal/install"
)

// RemoteBashHelperStatus is the read-only lifecycle view of the privileged
// remote-bash helper: installed binary, root policy, systemd unit and socket.
// It never prints policy contents or credentials and never mutates anything.
type RemoteBashHelperStatus struct {
	Configured               bool     `json:"configured"`
	ProvisionCommand         string   `json:"provision_command,omitempty"`
	UnitName                 string   `json:"unit_name,omitempty"`
	UnitPath                 string   `json:"unit_path,omitempty"`
	UnitPresent              bool     `json:"unit_present"`
	UnitEnabled              bool     `json:"unit_enabled"`
	UnitExecutable           string   `json:"unit_executable,omitempty"`
	UnitConfigPath           string   `json:"unit_config_path,omitempty"`
	ExecutablePath           string   `json:"helper_executable,omitempty"`
	ExecutablePresent        bool     `json:"helper_executable_present"`
	ExecutableSHA256         string   `json:"helper_executable_sha256,omitempty"`
	ExpectedExecutableSHA256 string   `json:"expected_executable_sha256,omitempty"`
	ExecutableStale          bool     `json:"helper_executable_stale"`
	OmegaExecutable          string   `json:"omega_executable,omitempty"`
	OmegaExecutablePresent   bool     `json:"omega_executable_present"`
	OmegaExecutableSHA256    string   `json:"omega_executable_sha256,omitempty"`
	OmegaExecutableStale     bool     `json:"omega_executable_stale"`
	PolicyPath               string   `json:"policy_path,omitempty"`
	PolicyPresent            bool     `json:"policy_present"`
	SocketPath               string   `json:"socket_path,omitempty"`
	SocketPresent            bool     `json:"socket_present"`
	Ready                    bool     `json:"ready"`
	Issues                   []string `json:"issues,omitempty"`
	Actionable               []string `json:"actionable,omitempty"`
}

type helperInspectPaths struct {
	Executable       string
	PolicyPath       string
	UnitPath         string
	WantsDir         string
	ExpectedExe      string
	OmegaExecutable  string
	ProvisionCommand string
}

func defaultHelperInspectPaths(cfg *config.Config) helperInspectPaths {
	configPath := ""
	if cfg != nil {
		configPath = configPathOf(cfg)
	}
	cmd := "sudo mpm gateway remote-bash provision"
	if configPath != "" && configPath != "/etc/mpm-gateway/gateway.json" {
		// The stable per-user default needs no --config; an explicit config
		// path is named so the root invocation cannot pick a different file.
		if defaultPath := DefaultConfigPath(); defaultPath == "" || filepath.Clean(configPath) != filepath.Clean(defaultPath) {
			cmd += " --config " + shellQuote(configPath)
		}
	}
	exe, _ := os.Executable()
	if exe != "" {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
	}
	return helperInspectPaths{
		Executable:       DefaultRemoteBashHelperExecutable,
		PolicyPath:       DefaultRemoteBashHelperConfigPath,
		UnitPath:         DefaultRemoteBashHelperUnitPath,
		WantsDir:         DefaultRemoteBashHelperWantsDir,
		ExpectedExe:      exe,
		OmegaExecutable:  DefaultOmegaControlExecutable,
		ProvisionCommand: cmd,
	}
}

// InspectRemoteBashHelper returns the read-only lifecycle diagnostics for the
// privileged helper. It is used by doctor and status and never calls sudo,
// modifies files, starts services or reads the root policy contents.
func InspectRemoteBashHelper(cfg *config.Config) RemoteBashHelperStatus {
	return inspectRemoteBashHelperWithPaths(cfg, defaultHelperInspectPaths(cfg))
}

func inspectRemoteBashHelperWithPaths(cfg *config.Config, p helperInspectPaths) RemoteBashHelperStatus {
	st := RemoteBashHelperStatus{
		UnitName:         RemoteBashHelperUnitName,
		UnitPath:         p.UnitPath,
		ExecutablePath:   p.Executable,
		PolicyPath:       p.PolicyPath,
		OmegaExecutable:  p.OmegaExecutable,
		ProvisionCommand: p.ProvisionCommand,
		Issues:           []string{},
		Actionable:       []string{},
	}
	if cfg == nil || cfg.RemoteBash == nil {
		st.Ready = true
		return st
	}
	st.Configured = true
	if p.ProvisionCommand == "" {
		p.ProvisionCommand = "sudo mpm gateway remote-bash provision"
		st.ProvisionCommand = p.ProvisionCommand
	}
	addAction := func(msg string) {
		for _, existing := range st.Actionable {
			if existing == msg {
				return
			}
		}
		st.Actionable = append(st.Actionable, msg)
	}

	// Unit presence, ExecStart paths and enablement.
	unitRaw, unitErr := readReadableRegular(p.UnitPath)
	if unitErr != nil {
		if os.IsNotExist(unitErr) {
			st.Issues = append(st.Issues, fmt.Sprintf("helper systemd unit missing at %s", p.UnitPath))
		} else {
			st.Issues = append(st.Issues, fmt.Sprintf("helper systemd unit unavailable: %v", unitErr))
		}
		addAction("provision the root helper service: " + p.ProvisionCommand)
	} else {
		st.UnitPresent = true
		exe, cfgPath, parseErr := parseUnitExecStart(string(unitRaw))
		st.UnitExecutable, st.UnitConfigPath = exe, cfgPath
		if parseErr != nil {
			st.Issues = append(st.Issues, fmt.Sprintf("helper unit ExecStart is missing or unparseable: %v", parseErr))
			addAction("refresh the root helper unit: " + p.ProvisionCommand)
		} else {
			if exe != p.Executable {
				st.Issues = append(st.Issues, fmt.Sprintf("helper unit ExecStart executable %q does not match the canonical helper path %q", exe, p.Executable))
				addAction("refresh the root helper unit: " + p.ProvisionCommand)
			}
			if cfgPath != p.PolicyPath {
				st.Issues = append(st.Issues, fmt.Sprintf("helper unit ExecStart --config %q does not match the canonical root policy path %q", cfgPath, p.PolicyPath))
				addAction("refresh the root helper unit: " + p.ProvisionCommand)
			}
		}
	}
	wantLink := filepath.Join(p.WantsDir, RemoteBashHelperUnitName)
	if _, err := os.Lstat(wantLink); err == nil {
		st.UnitEnabled = true
	} else if !os.IsNotExist(err) {
		st.Issues = append(st.Issues, fmt.Sprintf("helper unit enablement could not be inspected at %s: %v", wantLink, err))
	} else {
		st.Issues = append(st.Issues, fmt.Sprintf("helper systemd unit is not enabled (missing %s)", wantLink))
		addAction("enable the root helper service: " + p.ProvisionCommand + " (or sudo systemctl enable --now " + RemoteBashHelperUnitName + ")")
	}

	// Installed helper binary presence and staleness.
	if info, err := os.Lstat(p.Executable); err != nil {
		if os.IsNotExist(err) {
			st.Issues = append(st.Issues, fmt.Sprintf("helper binary missing at %s", p.Executable))
		} else {
			st.Issues = append(st.Issues, fmt.Sprintf("helper binary unavailable at %s: %v", p.Executable, err))
		}
		addAction("install the verified helper binary: " + p.ProvisionCommand)
	} else if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		st.Issues = append(st.Issues, fmt.Sprintf("helper binary at %s is not a regular non-symlink file", p.Executable))
		addAction("replace the helper binary from the verified release: " + p.ProvisionCommand)
	} else {
		st.ExecutablePresent = true
		if sum, err := install.Digest(p.Executable); err == nil {
			st.ExecutableSHA256 = sum
		} else {
			st.Issues = append(st.Issues, fmt.Sprintf("helper binary digest unavailable: %v", err))
		}
		if p.ExpectedExe != "" {
			if expected, err := install.Digest(p.ExpectedExe); err == nil {
				st.ExpectedExecutableSHA256 = expected
				if st.ExecutableSHA256 != "" && st.ExecutableSHA256 != expected {
					st.ExecutableStale = true
					st.Issues = append(st.Issues, fmt.Sprintf("helper binary is stale (sha256 %s, expected verified release binary %s)", st.ExecutableSHA256, expected))
					addAction("refresh the helper binary from the verified release: " + p.ProvisionCommand)
				}
			}
		}
	}

	// Stable root-owned mpm-omega operator entry point presence/staleness.
	if p.OmegaExecutable != "" {
		if info, err := os.Lstat(p.OmegaExecutable); err != nil {
			if os.IsNotExist(err) {
				st.Issues = append(st.Issues, fmt.Sprintf("mpm-omega entrypoint missing at %s", p.OmegaExecutable))
			} else {
				st.Issues = append(st.Issues, fmt.Sprintf("mpm-omega entrypoint unavailable at %s: %v", p.OmegaExecutable, err))
			}
			addAction("install the stable mpm-omega entrypoint: " + p.ProvisionCommand)
		} else if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			st.Issues = append(st.Issues, fmt.Sprintf("mpm-omega entrypoint at %s is not a regular non-symlink file", p.OmegaExecutable))
			addAction("replace the stable mpm-omega entrypoint from the verified release: " + p.ProvisionCommand)
		} else if info.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 || info.Mode().Perm()&0o022 != 0 {
			st.Issues = append(st.Issues, fmt.Sprintf("mpm-omega entrypoint at %s has unsafe mode %04o", p.OmegaExecutable, info.Mode().Perm()))
			addAction("replace the stable mpm-omega entrypoint from the verified release: " + p.ProvisionCommand)
		} else if !helperOwnerMatches(info, p.Executable) {
			st.Issues = append(st.Issues, fmt.Sprintf("mpm-omega entrypoint at %s owner does not match the installed helper executable %s", p.OmegaExecutable, p.Executable))
			addAction("replace the stable mpm-omega entrypoint from the verified release: " + p.ProvisionCommand)
		} else {
			st.OmegaExecutablePresent = true
			if sum, err := install.Digest(p.OmegaExecutable); err != nil {
				st.Issues = append(st.Issues, fmt.Sprintf("mpm-omega entrypoint digest unavailable: %v", err))
				addAction("replace the stable mpm-omega entrypoint from the verified release: " + p.ProvisionCommand)
			} else {
				st.OmegaExecutableSHA256 = sum
				if st.ExpectedExecutableSHA256 != "" && sum != st.ExpectedExecutableSHA256 {
					st.OmegaExecutableStale = true
					st.Issues = append(st.Issues, fmt.Sprintf("mpm-omega entrypoint is stale (sha256 %s, expected verified release binary %s)", sum, st.ExpectedExecutableSHA256))
					addAction("refresh the stable mpm-omega entrypoint from the verified release: " + p.ProvisionCommand)
				}
			}
		}
	}

	// Root-owned policy presence only: the policy is root-private and the
	// unprivileged gateway user must not read it.
	if info, err := os.Lstat(p.PolicyPath); err != nil {
		if os.IsNotExist(err) {
			st.Issues = append(st.Issues, fmt.Sprintf("root helper policy missing at %s", p.PolicyPath))
		} else {
			st.Issues = append(st.Issues, fmt.Sprintf("root helper policy unavailable at %s: %v", p.PolicyPath, err))
		}
		addAction("provision the root helper policy copy: " + p.ProvisionCommand)
	} else if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		st.Issues = append(st.Issues, fmt.Sprintf("root helper policy at %s is not a regular non-symlink file", p.PolicyPath))
		addAction("replace the root helper policy safely: " + p.ProvisionCommand)
	} else {
		st.PolicyPresent = true
	}

	// Socket readiness.
	if cfg.RemoteBash.WorkerHelper != "" {
		st.SocketPath = filepath.Join(cfg.RemoteBash.WorkerHelper, "helper.sock")
		if info, err := os.Lstat(st.SocketPath); err != nil {
			if os.IsNotExist(err) {
				st.Issues = append(st.Issues, fmt.Sprintf("worker helper socket missing at %s", st.SocketPath))
			} else {
				st.Issues = append(st.Issues, fmt.Sprintf("worker helper socket unavailable at %s: %v", st.SocketPath, err))
			}
			addAction("start/enable the root helper service: sudo systemctl enable --now " + RemoteBashHelperUnitName)
		} else if info.Mode()&os.ModeSymlink != 0 || info.Mode()&os.ModeSocket == 0 {
			st.Issues = append(st.Issues, fmt.Sprintf("worker helper socket at %s is not a real Unix socket", st.SocketPath))
			addAction("restart the root helper service and inspect journalctl -u " + RemoteBashHelperUnitName)
		} else {
			st.SocketPresent = true
		}
	}

	st.Ready = len(st.Issues) == 0
	return st
}

func readReadableRegular(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular non-symlink file", path)
	}
	return os.ReadFile(path)
}

// parseUnitExecStart extracts the executable and --config path from the
// single ExecStart= line of the rendered helper unit.
func parseUnitExecStart(unit string) (string, string, error) {
	line := ""
	for _, raw := range strings.Split(unit, "\n") {
		t := strings.TrimSpace(raw)
		if strings.HasPrefix(t, "ExecStart=") {
			line = strings.TrimPrefix(t, "ExecStart=")
			break
		}
	}
	if line == "" {
		return "", "", fmt.Errorf("no ExecStart= line")
	}
	argv, err := splitUnitCommand(line)
	if err != nil {
		return "", "", err
	}
	if len(argv) == 0 {
		return "", "", fmt.Errorf("empty ExecStart= command")
	}
	exe := strings.TrimLeft(argv[0], "@-+!")
	if exe == "" {
		return "", "", fmt.Errorf("empty ExecStart= executable")
	}
	cfgPath := ""
	for i := 1; i < len(argv); i++ {
		if argv[i] == "--config" && i+1 < len(argv) {
			cfgPath = argv[i+1]
			break
		}
		if strings.HasPrefix(argv[i], "--config=") {
			cfgPath = strings.TrimPrefix(argv[i], "--config=")
			break
		}
	}
	return exe, cfgPath, nil
}

// splitUnitCommand tokenizes the small shell-like ExecStart value the renderer
// emits (single/double quotes and backslash escapes). It is not a general
// shell parser; unknown unbalanced quoting is refused.
func splitUnitCommand(s string) ([]string, error) {
	var out []string
	var cur strings.Builder
	inWord := false
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			if c == quote {
				quote = 0
				continue
			}
			if quote == '"' && c == '\\' && i+1 < len(s) {
				i++
				cur.WriteByte(s[i])
				continue
			}
			cur.WriteByte(c)
			continue
		}
		switch c {
		case ' ', '\t':
			if inWord {
				out = append(out, cur.String())
				cur.Reset()
				inWord = false
			}
		case '\'', '"':
			quote = c
			inWord = true
		case '\\':
			if i+1 >= len(s) {
				return nil, fmt.Errorf("trailing backslash")
			}
			i++
			cur.WriteByte(s[i])
			inWord = true
		default:
			cur.WriteByte(c)
			inWord = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated quote")
	}
	if inWord {
		out = append(out, cur.String())
	}
	return out, nil
}

// VerifiedReleaseIdentity describes the verified source release used to
// install or refresh the root helper binary.
type VerifiedReleaseIdentity struct {
	ReleaseDir string
	Commit     string
	Version    string
	SHA256     string
}

type gatewayReleaseManifestRecord struct {
	Path    string `json:"path"`
	SHA256  string `json:"sha256"`
	Version string `json:"version"`
	Commit  string `json:"commit"`
}

type gatewayReleaseManifestDoc struct {
	Version      int                          `json:"version"`
	Gateway      gatewayReleaseManifestRecord `json:"gateway"`
	Backend      gatewayReleaseManifestRecord `json:"backend"`
	TunnelClient gatewayReleaseManifestRecord `json:"tunnel_client"`
	Launcher     gatewayReleaseManifestRecord `json:"launcher"`
}

func validSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range s {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// trustedProvisioningOwner reports whether uid is acceptable as the owner of
// root-provisioning source material. Root-owned staging is always trusted; the
// non-zero trustedUID seam exists only for disposable test fixtures.
func trustedProvisioningOwner(uid, trustedUID int) bool {
	return uid == trustedUID || uid == 0 || (trustedUID != 0 && uid == 65534)
}

// verifyTrustedProvisioningTree refuses a source release whose directory chain
// is writable by a non-trusted user. This is the independent trust root for
// root provisioning: a same-user attacker who rewrites the release binary and
// its manifest together still cannot make a user-writable tree trusted.
func verifyTrustedProvisioningTree(releaseDir string, trustedUID int) error {
	if err := validateTrustedParentChain(filepath.Join(releaseDir, ".probe"), trustedUID); err != nil {
		return fmt.Errorf("release source tree is not trusted (root-owned non-writable release/staging required): %w", err)
	}
	return nil
}

func verifyTrustedProvisioningFile(path string, trustedUID int) error {
	if err := validateTrustedParentChain(path, trustedUID); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("%s is not a regular non-symlink file", path)
	}
	uid, _, ok := ownerIDs(info)
	if !ok || !trustedProvisioningOwner(uid, trustedUID) {
		return fmt.Errorf("%s is owned by uid %d, not root or trusted uid %d", path, uid, trustedUID)
	}
	if info.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
		return fmt.Errorf("%s has forbidden setuid/setgid mode", path)
	}
	if perm := info.Mode().Perm(); perm&0o022 != 0 {
		return fmt.Errorf("%s has unsafe writable mode %04o", path, perm)
	}
	return nil
}

// verifyGatewayRelease verifies that exe is a regular non-symlink file inside
// a trusted root-owned, non-writable versioned release whose
// trusted/gateway-release.json binds every release asset digest. It never
// treats a hash of arbitrary bytes, or a manifest co-located with a
// same-user-writable binary, as approval.
func verifyGatewayRelease(exe string, trustedUID int) (*VerifiedReleaseIdentity, error) {
	if strings.TrimSpace(exe) == "" {
		return nil, fmt.Errorf("gateway executable path is empty")
	}
	real, err := filepath.EvalSymlinks(exe)
	if err != nil {
		return nil, fmt.Errorf("resolve gateway executable %s: %w", exe, err)
	}
	if filepath.Base(real) != "mpm-gateway" || filepath.Base(filepath.Dir(real)) != "bin" {
		return nil, fmt.Errorf("gateway executable %s is not a versioned release bin/mpm-gateway", real)
	}
	releaseDir := filepath.Dir(filepath.Dir(real))
	if err := verifyTrustedProvisioningTree(releaseDir, trustedUID); err != nil {
		return nil, err
	}
	if err := verifyTrustedProvisioningFile(real, trustedUID); err != nil {
		return nil, fmt.Errorf("gateway executable %s: %w", real, err)
	}
	if err := install.VerifyComponent(real, releaseDir); err != nil {
		return nil, fmt.Errorf("gateway executable identity: %w", err)
	}
	manifestPath := filepath.Join(releaseDir, "trusted", "gateway-release.json")
	if err := verifyTrustedProvisioningFile(manifestPath, trustedUID); err != nil {
		return nil, fmt.Errorf("release manifest trusted/gateway-release.json: %w", err)
	}
	if err := install.VerifyComponent(manifestPath, releaseDir); err != nil {
		return nil, fmt.Errorf("release manifest trusted/gateway-release.json: %w", err)
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("read release manifest: %w", err)
	}
	var doc gatewayReleaseManifestDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse release manifest: %w", err)
	}
	if doc.Version != 1 {
		return nil, fmt.Errorf("release manifest must be version 1 (found %d)", doc.Version)
	}
	check := func(section string, rec gatewayReleaseManifestRecord, wantPath string, requireVersion, requireCommit bool) error {
		if rec.Path != wantPath {
			return fmt.Errorf("release manifest section %q must name path %q (found %q)", section, wantPath, rec.Path)
		}
		if !validSHA256Hex(rec.SHA256) {
			return fmt.Errorf("release manifest section %q has an invalid sha256", section)
		}
		if requireVersion && strings.TrimSpace(rec.Version) == "" {
			return fmt.Errorf("release manifest section %q is missing version", section)
		}
		if requireCommit && strings.TrimSpace(rec.Commit) == "" {
			return fmt.Errorf("release manifest section %q is missing commit", section)
		}
		full := filepath.Join(releaseDir, filepath.FromSlash(wantPath))
		if err := verifyTrustedProvisioningFile(full, trustedUID); err != nil {
			return fmt.Errorf("release asset %s: %w", wantPath, err)
		}
		if err := install.VerifyComponent(full, releaseDir); err != nil {
			return fmt.Errorf("release asset %s: %w", wantPath, err)
		}
		sum, err := install.Digest(full)
		if err != nil {
			return fmt.Errorf("release asset %s digest: %w", wantPath, err)
		}
		if sum != rec.SHA256 {
			return fmt.Errorf("release manifest says %s has sha256 %s but it has %s", wantPath, rec.SHA256, sum)
		}
		return nil
	}
	if err := check("gateway", doc.Gateway, "bin/mpm-gateway", true, true); err != nil {
		return nil, err
	}
	if err := check("backend", doc.Backend, "bin/mpm-mcp", true, false); err != nil {
		return nil, err
	}
	if err := check("tunnel_client", doc.TunnelClient, "trusted/tunnel-client-official", true, false); err != nil {
		return nil, err
	}
	if err := check("launcher", doc.Launcher, "trusted/launch-sandbox.py", false, false); err != nil {
		return nil, err
	}
	sum, err := install.Digest(real)
	if err != nil {
		return nil, fmt.Errorf("hash gateway executable: %w", err)
	}
	if sum != doc.Gateway.SHA256 {
		return nil, fmt.Errorf("gateway executable sha256 %s does not match verified release manifest %s", sum, doc.Gateway.SHA256)
	}
	return &VerifiedReleaseIdentity{
		ReleaseDir: releaseDir, Commit: doc.Gateway.Commit,
		Version: doc.Gateway.Version, SHA256: sum,
	}, nil
}

// HelperProvisionOptions controls explicit root provisioning/refresh of the
// privileged remote-bash helper. The command never escalates privileges:
// callers must already be root (for example via sudo).
type HelperProvisionOptions struct {
	ConfigPath           string
	AllowedUID           int
	AllowedGID           int
	HelperExecutablePath string
	HelperConfigPath     string
	OmegaExecutablePath  string
	UnitPath             string
	WantsDir             string
	ExecutablePath       string
	Systemctl            func(args ...string) (string, error)

	trustedUID       int
	trustedGID       int
	skipReadiness    bool
	readinessTimeout time.Duration
	readinessPoll    time.Duration
}

// HelperProvisionResult is the sanitised machine-readable result of explicit
// root helper provisioning/refresh.
type HelperProvisionResult struct {
	Success          bool     `json:"success"`
	Command          string   `json:"command"`
	ConfigPath       string   `json:"config_path"`
	ReleaseCommit    string   `json:"release_commit"`
	ReleaseVersion   string   `json:"release_version"`
	HelperExecutable string   `json:"helper_executable"`
	ExecutableSHA256 string   `json:"helper_executable_sha256"`
	BinaryAction     string   `json:"binary_action"`
	OmegaExecutable  string   `json:"omega_executable"`
	OmegaAction      string   `json:"omega_binary_action"`
	PolicyPath       string   `json:"policy_path"`
	PolicyAction     string   `json:"policy_action"`
	PolicyPreserved  bool     `json:"policy_preserved"`
	UnitPath         string   `json:"unit_path"`
	UnitAction       string   `json:"unit_action"`
	UnitEnabled      bool     `json:"unit_enabled"`
	ServiceRestarted bool     `json:"service_restarted"`
	SocketReady      bool     `json:"socket_ready"`
	Diagnostics      []string `json:"diagnostics,omitempty"`
}

// ProvisionRemoteBashHelper explicitly installs or refreshes the root-owned
// helper binary, root policy copy (preserving an existing policy) and root
// systemd unit from a verified release, then reloads/enables/restarts the
// service through systemd. It refuses to run without real root privileges.
func ProvisionRemoteBashHelper(o HelperProvisionOptions) (*HelperProvisionResult, error) {
	return provisionRemoteBashHelper(o, os.Geteuid())
}

func provisionRemoteBashHelper(o HelperProvisionOptions, euid int) (*HelperProvisionResult, error) {
	if euid != 0 {
		return nil, fmt.Errorf("remote-bash helper provisioning must run as root (effective uid %d); re-run explicitly with sudo (for example: sudo mpm gateway remote-bash provision --config <gateway.json>); this command never escalates privileges", euid)
	}
	if strings.TrimSpace(o.ConfigPath) == "" {
		return nil, fmt.Errorf("remote-bash helper provisioning requires --config PATH")
	}
	if o.AllowedUID <= 0 || o.AllowedGID <= 0 {
		return nil, fmt.Errorf("remote-bash helper provisioning requires positive --allowed-uid and --allowed-gid (the gateway service identity)")
	}
	trustedUID, trustedGID := o.trustedUID, o.trustedGID
	if !o.testSeamActive() {
		trustedUID, trustedGID = 0, 0
	}
	if o.HelperExecutablePath == "" {
		o.HelperExecutablePath = DefaultRemoteBashHelperExecutable
	}
	if o.HelperConfigPath == "" {
		o.HelperConfigPath = DefaultRemoteBashHelperConfigPath
	}
	if o.OmegaExecutablePath == "" {
		o.OmegaExecutablePath = DefaultOmegaControlExecutable
	}
	if o.UnitPath == "" {
		o.UnitPath = DefaultRemoteBashHelperUnitPath
	}
	if o.WantsDir == "" {
		o.WantsDir = DefaultRemoteBashHelperWantsDir
	}
	if o.ExecutablePath == "" {
		exe, err := os.Executable()
		if err != nil {
			return nil, fmt.Errorf("resolve gateway executable: %w", err)
		}
		o.ExecutablePath = exe
	}
	if !filepath.IsAbs(o.HelperExecutablePath) || filepath.Clean(o.HelperExecutablePath) != o.HelperExecutablePath || hasASCIIControl(o.HelperExecutablePath) {
		return nil, fmt.Errorf("helper executable destination must be an absolute clean path without control characters")
	}
	if !filepath.IsAbs(o.HelperConfigPath) || filepath.Clean(o.HelperConfigPath) != o.HelperConfigPath || hasASCIIControl(o.HelperConfigPath) {
		return nil, fmt.Errorf("helper config destination must be an absolute clean path without control characters")
	}
	if !filepath.IsAbs(o.OmegaExecutablePath) || filepath.Clean(o.OmegaExecutablePath) != o.OmegaExecutablePath || hasASCIIControl(o.OmegaExecutablePath) {
		return nil, fmt.Errorf("mpm-omega entrypoint destination must be an absolute clean path without control characters")
	}
	if !filepath.IsAbs(o.UnitPath) || filepath.Clean(o.UnitPath) != o.UnitPath || hasASCIIControl(o.UnitPath) {
		return nil, fmt.Errorf("helper unit destination must be an absolute clean path without control characters")
	}

	// Explicitly verify the source release before touching root paths.
	release, err := verifyGatewayRelease(o.ExecutablePath, trustedUID)
	if err != nil {
		return nil, fmt.Errorf("verified release required: %w", err)
	}
	operatorCfg, err := config.Load(o.ConfigPath)
	if err != nil {
		return nil, fmt.Errorf("operator gateway config: %w", err)
	}
	if operatorCfg.RemoteBash == nil || strings.TrimSpace(operatorCfg.RemoteBash.WorkerHelper) == "" {
		return nil, fmt.Errorf("operator gateway config has no remote_bash.worker_helper policy; configure remote_bash first")
	}
	if o.AllowedUID == operatorCfg.RemoteBash.Identity.UID || o.AllowedGID == operatorCfg.RemoteBash.Identity.GID {
		return nil, fmt.Errorf("allowed gateway service uid/gid must differ from the restricted remote-bash identity")
	}
	operatorRaw, err := os.ReadFile(o.ConfigPath)
	if err != nil {
		return nil, fmt.Errorf("read operator gateway config: %w", err)
	}

	result := &HelperProvisionResult{
		Command: "provision", ConfigPath: o.ConfigPath,
		ReleaseCommit: release.Commit, ReleaseVersion: release.Version,
		HelperExecutable: o.HelperExecutablePath, ExecutableSHA256: release.SHA256,
		OmegaExecutable: o.OmegaExecutablePath,
		PolicyPath:      o.HelperConfigPath, UnitPath: o.UnitPath,
		Diagnostics: []string{},
	}

	// Root helper policy copy: preserve an existing valid root policy; create
	// the root-owned copy only when absent.
	var rootCfg *config.Config
	if _, statErr := os.Lstat(o.HelperConfigPath); statErr == nil {
		existingRaw, err := readTrustedRegular(o.HelperConfigPath, trustedUID)
		if err != nil {
			return nil, fmt.Errorf("existing root helper policy at %s is not safe to preserve: %w; refusing to overwrite it", o.HelperConfigPath, err)
		}
		existingCfg, err := config.Parse(existingRaw)
		if err != nil {
			return nil, fmt.Errorf("existing root helper policy at %s is invalid: %w; refusing to overwrite it", o.HelperConfigPath, err)
		}
		if existingCfg.RemoteBash == nil {
			return nil, fmt.Errorf("existing root helper policy at %s has no remote_bash block; refusing to overwrite it", o.HelperConfigPath)
		}
		rootCfg = existingCfg
		if o.AllowedUID == existingCfg.RemoteBash.Identity.UID || o.AllowedGID == existingCfg.RemoteBash.Identity.GID {
			return nil, fmt.Errorf("existing root helper policy identity conflicts with the allowed gateway service uid/gid; refusing to overwrite it")
		}
		result.PolicyAction = "preserved"
		result.PolicyPreserved = true
		if !remoteBashPolicyEqual(existingCfg.RemoteBash, operatorCfg.RemoteBash) {
			result.Diagnostics = append(result.Diagnostics, "existing root helper policy preserved; it differs from the operator gateway config (review and sync it explicitly if intentional)")
		}
	} else if os.IsNotExist(statErr) {
		if err := ensureTrustedDir(filepath.Dir(o.HelperConfigPath), trustedUID, trustedGID, 0o755); err != nil {
			return nil, fmt.Errorf("helper policy directory: %w", err)
		}
		if err := atomicWriteOwned(o.HelperConfigPath, operatorRaw, 0o600, trustedUID, trustedGID); err != nil {
			return nil, fmt.Errorf("write root helper policy: %w", err)
		}
		rootCfg = operatorCfg
		result.PolicyAction = "created"
	} else {
		return nil, fmt.Errorf("inspect root helper policy %s: %w", o.HelperConfigPath, statErr)
	}

	// Install or refresh the root-owned helper executable from the verified
	// release binary.
	exeDir := filepath.Dir(o.HelperExecutablePath)
	if err := ensureTrustedDir(exeDir, trustedUID, trustedGID, 0o755); err != nil {
		return nil, fmt.Errorf("helper executable directory: %w", err)
	}
	binaryAction, err := installHelperExecutable(o.ExecutablePath, o.HelperExecutablePath, release.SHA256, trustedUID, trustedGID)
	if err != nil {
		return nil, err
	}
	result.BinaryAction = binaryAction

	// Install or refresh the stable root-owned mpm-omega entry point from the
	// same verified release bytes. It survives release upgrades/rollbacks at a
	// stable path and never runs user-writable code under sudo.
	if err := ensureTrustedDir(filepath.Dir(o.OmegaExecutablePath), trustedUID, trustedGID, 0o755); err != nil {
		return nil, fmt.Errorf("mpm-omega entrypoint directory: %w", err)
	}
	omegaAction, err := installHelperExecutable(o.ExecutablePath, o.OmegaExecutablePath, release.SHA256, trustedUID, trustedGID)
	if err != nil {
		return nil, fmt.Errorf("install stable mpm-omega entrypoint: %w", err)
	}
	result.OmegaAction = omegaAction

	// Render and install the root systemd unit with the actual installed
	// paths, using the root policy's worker/history paths.
	unitText, err := RemoteBashHelperUnitTextWith(rootCfg, o.AllowedUID, o.AllowedGID, RemoteBashHelperUnitOptions{
		Executable: o.HelperExecutablePath, ConfigPath: o.HelperConfigPath,
	})
	if err != nil {
		return nil, fmt.Errorf("render helper unit: %w", err)
	}
	if err := ensureTrustedDir(filepath.Dir(o.UnitPath), trustedUID, trustedGID, 0o755); err != nil {
		return nil, fmt.Errorf("helper unit directory: %w", err)
	}
	unitAction, err := writeHelperUnit(o.UnitPath, []byte(unitText), trustedUID, trustedGID)
	if err != nil {
		return nil, err
	}
	result.UnitAction = unitAction

	// systemd owns ordering/readiness and sustained recovery. Provisioning only
	// invokes the existing host tool as root; it never escalates for callers.
	run := o.Systemctl
	if run == nil {
		run = func(args ...string) (string, error) {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			out, err := exec.CommandContext(ctx, "systemctl", args...).CombinedOutput()
			return strings.TrimSpace(string(out)), err
		}
	}
	for _, args := range [][]string{{"daemon-reload"}, {"enable", RemoteBashHelperUnitName}, {"restart", RemoteBashHelperUnitName}} {
		out, err := run(args...)
		if err != nil {
			return nil, fmt.Errorf("systemctl %s: %v: %s", strings.Join(args, " "), err, out)
		}
	}
	result.ServiceRestarted = true
	if _, err := os.Lstat(filepath.Join(o.WantsDir, RemoteBashHelperUnitName)); err == nil {
		result.UnitEnabled = true
	} else {
		result.UnitEnabled = false
		result.Diagnostics = append(result.Diagnostics, fmt.Sprintf("helper unit enablement link was not observed at %s after systemctl enable", filepath.Join(o.WantsDir, RemoteBashHelperUnitName)))
	}

	// Bounded readiness observation of the helper socket. A failure here does
	// not roll back the installed files; it reports the actionable state.
	timeout := o.readinessTimeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	poll := o.readinessPoll
	if poll <= 0 {
		poll = 500 * time.Millisecond
	}
	if !o.skipReadiness {
		socket := filepath.Join(rootCfg.RemoteBash.WorkerHelper, "helper.sock")
		deadline := time.Now().Add(timeout)
		for {
			if info, err := os.Lstat(socket); err == nil && info.Mode()&os.ModeSocket != 0 && info.Mode()&os.ModeSymlink == 0 {
				result.SocketReady = true
				break
			}
			if time.Now().After(deadline) {
				result.Diagnostics = append(result.Diagnostics, fmt.Sprintf("helper socket %s not ready after %s; inspect sudo journalctl -u %s -n 50 --no-pager", socket, timeout, RemoteBashHelperUnitName))
				break
			}
			time.Sleep(poll)
		}
	} else {
		result.SocketReady = true
	}
	result.Success = result.UnitEnabled && result.SocketReady
	if !result.Success {
		return result, fmt.Errorf("remote-bash helper provisioned but not fully ready: %s", strings.Join(append(result.Diagnostics, fmt.Sprintf("check sudo systemctl status %s", RemoteBashHelperUnitName)), "; "))
	}
	return result, nil
}

func (o HelperProvisionOptions) testSeamActive() bool {
	return o.trustedUID != 0 || o.trustedGID != 0
}

func remoteBashPolicyEqual(a, b *config.RemoteBash) bool {
	if a == nil || b == nil {
		return a == b
	}
	ab, err1 := json.Marshal(a)
	bb, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(ab, bb)
}

func helperOwnerMatches(info os.FileInfo, installedPath string) bool {
	if installedPath == "" {
		return true
	}
	inst, err := os.Lstat(installedPath)
	if err != nil {
		return true
	}
	uid, _, ok := ownerIDs(info)
	euid, _, eok := ownerIDs(inst)
	return !ok || !eok || uid == euid
}

func ownerIDs(info os.FileInfo) (int, int, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return int(st.Uid), int(st.Gid), true
}

func applyOwner(path string, uid, gid int) error {
	if os.Geteuid() == uid && os.Getegid() == gid {
		return nil
	}
	return os.Chown(path, uid, gid)
}

// validateTrustedParentChain mirrors the helper's non-substitutable root path
// check, with a disposable-fixture seam when trustedUID is non-zero.
func validateTrustedParentChain(path string, trustedUID int) error {
	if strings.TrimSpace(path) == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ContainsRune(path, 0) {
		return fmt.Errorf("trusted path must be absolute, clean and NUL-free: %q", path)
	}
	parent := filepath.Dir(path)
	if parent == path {
		return nil
	}
	var ancestors []string
	for p := parent; ; p = filepath.Dir(p) {
		ancestors = append(ancestors, p)
		if p == "/" || p == "." || p == string(filepath.Separator) {
			break
		}
	}
	for i := len(ancestors) - 1; i >= 0; i-- {
		dir := ancestors[i]
		st, err := os.Lstat(dir)
		if err != nil {
			return fmt.Errorf("trusted parent %s unavailable: %w", dir, err)
		}
		if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
			return fmt.Errorf("trusted parent %s must be a real non-symlink directory", dir)
		}
		uid, _, ok := ownerIDs(st)
		if !ok {
			return fmt.Errorf("trusted parent %s ownership unavailable", dir)
		}
		rootLike := uid == 0 || (trustedUID != 0 && uid == 65534)
		if uid != trustedUID && !rootLike {
			return fmt.Errorf("trusted parent %s is owned by uid %d, not trusted uid %d", dir, uid, trustedUID)
		}
		if st.Mode().Perm()&0o022 != 0 && !(rootLike && st.Mode()&os.ModeSticky != 0) {
			return fmt.Errorf("trusted parent %s has unsafe writable mode %04o", dir, st.Mode().Perm())
		}
	}
	return nil
}

func ensureTrustedDir(path string, trustedUID, trustedGID int, mode os.FileMode) error {
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
		return fmt.Errorf("trusted directory path must be absolute: %q", path)
	}
	// Walk from the filesystem root so every newly created component is
	// created and validated in order.
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	cur := "/"
	for _, part := range parts {
		if part == "" {
			continue
		}
		cur = filepath.Join(cur, part)
		st, err := os.Lstat(cur)
		if os.IsNotExist(err) {
			if err := validateTrustedParentChain(cur, trustedUID); err != nil {
				return err
			}
			if err := os.Mkdir(cur, mode); err != nil {
				return fmt.Errorf("create trusted directory %s: %w", cur, err)
			}
			if err := applyOwner(cur, trustedUID, trustedGID); err != nil {
				return fmt.Errorf("chown trusted directory %s: %w", cur, err)
			}
			if err := os.Chmod(cur, mode); err != nil {
				return fmt.Errorf("chmod trusted directory %s: %w", cur, err)
			}
			continue
		}
		if err != nil {
			return fmt.Errorf("inspect trusted directory %s: %w", cur, err)
		}
		if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
			return fmt.Errorf("trusted directory %s must be a real non-symlink directory", cur)
		}
		uid, _, ok := ownerIDs(st)
		if !ok {
			return fmt.Errorf("trusted directory %s ownership unavailable", cur)
		}
		rootLike := uid == 0 || (trustedUID != 0 && uid == 65534)
		if uid != trustedUID && !rootLike {
			return fmt.Errorf("trusted directory %s is owned by uid %d, not trusted uid %d", cur, uid, trustedUID)
		}
		perm := st.Mode().Perm()
		if perm&0o022 != 0 && !(rootLike && st.Mode()&os.ModeSticky != 0) {
			return fmt.Errorf("trusted directory %s has unsafe writable mode %04o", cur, perm)
		}
	}
	return validateTrustedParentChain(filepath.Join(path, ".probe"), trustedUID)
}

func readTrustedRegular(path string, trustedUID int) ([]byte, error) {
	if err := validateTrustedParentChain(path, trustedUID); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular non-symlink file", path)
	}
	uid, _, ok := ownerIDs(st)
	if !ok || uid != trustedUID {
		return nil, fmt.Errorf("%s is owned by uid %d, want trusted uid %d", path, uid, trustedUID)
	}
	if st.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
		return nil, fmt.Errorf("%s has forbidden setuid/setgid mode", path)
	}
	perm := st.Mode().Perm()
	if perm&0o022 != 0 {
		return nil, fmt.Errorf("%s has unsafe writable mode %04o", path, perm)
	}
	if perm&0o111 != 0 {
		return nil, fmt.Errorf("%s must not be executable (mode %04o)", path, perm)
	}
	const max = 4 << 20
	data, err := readAllLimited(f, max)
	if err != nil {
		return nil, err
	}
	return data, nil
}

func readAllLimited(f *os.File, max int64) ([]byte, error) {
	var buf bytes.Buffer
	tmp := make([]byte, 32*1024)
	for {
		n, err := f.Read(tmp)
		if n > 0 {
			if int64(buf.Len()+n) > max {
				return nil, fmt.Errorf("file exceeds %d bytes", max)
			}
			buf.Write(tmp[:n])
		}
		if err != nil {
			if err == io.EOF {
				return buf.Bytes(), nil
			}
			return nil, err
		}
	}
}

func atomicWriteOwned(path string, data []byte, mode os.FileMode, uid, gid int) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".mpm-provision-*")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := applyOwner(tmpName, uid, gid); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return err
	}
	// Write-path read-back assertion.
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("read-back: %s is not a regular non-symlink file", path)
	}
	gotUID, _, ok := ownerIDs(info)
	if !ok || gotUID != uid {
		return fmt.Errorf("read-back: %s owner uid %d, want %d", path, gotUID, uid)
	}
	if info.Mode().Perm() != mode {
		return fmt.Errorf("read-back: %s mode %04o, want %04o", path, info.Mode().Perm(), mode)
	}
	readBack, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if !bytes.Equal(readBack, data) {
		return fmt.Errorf("read-back: %s content differs from written data", path)
	}
	return nil
}

func installHelperExecutable(source, dest, expectedSHA string, trustedUID, trustedGID int) (string, error) {
	sourceReal, err := filepath.EvalSymlinks(source)
	if err != nil {
		return "", fmt.Errorf("resolve verified source gateway binary: %w", err)
	}
	data, err := os.ReadFile(sourceReal)
	if err != nil {
		return "", fmt.Errorf("read verified source gateway binary: %w", err)
	}
	sum := sha256.Sum256(data)
	if hex.EncodeToString(sum[:]) != expectedSHA {
		return "", fmt.Errorf("verified source gateway binary changed after verification (expected %s, got %s)", expectedSHA, hex.EncodeToString(sum[:]))
	}
	action := "installed"
	if info, err := os.Lstat(dest); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return "", fmt.Errorf("existing helper path %s is not a regular non-symlink file", dest)
		}
		uid, _, ok := ownerIDs(info)
		if !ok || uid != trustedUID {
			return "", fmt.Errorf("existing helper path %s is owned by uid %d, want trusted uid %d", dest, uid, trustedUID)
		}
		if info.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 || info.Mode().Perm()&0o022 != 0 {
			return "", fmt.Errorf("existing helper path %s has unsafe mode %04o", dest, info.Mode().Perm())
		}
		existing, err := install.Digest(dest)
		if err != nil {
			return "", fmt.Errorf("hash existing helper binary: %w", err)
		}
		if existing == expectedSHA {
			if info.Mode().Perm()&0o100 == 0 {
				if err := os.Chmod(dest, 0o755); err != nil {
					return "", fmt.Errorf("chmod helper binary: %w", err)
				}
			}
			return "unchanged", nil
		}
		action = "refreshed"
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("inspect helper destination %s: %w", dest, err)
	}
	if err := atomicWriteOwned(dest, data, 0o755, trustedUID, trustedGID); err != nil {
		return "", fmt.Errorf("install helper binary: %w", err)
	}
	got, err := install.Digest(dest)
	if err != nil {
		return "", fmt.Errorf("read-back helper binary digest: %w", err)
	}
	if got != expectedSHA {
		return "", fmt.Errorf("read-back helper binary digest %s does not match verified release %s", got, expectedSHA)
	}
	return action, nil
}

func writeHelperUnit(path string, want []byte, trustedUID, trustedGID int) (string, error) {
	if data, err := readTrustedRegular(path, trustedUID); err == nil {
		if bytes.Equal(data, want) {
			return "unchanged", nil
		}
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("existing helper unit %s is not safe to replace: %w", path, err)
	} else if _, statErr := os.Lstat(path); statErr == nil {
		return "", fmt.Errorf("existing helper unit %s is a symlink or unreadable entry; refusing to replace", path)
	}
	if err := atomicWriteOwned(path, want, 0o644, trustedUID, trustedGID); err != nil {
		return "", fmt.Errorf("write helper unit: %w", err)
	}
	return "written", nil
}
