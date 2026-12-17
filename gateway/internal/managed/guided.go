package managed

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
	"github.com/flowbyte-com/mpm-gateway/internal/install"
	"github.com/flowbyte-com/mpm-gateway/internal/version"
)

// GuidedOptions are the operator inputs to the simplified setup workflow.
// Empty optional fields are resolved from trusted installation metadata, the
// stable per-user state directory, the environment or a private prompt.
type GuidedOptions struct {
	ConfigPath        string   // empty: stable per-user default outside release dirs
	StateDir          string   // empty: install.DefaultStateDir()
	Mode              string   // empty: authorised_live
	TunnelID          string   // empty: prompt in live mode
	CredentialRef     string   // file:/env: reference, or empty to use env or private prompt
	AllowedRecipients []string // operator-registered correspondence recipients
	PilotRoot         string   // required for synthetic_pilot mode
	DBPath            string   // must equal the authoritative database
	ExposeAllTools    bool     // required backend invariant; false is refused in live mode
	SessionID         string
	UnitName          string
	AdoptFrom         string // explicit migration of an existing valid config
	AdoptRelease      bool   // explicitly adopt the running release layout for an existing valid config
	Exe               string // empty: os.Executable()
	Prompt            PromptFunc
	Env               func(string) string

	// Explicit-path overrides retain the original workflow. They never
	// bypass approval: approved binaries must still match the compiled pins.
	OverrideBackend         string
	OverrideBackendSHA      string
	OverrideTunnelClient    string
	OverrideTunnelClientSHA string
	OverrideLauncher        string
	OverrideManifest        string
	OverrideRuntimeDir      string
	OverrideLogPath         string
	OverrideAuditPath       string
	OverrideAuditRoot       string

	// pinsOverride is a test-only seam for disposable install fixtures. It is
	// unexported so release callers cannot relax compiled approval pins.
	pinsOverride install.Pins
}

// DefaultConfigPath is the stable per-user location used by every management
// verb when --config is omitted. It is outside versioned release directories.
func DefaultConfigPath() string {
	d, err := install.DefaultStateDir()
	if err != nil {
		return ""
	}
	return filepath.Join(d, "gateway.json")
}

// GuidedResult describes what setup did without exposing any secret.
type GuidedResult struct {
	ConfigPath string `json:"config_path"`
	Action     string `json:"action"` // created | adopted | adopted-release | unchanged
	Mode       string `json:"mode"`
	Detail     string `json:"detail"`
}

type guidedPaths struct {
	stateDir   string
	configPath string
	manifest   string
	runtimeDir string
	credential string
	logPath    string
	auditRoot  string
	auditPath  string
	defaultCfg bool
}

func (o GuidedOptions) resolvePaths() (guidedPaths, error) {
	stateDir := o.StateDir
	if stateDir == "" {
		d, err := install.DefaultStateDir()
		if err != nil {
			return guidedPaths{}, err
		}
		stateDir = d
	}
	stateDir, err := filepath.Abs(stateDir)
	if err != nil {
		return guidedPaths{}, err
	}
	d := install.DerivePaths(stateDir)
	p := guidedPaths{
		stateDir: stateDir, configPath: d.ConfigPath, manifest: d.Manifest,
		runtimeDir: d.RuntimeDir, credential: d.Credential, logPath: d.LogPath,
		auditRoot: d.AuditRoot, auditPath: d.AuditPath, defaultCfg: o.ConfigPath == "",
	}
	if o.ConfigPath != "" {
		p.configPath, err = filepath.Abs(o.ConfigPath)
		if err != nil {
			return guidedPaths{}, err
		}
		p.defaultCfg = false
	}
	if o.OverrideManifest != "" {
		p.manifest, err = filepath.Abs(o.OverrideManifest)
		if err != nil {
			return guidedPaths{}, err
		}
	}
	if o.OverrideRuntimeDir != "" {
		p.runtimeDir, err = filepath.Abs(o.OverrideRuntimeDir)
		if err != nil {
			return guidedPaths{}, err
		}
	}
	if o.OverrideLogPath != "" {
		p.logPath, err = filepath.Abs(o.OverrideLogPath)
		if err != nil {
			return guidedPaths{}, err
		}
	}
	if o.OverrideAuditPath != "" {
		p.auditPath, err = filepath.Abs(o.OverrideAuditPath)
		if err != nil {
			return guidedPaths{}, err
		}
	}
	if o.OverrideAuditRoot != "" {
		p.auditRoot, err = filepath.Abs(o.OverrideAuditRoot)
		if err != nil {
			return guidedPaths{}, err
		}
	}
	return p, nil
}

