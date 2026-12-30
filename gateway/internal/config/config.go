// Package config loads and validates the gateway configuration.
//
// There are no silent defaults for anything that selects data: the pilot
// workspace, database path, backend binary, operational mode and fixed
// identity must be explicit absolute paths/values. Validation fails closed.
package config

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	ProductionWorkspace = "/home/v/.mpm"
	ModeSyntheticPilot  = "synthetic_pilot"
	ModeAuthorisedLive  = "authorised_live"
)

// Remote Bash operator bounds. Zero-valued config fields select these safe
// defaults; the hard limits bound what an operator config may request.
const (
	RemoteBashDefaultTimeoutSeconds = 30
	RemoteBashDefaultMaxTimeoutSec  = 600
	RemoteBashHardMaxTimeoutSec     = 3600
	RemoteBashDefaultMaxOutputBytes = 4096
	RemoteBashHardMaxOutputBytes    = 16384
	RemoteBashDefaultMaxCommand     = 2048
	RemoteBashHardMaxCommand        = 4096
	RemoteBashDefaultMaxMemoryBytes = int64(2 << 30)
	RemoteBashMinMaxMemoryBytes     = int64(16 << 20)
	RemoteBashHardMaxMemoryBytes    = int64(8 << 30)
	RemoteBashDefaultMaxFileBytes   = int64(64 << 20)
	RemoteBashMinMaxFileBytes       = int64(1 << 20)
	RemoteBashHardMaxFileBytes      = int64(4 << 30)
	RemoteBashDefaultMaxOpenFiles   = 256
	RemoteBashHardMaxOpenFiles      = 4096
	// RemoteBashDefaultHistoryDir is the durable root-owned private directory
	// for bounded redacted helper history, separate from the volatile
	// authorization state under worker_helper/state (for example under /run).
	RemoteBashDefaultHistoryDir = "/var/lib/mpm-remote-bash-helper"
)

// Backend selects the pinned MPM backend.
type Backend struct {
	Binary         string `json:"binary"`
	SHA256         string `json:"sha256"`
	Workspace      string `json:"workspace"`
	DBPath         string `json:"db_path"`
	PilotRoot      string `json:"pilot_root"`
	SessionID      string `json:"session_id"`
	ExposeAllTools bool   `json:"expose_all_tools"`
}

// Transports selects which front doors are enabled. Native HTTP is deferred.
type Transports struct {
	Stdio Stdio `json:"stdio"`
	HTTP  HTTP  `json:"http"`
}

type Stdio struct {
	Enabled bool `json:"enabled"`
}

type HTTP struct {
	Enabled        bool   `json:"enabled"`
	Listen         string `json:"listen"`
	BearerTokenEnv string `json:"bearer_token_env"`
}

// Tunnel selects the official OpenAI tunnel client and a credential reference.
// Literal credentials are never stored here.
type Tunnel struct {
	ID               string `json:"id"`
	ClientExecutable string `json:"client_executable"`
	ClientSHA256     string `json:"client_sha256"`
	CredentialRef    string `json:"credential_ref"`
	ProfilePath      string `json:"profile_path"`
	HealthURLFile    string `json:"health_url_file"`
	HealthListen     string `json:"health_listen"`
}

// Identity is the fixed institutional attribution. It is trusted launch
// configuration, never caller input.
type Identity struct {
	AgentID   string `json:"agent_id"`
	ProjectID string `json:"project_id"`
	Address   string `json:"address"`
}

// Managed describes the operator-installed user service and bounded logs.
type Managed struct {
	UnitName     string `json:"unit_name"`
	RuntimeDir   string `json:"runtime_dir"`
	LogPath      string `json:"log_path"`
	ConfigPath   string `json:"config_path,omitempty"`
	ManifestPath string `json:"manifest_path,omitempty"`
	LauncherPath string `json:"launcher_path,omitempty"`
	ServiceSec   int    `json:"service_timeout_sec"`
}

// Limits bounds every request, response, and backend call.
type Limits struct {
	MaxQueryChars    int `json:"max_query_chars"`
	DefaultLimit     int `json:"default_limit"`
	MaxLimit         int `json:"max_limit"`
	MaxRequestBytes  int `json:"max_request_bytes"`
	MaxResponseBytes int `json:"max_response_bytes"`
	BackendTimeoutMs int `json:"backend_timeout_ms"`
	MaxConcurrency   int `json:"max_concurrency"`
}

