package remotebash

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
)

// HostHelperOptions configures the privileged host-identity helper service.
// The helper must run as root (or with equivalent setuid/setgid capability),
// but only accepts requests from AllowedUID/AllowedGID and never runs a
// command as root or as that gateway identity. Peer credentials identify the
// gateway service transport only; they never authorize execution without the
// root-owned operator state and mandatory protected history below.
type HostHelperOptions struct {
	ConfigPath string
	AllowedUID int
	AllowedGID int

	// trustedUID is a package-test seam for disposable non-root unit fixtures.
	// The production helper always treats root (uid 0) as the operator owner.
	trustedUID int
	// passwdPath is a package-test seam for the root-owned passwd database.
	// The production helper always uses /etc/passwd.
	passwdPath string
}

func (o HostHelperOptions) operatorUID() int {
	if o.trustedUID != 0 {
		return o.trustedUID
	}
	return trustedOperatorUID
}

var errHelperClientClosed = errors.New("helper client closed connection")

type helperPrereqError struct {
	kind string
	err  error
}

func (e *helperPrereqError) Error() string { return e.err.Error() }
func (e *helperPrereqError) Unwrap() error { return e.err }

func helperPrereq(kind, format string, a ...interface{}) error {
	return &helperPrereqError{kind: kind, err: fmt.Errorf(format, a...)}
}

func helperPrereqKind(err error) string {
	var pe *helperPrereqError
	if errors.As(err, &pe) {
		return pe.kind
	}
	return "config"
}

type helperContext struct {
	opts       HostHelperOptions
	uid        int
	cfg        *config.Config
	rb         *config.RemoteBash
	dir        string
	stateDir   string
	historyDir string
	store      *Manager
	lim        config.RemoteBashLimits
	mode       ModeState
	modeErr    error
	homeTarget HomeTarget
	homeErr    error
	passwdPath string
	// probeFn is a package-test seam for deterministic unit fixtures. The
	// production helper always runs the real host-identity/isolation probe.
	probeFn func(context.Context, *config.RemoteBash, string, config.RemoteBashLimits) helperResponse
}

func applyModeFields(resp *helperResponse, hctx *helperContext) {
	if resp == nil || hctx == nil {
		return
	}
	if hctx.modeErr != nil {
		resp.ModeValid = false
		resp.ModeError = boundedHelperError(hctx.modeErr)
		return
	}
	resp.Mode = hctx.mode.Mode
	resp.ModeValid = true
	resp.ModeUpdatedAt = hctx.mode.UpdatedAt
	resp.ModeUpdatedAtRFC3339 = hctx.mode.UpdatedAtRFC3339
	resp.HomeName = hctx.homeTarget.Name
	resp.HomeUID = hctx.homeTarget.UID
	resp.HomeGID = hctx.homeTarget.GID
	resp.HomePath = hctx.homeTarget.Path
	if hctx.homeErr != nil {
		resp.HomeValid = false
		resp.HomeError = boundedHelperError(hctx.homeErr)
	} else {
		resp.HomeValid = hctx.homeTarget.Valid
		resp.HomeError = hctx.homeTarget.Error
	}
}

func (h *helperContext) runProbe(ctx context.Context, rb *config.RemoteBash, workspacePath string, lim config.RemoteBashLimits) helperResponse {
	var resp helperResponse
	if h != nil && h.probeFn != nil {
		resp = h.probeFn(ctx, rb, workspacePath, lim)
	} else {
		mode := ModeSandbox
		var home HomeTarget
		if h != nil && h.modeErr == nil {
			mode = h.mode.Mode
			home = h.homeTarget
		}
		resp = runHelperProbe(ctx, rb, mode, home, workspacePath, lim)
	}
	applyModeFields(&resp, h)
	return resp
}

func loadHelperContext(opts HostHelperOptions) (*helperContext, error) {
	uid := opts.operatorUID()
	cfg, err := readTrustedConfig(opts.ConfigPath, uid)
	if err != nil {
		return nil, helperPrereq("config", "%v", err)
	}
	rb := cfg.RemoteBash
	if rb == nil {
		return nil, helperPrereq("config", "remote_bash is not configured")
	}
	if err := validateTrustedDir(rb.WorkerHelper, uid, true, false); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, helperPrereq("trust", "remote-bash helper directory trust: %s (%v)", helperDirMissingDetail(rb.WorkerHelper), err)
		}
		return nil, helperPrereq("trust", "remote-bash helper directory trust: %v", err)
	}
	if _, err := validateHelperExecutableTrust(uid); err != nil {
		return nil, helperPrereq("trust", "%v", err)
	}
	passwdPath := opts.passwdPath
	if passwdPath == "" {
		passwdPath = "/etc/passwd"
	}
	if err := verifyDedicatedIdentity(rb.Identity, opts.AllowedUID, opts.AllowedGID, passwdPath); err != nil {
		return nil, helperPrereq("identity", "remote-bash helper identity: %v", err)
	}
	stateDir := filepath.Join(rb.WorkerHelper, "state")
	if err := validateStateStoreTrust(stateDir, uid); err != nil {
		return nil, helperPrereq("trust", "remote-bash helper state trust: %v", err)
	}
	historyDir := configuredHistoryDir(rb)
	if err := validateHistoryStoreTrust(historyDir, uid); err != nil {
		return nil, helperPrereq("trust", "remote-bash helper history trust: %v", err)
	}
	store := New("", rb)
	store.stateDir = stateDir
	store.historyDir = historyDir
	store.Config = rb
	ms, modeErr := store.Mode()
	homeTarget, homeErr := resolveHomeTarget(opts.AllowedUID, opts.AllowedGID, passwdPath, rb)
	return &helperContext{
		opts: opts, uid: uid, cfg: cfg, rb: rb, dir: rb.WorkerHelper,
		stateDir: stateDir, historyDir: historyDir, store: store, lim: effectiveLimits(rb.Limits),
		mode: ms, modeErr: modeErr, homeTarget: homeTarget, homeErr: homeErr, passwdPath: passwdPath,
	}, nil
}

