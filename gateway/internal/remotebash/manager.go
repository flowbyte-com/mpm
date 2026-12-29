// Package remotebash implements the restricted remote Bash runner and its
// bounded private attempt history for the MPM gateway.
//
// The package is used in two places:
//   - the confined gateway worker executes remote Bash attempts in a nested
//     bubblewrap sandbox under an operator-configured dedicated OS identity;
//   - the local operator-only gateway CLI reads/writes the private enablement
//     state and history on the host workspace.
//
// Remote callers cannot enable/disable the feature, change policy, limits,
// permissions or identity. The default when state is missing is disabled.
package remotebash

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
)

const (
	DefaultTimeout      = config.RemoteBashDefaultTimeoutSeconds * time.Second
	MaxTimeout          = config.RemoteBashHardMaxTimeoutSec * time.Second
	DefaultMaxOutput    = config.RemoteBashDefaultMaxOutputBytes
	MaxMaxOutput        = config.RemoteBashHardMaxOutputBytes
	DefaultMaxCommand   = config.RemoteBashDefaultMaxCommand
	MaxCommand          = config.RemoteBashHardMaxCommand
	MaxHistoryEntries   = 1000
	DefaultHistoryLimit = 50
	StateVersion        = 1
	ModeVersion         = 1
	DefaultDisablePoll  = 100 * time.Millisecond
	DefaultKillGrace    = 500 * time.Millisecond
	DefaultProbeTimeout = 10 * time.Second
	DefaultCommandWait  = 250 * time.Millisecond
)

// Outcome and reason vocabulary shared by runner, history and CLI.
const (
	OutcomeRunning   = "running"
	OutcomeSuccess   = "success"
	OutcomeFailed    = "failed"
	OutcomeTimeout   = "timeout"
	OutcomeCancelled = "cancelled"
	OutcomeRefused   = "refused"

	ReasonDisabled              = "disabled"
	ReasonStateInvalid          = "state_invalid"
	ReasonConfigInvalid         = "config_invalid"
	ReasonUnconfigured          = "remote_bash_unconfigured"
	ReasonWorkspace             = "workspace_not_approved"
	ReasonIdentity              = "identity_unavailable"
	ReasonIsolation             = "isolation_unavailable"
	ReasonAuditAvailable        = "audit_unavailable"
	ReasonAuditWrite            = "audit_write_failed"
	ReasonEmptyCommand          = "empty_command"
	ReasonCommandTooLong        = "command_too_long"
	ReasonInvalidWorkspace      = "invalid_workspace"
	ReasonStartFailed           = "start_failed"
	ReasonShellUnavailable      = "shell_unavailable"
	ReasonLocalAuthority        = "local_authority_required"
	ReasonTimeoutExpired        = "timeout"
	ReasonCancelRequested       = "cancelled"
	ReasonDisabledRun           = "disabled"
	ReasonHistoryUnavailable    = "history_unavailable"
	ReasonModeChanged           = "mode_changed"
	ReasonHomeAccessUnavailable = "home_access_unavailable"

	ModeSandbox = "sandbox"
	ModeHome    = "home"

	HomeExposureWarning = "home mode grants the remote command read/write access to all operator-user readable/writable home files, including configuration, credentials, keys, shell history, gateway config, the MPM repository/database and audit logs"
)

// State is the local operator enablement state. Missing state means disabled.
type State struct {
	Version          int    `json:"version"`
	Enabled          bool   `json:"enabled"`
	UpdatedAt        int64  `json:"updated_at,omitempty"`
	UpdatedAtRFC3339 string `json:"updated_at_rfc3339,omitempty"`
}

// ModeState is the local operator execution mode. Missing mode state means
// sandbox, the restricted default.
type ModeState struct {
	Version          int    `json:"version"`
	Mode             string `json:"mode"`
	UpdatedAt        int64  `json:"updated_at,omitempty"`
	UpdatedAtRFC3339 string `json:"updated_at_rfc3339,omitempty"`
}

// HomeTarget is the validated operator home identity/path used only in home
// mode. It is derived from the root helper's allowed uid/gid and /etc/passwd.
type HomeTarget struct {
	Name  string `json:"name,omitempty"`
	UID   int    `json:"uid,omitempty"`
	GID   int    `json:"gid,omitempty"`
	Path  string `json:"path,omitempty"`
	Valid bool   `json:"valid"`
	Error string `json:"error,omitempty"`
}

