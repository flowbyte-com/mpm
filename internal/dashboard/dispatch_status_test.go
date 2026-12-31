package dashboard

import (
	"context"
	"strings"
	"testing"
	"time"

	core "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm-core/activationlaunch"
)

func TestDashboardExposesActualOrphanDispatchBlockerAndRecovery(t *testing.T) {
	dm := core.NewTestDM(t)
	seedProject(t, dm)
	now := time.Unix(1_800_000_000, 0).UTC()
	cfg := activationlaunch.Config{Targets: map[string]activationlaunch.Target{
		"alpha": {Workspace: t.TempDir(), Agent: "build", Model: "provider/queued", TimeoutSeconds: 60},
		"bravo": {Workspace: t.TempDir(), Agent: "build", Model: "provider/queued", TimeoutSeconds: 60},
	}}
	if _, err := activationlaunch.ArmPilot(dm, cfg, activationlaunch.ArmParams{
		MaxTotalLaunches: 3, MaxInflight: 2, MinIntervalSeconds: 60, MaxQueue: 5, Now: now,
	}); err != nil {
		t.Fatalf("arm pilot: %v", err)
	}
	if _, err := dm.SQLDB().Exec(
		`INSERT INTO agent_orientations
		 (agent_id, project_id, address, is_current, created_at, updated_at, created_by)
		 VALUES ('alpha', ?, 'alpha', 1, ?, ?, 'operator')`,
		testProject, now.Unix(), now.Unix(),
	); err != nil {
		t.Fatal(err)
	}
	seedActivation(t, dm, 1, "alpha", "queued", "", "", "provider/queued", "default", now.Unix()-30)
	// selection model/variant match the approved policy above so the only
	// dispatch blocker is the orphan occupancy.
	if _, err := dm.SQLDB().Exec(
		`INSERT INTO activation_occupancy
		 (id, project_id, target, address, owner, native_session_id, idempotency_key,
		  epoch, state, reason, created_at)
		 VALUES ('occ-0000000000000b01', ?, 'bravo', 'bravo', 'mpm-scheduler',
		         'ses_orphan_bravo', 'orphan-dashboard', 1, 'occupied', '', ?)`,
		testProject, now.Unix()-300,
	); err != nil {
		t.Fatal(err)
	}

	collector := NewCollector(CollectorOptions{Now: func() time.Time { return now }, DB: dm})
	snap := collector.Build(context.Background(), MonitorInput{})
	q := snap.QueuedActivations
	if q.Status != StateHealthy || q.Count != 1 {
		t.Fatalf("queued status/count = %s/%d", q.Status, q.Count)
	}
	if q.DispatchStatus != StateDegraded || q.DispatchBlocker != "occupancy_unknown" {
		t.Fatalf("dispatch status = %s blocker=%q", q.DispatchStatus, q.DispatchBlocker)
	}
	if !strings.Contains(strings.Join(q.DispatchBarriers, ","), "occupancy_unknown") {
		t.Fatalf("dispatch barriers = %v", q.DispatchBarriers)
	}
	if q.DispatchAgeSeconds != 30 || q.DispatchAge == "" {
		t.Fatalf("dispatch age = %d/%q, want 30", q.DispatchAgeSeconds, q.DispatchAge)
	}
	if q.DispatchRecovery == "" || !strings.Contains(q.DispatchRecovery, "occ-0000000000000b01") {
		t.Fatalf("dispatch recovery = %q", q.DispatchRecovery)
	}
	if q.DispatchRecoveryNote == "" {
		t.Fatal("dispatch recovery note missing")
	}
	item := q.Items[0]
	if item.DispatchBarrier != "occupancy_unknown" || item.DispatchAgeSeconds != 30 ||
		item.DispatchRecovery != "occupancy_reconcile" {
		t.Fatalf("queued item dispatch projection = %+v", item)
	}
	// The scheduler-liveness field is independent of dispatch health: here
	// scheduler state is absent, but the dispatch blocker still renders.
	rendered := strings.Join(renderQueued(q), "\n")
	if !strings.Contains(rendered, "dispatch: degraded") ||
		!strings.Contains(rendered, "occupancy_unknown") ||
		!strings.Contains(rendered, "occ-0000000000000b01") {
		t.Fatalf("rendered queued section lacks dispatch health:\n%s", rendered)
	}
}