// RunHostHelper serves the privileged host-identity helper on the Unix socket
// configured by remote_bash.worker_helper/helper.sock until ctx is cancelled.
func RunHostHelper(ctx context.Context, opts HostHelperOptions) error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("remote-bash helper must run as root (effective uid is %d)", os.Geteuid())
	}
	if opts.AllowedUID <= 0 || opts.AllowedGID <= 0 {
		return fmt.Errorf("remote-bash helper requires positive --allowed-uid and --allowed-gid")
	}
	if strings.TrimSpace(opts.ConfigPath) == "" || !filepath.IsAbs(opts.ConfigPath) {
		return fmt.Errorf("remote-bash helper requires an absolute --config path")
	}
	hctx, err := loadHelperContext(opts)
	if err != nil {
		return fmt.Errorf("remote-bash helper: %w", err)
	}
	dir := hctx.dir
	sock := filepath.Join(dir, helperSocketName)
	if st, err := os.Lstat(sock); err == nil {
		if st.Mode()&os.ModeSocket == 0 || st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("remote-bash helper socket path exists and is not a socket: %s", sock)
		}
		owner, ok := fileOwner(st)
		if !ok || (owner != hctx.uid && owner != opts.AllowedUID) {
			return fmt.Errorf("remote-bash helper stale socket has untrusted owner: %s", sock)
		}
		if err := os.Remove(sock); err != nil {
			return fmt.Errorf("remove stale remote-bash helper socket: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("stat remote-bash helper socket: %w", err)
	}

	oldUmask := syscall.Umask(0o077)
	defer syscall.Umask(oldUmask)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		return fmt.Errorf("listen remote-bash helper socket: %w", err)
	}
	listener.SetUnlinkOnClose(true)
	cleanup := true
	defer func() {
		_ = listener.Close()
		if cleanup {
			_ = os.Remove(sock)
		}
	}()
	if err := os.Chown(sock, opts.AllowedUID, opts.AllowedGID); err != nil {
		return fmt.Errorf("chown remote-bash helper socket: %w", err)
	}
	if err := os.Chmod(sock, 0o600); err != nil {
		return fmt.Errorf("chmod remote-bash helper socket: %w", err)
	}
	if st, err := os.Lstat(sock); err != nil || st.Mode()&os.ModeSocket == 0 || st.Mode().Perm() != 0o600 {
		return fmt.Errorf("remote-bash helper socket verification failed: %v", err)
	}

	go func() {
		<-ctx.Done()
		_ = listener.Close()
	}()

	sem := make(chan struct{}, 16)
	var wg sync.WaitGroup
	for {
		conn, err := listener.AcceptUnix()
		if err != nil {
			if ctx.Err() != nil {
				break
			}
			return fmt.Errorf("accept remote-bash helper connection: %w", err)
		}
		select {
		case sem <- struct{}{}:
		default:
			_ = conn.Close()
			continue
		}
		wg.Add(1)
		go func(c *net.UnixConn) {
			defer wg.Done()
			defer func() { <-sem }()
			defer c.Close()
			handleHelperConn(ctx, c, opts)
		}(conn)
	}
	wg.Wait()
	cleanup = false
	return nil
}

