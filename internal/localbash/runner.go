package localbash

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// RunRequest describes one local bash attempt.
type RunRequest struct {
	Command        string
	Timeout        time.Duration
	MaxOutputBytes int
	Dir            string
	Stdin          io.Reader
	Stdout         io.Writer
	Stderr         io.Writer
}

// RunResult is the bounded, structured result of one attempt. It never carries
// child stdout/stderr text.
type RunResult struct {
	Outcome             string `json:"outcome"`
	ExitCode            *int   `json:"exit_code,omitempty"`
	Reason              string `json:"reason,omitempty"`
	StartedAt           int64  `json:"started_at,omitempty"`
	StartedAtRFC3339    string `json:"started_at_rfc3339,omitempty"`
	CompletedAt         int64  `json:"completed_at,omitempty"`
	CompletedAtRFC3339  string `json:"completed_at_rfc3339,omitempty"`
	DurationMs          int64  `json:"duration_ms"`
	OutputBytes         int64  `json:"output_bytes"`
	OutputTruncated     bool   `json:"output_truncated"`
	CommandRedacted     bool   `json:"command_redacted"`
	CommandTruncated    bool   `json:"command_truncated"`
	ProcessGroupCleaned bool   `json:"process_group_cleaned"`
}

type outputBudget struct {
	mu        sync.Mutex
	limit     int64
	seen      int64
	written   int64
	truncated bool
}

type boundedOutputWriter struct {
	dst    io.Writer
	budget *outputBudget
}

func (w *boundedOutputWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	w.budget.mu.Lock()
	w.budget.seen += int64(len(p))
	remaining := w.budget.limit - w.budget.written
	if remaining < 0 {
		remaining = 0
	}
	n := len(p)
	if int64(n) > remaining {
		n = int(remaining)
		w.budget.truncated = true
	}
	if n > 0 {
		w.budget.written += int64(n)
	}
	w.budget.mu.Unlock()
	if n > 0 && w.dst != nil {
		// A broken terminal destination must not stop draining the child
		// pipe or feed back into its exit status.
		_, _ = w.dst.Write(p[:n])
	}
	return len(p), nil
}

// recordRefusal persists one complete refused attempt without executing.
func (m *Manager) recordRefusal(sanitized string, redacted, truncated bool, reason string) error {
	now := m.now()
	return m.recordAttempt(Attempt{
		ID:                 fmt.Sprintf("bash-%d-%s", now.UnixNano(), randomHex(8)),
		StartedAt:          now.Unix(),
		StartedAtRFC3339:   now.UTC().Format(time.RFC3339),
		CompletedAt:        now.Unix(),
		CompletedAtRFC3339: now.UTC().Format(time.RFC3339),
		Outcome:            OutcomeRefused,
		Reason:             reason,
		Command:            sanitized,
		CommandRedacted:    redacted,
		CommandTruncated:   truncated,
	})
}

