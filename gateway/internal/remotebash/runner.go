package remotebash

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// RunRequest describes one remote bash attempt. Workspace is an
// operator-approved label, never a path; the command is bounded and passed to
// bash only inside the verified nested sandbox.
type RunRequest struct {
	Workspace string
	Command   string
}

// RunResult is the bounded, structured result of one attempt. Output is the
// bounded combined stdout+stderr returned to the caller; it is never stored in
// history.
type RunResult struct {
	Outcome             string `json:"outcome"`
	ExitCode            *int   `json:"exit_code,omitempty"`
	Reason              string `json:"reason,omitempty"`
	Workspace           string `json:"workspace,omitempty"`
	StartedAt           int64  `json:"started_at,omitempty"`
	StartedAtRFC3339    string `json:"started_at_rfc3339,omitempty"`
	CompletedAt         int64  `json:"completed_at,omitempty"`
	CompletedAtRFC3339  string `json:"completed_at_rfc3339,omitempty"`
	DurationMs          int64  `json:"duration_ms"`
	Output              string `json:"output,omitempty"`
	OutputBytes         int64  `json:"output_bytes"`
	OutputTruncated     bool   `json:"output_truncated"`
	CommandRedacted     bool   `json:"command_redacted"`
	CommandTruncated    bool   `json:"command_truncated"`
	ProcessGroupCleaned bool   `json:"process_group_cleaned"`
}

type outputCapture struct {
	mu        sync.Mutex
	limit     int64
	seen      int64
	buf       bytes.Buffer
	truncated bool
}

func (w *outputCapture) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seen += int64(len(p))
	remaining := w.limit - int64(w.buf.Len())
	if remaining < 0 {
		remaining = 0
	}
	n := len(p)
	if int64(n) > remaining {
		n = int(remaining)
		w.truncated = true
	}
	if n > 0 {
		_, _ = w.buf.Write(p[:n])
	}
	return len(p), nil
}

func (w *outputCapture) snapshot() (string, int64, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.buf.String(), w.seen, w.truncated
}

var errRemoteBashDisabled = errors.New("remote bash disabled")

func (m *Manager) refuse(workspace, sanitized string, redacted, truncated bool, reason string, cause error) (RunResult, error) {
	res := RunResult{
		Outcome: OutcomeRefused, Reason: reason, Workspace: workspace,
		CommandRedacted: redacted, CommandTruncated: truncated,
	}
	if rerr := m.recordRefusal(workspace, sanitized, redacted, truncated, reason); rerr != nil {
		if cause != nil {
			return res, fmt.Errorf("%v; audit failure while recording refusal: %w", cause, rerr)
		}
		return res, fmt.Errorf("remote bash audit failure while recording refusal: %w", rerr)
	}
	if cause != nil {
		return res, cause
	}
	return res, nil
}

