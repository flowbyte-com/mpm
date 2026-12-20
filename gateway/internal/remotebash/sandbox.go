package remotebash

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
)

// sandboxRunner builds and probes the restricted command boundary.
type sandboxRunner interface {
	Probe(ctx context.Context, m *Manager, id config.RemoteBashIdentity, workspace string, lim config.RemoteBashLimits) error
	Argv(m *Manager, id config.RemoteBashIdentity, workspace, command string, lim config.RemoteBashLimits) (argv, env []string, err error)
}

type bwrapRunner struct{}

func (bwrapRunner) checkBwrap(path string) error {
	if strings.TrimSpace(path) == "" {
		path = "/usr/bin/bwrap"
	}
	st, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("bubblewrap %s unavailable: %w", path, err)
	}
	if st.IsDir() || st.Mode()&0o111 == 0 {
		return fmt.Errorf("bubblewrap %s is not executable", path)
	}
	return nil
}

func (b bwrapRunner) bwrapArgs(m *Manager, id config.RemoteBashIdentity, workspace string, lim config.RemoteBashLimits, command []string) ([]string, error) {
	if err := b.checkBwrap(m.BwrapPath); err != nil {
		return nil, err
	}
	bwrap := m.BwrapPath
	if strings.TrimSpace(bwrap) == "" {
		bwrap = "/usr/bin/bwrap"
	}
	argv := []string{
		bwrap,
		"--unshare-all",
		"--die-with-parent",
		"--clearenv",
		"--new-session",
		"--ro-bind", "/usr", "/usr",
		"--ro-bind", "/lib", "/lib",
		"--ro-bind", "/lib64", "/lib64",
		"--ro-bind", "/etc", "/etc",
		"--symlink", "usr/bin", "/bin",
		"--symlink", "usr/sbin", "/sbin",
		"--bind", workspace, "/workspace",
		"--tmpfs", "/tmp",
		"--proc", "/proc",
		"--dev", "/dev",
		"--uid", strconv.Itoa(id.UID),
		"--gid", strconv.Itoa(id.GID),
		"--chdir", "/workspace",
		"--setenv", "PATH", "/usr/local/bin:/usr/bin:/bin",
		"--setenv", "HOME", "/workspace",
		"--setenv", "TMPDIR", "/tmp",
		"--setenv", "LANG", "C.UTF-8",
	}
	argv = append(argv, command...)
	return argv, nil
}

func (b bwrapRunner) shell(m *Manager) string {
	if m != nil && strings.TrimSpace(m.BashPath) != "" {
		return m.BashPath
	}
	return "/usr/bin/bash"
}

func (b bwrapRunner) ulimitWrapper(m *Manager, lim config.RemoteBashLimits) string {
	shell := b.shell(m)
	fileBlocks := lim.MaxFileBytes / 1024
	if fileBlocks < 1 {
		fileBlocks = 1
	}
	memKB := lim.MaxMemoryBytes / 1024
	if memKB < 1 {
		memKB = 1
	}
	cpuSec := int64(lim.MaxTimeoutSeconds) + 1
	return fmt.Sprintf("ulimit -c 0 || exit 126; ulimit -t %d || exit 126; ulimit -f %d || exit 126; ulimit -v %d || exit 126; ulimit -n %d || exit 126; exec %s --noprofile --norc -c \"$1\"",
		cpuSec, fileBlocks, memKB, lim.MaxOpenFiles, shell)
}

func (b bwrapRunner) Probe(ctx context.Context, m *Manager, id config.RemoteBashIdentity, workspace string, lim config.RemoteBashLimits) error {
	shell := b.shell(m)
	probe := []string{shell, "--noprofile", "--norc", "-c", "/usr/bin/id -u; /usr/bin/id -g"}
	argv, err := b.bwrapArgs(m, id, workspace, lim, probe)
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Env = []string{}
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if len(msg) > 200 {
			msg = msg[:200] + "…"
		}
		if msg != "" {
			return fmt.Errorf("nested sandbox probe failed: %v: %s", err, msg)
		}
		return fmt.Errorf("nested sandbox probe failed: %w", err)
	}
	lines := strings.Fields(strings.TrimSpace(string(out)))
	if len(lines) < 2 {
		return fmt.Errorf("nested sandbox probe returned unexpected identity output")
	}
	if lines[0] != strconv.Itoa(id.UID) || lines[1] != strconv.Itoa(id.GID) {
		return fmt.Errorf("nested sandbox identity mismatch (got uid=%s gid=%s, want uid=%d gid=%d)", lines[0], lines[1], id.UID, id.GID)
	}
	return nil
}

func (b bwrapRunner) Argv(m *Manager, id config.RemoteBashIdentity, workspace, command string, lim config.RemoteBashLimits) (argv, env []string, err error) {
	shell := b.shell(m)
	wrapper := b.ulimitWrapper(m, lim)
	commandArgv := []string{shell, "--noprofile", "--norc", "-c", wrapper, "mpm-remote-bash", command}
	argv, err = b.bwrapArgs(m, id, workspace, lim, commandArgv)
	if err != nil {
		return nil, nil, err
	}
	// bwrap --clearenv establishes the child environment explicitly; the Go
	// parent passes no environment at all.
	return argv, []string{}, nil
}

// probeContextTimeout returns a bounded probe timeout independent of caller.
func probeContextTimeout() time.Duration { return DefaultProbeTimeout }
