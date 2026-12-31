package dashboard

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	core "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/assignment"
	"github.com/flowbyte-com/mpm/internal/activationmonitor"
)

const testProject = "cpj-feedfeedfeedfeed"

func seedProject(t *testing.T, dm core.CoreDB) {
	t.Helper()
	if _, err := dm.SQLDB().Exec(`INSERT INTO projects (id, created_by) VALUES (?, 'test')`, testProject); err != nil {
		t.Fatalf("seed project: %v", err)
	}
}

func seedActivation(t *testing.T, dm core.CoreDB, idSuffix int, target, reqState, attState, session, model, variant string, createdAt int64) {
	t.Helper()
	reqID := fmt.Sprintf("req-%016x", idSuffix)
	attID := fmt.Sprintf("att-%016x", idSuffix)
	msgID := fmt.Sprintf("msg-%016x", idSuffix+0x1000)
	if _, err := dm.SQLDB().Exec(
		`INSERT INTO activation_requests
		 (id, project_id, requester, target, message_id, reason, idempotency_key,
		  state, epoch, created_at, requested_model, requested_variant, selected_model, selected_variant)
		 VALUES (?, ?, 'omega', ?, ?, 'test fixture', ?, ?, 1, ?, ?, ?, ?, ?)`,
		reqID, testProject, target, msgID, fmt.Sprintf("key-%d", idSuffix), reqState,
		createdAt, model, variant, model, variant); err != nil {
		t.Fatalf("seed request: %v", err)
	}
	if attState == "" {
		return
	}
	if _, err := dm.SQLDB().Exec(
		`INSERT INTO activation_attempts
		 (id, request_id, attempt, claim_epoch, owner, native_session_id, state, created_at,
		  selected_model, selected_variant, effective_model, effective_variant)
		 VALUES (?, ?, 1, 1, 'mpm-scheduler', ?, ?, ?, ?, ?, ?, ?)`,
		attID, reqID, session, attState, createdAt, model, variant, model, variant); err != nil {
		t.Fatalf("seed attempt: %v", err)
	}
}