func TestDashboardExposesRecoveredNonterminalUntrackedDispatchBarrier(t *testing.T) {
	for _, probeState := range []core.OccupancySessionState{core.OccupancySessionActive, core.OccupancySessionUnknown} {
		t.Run(string(probeState), func(t *testing.T) {
			dm := core.NewTestDM(t)
			seedProject(t, dm)
			now := time.Unix(1_800_000_000, 0).UTC()
			alphaWS, charlieWS := t.TempDir(), t.TempDir()
			cfg := activationlaunch.Config{Targets: map[string]activationlaunch.Target{
				"alpha":   {Workspace: alphaWS, Agent: "build", Model: "provider/queued", TimeoutSeconds: 60},
				"charlie": {Workspace: charlieWS, Agent: "build", Model: "provider/queued", TimeoutSeconds: 60},
			}}
			if _, err := activationlaunch.ArmPilot(dm, cfg, activationlaunch.ArmParams{
				MaxTotalLaunches: 3, MaxInflight: 2, MinIntervalSeconds: 0, MaxQueue: 5, Now: now,
			}); err != nil {
				t.Fatalf("arm pilot: %v", err)
			}
			for _, agent := range []string{"alpha", "charlie"} {
				if _, err := dm.SQLDB().Exec(
					`INSERT INTO agent_orientations
					 (agent_id, project_id, address, is_current, created_at, updated_at, created_by)
					 VALUES (?, ?, ?, 1, ?, ?, 'operator')`,
					agent, testProject, agent, now.Unix(), now.Unix(),
				); err != nil {
					t.Fatal(err)
				}
			}
			occ, err := core.RegisterActivationOccupancy(dm, map[string]interface{}{
				"project_id": testProject, "target": "alpha", "owner": core.ActivationSchedulerOwner,
				"native_session_id": "ses_recovered_dashboard", "idempotency_key": "recovered-dashboard",
			})
			if err != nil {
				t.Fatal(err)
			}
			occReceipt, _ := occ["receipt"].(string)
			epoch, _ := occ["epoch"].(int64)
			if _, err := dm.SQLDB().Exec(
				`INSERT INTO activation_requests
				 (id, project_id, requester, target, message_id, reason, idempotency_key, state, epoch, created_at)
				 VALUES ('req-0000000000000e01', ?, 'omega', 'alpha', 'msg-0000000000000e01',
				         'recovered running fixture', 'recovered-dashboard-key', 'running', ?, ?)`,
				testProject, epoch, now.Unix()-300,
			); err != nil {
				t.Fatal(err)
			}
			if _, err := dm.SQLDB().Exec(
				`INSERT INTO activation_attempts
				 (id, request_id, attempt, claim_epoch, owner, native_session_id, state, created_at)
				 VALUES ('att-0000000000000e01', 'req-0000000000000e01', 1, ?, ?, 'ses_recovered_dashboard', 'running', ?)`,
				epoch, core.ActivationSchedulerOwner, now.Unix()-300,
			); err != nil {
				t.Fatal(err)
			}
			seedActivation(t, dm, 2, "charlie", "queued", "", "", "provider/queued", "default", now.Unix()-30)

			var workers core.ActivationWorkers
			defer workers.Wait()
			opts := core.ActivationSchedulerOptions{
				Workers: &workers, Owner: core.ActivationSchedulerOwner, MaxInflight: 2,
				MinLaunchInterval: 0, MaxQueue: 5, TargetAllowlist: []string{"alpha", "charlie"},
				Now: func() time.Time { return now },
				Workspaces: map[string]string{
					"alpha": alphaWS, "charlie": charlieWS,
				},
				Probe: func(string, string, string) (core.OccupancySessionState, error) {
					return probeState, nil
				},
				Launcher: core.ActivationLauncherFunc(func(context.Context, core.ActivationLaunchRequest) (core.ActivationLaunchResult, error) {
					t.Fatal("recovered untracked barrier must not launch unrelated queued target")
					return core.ActivationLaunchResult{}, nil
				}),
				MaxTotalLaunches: 3,
			}
			if _, err := core.RunActivationScheduler(context.Background(), dm, opts); err != nil {
				t.Fatalf("scheduler pass: %v", err)
			}
			var occState string
			if err := dm.SQLDB().QueryRow(`SELECT state FROM activation_occupancy WHERE id = ?`, occReceipt).Scan(&occState); err != nil {
				t.Fatal(err)
			}
			if occState != "occupied" {
				t.Fatalf("recovered occupancy state = %q, want occupied", occState)
			}

			collector := NewCollector(CollectorOptions{Now: func() time.Time { return now }, DB: dm})
			snap := collector.Build(context.Background(), MonitorInput{})
			q := snap.QueuedActivations
			if q.DispatchStatus != StateDegraded || q.DispatchBlocker != "occupancy_unknown" {
				t.Fatalf("dispatch status = %s blocker=%q", q.DispatchStatus, q.DispatchBlocker)
			}
			if !strings.Contains(strings.Join(q.DispatchBarriers, ","), "occupancy_unknown") {
				t.Fatalf("dispatch barriers = %v", q.DispatchBarriers)
			}
			if q.DispatchRecovery == "" || !strings.Contains(q.DispatchRecovery, occReceipt) {
				t.Fatalf("dispatch recovery = %q, want receipt %s", q.DispatchRecovery, occReceipt)
			}
			if q.DispatchAgeSeconds != 30 || q.DispatchAge == "" {
				t.Fatalf("dispatch age = %d/%q, want 30", q.DispatchAgeSeconds, q.DispatchAge)
			}
			item := q.Items[0]
			if item.DispatchBarrier != "occupancy_unknown" || item.DispatchRecovery != "occupancy_reconcile" {
				t.Fatalf("queued item dispatch projection = %+v", item)
			}
			rendered := strings.Join(renderQueued(q), "\n")
			if !strings.Contains(rendered, "occupancy_unknown") || !strings.Contains(rendered, occReceipt) {
				t.Fatalf("rendered queued section lacks recovered dispatch barrier:\n%s", rendered)
			}
		})
	}
}