// Attempt is one bounded private history record. It deliberately carries no
// stdout/stderr, environment, output path or raw command text.
type Attempt struct {
	ID                  string `json:"id"`
	StartedAt           int64  `json:"started_at"`
	StartedAtRFC3339    string `json:"started_at_rfc3339"`
	CompletedAt         int64  `json:"completed_at,omitempty"`
	CompletedAtRFC3339  string `json:"completed_at_rfc3339,omitempty"`
	DurationMs          int64  `json:"duration_ms"`
	Outcome             string `json:"outcome"`
	ExitCode            *int   `json:"exit_code,omitempty"`
	Reason              string `json:"reason,omitempty"`
	Workspace           string `json:"workspace,omitempty"`
	Command             string `json:"command"`
	CommandRedacted     bool   `json:"command_redacted"`
	CommandTruncated    bool   `json:"command_truncated"`
	OutputBytes         int64  `json:"output_bytes,omitempty"`
	OutputTruncated     bool   `json:"output_truncated,omitempty"`
	ProcessGroupCleaned bool   `json:"process_group_cleaned,omitempty"`
	Mode                string `json:"mode,omitempty"`
}

// Status is the read-only projection returned by the local operator CLI.
type Status struct {
	Enabled                  bool        `json:"enabled"`
	DefaultEnabled           bool        `json:"default_enabled"`
	LocalOperatorControlOnly bool        `json:"local_operator_control_only"`
	RemoteSurface            bool        `json:"remote_surface"`
	StateValid               bool        `json:"state_valid"`
	Configured               bool        `json:"configured"`
	ApprovedWorkspaces       []string    `json:"approved_workspaces"`
	IdentityName             string      `json:"identity_name,omitempty"`
	IdentityUID              int         `json:"identity_uid,omitempty"`
	IdentityGID              int         `json:"identity_gid,omitempty"`
	WorkerHelper             string      `json:"worker_helper,omitempty"`
	HistoryDir               string      `json:"history_dir,omitempty"`
	PrerequisitesValid       bool        `json:"prerequisites_valid"`
	PrerequisiteBlockers     []string    `json:"prerequisite_blockers"`
	IsolationProbeVerified   bool        `json:"isolation_probe_verified"`
	HistoryCount             int         `json:"history_count"`
	HistoryLimit             int         `json:"history_limit"`
	HistoryRedactedCount     int         `json:"history_redacted_count"`
	DefaultTimeoutSeconds    int64       `json:"default_timeout_seconds"`
	MaxTimeoutSeconds        int64       `json:"max_timeout_seconds"`
	DefaultMaxOutputBytes    int         `json:"default_max_output_bytes"`
	MaxOutputBytesLimit      int         `json:"max_output_bytes_limit"`
	MaxCommandBytes          int         `json:"max_command_bytes"`
	HistoryProtection        string      `json:"history_protection"`
	IsolationPolicy          string      `json:"isolation_policy"`
	Mode                     string      `json:"mode"`
	ModeValid                bool        `json:"mode_valid"`
	ModeUpdatedAt            int64       `json:"mode_updated_at,omitempty"`
	ModeUpdatedAtRFC3339     string      `json:"mode_updated_at_rfc3339,omitempty"`
	Effective                string      `json:"effective"`
	ModeBlockers             []string    `json:"mode_blockers"`
	HomeTarget               *HomeTarget `json:"home_target,omitempty"`
	HomeExposureWarning      string      `json:"home_exposure_warning,omitempty"`
}