// Run performs one local bash attempt. Operational outcomes (success, child
// failure, timeout, cancellation, disabled refusal) are returned with a nil
// error; policy/audit/start failures also return an error for the CLI to
// report. If the audit record cannot be written before execution the command
// is never started.
func (m *Manager) Run(ctx context.Context, req RunRequest) (RunResult, error) {
	if err := CheckLocalAuthority(); err != nil {
		return RunResult{Outcome: OutcomeRefused, Reason: ReasonLocalAuthority}, err
	}
	if ctx == nil {
		ctx = context.Background()
	}

	sanitized, redacted, cmdTruncated := SanitizeCommand(req.Command)

	state, err := m.State()
	if err != nil {
		// Fail closed. Best-effort refusal record; if the history cannot be
		// written the original state error still governs.
		_ = m.recordRefusal(sanitized, redacted, cmdTruncated, ReasonStateInvalid)
		return RunResult{
			Outcome: OutcomeRefused, Reason: ReasonStateInvalid,
			CommandRedacted: redacted, CommandTruncated: cmdTruncated,
		}, fmt.Errorf("bash state unavailable or invalid: %w", err)
	}

	if !state.Enabled {
		if err := m.recordRefusal(sanitized, redacted, cmdTruncated, ReasonDisabled); err != nil {
			return RunResult{
				Outcome: OutcomeRefused, Reason: ReasonDisabled,
				CommandRedacted: redacted, CommandTruncated: cmdTruncated,
			}, fmt.Errorf("bash audit failure while recording refusal: %w", err)
		}
		return RunResult{
			Outcome: OutcomeRefused, Reason: ReasonDisabled,
			CommandRedacted: redacted, CommandTruncated: cmdTruncated,
		}, nil
	}

	if commandIsEmpty(req.Command) {
		if err := m.recordRefusal("", false, false, ReasonEmptyCommand); err != nil {
			return RunResult{Outcome: OutcomeRefused, Reason: ReasonEmptyCommand}, fmt.Errorf("bash audit failure while recording refusal: %w", err)
		}
		return RunResult{Outcome: OutcomeRefused, Reason: ReasonEmptyCommand}, fmt.Errorf("bash command is empty")
	}

	timeout, err := normalizeTimeout(req.Timeout)
	if err != nil {
		if rerr := m.recordRefusal(sanitized, redacted, cmdTruncated, ReasonInvalidTimeout); rerr != nil {
			err = fmt.Errorf("%w; audit failure while recording refusal: %v", err, rerr)
		}
		return RunResult{Outcome: OutcomeRefused, Reason: ReasonInvalidTimeout, CommandRedacted: redacted, CommandTruncated: cmdTruncated}, err
	}
	maxOutput, err := normalizeMaxOutput(req.MaxOutputBytes)
	if err != nil {
		if rerr := m.recordRefusal(sanitized, redacted, cmdTruncated, ReasonInvalidOutput); rerr != nil {
			err = fmt.Errorf("%w; audit failure while recording refusal: %v", err, rerr)
		}
		return RunResult{Outcome: OutcomeRefused, Reason: ReasonInvalidOutput, CommandRedacted: redacted, CommandTruncated: cmdTruncated}, err
	}

	started := m.now()
	entry, err := m.beginAttempt(sanitized, redacted, cmdTruncated, started)
	if err != nil {
		// FAIL CLOSED: no audit record means no execution.
		return RunResult{
			Outcome: OutcomeRefused, Reason: ReasonAuditAvailable,
			CommandRedacted: redacted, CommandTruncated: cmdTruncated,
		}, fmt.Errorf("bash audit preflight failed; command was not executed: %w", err)
	}

	bashPath, err := m.resolveBash()
	if err != nil {
		completed := m.now()
		duration := completed.Sub(started)
		if duration < 0 {
			duration = 0
		}
		res := RunResult{
			Outcome: OutcomeFailed, Reason: ReasonShellUnavail,
			StartedAt: started.Unix(), StartedAtRFC3339: started.UTC().Format(time.RFC3339),
			CompletedAt: completed.Unix(), CompletedAtRFC3339: completed.UTC().Format(time.RFC3339),
			DurationMs:      duration.Milliseconds(),
			CommandRedacted: redacted, CommandTruncated: cmdTruncated,
		}
		if ferr := m.finishAttempt(entry.ID, OutcomeFailed, nil, ReasonShellUnavail, completed, duration, false); ferr != nil {
			return res, fmt.Errorf("bash shell unavailable (%v); audit write also failed: %w", err, ferr)
		}
		return res, err
	}

	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(runCtx, bashPath, "-c", req.Command)
	setProcessGroup(cmd)
	cmd.Cancel = func() error {
		return signalProcessGroup(cmd, syscall.SIGTERM)
	}
	waitDelay := m.WaitDelay
	if waitDelay <= 0 {
		waitDelay = 250 * time.Millisecond
	}
	cmd.WaitDelay = waitDelay
	cmd.Dir = req.Dir
	cmd.Env = os.Environ()
	cmd.Stdin = req.Stdin

	budget := &outputBudget{limit: int64(maxOutput)}
	var stdoutDst, stderrDst io.Writer
	if m.StreamOutput {
		stdoutDst, stderrDst = req.Stdout, req.Stderr
	}
	cmd.Stdout = &boundedOutputWriter{dst: stdoutDst, budget: budget}
	cmd.Stderr = &boundedOutputWriter{dst: stderrDst, budget: budget}

	startErr := cmd.Start()
	if startErr != nil {
		completed := m.now()
		duration := completed.Sub(started)
		if duration < 0 {
			duration = 0
		}
		res := RunResult{
			Outcome: OutcomeFailed, Reason: ReasonStartFailed,
			StartedAt: started.Unix(), StartedAtRFC3339: started.UTC().Format(time.RFC3339),
			CompletedAt: completed.Unix(), CompletedAtRFC3339: completed.UTC().Format(time.RFC3339),
			DurationMs:  duration.Milliseconds(),
			OutputBytes: budget.seen, OutputTruncated: budget.truncated,
			CommandRedacted: redacted, CommandTruncated: cmdTruncated,
		}
		if ferr := m.finishAttempt(entry.ID, OutcomeFailed, nil, ReasonStartFailed, completed, duration, false); ferr != nil {
			return res, fmt.Errorf("start bash: %v; audit write also failed: %w", startErr, ferr)
		}
		return res, fmt.Errorf("start bash: %w", startErr)
	}

	waitErr := cmd.Wait()

	// Determine whether the caller/deadline terminated the run.
	cancelled := ctx.Err() != nil && errors.Is(ctx.Err(), context.Canceled)
	deadlineHit := false
	if ctx.Err() != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			deadlineHit = true
		} else if !cancelled {
			cancelled = true
		}
	}
	if !cancelled && !deadlineHit && errors.Is(runCtx.Err(), context.DeadlineExceeded) {
		deadlineHit = true
	}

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
	if waitErr == nil && exited && exitCode == 0 {
		outcome = OutcomeSuccess
		recordedExit = intPtr(exitCode)
	} else if cancelled {
		outcome = OutcomeCancelled
		reason = ReasonCancelRequested
	} else if deadlineHit {
		outcome = OutcomeTimeout
		reason = ReasonTimeoutExpired
	} else if waitDelayOnly && exited && exitCode == 0 {
		// Command exited successfully but left a descendant holding an I/O
		// pipe; WaitDelay bounded the wait and the group cleanup below
		// terminates the survivor.
		outcome = OutcomeSuccess
		recordedExit = intPtr(exitCode)
	} else {
		outcome = OutcomeFailed
		if exited {
			recordedExit = intPtr(exitCode)
		} else if waitErr != nil {
			reason = "wait_error"
		}
	}

	// Child cleanup: terminate any remaining process-group members after the
	// child exits, and always on timeout/cancellation. This is process-group
	// accounting, not a sandbox claim.
	groupClean := cleanupProcessGroup(cmd)

	completed := m.now()
	duration := completed.Sub(started)
	if duration < 0 {
		duration = 0
	}
	budget.mu.Lock()
	outputBytes := budget.seen
	outputTruncated := budget.truncated
	budget.mu.Unlock()

	res := RunResult{
		Outcome: outcome, ExitCode: recordedExit, Reason: reason,
		StartedAt: started.Unix(), StartedAtRFC3339: started.UTC().Format(time.RFC3339),
		CompletedAt: completed.Unix(), CompletedAtRFC3339: completed.UTC().Format(time.RFC3339),
		DurationMs:  duration.Milliseconds(),
		OutputBytes: outputBytes, OutputTruncated: outputTruncated,
		CommandRedacted: redacted, CommandTruncated: cmdTruncated,
		ProcessGroupCleaned: groupClean,
	}
	if err := m.finishAttempt(entry.ID, outcome, recordedExit, reason, completed, duration, groupClean); err != nil {
		return res, fmt.Errorf("bash audit write failed after execution: %w", err)
	}
	return res, nil
}

func (m *Manager) resolveBash() (string, error) {
	path := strings.TrimSpace(m.BashPath)
	if path == "" {
		var err error
		path, err = exec.LookPath("bash")
		if err != nil {
			return "", fmt.Errorf("bash shell not found on PATH")
		}
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", fmt.Errorf("resolve bash path: %w", err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("bash shell unavailable: %w", err)
	}
	if info.IsDir() || info.Mode()&0o111 == 0 {
		return "", fmt.Errorf("bash shell %s is not executable", abs)
	}
	if info.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
		return "", fmt.Errorf("refusing to execute %s: setuid/setgid capability would elevate privilege", abs)
	}
	return abs, nil
}

func intPtr(v int) *int { return &v }

func setProcessGroup(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
}

func signalProcessGroup(cmd *exec.Cmd, sig syscall.Signal) error {
	if cmd.Process == nil {
		return nil
	}
	err := syscall.Kill(-cmd.Process.Pid, sig)
	if errors.Is(err, syscall.ESRCH) {
		return nil
	}
	return err
}

func cleanupProcessGroup(cmd *exec.Cmd) bool {
	if cmd.Process == nil {
		return true
	}
	err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	return err == nil || errors.Is(err, syscall.ESRCH)
}
