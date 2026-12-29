package remotebash

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
)

// verifyDedicatedIdentity requires an operator-configured, dedicated,
// non-root, non-login OS identity distinct from the invoking host user. It
// never falls back to the host user.
func verifyDedicatedIdentity(id config.RemoteBashIdentity, selfUID, selfGID int, passwdPath string) error {
	if id.Name == "" || id.UID == 0 || id.GID == 0 {
		return fmt.Errorf("dedicated identity is not configured (name, uid and gid are required)")
	}
	if id.Name == "root" || id.Name == "nobody" {
		return fmt.Errorf("identity %q is not a dedicated restricted account", id.Name)
	}
	if id.UID <= 0 || id.GID <= 0 {
		return fmt.Errorf("dedicated identity uid/gid must be positive")
	}
	if id.UID == selfUID || id.GID == selfGID {
		return fmt.Errorf("dedicated identity must never fall back to the invoking host user")
	}
	if passwdPath == "" {
		passwdPath = "/etc/passwd"
	}
	entries, err := readPasswd(passwdPath)
	if err != nil {
		return fmt.Errorf("cannot verify dedicated identity: %w", err)
	}
	byName, byUID := -1, -1
	for i, e := range entries {
		if e.name == id.Name {
			byName = i
		}
		if e.uid == id.UID {
			byUID = i
		}
	}
	if byName < 0 {
		return fmt.Errorf("dedicated identity %q does not exist", id.Name)
	}
	if byUID != byName {
		return fmt.Errorf("dedicated identity %q is ambiguous or uid %d does not belong exclusively to it", id.Name, id.UID)
	}
	e := entries[byName]
	if e.uid != id.UID || e.gid != id.GID {
		return fmt.Errorf("dedicated identity %q does not match configured uid/gid", id.Name)
	}
	if !restrictedLoginShell(e.shell) {
		return fmt.Errorf("dedicated identity %q must have a non-login shell", id.Name)
	}
	return nil
}

type passwdEntry struct {
	name  string
	uid   int
	gid   int
	home  string
	shell string
}

func readPasswd(path string) ([]passwdEntry, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var out []passwdEntry
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 4096), 64*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, ":")
		if len(parts) < 7 {
			continue
		}
		uid, err1 := strconv.Atoi(parts[2])
		gid, err2 := strconv.Atoi(parts[3])
		if err1 != nil || err2 != nil {
			continue
		}
		out = append(out, passwdEntry{name: parts[0], uid: uid, gid: gid, home: parts[5], shell: parts[6]})
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func restrictedLoginShell(shell string) bool {
	s := strings.TrimSpace(shell)
	if s == "" {
		return false
	}
	base := s
	if i := strings.LastIndex(base, "/"); i >= 0 {
		base = base[i+1:]
	}
	switch base {
	case "nologin", "false", "sync", "shutdown", "halt":
		return true
	default:
		return false
	}
}

