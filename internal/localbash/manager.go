// Package localbash implements the local operator-only `mpm bash` runner
// and its bounded private attempt history.
//
// The package owns no network, MCP or gateway surface. Every operation uses
// the invoking local user's authority; nothing here elevates privileges.
package localbash

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/flowbyte-com/mpm/internal/safetext"
)

const (
	// DefaultTimeout bounds one local bash attempt when --timeout is omitted.
	DefaultTimeout = 30 * time.Second
	// MaxTimeout is the largest configurable duration bound for one attempt.
	MaxTimeout = time.Hour
	// DefaultMaxOutputBytes bounds the displayed output of one attempt by default.
	DefaultMaxOutputBytes = 64 * 1024
	// MaxMaxOutputBytes is the hard output bound (stdout + stderr combined).
	MaxMaxOutputBytes = 1024 * 1024
	// MaxCommandBytes bounds the sanitized command text stored in history.
	MaxCommandBytes = 2048
	// MaxHistoryEntries bounds the retained attempt history.
	MaxHistoryEntries = 1000
	// DefaultHistoryLimit is the default page size of `mpm bash history`.
	DefaultHistoryLimit = 50
	// StateVersion is the on-disk state schema version.
	StateVersion = 1
)

// Refusal and outcome vocabulary shared by the runner, history and CLI.
const (
	OutcomeRunning   = "running"
	OutcomeSuccess   = "success"
	OutcomeFailed    = "failed"
	OutcomeTimeout   = "timeout"
	OutcomeCancelled = "cancelled"
	OutcomeRefused   = "refused"

	ReasonDisabled        = "disabled"
	ReasonStateInvalid    = "state_invalid"
	ReasonAuditAvailable  = "audit_unavailable"
	ReasonAuditWrite      = "audit_write_failed"
	ReasonEmptyCommand    = "empty_command"
	ReasonStartFailed     = "start_failed"
	ReasonShellUnavail    = "shell_unavailable"
	ReasonInvalidTimeout  = "invalid_timeout"
	ReasonInvalidOutput   = "invalid_max_output"
	ReasonLocalAuthority  = "local_authority_required"
	ReasonTimeoutExpired  = "timeout"
	ReasonCancelRequested = "cancelled"
)

// State is the local bash enablement state. The default when the state file
// is missing is disabled.
type State struct {
	Version          int    `json:"version"`
	Enabled          bool   `json:"enabled"`
	UpdatedAt        int64  `json:"updated_at,omitempty"`
	UpdatedAtRFC3339 string `json:"updated_at_rfc3339,omitempty"`
}

// Attempt is one bounded, private history record. It deliberately carries no
// stdout, stderr, environment, output path or raw command text.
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
	Command             string `json:"command"`
	CommandRedacted     bool   `json:"command_redacted"`
	CommandTruncated    bool   `json:"command_truncated"`
	ProcessGroupCleaned bool   `json:"process_group_cleaned,omitempty"`
}

// Status is the read-only projection returned by `mpm bash status`.
type Status struct {
	Enabled                  bool   `json:"enabled"`
	DefaultEnabled           bool   `json:"default_enabled"`
	LocalOnly                bool   `json:"local_only"`
	RemoteSurface            bool   `json:"remote_surface"`
	PrivilegeElevation       bool   `json:"privilege_elevation"`
	StateValid               bool   `json:"state_valid"`
	HistoryCount             int    `json:"history_count"`
	HistoryLimit             int    `json:"history_limit"`
	HistoryRedactedCount     int    `json:"history_redacted_count"`
	DefaultTimeoutSeconds    int64  `json:"default_timeout_seconds"`
	MaxTimeoutSeconds        int64  `json:"max_timeout_seconds"`
	DefaultMaxOutputBytes    int    `json:"default_max_output_bytes"`
	MaxOutputBytesLimit      int    `json:"max_output_bytes_limit"`
	MaxCommandBytes          int    `json:"max_command_bytes"`
	HistoryProtection        string `json:"history_protection"`
	PrivilegeElevationPolicy string `json:"privilege_elevation_policy"`
}

