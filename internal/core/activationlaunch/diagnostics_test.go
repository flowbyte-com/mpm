package activationlaunch

import (
	"context"
	"errors"
	"testing"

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