func pins() install.Pins {
	return install.Pins{
		BackendSHA256:      version.BackendPinnedSHA256,
		TunnelClientSHA256: version.TunnelClientPinnedSHA256,
	}
}

func (o GuidedOptions) pinSet() install.Pins {
	if o.pinsOverride != (install.Pins{}) {
		return o.pinsOverride
	}
	return pins()
}

// approvedLayout applies explicit overrides without ever treating a hash of
// arbitrary bytes as approval: every approved binary must match its pin.
func approvedLayout(o GuidedOptions, pinSet install.Pins) (*install.Layout, error) {
	l, err := install.Discover(o.Exe, pinSet)
	if err != nil {
		return nil, err
	}
	if o.OverrideBackend != "" {
		if err := install.VerifyComponent(o.OverrideBackend, filepath.Dir(filepath.Dir(o.OverrideBackend))); err != nil {
			return nil, fmt.Errorf("setup: backend override: %w", err)
		}
		sum, err := install.Digest(o.OverrideBackend)
		if err != nil || sum != pinSet.BackendSHA256 {
			return nil, fmt.Errorf("setup: backend override is not the approved identity (pin %s, found %s)", pinSet.BackendSHA256, sum)
		}
		l.Backend, l.BackendSHA256 = o.OverrideBackend, sum
	}
	if o.OverrideBackendSHA != "" && o.OverrideBackendSHA != pinSet.BackendSHA256 {
		return nil, fmt.Errorf("setup: backend digest override is not the approved pin")
	}
	if o.OverrideTunnelClient != "" {
		if err := install.VerifyComponent(o.OverrideTunnelClient, filepath.Dir(filepath.Dir(o.OverrideTunnelClient))); err != nil {
			return nil, fmt.Errorf("setup: tunnel-client override: %w", err)
		}
		sum, err := install.Digest(o.OverrideTunnelClient)
		if err != nil || sum != pinSet.TunnelClientSHA256 {
			return nil, fmt.Errorf("setup: tunnel-client override is not the approved identity (pin %s, found %s)", pinSet.TunnelClientSHA256, sum)
		}
		l.TunnelClient, l.TunnelClientSHA256 = o.OverrideTunnelClient, sum
	}
	if o.OverrideTunnelClientSHA != "" && o.OverrideTunnelClientSHA != pinSet.TunnelClientSHA256 {
		return nil, fmt.Errorf("setup: tunnel-client digest override is not the approved pin")
	}
	if o.OverrideLauncher != "" {
		if err := install.VerifyComponent(o.OverrideLauncher, filepath.Dir(filepath.Dir(o.OverrideLauncher))); err != nil {
			return nil, fmt.Errorf("setup: launcher override: %w", err)
		}
		l.Launcher = o.OverrideLauncher
	}
	return l, nil
}

func verifyTrustedConfig(cfg *config.Config, pinSet install.Pins) error {
	if cfg == nil {
		return fmt.Errorf("setup: config unavailable")
	}
	if cfg.Backend.SHA256 != pinSet.BackendSHA256 {
		return fmt.Errorf("setup: existing config backend identity is not approved (pin %s, config %s)", pinSet.BackendSHA256, cfg.Backend.SHA256)
	}
	if cfg.Tunnel.ClientSHA256 != "" && cfg.Tunnel.ClientSHA256 != pinSet.TunnelClientSHA256 {
		return fmt.Errorf("setup: existing config tunnel-client identity is not approved (pin %s, config %s)", pinSet.TunnelClientSHA256, cfg.Tunnel.ClientSHA256)
	}
	return nil
}