// Manager owns remote-bash state, history and execution for one workspace.
type Manager struct {
	// Root is the workspace root containing the private remote-bash directory.
	// In the confined gateway worker this is /pilot; on the host it is the
	// operator-configured pilot_root.
	Root string
	// Config is the operator-owned remote-bash policy. Nil means unconfigured.
	Config *config.RemoteBash
	// Now is the clock seam; nil means time.Now.
	Now func() time.Time
	// WaitDelay bounds pipe draining after a terminated child exits.
	WaitDelay time.Duration
	// DisablePollInterval bounds how quickly an operator disable terminates an
	// active command.
	DisablePollInterval time.Duration
	// BwrapPath is the verified isolator binary.
	BwrapPath string
	// BashPath is the shell path inside the nested sandbox.
	BashPath string
	// PasswdPath is the account database used to verify the dedicated identity.
	PasswdPath string

	selfUID int
	selfGID int

	// runner is the sandbox execution boundary. Production always uses
	// helperRunner, which requires the operator-provisioned privileged
	// host-identity helper; tests in this package may substitute a
	// deterministic supervision fixture without touching any production path.
	runner sandboxRunner

	// stateDir overrides the private volatile authorization state directory.
	// The privileged helper sets it to <worker_helper>/state; normal managers
	// derive it from the workspace or helper directory.
	stateDir string
	// historyDir overrides the separate durable history directory. The
	// privileged helper sets it from remote_bash.history_dir (or the default
	// under /var/lib); normal managers derive it similarly.
	historyDir string

	activeMu sync.Mutex
	active   map[string]bool
}

// New returns a Manager rooted at workspace.
func New(workspace string, rb *config.RemoteBash) *Manager {
	return &Manager{
		Root:                workspace,
		Config:              rb,
		Now:                 time.Now,
		WaitDelay:           DefaultCommandWait,
		DisablePollInterval: DefaultDisablePoll,
		BwrapPath:           "/usr/bin/bwrap",
		BashPath:            "/usr/bin/bash",
		PasswdPath:          "/etc/passwd",
		selfUID:             os.Getuid(),
		selfGID:             os.Getgid(),
		runner:              helperRunner{},
		active:              map[string]bool{},
	}
}

func (m *Manager) now() time.Time {
	if m != nil && m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) root() string {
	if m != nil {
		return m.Root
	}
	return ""
}

func (m *Manager) stateDirPath() string {
	if m != nil && m.stateDir != "" {
		return m.stateDir
	}
	if m != nil && m.Config != nil && strings.TrimSpace(m.Config.WorkerHelper) != "" {
		return filepath.Join(m.Config.WorkerHelper, "state")
	}
	return filepath.Join(m.root(), "remote-bash")
}

func configuredHistoryDir(rb *config.RemoteBash) string {
	if rb != nil && strings.TrimSpace(rb.HistoryDir) != "" {
		return rb.HistoryDir
	}
	return config.RemoteBashDefaultHistoryDir
}

func (m *Manager) historyDirPath() string {
	if m != nil && m.historyDir != "" {
		return m.historyDir
	}
	if m != nil && m.helperManaged() {
		return configuredHistoryDir(m.Config)
	}
	return filepath.Join(m.root(), "remote-bash")
}

// helperManaged reports whether the operator configured the privileged
// host-identity helper. In that mode volatile state lives in the root-owned
// helper state directory and durable history lives in the separate root-owned
// history directory; the helper independently enforces enablement, audit and
// trusted prerequisites.
func (m *Manager) helperManaged() bool {
	return m != nil && m.Config != nil && strings.TrimSpace(m.Config.WorkerHelper) != ""
}

// requireHelperOperator refuses privileged helper state reads/writes unless
// the caller is the root operator and the helper/socket directory is trusted.
// A same-UID gateway peer cannot use the local operator control surface.
func (m *Manager) requireHelperOperator() error {
	if !m.helperManaged() || m.stateDir != "" {
		return nil
	}
	if os.Geteuid() != 0 {
		return fmt.Errorf("remote bash operator control for the privileged helper requires root (run with sudo)")
	}
	if err := validateTrustedDir(m.Config.WorkerHelper, trustedOperatorUID, true, false); err != nil {
		return fmt.Errorf("remote bash helper directory trust: %w", err)
	}
	if err := validateStateStoreTrust(m.stateDirPath(), trustedOperatorUID); err != nil {
		return fmt.Errorf("remote bash helper state trust: %w", err)
	}
	return nil
}

// requireHelperHistoryOperator additionally validates the separate durable
// history directory for host-side status/history reads.
func (m *Manager) requireHelperHistoryOperator() error {
	if err := m.requireHelperOperator(); err != nil {
		return err
	}
	if !m.helperManaged() || m.stateDir != "" {
		return nil
	}
	if err := validateHistoryStoreTrust(m.historyDirPath(), trustedOperatorUID); err != nil {
		return fmt.Errorf("remote bash helper history trust: %w", err)
	}
	return nil
}

