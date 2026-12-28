package internal

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestActivationSchedulerPersistsPrelaunchDiagnostic(t *testing.T) {
	f := newOrientFixture(t)
	seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"charlie": "charlie"})
	now := time.Unix(2_000_000_000, 0)
	req := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-1)
	launcher := &recordingActivationLauncher{err: fmt.Errorf("%w: exact-owner occupancy fence is not active", ErrActivationLaunchNotStarted)}
	if _, err := RunActivationScheduler(context.Background(), f.dm, activationTestOptions(launcher, now)); err != nil {
		t.Fatalf("RunActivationScheduler: %v", err)
	}
	var state, failureClass, failureCode, failureSource, timeoutStatus, timeoutEvidence string
	if err := f.dm.SQLDB().QueryRow(`SELECT state, failure_class, failure_code, failure_source, timeout_status, timeout_evidence
		FROM activation_attempts WHERE request_id = ?`, req.ID).Scan(&state, &failureClass, &failureCode, &failureSource, &timeoutStatus, &timeoutEvidence); err != nil {
		t.Fatalf("read attempt diagnostics: %v", err)
	}
	if state != ActivationAttemptStateFailed {
		t.Fatalf("attempt state = %q, want failed", state)
	}
	if failureClass == "" || failureCode == "" || failureSource == "" || timeoutEvidence == "" {
		t.Fatalf("prelaunch diagnostic incomplete: class=%q code=%q source=%q timeout=%q evidence=%q",
			failureClass, failureCode, failureSource, timeoutStatus, timeoutEvidence)
	}
	if timeoutStatus != ActivationTimeoutNotConfirmed {
		t.Fatalf("prelaunch refusal timeout status = %q, want %q", timeoutStatus, ActivationTimeoutNotConfirmed)
	}
	var reqClass, reqCode, reqSource, reqTimeout, reqEvidence string
	if err := f.dm.SQLDB().QueryRow(`SELECT failure_class, failure_code, failure_source, timeout_status, timeout_evidence
		FROM activation_requests WHERE id = ?`, req.ID).Scan(&reqClass, &reqCode, &reqSource, &reqTimeout, &reqEvidence); err != nil {
		t.Fatalf("read request diagnostics: %v", err)
	}
	if reqClass != failureClass || reqCode != failureCode || reqSource != failureSource || reqTimeout != timeoutStatus || reqEvidence != timeoutEvidence {
		t.Fatalf("request/attempt diagnostics diverged: req=%q/%q/%q/%q/%q attempt=%q/%q/%q/%q/%q",
			reqClass, reqCode, reqSource, reqTimeout, reqEvidence,
			failureClass, failureCode, failureSource, timeoutStatus, timeoutEvidence)
	}
}

func TestActivationSchedulerPersistsConfirmedTimeoutDiagnostic(t *testing.T) {
	f := newOrientFixture(t)
	seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"charlie": "charlie"})
	now := time.Unix(2_000_000_000, 0)
	req := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-1)
	launcher := &recordingActivationLauncher{
		result: ActivationLaunchResult{Diagnostic: ActivationLaunchDiagnostic{
			FailureClass:    "launch_ambiguous",
			FailureCode:     "command_deadline_exceeded",
			FailureSource:   "opencode_launcher",
			TimeoutStatus:   "confirmed",
			TimeoutEvidence: "opencode_launcher:command_deadline_exceeded",
		}},
		err: errors.New("activation launch outcome is ambiguous"),
	}
	if _, err := RunActivationScheduler(context.Background(), f.dm, activationTestOptions(launcher, now)); err != nil {
		t.Fatalf("RunActivationScheduler: %v", err)
	}
	var state, failureClass, failureCode, failureSource, timeoutStatus, timeoutEvidence string
	if err := f.dm.SQLDB().QueryRow(`SELECT state, failure_class, failure_code, failure_source, timeout_status, timeout_evidence
		FROM activation_attempts WHERE request_id = ?`, req.ID).Scan(&state, &failureClass, &failureCode, &failureSource, &timeoutStatus, &timeoutEvidence); err != nil {
		t.Fatalf("read attempt diagnostics: %v", err)
	}
	if state != ActivationAttemptStateStale {
		t.Fatalf("attempt state = %q, want stale", state)
	}
	if failureClass != "launch_ambiguous" || failureCode != "command_deadline_exceeded" ||
		failureSource != "opencode_launcher" || timeoutStatus != "confirmed" ||
		timeoutEvidence != "opencode_launcher:command_deadline_exceeded" {
		t.Fatalf("persisted diagnostic = class=%q code=%q source=%q timeout=%q evidence=%q",
			failureClass, failureCode, failureSource, timeoutStatus, timeoutEvidence)
	}
}