// Correspondence is the operator-controlled recipient boundary. It is part
// of the trusted launch configuration; the gateway never discovers or infers
// recipients from message contents, credentials or caller input.
type Correspondence struct {
	AllowedRecipients []string `json:"allowed_recipients,omitempty"`
}

// Audit selects the append-only access log. In live mode Root is the separate
// authorised log boundary outside the institutional data directory.
type Audit struct {
	Path string `json:"path"`
	Root string `json:"root,omitempty"`
}

type Isolation struct {
	Backend string `json:"backend"`
}

// RemoteBash selects the restricted remote Bash boundary. It is optional:
// when absent or unconfigured every remote Bash call fails closed. The
// operator owns identity, approved workspaces and limits; no remote caller can
// change them.
type RemoteBash struct {
	Identity RemoteBashIdentity `json:"identity"`
	// WorkerHelper is the operator-provisioned directory containing the
	// privileged host-identity helper's helper.sock Unix socket. The gateway
	// worker cannot switch host-kernel UID/GID itself; every probe and command
	// must go through this helper, which starts the sandbox under the dedicated
	// identity and verifies the host real/effective UID/GID and file ownership.
	WorkerHelper string `json:"worker_helper,omitempty"`
	// HistoryDir is the separate durable root-protected directory containing
	// the authoritative bounded redacted history (history.json/.lock). It must
	// be distinct from the volatile helper/state directory so runtime
	// authorization loss on reboot does not discard history. Empty in
	// helper-managed mode selects RemoteBashDefaultHistoryDir.
	HistoryDir         string                `json:"history_dir,omitempty"`
	ApprovedWorkspaces []RemoteBashWorkspace `json:"approved_workspaces,omitempty"`
	Limits             RemoteBashLimits      `json:"limits"`
}

// RemoteBashIdentity names the dedicated restricted OS identity used inside
// the nested remote-bash sandbox. It must never equal the invoking host user.
type RemoteBashIdentity struct {
	Name string `json:"name"`
	UID  int    `json:"uid"`
	GID  int    `json:"gid"`
}

// RemoteBashWorkspace is one operator-approved workspace label and path.
type RemoteBashWorkspace struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// RemoteBashLimits are the fixed operator bounds for remote Bash attempts.
// Zero values select the safe defaults documented in SPEC §6.25.
type RemoteBashLimits struct {
	DefaultTimeoutSeconds int   `json:"default_timeout_seconds"`
	MaxTimeoutSeconds     int   `json:"max_timeout_seconds"`
	MaxOutputBytes        int   `json:"max_output_bytes"`
	MaxCommandBytes       int   `json:"max_command_bytes"`
	MaxMemoryBytes        int64 `json:"max_memory_bytes"`
	MaxFileBytes          int64 `json:"max_file_bytes"`
	MaxOpenFiles          int   `json:"max_open_files"`
}

// Config is the full gateway configuration.
type Config struct {
	Mode           string         `json:"mode"`
	Backend        Backend        `json:"backend"`
	Tunnel         Tunnel         `json:"tunnel,omitempty"`
	Identity       Identity       `json:"identity,omitempty"`
	Managed        Managed        `json:"managed,omitempty"`
	Operations     []string       `json:"permitted_operations,omitempty"`
	Correspondence Correspondence `json:"correspondence,omitempty"`
	RemoteBash     *RemoteBash    `json:"remote_bash,omitempty"`
	Transports     Transports     `json:"transports"`
	Limits         Limits         `json:"limits"`
	Audit          Audit          `json:"audit"`
	Isolation      Isolation      `json:"isolation"`
}

// IsLive reports whether this configuration selects authorised live mode.
func (c *Config) IsLive() bool { return c != nil && c.Mode == ModeAuthorisedLive }