// Manager owns local bash state, history and process execution for one
// workspace root.
type Manager struct {
	// Root is the MPM workspace root (never the production default in tests).
	Root string
	// Now is the clock seam; nil means time.Now.
	Now func() time.Time
	// BashPath optionally overrides shell resolution (tests).
	BashPath string
	// WaitDelay bounds pipe draining after a terminated child exits.
	WaitDelay time.Duration
	// StreamOutput controls whether child stdout/stderr are forwarded to the
	// supplied writers. False keeps machine (JSON) output clean while still
	// counting bounded output; raw output is never persisted.
	StreamOutput bool
}

// New returns a Manager rooted at workspace.
func New(workspace string) *Manager {
	return &Manager{Root: workspace, Now: time.Now, WaitDelay: 250 * time.Millisecond, StreamOutput: true}
}

func (m *Manager) now() time.Time {
	if m != nil && m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) wrapperDir() string {
	root := ""
	if m != nil {
		root = m.Root
	}
	return filepath.Join(root, "bash")
}

func (m *Manager) statePath() string   { return filepath.Join(m.wrapperDir(), "state.json") }
func (m *Manager) historyPath() string { return filepath.Join(m.wrapperDir(), "history.json") }
func (m *Manager) lockPath() string    { return filepath.Join(m.wrapperDir(), ".lock") }

// CheckLocalAuthority refuses a process whose effective credentials differ
// from its real credentials (a setuid/setgid binary or equivalent), ensuring
// mpm bash never runs with elevated privilege.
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

// SanitizeCommand applies the shared conservative secret/terminal sanitizer
// and bounds the stored command text. It never returns raw credential material
// when the sanitizer recognizes it.
func SanitizeCommand(raw string) (text string, redacted, truncated bool) {
	return safetext.SanitizeLine(raw, MaxCommandBytes)
}

// State reads the local enablement state without creating any files or
// directories. A missing file means default-off; a malformed or insecure file
// fails closed with an error.
func (m *Manager) State() (State, error) {
	if err := verifyPrivatePath(m.statePath()); err != nil {
		return State{}, err
	}
	data, err := os.ReadFile(m.statePath())
	if err != nil {
		if os.IsNotExist(err) {
			return State{Version: StateVersion, Enabled: false}, nil
		}
		return State{}, fmt.Errorf("read bash state: %w", err)
	}
	var st State
	if err := json.Unmarshal(data, &st); err != nil {
		return State{}, fmt.Errorf("invalid bash state: %w", err)
	}
	if st.Version != 0 && st.Version != StateVersion {
		return State{}, fmt.Errorf("unsupported bash state version %d", st.Version)
	}
	if st.Version == 0 {
		st.Version = StateVersion
	}
	return st, nil
}

// SetEnabled atomically sets the local enablement state under the workspace
// bash directory. It requires local operator authority and enforces private
// permissions.
func (m *Manager) SetEnabled(enabled bool) (State, error) {
	if err := CheckLocalAuthority(); err != nil {
		return State{}, err
	}
	now := m.now()
	st := State{
		Version:          StateVersion,
		Enabled:          enabled,
		UpdatedAt:        now.Unix(),
		UpdatedAtRFC3339: now.UTC().Format(time.RFC3339),
	}
	err := m.withLock(func() error {
		if err := verifyPrivatePath(m.statePath()); err != nil {
			return err
		}
		data, err := json.Marshal(st)
		if err != nil {
			return fmt.Errorf("encode bash state: %w", err)
		}
		data = append(data, '\n')
		return atomicWritePrivate(m.statePath(), data)
	})
	if err != nil {
		return State{}, err
	}
	return st, nil
}

