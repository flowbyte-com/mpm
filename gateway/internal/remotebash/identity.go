package remotebash

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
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
		out = append(out, passwdEntry{name: parts[0], uid: uid, gid: gid, shell: parts[6]})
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

// PrerequisiteReport is the truthful prerequisite projection used by status
// and doctor.
type PrerequisiteReport struct {
	Blockers      []string
	ProbeVerified bool
}

// PrerequisiteReport reports every operator prerequisite that currently
// prevents remote Bash execution and whether the runtime identity/isolation/
// ownership probe actually ran and verified. A skipped probe is never
// reported as verified.
func (m *Manager) PrerequisiteReport() PrerequisiteReport {
	blockers := []string{}
	if m == nil || m.Config == nil {
		return PrerequisiteReport{Blockers: append(blockers, "remote bash policy is not configured")}
	}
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
	probeVerified := false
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
			if err := m.runner.Probe(ctx, m, m.Config.Identity, firstName, firstWorkspace, effectiveLimits(m.Config.Limits)); err != nil {
				if errors.Is(err, ErrHostIdentityUnavailable) {
					blockers = append(blockers, "identity: "+err.Error())
				} else {
					blockers = append(blockers, "isolation: "+err.Error())
				}
			} else {
				probeVerified = true
			}
		}
	}
	return PrerequisiteReport{Blockers: blockers, ProbeVerified: probeVerified}
}

// PrerequisiteBlockers reports every operator prerequisite that currently
// prevents remote Bash execution. It never returns nil.
func (m *Manager) PrerequisiteBlockers() []string {
	return m.PrerequisiteReport().Blockers
}
