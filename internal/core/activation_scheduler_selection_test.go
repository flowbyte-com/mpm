package internal

import (
	"context"
	"strings"
	"testing"
	"time"
)

func setActivationSelection(t *testing.T, dm CoreDB, reqID, reqModel, reqVariant, selModel, selVariant string) {
	t.Helper()
	if _, err := dm.SQLDB().Exec(
		`UPDATE activation_requests
		    SET requested_model = ?, requested_variant = ?, selected_model = ?, selected_variant = ?
		  WHERE id = ?`,
		reqModel, reqVariant, selModel, selVariant, reqID,
	); err != nil {
		t.Fatal(err)
	}
}

func TestActivationSchedulerSelectionGroupsPersistenceAndEffective(t *testing.T) {
	f := newOrientFixture(t)
	seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"charlie": "charlie"})
	now := time.Unix(2_000_000_000, 0)
	defaultReq := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-5)
	setActivationSelection(t, f.dm, defaultReq.ID, "", "", "test/model", "default")
	maxA := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-4)
	setActivationSelection(t, f.dm, maxA.ID, "test/model", "max", "test/model", "max")
	maxB := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-3)
	setActivationSelection(t, f.dm, maxB.ID, "test/model", "max", "test/model", "max")

	launcher := &recordingActivationLauncher{}
	launcher.fn = func(req ActivationLaunchRequest) (ActivationLaunchResult, error) {
		return ActivationLaunchResult{
			State:          ActivationLaunchSucceeded,
			EffectiveModel: req.SelectedModel, EffectiveVariant: req.SelectedVariant,
		}, nil
	}
	opts := activationTestOptions(launcher, now)
	opts.MaxInflight = 5
	opts.SelectionResolver = func(target, reqModel, reqVariant string) (string, string, error) {
		if reqModel == "test/model" && (reqVariant == "default" || reqVariant == "max") {
			return reqModel, reqVariant, nil
		}
		if reqModel == "" && reqVariant == "" {
			return "test/model", "default", nil
		}
		return "", "", context.Canceled
	}
	report, err := RunActivationScheduler(context.Background(), f.dm, opts)
	if err != nil {
		t.Fatal(err)
	}
	if report.Succeeded != 2 || launcher.callCount() != 2 {
		t.Fatalf("selection grouping calls=%d report=%+v", launcher.callCount(), report)
	}
	bySelection := map[string]int{}
	for _, call := range launcher.callList() {
		bySelection[call.SelectedModel+"#"+call.SelectedVariant] += len(call.RequestIDs)
	}
	if bySelection["test/model#default"] != 1 || bySelection["test/model#max"] != 2 {
		t.Fatalf("selection group membership = %+v", bySelection)
	}
	for _, reqID := range []string{defaultReq.ID, maxA.ID, maxB.ID} {
		var reqSelM, reqSelV, reqEffM, reqEffV string
		if err := f.dm.SQLDB().QueryRow(
			`SELECT selected_model, selected_variant, effective_model, effective_variant
			   FROM activation_requests WHERE id = ?`, reqID,
		).Scan(&reqSelM, &reqSelV, &reqEffM, &reqEffV); err != nil {
			t.Fatal(err)
		}
		if reqSelM != reqEffM || reqSelV != reqEffV || reqEffM != "test/model" {
			t.Fatalf("request %s selection/effective = %q/%q then %q/%q", reqID, reqSelM, reqSelV, reqEffM, reqEffV)
		}
		var attSelM, attSelV, attEffM, attEffV string
		if err := f.dm.SQLDB().QueryRow(
			`SELECT selected_model, selected_variant, effective_model, effective_variant
			   FROM activation_attempts WHERE request_id = ?`, reqID,
		).Scan(&attSelM, &attSelV, &attEffM, &attEffV); err != nil {
			t.Fatal(err)
		}
		if attSelM != reqSelM || attSelV != reqSelV || attEffM != reqEffM || attEffV != reqEffV {
			t.Fatalf("attempt selection/effective mismatch for %s: %q/%q %q/%q", reqID, attSelM, attSelV, attEffM, attEffV)
		}
	}
}

func TestActivationSchedulerLegacyEmptySelectionResolvesDefault(t *testing.T) {
	f := newOrientFixture(t)
	seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"charlie": "charlie"})
	now := time.Unix(2_000_000_000, 0)
	req := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-1)
	launcher := &recordingActivationLauncher{result: ActivationLaunchResult{
		State: ActivationLaunchSucceeded, EffectiveModel: "test/model", EffectiveVariant: "default",
	}}
	opts := activationTestOptions(launcher, now)
	var gotModel, gotVariant string
	opts.SelectionResolver = func(target, reqModel, reqVariant string) (string, string, error) {
		gotModel, gotVariant = reqModel, reqVariant
		return "test/model", "default", nil
	}
	if _, err := RunActivationScheduler(context.Background(), f.dm, opts); err != nil {
		t.Fatal(err)
	}
	calls := launcher.callList()
	if len(calls) != 1 || calls[0].SelectedModel != "test/model" || calls[0].SelectedVariant != "default" {
		t.Fatalf("legacy selection resolution: calls=%+v got=%s#%s", calls, gotModel, gotVariant)
	}
	if gotModel != "" || gotVariant != "" {
		t.Fatalf("legacy group resolver should receive empty persisted selection, got %q/%q", gotModel, gotVariant)
	}
	var selM, selV string
	if err := f.dm.SQLDB().QueryRow(
		`SELECT selected_model, selected_variant FROM activation_requests WHERE id = ?`, req.ID,
	).Scan(&selM, &selV); err != nil {
		t.Fatal(err)
	}
	if selM != "test/model" || selV != "default" {
		t.Fatalf("legacy row selected = %q/%q, want resolved default persisted", selM, selV)
	}
}