func ensureArtifacts(p guidedPaths, root string, l *install.Layout) error {
	manifest, err := install.ManifestBytes(l, root)
	if err != nil {
		return err
	}
	for _, dir := range []string{p.runtimeDir, p.auditRoot, filepath.Dir(p.auditPath)} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			return fmt.Errorf("setup: create private directory: %w", err)
		}
	}
	if !install.ManifestMatches(p.manifest, manifest) {
		if err := install.AtomicWrite(p.manifest, manifest); err != nil {
			return fmt.Errorf("setup: write launch manifest: %w", err)
		}
	}
	if st, err := os.Lstat(p.auditPath); err != nil {
		f, ferr := os.OpenFile(p.auditPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if ferr != nil {
			return fmt.Errorf("setup: create audit file: %w", ferr)
		}
		_ = f.Close()
	} else if !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("setup: audit log must be a private regular file (0600): %s", p.auditPath)
	}
	return nil
}

func (o GuidedOptions) env() func(string) string {
	if o.Env != nil {
		return o.Env
	}
	return os.Getenv
}

func (o GuidedOptions) prompt() PromptFunc {
	if o.Prompt != nil {
		return o.Prompt
	}
	return TTYPrompt
}

func (o GuidedOptions) mode() string {
	if o.Mode == "" {
		return config.ModeAuthorisedLive
	}
	return o.Mode
}

func resolveCredential(o GuidedOptions, p guidedPaths) (ref string, created bool, err error) {
	if o.CredentialRef != "" {
		if err := config.ValidateCredentialRef(o.CredentialRef); err != nil {
			return "", false, fmt.Errorf("setup: %w", err)
		}
		if strings.HasPrefix(o.CredentialRef, "file:") {
			if err := install.ValidateCredentialFile(strings.TrimPrefix(o.CredentialRef, "file:")); err != nil {
				return "", false, fmt.Errorf("setup: credential reference: %w", err)
			}
		}
		return o.CredentialRef, false, nil
	}
	for _, name := range []string{"OPENAI_TUNNEL_API_KEY", "CONTROL_PLANE_API_KEY"} {
		if v := o.env()(name); v != "" {
			if err := install.WriteCredentialFile(p.credential, v); err != nil {
				return "", false, fmt.Errorf("setup: protected credential file: %w", err)
			}
			return "file:" + p.credential, true, nil
		}
	}
	v, err := o.prompt()("Restricted runtime key (not echoed): ", true)
	if err != nil {
		return "", false, fmt.Errorf("setup: %w", err)
	}
	if err := install.WriteCredentialFile(p.credential, v); err != nil {
		return "", false, fmt.Errorf("setup: protected credential file: %w", err)
	}
	return "file:" + p.credential, true, nil
}

func resolveTunnelID(o GuidedOptions, mode string) (string, error) {
	id := strings.TrimSpace(o.TunnelID)
	if id == "" && mode == config.ModeAuthorisedLive {
		var err error
		id, err = o.prompt()("OpenAI tunnel id: ", false)
		if err != nil {
			return "", fmt.Errorf("setup: %w", err)
		}
	}
	if id != "" {
		if err := config.ValidateTunnelID(id); err != nil {
			return "", fmt.Errorf("setup: %w", err)
		}
	}
	return id, nil
}

func authoritativeRoot(mode, pilotRoot string) (string, error) {
	if mode == config.ModeAuthorisedLive {
		root := config.ProductionWorkspace
		if override := config.LiveRootOverride(); override != "" {
			root = override
		}
		real, err := filepath.EvalSymlinks(root)
		if err != nil {
			return "", fmt.Errorf("setup: resolve authoritative root: %w", err)
		}
		return real, nil
	}
	if pilotRoot == "" {
		return "", fmt.Errorf("setup: synthetic_pilot requires --pilot-root (no silent workspace default)")
	}
	real, err := filepath.EvalSymlinks(pilotRoot)
	if err != nil {
		return "", fmt.Errorf("setup: resolve pilot root: %w", err)
	}
	return real, nil
}

