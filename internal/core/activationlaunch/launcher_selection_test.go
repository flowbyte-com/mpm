package activationlaunch

import (
	"context"
	"errors"
	"strings"
	"testing"

	core "github.com/flowbyte-com/mpm-core"
)

func approvedLaunchTarget(workspace string) Target {
	return Target{
		Workspace: workspace, Agent: "build", TimeoutSeconds: 5,
		ApprovedChoices: []ModelChoice{
			{Model: "test/model", Variant: "default", Default: true},
			{Model: "test/model", Variant: "max"},
		},
	}
}

func TestLauncherApprovedSelectionArgvAndEffectiveReadback(t *testing.T) {
	t.Run("omitted_selection_uses_approved_default", func(t *testing.T) {
		f := newLaunchFixture(t)
		f.cfg.Targets["alpha"] = approvedLaunchTarget(f.workspace)
		if err := f.cfg.Validate(); err != nil {
			t.Fatal(err)
		}
		res, err := f.launcher().LaunchActivation(context.Background(), f.req)
		if err != nil {
			t.Fatalf("LaunchActivation default: %v", err)
		}
		if res.State != core.ActivationLaunchSucceeded || res.EffectiveModel != "test/model" || res.EffectiveVariant != "default" {
			t.Fatalf("default result = %+v", res)
		}
		args := strings.Split(strings.TrimSpace(f.read("run_args")), "\n")
		found := false
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "--model" && args[i+1] == "test/model" {
				found = true
			}
		}
		if !found {
			t.Fatalf("default selection argv lacks native default model: %v", args)
		}
	})

	t.Run("explicit_approved_variant_passes_native_hash_argv_and_reads_back", func(t *testing.T) {
		f := newLaunchFixture(t)
		f.cfg.Targets["alpha"] = approvedLaunchTarget(f.workspace)
		if err := f.cfg.Validate(); err != nil {
			t.Fatal(err)
		}
		req := f.req
		req.SelectedModel, req.SelectedVariant = "test/model", "max"
		res, err := f.launcher().LaunchActivation(context.Background(), req)
		if err != nil {
			t.Fatalf("LaunchActivation explicit: %v", err)
		}
		if res.State != core.ActivationLaunchSucceeded || res.EffectiveModel != "test/model" || res.EffectiveVariant != "max" {
			t.Fatalf("explicit result = %+v", res)
		}
		args := strings.Split(strings.TrimSpace(f.read("run_args")), "\n")
		found := false
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "--model" && args[i+1] == "test/model#max" {
				found = true
			}
		}
		if !found {
			t.Fatalf("explicit selection argv lacks provider/model#variant: %v", args)
		}
	})

	t.Run("legacy_model_plus_variant_normalizes_to_single_approved_choice", func(t *testing.T) {
		f := newLaunchFixture(t)
		f.cfg.Targets["alpha"] = Target{
			Workspace: f.workspace, Agent: "build", Model: "test/model", Variant: "max", TimeoutSeconds: 5,
		}
		if err := f.cfg.Validate(); err != nil {
			t.Fatal(err)
		}
		res, err := f.launcher().LaunchActivation(context.Background(), f.req)
		if err != nil {
			t.Fatalf("LaunchActivation legacy variant: %v", err)
		}
		if res.EffectiveVariant != "max" {
			t.Fatalf("legacy variant effective = %+v", res)
		}
	})

	t.Run("unapproved_pair_refused_before_spawn", func(t *testing.T) {
		f := newLaunchFixture(t)
		f.cfg.Targets["alpha"] = approvedLaunchTarget(f.workspace)
		if err := f.cfg.Validate(); err != nil {
			t.Fatal(err)
		}
		req := f.req
		req.SelectedModel, req.SelectedVariant = "test/model", "high"
		_, err := f.launcher().LaunchActivation(context.Background(), req)
		if err == nil || !errors.Is(err, core.ErrActivationLaunchNotStarted) {
			t.Fatalf("unapproved pair err=%v, want not-started refusal", err)
		}
		if got := f.read("run_args"); got != "" {
			t.Fatalf("unapproved pair spawned runtime: %q", got)
		}
	})

	t.Run("partial_or_unapproved_legacy_selection_refused_before_spawn", func(t *testing.T) {
		f := newLaunchFixture(t)
		req := f.req
		req.SelectedModel = "test/model" // missing variant
		if _, err := f.launcher().LaunchActivation(context.Background(), req); err == nil || !errors.Is(err, core.ErrActivationLaunchNotStarted) {
			t.Fatalf("partial selection err=%v, want not-started", err)
		}
		if got := f.read("run_args"); got != "" {
			t.Fatalf("partial selection spawned runtime: %q", got)
		}
	})

	t.Run("runtime_variant_mismatch_is_ambiguous_fail_closed", func(t *testing.T) {
		f := newLaunchFixture(t)
		f.cfg.Targets["alpha"] = approvedLaunchTarget(f.workspace)
		if err := f.cfg.Validate(); err != nil {
			t.Fatal(err)
		}
		req := f.req
		req.SelectedModel, req.SelectedVariant = "test/model", "max"
		f.write("override_variant", "high")
		_, err := f.launcher().LaunchActivation(context.Background(), req)
		if err == nil || errors.Is(err, core.ErrActivationLaunchNotStarted) {
			t.Fatalf("variant readback mismatch err=%v, want ambiguous", err)
		}
		if !strings.Contains(err.Error(), "model variant") {
			t.Fatalf("variant mismatch error = %v", err)
		}
	})

	t.Run("runtime_missing_variant_is_ambiguous_fail_closed", func(t *testing.T) {
		f := newLaunchFixture(t)
		f.cfg.Targets["alpha"] = approvedLaunchTarget(f.workspace)
		if err := f.cfg.Validate(); err != nil {
			t.Fatal(err)
		}
		f.write("override_variant", "")
		_, err := f.launcher().LaunchActivation(context.Background(), f.req)
		if err == nil || errors.Is(err, core.ErrActivationLaunchNotStarted) {
			t.Fatalf("missing variant err=%v, want ambiguous", err)
		}
	})
}
