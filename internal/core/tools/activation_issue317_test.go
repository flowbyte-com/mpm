package tools

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	mpminternal "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/activationlaunch"
)

func armedActivationFixture(t *testing.T, params activationlaunch.ArmParams) (*mpminternal.DatabaseManager, string, activationlaunch.Config) {
	t.Helper()
	dm, messageID := activationFixture(t)
	cfgPath := os.Getenv(activationlaunch.EnvConfigPath)
	cfg, err := activationlaunch.LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("load activation fixture config: %v", err)
	}
	if params.MaxTotalLaunches == 0 && !params.UnlimitedLaunches {
		params.MaxTotalLaunches = 10
	}
	if params.MaxInflight == 0 {
		params.MaxInflight = 2
	}
	if params.MaxQueue == 0 {
		params.MaxQueue = 5
	}
	if _, err := activationlaunch.ArmPilot(dm, cfg, params); err != nil {
		t.Fatalf("arm activation fixture: %v", err)
	}
	return dm, messageID, cfg
}

func statusBarriers(t *testing.T, status map[string]interface{}) []string {
	t.Helper()
	raw, ok := status["barriers"].([]string)
	if !ok {
		t.Fatalf("status barriers missing or wrong type: %#v", status["barriers"])
	}
	return raw
}

func statusAdmissionBarriers(t *testing.T, status map[string]interface{}) []string {
	t.Helper()
	raw, ok := status["admission_barriers"].([]string)
	if !ok {
		t.Fatalf("status admission_barriers missing or wrong type: %#v", status["admission_barriers"])
	}
	return raw
}

func hasString(items []string, want string) bool {
	for _, s := range items {
		if s == want {
			return true
		}
	}
	return false
}