func (m *Manager) statePath() string       { return filepath.Join(m.stateDirPath(), "state.json") }
func (m *Manager) stateLockPath() string   { return filepath.Join(m.stateDirPath(), ".lock") }
func (m *Manager) modePath() string        { return filepath.Join(m.stateDirPath(), "mode.json") }
func (m *Manager) historyPath() string     { return filepath.Join(m.historyDirPath(), "history.json") }
func (m *Manager) historyLockPath() string { return filepath.Join(m.historyDirPath(), ".lock") }

func (m *Manager) selfIDs() (int, int) {
	if m != nil && (m.selfUID != 0 || m.selfGID != 0) {
		return m.selfUID, m.selfGID
	}
	return os.Getuid(), os.Getgid()
}

// SanitizeCommand applies the shared conservative secret/terminal sanitizer
// and bounds the stored command text. It never returns raw credential material
// when the sanitizer recognizes it.
func SanitizeCommand(raw string) (text string, redacted, truncated bool) {
	return SanitizeLine(raw, DefaultMaxCommand)
}

// CheckLocalAuthority refuses a process whose effective credentials differ
// from its real credentials (a setuid/setgid binary or equivalent), ensuring
// the local control surface never runs with elevated privilege.
func CheckLocalAuthority() error {
	return checkLocalAuthorityIDs(os.Getuid(), os.Geteuid(), os.Getgid(), os.Getegid())
}

func checkLocalAuthorityIDs(uid, euid, gid, egid int) error {
	if uid != euid {
		return fmt.Errorf("local operator authority required: effective uid %d differs from real uid %d; refusing privilege elevation", euid, uid)
	}
	if gid != egid {
		return fmt.Errorf("local operator authority required: effective gid %d differs from real gid %d; refusing privilege elevation", egid, gid)
	}
	return nil
}

// State reads the remote-bash enablement state without creating any files or
// directories. A missing file means default-off; malformed or insecure state
// fails closed with an error.
func (m *Manager) State() (State, error) {
	if err := m.requireHelperOperator(); err != nil {
		return State{}, err
	}
	if err := verifyPrivatePath(m.statePath()); err != nil {
		return State{}, err
	}
	data, err := os.ReadFile(m.statePath())
	if err != nil {
		if os.IsNotExist(err) {
			return State{Version: StateVersion, Enabled: false}, nil
		}
		return State{}, fmt.Errorf("read remote bash state: %w", err)
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return State{}, fmt.Errorf("invalid remote bash state: %w", err)
	}
	if st.Version != 0 && st.Version != StateVersion {
		return State{}, fmt.Errorf("unsupported remote bash state version %d", st.Version)
	}
	if st.Version == 0 {
		st.Version = StateVersion
	}
	return st, nil
}

// Mode reads the remote-bash execution mode without creating any files or
// directories. Missing mode state means sandbox (the restricted default);
// malformed, unknown, insecure or version-mismatched state fails closed.
func (m *Manager) Mode() (ModeState, error) {
	if err := m.requireHelperOperator(); err != nil {
		return ModeState{}, err
	}
	if err := verifyPrivatePath(m.modePath()); err != nil {
		return ModeState{}, err
	}
	data, err := os.ReadFile(m.modePath())
	if err != nil {
		if os.IsNotExist(err) {
			return ModeState{Version: ModeVersion, Mode: ModeSandbox}, nil
		}
		return ModeState{}, fmt.Errorf("read remote bash mode state: %w", err)
	}
	var ms ModeState
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ms); err != nil {
		return ModeState{}, fmt.Errorf("invalid remote bash mode state: %w", err)
	}
	var trailing interface{}
	if err := dec.Decode(&trailing); err != io.EOF {
		return ModeState{}, fmt.Errorf("invalid remote bash mode state: trailing data")
	}
	if ms.Version != ModeVersion {
		return ModeState{}, fmt.Errorf("unsupported remote bash mode state version %d", ms.Version)
	}
	if ms.Mode != ModeSandbox && ms.Mode != ModeHome {
		return ModeState{}, fmt.Errorf("invalid remote bash mode %q", ms.Mode)
	}
	return ms, nil
}

