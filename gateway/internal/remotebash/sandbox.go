package remotebash

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
)

// sandboxRunner is the execution boundary for remote Bash. Production always
// uses helperRunner, which delegates to an operator-provisioned privileged
// host-identity helper. Tests in this package may substitute a deterministic
// fixture without touching any production configuration path.
type sandboxRunner interface {
	Probe(ctx context.Context, m *Manager, id config.RemoteBashIdentity, workspaceLabel, workspacePath string, lim config.RemoteBashLimits) (ProbeInfo, error)
	Execute(ctx context.Context, m *Manager, id config.RemoteBashIdentity, workspaceLabel, workspacePath, command string, lim config.RemoteBashLimits, out *outputCapture) (sandboxExecResult, error)
}

// sandboxExecResult is the runner-agnostic result of one executed command.
type sandboxExecResult struct {
	Exited              bool
	ExitCode            int
	ProcessGroupCleaned bool
	Cancelled           bool
	TimedOut            bool
}

const (
	defaultBwrapPath = "/usr/bin/bwrap"
	defaultBashPath  = "/usr/bin/bash"
)

func checkBwrap(path string) error {
	if strings.TrimSpace(path) == "" {
		path = defaultBwrapPath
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

// buildBwrapArgv builds the nested isolation argv. The process executing this
// argv is started by the privileged helper under the dedicated host identity;
// the user namespace therefore maps that dedicated host UID/GID onto itself
// rather than onto the unprivileged gateway service account.
func buildBwrapArgv(bwrapPath, bashPath string, id config.RemoteBashIdentity, workspace string, lim config.RemoteBashLimits, command []string) ([]string, error) {
	if strings.TrimSpace(bwrapPath) == "" {
		bwrapPath = defaultBwrapPath
	}
	if err := checkBwrap(bwrapPath); err != nil {
		return nil, err
	}
	if strings.TrimSpace(bashPath) == "" {
		bashPath = defaultBashPath
	}
	_ = lim
	argv := []string{
		bwrapPath,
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

// buildHomeBwrapArgv builds the home-mode nested isolation argv. It retains
// the same unshare/clear-environment/read-only-system layout as sandbox mode,
// adds exactly the validated operator home as a read-write bind and workspace,
// and runs under the validated operator UID/GID. It never binds /run, host
// /proc, network, other homes or other workspaces.
func buildHomeBwrapArgv(bwrapPath, bashPath string, id config.RemoteBashIdentity, workspace, home string, lim config.RemoteBashLimits, command []string) ([]string, error) {
	if strings.TrimSpace(bwrapPath) == "" {
		bwrapPath = defaultBwrapPath
	}
	if err := checkBwrap(bwrapPath); err != nil {
		return nil, err
	}
	if strings.TrimSpace(bashPath) == "" {
		bashPath = defaultBashPath
	}
	if home == "" || !filepath.IsAbs(home) || filepath.Clean(home) != home {
		return nil, fmt.Errorf("home path must be an absolute clean path")
	}
	_ = lim
	argv := []string{
		bwrapPath,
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
		"--bind", home, home,
		"--tmpfs", "/tmp",
		"--proc", "/proc",
		"--dev", "/dev",
		"--uid", strconv.Itoa(id.UID),
		"--gid", strconv.Itoa(id.GID),
		"--chdir", home,
		"--setenv", "PATH", "/usr/local/bin:/usr/bin:/bin",
		"--setenv", "HOME", home,
		"--setenv", "TMPDIR", "/tmp",
		"--setenv", "LANG", "C.UTF-8",
	}
	argv = append(argv, command...)
	return argv, nil
}

func ulimitWrapper(bashPath string, lim config.RemoteBashLimits) string {
	if strings.TrimSpace(bashPath) == "" {
		bashPath = defaultBashPath
	}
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
		cpuSec, fileBlocks, memKB, lim.MaxOpenFiles, bashPath)
}

func commandArgv(bashPath string, lim config.RemoteBashLimits, command string) []string {
	if strings.TrimSpace(bashPath) == "" {
		bashPath = defaultBashPath
	}
	wrapper := ulimitWrapper(bashPath, lim)
	return []string{bashPath, "--noprofile", "--norc", "-c", wrapper, "mpm-remote-bash", command}
}