func seedMessage(t *testing.T, dm core.CoreDB, idHex, sender, recipient, subject, body string, createdAt int64, readAt, ackAt sql.NullInt64) string {
	t.Helper()
	id := "msg-" + idHex
	var readBy, ackBy interface{}
	if readAt.Valid {
		readBy = recipient
	}
	if ackAt.Valid {
		ackBy = recipient
	}
	if _, err := dm.SQLDB().Exec(
		`INSERT INTO pigeonhole_messages
		 (id, project_id, sender, recipient, subject, body, idempotency_key, created_at,
		  read_at, read_by, acknowledged_at, acknowledged_by)
		 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, testProject, sender, recipient, subject, body, "idem-"+idHex, createdAt,
		nullableInt(readAt), readBy, nullableInt(ackAt), ackBy); err != nil {
		t.Fatalf("seed message %s: %v", id, err)
	}
	return id
}

func nullableInt(v sql.NullInt64) interface{} {
	if v.Valid {
		return v.Int64
	}
	return nil
}

func seedArmedPilot(t *testing.T, dm core.CoreDB, maxLaunches int64, maxInflight int) {
	t.Helper()
	vals := map[string]string{
		"activation.enabled":              "1",
		"activation.max_inflight":         fmt.Sprintf("%d", maxInflight),
		"activation.min_interval_seconds": "60",
		"activation.max_queue":            "5",
		"activation.max_total_launches":   fmt.Sprintf("%d", maxLaunches),
		"activation.budget_base_requests": "0",
		"activation.budget_base_launches": "0",
		"activation.armed_at":             "1700000000",
	}
	for k, v := range vals {
		if _, err := dm.SQLDB().Exec(
			`INSERT INTO system_config (key, raw_json, content_hash) VALUES (?, ?, '')
			 ON CONFLICT(key) DO UPDATE SET raw_json = excluded.raw_json`,
			k, v); err != nil {
			t.Fatalf("seed config %s: %v", k, err)
		}
	}
}

func writeSchedulerState(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "scheduler.state")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatalf("write scheduler state: %v", err)
	}
	return path
}

func healthyGateway() GatewayView {
	return GatewayView{
		Status:            StateHealthy,
		Service:           GatewayServiceActive,
		Connectivity:      GatewayConnectivityConnected,
		Readiness:         GatewayReadinessReady,
		HealthObservation: "observed",
	}
}

func TestCollectorBuildsFullReadOnlySnapshotAndRedacts(t *testing.T) {
	dm := core.NewTestDM(t)
	seedProject(t, dm)
	now := time.Unix(1_800_000_000, 0).UTC()
	seedActivation(t, dm, 1, "alpha", "queued", "", "", "provider/queued", "default", now.Unix()-30)
	seedArmedPilot(t, dm, 3, 2)

	secret := "sk-dashboard-secret-1234567890"
	store := assignment.NewStore(dm)
	if _, _, err := store.CreateRoot(assignment.NewLocalOperatorAuthority("operator"), assignment.CreateRootParams{
		ProjectID:           testProject,
		Title:               "assignment " + secret,
		Objective:           "objective " + secret,
		Recipient:           "alpha",
		IdempotencyKey:      "dash-root-1",
		PermittedOperations: []string{"read"},
		EligibleRecipients:  []string{"alpha"},
		MaxDepth:            1,
		MaxTasks:            2,
		MaxConcurrency:      1,
		MaxResourceUnits:    1,
	}); err != nil {
		t.Fatalf("create root assignment: %v", err)
	}

	fromOmega := seedMessage(t, dm, "1111111111111111", "omega", "alpha",
		"commission "+secret, "top secret body "+secret, now.Unix()-20, sql.NullInt64{}, sql.NullInt64{})
	toOmega := seedMessage(t, dm, "2222222222222222", "alpha", "omega",
		"report "+secret, "report body "+secret, now.Unix()-10, sql.NullInt64{Int64: now.Unix() - 5, Valid: true}, sql.NullInt64{})
	acked := seedMessage(t, dm, "3333333333333333", "omega", "alpha",
		"acked "+secret, "acked body "+secret, now.Unix()-5, sql.NullInt64{Int64: now.Unix() - 4, Valid: true}, sql.NullInt64{Int64: now.Unix() - 3, Valid: true})
	_ = acked

	beforeRows := snapshotPigeonhole(t, dm)
	statePath := writeSchedulerState(t, fmt.Sprintf(`{"last_tick_unix":%d,"process_started_unix":%d,"tick_count":7,"pid":42,"last_status":"ok","last_error":""}`, now.Unix()-5, now.Unix()-600))

	active := activationmonitor.SessionView{
		AttemptID: "att-0000000000000002", RequestID: "req-0000000000000002",
		ProjectID: testProject, Agent: "alpha", Model: "provider/model-a", ModelVariant: "max",
		NativeSessionID: "ses_active", State: "running", RequestState: "running",
		StartedAt: now.Unix() - 90, Elapsed: "1m30s", ElapsedSeconds: 90,
		MessageID: "msg-00000000000000aa",
	}
	failed := activationmonitor.SessionView{
		AttemptID: "att-0000000000000003", RequestID: "req-0000000000000003",
		ProjectID: testProject, Agent: "beta", Model: "provider/model-b", ModelVariant: "default",
		NativeSessionID: "ses_failed", State: "failed", RequestState: "failed",
		Elapsed: "not recorded", ElapsedStatus: "completion_time_not_recorded",
		CompletionScope: "native_session_outcome_only", CommissionedWorkVerified: false,
	}
	outcome := "failed"
	failed.TerminalOutcome = &outcome
	failed.Watchdog = activationmonitor.SessionWatchdogView{
		TerminalClass:   "generic_failure",
		TimeoutStatus:   "unavailable",
		TimeoutEvidence: "producer_does_not_record_timeout_evidence",
		ReplyStatus:     "missing_reply",
	}
	update := &activationmonitor.Update{
		Snapshot: activationmonitor.Snapshot{
			GeneratedAt:        now.Unix(),
			GeneratedAtRFC3339: now.Format(time.RFC3339),
			ActiveSessions:     []activationmonitor.SessionView{active},
			RecentSessions:     []activationmonitor.SessionView{failed},
			RecentAgentReports: []activationmonitor.AgentReportView{},
		},
	}

	collector := NewCollector(CollectorOptions{
		Now:                func() time.Time { return now },
		DB:                 dm,
		SchedulerStatePath: statePath,
		GatewayStatus: func(context.Context) GatewayView {
			v := healthyGateway()
			v.HealthState = "observed_connected"
			v.HealthObservation = "observed Bearer " + secret
			v.HealthObservationReason = "fresh Bearer " + secret
			v.HealthObservationSource = "tunnel_health"
			v.HealthObservedAt = "2026-12-31T17:40:36Z"
			v.HealthRemediation = "password=" + secret
			return v
		},
		ObserverLockState: func(string) (bool, error) { return true, nil },
		ObserverDBPath:    "test.db",
	})
	snap := collector.Build(context.Background(), MonitorInput{Update: update})

	if snap.Gateway.Status != StateHealthy || snap.Gateway.Readiness != GatewayReadinessReady {
		t.Fatalf("gateway = %+v", snap.Gateway)
	}
	if strings.Contains(snap.Gateway.HealthObservation, secret) || !strings.Contains(snap.Gateway.HealthObservation, "REDACTED") {
		t.Fatalf("gateway observation not redacted: %q", snap.Gateway.HealthObservation)
	}
	for _, got := range []string{snap.Gateway.HealthObservationReason, snap.Gateway.HealthRemediation} {
		if strings.Contains(got, secret) || !strings.Contains(got, "REDACTED") {
			t.Fatalf("gateway observation detail not redacted: %q", got)
		}
	}
	if snap.Gateway.HealthState != "observed_connected" || snap.Gateway.HealthObservationSource != "tunnel_health" {
		t.Fatalf("gateway health metadata = %+v", snap.Gateway)
	}
	if snap.Scheduler.Status != StateHealthy || snap.Scheduler.LastTickAgeSeconds != 5 {
		t.Fatalf("scheduler = %+v", snap.Scheduler)
	}
	if snap.ActivationMonitor.Status != StateHealthy || snap.ActivationMonitor.BackgroundObserver != ObserverActive {
		t.Fatalf("monitor health = %+v", snap.ActivationMonitor)
	}
	if snap.RunningAgents.Status != StateHealthy || snap.RunningAgents.Count != 1 {
		t.Fatalf("running agents = %+v", snap.RunningAgents)
	}
	if snap.RunningAgents.Items[0].Elapsed != "1m30s" {
		t.Fatalf("running elapsed = %q", snap.RunningAgents.Items[0].Elapsed)
	}
	if snap.CurrentAssignments.Status != StateHealthy || snap.CurrentAssignments.Count != 1 {
		t.Fatalf("assignments = %+v", snap.CurrentAssignments)
	}
	if strings.Contains(snap.CurrentAssignments.Items[0].Title, secret) {
		t.Fatalf("assignment title leaked secret: %q", snap.CurrentAssignments.Items[0].Title)
	}
	if snap.QueuedActivations.Status != StateHealthy || snap.QueuedActivations.Count != 1 {
		t.Fatalf("queued = %+v", snap.QueuedActivations)
	}
	if snap.ActivationBudget.Status != StateHealthy || snap.ActivationBudget.MaxTotalLaunches != 3 ||
		snap.ActivationBudget.Remaining != 2 || snap.ActivationBudget.Used != 1 || snap.ActivationBudget.MaxInflight != 2 ||
		snap.ActivationBudget.ActiveSessions != 1 || snap.ActivationBudget.ConcurrencyUtilizationPct != 50 {
		t.Fatalf("budget = %+v", snap.ActivationBudget)
	}
	if snap.RecentSessions.Status != StateHealthy || snap.RecentSessions.Count != 1 {
		t.Fatalf("recent = %+v", snap.RecentSessions)
	}
	rs := snap.RecentSessions.Items[0]
	if !strings.Contains(rs.FailureReason, "terminal_class=generic_failure") ||
		!strings.Contains(rs.FailureReason, "timeout_evidence=producer_does_not_record_timeout_evidence") {
		t.Fatalf("failure reason = %q", rs.FailureReason)
	}
	if snap.OmegaCorrespondence.Status != StateHealthy || snap.OmegaCorrespondence.Outstanding != 2 || len(snap.OmegaCorrespondence.Items) != 2 {
		t.Fatalf("omega correspondence = %+v", snap.OmegaCorrespondence)
	}
	itemsByID := map[string]OmegaMessageView{}
	for _, m := range snap.OmegaCorrespondence.Items {
		itemsByID[m.ID] = m
	}
	if itemsByID[fromOmega].Direction != "from_omega" || itemsByID[fromOmega].Read {
		t.Fatalf("from omega item = %+v", itemsByID[fromOmega])
	}
	if itemsByID[toOmega].Direction != "to_omega" || !itemsByID[toOmega].Read || itemsByID[toOmega].Acked {
		t.Fatalf("to omega item = %+v", itemsByID[toOmega])
	}
	for _, m := range snap.OmegaCorrespondence.Items {
		if m.ID == acked {
			t.Fatalf("acknowledged message appeared as outstanding")
		}
	}

	var jsonBuf bytes.Buffer
	if err := RenderJSON(&jsonBuf, snap); err != nil {
		t.Fatalf("RenderJSON: %v", err)
	}
	human := RenderSnapshot(snap, 0, 0)
	for _, out := range []string{jsonBuf.String(), human} {
		if strings.Contains(out, secret) || strings.Contains(out, "top secret body") || strings.Contains(out, "report body") {
			t.Fatalf("output leaked sensitive content: %s", out)
		}
		if strings.Contains(out, "\x1b[") {
			t.Fatalf("output contains ANSI escape: %s", out)
		}
	}
	var decoded Snapshot
	if err := json.Unmarshal(jsonBuf.Bytes(), &decoded); err != nil {
		t.Fatalf("decode JSON: %v", err)
	}
	if decoded.Command != "dashboard" || !decoded.ReadOnly || !decoded.Success {
		t.Fatalf("JSON envelope = %+v", decoded)
	}
	if after := snapshotPigeonhole(t, dm); after != beforeRows {
		t.Fatalf("collector consumed or acknowledged correspondence:\nbefore=%s\nafter=%s", beforeRows, after)
	}
}

func snapshotPigeonhole(t *testing.T, dm core.CoreDB) string {
	t.Helper()
	rows, err := dm.SQLDB().Query(`SELECT id, COALESCE(read_at,0), COALESCE(acknowledged_at,0) FROM pigeonhole_messages ORDER BY id`)
	if err != nil {
		t.Fatalf("snapshot pigeonhole: %v", err)
	}
	defer rows.Close()
	var b strings.Builder
	for rows.Next() {
		var id string
		var readAt, ackAt int64
		if err := rows.Scan(&id, &readAt, &ackAt); err != nil {
			t.Fatalf("scan pigeonhole: %v", err)
		}
		fmt.Fprintf(&b, "%s:%d:%d;", id, readAt, ackAt)
	}
	return b.String()
}

func TestCollectorDistinguishesComponentStates(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	openErr := func() (core.CoreDB, error) {
		return nil, errors.New("database refused token=supersecretvalue")
	}

	// Gateway unavailable vs scheduler corrupt unknown vs scheduler missing inactive.
	missingPath := filepath.Join(t.TempDir(), "missing.state")
	corruptPath := writeSchedulerState(t, "not json {{{")
	stalePath := writeSchedulerState(t, fmt.Sprintf(`{"last_tick_unix":%d,"process_started_unix":%d,"last_status":"ok"}`, now.Unix()-901, now.Unix()-2000))
	errorPath := writeSchedulerState(t, fmt.Sprintf(`{"last_tick_unix":%d,"process_started_unix":%d,"last_status":"error","last_error":"disk full"}`, now.Unix()-5, now.Unix()-100))

	cases := []struct {
		name    string
		opts    CollectorOptions
		wantGW  State
		wantSch State
	}{
		{
			name: "unavailable and inactive",
			opts: CollectorOptions{
				Now:                func() time.Time { return now },
				OpenDB:             openErr,
				SchedulerStatePath: missingPath,
				GatewayStatus: func(context.Context) GatewayView {
					return GatewayView{Status: StateUnavailable, Service: GatewayServiceUnavailable,
						Connectivity: GatewayConnectivityUnavailable, Readiness: GatewayReadinessUnavailable,
						Detail: "not installed"}
				},
				ObserverLockState: func(string) (bool, error) { return false, nil },
				ObserverDBPath:    "test.db",
			},
			wantGW:  StateUnavailable,
			wantSch: StateInactive,
		},
		{
			name: "unknown scheduler",
			opts: CollectorOptions{
				Now:                func() time.Time { return now },
				OpenDB:             openErr,
				SchedulerStatePath: corruptPath,
				GatewayStatus: func(context.Context) GatewayView {
					return GatewayView{Status: StateUnknown, Service: GatewayServiceUnknown,
						Connectivity: GatewayConnectivityUnknown, Readiness: GatewayReadinessUnknown}
				},
				ObserverLockState: func(string) (bool, error) { return false, nil },
				ObserverDBPath:    "test.db",
			},
			wantGW:  StateUnknown,
			wantSch: StateUnknown,
		},
		{
			name: "unhealthy scheduler stale",
			opts: CollectorOptions{
				Now:                func() time.Time { return now },
				OpenDB:             openErr,
				SchedulerStatePath: stalePath,
				GatewayStatus: func(context.Context) GatewayView {
					return GatewayView{Status: StateUnhealthy, Service: GatewayServiceFailed,
						Connectivity: GatewayConnectivityUnknown, Readiness: GatewayReadinessUnknown}
				},
				ObserverLockState: func(string) (bool, error) { return false, nil },
				ObserverDBPath:    "test.db",
			},
			wantGW:  StateUnhealthy,
			wantSch: StateUnhealthy,
		},
		{
			name: "unhealthy scheduler error",
			opts: CollectorOptions{
				Now:                func() time.Time { return now },
				OpenDB:             openErr,
				SchedulerStatePath: errorPath,
				GatewayStatus: func(context.Context) GatewayView {
					return healthyGateway()
				},
				ObserverLockState: func(string) (bool, error) { return false, nil },
				ObserverDBPath:    "test.db",
			},
			wantGW:  StateHealthy,
			wantSch: StateUnhealthy,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snap := NewCollector(tc.opts).Build(context.Background(), MonitorInput{Err: errors.New("database refused token=supersecretvalue")})
			if snap.Gateway.Status != tc.wantGW {
				t.Fatalf("gateway status = %s, want %s", snap.Gateway.Status, tc.wantGW)
			}
			if snap.Scheduler.Status != tc.wantSch {
				t.Fatalf("scheduler status = %s, want %s", snap.Scheduler.Status, tc.wantSch)
			}
			if snap.ActivationMonitor.Status != StateUnavailable {
				t.Fatalf("monitor status = %s, want unavailable", snap.ActivationMonitor.Status)
			}
			if snap.ActivationMonitor.BackgroundObserver != ObserverInactive {
				t.Fatalf("observer = %s, want inactive", snap.ActivationMonitor.BackgroundObserver)
			}
			if strings.Contains(snap.ActivationMonitor.Detail, "supersecretvalue") {
				t.Fatalf("monitor detail leaked credential: %q", snap.ActivationMonitor.Detail)
			}
			if snap.CurrentAssignments.Status != StateUnavailable || snap.QueuedActivations.Status != StateUnavailable ||
				snap.ActivationBudget.Status != StateUnavailable || snap.OmegaCorrespondence.Status != StateUnavailable {
				t.Fatalf("db-backed sections did not report unavailable: %+v", snap)
			}
			human := RenderSnapshot(snap, 120, 0)
			for _, want := range []string{string(tc.wantGW), string(tc.wantSch), "unavailable"} {
				if !strings.Contains(human, want) {
					t.Errorf("human render missing %q:\n%s", want, human)
				}
			}
		})
	}
}

func TestRenderGatewayDistinguishesStaleAndExposesAgeReason(t *testing.T) {
	age := int64(1223)
	lines := renderGateway(GatewayView{
		Status:                      StateDegraded,
		Service:                     GatewayServiceActive,
		Readiness:                   GatewayReadinessReady,
		Connectivity:                GatewayConnectivityStale,
		HealthState:                 "stale",
		HealthObservation:           "stale: health observation is 1223s old (limit 30s)",
		HealthObservationAgeSeconds: &age,
		HealthObservationReason:     "health observation is 1223s old (limit 30s)",
		HealthObservationSource:     "tunnel_health",
		HealthObservedAt:            "2026-12-31T17:23:44Z",
		HealthRemediation:           "do not treat a stale observation as disconnected or restart solely on it",
		Detail:                      "gateway service is active but tunnel connectivity observation is stale (not observed disconnected)",
	})
	got := strings.Join(lines, "\n")
	for _, want := range []string{
		"Gateway: degraded",
		"readiness=ready connectivity=stale",
		"observation: stale: health observation is 1223s old (limit 30s)",
		"health_state=stale",
		"observation_age=1223s",
		"reason=health observation is 1223s old (limit 30s)",
		"source=tunnel_health",
		"observed_at=2026-12-31T17:23:44Z",
		"remediation: do not treat a stale observation as disconnected",
		"not observed disconnected",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("gateway render missing %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "connectivity=disconnected") || strings.Contains(got, "Gateway: unhealthy") {
		t.Fatalf("stale observation rendered as disconnected/unhealthy:\n%s", got)
	}
}

func TestCollectorDBOpenFailureAndNilGateway(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	collector := NewCollector(CollectorOptions{
		Now:                func() time.Time { return now },
		OpenDB:             func() (core.CoreDB, error) { return nil, errors.New("db open failed password=hunter2") },
		SchedulerStatePath: writeSchedulerState(t, fmt.Sprintf(`{"last_tick_unix":%d,"process_started_unix":%d,"last_status":"ok"}`, now.Unix()-1, now.Unix()-100)),
	})
	snap := collector.Build(context.Background(), MonitorInput{})
	if snap.Gateway.Status != StateUnavailable {
		t.Fatalf("nil gateway provider = %s, want unavailable", snap.Gateway.Status)
	}
	if snap.Scheduler.Status != StateHealthy {
		t.Fatalf("scheduler = %+v", snap.Scheduler)
	}
	if snap.ActivationMonitor.Status != StateUnknown {
		t.Fatalf("monitor with no input = %s, want unknown", snap.ActivationMonitor.Status)
	}
	if snap.ActivationMonitor.BackgroundObserver != ObserverUnavailable {
		t.Fatalf("observer = %s, want unavailable", snap.ActivationMonitor.BackgroundObserver)
	}
	if strings.Contains(snap.QueuedActivations.Detail, "hunter2") {
		t.Fatalf("detail leaked password: %q", snap.QueuedActivations.Detail)
	}
}

func TestRenderBoundsHeightWidthAndResize(t *testing.T) {
	snap := Snapshot{
		Success: true, Command: "dashboard", ReadOnly: true,
		GeneratedAtRFC3339: "2026-12-26T00:00:00Z",
		Gateway:            healthyGateway(),
		Scheduler:          SchedulerView{Status: StateHealthy},
		ActivationMonitor:  MonitorHealthView{Status: StateHealthy, BackgroundObserver: ObserverInactive},
		RunningAgents: RunningAgentsView{Status: StateHealthy, Count: 3, Items: []RunningAgentView{
			{Agent: "alpha", State: "running", Elapsed: "1m0s", Model: "provider/model", NativeSessionID: "ses_1", RequestID: "req-1", AttemptID: "att-1"},
			{Agent: "bravo", State: "running", Elapsed: "2m0s", Model: "provider/model", NativeSessionID: "ses_2", RequestID: "req-2", AttemptID: "att-2"},
			{Agent: "charlie", State: "running", Elapsed: "3m0s", Model: "provider/model", NativeSessionID: "ses_3", RequestID: "req-3", AttemptID: "att-3"},
		}},
		CurrentAssignments:  CurrentAssignmentsView{Status: StateUnavailable, Items: []AssignmentView{}, Detail: "not available"},
		QueuedActivations:   QueuedActivationsView{Status: StateHealthy, Items: []QueuedActivationView{}},
		ActivationBudget:    ActivationBudgetView{Status: StateInactive, Enabled: false, Armed: false, Detail: "activation pilot is not armed"},
		RecentSessions:      RecentSessionsView{Status: StateHealthy, Items: []RecentSessionView{}},
		OmegaCorrespondence: OmegaCorrespondenceView{Status: StateHealthy, Items: []OmegaMessageView{}},
	}
	full := RenderSnapshot(snap, 120, 0)
	if !strings.Contains(full, "  agent=alpha") {
		t.Fatalf("renderer lost indentation:\n%s", full)
	}
	for _, line := range strings.Split(full, "\n") {
		if strings.Contains(line, "\x1b[") {
			t.Fatalf("renderer produced ANSI escape: %q", line)
		}
		if len([]rune(line)) > 120 {
			t.Fatalf("line exceeds width: %d %q", len([]rune(line)), line)
		}
	}
	narrow := RenderSnapshot(snap, 40, 12)
	lines := strings.Split(strings.TrimRight(narrow, "\n"), "\n")
	if len(lines) > 12 {
		t.Fatalf("height clip produced %d lines, want <= 12", len(lines))
	}
	for _, line := range lines {
		if len([]rune(line)) > 40 {
			t.Fatalf("narrow line exceeds width: %q", line)
		}
	}
	if !strings.Contains(narrow, "bounded") {
		t.Fatalf("height clipping did not annotate truncation:\n%s", narrow)
	}
	if !strings.Contains(full, "Current assignments: unavailable") ||
		!strings.Contains(full, "Activation budget: inactive") {
		t.Fatalf("component states missing from render:\n%s", full)
	}
}

func TestModelResizeCleanExitAndLocalElapsed(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	ch := make(chan Snapshot, 1)
	m := NewModel(ch, context.Background(), ModelOptions{Now: func() time.Time { return now }})
	if !strings.Contains(m.View(), "loading") {
		t.Fatalf("initial view = %q", m.View())
	}
	snap := Snapshot{
		Success: true, Command: "dashboard", ReadOnly: true,
		GeneratedAtRFC3339: now.Format(time.RFC3339),
		Gateway:            healthyGateway(),
		Scheduler:          SchedulerView{Status: StateHealthy},
		ActivationMonitor:  MonitorHealthView{Status: StateHealthy, BackgroundObserver: ObserverActive},
		RunningAgents: RunningAgentsView{Status: StateHealthy, Count: 1, Items: []RunningAgentView{
			{Agent: "alpha", State: "running", StartedAt: now.Unix() - 75, Elapsed: "old", Model: "provider/model", NativeSessionID: "ses", AttemptID: "att", RequestID: "req"},
		}},
		CurrentAssignments:  CurrentAssignmentsView{Status: StateHealthy, Items: []AssignmentView{}},
		QueuedActivations:   QueuedActivationsView{Status: StateHealthy, Items: []QueuedActivationView{}},
		ActivationBudget:    ActivationBudgetView{Status: StateHealthy, MaxInflight: 1, ActiveSessions: 1},
		RecentSessions:      RecentSessionsView{Status: StateHealthy, Items: []RecentSessionView{}},
		OmegaCorrespondence: OmegaCorrespondenceView{Status: StateHealthy, Items: []OmegaMessageView{}},
	}
	_, cmd := m.Update(snapshotMsg{snapshot: snap})
	if cmd == nil || !m.hasSnapshot {
		t.Fatal("snapshot update did not store snapshot")
	}
	view := m.View()
	if !strings.Contains(view, "elapsed=1m15s") {
		t.Fatalf("elapsed was not recomputed locally:\n%s", view)
	}
	m.Update(tea.WindowSizeMsg{Width: 50, Height: 10})
	resized := m.View()
	if len(strings.Split(strings.TrimRight(resized, "\n"), "\n")) > 10 {
		t.Fatalf("resized view exceeded height:\n%s", resized)
	}
	for _, line := range strings.Split(resized, "\n") {
		if len([]rune(line)) > 50 {
			t.Fatalf("resized view line exceeded width: %q", line)
		}
	}
	_, quitCmd := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'q'}})
	if !m.quitting || quitCmd == nil {
		t.Fatal("q did not request clean exit")
	}
	m2 := NewModel(ch, context.Background(), ModelOptions{})
	m2.Update(updatesClosedMsg{})
	if !m2.quitting {
		t.Fatal("closed update channel did not quit")
	}
}