// PreflightHomeMode asks the privileged helper to validate the operator home
// target that would be used in home mode without changing the mode.
func (m *Manager) PreflightHomeMode() error {
	if !m.helperManaged() || m.stateDir != "" {
		return fmt.Errorf("%w: home mode requires the privileged remote-bash helper", ErrHomeAccessUnavailable)
	}
	ctx, cancel := context.WithTimeout(context.Background(), DefaultProbeTimeout)
	defer cancel()
	resp, err := callHelperRaw(ctx, m, helperRequest{
		Version: helperProtocolVersion, Operation: "validate",
	}, true)
	if err != nil {
		return fmt.Errorf("home mode preflight: %w", err)
	}
	if resp.ModeError != "" {
		return fmt.Errorf("home mode preflight: remote bash mode state invalid: %s", resp.ModeError)
	}
	if resp.ErrorKind == "home" {
		if resp.HomeError != "" {
			return fmt.Errorf("%w: %s", ErrHomeAccessUnavailable, resp.HomeError)
		}
		return fmt.Errorf("%w: %s", ErrHomeAccessUnavailable, helperErrText(resp))
	}
	if resp.HomeValid {
		return nil
	}
	if resp.HomeError != "" {
		return fmt.Errorf("%w: %s", ErrHomeAccessUnavailable, resp.HomeError)
	}
	return fmt.Errorf("%w: helper did not validate the operator home target", ErrHomeAccessUnavailable)
}

// SetMode atomically sets the local operator execution mode. It requires local
// operator authority and the trusted helper state directory. Setting home mode
// first validates the root-derived operator home target and refuses on failure.
func (m *Manager) SetMode(mode string) (ModeState, error) {
	if mode != ModeSandbox && mode != ModeHome {
		return ModeState{}, fmt.Errorf("remote bash mode must be %q or %q", ModeSandbox, ModeHome)
	}
	if err := CheckLocalAuthority(); err != nil {
		return ModeState{}, err
	}
	if err := m.requireHelperOperator(); err != nil {
		return ModeState{}, err
	}
	if strings.TrimSpace(m.root()) == "" && !m.helperManaged() {
		return ModeState{}, fmt.Errorf("remote bash workspace root is unavailable")
	}
	if mode == ModeHome {
		if err := m.PreflightHomeMode(); err != nil {
			return ModeState{}, err
		}
	}
	now := m.now()
	ms := ModeState{
		Version:          ModeVersion,
		Mode:             mode,
		UpdatedAt:        now.Unix(),
		UpdatedAtRFC3339: now.UTC().Format(time.RFC3339),
	}
	err := m.withStateLock(func() error {
		if err := verifyPrivatePath(m.modePath()); err != nil {
			return err
		}
		data, err := json.Marshal(ms)
		if err != nil {
			return fmt.Errorf("encode remote bash mode state: %w", err)
		}
		data = append(data, '\n')
		return atomicWritePrivate(m.modePath(), data)
	})
	if err != nil {
		return ModeState{}, err
	}
	return ms, nil
}

// SetEnabled atomically sets the local operator enablement state under the
// workspace private remote-bash directory. It requires local operator
// authority and enforces private permissions.
func (m *Manager) SetEnabled(enabled bool) (State, error) {
	if err := CheckLocalAuthority(); err != nil {
		return State{}, err
	}
	if err := m.requireHelperOperator(); err != nil {
		return State{}, err
	}
	if strings.TrimSpace(m.root()) == "" && !m.helperManaged() {
		return State{}, fmt.Errorf("remote bash workspace root is unavailable")
	}
	now := m.now()
	st := State{
		Version:          StateVersion,
		Enabled:          enabled,
		UpdatedAt:        now.Unix(),
		UpdatedAtRFC3339: now.UTC().Format(time.RFC3339),
	}
	err := m.withStateLock(func() error {
		if err := verifyPrivatePath(m.statePath()); err != nil {
			return err
		}
		data, err := json.Marshal(st)
		if err != nil {
			return fmt.Errorf("encode remote bash state: %w", err)
		}
		data = append(data, '\n')
		return atomicWritePrivate(m.statePath(), data)
	})
	if err != nil {
		return State{}, err
	}
	return st, nil
}

