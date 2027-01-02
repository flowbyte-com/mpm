package activationlaunch

import (
	"context"
	"errors"
	"testing"
	"time"

	core "github.com/flowbyte-com/mpm-core"
)

func TestLauncherTimeoutCarriesConfirmedDiagnostic(t *testing.T) {
	f := newLaunchFixture(t)
	f.cfg.Targets["alpha"] = Target{
		Workspace: f.workspace, Agent: "build", Model: "test/model",
		TimeoutSeconds: 1,
	}
	f.write("run_delay", "4")
	res, err := f.launcher().LaunchActivation(context.Background(), f.req)
	if err == nil || errors.Is(err, core.ErrActivationLaunchNotStarted) {
		t.Fatalf("timeout result=(%+v,%v), want ambiguous", res, err)
	}
	d := res.Diagnostic
	if d.FailureClass != "launch_ambiguous" || d.FailureCode != "command_deadline_exceeded" ||
		d.FailureSource != "opencode_launcher" || d.TimeoutStatus != "confirmed" ||
		d.TimeoutEvidence != "opencode_launcher:command_deadline_exceeded" {
		t.Fatalf("timeout diagnostic = %+v", d)
	}
}

func TestLauncherPrelaunchRefusalCarriesNonTimeoutDiagnostic(t *testing.T) {
	f := newLaunchFixture(t)
	f.cfg.Targets["alpha"] = Target{
		Workspace: f.workspace, Agent: "build", Model: "test/model",
		TimeoutSeconds: 5,
	}
	f.req.OccupancyID = "occ-0000000000000000"
	res, err := f.launcher().LaunchActivation(context.Background(), f.req)
	if err == nil || !errors.Is(err, core.ErrActivationLaunchNotStarted) {
		t.Fatalf("prelaunch result=(%+v,%v), want not-started", res, err)
	}
	d := res.Diagnostic
	if d.FailureClass == "" || d.FailureCode == "" || d.FailureSource == "" ||
		d.TimeoutStatus == "" || d.TimeoutStatus == "confirmed" || d.TimeoutEvidence == "" {
		t.Fatalf("prelaunch diagnostic = %+v", d)
	}
}

func TestLauncherRuntimeFailedStateCarriesDiagnostic(t *testing.T) {
	f := newLaunchFixture(t)
	f.write("outcome", "failed")
	res, err := f.launcher().LaunchActivation(context.Background(), f.req)
	if err != nil {
		t.Fatalf("LaunchActivation: %v", err)
	}
	if res.State != core.ActivationLaunchFailed {
		t.Fatalf("state = %q, want failed", res.State)
	}
	d := res.Diagnostic
	if d.FailureClass == "" || d.FailureCode != "failed" || d.FailureSource == "" ||
		d.TimeoutStatus != "not_confirmed" || d.TimeoutEvidence == "" {
		t.Fatalf("runtime failure diagnostic = %+v", d)
	}
}

func TestLauncherTimeoutCausePreservedWithObservedState(t *testing.T) {
	cases := []struct {
		name           string
		outcome        string
		sessionMissing bool
	}{
		{name: "observed_succeeded", outcome: "succeeded"},
		{name: "observed_failed", outcome: "failed"},
		{name: "observed_interrupted", outcome: "interrupted"},
		{name: "observed_empty_outcome", outcome: ""},
		{name: "missing_session", sessionMissing: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newLaunchFixture(t)
			f.cfg.Targets["alpha"] = Target{
				Workspace: f.workspace, Agent: "build", Model: "test/model",
				TimeoutSeconds: 1,
			}
			f.touch("run_heartbeat")
			if !tc.sessionMissing {
				f.write("session", f.session)
				f.write("agent", "build")
				f.write("model", "test/model")
				f.write("outcome", tc.outcome)
			}
			res, err := f.launcher().LaunchActivation(context.Background(), f.req)
			if err == nil || errors.Is(err, core.ErrActivationLaunchNotStarted) {
				t.Fatalf("timeout result=(%+v,%v), want ambiguous", res, err)
			}
			if res.State == core.ActivationLaunchSucceeded {
				t.Fatalf("timeout became false success: %+v", res)
			}
			d := res.Diagnostic
			if d.FailureClass != "launch_ambiguous" || d.FailureCode != "command_deadline_exceeded" ||
				d.FailureSource != "opencode_launcher" || d.TimeoutStatus != core.ActivationTimeoutConfirmed ||
				d.TimeoutEvidence != "opencode_launcher:command_deadline_exceeded" {
				t.Fatalf("timeout diagnostic = %+v", d)
			}
			if f.countCalls("run_calls") != 1 {
				t.Fatalf("run spawns = %d, want exactly 1", f.countCalls("run_calls"))
			}
			if f.countCalls("run_heartbeats") < 1 {
				t.Fatal("fake CLI was not continuously active before termination")
			}
			var occupancy string
			if err := f.dm.SQLDB().QueryRow(
				`SELECT state FROM activation_occupancy WHERE id = ?`, f.req.OccupancyID,
			).Scan(&occupancy); err != nil {
				t.Fatal(err)
			}
			if occupancy != "occupied" {
				t.Fatalf("occupancy state = %q, want occupied fail-closed barrier", occupancy)
			}
		})
	}
}

func TestLauncherCancellationPreservesAmbiguousBarrier(t *testing.T) {
	f := newLaunchFixture(t)
	f.cfg.Targets["alpha"] = Target{
		Workspace: f.workspace, Agent: "build", Model: "test/model",
		TimeoutSeconds: 5,
	}
	f.touch("run_heartbeat")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type outcome struct {
		res core.ActivationLaunchResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := f.launcher().LaunchActivation(ctx, f.req)
		done <- outcome{res: res, err: err}
	}()
	deadline := time.Now().Add(5 * time.Second)
	for f.countCalls("run_calls") < 1 {
		if time.Now().After(deadline) {
			t.Fatal("fake CLI never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	var got outcome
	select {
	case got = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("cancelled launch did not return")
	}
	if got.err == nil || errors.Is(got.err, core.ErrActivationLaunchNotStarted) {
		t.Fatalf("cancel result=(%+v,%v), want ambiguous", got.res, got.err)
	}
	if got.res.State == core.ActivationLaunchSucceeded {
		t.Fatalf("cancelled launch became false success: %+v", got.res)
	}
	d := got.res.Diagnostic
	if d.FailureClass != "launch_ambiguous" || d.FailureCode != "command_cancelled" ||
		d.FailureSource != "opencode_launcher" || d.TimeoutStatus != core.ActivationTimeoutNotConfirmed ||
		d.TimeoutEvidence != "opencode_launcher:command_cancelled" {
		t.Fatalf("cancel diagnostic = %+v", d)
	}
	var occupancy string
	if err := f.dm.SQLDB().QueryRow(
		`SELECT state FROM activation_occupancy WHERE id = ?`, f.req.OccupancyID,
	).Scan(&occupancy); err != nil {
		t.Fatal(err)
	}
	if occupancy != "occupied" {
		t.Fatalf("occupancy state = %q, want occupied fail-closed barrier", occupancy)
	}
}