// Run performs one remote bash attempt. Refusals and failures are recorded in
// the private history; no command executes unless the pre-execution audit
// record and the identity/isolation probes succeed.
func (m *Manager) Run(ctx context.Context, req RunRequest) (RunResult, error) {
	if err := CheckLocalAuthority(); err != nil {
		return RunResult{Outcome: OutcomeRefused, Reason: ReasonLocalAuthority}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}
	sanitized, redacted, cmdTruncated := SanitizeCommand(req.Command)
	workspaceLabel := req.Workspace

	state, err := m.State()
	if err != nil {
		_ = m.recordRefusal(workspaceLabel, sanitized, redacted, cmdTruncated, ReasonStateInvalid)
		return RunResult{
			Outcome: OutcomeRefused, Reason: ReasonStateInvalid, Workspace: workspaceLabel,
			CommandRedacted: redacted, CommandTruncated: cmdTruncated,
		}, fmt.Errorf("remote bash state unavailable or invalid: %w", err)
	}
	if !state.Enabled {
		res, rerr := m.refuse(workspaceLabel, sanitized, redacted, cmdTruncated, ReasonDisabled, nil)
		return res, rerr
	}

	cfg := m.Config
	if cfg == nil {
		res, rerr := m.refuse(workspaceLabel, sanitized, redacted, cmdTruncated, ReasonUnconfigured,
			fmt.Errorf("remote bash is not configured by the operator"))
		return res, rerr
	}
	if !remoteBashLabel(workspaceLabel) {
		res, rerr := m.refuse(workspaceLabel, sanitized, redacted, cmdTruncated, ReasonInvalidWorkspace,
			fmt.Errorf("workspace must be an operator-approved workspace label"))
		return res, rerr
	}
	workspacePath := ""
	for _, ws := range cfg.ApprovedWorkspaces {
		if ws.Name == workspaceLabel {
			workspacePath = ws.Path
			break
		}
	}
	if workspacePath == "" {
		res, rerr := m.refuse(workspaceLabel, sanitized, redacted, cmdTruncated, ReasonWorkspace,
			fmt.Errorf("workspace %q is not in the operator-approved remote-bash workspace list", workspaceLabel))
		return res, rerr
	}
	lim := effectiveLimits(cfg.Limits)
	if len(req.Command) == 0 || trimSpace(req.Command) == "" {
		res, rerr := m.refuse(workspaceLabel, "", false, false, ReasonEmptyCommand, fmt.Errorf("remote bash command is empty"))
		return res, rerr
	}
	if len(req.Command) > lim.MaxCommandBytes {
		res, rerr := m.refuse(workspaceLabel, sanitized, redacted, cmdTruncated, ReasonCommandTooLong,
			fmt.Errorf("remote bash command exceeds %d bytes", lim.MaxCommandBytes))
		return res, rerr
	}
	selfUID, selfGID := m.selfIDs()
	if err := verifyDedicatedIdentity(cfg.Identity, selfUID, selfGID, m.PasswdPath); err != nil {
		res, rerr := m.refuse(workspaceLabel, sanitized, redacted, cmdTruncated, ReasonIdentity, err)
		return res, rerr
	}
	if err := verifyWorkspacePath(workspacePath); err != nil {
		res, rerr := m.refuse(workspaceLabel, sanitized, redacted, cmdTruncated, ReasonWorkspace, err)
		return res, rerr
	}
	if m.runner == nil {
		res, rerr := m.refuse(workspaceLabel, sanitized, redacted, cmdTruncated, ReasonIsolation,
			fmt.Errorf("remote bash isolation runner is unavailable"))
		return res, rerr
	}
	probeCtx, probeCancel := context.WithTimeout(ctx, DefaultProbeTimeout)
	probeErr := m.runner.Probe(probeCtx, m, cfg.Identity, workspacePath, lim)
	probeCancel()
	if probeErr != nil {
		res, rerr := m.refuse(workspaceLabel, sanitized, redacted, cmdTruncated, ReasonIsolation, probeErr)
		return res, rerr
	}

	started := m.now()
	entry, err := m.beginAttempt(workspaceLabel, sanitized, redacted, cmdTruncated, started)
	if err != nil {
		// FAIL CLOSED: no audit record means no execution.
		return RunResult{
			Outcome: OutcomeRefused, Reason: ReasonAuditAvailable, Workspace: workspaceLabel,
			CommandRedacted: redacted, CommandTruncated: cmdTruncated,
		}, fmt.Errorf("remote bash audit preflight failed; command was not executed: %w", err)
	}

	argv, env, err := m.runner.Argv(m, cfg.Identity, workspacePath, req.Command, lim)
	if err != nil {
		completed := m.now()
		duration := completed.Sub(started)
		if duration < 0 {
			duration = 0
		}
		_ = m.finishAttempt(entry.ID, OutcomeFailed, nil, ReasonIsolation, completed, duration, false, 0, false)
		return RunResult{
			Outcome: OutcomeFailed, Reason: ReasonIsolation, Workspace: workspaceLabel,
			StartedAt: started.Unix(), StartedAtRFC3339: started.UTC().Format(time.RFC3339),
			CompletedAt: completed.Unix(), CompletedAtRFC3339: completed.UTC().Format(time.RFC3339),
			DurationMs: duration.Milliseconds(), CommandRedacted: redacted, CommandTruncated: cmdTruncated,
		}, err
	}
	if len(argv) == 0 {
		completed := m.now()
		duration := completed.Sub(started)
		_ = m.finishAttempt(entry.ID, OutcomeFailed, nil, ReasonStartFailed, completed, duration, false, 0, false)
		return RunResult{Outcome: OutcomeFailed, Reason: ReasonStartFailed, Workspace: workspaceLabel}, fmt.Errorf("remote bash sandbox argv is empty")
	}

	timeout := time.Duration(lim.DefaultTimeoutSeconds) * time.Second
	baseCtx, baseCancel := context.WithTimeout(ctx, timeout)
	defer baseCancel()
	runCtx, cancelCause := context.WithCancelCause(baseCtx)
	defer cancelCause(nil)

	out := &outputCapture{limit: int64(lim.MaxOutputBytes)}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	cmd.Stdin = nil
	cmd.Stdout = out
	cmd.Stderr = out
	setProcessGroup(cmd)
	waitDelay := m.WaitDelay
	if waitDelay <= 0 {
		waitDelay = DefaultCommandWait
	}
	cmd.WaitDelay = waitDelay

	if err := cmd.Start(); err != nil {
		completed := m.now()
		duration := completed.Sub(started)
		if duration < 0 {
			duration = 0
		}
		_ = m.finishAttempt(entry.ID, OutcomeFailed, nil, ReasonStartFailed, completed, duration, false, 0, false)
		return RunResult{
			Outcome: OutcomeFailed, Reason: ReasonStartFailed, Workspace: workspaceLabel,
			StartedAt: started.Unix(), StartedAtRFC3339: started.UTC().Format(time.RFC3339),
			CompletedAt: completed.Unix(), CompletedAtRFC3339: completed.UTC().Format(time.RFC3339),
			DurationMs: duration.Milliseconds(), CommandRedacted: redacted, CommandTruncated: cmdTruncated,
		}, fmt.Errorf("start remote bash sandbox: %w", err)
	}
	m.trackActive(entry.ID, true)
	defer m.trackActive(entry.ID, false)

	procDone := make(chan struct{})
	var killWG sync.WaitGroup
	killWG.Add(1)
	go func() {
		defer killWG.Done()
		<-runCtx.Done()
		_ = signalProcessGroup(cmd, syscall.SIGTERM)
		grace := DefaultKillGrace
		select {
		case <-procDone:
			return
		case <-time.After(grace):
			_ = signalProcessGroup(cmd, syscall.SIGKILL)
		}
	}()

	var disabledFlag atomic.Bool
	watcherDone := make(chan struct{})
	var watchWG sync.WaitGroup
	watchWG.Add(1)
	go func() {
		defer watchWG.Done()
		interval := m.DisablePollInterval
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
				st, err := m.State()
				if err != nil || !st.Enabled {
					disabledFlag.Store(true)
					cancelCause(errRemoteBashDisabled)
					return
				}
			}
		}
	}()

	waitErr := cmd.Wait()
	close(procDone)
	close(watcherDone)
	timeoutHit := errors.Is(baseCtx.Err(), context.DeadlineExceeded)
	baseCancel()
	cancelCause(nil)
	watchWG.Wait()
	killWG.Wait()
	groupClean := cleanupProcessGroup(cmd)

	cancelled := ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled)
	deadlineHit := timeoutHit
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			deadlineHit = true
		} else if !cancelled {
			cancelled = true
		}
	}
	disabled := disabledFlag.Load()

	exitCode := 0
	exited := false
	if ps := cmd.ProcessState; ps != nil {
		if ws, ok := ps.Sys().(syscall.WaitStatus); ok {
			if ws.Exited() {
				exitCode = ws.ExitStatus()
				exited = true
			} else if ws.Signaled() {
				exitCode = 128 + int(ws.Signal())
				exited = true
			}
		} else if code := ps.ExitCode(); code >= 0 {
			exitCode = code
			exited = true
		}
	}
	waitDelayOnly := errors.Is(waitErr, exec.ErrWaitDelay)

	outcome := OutcomeSuccess
	reason := ""
	var recordedExit *int
	switch {
	case disabled:
		outcome = OutcomeCancelled
		reason = ReasonDisabledRun
	case cancelled:
		outcome = OutcomeCancelled
		reason = ReasonCancelRequested
	case deadlineHit:
		outcome = OutcomeTimeout
		reason = ReasonTimeoutExpired
	case waitErr == nil && exited && exitCode == 0:
		outcome = OutcomeSuccess
		recordedExit = intPtr(exitCode)
	case waitDelayOnly && exited && exitCode == 0:
		outcome = OutcomeSuccess
		recordedExit = intPtr(exitCode)
	default:
		outcome = OutcomeFailed
		if exited {
			recordedExit = intPtr(exitCode)
		} else if waitErr != nil {
			reason = "wait_error"
		}
	}

	completed := m.now()
	duration := completed.Sub(started)
	if duration < 0 {
		duration = 0
	}
	output, seen, truncated := out.snapshot()
	res := RunResult{
		Outcome: outcome, ExitCode: recordedExit, Reason: reason, Workspace: workspaceLabel,
		StartedAt: started.Unix(), StartedAtRFC3339: started.UTC().Format(time.RFC3339),
		CompletedAt: completed.Unix(), CompletedAtRFC3339: completed.UTC().Format(time.RFC3339),
		DurationMs: duration.Milliseconds(),
		Output:     strings.ToValidUTF8(output, "\uFFFD"), OutputBytes: seen, OutputTruncated: truncated,
		CommandRedacted: redacted, CommandTruncated: cmdTruncated,
		ProcessGroupCleaned: groupClean,
	}
	if err := m.finishAttempt(entry.ID, outcome, recordedExit, reason, completed, duration, groupClean, seen, truncated); err != nil {
		return res, fmt.Errorf("remote bash audit write failed after execution: %w", err)
	}
	return res, nil
}