func handleHelperConn(ctx context.Context, conn *net.UnixConn, opts HostHelperOptions) {
	uid, gid, err := peerCredentials(conn)
	if err != nil {
		writeHelperResponse(conn, helperResponse{Version: helperProtocolVersion, OK: false, ErrorKind: "auth", Error: "unauthorized helper peer"})
		return
	}
	// AllowedUID/AllowedGID identify the unprivileged gateway service
	// transport. Root is the local trusted operator and may use the socket only
	// for the read-only validate check needed by root-operated status/on/off
	// readiness reporting; it never receives a run/control path here. Same-UID
	// gateway peers are never treated as operators.
	rootOperatorValidate := uid == 0
	if !rootOperatorValidate && (uid != uint32(opts.AllowedUID) || gid != uint32(opts.AllowedGID)) {
		writeHelperResponse(conn, helperResponse{Version: helperProtocolVersion, OK: false, ErrorKind: "auth", Error: "unauthorized helper peer"})
		return
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	br := bufio.NewReaderSize(conn, 64*1024)
	line, err := br.ReadBytes('\n')
	if err != nil {
		return
	}
	_ = conn.SetReadDeadline(time.Time{})
	if len(line) > 64*1024 {
		writeHelperResponse(conn, helperResponse{Version: helperProtocolVersion, OK: false, ErrorKind: "protocol", Error: "request too large"})
		return
	}
	var req helperRequest
	dec := json.NewDecoder(strings.NewReader(string(line)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil || req.Version != helperProtocolVersion {
		writeHelperResponse(conn, helperResponse{Version: helperProtocolVersion, OK: false, ErrorKind: "protocol", Error: "invalid helper request"})
		return
	}
	if rootOperatorValidate && req.Operation != "validate" {
		writeHelperResponse(conn, helperResponse{Version: helperProtocolVersion, OK: false, ErrorKind: "auth", Error: "root operator socket peer may only validate"})
		return
	}

	reqCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	readerStop := make(chan struct{})
	go func() {
		var buf [1]byte
		for {
			_, err := br.Read(buf[:])
			if err == nil {
				continue
			}
			select {
			case <-readerStop:
				return
			default:
				cancel(errHelperClientClosed)
				return
			}
		}
	}()

	resp := processHelperRequest(reqCtx, req, opts)
	close(readerStop)
	writeHelperResponse(conn, resp)
}

func processHelperRequest(ctx context.Context, req helperRequest, opts HostHelperOptions) helperResponse {
	base := helperResponse{Version: helperProtocolVersion}
	hctx, err := loadHelperContext(opts)
	if err != nil {
		base.ErrorKind = helperPrereqKind(err)
		base.Reason = helperReasonForErrorKind(base.ErrorKind)
		base.Error = boundedHelperError(err)
		return base
	}
	switch req.Operation {
	case "validate":
		return helperValidate(ctx, hctx, req)
	case "probe":
		return helperProbe(ctx, hctx, req)
	case "run":
		return helperRun(ctx, hctx, req)
	default:
		base.ErrorKind, base.Error = "protocol", "unknown operation"
		return base
	}
}

func boundedWorkspaceLabel(ws string) string {
	if remoteBashLabel(ws) {
		return ws
	}
	return SanitizeMetadata(ws, 64)
}

func resolveHelperWorkspace(hctx *helperContext, label string) (wsLabel, wsPath, reason, kind, msg string) {
	wsLabel = label
	if wsLabel == "" {
		if len(hctx.rb.ApprovedWorkspaces) > 0 {
			wsLabel = hctx.rb.ApprovedWorkspaces[0].Name
		}
	}
	if !remoteBashLabel(wsLabel) {
		return "", "", ReasonInvalidWorkspace, "workspace", "workspace must be an operator-approved workspace label"
	}
	wsPath = ""
	for _, ws := range hctx.rb.ApprovedWorkspaces {
		if ws.Name == wsLabel {
			wsPath = ws.Path
			break
		}
	}
	if wsPath == "" {
		return wsLabel, "", ReasonWorkspace, "workspace", "workspace is not operator-approved"
	}
	if err := verifyWorkspacePath(wsPath); err != nil {
		return wsLabel, "", ReasonWorkspace, "workspace", err.Error()
	}
	return wsLabel, wsPath, "", "", ""
}

func helperResponseForRefusal(req helperRequest, resp helperResponse, reason, kind, msg string) helperResponse {
	resp.OK = false
	if resp.Kind == "" {
		resp.Kind = "run"
	}
	if resp.Outcome == "" {
		resp.Outcome = OutcomeRefused
	}
	resp.Reason = reason
	resp.ErrorKind = kind
	resp.Error = boundedHelperError(errors.New(msg))
	resp.Workspace = boundedWorkspaceLabel(req.Workspace)
	return resp
}

func helperRefuse(hctx *helperContext, req helperRequest, sanitized string, redacted, truncated bool, mode, reason, kind, msg string) helperResponse {
	ws := boundedWorkspaceLabel(req.Workspace)
	resp := helperResponseForRefusal(req, helperResponse{Version: helperProtocolVersion, Kind: "run"}, reason, kind, msg)
	resp.Mode = mode
	if hctx != nil && hctx.modeErr == nil {
		resp.ModeValid = true
	} else {
		applyModeFields(&resp, hctx)
	}
	if err := hctx.store.recordRefusal(mode, ws, sanitized, redacted, truncated, reason); err != nil {
		resp.Reason = ReasonAuditAvailable
		resp.ErrorKind = "audit"
		resp.Error = boundedHelperError(fmt.Errorf("protected history unavailable while recording refusal: %w", err))
	}
	return resp
}

func helperAuditError(hctx *helperContext, req helperRequest, err error) helperResponse {
	resp := helperResponseForRefusal(req, helperResponse{Version: helperProtocolVersion, Kind: "run"}, ReasonAuditAvailable, "audit",
		"protected remote-bash history unavailable or corrupt: "+err.Error())
	if hctx != nil && hctx.modeErr == nil {
		resp.Mode = hctx.mode.Mode
		resp.ModeValid = true
	}
	return resp
}

func helperValidate(ctx context.Context, hctx *helperContext, req helperRequest) helperResponse {
	base := helperResponse{Version: helperProtocolVersion, Kind: "probe"}
	applyModeFields(&base, hctx)
	if hctx.modeErr != nil {
		base.OK = false
		base.Reason, base.ErrorKind, base.Error = ReasonStateInvalid, "state",
			boundedHelperError(fmt.Errorf("remote bash mode state unavailable or invalid: %w", hctx.modeErr))
		return base
	}
	_, wsPath, reason, kind, msg := resolveHelperWorkspace(hctx, req.Workspace)
	if reason != "" {
		base.OK = false
		base.Reason, base.ErrorKind, base.Error = reason, kind, msg
		return base
	}
	st, err := hctx.store.State()
	if err != nil {
		base.OK = false
		base.Reason, base.ErrorKind, base.Error = ReasonStateInvalid, "state", boundedHelperError(fmt.Errorf("remote bash state unavailable or invalid: %w", err))
		return base
	}
	if hctx.mode.Mode == ModeHome && hctx.homeErr != nil {
		base.OK = false
		base.Reason, base.ErrorKind, base.Error = ReasonHomeAccessUnavailable, "home",
			boundedHelperError(fmt.Errorf("operator home access unavailable: %w", hctx.homeErr))
		return base
	}
	if _, err := hctx.store.readHistory(); err != nil {
		base.OK = false
		base.Reason, base.ErrorKind, base.Error = ReasonAuditAvailable, "audit", boundedHelperError(err)
		return base
	}
	// Always verify the host identity, sandbox and ownership probe, including
	// while disabled: status/doctor must never claim verified isolation or
	// readiness from a skipped probe. This validates safely without enabling
	// or accepting any caller command.
	probeCtx, cancel := context.WithTimeout(ctx, DefaultProbeTimeout)
	defer cancel()
	probe := hctx.runProbe(probeCtx, hctx.rb, wsPath, hctx.lim)
	if !probe.OK {
		probe.Version = helperProtocolVersion
		probe.Kind = "probe"
		applyModeFields(&probe, hctx)
		return probe
	}
	base.OK = true
	base.Enabled = st.Enabled
	base.ProbeVerified = probe.ProbeVerified
	base.HostUID, base.HostGID = probe.HostUID, probe.HostGID
	base.FileUID, base.FileGID = probe.FileUID, probe.FileGID
	applyModeFields(&base, hctx)
	return base
}

func helperProbe(ctx context.Context, hctx *helperContext, req helperRequest) helperResponse {
	base := helperResponse{Version: helperProtocolVersion, Kind: "probe"}
	applyModeFields(&base, hctx)
	if hctx.modeErr != nil {
		base.OK = false
		base.Reason, base.ErrorKind, base.Error = ReasonStateInvalid, "state",
			boundedHelperError(fmt.Errorf("remote bash mode state unavailable or invalid: %w", hctx.modeErr))
		return base
	}
	_, _, reason, kind, msg := resolveHelperWorkspace(hctx, req.Workspace)
	if reason != "" {
		base.OK = false
		base.Reason, base.ErrorKind, base.Error = reason, kind, msg
		return base
	}
	st, err := hctx.store.State()
	if err != nil {
		base.OK = false
		base.Reason, base.ErrorKind, base.Error = ReasonStateInvalid, "state", boundedHelperError(fmt.Errorf("remote bash state unavailable or invalid: %w", err))
		return base
	}
	if !st.Enabled {
		base.OK = false
		base.Reason, base.ErrorKind, base.Error = ReasonDisabled, "disabled", "remote bash is disabled by operator state"
		return base
	}
	if hctx.mode.Mode == ModeHome && hctx.homeErr != nil {
		base.OK = false
		base.Reason, base.ErrorKind, base.Error = ReasonHomeAccessUnavailable, "home",
			boundedHelperError(fmt.Errorf("operator home access unavailable: %w", hctx.homeErr))
		return base
	}
	if _, err := hctx.store.readHistory(); err != nil {
		return helperAuditError(hctx, req, err)
	}
	// Revalidate trusted prerequisites immediately before any sandbox execution.
	recheck, err := loadHelperContext(hctx.opts)
	if err != nil {
		base.OK = false
		base.ErrorKind, base.Error = helperPrereqKind(err), boundedHelperError(err)
		base.Reason = helperReasonForErrorKind(base.ErrorKind)
		return base
	}
	if recheck.modeErr != nil || recheck.mode.Mode != hctx.mode.Mode {
		base.OK = false
		base.Reason, base.ErrorKind, base.Error = ReasonModeChanged, "mode", "remote bash mode changed before probe"
		return base
	}
	if recheck.mode.Mode == ModeHome && recheck.homeErr != nil {
		base.OK = false
		base.Reason, base.ErrorKind, base.Error = ReasonHomeAccessUnavailable, "home",
			boundedHelperError(fmt.Errorf("operator home access unavailable: %w", recheck.homeErr))
		return base
	}
	st2, err := recheck.store.State()
	if err != nil || !st2.Enabled {
		base.OK = false
		base.Reason, base.ErrorKind, base.Error = ReasonDisabled, "disabled", "remote bash is disabled by operator state"
		return base
	}
	_, freshPath, freshReason, freshKind, freshMsg := resolveHelperWorkspace(recheck, req.Workspace)
	if freshReason != "" {
		base.OK = false
		base.Reason, base.ErrorKind, base.Error = freshReason, freshKind, freshMsg
		return base
	}
	probeCtx, cancel := context.WithTimeout(ctx, DefaultProbeTimeout)
	defer cancel()
	probe := recheck.runProbe(probeCtx, recheck.rb, freshPath, recheck.lim)
	if !probe.OK {
		probe.Version = helperProtocolVersion
		probe.Kind = "probe"
		applyModeFields(&probe, recheck)
		return probe
	}
	probe.Version = helperProtocolVersion
	probe.Kind = "probe"
	probe.Enabled = true
	probe.ProbeVerified = true
	applyModeFields(&probe, recheck)
	return probe
}

func helperRun(ctx context.Context, hctx *helperContext, req helperRequest) helperResponse {
	sanitized, redacted, cmdTruncated := SanitizeCommand(req.Command)
	lim := hctx.lim
	modeLabel := ""
	if hctx.modeErr == nil {
		modeLabel = hctx.mode.Mode
	}

	st, stateErr := hctx.store.State()
	if stateErr != nil {
		return helperRefuse(hctx, req, sanitized, redacted, cmdTruncated, modeLabel, ReasonStateInvalid, "state",
			"remote bash state unavailable or invalid: "+stateErr.Error())
	}
	if hctx.modeErr != nil {
		return helperRefuse(hctx, req, sanitized, redacted, cmdTruncated, "", ReasonStateInvalid, "state",
			"remote bash mode state unavailable or invalid: "+hctx.modeErr.Error())
	}
	modeLabel = hctx.mode.Mode
	if !st.Enabled {
		return helperRefuse(hctx, req, sanitized, redacted, cmdTruncated, modeLabel, ReasonDisabled, "disabled", "remote bash is disabled by operator state")
	}
	if hctx.mode.Mode == ModeHome && hctx.homeErr != nil {
		return helperRefuse(hctx, req, sanitized, redacted, cmdTruncated, modeLabel, ReasonHomeAccessUnavailable, "home",
			"operator home access unavailable: "+hctx.homeErr.Error())
	}
	wsLabel, _, reason, kind, msg := resolveHelperWorkspace(hctx, req.Workspace)
	if reason != "" {
		return helperRefuse(hctx, req, sanitized, redacted, cmdTruncated, modeLabel, reason, kind, msg)
	}
	if len(req.Command) == 0 || trimSpace(req.Command) == "" {
		return helperRefuse(hctx, req, "", false, false, modeLabel, ReasonEmptyCommand, "command", "remote bash command is empty")
	}
	if len(req.Command) > lim.MaxCommandBytes {
		return helperRefuse(hctx, req, sanitized, redacted, cmdTruncated, modeLabel, ReasonCommandTooLong, "command",
			fmt.Sprintf("remote bash command exceeds %d bytes", lim.MaxCommandBytes))
	}
	if strings.ContainsRune(req.Command, '\x00') {
		return helperRefuse(hctx, req, sanitized, redacted, cmdTruncated, modeLabel, ReasonCommandTooLong, "command", "remote bash command contains NUL")
	}
	if _, err := hctx.store.readHistory(); err != nil {
		return helperAuditError(hctx, req, err)
	}

	started := hctx.store.now()
	entry, err := hctx.store.beginAttempt(modeLabel, wsLabel, sanitized, redacted, cmdTruncated, started)
	if err != nil {
		resp := helperResponseForRefusal(req, helperResponse{Version: helperProtocolVersion, Kind: "run"}, ReasonAuditAvailable, "audit",
			"protected audit preflight failed; command was not executed: "+err.Error())
		resp.Mode = modeLabel
		resp.ModeValid = true
		return resp
	}

	timeout := time.Duration(lim.DefaultTimeoutSeconds) * time.Second
	baseCtx, baseCancel := context.WithTimeout(ctx, timeout)
	defer baseCancel()
	runCtx, cancelCause := context.WithCancelCause(baseCtx)
	defer cancelCause(context.Canceled)

	watcherDone := make(chan struct{})
	var watchWG sync.WaitGroup
	watchWG.Add(1)
	go func() {
		defer watchWG.Done()
		interval := hctx.store.DisablePollInterval
		if interval <= 0 {
			interval = DefaultDisablePoll
		}
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-watcherDone:
				return
			case <-runCtx.Done():
				return
			case <-ticker.C:
				st, err := hctx.store.State()
				if err != nil || !st.Enabled {
					cancelCause(errRemoteBashDisabled)
					return
				}
				ms, merr := hctx.store.Mode()
				if merr != nil || ms.Mode != modeLabel {
					cancelCause(errRemoteBashModeChanged)
					return
				}
			}
		}
	}()
	stopWatcher := func() {
		close(watcherDone)
		watchWG.Wait()
	}

	completedAt := func() (time.Time, time.Duration) {
		now := hctx.store.now()
		d := now.Sub(started)
		if d < 0 {
			d = 0
		}
		return now, d
	}
	finishExisting := func(outcome string, exitCode *int, reason string, cleaned bool, outputBytes int64, outputTruncated bool) error {
		now, d := completedAt()
		return hctx.store.finishAttempt(entry.ID, outcome, exitCode, reason, now, d, cleaned, outputBytes, outputTruncated)
	}
	responseForAttempt := func(outcome, reason string, exitCode *int, exited bool, cleaned bool, seen int64, output string, truncated bool) helperResponse {
		now, d := completedAt()
		return helperResponse{
			Version: helperProtocolVersion, OK: true, Kind: "run", Enabled: true,
			Mode: modeLabel, ModeValid: true,
			AttemptID: entry.ID, Workspace: entry.Workspace,
			Outcome: outcome, Reason: reason,
			StartedAt: started.Unix(), StartedAtRFC3339: started.UTC().Format(time.RFC3339),
			CompletedAt: now.Unix(), CompletedAtRFC3339: now.UTC().Format(time.RFC3339),
			DurationMs: d.Milliseconds(),
			Exited:     exited, ExitCode: exitCodeValue(exitCode),
			Output: output, OutputBytes: seen, OutputTruncated: truncated,
			CommandRedacted: redacted, CommandTruncated: cmdTruncated,
			ProcessGroupCleaned: cleaned,
			Cancelled:           outcome == OutcomeCancelled, TimedOut: outcome == OutcomeTimeout,
		}
	}
	finishAndRespondRefused := func(outcome, reason, kind, msg string, exitCode *int, exited bool, cleaned bool, seen int64, output string, truncated bool) helperResponse {
		stopWatcher()
		if ferr := finishExisting(outcome, exitCode, reason, cleaned, seen, truncated); ferr != nil {
			resp := helperResponseForRefusal(req, helperResponse{Version: helperProtocolVersion, Kind: "run"}, ReasonAuditAvailable, "audit",
				"protected audit update failed: "+ferr.Error())
			resp.Mode = modeLabel
			resp.ModeValid = true
			return resp
		}
		if outcome == OutcomeCancelled || outcome == OutcomeTimeout {
			return responseForAttempt(outcome, reason, exitCode, exited, cleaned, seen, output, truncated)
		}
		resp := helperResponseForRefusal(req, helperResponse{Version: helperProtocolVersion, Kind: "run"}, reason, kind, msg)
		resp.AttemptID = entry.ID
		resp.Outcome = outcome
		resp.ErrorKind = kind
		resp.Error = boundedHelperError(errors.New(msg))
		resp.Mode = modeLabel
		resp.ModeValid = true
		return resp
	}

	// Revalidate trusted config/paths/state immediately before probe/execution.
	recheck, err := loadHelperContext(hctx.opts)
	if err != nil {
		return finishAndRespondRefused(OutcomeRefused, ReasonConfigInvalid, helperPrereqKind(err), err.Error(), nil, false, true, 0, "", false)
	}
	if recheck.modeErr != nil || recheck.mode.Mode != modeLabel {
		return finishAndRespondRefused(OutcomeCancelled, ReasonModeChanged, "mode", "remote bash mode changed before execution", nil, false, true, 0, "", false)
	}
	if modeLabel == ModeHome && recheck.homeErr != nil {
		return finishAndRespondRefused(OutcomeRefused, ReasonHomeAccessUnavailable, "home",
			"operator home access unavailable: "+recheck.homeErr.Error(), nil, false, true, 0, "", false)
	}
	st2, err := recheck.store.State()
	if err != nil || !st2.Enabled {
		return finishAndRespondRefused(OutcomeCancelled, ReasonDisabledRun, "disabled", "remote bash disabled before execution", nil, false, true, 0, "", false)
	}
	_, freshPath, freshReason, freshKind, freshMsg := resolveHelperWorkspace(recheck, req.Workspace)
	if freshReason != "" {
		return finishAndRespondRefused(OutcomeRefused, freshReason, freshKind, freshMsg, nil, false, true, 0, "", false)
	}
	freshLim := recheck.lim
	if len(req.Command) > freshLim.MaxCommandBytes {
		return finishAndRespondRefused(OutcomeRefused, ReasonCommandTooLong, "command",
			fmt.Sprintf("remote bash command exceeds %d bytes", freshLim.MaxCommandBytes), nil, false, true, 0, "", false)
	}

	// Runtime host-identity/ownership probe now runs under the same audited
	// attempt context and is cancelled by disable or a mode switch.
	probe := recheck.runProbe(runCtx, recheck.rb, freshPath, freshLim)
	if !probe.OK {
		cause := context.Cause(runCtx)
		outcome := OutcomeRefused
		reason := probe.Reason
		if reason == "" {
			if probe.ErrorKind == "identity" {
				reason = ReasonIdentity
			} else {
				reason = ReasonIsolation
			}
		}
		if errors.Is(cause, errRemoteBashDisabled) {
			outcome, reason = OutcomeCancelled, ReasonDisabledRun
		} else if errors.Is(cause, errRemoteBashModeChanged) {
			outcome, reason = OutcomeCancelled, ReasonModeChanged
		} else if errors.Is(baseCtx.Err(), context.DeadlineExceeded) {
			outcome, reason = OutcomeTimeout, ReasonTimeoutExpired
		} else if ctx.Err() != nil || errors.Is(cause, errHelperClientClosed) {
			outcome, reason = OutcomeCancelled, ReasonCancelRequested
		}
		return finishAndRespondRefused(outcome, reason, probe.ErrorKind, helperErrText(probe), nil, false, false, 0, "", false)
	}
	if errors.Is(context.Cause(runCtx), errRemoteBashDisabled) {
		return finishAndRespondRefused(OutcomeCancelled, ReasonDisabledRun, "disabled", "remote bash disabled before execution", nil, false, true, 0, "", false)
	}
	if errors.Is(context.Cause(runCtx), errRemoteBashModeChanged) {
		return finishAndRespondRefused(OutcomeCancelled, ReasonModeChanged, "mode", "remote bash mode changed before execution", nil, false, true, 0, "", false)
	}

	// Synchronous authorization and trusted-prerequisite recheck immediately
	// before spawning the command process.
	st3, err := recheck.store.State()
	if err != nil || !st3.Enabled {
		return finishAndRespondRefused(OutcomeCancelled, ReasonDisabledRun, "disabled", "remote bash disabled before execution", nil, false, true, 0, "", false)
	}
	finalCtx, ferr := loadHelperContext(hctx.opts)
	if ferr != nil {
		return finishAndRespondRefused(OutcomeRefused, ReasonConfigInvalid, helperPrereqKind(ferr), ferr.Error(), nil, false, true, 0, "", false)
	}
	if finalCtx.modeErr != nil || finalCtx.mode.Mode != modeLabel {
		return finishAndRespondRefused(OutcomeCancelled, ReasonModeChanged, "mode", "remote bash mode changed before execution", nil, false, true, 0, "", false)
	}
	if modeLabel == ModeHome && finalCtx.homeErr != nil {
		return finishAndRespondRefused(OutcomeRefused, ReasonHomeAccessUnavailable, "home",
			"operator home access unavailable: "+finalCtx.homeErr.Error(), nil, false, true, 0, "", false)
	}
	st4, err := finalCtx.store.State()
	if err != nil || !st4.Enabled {
		return finishAndRespondRefused(OutcomeCancelled, ReasonDisabledRun, "disabled", "remote bash disabled before execution", nil, false, true, 0, "", false)
	}
	_, finalPath, finalReason, finalKind, finalMsg := resolveHelperWorkspace(finalCtx, req.Workspace)
	if finalReason != "" {
		return finishAndRespondRefused(OutcomeRefused, finalReason, finalKind, finalMsg, nil, false, true, 0, "", false)
	}
	finalLim := finalCtx.lim
	if len(req.Command) > finalLim.MaxCommandBytes {
		return finishAndRespondRefused(OutcomeRefused, ReasonCommandTooLong, "command",
			fmt.Sprintf("remote bash command exceeds %d bytes", finalLim.MaxCommandBytes), nil, false, true, 0, "", false)
	}

	var argv []string
	execIdentity := finalCtx.rb.Identity
	if finalCtx.mode.Mode == ModeHome {
		execIdentity = config.RemoteBashIdentity{Name: finalCtx.homeTarget.Name, UID: finalCtx.homeTarget.UID, GID: finalCtx.homeTarget.GID}
		argv, err = buildHomeBwrapArgv(defaultBwrapPath, defaultBashPath, execIdentity, finalPath, finalCtx.homeTarget.Path, finalLim,
			commandArgv(defaultBashPath, finalLim, req.Command))
	} else {
		argv, err = buildBwrapArgv(defaultBwrapPath, defaultBashPath, execIdentity, finalPath, finalLim, commandArgv(defaultBashPath, finalLim, req.Command))
	}
	if err != nil {
		return finishAndRespondRefused(OutcomeRefused, ReasonIsolation, "isolation", err.Error(), nil, false, true, 0, "", false)
	}
	res, execErr := executeSandboxed(runCtx, execIdentity, argv, finalLim)
	cause := context.Cause(runCtx)
	timeoutHit := errors.Is(baseCtx.Err(), context.DeadlineExceeded) || res.timedOut
	stopWatcher()

	var exitPtr *int
	if res.exited {
		code := res.exitCode
		exitPtr = &code
	} else if res.exitCode != 0 {
		code := res.exitCode
		exitPtr = &code
	}
	outcome := OutcomeSuccess
	reason = ""
	switch {
	case errors.Is(cause, errRemoteBashDisabled):
		outcome, reason = OutcomeCancelled, ReasonDisabledRun
	case errors.Is(cause, errRemoteBashModeChanged):
		outcome, reason = OutcomeCancelled, ReasonModeChanged
	case timeoutHit:
		outcome, reason = OutcomeTimeout, ReasonTimeoutExpired
	case ctx.Err() != nil || errors.Is(cause, errHelperClientClosed) || (res.cancelled && !timeoutHit && !errors.Is(cause, errRemoteBashDisabled) && !errors.Is(cause, errRemoteBashModeChanged)):
		outcome, reason = OutcomeCancelled, ReasonCancelRequested
	case execErr == nil && res.exited && res.exitCode == 0:
		outcome = OutcomeSuccess
	case execErr != nil && !res.exited:
		outcome, reason = OutcomeFailed, ReasonStartFailed
	default:
		outcome = OutcomeFailed
		if res.exited {
			reason = ""
		} else {
			reason = "wait_error"
		}
	}
	now, d := completedAt()
	if finishErr := hctx.store.finishAttempt(entry.ID, outcome, exitPtr, reason, now, d, res.groupClean, res.seen, res.truncated); finishErr != nil {
		resp := helperResponseForRefusal(req, helperResponse{Version: helperProtocolVersion, Kind: "run"}, ReasonAuditWrite, "audit",
			"protected audit update failed after execution: "+finishErr.Error())
		resp.Mode = modeLabel
		resp.ModeValid = true
		return resp
	}
	resp := helperResponse{
		Version: helperProtocolVersion, OK: true, Kind: "run", Enabled: true,
		Mode: modeLabel, ModeValid: true,
		AttemptID: entry.ID, Workspace: entry.Workspace,
		Outcome: outcome, Reason: reason,
		StartedAt: started.Unix(), StartedAtRFC3339: started.UTC().Format(time.RFC3339),
		CompletedAt: now.Unix(), CompletedAtRFC3339: now.UTC().Format(time.RFC3339),
		DurationMs: d.Milliseconds(),
		Exited:     res.exited, ExitCode: res.exitCode,
		Output: res.output, OutputBytes: res.seen, OutputTruncated: res.truncated,
		CommandRedacted: redacted, CommandTruncated: cmdTruncated,
		ProcessGroupCleaned: res.groupClean,
		Cancelled:           outcome == OutcomeCancelled, TimedOut: outcome == OutcomeTimeout,
		HostUID: res.hostUID, HostGID: res.hostGID,
	}
	if exitPtr != nil {
		resp.ExitCode = *exitPtr
	}
	return resp
}

func exitCodeValue(code *int) int {
	if code == nil {
		return 0
	}
	return *code
}

const (
	probeExitWorkspaceWrite = 41
	probeExitHomeWrite      = 42
	probeExitIdentityQuery  = 43
)

// probeBwrapArgv keeps the probe's working directory at /tmp so a missing
// workspace/home permission reports the specific probe-file write failure
// instead of bwrap failing at --chdir. The probe script uses absolute paths.
func probeBwrapArgv(argv []string) []string {
	out := append([]string(nil), argv...)
	for i := 0; i+1 < len(out); i++ {
		if out[i] == "--chdir" {
			out[i+1] = "/tmp"
			break
		}
	}
	return out
}

func helperProbeScript(mode, name string) string {
	if mode == ModeHome {
		return fmt.Sprintf(`umask 077; set -C; : > "$HOME/%s" || exit %d; /usr/bin/id -u || exit %d; /usr/bin/id -g || exit %d`,
			name, probeExitHomeWrite, probeExitIdentityQuery, probeExitIdentityQuery)
	}
	return fmt.Sprintf(`umask 077; set -C; : > /workspace/%s || exit %d; /usr/bin/id -u || exit %d; /usr/bin/id -g || exit %d`,
		name, probeExitWorkspaceWrite, probeExitIdentityQuery, probeExitIdentityQuery)
}

func runHelperProbe(ctx context.Context, rb *config.RemoteBash, mode string, home HomeTarget, workspacePath string, lim config.RemoteBashLimits) helperResponse {
	base := helperResponse{Version: helperProtocolVersion, Kind: "probe", Mode: mode, ModeValid: true}
	name := ".mpm-remote-bash-probe-" + randomHex(16)
	var id config.RemoteBashIdentity
	var script string
	var argv []string
	var err error
	var probePath, probeKind string
	bashPath := defaultBashPath
	if mode == ModeHome {
		if !home.Valid || home.Path == "" || home.UID <= 0 || home.GID <= 0 {
			base.ErrorKind, base.Error = "home", "operator home target is invalid or unavailable"
			base.Reason = ReasonHomeAccessUnavailable
			return base
		}
		id = config.RemoteBashIdentity{Name: home.Name, UID: home.UID, GID: home.GID}
		probePath = filepath.Join(home.Path, name)
		probeKind = "home"
		script = helperProbeScript(ModeHome, name)
		argv, err = buildHomeBwrapArgv(defaultBwrapPath, bashPath, id, workspacePath, home.Path, lim, []string{bashPath, "--noprofile", "--norc", "-c", script})
		if err == nil {
			argv = probeBwrapArgv(argv)
		}
	} else {
		id = rb.Identity
		probePath = filepath.Join(workspacePath, name)
		probeKind = "workspace"
		script = helperProbeScript(ModeSandbox, name)
		argv, err = buildBwrapArgv(defaultBwrapPath, bashPath, id, workspacePath, lim, []string{bashPath, "--noprofile", "--norc", "-c", script})
		if err == nil {
			argv = probeBwrapArgv(argv)
		}
	}
	if probePath != "" {
		defer func() { _ = os.Remove(probePath) }()
	}
	if err != nil {
		base.ErrorKind, base.Error = "isolation", boundedHelperError(err)
		base.Reason = ReasonIsolation
		return base
	}
	res, err := executeSandboxed(ctx, id, argv, lim)
	if err != nil {
		if errors.Is(err, ErrHostIdentityUnavailable) {
			base.ErrorKind, base.Error = "identity", boundedHelperError(err)
			base.Reason = ReasonIdentity
		} else {
			base.ErrorKind, base.Error = "isolation", boundedHelperError(err)
			base.Reason = ReasonIsolation
		}
		return base
	}
	if res.cancelled || res.timedOut || !res.exited {
		base.ErrorKind, base.Error = "isolation", "nested sandbox probe did not complete"
		base.Reason = ReasonIsolation
		return base
	}
	switch res.exitCode {
	case 0:
	case probeExitWorkspaceWrite:
		base.ErrorKind, base.Error = "workspace", "workspace probe file could not be created by the restricted identity; verify approved workspace ownership/mode for the dedicated identity"
		base.Reason = ReasonIsolation
		return base
	case probeExitHomeWrite:
		base.ErrorKind, base.Error = "home", "home probe file could not be created by the operator home identity; verify operator home permissions"
		base.Reason = ReasonHomeAccessUnavailable
		return base
	case probeExitIdentityQuery:
		base.ErrorKind, base.Error = "identity", "nested sandbox identity query failed"
		base.Reason = ReasonIdentity
		return base
	default:
		base.ErrorKind, base.Error = "isolation", fmt.Sprintf("nested sandbox probe failed (exit %d)", res.exitCode)
		base.Reason = ReasonIsolation
		return base
	}
	fields := strings.Fields(res.output)
	if len(fields) != 2 {
		base.ErrorKind, base.Error = "identity", "nested sandbox identity response malformed"
		base.Reason = ReasonIdentity
		return base
	}
	observedUID, uidErr := strconv.Atoi(fields[0])
	observedGID, gidErr := strconv.Atoi(fields[1])
	if uidErr != nil || gidErr != nil {
		base.ErrorKind, base.Error = "identity", "nested sandbox identity response malformed"
		base.Reason = ReasonIdentity
		return base
	}
	if observedUID != id.UID || observedGID != id.GID {
		base.ErrorKind, base.Error = "identity", fmt.Sprintf("nested sandbox identity mismatch: observed %d:%d, want %d:%d", observedUID, observedGID, id.UID, id.GID)
		base.Reason = ReasonIdentity
		return base
	}
	info, err := os.Lstat(probePath)
	if err != nil {
		base.ErrorKind = probeKind
		if probeKind == "home" {
			base.Error, base.Reason = "home host probe ownership file unavailable after execution; verify operator home permissions", ReasonHomeAccessUnavailable
		} else {
			base.Error, base.Reason = "workspace host probe ownership file unavailable after execution; verify approved workspace permissions for the dedicated identity", ReasonIsolation
		}
		return base
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		base.ErrorKind = probeKind
		if probeKind == "home" {
			base.Error, base.Reason = "home host probe ownership file is not a regular file; verify operator home permissions", ReasonHomeAccessUnavailable
		} else {
			base.Error, base.Reason = "workspace host probe ownership file is not a regular file; verify approved workspace permissions for the dedicated identity", ReasonIsolation
		}
		return base
	}
	fileUID, fileGID, ok := fileOwnerGID(info)
	if !ok || fileUID != id.UID || fileGID != id.GID {
		base.ErrorKind = probeKind
		if probeKind == "home" {
			base.Error = fmt.Sprintf("home probe file owner %d:%d does not match target identity %d:%d; verify operator home ownership/mode", fileUID, fileGID, id.UID, id.GID)
			base.Reason = ReasonHomeAccessUnavailable
		} else {
			base.Error = fmt.Sprintf("workspace probe file owner %d:%d does not match target identity %d:%d; verify approved workspace ownership/mode for the dedicated identity", fileUID, fileGID, id.UID, id.GID)
			base.Reason = ReasonIsolation
		}
		return base
	}
	base.OK = true
	base.Enabled = true
	base.ProbeVerified = true
	base.HostUID = res.hostUID
	base.HostGID = res.hostGID
	base.FileUID = fileUID
	base.FileGID = fileGID
	return base
}

type sandboxRunResult struct {
	output     string
	seen       int64
	truncated  bool
	exited     bool
	exitCode   int
	cancelled  bool
	timedOut   bool
	groupClean bool
	hostUID    int
	hostGID    int
}

func executeSandboxed(ctx context.Context, id config.RemoteBashIdentity, bwrapArgv []string, lim config.RemoteBashLimits) (sandboxRunResult, error) {
	if len(bwrapArgv) < 2 {
		return sandboxRunResult{}, fmt.Errorf("sandbox argv is empty")
	}
	// Re-execute this helper binary through /proc/self/exe so the child can
	// perform the post-setuid handshake even when the installed binary path is
	// not traversable by the dedicated identity.
	self := "/proc/self/exe"
	if _, err := os.Stat(self); err != nil {
		return sandboxRunResult{}, fmt.Errorf("resolve helper executable: %w", err)
	}
	readyR, readyW, err := os.Pipe()
	if err != nil {
		return sandboxRunResult{}, err
	}
	defer readyR.Close()
	ackR, ackW, err := os.Pipe()
	if err != nil {
		_ = readyW.Close()
		return sandboxRunResult{}, err
	}
	defer ackR.Close()
	workerArgs := append([]string{
		"_remote-bash-worker", strconv.Itoa(id.UID), strconv.Itoa(id.GID), bwrapArgv[0],
	}, bwrapArgv[1:]...)
	out := &outputCapture{limit: int64(lim.MaxOutputBytes)}
	cmd := exec.Command(self, workerArgs...)
	cmd.Env = []string{}
	cmd.Stdin = nil
	cmd.Stdout = out
	cmd.Stderr = out
	cmd.ExtraFiles = []*os.File{readyW, ackR}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential: &syscall.Credential{
			Uid: uint32(id.UID), Gid: uint32(id.GID), Groups: []uint32{},
		},
		Setpgid: true,
	}
	if err := cmd.Start(); err != nil {
		_ = readyW.Close()
		_ = ackR.Close()
		_ = readyR.Close()
		_ = ackW.Close()
		return sandboxRunResult{}, fmt.Errorf("start restricted worker: %w", err)
	}
	_ = readyW.Close()
	_ = ackR.Close()
	defer ackW.Close()
	pid := cmd.Process.Pid
	killGroup := func(sig syscall.Signal) { _ = syscall.Kill(-pid, sig) }

	readyCh := make(chan string, 1)
	go func() {
		b, _ := io.ReadAll(io.LimitReader(readyR, 64))
		readyCh <- string(b)
	}()
	var readyMsg string
	select {
	case readyMsg = <-readyCh:
	case <-ctx.Done():
		killGroup(syscall.SIGKILL)
		_ = cmd.Wait()
		return sandboxRunResult{}, ctx.Err()
	case <-time.After(5 * time.Second):
		killGroup(syscall.SIGKILL)
		_ = cmd.Wait()
		return sandboxRunResult{}, fmt.Errorf("restricted worker identity handshake timed out")
	}
	if readyMsg != "OK\n" {
		killGroup(syscall.SIGKILL)
		_ = cmd.Wait()
		return sandboxRunResult{}, fmt.Errorf("%w: restricted worker identity verification failed: %s", ErrHostIdentityUnavailable, strings.TrimSpace(readyMsg))
	}
	hostUID, hostGID, err := verifyProcIdentity(pid, id.UID, id.GID)
	if err != nil {
		killGroup(syscall.SIGKILL)
		_ = cmd.Wait()
		return sandboxRunResult{}, fmt.Errorf("%w: %v", ErrHostIdentityUnavailable, err)
	}
	if _, err := ackW.Write([]byte{'G'}); err != nil {
		killGroup(syscall.SIGKILL)
		_ = cmd.Wait()
		return sandboxRunResult{}, fmt.Errorf("release restricted worker: %w", err)
	}
	_ = ackW.Close()

	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	var waitErr error
	cancelled := false
	select {
	case waitErr = <-waitCh:
	case <-ctx.Done():
		cancelled = true
		killGroup(syscall.SIGTERM)
		select {
		case waitErr = <-waitCh:
		case <-time.After(DefaultKillGrace):
			killGroup(syscall.SIGKILL)
			waitErr = <-waitCh
		}
	}
	groupClean := true
	if err := syscall.Kill(-pid, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		groupClean = false
	}

	res := sandboxRunResult{hostUID: hostUID, hostGID: hostGID}
	res.output, res.seen, res.truncated = out.snapshot()
	res.groupClean = groupClean
	res.cancelled = cancelled && !errors.Is(ctx.Err(), context.DeadlineExceeded)
	res.timedOut = cancelled && errors.Is(ctx.Err(), context.DeadlineExceeded)
	if ps := cmd.ProcessState; ps != nil {
		if ws, ok := ps.Sys().(syscall.WaitStatus); ok {
			if ws.Exited() {
				res.exitCode = ws.ExitStatus()
				res.exited = true
			} else if ws.Signaled() {
				res.exitCode = 128 + int(ws.Signal())
				res.exited = true
			}
		} else if code := ps.ExitCode(); code >= 0 {
			res.exitCode = code
			res.exited = true
		}
	}
	_ = waitErr
	return res, nil
}

