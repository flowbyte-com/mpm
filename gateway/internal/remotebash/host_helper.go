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
	helperProtocolVersion  = 2
	maxHelperResponseBytes = 1 << 20
	helperCallTimeout      = 5 * time.Second
	helperServiceUnitName  = "mpm-remote-bash-helper.service"
	helperProvisioningRef  = "gateway/CONFIGURATION.md (Restricted remote Bash configuration)"
)

func helperDirMissingDetail(dir string) string {
	return fmt.Sprintf("worker_helper directory %s is missing (tmpfs /run is cleared on host reboot); "+
		"the privileged helper's systemd unit recreates it via RuntimeDirectory= at boot: enable and start %s "+
		"(or recreate %s root-owned mode 0755 and start the helper) before starting the gateway; see %s",
		dir, helperServiceUnitName, dir, helperProvisioningRef)
}

// ErrHostIdentityUnavailable marks a failure to verify or invoke the
// privileged host-identity boundary. Callers map it to identity_unavailable.
var ErrHostIdentityUnavailable = errors.New("dedicated host identity unverified")

// ErrHomeAccessUnavailable marks a refused or unavailable operator home target
// for home mode. Callers map it to home_access_unavailable.
var ErrHomeAccessUnavailable = errors.New("operator home access unavailable")

// ErrWorkspaceAccessUnavailable marks a failed workspace write/ownership
// probe under the dedicated sandbox identity.
var ErrWorkspaceAccessUnavailable = errors.New("remote bash workspace unavailable")

// ErrModeInvalid marks invalid/corrupt/unsafe remote-bash mode state.
var ErrModeInvalid = errors.New("remote bash mode state invalid")

type helperRequest struct {
	Version   int    `json:"version"`
	Operation string `json:"operation"`
	Workspace string `json:"workspace"`
	Command   string `json:"command,omitempty"`
}

type helperResponse struct {
	Version              int    `json:"version"`
	OK                   bool   `json:"ok"`
	Kind                 string `json:"kind,omitempty"`
	Enabled              bool   `json:"enabled,omitempty"`
	ProbeVerified        bool   `json:"probe_verified,omitempty"`
	Outcome              string `json:"outcome,omitempty"`
	Reason               string `json:"reason,omitempty"`
	AttemptID            string `json:"attempt_id,omitempty"`
	Workspace            string `json:"workspace,omitempty"`
	ErrorKind            string `json:"error_kind,omitempty"`
	Error                string `json:"error,omitempty"`
	HostUID              int    `json:"host_uid,omitempty"`
	HostGID              int    `json:"host_gid,omitempty"`
	FileUID              int    `json:"file_uid,omitempty"`
	FileGID              int    `json:"file_gid,omitempty"`
	Mode                 string `json:"mode,omitempty"`
	ModeValid            bool   `json:"mode_valid"`
	ModeError            string `json:"mode_error,omitempty"`
	ModeUpdatedAt        int64  `json:"mode_updated_at,omitempty"`
	ModeUpdatedAtRFC3339 string `json:"mode_updated_at_rfc3339,omitempty"`
	HomeName             string `json:"home_name,omitempty"`
	HomeUID              int    `json:"home_uid,omitempty"`
	HomeGID              int    `json:"home_gid,omitempty"`
	HomePath             string `json:"home_path,omitempty"`
	HomeValid            bool   `json:"home_valid"`
	HomeError            string `json:"home_error,omitempty"`
	StartedAt            int64  `json:"started_at,omitempty"`
	StartedAtRFC3339     string `json:"started_at_rfc3339,omitempty"`
	CompletedAt          int64  `json:"completed_at,omitempty"`
	CompletedAtRFC3339   string `json:"completed_at_rfc3339,omitempty"`
	DurationMs           int64  `json:"duration_ms,omitempty"`
	Exited               bool   `json:"exited,omitempty"`
	ExitCode             int    `json:"exit_code,omitempty"`
	Output               string `json:"output,omitempty"`
	OutputBytes          int64  `json:"output_bytes,omitempty"`
	OutputTruncated      bool   `json:"output_truncated,omitempty"`
	CommandRedacted      bool   `json:"command_redacted,omitempty"`
	CommandTruncated     bool   `json:"command_truncated,omitempty"`
	Cancelled            bool   `json:"cancelled,omitempty"`
	TimedOut             bool   `json:"timed_out,omitempty"`
	ProcessGroupCleaned  bool   `json:"process_group_cleaned,omitempty"`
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
		if os.IsNotExist(err) {
			return "", errors.New(helperDirMissingDetail(dir))
		}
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
		if os.IsNotExist(err) {
			return "", fmt.Errorf("worker helper socket unavailable: %w (the privileged helper service %s is not running or not ready; start/enable it, verify worker_helper %s is root-owned mode 0755, and see %s)",
				err, helperServiceUnitName, dir, helperProvisioningRef)
		}
		return "", fmt.Errorf("worker helper socket unavailable: %w", err)
	}
	if st.Mode()&os.ModeSymlink != 0 || st.Mode()&os.ModeSocket == 0 {
		return "", fmt.Errorf("worker helper socket is not a real Unix socket")
	}
	return sock, nil
}

