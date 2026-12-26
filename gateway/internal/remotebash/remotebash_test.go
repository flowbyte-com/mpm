package remotebash

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/flowbyte-com/mpm-gateway/internal/config"
)

func testPasswd(t *testing.T, name string, uid, gid int, shell string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "passwd")
	line := name + ":x:" + itoa(uid) + ":" + itoa(gid) + "::/nonexistent:" + shell + "\n"
	if err := os.WriteFile(p, []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
	return p
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

type fakeRunner struct {
	probeErr   error
	executeErr error
	calls      int
}

func (f *fakeRunner) Probe(ctx context.Context, m *Manager, id config.RemoteBashIdentity, workspaceLabel, workspacePath string, lim config.RemoteBashLimits) (ProbeInfo, error) {
	f.calls++
	return ProbeInfo{Mode: ModeSandbox, ModeValid: true, ModeKnown: true}, f.probeErr
}

func (f *fakeRunner) Execute(ctx context.Context, m *Manager, id config.RemoteBashIdentity, workspaceLabel, workspacePath, command string, lim config.RemoteBashLimits, out *outputCapture) (sandboxExecResult, error) {
	if f.executeErr != nil {
		return sandboxExecResult{}, f.executeErr
	}
	cmd := exec.Command("/usr/bin/bash", "-c", command)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + workspacePath, "TMPDIR=/tmp",
	}
	cmd.Stdin = nil
	cmd.Stdout = out
	cmd.Stderr = out
	setProcessGroup(cmd)
	cmd.WaitDelay = 50 * time.Millisecond
	if err := cmd.Start(); err != nil {
		return sandboxExecResult{}, err
	}
	waitCh := make(chan error, 1)
	go func() { waitCh <- cmd.Wait() }()
	var waitErr error
	cancelled := false
	select {
	case waitErr = <-waitCh:
	case <-ctx.Done():
		cancelled = true
		_ = signalProcessGroup(cmd, syscall.SIGTERM)
		select {
		case waitErr = <-waitCh:
		case <-time.After(DefaultKillGrace):
			_ = signalProcessGroup(cmd, syscall.SIGKILL)
			waitErr = <-waitCh
		}
	}
	clean := cleanupProcessGroup(cmd)
	res := sandboxExecResult{
		Cancelled:           cancelled && !errors.Is(ctx.Err(), context.DeadlineExceeded),
		TimedOut:            cancelled && errors.Is(ctx.Err(), context.DeadlineExceeded),
		ProcessGroupCleaned: clean,
	}
	if ps := cmd.ProcessState; ps != nil {
		if ws, ok := ps.Sys().(syscall.WaitStatus); ok {
			if ws.Exited() {
				res.ExitCode = ws.ExitStatus()
				res.Exited = true
			} else if ws.Signaled() {
				res.ExitCode = 128 + int(ws.Signal())
				res.Exited = true
			}
		} else if code := ps.ExitCode(); code >= 0 {
			res.ExitCode = code
			res.Exited = true
		}
	}
	_ = waitErr
	return res, nil
}

func newTestManager(t *testing.T) (*Manager, string) {
	t.Helper()
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	if err := os.MkdirAll(workspace, 0700); err != nil {
		t.Fatal(err)
	}
	rb := &config.RemoteBash{
		Identity:           config.RemoteBashIdentity{Name: "mpm-remote-bash", UID: 4242, GID: 4242},
		ApprovedWorkspaces: []config.RemoteBashWorkspace{{Name: "proj", Path: workspace}},
		Limits: config.RemoteBashLimits{
			DefaultTimeoutSeconds: 2, MaxTimeoutSeconds: 5,
			MaxOutputBytes: 4096, MaxCommandBytes: 2048,
			MaxMemoryBytes: 256 << 20, MaxFileBytes: 16 << 20, MaxOpenFiles: 128,
		},
	}
	m := New(root, rb)
	m.PasswdPath = testPasswd(t, "mpm-remote-bash", 4242, 4242, "/usr/sbin/nologin")
	m.selfUID = 1000
	m.selfGID = 1000
	m.runner = &fakeRunner{}
	m.DisablePollInterval = 10 * time.Millisecond
	m.WaitDelay = 50 * time.Millisecond
	return m, workspace
}