func pathsOverlap(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	a = filepath.Clean(a)
	b = filepath.Clean(b)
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

// resolveHomeTarget derives the sole home-mode target from the root helper's
// configured allowed gateway-service uid/gid and the root-owned passwd
// database. It never consults operator-writable gateway configuration.
func resolveHomeTarget(allowedUID, allowedGID int, passwdPath string, rb *config.RemoteBash) (HomeTarget, error) {
	var target HomeTarget
	target.Valid = false
	fail := func(format string, a ...interface{}) (HomeTarget, error) {
		err := fmt.Errorf(format, a...)
		target.Error = err.Error()
		return target, err
	}
	if allowedUID <= 0 || allowedGID <= 0 {
		return fail("allowed gateway uid/gid must be positive")
	}
	if passwdPath == "" {
		passwdPath = "/etc/passwd"
	}
	entries, err := readPasswd(passwdPath)
	if err != nil {
		return fail("cannot resolve operator home target: %v", err)
	}
	idx := -1
	for i, e := range entries {
		if e.uid == allowedUID {
			if idx >= 0 {
				return fail("allowed uid %d is ambiguous in passwd database", allowedUID)
			}
			idx = i
		}
	}
	if idx < 0 {
		return fail("allowed uid %d does not exist in passwd database", allowedUID)
	}
	e := entries[idx]
	target = HomeTarget{Name: e.name, UID: e.uid, GID: e.gid, Path: e.home}
	if e.uid <= 0 || e.gid <= 0 {
		return fail("operator home identity uid/gid must be positive")
	}
	if e.gid != allowedGID {
		return fail("operator account %q gid %d does not match allowed gateway gid %d", e.name, e.gid, allowedGID)
	}
	if e.name == "root" || e.name == "nobody" {
		return fail("operator home identity %q is not allowed", e.name)
	}
	if restrictedLoginShell(e.shell) || strings.TrimSpace(e.shell) == "" {
		return fail("operator home identity %q must be a real login account (shell %q)", e.name, e.shell)
	}
	home := strings.TrimSpace(e.home)
	if home == "" || !filepath.IsAbs(home) || filepath.Clean(home) != home || strings.ContainsRune(home, '\x00') {
		return fail("operator home path %q must be an absolute clean path", e.home)
	}
	if home == "/" || home == "/nonexistent" {
		return fail("operator home path %q is not a real user home", home)
	}
	st, err := os.Lstat(home)
	if err != nil {
		return fail("operator home path %s unavailable: %v", home, err)
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return fail("operator home path %s must be a real non-symlink directory", home)
	}
	resolved, err := filepath.EvalSymlinks(home)
	if err != nil || resolved != home {
		return fail("operator home path %s must not traverse symlinks", home)
	}
	uid, gid, ok := fileOwnerGID(st)
	if !ok || uid != allowedUID || gid != allowedGID {
		return fail("operator home path %s is owned by uid:gid %d:%d, want %d:%d", home, uid, gid, allowedUID, allowedGID)
	}
	stateDir := ""
	historyDir := ""
	workerHelper := ""
	if rb != nil {
		workerHelper = rb.WorkerHelper
		historyDir = configuredHistoryDir(rb)
		if workerHelper != "" {
			stateDir = filepath.Join(workerHelper, "state")
		}
	}
	forbidden := []string{
		"/etc", "/usr", "/lib", "/lib64", "/bin", "/sbin", "/proc", "/sys", "/dev", "/run", "/boot", "/root",
		workerHelper, historyDir, stateDir,
	}
	for _, f := range forbidden {
		if f != "" && pathsOverlap(home, f) {
			return fail("operator home path %s overlaps trusted/system path %s", home, f)
		}
	}
	target.Path = home
	target.Valid = true
	target.Error = ""
	return target, nil
}

// ProbeInfo is the bounded mode/home evidence returned by the runtime probe.
type ProbeInfo struct {
	Mode                 string
	ModeValid            bool
	ModeKnown            bool
	ModeError            string
	ModeUpdatedAt        int64
	ModeUpdatedAtRFC3339 string
	Enabled              bool
	HomeTarget           *HomeTarget
}

func probeInfoFromResponse(resp helperResponse) ProbeInfo {
	info := ProbeInfo{
		Mode:                 resp.Mode,
		ModeValid:            resp.ModeValid,
		ModeKnown:            resp.ModeValid || resp.ModeError != "" || resp.Mode != "",
		ModeError:            resp.ModeError,
		ModeUpdatedAt:        resp.ModeUpdatedAt,
		ModeUpdatedAtRFC3339: resp.ModeUpdatedAtRFC3339,
		Enabled:              resp.Enabled,
	}
	if resp.HomeName != "" || resp.HomeUID != 0 || resp.HomeGID != 0 || resp.HomePath != "" || resp.HomeError != "" || resp.HomeValid {
		ht := HomeTarget{
			Name: resp.HomeName, UID: resp.HomeUID, GID: resp.HomeGID,
			Path: resp.HomePath, Valid: resp.HomeValid, Error: resp.HomeError,
		}
		info.HomeTarget = &ht
	}
	return info
}

// PrerequisiteReport is the truthful prerequisite projection used by status
// and doctor.
type PrerequisiteReport struct {
	Blockers             []string
	ProbeVerified        bool
	Mode                 string
	ModeValid            bool
	ModeError            string
	ModeUpdatedAt        int64
	ModeUpdatedAtRFC3339 string
	Effective            string
	ModeBlockers         []string
	HomeTarget           *HomeTarget
}

// PrerequisiteReport reports every operator prerequisite that currently
// prevents remote Bash execution and whether the runtime identity/isolation/
// ownership probe actually ran and verified. A skipped probe is never
// reported as verified.
func (m *Manager) PrerequisiteReport() PrerequisiteReport {
	report := PrerequisiteReport{
		Blockers: []string{}, Mode: ModeSandbox, ModeValid: true,
		Effective: "disabled", ModeBlockers: []string{},
	}
	if m == nil || m.Config == nil {
		report.ModeValid = false
		report.Mode = ""
		report.Blockers = append(report.Blockers, "remote bash policy is not configured")
		report.ModeBlockers = append(report.ModeBlockers, "remote bash policy is not configured")
		return report
	}
	blockers := []string{}
	modeBlockers := []string{}
	selfUID, selfGID := m.selfIDs()
	if err := verifyDedicatedIdentity(m.Config.Identity, selfUID, selfGID, m.PasswdPath); err != nil {
		blockers = append(blockers, "identity: "+err.Error())
	}
	if len(m.Config.ApprovedWorkspaces) == 0 {
		blockers = append(blockers, "no operator-approved workspaces configured")
	}
	firstWorkspace := ""
	for _, ws := range m.Config.ApprovedWorkspaces {
		st, err := os.Lstat(ws.Path)
		if err != nil {
			blockers = append(blockers, fmt.Sprintf("workspace %q unavailable: %v", ws.Name, err))
			continue
		}
		if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
			blockers = append(blockers, fmt.Sprintf("workspace %q is not a real directory", ws.Name))
			continue
		}
		if firstWorkspace == "" {
			firstWorkspace = ws.Path
		}
	}
	// The root operator CLI and in-helper managers can read mode state
	// directly. A non-root helper client (for example doctor) relies on the
	// helper validate response below.
	directModeRead := false
	if !m.helperManaged() || m.stateDir != "" || os.Geteuid() == 0 {
		if ms, err := m.Mode(); err != nil {
			report.ModeValid = false
			report.Mode = ""
			report.ModeError = err.Error()
			modeBlockers = append(modeBlockers, "mode: "+err.Error())
			blockers = append(blockers, "mode: "+err.Error())
		} else {
			report.Mode = ms.Mode
			report.ModeValid = true
			report.ModeUpdatedAt = ms.UpdatedAt
			report.ModeUpdatedAtRFC3339 = ms.UpdatedAtRFC3339
			directModeRead = true
		}
	}
	probeInfoKnown := false
	probeVerified := false
	enabled := false
	if len(blockers) == 0 && firstWorkspace != "" {
		if m.runner == nil {
			blockers = append(blockers, "isolation: sandbox probe runner is unavailable")
		} else {
			ctx, cancel := context.WithTimeout(context.Background(), DefaultProbeTimeout)
			defer cancel()
			firstName := ""
			for _, ws := range m.Config.ApprovedWorkspaces {
				if ws.Path == firstWorkspace {
					firstName = ws.Name
					break
				}
			}
			info, err := m.runner.Probe(ctx, m, m.Config.Identity, firstName, firstWorkspace, effectiveLimits(m.Config.Limits))
			if info.ModeKnown {
				probeInfoKnown = true
				report.ModeValid = info.ModeValid
				report.Mode = info.Mode
				report.ModeError = info.ModeError
				report.ModeUpdatedAt = info.ModeUpdatedAt
				report.ModeUpdatedAtRFC3339 = info.ModeUpdatedAtRFC3339
				if info.ModeError != "" {
					modeBlockers = append(modeBlockers, "mode: "+info.ModeError)
				}
			}
			if info.HomeTarget != nil {
				ht := *info.HomeTarget
				report.HomeTarget = &ht
				if !ht.Valid && ht.Error != "" && (info.Mode == ModeHome || report.Mode == ModeHome) && err == nil {
					modeBlockers = append(modeBlockers, "home: "+ht.Error)
				}
			}
			if err != nil {
				switch {
				case errors.Is(err, ErrModeInvalid):
					blockers = append(blockers, "mode: "+err.Error())
					modeBlockers = append(modeBlockers, "mode: "+err.Error())
				case errors.Is(err, ErrHomeAccessUnavailable):
					blockers = append(blockers, "home: "+err.Error())
					modeBlockers = append(modeBlockers, "home: "+err.Error())
				case errors.Is(err, ErrWorkspaceAccessUnavailable):
					blockers = append(blockers, "workspace: "+err.Error())
				case errors.Is(err, ErrHostIdentityUnavailable):
					blockers = append(blockers, "identity: "+err.Error())
				default:
					blockers = append(blockers, "isolation: "+err.Error())
				}
			} else {
				probeVerified = true
			}
			enabled = info.Enabled
		}
	}
	if !directModeRead && !probeInfoKnown {
		report.ModeValid = false
		report.Mode = ""
		report.ModeError = "remote bash mode state unavailable"
		modeBlockers = append(modeBlockers, "mode: remote bash mode state unavailable")
	}
	report.Blockers = blockers
	report.ProbeVerified = probeVerified
	if report.ModeBlockers == nil {
		report.ModeBlockers = []string{}
	}
	report.ModeBlockers = append(report.ModeBlockers, modeBlockers...)
	if enabled && report.ModeValid && report.Mode != "" && probeVerified && len(blockers) == 0 && len(report.ModeBlockers) == 0 {
		report.Effective = report.Mode
	}
	return report
}

// PrerequisiteBlockers reports every operator prerequisite that currently
// prevents remote Bash execution. It never returns nil.
func (m *Manager) PrerequisiteBlockers() []string {
	return m.PrerequisiteReport().Blockers
}