func TestActivationSchedulerSelectionUnavailableOnPolicyChange(t *testing.T) {
	f := newOrientFixture(t)
	seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"charlie": "charlie"})
	now := time.Unix(2_000_000_000, 0)
	req := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-1)
	setActivationSelection(t, f.dm, req.ID, "test/model", "high", "test/model", "high")
	launcher := &recordingActivationLauncher{result: ActivationLaunchResult{State: ActivationLaunchSucceeded}}
	opts := activationTestOptions(launcher, now)
	opts.SelectionResolver = func(target, reqModel, reqVariant string) (string, string, error) {
		return "", "", context.Canceled
	}
	report, err := RunActivationScheduler(context.Background(), f.dm, opts)
	if err != nil {
		t.Fatal(err)
	}
	if launcher.callCount() != 0 || report.Unavailable != 1 {
		t.Fatalf("policy change launched=%d report=%+v", launcher.callCount(), report)
	}
	if len(report.Outcomes) != 1 || report.Outcomes[0].Reason != ActivationReasonSelectionUnavailable {
		t.Fatalf("outcomes = %+v", report.Outcomes)
	}
	var reqState string
	if err := f.dm.SQLDB().QueryRow(`SELECT state FROM activation_requests WHERE id = ?`, req.ID).Scan(&reqState); err != nil {
		t.Fatal(err)
	}
	var attempts int
	if err := f.dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM activation_attempts`).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if reqState != ActivationStateUnavailable || attempts != 0 {
		t.Fatalf("stale selection state=%s attempts=%d", reqState, attempts)
	}
}

func TestActivationSchedulerLifetimeBudgetBound(t *testing.T) {
	f := newOrientFixture(t)
	seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"alpha": "alpha", "charlie": "charlie"})
	now := time.Unix(2_000_000_000, 0)
	seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-2)
	launcher := &recordingActivationLauncher{result: ActivationLaunchResult{
		State: ActivationLaunchSucceeded, EffectiveModel: "test/model", EffectiveVariant: "default",
	}}
	opts := activationTestOptions(launcher, now)
	opts.MaxInflight = 5
	opts.MaxTotalLaunches = 1
	opts.BudgetBaseRequests = 0
	opts.BudgetBaseLaunches = 0
	if _, err := RunActivationScheduler(context.Background(), f.dm, opts); err != nil {
		t.Fatal(err)
	}
	if launcher.callCount() != 1 {
		t.Fatalf("first budgeted launch calls=%d", launcher.callCount())
	}
	seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-1)
	report, err := RunActivationScheduler(context.Background(), f.dm, opts)
	if err != nil {
		t.Fatal(err)
	}
	if launcher.callCount() != 1 {
		t.Fatalf("budget permit launched beyond cap: calls=%d", launcher.callCount())
	}
	foundBudget := false
	for _, o := range report.Outcomes {
		if o.Reason == ActivationReasonBudgetExhausted {
			foundBudget = true
		}
	}
	if !foundBudget || report.Deferred == 0 {
		t.Fatalf("budget exhaustion not reported honestly: report=%+v", report)
	}
	var queued int
	if err := f.dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM activation_requests WHERE state = 'queued'`).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 1 {
		t.Fatalf("deferred request not left queued: %d", queued)
	}
	var attempts int
	if err := f.dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM activation_attempts`).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 {
		t.Fatalf("budget refusal wrote attempts: %d", attempts)
	}
}

func TestActivationSchedulerSelectionGroupsDoNotCrossCoalesce(t *testing.T) {
	f := newOrientFixture(t)
	seedActivationTestProject(t, f.dm, orientProjA, map[string]string{"charlie": "charlie"})
	now := time.Unix(2_000_000_000, 0)
	a := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-2)
	setActivationSelection(t, f.dm, a.ID, "test/model", "default", "test/model", "default")
	b := seedActivationTestRequest(t, f.dm, orientProjA, "charlie", now.Unix()-1)
	setActivationSelection(t, f.dm, b.ID, "test/model", "max", "test/model", "max")
	var seen []string
	launcher := &recordingActivationLauncher{}
	launcher.fn = func(req ActivationLaunchRequest) (ActivationLaunchResult, error) {
		seen = append(seen, strings.Join(req.RequestIDs, ","))
		return ActivationLaunchResult{State: ActivationLaunchSucceeded, EffectiveModel: req.SelectedModel, EffectiveVariant: req.SelectedVariant}, nil
	}
	opts := activationTestOptions(launcher, now)
	opts.MaxInflight = 5
	if _, err := RunActivationScheduler(context.Background(), f.dm, opts); err != nil {
		t.Fatal(err)
	}
	if launcher.callCount() != 2 {
		t.Fatalf("cross-pair coalescing occurred: calls=%v seen=%v", launcher.callCount(), seen)
	}
}