type helperRunner struct{}

func (helperRunner) Probe(ctx context.Context, m *Manager, id config.RemoteBashIdentity, workspaceLabel, workspacePath string, lim config.RemoteBashLimits) (ProbeInfo, error) {
	_ = workspacePath
	_ = lim
	var info ProbeInfo
	if m == nil || m.Config == nil {
		return info, fmt.Errorf("%w: remote bash policy unavailable", ErrHostIdentityUnavailable)
	}
	resp, err := callHelperRaw(ctx, m, helperRequest{
		Version: helperProtocolVersion, Operation: "validate", Workspace: workspaceLabel,
	}, true)
	if err != nil {
		return info, err
	}
	info = probeInfoFromResponse(resp)
	if resp.ModeError != "" {
		return info, fmt.Errorf("%w: %s", ErrModeInvalid, resp.ModeError)
	}
	if !resp.OK {
		if resp.ErrorKind == "home" {
			return info, fmt.Errorf("%w: %s", ErrHomeAccessUnavailable, helperErrText(resp))
		}
		if resp.ErrorKind == "workspace" {
			return info, fmt.Errorf("%w: %s", ErrWorkspaceAccessUnavailable, helperErrText(resp))
		}
		if resp.ErrorKind == "identity" || resp.ErrorKind == "trust" || resp.ErrorKind == "config" || resp.ErrorKind == "state" || resp.ErrorKind == "audit" || resp.ErrorKind == "history" {
			return info, fmt.Errorf("%w: helper probe failed: %s", ErrHostIdentityUnavailable, helperErrText(resp))
		}
		return info, fmt.Errorf("helper probe failed (%s): %s", resp.ErrorKind, helperErrText(resp))
	}
	if resp.Kind != "probe" && resp.Kind != "validate" {
		return info, fmt.Errorf("%w: helper returned unexpected probe kind %q", ErrHostIdentityUnavailable, resp.Kind)
	}
	if !resp.ModeValid || (resp.Mode != ModeSandbox && resp.Mode != ModeHome) {
		return info, fmt.Errorf("%w: helper returned invalid mode %q", ErrHostIdentityUnavailable, resp.Mode)
	}
	if !resp.ProbeVerified {
		return info, fmt.Errorf("%w: helper reported disabled/unverified without running the isolation probe", ErrHostIdentityUnavailable)
	}
	switch resp.Mode {
	case ModeSandbox:
		if resp.HostUID != id.UID || resp.HostGID != id.GID || resp.FileUID != id.UID || resp.FileGID != id.GID {
			return info, fmt.Errorf("%w: helper observed host uid/gid %d:%d and file owner %d:%d, want %d:%d",
				ErrHostIdentityUnavailable, resp.HostUID, resp.HostGID, resp.FileUID, resp.FileGID, id.UID, id.GID)
		}
		selfUID, selfGID := m.selfIDs()
		if resp.HostUID == selfUID || resp.HostGID == selfGID {
			return info, fmt.Errorf("%w: helper host identity matches the gateway service identity", ErrHostIdentityUnavailable)
		}
	case ModeHome:
		if resp.HostUID <= 0 || resp.HostGID <= 0 || resp.HostUID != resp.HomeUID || resp.HostGID != resp.HomeGID ||
			resp.FileUID != resp.HostUID || resp.FileGID != resp.HostGID || resp.HomePath == "" {
			return info, fmt.Errorf("%w: helper home-mode host identity/ownership evidence is inconsistent", ErrHomeAccessUnavailable)
		}
	}
	return info, nil
}