// Status returns the read-only local bash status projection. It creates no
// files or directories.
func (m *Manager) Status() (Status, error) {
	st, stateErr := m.State()
	status := Status{
		Enabled:                  st.Enabled && stateErr == nil,
		DefaultEnabled:           false,
		LocalOnly:                true,
		RemoteSurface:            false,
		PrivilegeElevation:       false,
		StateValid:               stateErr == nil,
		HistoryLimit:             MaxHistoryEntries,
		DefaultTimeoutSeconds:    int64(DefaultTimeout / time.Second),
		MaxTimeoutSeconds:        int64(MaxTimeout / time.Second),
		DefaultMaxOutputBytes:    DefaultMaxOutputBytes,
		MaxOutputBytesLimit:      MaxMaxOutputBytes,
		MaxCommandBytes:          MaxCommandBytes,
		HistoryProtection:        "0600 file in 0700 directory; atomic replacement under flock",
		PrivilegeElevationPolicy: "invoking user only; setuid/setgid execution refused; no sudo/su path",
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
	return status, nil
}

var processLockMu sync.Mutex

// withLock creates/verifies the private bash directory and performs fn while
// holding both the in-process mutex and an exclusive kernel flock on the
// workspace lock file.
func (m *Manager) withLock(fn func() error) error {
	if err := ensurePrivateDir(m.wrapperDir()); err != nil {
		return err
	}
	processLockMu.Lock()
	defer processLockMu.Unlock()

	f, err := os.OpenFile(m.lockPath(), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return fmt.Errorf("open bash lock: %w", err)
	}
	defer f.Close()
	if err := verifyPrivateFileInfo(m.lockPath(), f); err != nil {
		return err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("flock bash lock: %w", err)
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()
	return fn()
}

// ensurePrivateDir creates dir with 0700 when missing and verifies it is a
// real directory owned by the current user with no group/other access.
func ensurePrivateDir(dir string) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create bash directory: %w", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return fmt.Errorf("stat bash directory: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("bash directory %s is not a real directory", dir)
	}
	if uid, ok := fileOwner(info); ok && uid != os.Geteuid() {
		return fmt.Errorf("bash directory %s is owned by uid %d, not current uid %d", dir, uid, os.Geteuid())
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("bash directory %s has insecure permissions %04o (want 0700 or stricter)", dir, info.Mode().Perm())
	}
	return nil
}

// verifyPrivatePath checks an existing path for the expected private file
// shape. Missing paths are allowed. tighten permits chmod 0600 on a file owned
// by the current user whose mode is wider; read-only callers set it false.
func verifyPrivatePath(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("stat %s: %w", filepath.Base(path), err)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return fmt.Errorf("bash private file %s is not a regular non-symlink file", path)
	}
	if uid, ok := fileOwner(info); ok && uid != os.Geteuid() {
		return fmt.Errorf("bash private file %s is owned by uid %d, not current uid %d", path, uid, os.Geteuid())
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("bash private file %s has insecure permissions %04o (want 0600 or stricter)", path, info.Mode().Perm())
	}
	return nil
}

func verifyPrivateFileInfo(path string, f *os.File) error {
	info, err := f.Stat()
	if err != nil {
		return fmt.Errorf("stat %s: %w", filepath.Base(path), err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("bash private file %s is not a regular file", path)
	}
	if uid, ok := fileOwner(info); ok && uid != os.Geteuid() {
		return fmt.Errorf("bash private file %s is owned by uid %d, not current uid %d", path, uid, os.Geteuid())
	}
	if info.Mode().Perm()&0o077 != 0 {
		return fmt.Errorf("bash private file %s has insecure permissions %04o (want 0600 or stricter)", path, info.Mode().Perm())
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

// normalizeTimeout validates and defaults the duration bound.
func normalizeTimeout(in time.Duration) (time.Duration, error) {
	if in == 0 {
		return DefaultTimeout, nil
	}
	if in < time.Millisecond || in > MaxTimeout {
		return 0, fmt.Errorf("timeout must be between 1ms and %s", MaxTimeout)
	}
	return in, nil
}

// normalizeMaxOutput validates and defaults the combined output bound.
func normalizeMaxOutput(in int) (int, error) {
	if in == 0 {
		return DefaultMaxOutputBytes, nil
	}
	if in < 1 || in > MaxMaxOutputBytes {
		return 0, fmt.Errorf("max output must be between 1 and %d bytes", MaxMaxOutputBytes)
	}
	return in, nil
}

// parseSanitized trims a raw command to determine whether it is empty before
// sanitization (sanitization may yield a non-empty redaction marker).
func commandIsEmpty(raw string) bool {
	return strings.TrimSpace(raw) == ""
}