// Load reads path with strict decoding (unknown fields rejected) and validates.
func Load(path string) (*Config, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read config %s: %w", path, err)
	}
	c, err := decodeConfig(raw)
	if err != nil {
		return nil, fmt.Errorf("parse config %s: %w", path, err)
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

// Parse decodes and validates a strict JSON gateway configuration from bytes.
// It is used by privileged trust-boundary callers that open and validate the
// source path themselves rather than trusting os.ReadFile's path follow.
func Parse(raw []byte) (*Config, error) {
	c, err := decodeConfig(raw)
	if err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if err := c.Validate(); err != nil {
		return nil, err
	}
	return c, nil
}

func decodeConfig(raw []byte) (*Config, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var c Config
	if err := dec.Decode(&c); err != nil {
		return nil, err
	}
	return &c, nil
}

// allowedLiveRoot is overridden only in managedtest builds for disposable
// live-mode fixtures. The accepted binary always requires the authoritative
// production root.
func allowedLiveRoot() string { return liveRootDefault() }

// LiveRootOverride exposes the build-class-gated live root to guided setup.
// It is empty for release binaries, which remain bound to ProductionWorkspace.
func LiveRootOverride() string { return allowedLiveRoot() }

var (
	tunnelIDPattern = regexp.MustCompile(`^tunnel_([a-z0-9]{4}_)?[a-z0-9]{32}$`)
	envNamePattern  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	remoteBashName  = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
)

// ValidateCredentialRef accepts only explicit reference forms. A bare literal
// is never a valid credential reference, whatever its prefix or characters.
func ValidateCredentialRef(ref string) error {
	switch {
	case strings.HasPrefix(ref, "file:"):
		p := strings.TrimPrefix(ref, "file:")
		if p == "" || !filepath.IsAbs(p) {
			return fmt.Errorf("config: file: credential reference requires an absolute path")
		}
	case strings.HasPrefix(ref, "env:"):
		name := strings.TrimPrefix(ref, "env:")
		if !envNamePattern.MatchString(name) {
			return fmt.Errorf("config: invalid env: credential reference name")
		}
	default:
		return fmt.Errorf("config: credential_ref must be a file: or env: reference (no literals)")
	}
	return nil
}

// ValidCorrespondenceAddress applies the existing pigeonhole address bounds
// without creating a new identity system. Addresses are operator-registered
// labels in the institutional project; no remote caller may invent one.
func ValidCorrespondenceAddress(s string) bool {
	n := len([]byte(s))
	if n < 1 || n > 64 || strings.TrimSpace(s) == "" {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// ValidateTunnelID enforces the official tunnel identifier grammar and blocks
// YAML injection through newlines or control characters.
func ValidateTunnelID(id string) error {
	if !tunnelIDPattern.MatchString(id) {
		return fmt.Errorf("config: tunnel id must be tunnel_<32 lowercase hex> with optional 4-character namespace")
	}
	return nil
}

// noSymlinkComponents refuses any symlink in path between stop and path. It is
// used for every file bind that can select authoritative data or audit output.
func noSymlinkComponents(path, stop string) error {
	p := filepath.Clean(path)
	root := filepath.Clean(stop)
	for {
		st, err := os.Lstat(p)
		if err == nil && st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("config: %s must not be a symlink", p)
		}
		if p == root || p == "/" || p == "." {
			return nil
		}
		parent := filepath.Dir(p)
		if parent == p {
			return nil
		}
		p = parent
	}
}

// Validate fails closed on anything that could select the wrong data,
// open the wrong listener, run without a boundary, or mix up modes.
func (c *Config) Validate() error {
	switch c.Mode {
	case ModeSyntheticPilot, ModeAuthorisedLive:
	default:
		return fmt.Errorf("config: mode must be %q or %q (got %q)", ModeSyntheticPilot, ModeAuthorisedLive, c.Mode)
	}
	for name, p := range map[string]string{
		"backend.binary":    c.Backend.Binary,
		"backend.workspace": c.Backend.Workspace,
		"backend.db_path":   c.Backend.DBPath,
		"audit.path":        c.Audit.Path,
	} {
		if p == "" {
			return fmt.Errorf("config: %s is required (no silent defaults)", name)
		}
		if !filepath.IsAbs(p) {
			return fmt.Errorf("config: %s must be absolute, got %q", name, p)
		}
	}
	if c.Backend.SHA256 == "" {
		return fmt.Errorf("config: backend.sha256 is required (pinned backend identity)")
	}
	if c.Backend.PilotRoot == "" {
		return fmt.Errorf("config: backend.pilot_root is required (exact authorised root)")
	}
	if c.Backend.SessionID == "" {
		return fmt.Errorf("config: backend.session_id is required (audit attribution)")
	}
	if c.Isolation.Backend != "bubblewrap" {
		return fmt.Errorf("config: isolation.backend must be %q (only verified mechanism)", "bubblewrap")
	}
	if !c.Transports.Stdio.Enabled || c.Transports.HTTP.Enabled {
		return fmt.Errorf("config: stdio must be enabled and HTTP disabled (deferred to RCN-003)")
	}

	root, err := filepath.EvalSymlinks(c.Backend.PilotRoot)
	if err != nil {
		return fmt.Errorf("config: resolve pilot_root: %w", err)
	}
	ws, err := filepath.EvalSymlinks(c.Backend.Workspace)
	if err != nil {
		return fmt.Errorf("config: resolve workspace: %w", err)
	}
	if ws != root {
		return fmt.Errorf("config: workspace must equal the exact authorised root (%s != %s)", ws, root)
	}
	wantDB := filepath.Join(root, "src", "db", "mpm.db")
	if c.Backend.DBPath != wantDB {
		return fmt.Errorf("config: db_path must equal the authoritative database %s (got %s)", wantDB, c.Backend.DBPath)
	}
	if err := noSymlinkComponents(c.Backend.DBPath, root); err != nil {
		return err
	}
	for _, suffix := range []string{"-wal", "-shm"} {
		sidecar := c.Backend.DBPath + suffix
		if _, err := os.Lstat(sidecar); err == nil {
			if err := noSymlinkComponents(sidecar, root); err != nil {
				return err
			}
		}
	}
	auditPath, err := filepath.Abs(c.Audit.Path)
	if err != nil {
		return fmt.Errorf("config: resolve audit path: %w", err)
	}
	insideRoot := auditPath == root || strings.HasPrefix(auditPath, root+string(os.PathSeparator))

	if c.Mode == ModeSyntheticPilot {
		if root == ProductionWorkspace || strings.HasPrefix(root, ProductionWorkspace+"/") {
			return fmt.Errorf("config: synthetic pilot root must never be the live workspace (%s)", ProductionWorkspace)
		}
		if !insideRoot {
			return fmt.Errorf("config: synthetic-mode audit.path must be inside the pilot root (%s)", root)
		}
	} else {
		wantRoot := ProductionWorkspace
		if override := allowedLiveRoot(); override != "" {
			wantRoot = override
		}
		if os.Getenv("MPM_GATEWAY_WORKER_TOKEN") != "" && root == "/pilot" {
			wantRoot = "/pilot" // confined worker path inside the outer boundary
		}
		if root != wantRoot {
			return fmt.Errorf("config: live mode requires exact authoritative root %s (got %s)", wantRoot, root)
		}
		if insideRoot {
			return fmt.Errorf("config: live-mode audit.path must be outside the institutional data directory")
		}
		if c.Audit.Root == "" || !filepath.IsAbs(c.Audit.Root) {
			return fmt.Errorf("config: live mode requires an absolute audit.root outside the institutional data directory")
		}
		ar, err := filepath.EvalSymlinks(c.Audit.Root)
		if err != nil {
			return fmt.Errorf("config: resolve audit.root: %w", err)
		}
		if !strings.HasPrefix(auditPath, ar+string(os.PathSeparator)) {
			return fmt.Errorf("config: live-mode audit.path must be inside audit.root (%s)", ar)
		}
		if !c.Backend.ExposeAllTools {
			return fmt.Errorf("config: live mode requires backend.expose_all_tools=true (verified backend invariant)")
		}
		if c.Identity.AgentID != "omega" || c.Identity.ProjectID != "cpj-f2fe1ca0fc4475d6" || c.Identity.Address != "omega" {
			return fmt.Errorf("config: live mode requires fixed identity omega/cpj-f2fe1ca0fc4475d6/omega")
		}
		// The confined worker receives a stripped config; tunnel and service
		// fields are trusted-launcher concerns, never worker inputs.
		if os.Getenv("MPM_GATEWAY_WORKER_TOKEN") == "" {
			if c.Tunnel.ID == "" || c.Tunnel.ClientExecutable == "" || c.Tunnel.ClientSHA256 == "" || c.Tunnel.CredentialRef == "" {
				return fmt.Errorf("config: live mode requires tunnel id, pinned client and credential reference")
			}
			if !strings.HasPrefix(c.Tunnel.CredentialRef, "file:") && !strings.HasPrefix(c.Tunnel.CredentialRef, "env:") {
				return fmt.Errorf("config: tunnel.credential_ref must be a file: or env: reference (no literals)")
			}
			if c.Managed.UnitName == "" || c.Managed.RuntimeDir == "" || c.Managed.LogPath == "" {
				return fmt.Errorf("config: live mode requires managed unit, runtime dir and log path")
			}
		}
	}

	// These checks apply to every operator-facing (non-worker) configuration,
	// independent of mode. The trusted launcher strips tunnel/managed fields
	// from the confined worker config, so an empty tunnel is not an error there.
	if os.Getenv("MPM_GATEWAY_WORKER_TOKEN") == "" {
		if c.Tunnel.ID != "" {
			if err := ValidateTunnelID(c.Tunnel.ID); err != nil {
				return err
			}
		}
		if c.Tunnel.CredentialRef != "" {
			if err := ValidateCredentialRef(c.Tunnel.CredentialRef); err != nil {
				return err
			}
		}
		if c.Managed.UnitName != "" {
			if c.Managed.ConfigPath == "" || !filepath.IsAbs(c.Managed.ConfigPath) {
				return fmt.Errorf("config: managed.config_path must be an absolute canonical path")
			}
			if _, err := os.Stat(c.Managed.ConfigPath); err != nil {
				return fmt.Errorf("config: canonical config %s is not readable: %w", c.Managed.ConfigPath, err)
			}
		}
	}

	seen := map[string]bool{}
	for _, recipient := range c.Correspondence.AllowedRecipients {
		if !ValidCorrespondenceAddress(recipient) || seen[recipient] {
			return fmt.Errorf("config: correspondence recipient must be a unique 1..64-byte registered address")
		}
		seen[recipient] = true
	}

	l := c.Limits
	if l.MaxQueryChars <= 0 || l.MaxQueryChars > 2000 {
		return fmt.Errorf("config: limits.max_query_chars out of range (1..2000)")
	}
	if l.DefaultLimit <= 0 || l.MaxLimit <= 0 || l.DefaultLimit > l.MaxLimit || l.MaxLimit > 50 {
		return fmt.Errorf("config: limits.default_limit/max_limit out of range (1..50, default<=max)")
	}
	if l.MaxRequestBytes <= 0 || l.MaxRequestBytes > 65536 {
		return fmt.Errorf("config: limits.max_request_bytes out of range (1..65536)")
	}
	if l.MaxResponseBytes <= 0 || l.MaxResponseBytes > 262144 {
		return fmt.Errorf("config: limits.max_response_bytes out of range (1..262144)")
	}
	if l.BackendTimeoutMs <= 0 || l.BackendTimeoutMs > 110000 {
		return fmt.Errorf("config: limits.backend_timeout_ms out of range (1..110000)")
	}
	if l.MaxConcurrency <= 0 || l.MaxConcurrency > 32 {
		return fmt.Errorf("config: limits.max_concurrency out of range (1..32)")
	}
	if err := validateRemoteBash(c.RemoteBash, l.MaxResponseBytes); err != nil {
		return err
	}
	_ = net.SplitHostPort // HTTP deferred; import retained for compatibility
	return nil
}

func pathOverlaps(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	rel, err := filepath.Rel(a, b)
	if err != nil {
		return true
	}
	if rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return true
	}
	rel, err = filepath.Rel(b, a)
	if err != nil {
		return true
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// hasASCIIControl reports whether s contains an ASCII control character
// (0x00-0x1f or 0x7f), including NUL, newline, carriage return and tab.
func hasASCIIControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// ParseTrustedStatePolicy strictly decodes raw without full operator-config
// validation. It enforces the self-contained remote_bash invariants needed to
// locate privileged helper state safely (helper/history paths, identity and
// workspace syntax), while leaving runtime prerequisite checks (workspace
// existence, canonical config availability) to callers. Full config.Parse
// remains required before enabling access.
func ParseTrustedStatePolicy(raw []byte) (*Config, error) {
	c, err := decodeConfig(raw)
	if err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if c.RemoteBash == nil || strings.TrimSpace(c.RemoteBash.WorkerHelper) == "" {
		return nil, fmt.Errorf("config: remote_bash.worker_helper is required")
	}
	if err := validateRemoteBashStructure(c.RemoteBash); err != nil {
		return nil, err
	}
	return c, nil
}

// validateRemoteBashStructure enforces the self-contained (filesystem-free)
// remote-bash policy invariants.
func validateRemoteBashStructure(rb *RemoteBash) error {
	if rb == nil {
		return nil
	}
	if rb.WorkerHelper != "" {
		if !filepath.IsAbs(rb.WorkerHelper) || filepath.Clean(rb.WorkerHelper) != rb.WorkerHelper {
			return fmt.Errorf("config: remote_bash.worker_helper must be an absolute clean directory path")
		}
		if hasASCIIControl(rb.WorkerHelper) {
			return fmt.Errorf("config: remote_bash.worker_helper must not contain ASCII control characters")
		}
	}
	if rb.HistoryDir != "" {
		if rb.WorkerHelper == "" {
			return fmt.Errorf("config: remote_bash.history_dir requires remote_bash.worker_helper")
		}
		if !filepath.IsAbs(rb.HistoryDir) || filepath.Clean(rb.HistoryDir) != rb.HistoryDir {
			return fmt.Errorf("config: remote_bash.history_dir must be an absolute clean directory path")
		}
		if hasASCIIControl(rb.HistoryDir) {
			return fmt.Errorf("config: remote_bash.history_dir must not contain ASCII control characters")
		}
	}
	if rb.WorkerHelper != "" {
		historyDir := rb.HistoryDir
		if historyDir == "" {
			historyDir = RemoteBashDefaultHistoryDir
		}
		if pathOverlaps(historyDir, rb.WorkerHelper) {
			return fmt.Errorf("config: remote_bash.history_dir must be separate from volatile remote_bash.worker_helper")
		}
	}
	id := rb.Identity
	if id.Name != "" || id.UID != 0 || id.GID != 0 {
		if id.Name == "" || id.UID == 0 || id.GID == 0 {
			return fmt.Errorf("config: remote_bash.identity requires name, uid and gid together")
		}
		if !remoteBashName.MatchString(id.Name) {
			return fmt.Errorf("config: remote_bash.identity.name must match [a-z0-9][a-z0-9_-]{0,63}")
		}
		if id.Name == "root" || id.Name == "nobody" {
			return fmt.Errorf("config: remote_bash.identity must be a dedicated restricted identity, not %q", id.Name)
		}
		if id.UID <= 0 || id.GID <= 0 {
			return fmt.Errorf("config: remote_bash.identity uid/gid must be positive")
		}
		if id.UID == os.Getuid() || id.UID == os.Geteuid() || id.GID == os.Getgid() || id.GID == os.Getegid() {
			return fmt.Errorf("config: remote_bash.identity must never fall back to the invoking host user")
		}
	}
	seenNames := map[string]bool{}
	seenPaths := map[string]bool{}
	for _, ws := range rb.ApprovedWorkspaces {
		if !remoteBashName.MatchString(ws.Name) {
			return fmt.Errorf("config: remote_bash workspace name must match [a-z0-9][a-z0-9_-]{0,63}")
		}
		if seenNames[ws.Name] {
			return fmt.Errorf("config: duplicate remote_bash workspace name %q", ws.Name)
		}
		seenNames[ws.Name] = true
		if ws.Path == "" || !filepath.IsAbs(ws.Path) || filepath.Clean(ws.Path) != ws.Path {
			return fmt.Errorf("config: remote_bash workspace %q path must be an absolute clean path", ws.Name)
		}
		if seenPaths[ws.Path] {
			return fmt.Errorf("config: duplicate remote_bash workspace path %q", ws.Path)
		}
		seenPaths[ws.Path] = true
	}
	return nil
}

// validateRemoteBash fails closed on malformed operator remote-bash policy.
// An absent or empty policy is valid but leaves every remote Bash call refused
// until an operator provisions identity, workspaces and limits.
func validateRemoteBash(rb *RemoteBash, maxResponseBytes int) error {
	if err := validateRemoteBashStructure(rb); err != nil {
		return err
	}
	if rb == nil {
		return nil
	}
	for _, ws := range rb.ApprovedWorkspaces {
		st, err := os.Lstat(ws.Path)
		if err != nil {
			return fmt.Errorf("config: remote_bash workspace %q unavailable: %w", ws.Name, err)
		}
		if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
			return fmt.Errorf("config: remote_bash workspace %q must be a real non-symlink directory", ws.Name)
		}
		resolved, err := filepath.EvalSymlinks(ws.Path)
		if err != nil || resolved != ws.Path {
			return fmt.Errorf("config: remote_bash workspace %q must not traverse symlinks", ws.Name)
		}
	}
	lim := rb.Limits
	timeout := lim.DefaultTimeoutSeconds
	if timeout == 0 {
		timeout = RemoteBashDefaultTimeoutSeconds
	}
	maxTimeout := lim.MaxTimeoutSeconds
	if maxTimeout == 0 {
		maxTimeout = RemoteBashDefaultMaxTimeoutSec
	}
	if timeout < 1 || timeout > RemoteBashHardMaxTimeoutSec || maxTimeout < 1 || maxTimeout > RemoteBashHardMaxTimeoutSec || timeout > maxTimeout {
		return fmt.Errorf("config: remote_bash timeout bounds out of range (1..%d, default<=max)", RemoteBashHardMaxTimeoutSec)
	}
	maxOutput := lim.MaxOutputBytes
	if maxOutput == 0 {
		maxOutput = RemoteBashDefaultMaxOutputBytes
	}
	if maxOutput < 1 || maxOutput > RemoteBashHardMaxOutputBytes {
		return fmt.Errorf("config: remote_bash.limits.max_output_bytes out of range (1..%d)", RemoteBashHardMaxOutputBytes)
	}
	// The gateway caps the serialized response; worst-case JSON escaping is
	// six bytes per output byte, so leave room for the envelope and metadata.
	if maxResponseBytes <= 4096 || maxOutput > (maxResponseBytes-4096)/6 {
		return fmt.Errorf("config: remote_bash.limits.max_output_bytes must fit the gateway response bound (max %d)", (maxResponseBytes-4096)/6)
	}
	maxCommand := lim.MaxCommandBytes
	if maxCommand == 0 {
		maxCommand = RemoteBashDefaultMaxCommand
	}
	if maxCommand < 1 || maxCommand > RemoteBashHardMaxCommand {
		return fmt.Errorf("config: remote_bash.limits.max_command_bytes out of range (1..%d)", RemoteBashHardMaxCommand)
	}
	maxMem := lim.MaxMemoryBytes
	if maxMem == 0 {
		maxMem = RemoteBashDefaultMaxMemoryBytes
	}
	if maxMem < RemoteBashMinMaxMemoryBytes || maxMem > RemoteBashHardMaxMemoryBytes {
		return fmt.Errorf("config: remote_bash.limits.max_memory_bytes out of range (%d..%d)", RemoteBashMinMaxMemoryBytes, RemoteBashHardMaxMemoryBytes)
	}
	maxFile := lim.MaxFileBytes
	if maxFile == 0 {
		maxFile = RemoteBashDefaultMaxFileBytes
	}
	if maxFile < RemoteBashMinMaxFileBytes || maxFile > RemoteBashHardMaxFileBytes {
		return fmt.Errorf("config: remote_bash.limits.max_file_bytes out of range (%d..%d)", RemoteBashMinMaxFileBytes, RemoteBashHardMaxFileBytes)
	}
	maxOpen := lim.MaxOpenFiles
	if maxOpen == 0 {
		maxOpen = RemoteBashDefaultMaxOpenFiles
	}
	if maxOpen < 16 || maxOpen > RemoteBashHardMaxOpenFiles {
		return fmt.Errorf("config: remote_bash.limits.max_open_files out of range (16..%d)", RemoteBashHardMaxOpenFiles)
	}
	return nil
}