func (helperRunner) Execute(ctx context.Context, m *Manager, id config.RemoteBashIdentity, workspaceLabel, workspacePath, command string, lim config.RemoteBashLimits, out *outputCapture) (sandboxExecResult, error) {
	_ = workspacePath
	_ = lim
	resp, err := callHelperRaw(ctx, m, helperRequest{
		Version: helperProtocolVersion, Operation: "run",
		Workspace: workspaceLabel, Command: command,
	}, false)
	if err != nil {
		return sandboxExecResult{}, err
	}
	if !resp.OK {
		return sandboxExecResult{}, helperResponseError("run", resp)
	}
	if resp.Kind != "run" {
		return sandboxExecResult{}, fmt.Errorf("%w: helper returned unexpected run kind %q", ErrHostIdentityUnavailable, resp.Kind)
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

// RunAttempt delegates one complete remote-Bash attempt to the privileged
// helper. The helper independently validates trusted prerequisites, operator
// enablement, protected pre-execution audit, host-identity/isolation probe,
// execution and in-place completion audit; the gateway manager does not write
// a duplicate local history record.
func (helperRunner) RunAttempt(ctx context.Context, m *Manager, req RunRequest) (RunResult, error) {
	resp, err := callHelperRaw(ctx, m, helperRequest{
		Version: helperProtocolVersion, Operation: "run",
		Workspace: req.Workspace, Command: req.Command,
	}, false)
	if err != nil {
		return RunResult{Outcome: OutcomeRefused, Reason: ReasonIdentity, Workspace: req.Workspace}, err
	}
	if resp.Mode != "" && resp.Mode != ModeSandbox && resp.Mode != ModeHome {
		return RunResult{Outcome: OutcomeRefused, Reason: ReasonStateInvalid, Workspace: req.Workspace}, fmt.Errorf("%w: helper returned invalid mode %q", ErrHostIdentityUnavailable, resp.Mode)
	}
	if resp.OK && resp.Kind == "run" && resp.Mode == "" {
		return RunResult{Outcome: OutcomeRefused, Reason: ReasonStateInvalid, Workspace: req.Workspace}, fmt.Errorf("%w: helper run response omitted mode", ErrHostIdentityUnavailable)
	}
	res := RunResult{
		Outcome:             resp.Outcome,
		Reason:              resp.Reason,
		Mode:                resp.Mode,
		Workspace:           resp.Workspace,
		StartedAt:           resp.StartedAt,
		StartedAtRFC3339:    resp.StartedAtRFC3339,
		CompletedAt:         resp.CompletedAt,
		CompletedAtRFC3339:  resp.CompletedAtRFC3339,
		DurationMs:          resp.DurationMs,
		Output:              strings.ToValidUTF8(resp.Output, "\uFFFD"),
		OutputBytes:         resp.OutputBytes,
		OutputTruncated:     resp.OutputTruncated,
		CommandRedacted:     resp.CommandRedacted,
		CommandTruncated:    resp.CommandTruncated,
		ProcessGroupCleaned: resp.ProcessGroupCleaned,
	}
	if res.Workspace == "" {
		res.Workspace = req.Workspace
	}
	if resp.Exited || resp.ExitCode != 0 {
		code := resp.ExitCode
		res.ExitCode = &code
	}
	if resp.OK {
		if res.Outcome == "" {
			res.Outcome = OutcomeSuccess
		}
		if res.Reason == ReasonStartFailed && !resp.Exited {
			return res, fmt.Errorf("worker helper run failed: %s", helperErrText(resp))
		}
		return res, nil
	}
	if res.Outcome == "" {
		res.Outcome = OutcomeRefused
	}
	if res.Reason == "" {
		res.Reason = helperReasonForErrorKind(resp.ErrorKind)
	}
	if res.Reason == ReasonDisabled {
		return res, nil
	}
	return res, fmt.Errorf("worker helper run failed: %s", helperErrText(resp))
}

func helperReasonForErrorKind(kind string) string {
	switch kind {
	case "disabled":
		return ReasonDisabled
	case "state":
		return ReasonStateInvalid
	case "config", "trust":
		return ReasonConfigInvalid
	case "audit", "history":
		return ReasonAuditWrite
	case "workspace":
		return ReasonWorkspace
	case "command":
		return ReasonCommandTooLong
	case "isolation":
		return ReasonIsolation
	case "identity":
		return ReasonIdentity
	case "home":
		return ReasonHomeAccessUnavailable
	default:
		return ReasonConfigInvalid
	}
}

func helperResponseError(op string, resp helperResponse) error {
	if resp.OK {
		return nil
	}
	text := helperErrText(resp)
	if resp.ErrorKind == "identity" || resp.ErrorKind == "trust" || resp.ErrorKind == "config" || resp.ErrorKind == "state" || resp.ErrorKind == "audit" || resp.ErrorKind == "history" {
		return fmt.Errorf("%w: worker helper %s failed: %s", ErrHostIdentityUnavailable, op, text)
	}
	return fmt.Errorf("worker helper %s failed: %s", op, text)
}

func helperErrText(resp helperResponse) string {
	if strings.TrimSpace(resp.Error) != "" {
		return resp.Error
	}
	if strings.TrimSpace(resp.Reason) != "" {
		return resp.Reason
	}
	return "helper returned no error detail"
}

// callHelperRaw performs one helper protocol exchange and returns the decoded
// response even when the helper refused the request (OK=false). Transport,
// framing, version and decode errors are returned as errors wrapping
// ErrHostIdentityUnavailable for fail-closed mapping.
func callHelperRaw(ctx context.Context, m *Manager, req helperRequest, probe bool) (helperResponse, error) {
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
	return resp, nil
}
