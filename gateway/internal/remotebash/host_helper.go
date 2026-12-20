package remotebash

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
)

const (
	helperSocketName       = "helper.sock"
	helperProtocolVersion  = 1
	maxHelperResponseBytes = 1 << 20
	helperCallTimeout      = 5 * time.Second
)

// ErrHostIdentityUnavailable marks a failure to verify the dedicated
// host-kernel identity separation. Callers map it to identity_unavailable.
var ErrHostIdentityUnavailable = errors.New("dedicated host identity unverified")

type helperRequest struct {
	Version   int    `json:"version"`
	Operation string `json:"operation"`
	Workspace string `json:"workspace"`
	Command   string `json:"command,omitempty"`
}

type helperResponse struct {
	Version             int    `json:"version"`
	OK                  bool   `json:"ok"`
	Kind                string `json:"kind,omitempty"`
	ErrorKind           string `json:"error_kind,omitempty"`
	Error               string `json:"error,omitempty"`
	HostUID             int    `json:"host_uid,omitempty"`
	HostGID             int    `json:"host_gid,omitempty"`
	FileUID             int    `json:"file_uid,omitempty"`
	FileGID             int    `json:"file_gid,omitempty"`
	Exited              bool   `json:"exited,omitempty"`
	ExitCode            int    `json:"exit_code,omitempty"`
	Output              string `json:"output,omitempty"`
	OutputBytes         int64  `json:"output_bytes,omitempty"`
	OutputTruncated     bool   `json:"output_truncated,omitempty"`
	Cancelled           bool   `json:"cancelled,omitempty"`
	TimedOut            bool   `json:"timed_out,omitempty"`
	ProcessGroupCleaned bool   `json:"process_group_cleaned,omitempty"`
}

func validateHelperDir(dir string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		return "", fmt.Errorf("worker_helper is not configured")
	}
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return "", fmt.Errorf("worker_helper must be an absolute clean directory path")
	}
	st, err := os.Lstat(dir)
	if err != nil {
		return "", fmt.Errorf("worker_helper unavailable: %w", err)
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return "", fmt.Errorf("worker_helper must be a real non-symlink directory")
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil || resolved != dir {
		return "", fmt.Errorf("worker_helper must not traverse symlinks")
	}
	return dir, nil
}

func helperSocketPath(dir string) (string, error) {
	dir, err := validateHelperDir(dir)
	if err != nil {
		return "", err
	}
	sock := filepath.Join(dir, helperSocketName)
	st, err := os.Lstat(sock)
	if err != nil {
		return "", fmt.Errorf("worker helper socket unavailable: %w", err)
	}
	if st.Mode()&os.ModeSymlink != 0 || st.Mode()&os.ModeSocket == 0 {
		return "", fmt.Errorf("worker helper socket is not a real Unix socket")
	}
	return sock, nil
}

type helperRunner struct{}

func (helperRunner) Probe(ctx context.Context, m *Manager, id config.RemoteBashIdentity, workspaceLabel, workspacePath string, lim config.RemoteBashLimits) error {
	_ = workspacePath
	_ = lim
	if m == nil || m.Config == nil {
		return fmt.Errorf("%w: remote bash policy unavailable", ErrHostIdentityUnavailable)
	}
	resp, err := callHelper(ctx, m, helperRequest{
		Version: helperProtocolVersion, Operation: "probe", Workspace: workspaceLabel,
	}, true)
	if err != nil {
		return err
	}
	if !resp.OK || resp.Kind != "probe" {
		return fmt.Errorf("%w: helper probe failed: %s", ErrHostIdentityUnavailable, helperErrText(resp))
	}
	if resp.HostUID != id.UID || resp.HostGID != id.GID || resp.FileUID != id.UID || resp.FileGID != id.GID {
		return fmt.Errorf("%w: helper observed host uid/gid %d:%d and file owner %d:%d, want %d:%d",
			ErrHostIdentityUnavailable, resp.HostUID, resp.HostGID, resp.FileUID, resp.FileGID, id.UID, id.GID)
	}
	selfUID, selfGID := m.selfIDs()
	if resp.HostUID == selfUID || resp.HostGID == selfGID {
		return fmt.Errorf("%w: helper host identity matches the gateway service identity", ErrHostIdentityUnavailable)
	}
	return nil
}