// Status returns the read-only remote-bash status projection. It creates no
// files or directories.
func (m *Manager) Status() (Status, error) {
	if err := m.requireHelperHistoryOperator(); err != nil {
		return Status{StateValid: false}, err
	}
	st, stateErr := m.State()
	modeState, modeErr := m.Mode()
	status := Status{
		Enabled:                  st.Enabled && stateErr == nil,
		DefaultEnabled:           false,
		LocalOperatorControlOnly: true,
		RemoteSurface:            true,
		StateValid:               stateErr == nil,
		HistoryLimit:             MaxHistoryEntries,
		DefaultTimeoutSeconds:    int64(DefaultTimeout / time.Second),
		MaxTimeoutSeconds:        int64(MaxTimeout / time.Second),
		DefaultMaxOutputBytes:    DefaultMaxOutput,
		MaxOutputBytesLimit:      MaxMaxOutput,
		MaxCommandBytes:          DefaultMaxCommand,
		HistoryProtection:        "0600 file in 0700 root-owned directory; separate durable history directory; atomic replacement under flock",
		IsolationPolicy:          "privileged host-identity helper, dedicated host uid/gid, nested bubblewrap, no network, minimal binds",
		Mode:                     ModeSandbox,
		ModeValid:                modeErr == nil,
		Effective:                "disabled",
		ModeBlockers:             []string{},
	}
	if modeErr == nil {
		status.Mode = modeState.Mode
		status.ModeUpdatedAt = modeState.UpdatedAt
		status.ModeUpdatedAtRFC3339 = modeState.UpdatedAtRFC3339
	} else {
		status.Mode = ""
	}
	if m.Config != nil {
		status.Configured = true
		status.IdentityName = m.Config.Identity.Name
		status.IdentityUID = m.Config.Identity.UID
		status.IdentityGID = m.Config.Identity.GID
		status.WorkerHelper = m.Config.WorkerHelper
		if m.helperManaged() {
			status.HistoryDir = m.historyDirPath()
		}
		for _, ws := range m.Config.ApprovedWorkspaces {
			status.ApprovedWorkspaces = append(status.ApprovedWorkspaces, ws.Name)
		}
		lim := effectiveLimits(m.Config.Limits)
		status.DefaultTimeoutSeconds = int64(lim.DefaultTimeoutSeconds)
		status.MaxTimeoutSeconds = int64(lim.MaxTimeoutSeconds)
		status.DefaultMaxOutputBytes = lim.MaxOutputBytes
		status.MaxOutputBytesLimit = lim.MaxOutputBytes
		status.MaxCommandBytes = lim.MaxCommandBytes
	}
	if status.ApprovedWorkspaces == nil {
		status.ApprovedWorkspaces = []string{}
	}
	report := m.PrerequisiteReport()
	status.PrerequisiteBlockers = report.Blockers
	status.PrerequisitesValid = len(report.Blockers) == 0
	status.IsolationProbeVerified = report.ProbeVerified
	if report.ModeValid && report.Mode != "" {
		status.Mode = report.Mode
		status.ModeValid = true
		if report.ModeUpdatedAt != 0 {
			status.ModeUpdatedAt = report.ModeUpdatedAt
			status.ModeUpdatedAtRFC3339 = report.ModeUpdatedAtRFC3339
		}
	}
	if report.ModeBlockers != nil {
		status.ModeBlockers = report.ModeBlockers
	}
	if report.HomeTarget != nil {
		status.HomeTarget = report.HomeTarget
	}
	if st.Enabled && stateErr == nil && status.ModeValid && status.PrerequisitesValid && status.IsolationProbeVerified && len(status.ModeBlockers) == 0 {
		status.Effective = status.Mode
	}
	if status.Mode == ModeHome && status.ModeValid {
		status.HomeExposureWarning = HomeExposureWarning
	}
	entries, herr := m.readHistory()
	if herr != nil {
		return status, herr
	}
	status.HistoryCount = len(entries)
	for _, e := range entries {
		if e.CommandRedacted || e.CommandTruncated {
			status.HistoryRedactedCount++
		}
	}
	if stateErr != nil {
		return status, stateErr
	}
	if modeErr != nil {
		return status, modeErr
	}
	return status, nil
}

