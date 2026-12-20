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
// command as root or as that gateway identity.
type HostHelperOptions struct {
	ConfigPath string
	AllowedUID int
	AllowedGID int
}

var errHelperClientClosed = errors.New("helper client closed connection")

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
	cfg, err := config.Load(opts.ConfigPath)
	if err != nil {
		return fmt.Errorf("remote-bash helper config: %w", err)
	}
	if cfg.RemoteBash == nil {
		return fmt.Errorf("remote-bash helper requires a configured remote_bash policy")
	}
	dir, err := validateHelperDir(cfg.RemoteBash.WorkerHelper)
	if err != nil {
		return fmt.Errorf("remote-bash helper: %w", err)
	}
	if err := verifyDedicatedIdentity(cfg.RemoteBash.Identity, opts.AllowedUID, opts.AllowedGID, "/etc/passwd"); err != nil {
		return fmt.Errorf("remote-bash helper identity: %w", err)
	}
	sock := filepath.Join(dir, helperSocketName)
	if st, err := os.Lstat(sock); err == nil {
		if st.Mode()&os.ModeSocket == 0 || st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("remote-bash helper socket path exists and is not a socket: %s", sock)
		}
		if owner, ok := fileOwner(st); !ok || owner != 0 {
			return fmt.Errorf("remote-bash helper stale socket is not root-owned: %s", sock)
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
	if ctx.Err() != nil {
		return nil
	}
	return nil
}