// adoptReleaseOnExisting explicitly migrates an existing approved config to
// the release layout of the running gateway executable. It preserves tunnel,
// credential, audit, mode, identity, limits and correspondence settings and
// backs up both config and manifest before writing any release-scoped path.
func adoptReleaseOnExisting(o GuidedOptions, p guidedPaths, l *install.Layout, existing config.Config) (*GuidedResult, error) {
	if o.AdoptFrom != "" {
		return nil, fmt.Errorf("setup: --adopt-release and --adopt-from are mutually exclusive")
	}
	if existing.Managed.ManifestPath != "" {
		mp, err := filepath.Abs(existing.Managed.ManifestPath)
		if err != nil {
			return nil, fmt.Errorf("setup: resolve existing manifest path: %w", err)
		}
		p.manifest = mp
	}
	updated := existing
	updated.Backend.Binary = l.Backend
	updated.Backend.SHA256 = l.BackendSHA256
	updated.Tunnel.ClientExecutable = l.TunnelClient
	updated.Tunnel.ClientSHA256 = l.TunnelClientSHA256
	updated.Managed.LauncherPath = l.Launcher
	updated.Managed.ConfigPath = p.configPath
	updated.Managed.ManifestPath = p.manifest
	changed := updated.Backend.Binary != existing.Backend.Binary ||
		updated.Backend.SHA256 != existing.Backend.SHA256 ||
		updated.Tunnel.ClientExecutable != existing.Tunnel.ClientExecutable ||
		updated.Tunnel.ClientSHA256 != existing.Tunnel.ClientSHA256 ||
		updated.Managed.LauncherPath != existing.Managed.LauncherPath ||
		updated.Managed.ConfigPath != existing.Managed.ConfigPath ||
		updated.Managed.ManifestPath != existing.Managed.ManifestPath
	if !changed {
		if err := ensureArtifacts(p, existing.Backend.PilotRoot, l); err != nil {
			return nil, err
		}
		return &GuidedResult{ConfigPath: p.configPath, Action: "unchanged", Mode: existing.Mode,
			Detail: "existing approved config already targets this release; derived artifacts verified; gateway not started"}, nil
	}
	configBackup, err := backupFileExclusive(p.configPath)
	if err != nil {
		return nil, err
	}
	manifestBackup := ""
	if _, err := os.Lstat(p.manifest); err == nil {
		manifestBackup, err = backupFileExclusive(p.manifest)
		if err != nil {
			_ = os.Remove(configBackup)
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		_ = os.Remove(configBackup)
		return nil, fmt.Errorf("setup: inspect existing manifest: %w", err)
	}
	newRaw, err := json.MarshalIndent(updated, "", "  ")
	if err != nil {
		_ = os.Remove(configBackup)
		if manifestBackup != "" {
			_ = os.Remove(manifestBackup)
		}
		return nil, err
	}
	newRaw = append(newRaw, '\n')
	if err := install.AtomicWrite(p.configPath, newRaw); err != nil {
		return nil, err
	}
	if _, err := config.Load(p.configPath); err != nil {
		return nil, fmt.Errorf("setup: adopted release config failed validation: %w", err)
	}
	if err := ensureArtifacts(p, updated.Backend.PilotRoot, l); err != nil {
		return nil, err
	}
	detail := fmt.Sprintf("release-scoped paths updated to %s; config backup %s", l.ReleaseDir, configBackup)
	if manifestBackup != "" {
		detail += "; manifest backup " + manifestBackup
	}
	detail += "; tunnel, credentials, audit history and approvals preserved; gateway not started"
	return &GuidedResult{ConfigPath: p.configPath, Action: "adopted-release", Mode: existing.Mode, Detail: detail}, nil
}

// backupFileExclusive copies path to path+".pre-adopt-release" with mode 0600,
// refusing to overwrite prior rollback material.
func backupFileExclusive(path string) (string, error) {
	st, err := os.Lstat(path)
	if err != nil {
		return "", fmt.Errorf("setup: inspect existing %s for backup: %w", path, err)
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
		return "", fmt.Errorf("setup: existing %s must be a regular non-symlink file", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("setup: read existing %s for backup: %w", path, err)
	}
	backup := path + ".pre-adopt-release"
	f, err := os.OpenFile(backup, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		if os.IsExist(err) {
			return "", fmt.Errorf("setup: adoption backup already exists at %s; refusing to overwrite rollback material", backup)
		}
		return "", fmt.Errorf("setup: create adoption backup %s: %w", backup, err)
	}
	if _, err := f.Write(raw); err != nil {
		_ = f.Close()
		_ = os.Remove(backup)
		return "", fmt.Errorf("setup: write adoption backup %s: %w", backup, err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(backup)
		return "", fmt.Errorf("setup: sync adoption backup %s: %w", backup, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(backup)
		return "", fmt.Errorf("setup: close adoption backup %s: %w", backup, err)
	}
	if err := os.Chmod(backup, 0600); err != nil {
		return "", fmt.Errorf("setup: chmod adoption backup %s: %w", backup, err)
	}
	return backup, nil
}

// GuidedSetup prepares a stable, operator-owned configuration without starting
// or enabling the gateway. It is idempotent, refuses to overwrite an existing
// untrusted configuration, and supports explicit adoption of a valid one.
func GuidedSetup(o GuidedOptions) (result *GuidedResult, retErr error) {
	p, err := o.resolvePaths()
	if err != nil {
		return nil, err
	}
	if p.defaultCfg && strings.Contains(filepath.ToSlash(p.configPath), "/releases/") {
		return nil, fmt.Errorf("setup: default config must live outside versioned release directories")
	}
	pinSet := o.pinSet()
	l, err := approvedLayout(o, pinSet)
	if err != nil {
		return nil, err
	}
	if o.AdoptRelease && o.AdoptFrom != "" {
		return nil, fmt.Errorf("setup: --adopt-release and --adopt-from are mutually exclusive")
	}
	mode := o.mode()
	if mode != config.ModeSyntheticPilot && mode != config.ModeAuthorisedLive {
		return nil, fmt.Errorf("setup: mode must be %s or %s", config.ModeSyntheticPilot, config.ModeAuthorisedLive)
	}

	created := []string{}
	defer func() {
		if retErr == nil {
			return
		}
		for _, f := range created {
			_ = os.Remove(f)
		}
	}()

	if _, statErr := os.Lstat(p.configPath); statErr == nil {
		// Existing config: never overwrite silently. A valid, approved config
		// is adopted (no value changes); an explicit --adopt-from is refused
		// because the destination is already occupied.
		if _, err := config.Load(p.configPath); err != nil {
			return nil, fmt.Errorf("setup: existing config is invalid and was not overwritten: %w", err)
		}
		raw, err := os.ReadFile(p.configPath)
		if err != nil {
			return nil, err
		}
		var existing config.Config
		if err := json.Unmarshal(raw, &existing); err != nil {
			return nil, fmt.Errorf("setup: existing config unreadable: %w", err)
		}
		if err := verifyTrustedConfig(&existing, pinSet); err != nil {
			return nil, err
		}
		p.auditPath, p.auditRoot = existing.Audit.Path, existing.Audit.Root
		if o.AdoptFrom != "" {
			return nil, fmt.Errorf("setup: destination config already exists; choose another --config path")
		}
		if o.AdoptRelease {
			return adoptReleaseOnExisting(o, p, l, existing)
		}
		if err := ensureArtifacts(p, existing.Backend.PilotRoot, l); err != nil {
			return nil, err
		}
		return &GuidedResult{ConfigPath: p.configPath, Action: "unchanged", Mode: existing.Mode,
			Detail: "existing approved config kept; derived artifacts verified; gateway not started"}, nil
	} else if !os.IsNotExist(statErr) {
		return nil, fmt.Errorf("setup: cannot inspect config path: %w", statErr)
	}

	if o.AdoptRelease {
		return nil, fmt.Errorf("setup: --adopt-release requires an existing approved config; run ordinary setup to create one")
	}
	if o.AdoptFrom != "" {
		src, err := filepath.Abs(o.AdoptFrom)
		if err != nil {
			return nil, err
		}
		raw, err := os.ReadFile(src)
		if err != nil {
			return nil, fmt.Errorf("setup: adopt source: %w", err)
		}
		var adopted config.Config
		if err := json.Unmarshal(raw, &adopted); err != nil {
			return nil, fmt.Errorf("setup: adopt source unreadable: %w", err)
		}
		if err := verifyTrustedConfig(&adopted, pinSet); err != nil {
			return nil, err
		}
		p.auditPath, p.auditRoot = adopted.Audit.Path, adopted.Audit.Root
		adopted.Managed.ConfigPath = p.configPath
		newRaw, err := json.MarshalIndent(adopted, "", "  ")
		if err != nil {
			return nil, err
		}
		newRaw = append(newRaw, '\n')
		if err := install.AtomicWrite(p.configPath, newRaw); err != nil {
			return nil, err
		}
		created = append(created, p.configPath)
		if _, err := config.Load(p.configPath); err != nil {
			return nil, fmt.Errorf("setup: adopted config failed validation: %w", err)
		}
		if err := ensureArtifacts(p, adopted.Backend.PilotRoot, l); err != nil {
			return nil, err
		}
		return &GuidedResult{ConfigPath: p.configPath, Action: "adopted", Mode: adopted.Mode,
			Detail: "existing approved config adopted without changing secrets, audit history or approvals; gateway not started"}, nil
	}

	root, err := authoritativeRoot(mode, o.PilotRoot)
	if err != nil {
		return nil, err
	}
	if mode == config.ModeSyntheticPilot {
		// Synthetic-mode validation requires the audit log inside the pilot root.
		p.auditRoot = root
		p.auditPath = filepath.Join(root, "audit", "gateway.log")
	}
	if mode == config.ModeAuthorisedLive {
		db := filepath.Join(root, "src", "db", "mpm.db")
		if st, err := os.Lstat(db); err != nil || !st.Mode().IsRegular() {
			return nil, fmt.Errorf("setup: authoritative database missing at %s", db)
		}
	}
	tunnelID, err := resolveTunnelID(o, mode)
	if err != nil {
		return nil, err
	}
	credRef, credCreated, err := resolveCredential(o, p)
	if err != nil {
		return nil, err
	}
	if credCreated {
		created = append(created, p.credential)
	}
	dbPath := filepath.Join(root, "src", "db", "mpm.db")
	if o.DBPath != "" && filepath.Clean(o.DBPath) != dbPath {
		return nil, fmt.Errorf("setup: db-path must equal the authoritative database %s", dbPath)
	}
	expose := o.ExposeAllTools
	session := o.SessionID
	if session == "" {
		session = "gw-pilot-001"
		if mode == config.ModeAuthorisedLive {
			session = "gw-live-001"
		}
	}
	unit := o.UnitName
	if unit == "" {
		unit = "mpm-gateway.service"
	}
	so := SetupOptions{
		ConfigPath: p.configPath, SandboxConfig: p.configPath, Mode: mode,
		PilotRoot: root, BackendBinary: l.Backend, BackendSHA256: l.BackendSHA256,
		BackendDBPath: dbPath, BackendSession: session,
		ExposeAllTools: expose, TunnelID: tunnelID, TunnelClient: l.TunnelClient,
		TunnelClientSHA: l.TunnelClientSHA256, CredentialRef: credRef,
		ManifestPath: p.manifest, LauncherPath: l.Launcher, UnitName: unit,
		RuntimeDir: p.runtimeDir, LogPath: p.logPath, AuditPath: p.auditPath, AuditRoot: p.auditRoot,
		AllowedRecipients: o.AllowedRecipients,
	}
	if err := ensureArtifacts(p, root, l); err != nil {
		return nil, err
	}
	if err := Setup(so); err != nil {
		return nil, err
	}
	created = append(created, p.configPath)
	if _, err := config.Load(p.configPath); err != nil {
		return nil, fmt.Errorf("setup: generated config failed validation: %w", err)
	}
	return &GuidedResult{ConfigPath: p.configPath, Action: "created", Mode: mode,
		Detail: "approved installation discovered from compiled pins; no gateway process started"}, nil
}