func (m *Manager) trackActive(id string, add bool) {
	m.activeMu.Lock()
	defer m.activeMu.Unlock()
	if m.active == nil {
		m.active = map[string]bool{}
	}
	if add {
		m.active[id] = true
	} else {
		delete(m.active, id)
	}
}

func verifyWorkspacePath(path string) error {
	if path == "" || !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return fmt.Errorf("workspace path is not an absolute clean path")
	}
	st, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("workspace unavailable: %w", err)
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return fmt.Errorf("workspace must be a real non-symlink directory")
	}
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return fmt.Errorf("workspace must not traverse symlinks")
	}
	return nil
}

func remoteBashLabel(s string) bool {
	if len(s) < 1 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 0 {
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')) {
				return false
			}
			continue
		}
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func trimSpace(s string) string {
	return strings.TrimSpace(s)
}

func intPtr(v int) *int { return &v }

func setProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

func signalProcessGroup(cmd *exec.Cmd, sig syscall.Signal) error {
	if cmd == nil || cmd.Process == nil {
		return nil
	}
	err := syscall.Kill(-cmd.Process.Pid, sig)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

func cleanupProcessGroup(cmd *exec.Cmd) bool {
	if cmd == nil || cmd.Process == nil {
		return true
	}
	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	return err == nil || errors.Is(err, syscall.ESRCH)
}

var _ io.Writer = (*outputCapture)(nil)