func verifyProcIdentity(pid, wantUID, wantGID int) (int, int, error) {
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		return 0, 0, fmt.Errorf("read host identity of restricted worker: %w", err)
	}
	var uidSeen, gidSeen bool
	for _, line := range strings.Split(string(data), "\n") {
		if strings.HasPrefix(line, "Uid:") {
			vals, ok := parseProcIDLine(line)
			if !ok || len(vals) < 2 || vals[0] != wantUID || vals[1] != wantUID {
				return 0, 0, fmt.Errorf("host real/effective uid verification failed for restricted worker")
			}
			for _, v := range vals {
				if v != wantUID {
					return 0, 0, fmt.Errorf("host uid fields %v do not match dedicated uid %d", vals, wantUID)
				}
			}
			uidSeen = true
		}
		if strings.HasPrefix(line, "Gid:") {
			vals, ok := parseProcIDLine(line)
			if !ok || len(vals) < 2 || vals[0] != wantGID || vals[1] != wantGID {
				return 0, 0, fmt.Errorf("host real/effective gid verification failed for restricted worker")
			}
			for _, v := range vals {
				if v != wantGID {
					return 0, 0, fmt.Errorf("host gid fields %v do not match dedicated gid %d", vals, wantGID)
				}
			}
			gidSeen = true
		}
	}
	if !uidSeen || !gidSeen {
		return 0, 0, fmt.Errorf("host identity fields missing from /proc status")
	}
	return wantUID, wantGID, nil
}

func parseProcIDLine(line string) ([]int, bool) {
	_, rest, ok := strings.Cut(line, ":")
	if !ok {
		return nil, false
	}
	parts := strings.Fields(rest)
	if len(parts) == 0 {
		return nil, false
	}
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}

func peerCredentials(conn *net.UnixConn) (uint32, uint32, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, 0, err
	}
	var cred *syscall.Ucred
	var credErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return 0, 0, err
	}
	if credErr != nil {
		return 0, 0, credErr
	}
	if cred == nil {
		return 0, 0, fmt.Errorf("missing peer credentials")
	}
	return cred.Uid, cred.Gid, nil
}

func writeHelperResponse(conn *net.UnixConn, resp helperResponse) {
	resp.Version = helperProtocolVersion
	resp.Error = boundedHelperError(errors.New(resp.Error))
	raw, err := json.Marshal(resp)
	if err != nil {
		return
	}
	raw = append(raw, '\n')
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
	_, _ = conn.Write(raw)
}

func boundedHelperError(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.TrimSpace(strings.ReplaceAll(err.Error(), "\n", " "))
	if len(msg) > 400 {
		msg = msg[:400] + "..."
	}
	return msg
}