func handleHelperConn(ctx context.Context, conn *net.UnixConn, opts HostHelperOptions) {
	uid, gid, err := peerCredentials(conn)
	if err != nil || uid != uint32(opts.AllowedUID) || gid != uint32(opts.AllowedGID) {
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
	cfg, err := config.Load(opts.ConfigPath)
	if err != nil {
		base.ErrorKind, base.Error = "config", boundedHelperError(err)
		return base
	}
	rb := cfg.RemoteBash
	if rb == nil {
		base.ErrorKind, base.Error = "config", "remote_bash is not configured"
		return base
	}
	if err := verifyDedicatedIdentity(rb.Identity, opts.AllowedUID, opts.AllowedGID, "/etc/passwd"); err != nil {
		base.ErrorKind, base.Error = "identity", boundedHelperError(err)
		return base
	}
	if _, err := validateHelperDir(rb.WorkerHelper); err != nil {
		base.ErrorKind, base.Error = "config", boundedHelperError(err)
		return base
	}
	if !remoteBashLabel(req.Workspace) {
		base.ErrorKind, base.Error = "workspace", "invalid workspace label"
		return base
	}
	workspacePath := ""
	for _, ws := range rb.ApprovedWorkspaces {
		if ws.Name == req.Workspace {
			workspacePath = ws.Path
			break
		}
	}
	if workspacePath == "" {
		base.ErrorKind, base.Error = "workspace", "workspace is not operator-approved"
		return base
	}
	if err := verifyWorkspacePath(workspacePath); err != nil {
		base.ErrorKind, base.Error = "workspace", boundedHelperError(err)
		return base
	}
	lim := effectiveLimits(rb.Limits)
	switch req.Operation {
	case "probe":
		return runHelperProbe(ctx, rb, workspacePath, lim)
	case "run":
		if len(req.Command) == 0 || strings.TrimSpace(req.Command) == "" {
			base.ErrorKind, base.Error = "command", "empty command"
			return base
		}
		if len(req.Command) > lim.MaxCommandBytes {
			base.ErrorKind, base.Error = "command", "command too long"
			return base
		}
		if strings.ContainsRune(req.Command, '\x00') {
			base.ErrorKind, base.Error = "command", "command contains NUL"
			return base
		}
		return runHelperCommand(ctx, rb, workspacePath, req.Command, lim)
	default:
		base.ErrorKind, base.Error = "protocol", "unknown operation"
		return base
	}
}

func runHelperProbe(ctx context.Context, rb *config.RemoteBash, workspacePath string, lim config.RemoteBashLimits) helperResponse {
	base := helperResponse{Version: helperProtocolVersion, Kind: "probe"}
	name := ".mpm-remote-bash-probe-" + randomHex(16)
	hostProbePath := filepath.Join(workspacePath, name)
	defer func() { _ = os.Remove(hostProbePath) }()
	script := fmt.Sprintf("umask 077; set -C; : > /workspace/%s; /usr/bin/id -u; /usr/bin/id -g", name)
	bashPath := defaultBashPath
	argv, err := buildBwrapArgv(defaultBwrapPath, bashPath, rb.Identity, workspacePath, lim, []string{bashPath, "--noprofile", "--norc", "-c", script})
	if err != nil {
		base.ErrorKind, base.Error = "isolation", boundedHelperError(err)
		return base
	}
	res, err := executeSandboxed(ctx, rb.Identity, argv, lim)
	if err != nil {
		if errors.Is(err, ErrHostIdentityUnavailable) {
			base.ErrorKind, base.Error = "identity", boundedHelperError(err)
		} else {
			base.ErrorKind, base.Error = "isolation", boundedHelperError(err)
		}
		return base
	}
	if res.cancelled || res.timedOut || !res.exited || res.exitCode != 0 {
		base.ErrorKind, base.Error = "isolation", "nested sandbox probe failed"
		return base
	}
	fields := strings.Fields(res.output)
	if len(fields) < 2 || fields[0] != strconv.Itoa(rb.Identity.UID) || fields[1] != strconv.Itoa(rb.Identity.GID) {
		base.ErrorKind, base.Error = "identity", "nested sandbox identity mismatch"
		return base
	}
	info, err := os.Lstat(hostProbePath)
	if err != nil {
		base.ErrorKind, base.Error = "identity", "host probe ownership file unavailable"
		return base
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		base.ErrorKind, base.Error = "identity", "host probe ownership file is not a regular file"
		return base
	}
	fileUID, fileGID, ok := fileOwnerGID(info)
	if !ok || fileUID != rb.Identity.UID || fileGID != rb.Identity.GID {
		base.ErrorKind, base.Error = "identity", fmt.Sprintf("host probe file owner %d:%d does not match dedicated identity %d:%d", fileUID, fileGID, rb.Identity.UID, rb.Identity.GID)
		return base
	}
	base.OK = true
	base.HostUID = res.hostUID
	base.HostGID = res.hostGID
	base.FileUID = fileUID
	base.FileGID = fileGID
	return base
}

func runHelperCommand(ctx context.Context, rb *config.RemoteBash, workspacePath, command string, lim config.RemoteBashLimits) helperResponse {
	base := helperResponse{Version: helperProtocolVersion, Kind: "run"}
	argv, err := buildBwrapArgv(defaultBwrapPath, defaultBashPath, rb.Identity, workspacePath, lim, commandArgv(defaultBashPath, lim, command))
	if err != nil {
		base.ErrorKind, base.Error = "isolation", boundedHelperError(err)
		return base
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(lim.DefaultTimeoutSeconds)*time.Second)
	defer cancel()
	res, err := executeSandboxed(runCtx, rb.Identity, argv, lim)
	if err != nil {
		if errors.Is(err, ErrHostIdentityUnavailable) {
			base.ErrorKind, base.Error = "identity", boundedHelperError(err)
		} else {
			base.ErrorKind, base.Error = "isolation", boundedHelperError(err)
		}
		return base
	}
	base.OK = true
	base.HostUID = res.hostUID
	base.HostGID = res.hostGID
	base.Exited = res.exited
	base.ExitCode = res.exitCode
	base.Output = res.output
	base.OutputBytes = res.seen
	base.OutputTruncated = res.truncated
	base.Cancelled = res.cancelled
	base.TimedOut = res.timedOut
	base.ProcessGroupCleaned = res.groupClean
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