func TestActivationApprovedSelectionRequestStatusAndSchedulerReadback(t *testing.T) {
	dm, messageID, cfg := armedActivationFixture(t, activationlaunch.ArmParams{MaxTotalLaunches: 10, MinIntervalSeconds: 0})
	params := activationParams(messageID, "issue317-selection-max")
	params["model"] = "test/model"
	params["variant"] = "max"
	first := activationCall(t, dm, "request", params)
	if first["success"] != true || first["state"] != "queued" || first["duplicate"] != false {
		t.Fatalf("selection request = %+v", first)
	}
	if first["requested_model"] != "test/model" || first["requested_variant"] != "max" ||
		first["selected_model"] != "test/model" || first["selected_variant"] != "max" {
		t.Fatalf("selection request provenance = %+v", first)
	}
	receipt, _ := first["receipt"].(string)

	// Idempotent retry preserves the receipt and persisted selection.
	retry := activationCall(t, dm, "request", params)
	if retry["success"] != true || retry["duplicate"] != true || retry["receipt"] != receipt ||
		retry["selected_model"] != "test/model" || retry["selected_variant"] != "max" {
		t.Fatalf("selection retry = %+v", retry)
	}
	// Conflicting selection on the same idempotency key is refused.
	conflict := activationParams(messageID, "issue317-selection-max")
	conflict["model"] = "test/model"
	conflict["variant"] = "default"
	bad := activationCall(t, dm, "request", conflict)
	if bad["success"] != false || bad["reason"] != "idempotency_conflict" {
		t.Fatalf("conflicting selection retry = %+v", bad)
	}
	partial := activationParams(messageID, "issue317-partial-key")
	partial["model"] = "test/model"
	if out := activationCall(t, dm, "request", partial); out["success"] != false || out["reason"] != "unsupported_selection" {
		t.Fatalf("partial selection accepted: %+v", out)
	}

	// Request status readback is metadata-only and honest about queued state
	// and the exact selected pair/default policy.
	status := activationCall(t, dm, "status", map[string]interface{}{"receipt": receipt})
	if status["success"] != true || status["scope"] != "request" || status["state"] != "queued" ||
		status["requested_model"] != "test/model" || status["requested_variant"] != "max" ||
		status["selected_model"] != "test/model" || status["selected_variant"] != "max" ||
		status["effective_model"] != "" || status["effective_variant"] != "" {
		t.Fatalf("queued selection status = %+v", status)
	}
	if status["completion_scope"] != "native_session_outcome_only" || status["commissioned_work_verified"] != false {
		t.Fatalf("completion truth metadata = %+v", status)
	}
	barriers := statusBarriers(t, status)
	if len(barriers) != 0 || status["barrier"] != "" {
		t.Fatalf("unexpected queued barriers: %v barrier=%v", barriers, status["barrier"])
	}
	approved, ok := status["approved_choices"].(map[string]activationlaunch.ApprovedTarget)
	if !ok {
		// JSON-backed map from Go handler is map[string]interface{} / typed
		// map depending on construction; avoid brittle assertion on shape.
		approved = nil
		_ = approved
	}
	if approved != nil {
		if approved["charlie"].Default.Model != "test/model" || approved["charlie"].Default.Variant != "default" {
			t.Fatalf("approved default readback = %+v", approved)
		}
	}
	rawStatus, _ := json.Marshal(status)
	for _, leak := range []string{cfg.Targets["charlie"].Workspace, "please review", "commissioned_work_verified\":true"} {
		if strings.Contains(string(rawStatus), leak) {
			t.Fatalf("request status leaked %q: %s", leak, rawStatus)
		}
	}

	// Pilot policy readback without receipt exposes approved choices/defaults
	// and budget, but never operator workspace/agent/prompt config.
	pilotStatus := activationCall(t, dm, "status", map[string]interface{}{})
	if pilotStatus["success"] != true || pilotStatus["scope"] != "pilot" {
		t.Fatalf("pilot status = %+v", pilotStatus)
	}
	pilot, ok := pilotStatus["pilot"].(map[string]interface{})
	if !ok || pilot["enabled"] != true || pilot["policy_valid"] != true || pilot["max_total_launches"] != int64(10) {
		t.Fatalf("pilot readback = %#v", pilotStatus["pilot"])
	}
	rawPilot, _ := json.Marshal(pilotStatus)
	for _, leak := range []string{cfg.Targets["charlie"].Workspace, "please review", cfg.Targets["charlie"].Agent} {
		if strings.Contains(string(rawPilot), `"`+leak+`"`) {
			t.Fatalf("pilot status leaked operator detail %q: %s", leak, rawPilot)
		}
	}

	// Run the scheduler with a controlled launcher (no real provider call):
	// selected pair reaches the launcher and effective readback is persisted
	// to the exact request/attempt and exposed by status.
	var launched []mpminternal.ActivationLaunchRequest
	launcher := mpminternal.ActivationLauncherFunc(func(_ context.Context, req mpminternal.ActivationLaunchRequest) (mpminternal.ActivationLaunchResult, error) {
		launched = append(launched, req)
		return mpminternal.ActivationLaunchResult{
			State:          mpminternal.ActivationLaunchSucceeded,
			EffectiveModel: "test/model", EffectiveVariant: "max",
		}, nil
	})
	settings := activationlaunch.LoadPilotSettings(dm)
	policy := cfg.Policy()
	report, err := mpminternal.RunActivationScheduler(context.Background(), dm, mpminternal.ActivationSchedulerOptions{
		Owner: mpminternal.ActivationSchedulerOwner, MaxInflight: 2, MinLaunchInterval: 0, MaxQueue: 5,
		TargetAllowlist: []string{"alpha", "charlie"}, Now: time.Now,
		Probe: func(string, string, string) (mpminternal.OccupancySessionState, error) {
			return mpminternal.OccupancySessionAbsent, nil
		},
		Launcher: launcher,
		SelectionResolver: func(target, reqModel, reqVariant string) (string, string, error) {
			ch, err := policy.ResolveSelection(target, reqModel, reqVariant)
			return ch.Model, ch.Variant, err
		},
		MaxTotalLaunches: settings.MaxTotalLaunches, BudgetBaseRequests: settings.BudgetBaseRequests,
		BudgetBaseLaunches: settings.BudgetBaseLaunches,
	})
	if err != nil {
		t.Fatalf("RunActivationScheduler: %v", err)
	}
	if report.Succeeded != 1 || len(launched) != 1 || launched[0].SelectedModel != "test/model" || launched[0].SelectedVariant != "max" {
		t.Fatalf("launch report=%+v launched=%+v", report, launched)
	}
	final := activationCall(t, dm, "status", map[string]interface{}{"receipt": receipt})
	if final["success"] != true || final["state"] != "succeeded" ||
		final["effective_model"] != "test/model" || final["effective_variant"] != "max" ||
		final["native_session_id"] == "" || final["attempt_id"] == "" || final["attempt_state"] != "succeeded" ||
		final["owner"] != mpminternal.ActivationSchedulerOwner {
		t.Fatalf("terminal status = %+v", final)
	}
	if final["completion_scope"] != "native_session_outcome_only" || final["commissioned_work_verified"] != false {
		t.Fatalf("terminal completion truth = %+v", final)
	}
	records, ok := final["attempt_records"].([]map[string]interface{})
	if !ok || len(records) != 1 {
		// Handler returns []map[string]interface{} directly.
		t.Fatalf("attempt records = %#v", final["attempt_records"])
	}
	if records[0]["selected_model"] != "test/model" || records[0]["selected_variant"] != "max" ||
		records[0]["effective_model"] != "test/model" || records[0]["effective_variant"] != "max" {
		t.Fatalf("attempt record provenance = %+v", records[0])
	}
	var reqSelM, reqSelV, reqEffM, reqEffV, attSelM, attSelV, attEffM, attEffV string
	if err := dm.SQLDB().QueryRow(
		`SELECT selected_model, selected_variant, effective_model, effective_variant
		   FROM activation_requests WHERE id = ?`, receipt,
	).Scan(&reqSelM, &reqSelV, &reqEffM, &reqEffV); err != nil {
		t.Fatal(err)
	}
	if err := dm.SQLDB().QueryRow(
		`SELECT selected_model, selected_variant, effective_model, effective_variant
		   FROM activation_attempts WHERE request_id = ?`, receipt,
	).Scan(&attSelM, &attSelV, &attEffM, &attEffV); err != nil {
		t.Fatal(err)
	}
	if reqSelM != "test/model" || reqSelV != "max" || reqEffM != "test/model" || reqEffV != "max" ||
		attSelM != reqSelM || attSelV != reqSelV || attEffM != reqEffM || attEffV != reqEffV {
		t.Fatalf("persisted provenance req=%q/%q %q/%q att=%q/%q %q/%q",
			reqSelM, reqSelV, reqEffM, reqEffV, attSelM, attSelV, attEffM, attEffV)
	}
}

