package managed

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
	"github.com/flowbyte-com/mpm-gateway/internal/remotebash"
)

// WaitForRemoteBashHelper waits up to timeout for the privileged helper socket
// and its read-only runtime probe to become ready. It performs no mutation and
// is used by the gateway service ExecStartPre step to handle the cross
// system/user systemd boundary, and by the managed start path during boot.
func WaitForRemoteBashHelper(cfg *config.Config, timeout time.Duration) error {
	if cfg == nil || cfg.RemoteBash == nil {
		return nil
	}
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	worker := strings.TrimSpace(cfg.RemoteBash.WorkerHelper)
	if worker == "" {
		return fmt.Errorf("remote-bash helper not ready: remote_bash.worker_helper is not configured; configure the remote_bash policy and run `sudo mpm gateway remote-bash provision`")
	}
	socket := filepath.Join(worker, "helper.sock")
	deadline := time.Now().Add(timeout)
	last := "helper socket not observed"
	for {
		info, err := os.Lstat(socket)
		switch {
		case err == nil && info.Mode()&os.ModeSymlink == 0 && info.Mode()&os.ModeSocket != 0:
			report := remotebash.New(cfg.Backend.PilotRoot, cfg.RemoteBash).PrerequisiteReport()
			if len(report.Blockers) == 0 && report.ProbeVerified {
				return nil
			}
			if len(report.Blockers) > 0 {
				last = strings.Join(report.Blockers, "; ")
			} else {
				last = "helper runtime identity/isolation probe was not verified"
			}
		case os.IsNotExist(err):
			last = fmt.Sprintf("worker helper socket %s is not present (mpm-remote-bash-helper.service may still be starting, stopped, or not provisioned/enabled)", socket)
		case err != nil:
			last = fmt.Sprintf("worker helper socket %s unavailable: %v", socket, err)
		default:
			last = fmt.Sprintf("worker helper socket %s is not a real Unix socket", socket)
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	return fmt.Errorf("remote-bash helper not ready after %s: %s; enable/start mpm-remote-bash-helper.service or run `sudo mpm gateway remote-bash provision --config <gateway.json>` explicitly as root (see gateway/CONFIGURATION.md)", timeout, last)
}