func TestDefaultOffAndOnOffRestart(t *testing.T) {
	m, _ := newTestManager(t)
	st, err := m.State()
	if err != nil || st.Enabled {
		t.Fatalf("default state must be disabled: %+v %v", st, err)
	}
	status, err := m.Status()
	if err != nil {
		t.Fatal(err)
	}
	if status.Enabled || status.DefaultEnabled {
		t.Fatalf("default status must report disabled: %+v", status)
	}
	if _, err := os.Stat(filepath.Join(m.Root, "remote-bash")); !os.IsNotExist(err) {
		t.Fatalf("read-only status created state directory: %v", err)
	}
	res, err := m.Run(context.Background(), RunRequest{Workspace: "proj", Command: "touch " + filepath.Join(m.Root, "ran")})
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != OutcomeRefused || res.Reason != ReasonDisabled {
		t.Fatalf("default run outcome = %+v", res)
	}
	if _, err := os.Stat(filepath.Join(m.Root, "ran")); !os.IsNotExist(err) {
		t.Fatal("disabled run executed a command")
	}
	if _, err := m.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	restarted := New(m.Root, m.Config)
	restarted.PasswdPath = m.PasswdPath
	restarted.selfUID, restarted.selfGID = 1000, 1000
	restarted.runner = m.runner
	restarted.DisablePollInterval = 10 * time.Millisecond
	on, err := restarted.State()
	if err != nil || !on.Enabled {
		t.Fatalf("explicit enable did not survive restart: %+v %v", on, err)
	}
	if _, err := restarted.SetEnabled(false); err != nil {
		t.Fatal(err)
	}
	off, err := restarted.State()
	if err != nil || off.Enabled {
		t.Fatalf("disable did not persist: %+v %v", off, err)
	}
}