// effectiveLimits resolves zero-valued config fields to safe defaults.
func effectiveLimits(in config.RemoteBashLimits) config.RemoteBashLimits {
	out := in
	if out.DefaultTimeoutSeconds == 0 {
		out.DefaultTimeoutSeconds = config.RemoteBashDefaultTimeoutSeconds
	}
	if out.MaxTimeoutSeconds == 0 {
		out.MaxTimeoutSeconds = config.RemoteBashDefaultMaxTimeoutSec
	}
	if out.MaxOutputBytes == 0 {
		out.MaxOutputBytes = config.RemoteBashDefaultMaxOutputBytes
	}
	if out.MaxCommandBytes == 0 {
		out.MaxCommandBytes = config.RemoteBashDefaultMaxCommand
	}
	if out.MaxMemoryBytes == 0 {
		out.MaxMemoryBytes = config.RemoteBashDefaultMaxMemoryBytes
	}
	if out.MaxFileBytes == 0 {
		out.MaxFileBytes = config.RemoteBashDefaultMaxFileBytes
	}
	if out.MaxOpenFiles == 0 {
		out.MaxOpenFiles = config.RemoteBashDefaultMaxOpenFiles
	}
	return out
}

var processLockMu sync.Mutex

// withStateLock creates/verifies the private state directory and performs fn
// while holding both the in-process mutex and an exclusive kernel flock on the
// state lock file.
func (m *Manager) withStateLock(fn func() error) error {
	return m.withDirLock(m.stateDirPath(), m.stateLockPath(), fn)
}

// withHistoryLock creates/verifies the private history directory and performs
// fn while holding both the in-process mutex and an exclusive kernel flock on
// the history lock file.
func (m *Manager) withHistoryLock(fn func() error) error {
	return m.withDirLock(m.historyDirPath(), m.historyLockPath(), fn)
}

func (m *Manager) withDirLock(dir, lockPath string, fn func() error) error {
	if err := ensurePrivateDir(dir); err != nil {
		return err
	}
	processLockMu.Lock()
	defer processLockMu.Unlock()

	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("open remote bash lock: %w", err)
	}
	defer f.Close()
	if err := verifyPrivateFileInfo(lockPath, f); err != nil {
		return err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("flock remote bash lock: %w", err)
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()
	return fn()
}

// ensurePrivateDir creates dir with 0700 when missing and verifies it is a
// real directory owned by the current user with no group/other access.
func ensurePrivateDir(dir string) error {
	if strings.TrimSpace(dir) == "" || dir == "." {
		return fmt.Errorf("remote bash directory is unavailable")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create remote bash directory: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("stat remote bash directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("remote bash directory %s is not a real directory", dir)
	}
	if uid, ok := fileOwner(info); ok && uid != os.Geteuid() {
		return fmt.Errorf("remote bash directory %s is owned by uid %d, not current uid %d", dir, uid, os.Geteuid())
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("remote bash directory %s has insecure permissions %04o (want 0700 or stricter)", dir, info.Mode().Perm())
	}
	return nil
}

// verifyPrivatePath checks an existing path for the expected private file
// shape. Missing paths are allowed.
func verifyPrivatePath(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("stat %s: %w", filepath.Base(path), err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("remote bash private file %s is not a regular non-symlink file", path)
	}
	if uid, ok := fileOwner(info); ok && uid != os.Geteuid() {
		return fmt.Errorf("remote bash private file %s is owned by uid %d, not current uid %d", path, uid, os.Geteuid())
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("remote bash private file %s has insecure permissions %04o (want 0600 or stricter)", path, info.Mode().Perm())
	}
	return nil
}

func verifyPrivateFileInfo(path string, f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat %s: %w", filepath.Base(path), err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("remote bash private file %s is not a regular file", path)
	}
	if uid, ok := fileOwner(info); ok && uid != os.Geteuid() {
		return fmt.Errorf("remote bash private file %s is owned by uid %d, not current uid %d", path, uid, os.Geteuid())
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("remote bash private file %s has insecure permissions %04o (want 0600 or stricter)", path, info.Mode().Perm())
	}
	return nil
}

func atomicWritePrivate(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp := filepath.Join(dir, fmt.Sprintf(".%s.tmp.%d.%s", filepath.Base(path), os.Getpid(), randomHex(8)))
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("create temporary private file: %w", err)
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmp)
		}
	}()
	if err := f.Chmod(0o600); err != nil {
		_ = f.Close()
		return fmt.Errorf("chmod temporary private file: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return fmt.Errorf("write temporary private file: %w", err)
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return fmt.Errorf("sync temporary private file: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("close temporary private file: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("replace private file: %w", err)
	}
	cleanup = false
	return nil
}