func (helperRunner) Execute(ctx context.Context, m *Manager, id config.RemoteBashIdentity, workspaceLabel, workspacePath, command string, lim config.RemoteBashLimits, out *outputCapture) (sandboxExecResult, error) {
	_ = workspacePath
	_ = lim
	resp, err := callHelper(ctx, m, helperRequest{
		Version: helperProtocolVersion, Operation: "run",
		Workspace: workspaceLabel, Command: command,
	}, false)
	if err != nil {
		return sandboxExecResult{}, err
	}
	if !resp.OK || resp.Kind != "run" {
		return sandboxExecResult{}, fmt.Errorf("worker helper run failed: %s", helperErrText(resp))
	}
	if resp.HostUID != id.UID || resp.HostGID != id.GID {
		return sandboxExecResult{}, fmt.Errorf("%w: helper run host uid/gid %d:%d, want %d:%d",
			ErrHostIdentityUnavailable, resp.HostUID, resp.HostGID, id.UID, id.GID)
	}
	if len(resp.Output) > 0 && out != nil {
		_, _ = out.Write([]byte(resp.Output))
	}
	if out != nil && resp.OutputBytes > 0 {
		out.noteSeen(resp.OutputBytes, resp.OutputTruncated)
	}
	return sandboxExecResult{
		Exited:              resp.Exited,
		ExitCode:            resp.ExitCode,
		ProcessGroupCleaned: resp.ProcessGroupCleaned,
		Cancelled:           resp.Cancelled,
		TimedOut:            resp.TimedOut,
	}, nil
}

func helperErrText(resp helperResponse) string {
	if strings.TrimSpace(resp.Error) != "" {
		return resp.Error
	}
	return "helper returned no error detail"
}

func callHelper(ctx context.Context, m *Manager, req helperRequest, probe bool) (helperResponse, error) {
	if m == nil || m.Config == nil {
		return helperResponse{}, fmt.Errorf("%w: remote bash policy unavailable", ErrHostIdentityUnavailable)
	}
	sock, err := helperSocketPath(m.Config.WorkerHelper)
	if err != nil {
		return helperResponse{}, fmt.Errorf("%w: %v", ErrHostIdentityUnavailable, err)
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return helperResponse{}, err
	}
	raw = append(raw, '\n')

	var d net.Dialer
	d.Timeout = 3 * time.Second
	conn, err := d.DialContext(ctx, "unix", sock)
	if err != nil {
		return helperResponse{}, fmt.Errorf("%w: connect worker helper: %v", ErrHostIdentityUnavailable, err)
	}
	defer conn.Close()
	if uc, ok := conn.(*net.UnixConn); ok {
		_ = uc.SetWriteDeadline(time.Now().Add(3 * time.Second))
	}
	if _, err := conn.Write(raw); err != nil {
		return helperResponse{}, fmt.Errorf("%w: send worker helper request: %v", ErrHostIdentityUnavailable, err)
	}
	_ = conn.SetWriteDeadline(time.Time{})

	done := make(chan struct{})
	if !probe {
		go func() {
			select {
			case <-done:
				return
			case <-ctx.Done():
				if uc, ok := conn.(*net.UnixConn); ok {
					_ = uc.CloseWrite()
				}
				timer := time.NewTimer(helperCallTimeout)
				defer timer.Stop()
				select {
				case <-done:
					return
				case <-timer.C:
					_ = conn.Close()
				}
			}
		}()
	}
	if dl, ok := ctx.Deadline(); ok && probe {
		_ = conn.SetDeadline(dl)
	}

	limited := io.LimitReader(conn, maxHelperResponseBytes)
	respRaw, readErr := io.ReadAll(limited)
	close(done)
	if readErr != nil {
		return helperResponse{}, fmt.Errorf("%w: read worker helper response: %v", ErrHostIdentityUnavailable, readErr)
	}
	if len(bytes.TrimSpace(respRaw)) == 0 {
		return helperResponse{}, fmt.Errorf("%w: worker helper returned an empty response", ErrHostIdentityUnavailable)
	}
	var resp helperResponse
	dec := json.NewDecoder(bytes.NewReader(respRaw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&resp); err != nil {
		return helperResponse{}, fmt.Errorf("%w: invalid worker helper response: %v", ErrHostIdentityUnavailable, err)
	}
	if resp.Version != helperProtocolVersion {
		return helperResponse{}, fmt.Errorf("%w: unsupported worker helper protocol version %d", ErrHostIdentityUnavailable, resp.Version)
	}
	if !resp.OK {
		if resp.ErrorKind == "identity" {
			return resp, fmt.Errorf("%w: %s", ErrHostIdentityUnavailable, helperErrText(resp))
		}
		return resp, fmt.Errorf("worker helper %s failed: %s", req.Operation, helperErrText(resp))
	}
	return resp, nil
}