func TestSuccessOutputBoundsAndNoOutputInHistory(t *testing.T) {
	m, _ := newTestManager(t)
	if _, err := m.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	res, err := m.Run(context.Background(), RunRequest{Workspace: "proj", Command: "printf 'out-%s\\n' ok; printf 'err-%s\\n' ok >&2"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != OutcomeSuccess || res.ExitCode == nil || *res.ExitCode != 0 {
		t.Fatalf("unexpected result: %+v", res)
	}
	if !strings.Contains(res.Output, "out-ok") || !strings.Contains(res.Output, "err-ok") {
		t.Fatalf("bounded output missing: %q", res.Output)
	}
	raw, err := os.ReadFile(m.historyPath())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "out-ok") || strings.Contains(string(raw), "err-ok") {
		t.Fatalf("stdout/stderr persisted in history: %s", raw)
	}
	entries, total, err := m.History(10)
	if err != nil || total != 1 || len(entries) != 1 {
		t.Fatalf("history = %v total=%d err=%v", entries, total, err)
	}
	if entries[0].Outcome != OutcomeSuccess || entries[0].OutputBytes == 0 {
		t.Fatalf("history entry missing metadata: %+v", entries[0])
	}

	// Output bound truncates without failing execution.
	m.Config.Limits.MaxOutputBytes = 5
	res, err = m.Run(context.Background(), RunRequest{Workspace: "proj", Command: "printf 1234567890"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Output != "12345" || !res.OutputTruncated || res.OutputBytes != 10 {
		t.Fatalf("output bound not enforced: %+v", res)
	}
}

func TestRedactionBeforePersistence(t *testing.T) {
	m, _ := newTestManager(t)
	if _, err := m.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	secret := "sk-supersecretvalue1234567890"
	res, err := m.Run(context.Background(), RunRequest{Workspace: "proj", Command: "echo " + secret})
	if err != nil {
		t.Fatal(err)
	}
	if !res.CommandRedacted {
		t.Fatal("secret command not marked redacted")
	}
	raw, err := os.ReadFile(m.historyPath())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), secret) {
		t.Fatalf("secret persisted in history: %s", raw)
	}
	if !strings.Contains(string(raw), "[REDACTED]") && !strings.Contains(string(raw), "REDACTED") {
		t.Fatalf("history missing redaction marker: %s", raw)
	}
	entries, _, err := m.History(10)
	if err != nil || len(entries) != 1 || entries[0].CommandRedacted != true {
		t.Fatalf("history readback not redacted: %+v %v", entries, err)
	}
}

func TestRefusalRecordsAndFailClosedPrerequisites(t *testing.T) {
	m, workspace := newTestManager(t)
	if _, err := m.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(workspace, "should-not-exist")

	// Unapproved workspace label.
	res, err := m.Run(context.Background(), RunRequest{Workspace: "other", Command: "touch " + marker})
	if err == nil || res.Reason != ReasonWorkspace {
		t.Fatalf("unapproved workspace not refused: %+v %v", res, err)
	}
	// Invalid label/path-like label.
	res, err = m.Run(context.Background(), RunRequest{Workspace: "../etc", Command: "touch " + marker})
	if err == nil || res.Reason != ReasonInvalidWorkspace {
		t.Fatalf("invalid label not refused: %+v %v", res, err)
	}
	// Identity equal to host user fails closed.
	saved := m.Config.Identity
	m.Config.Identity = config.RemoteBashIdentity{Name: "mpm-remote-bash", UID: 1000, GID: 1000}
	res, err = m.Run(context.Background(), RunRequest{Workspace: "proj", Command: "touch " + marker})
	if err == nil || res.Reason != ReasonIdentity {
		t.Fatalf("host identity not refused: %+v %v", res, err)
	}
	m.Config.Identity = saved
	// Missing account.
	m.PasswdPath = testPasswd(t, "someone-else", 4242, 4242, "/usr/sbin/nologin")
	res, err = m.Run(context.Background(), RunRequest{Workspace: "proj", Command: "touch " + marker})
	if err == nil || res.Reason != ReasonIdentity {
		t.Fatalf("missing account not refused: %+v %v", res, err)
	}
	// Login shell account.
	m.PasswdPath = testPasswd(t, "mpm-remote-bash", 4242, 4242, "/bin/bash")
	res, err = m.Run(context.Background(), RunRequest{Workspace: "proj", Command: "touch " + marker})
	if err == nil || res.Reason != ReasonIdentity {
		t.Fatalf("login shell not refused: %+v %v", res, err)
	}
	// Restore identity, fail isolation probe.
	m.PasswdPath = testPasswd(t, "mpm-remote-bash", 4242, 4242, "/usr/sbin/nologin")
	fr := &fakeRunner{probeErr: os.ErrPermission}
	m.runner = fr
	res, err = m.Run(context.Background(), RunRequest{Workspace: "proj", Command: "touch " + marker})
	if err == nil || res.Reason != ReasonIsolation {
		t.Fatalf("probe failure not refused: %+v %v", res, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("refused attempt executed a command")
	}
	// Refusals are recorded in history.
	entries, total, err := m.History(50)
	if err != nil {
		t.Fatal(err)
	}
	if total < 5 || len(entries) == 0 {
		t.Fatalf("refusals not recorded: total=%d entries=%d", total, len(entries))
	}
	foundRefused := false
	for _, e := range entries {
		if e.Outcome == OutcomeRefused && e.Reason != "" {
			foundRefused = true
		}
	}
	if !foundRefused {
		t.Fatal("no refused history entry")
	}
}

func TestTimeoutCancellationAndDisableKillDescendants(t *testing.T) {
	m, workspace := newTestManager(t)
	if _, err := m.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	m.Config.Limits.DefaultTimeoutSeconds = 1
	m.Config.Limits.MaxTimeoutSeconds = 1
	res, err := m.Run(context.Background(), RunRequest{Workspace: "proj", Command: "sleep 10"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != OutcomeTimeout || res.Reason != ReasonTimeoutExpired {
		t.Fatalf("timeout outcome = %+v", res)
	}
	if res.DurationMs > 3000 {
		t.Fatalf("timeout not bounded: %dms", res.DurationMs)
	}

	// Cancellation by caller context.
	m.Config.Limits.DefaultTimeoutSeconds = 30
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	res, err = m.Run(ctx, RunRequest{Workspace: "proj", Command: "sleep 10"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Outcome != OutcomeCancelled || res.Reason != ReasonCancelRequested {
		t.Fatalf("cancel outcome = %+v", res)
	}

	// Operator disable terminates the running command and its descendants.
	pidFile := filepath.Join(workspace, "child.pid")
	done := make(chan struct{})
	var disableRes RunResult
	var disableErr error
	go func() {
		disableRes, disableErr = m.Run(context.Background(), RunRequest{
			Workspace: "proj",
			Command:   "sleep 30 & echo $! > " + pidFile + "; wait",
		})
		close(done)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(pidFile); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background child did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := m.SetEnabled(false); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(4 * time.Second):
		t.Fatal("disable did not terminate running command")
	}
	if disableErr != nil {
		t.Fatal(disableErr)
	}
	if disableRes.Outcome != OutcomeCancelled || disableRes.Reason != ReasonDisabledRun {
		t.Fatalf("disable outcome = %+v", disableRes)
	}
	raw, _ := os.ReadFile(pidFile)
	pid := strings.TrimSpace(string(raw))
	if pid == "" {
		t.Fatal("child pid not recorded")
	}
	deadline = time.Now().Add(2 * time.Second)
	for {
		var n int
		for _, c := range pid {
			n = n*10 + int(c-'0')
		}
		if err := syscall.Kill(n, 0); err == syscall.ESRCH {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("descendant pid %s survived disable", pid)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestHistoryRetainsLatestThousand(t *testing.T) {
	m, _ := newTestManager(t)
	// Seed just below the cap, then add two attempts so trimming is exercised
	// without 1000 full rewrites.
	entries := make([]Attempt, 0, MaxHistoryEntries-1)
	for i := 0; i < MaxHistoryEntries-1; i++ {
		entries = append(entries, Attempt{
			ID: "seed-" + itoa(i), StartedAt: int64(i), StartedAtRFC3339: "2026-01-01T00:00:00Z",
			Outcome: OutcomeRefused, Reason: ReasonDisabled, Command: "true",
		})
	}
	if err := m.withHistoryLock(func() error { return m.writeHistoryLocked(entries) }); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if err := m.recordRefusal(ModeSandbox, "proj", "echo "+itoa(i), false, false, ReasonDisabled); err != nil {
			t.Fatal(err)
		}
	}
	_, total, err := m.History(1)
	if err != nil {
		t.Fatal(err)
	}
	if total != MaxHistoryEntries {
		t.Fatalf("history total = %d, want %d", total, MaxHistoryEntries)
	}
	all, err := m.readHistory()
	if err != nil {
		t.Fatal(err)
	}
	if all[0].ID == "seed-0" {
		t.Fatal("oldest entry was not trimmed")
	}
	if !strings.HasPrefix(all[len(all)-1].Command, "echo ") {
		t.Fatalf("newest entry missing: %+v", all[len(all)-1])
	}
}

func TestInsecureStateAndHistoryFailClosed(t *testing.T) {
	m, _ := newTestManager(t)
	if _, err := m.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(m.statePath(), 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := m.State(); err == nil {
		t.Fatal("insecure state accepted")
	}
	res, err := m.Run(context.Background(), RunRequest{Workspace: "proj", Command: "true"})
	if err == nil || res.Outcome != OutcomeRefused {
		t.Fatalf("insecure state did not fail closed: %+v %v", res, err)
	}
	if err := os.Remove(m.statePath()); err != nil {
		t.Fatal(err)
	}
	if _, err := m.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(m.historyPath(), []byte("{not-json"), 0600); err != nil {
		t.Fatal(err)
	}
	res, err = m.Run(context.Background(), RunRequest{Workspace: "proj", Command: "true"})
	if err == nil || res.Outcome != OutcomeRefused || res.Reason != ReasonAuditAvailable {
		t.Fatalf("corrupt history did not fail closed: %+v %v", res, err)
	}
}

func TestSandboxArgvContainsIsolationControls(t *testing.T) {
	m, workspace := newTestManager(t)
	lim := effectiveLimits(m.Config.Limits)
	argv, err := buildBwrapArgv("/usr/bin/bwrap", "/usr/bin/bash", m.Config.Identity, workspace, lim, []string{"/usr/bin/bash", "-c", "echo hi"})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(argv, "\x00")
	for _, want := range []string{
		"--unshare-all", "--die-with-parent", "--clearenv", "--new-session",
		"--uid", "4242", "--gid", "4242", "--bind", workspace, "/workspace",
		"/usr/bin/bash", "echo hi",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("sandbox argv missing %q: %v", want, argv)
		}
	}
	for _, forbidden := range []string{"/home", "MPM_GATEWAY", "OPENAI", "NETWORK"} {
		if strings.Contains(joined, forbidden) {
			t.Errorf("sandbox argv exposes forbidden %q: %v", forbidden, argv)
		}
	}
	// Identity/output checks are real for the config helper too.
	if got := effectiveLimits(config.RemoteBashLimits{}); got.DefaultTimeoutSeconds != config.RemoteBashDefaultTimeoutSeconds || got.MaxOutputBytes != config.RemoteBashDefaultMaxOutputBytes {
		t.Fatalf("defaults not applied: %+v", got)
	}
}

// TestHostIdentityHelperRequiredFailClosed verifies that missing or
// unverifiable privileged host-identity separation refuses status/doctor
// prerequisites and Run, rather than falling back to namespace-only checks.
func TestHostIdentityHelperRequiredFailClosed(t *testing.T) {
	m, workspace := newTestManager(t)
	m.runner = helperRunner{}
	helperDir := filepath.Join(t.TempDir(), "helper")
	if err := os.Mkdir(helperDir, 0700); err != nil {
		t.Fatal(err)
	}
	m.Config.WorkerHelper = helperDir
	blockers := m.PrerequisiteBlockers()
	if len(blockers) == 0 {
		t.Fatalf("status reported valid prerequisites without helper socket: %+v", blockers)
	}
	found := false
	for _, b := range blockers {
		if strings.Contains(b, "identity:") && strings.Contains(b, "worker helper socket") {
			found = true
		}
	}
	if !found {
		t.Fatalf("status blockers missing host identity helper failure: %v", blockers)
	}
	marker := filepath.Join(workspace, "must-not-exist")
	res, err := m.Run(context.Background(), RunRequest{Workspace: "proj", Command: "touch " + marker})
	if err == nil || res.Outcome != OutcomeRefused || res.Reason != ReasonIdentity {
		t.Fatalf("run without host identity helper = %+v %v", res, err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("run executed despite missing host identity helper")
	}
}

// TestHostIdentityHelperRejectsMismatchedHostEvidence verifies the helper
// client refuses a response whose host-observed UID/GID or file ownership
// does not match the configured dedicated identity.
func TestHostIdentityHelperRejectsMismatchedHostEvidence(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "helper")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("unix", filepath.Join(dir, helperSocketName))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				br := bufio.NewReader(c)
				if _, err := br.ReadBytes('\n'); err != nil {
					return
				}
				_ = json.NewEncoder(c).Encode(helperResponse{
					Version: helperProtocolVersion, OK: true, Kind: "probe", Enabled: true, ProbeVerified: true,
					HostUID: 4242, HostGID: 4242, FileUID: 1000, FileGID: 4242, Mode: ModeSandbox, ModeValid: true,
				})
			}(c)
		}
	}()
	m, _ := newTestManager(t)
	m.runner = helperRunner{}
	m.Config.WorkerHelper = dir
	lim := effectiveLimits(m.Config.Limits)
	_, err = m.runner.Probe(context.Background(), m, m.Config.Identity, "proj", "/workspace", lim)
	if !errors.Is(err, ErrHostIdentityUnavailable) {
		t.Fatalf("mismatched helper ownership not refused: %v", err)
	}
}
