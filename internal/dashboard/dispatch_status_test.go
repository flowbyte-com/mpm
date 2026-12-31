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
