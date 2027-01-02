package activationlaunch

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"

	core "github.com/flowbyte-com/mpm-core"
)

// TestLauncherTransientVerifyFailureRetriedOnceAndSpawnsOnce proves a single
// transient read-only verification failure is retried exactly once and a
// successful retry still launches exactly one native session.
func TestLauncherTransientVerifyFailureRetriedOnceAndSpawnsOnce(t *testing.T) {
	f := newLaunchFixture(t)
	f.touch("agents_fail_once")
	res, err := f.launcher().LaunchActivation(context.Background(), f.req)
	if err != nil {
		t.Fatalf("LaunchActivation after transient verify failure: %v", err)
	}
	if res.State != core.ActivationLaunchSucceeded {
		t.Fatalf("result = %+v, want succeeded", res)
	}
	// 3 total: pre-launch check fails, its single retry succeeds, and the
	// runtime boundary repeats the existence check before spawning.
	if got := f.countCalls("agents_calls"); got != 3 {
		t.Fatalf("verification calls = %d, want 3 (one bounded retry + launch boundary check)", got)
	}
	if got := f.countCalls("run_calls"); got != 1 {
		t.Fatalf("native session spawns = %d, want exactly 1", got)
	}
}

// TestLauncherMissingAgentIsNotRetried proves a genuine missing definition is
// refused immediately with the historical missing-agent code, no retry, no
// spawn, and no raw runtime output leak.
func TestLauncherMissingAgentIsNotRetried(t *testing.T) {
	f := newLaunchFixture(t)
	f.touch("agents_missing")
	res, err := f.launcher().LaunchActivation(context.Background(), f.req)
	if err == nil || !errors.Is(err, core.ErrActivationLaunchNotStarted) {
		t.Fatalf("result=(%+v,%v), want not-started refusal", res, err)
	}
	if res.Diagnostic.FailureClass != "prelaunch_refused" ||
		res.Diagnostic.FailureCode != "runtime_agent_unavailable" ||
		res.Diagnostic.FailureSource != "opencode_launcher" ||
		res.Diagnostic.TimeoutStatus != core.ActivationTimeoutNotConfirmed ||
		res.Diagnostic.TimeoutEvidence != "opencode_verify:agent_missing" {
		t.Fatalf("diagnostic = %+v", res.Diagnostic)
	}
	if got := f.countCalls("agents_calls"); got != 1 {
		t.Fatalf("missing-agent verification calls = %d, want 1 (no retry)", got)
	}
	if got := f.countCalls("run_calls"); got != 0 {
		t.Fatalf("missing-agent refusal spawned %d sessions", got)
	}
}

// TestLauncherPersistentVerifyFailureIsDistinctFromMissingAgent proves a
// transient classification retries once, then records a distinct check-failure
// code with bounded metadata (never the secret captured output).
func TestLauncherPersistentVerifyFailureIsDistinctFromMissingAgent(t *testing.T) {
	for name, tc := range map[string]struct {
		flag     string
		wantCode string
	}{
		"exit_failure": {flag: "agents_fail", wantCode: "runtime_agent_check_exit_failure"},
		"parse_fail":   {flag: "agents_parse", wantCode: "runtime_agent_check_parse_failed"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLaunchFixture(t)
			f.touch(tc.flag)
			res, err := f.launcher().LaunchActivation(context.Background(), f.req)
			if err == nil || !errors.Is(err, core.ErrActivationLaunchNotStarted) {
				t.Fatalf("result=(%+v,%v), want not-started refusal", res, err)
			}
			d := res.Diagnostic
			if d.FailureClass != "prelaunch_refused" || d.FailureCode != tc.wantCode ||
				d.FailureSource != "opencode_launcher" ||
				d.TimeoutStatus != core.ActivationTimeoutNotConfirmed {
				t.Fatalf("diagnostic = %+v, want code %s", d, tc.wantCode)
			}
			if !strings.HasPrefix(d.TimeoutEvidence, "opencode_verify:check_") ||
				!strings.Contains(d.TimeoutEvidence, "bytes=") ||
				!strings.Contains(d.TimeoutEvidence, "sha256=") {
				t.Fatalf("bounded verification evidence = %q", d.TimeoutEvidence)
			}
			if tc.flag == "agents_fail" && !strings.Contains(d.TimeoutEvidence, "exit=1") {
				t.Fatalf("exit-failure evidence lacks exit metadata: %q", d.TimeoutEvidence)
			}
			if strings.Contains(err.Error(), "SECRET-AGENTS-MARKER") ||
				strings.Contains(d.TimeoutEvidence, "SECRET-AGENTS-MARKER") {
				t.Fatalf("verification refusal leaked runtime output: err=%v evidence=%q", err, d.TimeoutEvidence)
			}
			if got := f.countCalls("agents_calls"); got != 2 {
				t.Fatalf("verification calls = %d, want 2 (initial + one retry)", got)
			}
			if got := f.countCalls("run_calls"); got != 0 {
				t.Fatalf("verification refusal spawned %d sessions", got)
			}
		})
	}
}

// TestLauncherStartFailureIsClassified proves a binary that disappears after
// launcher construction is a start-failure refusal, not a missing agent.
func TestLauncherStartFailureIsClassified(t *testing.T) {
	f := newLaunchFixture(t)
	l := f.launcher()
	if err := os.Remove(f.bin); err != nil {
		t.Fatal(err)
	}
	res, err := l.LaunchActivation(context.Background(), f.req)
	if err == nil || !errors.Is(err, core.ErrActivationLaunchNotStarted) {
		t.Fatalf("result=(%+v,%v), want not-started refusal", res, err)
	}
	if res.Diagnostic.FailureCode != "runtime_agent_check_start_failed" {
		t.Fatalf("diagnostic = %+v, want runtime_agent_check_start_failed", res.Diagnostic)
	}
	if got := f.countCalls("run_calls"); got != 0 {
		t.Fatalf("start-failure refusal spawned %d sessions", got)
	}
}