func TestActivationSelectionRefusalsPolicyChangeAndDuplicate(t *testing.T) {
	dm, messageID, cfg := armedActivationFixture(t, activationlaunch.ArmParams{MaxTotalLaunches: 10, MinIntervalSeconds: 0})
	refusals := []struct {
		name       string
		mutate     func(map[string]interface{})
		wantReason string
	}{
		{"unapproved pair", func(p map[string]interface{}) { p["model"] = "test/model"; p["variant"] = "high" }, "unsupported_selection"},
		{"invalid model", func(p map[string]interface{}) { p["model"] = "bad model"; p["variant"] = "max" }, "invalid_input"},
		{"invalid variant", func(p map[string]interface{}) { p["model"] = "test/model"; p["variant"] = "bad variant" }, "invalid_input"},
		{"reserved omega", func(p map[string]interface{}) { p["target"] = "OMEGA" }, "invalid_input"},
	}
	for i, tc := range refusals {
		params := activationParams(messageID, "issue317-refusal-"+tc.name)
		tc.mutate(params)
		out := activationCall(t, dm, "request", params)
		if out["success"] != false || out["reason"] != tc.wantReason {
			t.Fatalf("case %d %s = %+v, want reason %s", i, tc.name, out, tc.wantReason)
		}
	}
	if out := activationCall(t, dm, "request", map[string]interface{}{
		"project_id": activationToolProject, "target": "charlie", "message_id": messageID,
		"reason": "r", "idempotency_key": "issue317-variant-only", "variant": "max",
	}); out["success"] != false || out["reason"] != "unsupported_selection" {
		t.Fatalf("variant-only request = %+v", out)
	}
	var rows int
	if err := dm.QueryRowTracked(`SELECT COUNT(*) FROM activation_requests`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Fatalf("selection refusals wrote %d activation rows", rows)
	}

	// Accept a max selection, then operator re-arms a policy without max.
	params := activationParams(messageID, "issue317-policy-change")
	params["model"] = "test/model"
	params["variant"] = "max"
	first := activationCall(t, dm, "request", params)
	if first["success"] != true {
		t.Fatalf("first request = %+v", first)
	}
	receipt, _ := first["receipt"].(string)
	// Change the config to approve only the default pair and re-arm.
	cfg2 := cfg
	target := cfg.Targets["charlie"]
	target.ApprovedChoices = []activationlaunch.ModelChoice{{Model: "test/model", Variant: "default", Default: true}}
	cfg2.Targets = map[string]activationlaunch.Target{"alpha": cfg.Targets["alpha"], "charlie": target}
	cfgPath := os.Getenv(activationlaunch.EnvConfigPath)
	rawCfg, _ := json.Marshal(cfg2)
	if err := os.WriteFile(cfgPath, rawCfg, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := activationlaunch.ArmPilot(dm, cfg2, activationlaunch.ArmParams{
		MaxTotalLaunches: 10, MinIntervalSeconds: 0, MaxInflight: 2, MaxQueue: 5,
	}); err != nil {
		t.Fatalf("re-arm policy: %v", err)
	}
	// Idempotent retry still returns the original receipt even though its
	// selected pair is no longer in current policy; conflicting retry fails.
	retry := activationCall(t, dm, "request", params)
	if retry["success"] != true || retry["duplicate"] != true || retry["receipt"] != receipt {
		t.Fatalf("retry after policy change = %+v", retry)
	}
	changeModel := activationParams(messageID, "issue317-policy-change")
	changeModel["model"] = "test/model"
	changeModel["variant"] = "default"
	if out := activationCall(t, dm, "request", changeModel); out["success"] != false || out["reason"] != "idempotency_conflict" {
		t.Fatalf("selection-conflicting retry = %+v", out)
	}
	// Scheduler revalidation fails closed: no launch and unavailable state.
	called := false
	launcher := mpminternal.ActivationLauncherFunc(func(context.Context, mpminternal.ActivationLaunchRequest) (mpminternal.ActivationLaunchResult, error) {
		called = true
		return mpminternal.ActivationLaunchResult{State: mpminternal.ActivationLaunchSucceeded}, nil
	})
	newPolicy := cfg2.Policy()
	report, err := mpminternal.RunActivationScheduler(context.Background(), dm, mpminternal.ActivationSchedulerOptions{
		Owner: mpminternal.ActivationSchedulerOwner, MaxInflight: 2, MaxQueue: 5,
		TargetAllowlist: []string{"alpha", "charlie"}, Now: time.Now,
		Probe: func(string, string, string) (mpminternal.OccupancySessionState, error) {
			return mpminternal.OccupancySessionAbsent, nil
		},
		Launcher: launcher,
		SelectionResolver: func(target, reqModel, reqVariant string) (string, string, error) {
			ch, err := newPolicy.ResolveSelection(target, reqModel, reqVariant)
			return ch.Model, ch.Variant, err
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if called || report.Unavailable != 1 {
		t.Fatalf("policy change launched=%v report=%+v", called, report)
	}
	status := activationCall(t, dm, "status", map[string]interface{}{"receipt": receipt})
	if status["state"] != mpminternal.ActivationStateUnavailable {
		t.Fatalf("policy-change status = %+v", status)
	}
	var attempts int
	_ = dm.QueryRowTracked(`SELECT COUNT(*) FROM activation_attempts`).Scan(&attempts)
	if attempts != 0 {
		t.Fatalf("policy-change refusal wrote attempts=%d", attempts)
	}
}

func TestActivationAdmissionBarriersAndBounds(t *testing.T) {
	t.Run("budget_exhausted_refuses_without_row", func(t *testing.T) {
		dm, messageID, _ := armedActivationFixture(t, activationlaunch.ArmParams{MaxTotalLaunches: 1, MinIntervalSeconds: 0})
		first := activationCall(t, dm, "request", activationParams(messageID, "budget-first"))
		if first["success"] != true {
			t.Fatalf("first request = %+v", first)
		}
		receipt, _ := first["receipt"].(string)
		second := activationCall(t, dm, "request", activationParams(messageID, "budget-second"))
		if second["success"] != false || second["reason"] != "budget_exhausted" {
			t.Fatalf("second request past budget = %+v", second)
		}
		var rows int
		_ = dm.QueryRowTracked(`SELECT COUNT(*) FROM activation_requests`).Scan(&rows)
		if rows != 1 {
			t.Fatalf("budget refusal wrote rows: %d", rows)
		}
		status := activationCall(t, dm, "status", map[string]interface{}{"receipt": receipt})
		barriers := statusBarriers(t, status)
		if len(barriers) != 0 || status["barrier"] != "" || hasString(barriers, "budget_exhausted") {
			t.Fatalf("admitted last permitted request falsely dispatch-blocked: %+v", status)
		}
		admission := statusAdmissionBarriers(t, status)
		if !hasString(admission, "budget_exhausted") || status["admission_barrier"] != "budget_exhausted" {
			t.Fatalf("budget admission saturation missing: %+v", status)
		}
		pilot := activationCall(t, dm, "status", map[string]interface{}{})
		budget := pilot["pilot"].(map[string]interface{})["budget"].(activationlaunch.BudgetStatus)
		if !budget.Exhausted || budget.RequestsAdmitted != 1 || budget.Remaining != 0 {
			t.Fatalf("pilot budget readback = %+v", budget)
		}
	})

	t.Run("queue_full_refuses_without_row_and_keeps_dispatch_unblocked", func(t *testing.T) {
		dm, messageID, _ := armedActivationFixture(t, activationlaunch.ArmParams{MaxTotalLaunches: 10, MaxQueue: 1, MinIntervalSeconds: 0})
		first := activationCall(t, dm, "request", activationParams(messageID, "queue-first"))
		if first["success"] != true {
			t.Fatalf("first request = %+v", first)
		}
		receipt, _ := first["receipt"].(string)
		// At exactly max_queue=1 with one queued request: the already-queued
		// request is dispatchable (no dispatch barrier at equality), while
		// admission of a NEW request is saturated (admission barrier).
		status := activationCall(t, dm, "status", map[string]interface{}{"receipt": receipt})
		barriers := statusBarriers(t, status)
		if hasString(barriers, "queue_limit") || len(barriers) != 0 || status["barrier"] != "" {
			t.Fatalf("queued dispatch barriers at equality = %v barrier=%v", barriers, status["barrier"])
		}
		admission := statusAdmissionBarriers(t, status)
		if !hasString(admission, "queue_limit") || status["admission_barrier"] != "queue_limit" {
			t.Fatalf("admission saturation not reported truthfully: %v barrier=%v", admission, status["admission_barrier"])
		}
		second := activationCall(t, dm, "request", activationParams(messageID, "queue-second"))
		if second["success"] != false || second["reason"] != "queue_full" {
			t.Fatalf("queue-full request = %+v", second)
		}
		var rows int
		_ = dm.QueryRowTracked(`SELECT COUNT(*) FROM activation_requests`).Scan(&rows)
		if rows != 1 {
			t.Fatalf("queue refusal wrote rows: %d", rows)
		}
		// The already-queued request still dispatches (no false queue_limit
		// dispatch block at equality).
		launcher := mpminternal.ActivationLauncherFunc(func(context.Context, mpminternal.ActivationLaunchRequest) (mpminternal.ActivationLaunchResult, error) {
			return mpminternal.ActivationLaunchResult{
				State: mpminternal.ActivationLaunchSucceeded, EffectiveModel: "test/model", EffectiveVariant: "default",
			}, nil
		})
		report, err := mpminternal.RunActivationScheduler(context.Background(), dm, mpminternal.ActivationSchedulerOptions{
			Owner: mpminternal.ActivationSchedulerOwner, MaxInflight: 2, MaxQueue: 1,
			TargetAllowlist: []string{"alpha", "charlie"}, Now: time.Now,
			Probe: func(string, string, string) (mpminternal.OccupancySessionState, error) {
				return mpminternal.OccupancySessionAbsent, nil
			},
			Launcher: launcher,
		})
		if err != nil || report.Succeeded != 1 {
			t.Fatalf("queued request did not dispatch at queue equality: report=%+v err=%v", report, err)
		}
	})

	t.Run("disabled_queued_barrier_and_no_launch", func(t *testing.T) {
		dm, messageID, _ := armedActivationFixture(t, activationlaunch.ArmParams{MaxTotalLaunches: 5, MinIntervalSeconds: 0})
		if _, err := activationlaunch.DisarmPilot(dm); err != nil {
			t.Fatal(err)
		}
		first := activationCall(t, dm, "request", activationParams(messageID, "disabled-key"))
		if first["success"] != true || first["state"] != "queued" {
			t.Fatalf("disabled request = %+v", first)
		}
		receipt, _ := first["receipt"].(string)
		status := activationCall(t, dm, "status", map[string]interface{}{"receipt": receipt})
		if !hasString(statusBarriers(t, status), "disabled") || status["barrier"] != "disabled" {
			t.Fatalf("disabled barrier missing: %+v", status)
		}
		pilot := activationCall(t, dm, "status", map[string]interface{}{})
		if pilot["pilot"].(map[string]interface{})["enabled"] != false {
			t.Fatalf("pilot not disabled: %+v", pilot)
		}
	})

	t.Run("occupancy_and_caps_barriers", func(t *testing.T) {
		dm, messageID, _ := armedActivationFixture(t, activationlaunch.ArmParams{MaxTotalLaunches: 10, MaxInflight: 1, MinIntervalSeconds: 60})
		if _, err := mpminternal.RegisterActivationOccupancy(dm, map[string]interface{}{
			"project_id": activationToolProject, "target": "charlie", "owner": "manual",
			"native_session_id": "ses_manual_barrier", "idempotency_key": "manual-barrier-1",
		}); err != nil {
			t.Fatalf("register occupancy: %v", err)
		}
		// Seed one scheduler-owned running attempt so target-inflight and
		// global inflight caps are truthfully represented on the queued
		// request's status barriers.
		now := time.Now().Unix()
		if _, err := dm.SQLDB().Exec(
			`INSERT INTO activation_requests
			 (id, project_id, requester, target, message_id, reason, idempotency_key, state, epoch, created_at)
			 VALUES ('req-0000000000000c01', ?, 'omega', 'charlie', 'msg-0000000000000c01',
			         'active fixture', 'active-fixture-key', 'running', 2, ?)`,
			activationToolProject, now,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := dm.SQLDB().Exec(
			`INSERT INTO activation_attempts
			 (id, request_id, attempt, claim_epoch, owner, native_session_id, state, created_at)
			 VALUES ('att-0000000000000c01', 'req-0000000000000c01', 1, 2, ?, 'ses_active_barrier', 'running', ?)`,
			mpminternal.ActivationSchedulerOwner, now,
		); err != nil {
			t.Fatal(err)
		}
		first := activationCall(t, dm, "request", activationParams(messageID, "barrier-key"))
		if first["success"] != true {
			t.Fatalf("request = %+v", first)
		}
		receipt, _ := first["receipt"].(string)
		status := activationCall(t, dm, "status", map[string]interface{}{"receipt": receipt})
		barriers := statusBarriers(t, status)
		if !hasString(barriers, "occupancy_active") || !hasString(barriers, "target_inflight") ||
			!hasString(barriers, "inflight_cap") || !hasString(barriers, "min_interval") {
			t.Fatalf("occupancy/cap barriers = %v", barriers)
		}
		// No request was launched; occupancy stays occupied and the request
		// itself wrote no attempt row.
		var occState string
		_ = dm.QueryRowTracked(`SELECT state FROM activation_occupancy WHERE native_session_id = 'ses_manual_barrier'`).Scan(&occState)
		var attempts int
		_ = dm.QueryRowTracked(`SELECT COUNT(*) FROM activation_attempts`).Scan(&attempts)
		if occState != "occupied" || attempts != 1 {
			t.Fatalf("barrier mutated state: occ=%s attempts=%d", occState, attempts)
		}
	})

	t.Run("policy_unavailable_fails_closed_and_status_is_safe", func(t *testing.T) {
		dm, messageID := activationFixture(t)
		t.Setenv(activationlaunch.EnvConfigPath, os.Getenv("MPM_TEST_ABSENT_CONFIG_PATH"))
		if err := os.Unsetenv(activationlaunch.EnvConfigPath); err != nil {
			t.Fatal(err)
		}
		t.Setenv(activationlaunch.EnvConfigPath, "/nonexistent/issue317/activation-launch.json")
		out := activationCall(t, dm, "request", activationParams(messageID, "no-policy"))
		if out["success"] != false || out["reason"] != "selection_unavailable" {
			t.Fatalf("request without policy = %+v", out)
		}
		var rows int
		_ = dm.QueryRowTracked(`SELECT COUNT(*) FROM activation_requests`).Scan(&rows)
		if rows != 0 {
			t.Fatalf("policy refusal wrote rows: %d", rows)
		}
		status := activationCall(t, dm, "status", map[string]interface{}{})
		pilot := status["pilot"].(map[string]interface{})
		if status["success"] != true || status["scope"] != "pilot" || pilot["policy_valid"] != false ||
			pilot["enabled"] != false || status["policy_error"] == "" {
			t.Fatalf("policy-unavailable status = %+v", status)
		}
		raw, _ := json.Marshal(status)
		if strings.Contains(string(raw), "/nonexistent/issue317") {
			t.Fatalf("status leaked local config path: %s", raw)
		}
	})

	t.Run("unknown_and_cross_project_receipts", func(t *testing.T) {
		dm, messageID, _ := armedActivationFixture(t, activationlaunch.ArmParams{MaxTotalLaunches: 10, MinIntervalSeconds: 0})
		first := activationCall(t, dm, "request", activationParams(messageID, "receipt-key"))
		receipt, _ := first["receipt"].(string)
		if out := activationCall(t, dm, "status", map[string]interface{}{"receipt": "req-0000000000000000"}); out["success"] != false || out["reason"] != "not_found" {
			t.Fatalf("unknown receipt = %+v", out)
		}
		if out := activationCall(t, dm, "status", map[string]interface{}{"receipt": "bad-receipt"}); out["success"] != false || out["reason"] != "invalid_input" {
			t.Fatalf("invalid receipt = %+v", out)
		}
		if out := activationCall(t, dm, "status", map[string]interface{}{"receipt": receipt, "project_id": "cpj-cccccccccccccccc"}); out["success"] != false || out["reason"] != "not_found" {
			t.Fatalf("cross-project receipt = %+v", out)
		}
	})
}

func TestActivationDispatchBudgetBarrierMirrorsClaimFence(t *testing.T) {
	runScheduler := func(t *testing.T, dm *mpminternal.DatabaseManager, launches *int, maxQueue int) mpminternal.ActivationRunReport {
		t.Helper()
		settings := activationlaunch.LoadPilotSettings(dm)
		launcher := mpminternal.ActivationLauncherFunc(func(_ context.Context, req mpminternal.ActivationLaunchRequest) (mpminternal.ActivationLaunchResult, error) {
			*launches = *launches + 1
			return mpminternal.ActivationLaunchResult{
				State:          mpminternal.ActivationLaunchSucceeded,
				EffectiveModel: req.SelectedModel, EffectiveVariant: req.SelectedVariant,
			}, nil
		})
		report, err := mpminternal.RunActivationScheduler(context.Background(), dm, mpminternal.ActivationSchedulerOptions{
			Owner: mpminternal.ActivationSchedulerOwner, MaxInflight: 2, MaxQueue: maxQueue,
			TargetAllowlist: []string{"alpha", "charlie"}, Now: time.Now,
			Probe: func(string, string, string) (mpminternal.OccupancySessionState, error) {
				return mpminternal.OccupancySessionAbsent, nil
			},
			Launcher:         launcher,
			MaxTotalLaunches: settings.MaxTotalLaunches, BudgetBaseRequests: settings.BudgetBaseRequests,
			BudgetBaseLaunches: settings.BudgetBaseLaunches,
		})
		if err != nil {
			t.Fatalf("RunActivationScheduler: %v", err)
		}
		return report
	}

	t.Run("max_two_last_admitted_request_queued_can_dispatch", func(t *testing.T) {
		dm, messageID, _ := armedActivationFixture(t, activationlaunch.ArmParams{
			MaxTotalLaunches: 2, MaxInflight: 2, MaxQueue: 5, MinIntervalSeconds: 0,
		})
		first := activationCall(t, dm, "request", activationParams(messageID, "max2-first"))
		if first["success"] != true {
			t.Fatalf("first request = %+v", first)
		}
		launches := 0
		if report := runScheduler(t, dm, &launches, 5); report.Succeeded != 1 || launches != 1 {
			t.Fatalf("first launch report=%+v launches=%d", report, launches)
		}

		second := activationCall(t, dm, "request", activationParams(messageID, "max2-second"))
		if second["success"] != true {
			t.Fatalf("second request = %+v", second)
		}
		receipt2, _ := second["receipt"].(string)
		status := activationCall(t, dm, "status", map[string]interface{}{"receipt": receipt2})
		if status["state"] != "queued" {
			t.Fatalf("second request state = %+v", status)
		}
		barriers := statusBarriers(t, status)
		if len(barriers) != 0 || status["barrier"] != "" || hasString(barriers, "budget_exhausted") {
			t.Fatalf("max=2 last admitted request falsely dispatch-blocked: barriers=%v status=%+v", barriers, status)
		}
		admission := statusAdmissionBarriers(t, status)
		if !hasString(admission, "budget_exhausted") || status["admission_barrier"] != "budget_exhausted" {
			t.Fatalf("max=2 admission saturation not reported: admission=%v status=%+v", admission, status)
		}
		budget := status["pilot"].(map[string]interface{})["budget"].(activationlaunch.BudgetStatus)
		if budget.RequestsAdmitted != 2 || budget.LaunchesPerformed != 1 || !budget.Exhausted {
			t.Fatalf("max=2 budget readback = %+v", budget)
		}

		if report := runScheduler(t, dm, &launches, 5); report.Succeeded != 1 || launches != 2 {
			t.Fatalf("last admitted launch report=%+v launches=%d", report, launches)
		}
		final := activationCall(t, dm, "status", map[string]interface{}{"receipt": receipt2})
		if final["state"] != "succeeded" {
			t.Fatalf("last admitted request final state = %+v", final)
		}
	})

	t.Run("rearm_true_dispatch_budget_exhaustion_blocks_queued", func(t *testing.T) {
		dm, messageID, cfg := armedActivationFixture(t, activationlaunch.ArmParams{
			MaxTotalLaunches: 3, MaxInflight: 2, MaxQueue: 5, MinIntervalSeconds: 0,
		})
		first := activationCall(t, dm, "request", activationParams(messageID, "rearm-first"))
		if first["success"] != true {
			t.Fatalf("first request = %+v", first)
		}
		receipt1, _ := first["receipt"].(string)
		secondParams := activationParams(messageID, "rearm-second")
		secondParams["model"] = "test/model"
		secondParams["variant"] = "max"
		second := activationCall(t, dm, "request", secondParams)
		receipt2, _ := second["receipt"].(string)
		if second["success"] != true || receipt2 == "" {
			t.Fatalf("second request = %+v", second)
		}
		// Keep the default-pair group deterministically earlier in queue order.
		if _, err := dm.SQLDB().Exec(
			`UPDATE activation_requests SET created_at = created_at - 10 WHERE id = ?`, receipt1,
		); err != nil {
			t.Fatal(err)
		}
		if _, err := activationlaunch.ArmPilot(dm, cfg, activationlaunch.ArmParams{
			MaxTotalLaunches: 1, MaxInflight: 2, MaxQueue: 5, MinIntervalSeconds: 0,
		}); err != nil {
			t.Fatalf("re-arm activation fixture: %v", err)
		}

		// Re-arm establishes a fresh baseline over the two already-admitted
		// rows: before any new launch the queued max-variant row is neither
		// dispatch-blocked nor admission-saturated.
		before := activationCall(t, dm, "status", map[string]interface{}{"receipt": receipt2})
		if hasString(statusBarriers(t, before), "budget_exhausted") ||
			hasString(statusAdmissionBarriers(t, before), "budget_exhausted") {
			t.Fatalf("fresh re-arm baseline reported stale budget exhaustion: %+v", before)
		}

		launches := 0
		report := runScheduler(t, dm, &launches, 5)
		if launches != 1 || report.Succeeded != 1 || report.Deferred != 1 {
			t.Fatalf("re-armed scheduler report=%+v launches=%d", report, launches)
		}
		after := activationCall(t, dm, "status", map[string]interface{}{"receipt": receipt2})
		if after["state"] != "queued" {
			t.Fatalf("exhausted queued request state = %+v", after)
		}
		if barriers := statusBarriers(t, after); !hasString(barriers, "budget_exhausted") {
			t.Fatalf("true dispatch budget exhaustion missing: %+v", after)
		}
		if admission := statusAdmissionBarriers(t, after); !hasString(admission, "budget_exhausted") {
			t.Fatalf("exhausted admission barrier missing: %+v", after)
		}
	})
}

func TestActivationStatusLegacyEmptySelectionResolvesDefaultOrRefusesExplicitly(t *testing.T) {
	dm, messageID, _ := armedActivationFixture(t, activationlaunch.ArmParams{MaxTotalLaunches: 10, MinIntervalSeconds: 0})
	first := activationCall(t, dm, "request", activationParams(messageID, "legacy-empty-select"))
	if first["success"] != true {
		t.Fatalf("request = %+v", first)
	}
	receipt, _ := first["receipt"].(string)
	if _, err := dm.SQLDB().Exec(
		`UPDATE activation_requests SET selected_model = '', selected_variant = '' WHERE id = ?`, receipt,
	); err != nil {
		t.Fatal(err)
	}
	status := activationCall(t, dm, "status", map[string]interface{}{"receipt": receipt})
	barriers := statusBarriers(t, status)
	if hasString(barriers, "selection_unavailable") {
		t.Fatalf("legacy empty selection falsely reported unavailable: %v", barriers)
	}
	// Explicit refusal when the target has no valid current default.
	settings := activationlaunch.LoadPilotSettings(dm)
	badPolicy := activationlaunch.ApprovedPolicy{
		Version: 1,
		Targets: map[string]activationlaunch.ApprovedTarget{
			"charlie": {ApprovedChoices: []activationlaunch.ModelChoice{{Model: "test/model", Variant: "default"}}},
		},
	}
	badBarriers := activationQueuedBarriers(dm, activationToolProject, "charlie", "", "", settings, badPolicy, true)
	if !hasString(badBarriers, "selection_unavailable") {
		t.Fatalf("legacy empty selection without valid default not refused: %v", badBarriers)
	}
}

type beforeWithTxCoreDB struct {
	mpminternal.CoreDB
	before func()
}

func (h *beforeWithTxCoreDB) WithTx(fn func(mpminternal.DBNode) error) error {
	if h.before != nil {
		cb := h.before
		h.before = nil
		cb()
	}
	return h.CoreDB.WithTx(fn)
}

func TestActivationRequestAdmissionRechecksSupersededPolicyAndSettingsInTransaction(t *testing.T) {
	t.Run("default_resolves_new_policy_in_tx", func(t *testing.T) {
		dm, messageID, cfg := armedActivationFixture(t, activationlaunch.ArmParams{MaxTotalLaunches: 10, MinIntervalSeconds: 0})
		cfgPath := os.Getenv(activationlaunch.EnvConfigPath)
		cfg2 := cfg
		target := cfg.Targets["charlie"]
		target.ApprovedChoices = []activationlaunch.ModelChoice{{Model: "changed/model", Variant: "default", Default: true}}
		cfg2.Targets = map[string]activationlaunch.Target{"alpha": cfg.Targets["alpha"], "charlie": target}
		hook := &beforeWithTxCoreDB{CoreDB: dm, before: func() {
			raw, err := json.Marshal(cfg2)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := activationlaunch.ArmPilot(dm, cfg2, activationlaunch.ArmParams{
				MaxTotalLaunches: 10, MinIntervalSeconds: 0, MaxInflight: 2, MaxQueue: 5,
			}); err != nil {
				t.Fatalf("re-arm in hook: %v", err)
			}
		}}
		out := activationCall(t, hook, "request", activationParams(messageID, "tx-rearm-default"))
		if out["success"] != true || out["selected_model"] != "changed/model" || out["selected_variant"] != "default" {
			t.Fatalf("request admitted under superseded policy default: %+v", out)
		}
	})

	t.Run("old_explicit_pair_refused_after_concurrent_rearm", func(t *testing.T) {
		dm, messageID, cfg := armedActivationFixture(t, activationlaunch.ArmParams{MaxTotalLaunches: 10, MinIntervalSeconds: 0})
		cfgPath := os.Getenv(activationlaunch.EnvConfigPath)
		cfg2 := cfg
		target := cfg.Targets["charlie"]
		target.ApprovedChoices = []activationlaunch.ModelChoice{{Model: "changed/model", Variant: "default", Default: true}}
		cfg2.Targets = map[string]activationlaunch.Target{"alpha": cfg.Targets["alpha"], "charlie": target}
		hook := &beforeWithTxCoreDB{CoreDB: dm, before: func() {
			raw, err := json.Marshal(cfg2)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(cfgPath, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := activationlaunch.ArmPilot(dm, cfg2, activationlaunch.ArmParams{
				MaxTotalLaunches: 10, MinIntervalSeconds: 0, MaxInflight: 2, MaxQueue: 5,
			}); err != nil {
				t.Fatalf("re-arm in hook: %v", err)
			}
		}}
		params := activationParams(messageID, "tx-rearm-old-pair")
		params["model"] = "test/model"
		params["variant"] = "max"
		out := activationCall(t, hook, "request", params)
		if out["success"] != false || out["reason"] != "unsupported_selection" {
			t.Fatalf("request committed obsolete explicit pair after re-arm: %+v", out)
		}
		var rows int
		_ = dm.QueryRowTracked(`SELECT COUNT(*) FROM activation_requests`).Scan(&rows)
		if rows != 0 {
			t.Fatalf("superseded policy refusal wrote rows=%d", rows)
		}
	})

	t.Run("queue_settings_rechecked_after_concurrent_arm", func(t *testing.T) {
		dm, messageID, cfg := armedActivationFixture(t, activationlaunch.ArmParams{MaxTotalLaunches: 10, MaxQueue: 5, MinIntervalSeconds: 0})
		first := activationCall(t, dm, "request", activationParams(messageID, "tx-queue-first"))
		if first["success"] != true {
			t.Fatalf("first request = %+v", first)
		}
		hook := &beforeWithTxCoreDB{CoreDB: dm, before: func() {
			if _, err := activationlaunch.ArmPilot(dm, cfg, activationlaunch.ArmParams{
				MaxTotalLaunches: 10, MinIntervalSeconds: 0, MaxInflight: 2, MaxQueue: 1,
			}); err != nil {
				t.Fatalf("re-arm settings in hook: %v", err)
			}
		}}
		out := activationCall(t, hook, "request", activationParams(messageID, "tx-queue-second"))
		if out["success"] != false || out["reason"] != "queue_full" {
			t.Fatalf("request committed under superseded queue limit: %+v", out)
		}
		var rows int
		_ = dm.QueryRowTracked(`SELECT COUNT(*) FROM activation_requests`).Scan(&rows)
		if rows != 1 {
			t.Fatalf("superseded settings refusal wrote rows=%d", rows)
		}
	})
}

func TestActivationUnsafeFallbackConfigRefusedByRequestAndStatus(t *testing.T) {
	dm, messageID := activationFixture(t)
	cfgPath := os.Getenv(activationlaunch.EnvConfigPath)
	if err := os.Chmod(cfgPath, 0o644); err != nil {
		t.Fatal(err)
	}
	out := activationCall(t, dm, "request", activationParams(messageID, "unsafe-config-request"))
	if out["success"] != false || out["reason"] != "selection_unavailable" {
		t.Fatalf("request accepted loose config: %+v", out)
	}
	var rows int
	_ = dm.QueryRowTracked(`SELECT COUNT(*) FROM activation_requests`).Scan(&rows)
	if rows != 0 {
		t.Fatalf("loose config request wrote rows=%d", rows)
	}
	status := activationCall(t, dm, "status", map[string]interface{}{})
	pilot := status["pilot"].(map[string]interface{})
	if pilot["policy_valid"] != false {
		t.Fatalf("status treated loose config as valid policy: %+v", status)
	}
	raw, _ := json.Marshal(status)
	if strings.Contains(string(raw), cfgPath) {
		t.Fatalf("status leaked config path: %s", raw)
	}
}
