package internal

import (
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func occParams(project, target, owner, session, key string) map[string]interface{} {
	return map[string]interface{}{
		"project_id": project, "target": target, "owner": owner,
		"native_session_id": session, "idempotency_key": key,
	}
}

func occMustRegister(t *testing.T, dm CoreDB, params map[string]interface{}) map[string]interface{} {
	t.Helper()
	out, err := RegisterActivationOccupancy(dm, params)
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	if out["success"] != true {
		t.Fatalf("register refused: %+v", out)
	}
	return out
}

func occRefusalCode(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil {
		t.Fatalf("wanted refusal %q, got success", want)
	}
	if got := OccupancyErrorCode(err); got != want {
		t.Fatalf("refusal = %q (%v), want %q", got, err, want)
	}
}

func occFixture(t *testing.T) (*orientFixture, CoreDB) {
	t.Helper()
	f := newOrientFixture(t)
	f.orientRow(t, "alpha", orientProjA, "alpha-a", true, false)
	f.orientRow(t, "alpha", orientProjB, "alpha-b", false, false)
	return f, f.dm
}

func TestActivationOccupancyRegisterIdempotentAndFencedRelease(t *testing.T) {
	_, dm := occFixture(t)
	p := occParams(orientProjA, "alpha", "runtime", "native-1", "occ-key-1")
	first := occMustRegister(t, dm, p)
	receipt, _ := first["receipt"].(string)
	if !strings.HasPrefix(receipt, "occ-") {
		t.Fatalf("receipt = %q", receipt)
	}
	if first["address"] != "alpha-a" || first["duplicate"] != false {
		t.Fatalf("first = %+v", first)
	}
	epoch, _ := first["epoch"].(int64)

	retry := occMustRegister(t, dm, p)
	if retry["duplicate"] != true || retry["receipt"] != receipt || retry["epoch"] != epoch {
		t.Fatalf("retry = %+v", retry)
	}

	conflict := occParams(orientProjA, "alpha", "runtime", "native-1", "occ-key-1")
	conflict["owner"] = "manual"
	if _, err := RegisterActivationOccupancy(dm, conflict); err == nil || OccupancyErrorCode(err) != "idempotency_conflict" {
		t.Fatalf("conflict = %v", err)
	}

	release := map[string]interface{}{
		"project_id": orientProjA, "receipt": receipt, "owner": "runtime",
		"native_session_id": "native-1", "epoch": epoch, "reason": "clean exit",
	}
	out, err := ReleaseActivationOccupancy(dm, release)
	if err != nil || out["state"] != "released" || out["duplicate"] != false {
		t.Fatalf("release = %+v err=%v", out, err)
	}
	again, err := ReleaseActivationOccupancy(dm, release)
	if err != nil || again["duplicate"] != true || again["state"] != "released" {
		t.Fatalf("repeat release = %+v err=%v", again, err)
	}
}

func TestActivationOccupancySameLabelDistinctProjectsAndOverlap(t *testing.T) {
	_, dm := occFixture(t)
	// Same logical label in two projects resolves to two distinct registered
	// addresses; neither registration is authority for the other.
	a := occMustRegister(t, dm, occParams(orientProjA, "alpha", "manual", "session-a", "key-a"))
	b := occMustRegister(t, dm, occParams(orientProjB, "alpha", "runtime", "session-b", "key-b"))
	if a["address"] != "alpha-a" || b["address"] != "alpha-b" {
		t.Fatalf("addresses not project-qualified: %+v / %+v", a, b)
	}

	// Manual/runtime overlap on the same registered address: one occupant.
	overlap := occParams(orientProjA, "alpha", "runtime", "session-c", "key-c")
	if _, err := RegisterActivationOccupancy(dm, overlap); err == nil || OccupancyErrorCode(err) != "occupancy_busy" {
		t.Fatalf("overlap = %v", err)
	}

	// A caller cannot supply an address, path, pid or label as authority.
	forged := occParams(orientProjA, "alpha", "runtime", "session-c", "key-c")
	forged["address"] = "alpha-b"
	forged["pid"] = 1
	if _, err := RegisterActivationOccupancy(dm, forged); err == nil || OccupancyErrorCode(err) != "occupancy_busy" {
		t.Fatalf("forged binding = %v", err)
	}
}

func TestActivationOccupancyReleaseRefusesStaleOwnerAndEpoch(t *testing.T) {
	_, dm := occFixture(t)
	first := occMustRegister(t, dm, occParams(orientProjA, "alpha", "runtime", "native-1", "key-1"))
	receipt, _ := first["receipt"].(string)
	epoch, _ := first["epoch"].(int64)
	// Advance the shared counter: fencing is per occupancy, not global.
	occMustRegister(t, dm, occParams(orientProjB, "alpha", "runtime", "native-2", "key-2"))

	wrongOwner := map[string]interface{}{
		"project_id": orientProjA, "receipt": receipt, "owner": "other",
		"native_session_id": "native-1", "epoch": epoch, "reason": "x",
	}
	if _, err := ReleaseActivationOccupancy(dm, wrongOwner); err == nil || OccupancyErrorCode(err) != "occupancy_not_owner" {
		t.Fatalf("wrong owner = %v", err)
	}
	wrongSession := map[string]interface{}{
		"project_id": orientProjA, "receipt": receipt, "owner": "runtime",
		"native_session_id": "native-2", "epoch": epoch, "reason": "x",
	}
	if _, err := ReleaseActivationOccupancy(dm, wrongSession); err == nil || OccupancyErrorCode(err) != "occupancy_not_owner" {
		t.Fatalf("wrong session = %v", err)
	}
	wrongEpoch := map[string]interface{}{
		"project_id": orientProjA, "receipt": receipt, "owner": "runtime",
		"native_session_id": "native-1", "epoch": epoch + 1, "reason": "x",
	}
	if _, err := ReleaseActivationOccupancy(dm, wrongEpoch); err == nil || OccupancyErrorCode(err) != "occupancy_fenced" {
		t.Fatalf("mismatched epoch = %v", err)
	}
	status, err := ActivationOccupancyStatus(dm, map[string]interface{}{
		"project_id": orientProjA, "receipt": receipt,
	})
	if err != nil || status["state"] != "occupied" {
		t.Fatalf("post-refusal status = %+v err=%v", status, err)
	}
}

func TestActivationOccupancyReconcileEvidenceAndHistory(t *testing.T) {
	_, dm := occFixture(t)
	first := occMustRegister(t, dm, occParams(orientProjA, "alpha", "runtime", "native-1", "key-1"))
	receipt, _ := first["receipt"].(string)
	base := map[string]interface{}{
		"project_id": orientProjA, "receipt": receipt, "reason": "crash",
	}

	// No runtime probe is configured: fail closed, no state change.
	if _, err := ReconcileActivationOccupancy(dm, base, nil); err == nil || OccupancyErrorCode(err) != "occupancy_unknown" {
		t.Fatalf("nil probe = %v", err)
	}
	active := func(string, string, string) (OccupancySessionState, error) { return OccupancySessionActive, nil }
	if _, err := ReconcileActivationOccupancy(dm, base, active); err == nil || OccupancyErrorCode(err) != "occupancy_active" {
		t.Fatalf("active probe = %v", err)
	}
	unknown := func(string, string, string) (OccupancySessionState, error) {
		return OccupancySessionUnknown, errors.New("runtime unreachable")
	}
	if _, err := ReconcileActivationOccupancy(dm, base, unknown); err == nil || OccupancyErrorCode(err) != "occupancy_unknown" {
		t.Fatalf("unknown probe = %v", err)
	}

	// Authoritative absence is the only stale basis.
	absent := func(string, string, string) (OccupancySessionState, error) { return OccupancySessionAbsent, nil }
	out, err := ReconcileActivationOccupancy(dm, base, absent)
	if err != nil || out["state"] != "stale_released" || out["duplicate"] != false {
		t.Fatalf("absent probe = %+v err=%v", out, err)
	}
	repeat, err := ReconcileActivationOccupancy(dm, base, absent)
	if err != nil || repeat["duplicate"] != true || repeat["state"] != "stale_released" {
		t.Fatalf("repeat reconcile = %+v err=%v", repeat, err)
	}

	var rows, stale int
	if err := dm.QueryRowTracked(`SELECT COUNT(*) FROM activation_occupancy WHERE project_id = ?`, orientProjA).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if err := dm.QueryRowTracked(`SELECT COUNT(*) FROM activation_occupancy WHERE state = 'stale_released'`).Scan(&stale); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || stale != 1 {
		t.Fatalf("audit history lost: rows=%d stale=%d", rows, stale)
	}
	// The address is free again after a stale release.
	next := occMustRegister(t, dm, occParams(orientProjA, "alpha", "runtime", "native-2", "key-2"))
	if next["duplicate"] != false {
		t.Fatalf("post-recovery registration = %+v", next)
	}
}

func TestActivationOccupancyConcurrentRegisterAndReconcile(t *testing.T) {
	_, dm := occFixture(t)
	p := occParams(orientProjA, "alpha", "runtime", "native-1", "concurrent-key")
	var wg sync.WaitGroup
	type result struct {
		out map[string]interface{}
		err error
	}
	results := make(chan result, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := RegisterActivationOccupancy(dm, p)
			results <- result{out, err}
		}()
	}
	wg.Wait()
	close(results)
	seen := map[bool]int{}
	for r := range results {
		if r.err != nil {
			t.Fatalf("concurrent register: %v", r.err)
		}
		dup, _ := r.out["duplicate"].(bool)
		seen[dup]++
	}
	if seen[false] != 1 || seen[true] != 1 {
		t.Fatalf("non-vacuous concurrency failed: %+v", seen)
	}

	var receipt string
	if err := dm.QueryRowTracked(`SELECT id FROM activation_occupancy WHERE project_id = ?`, orientProjA).Scan(&receipt); err != nil {
		t.Fatal(err)
	}
	base := map[string]interface{}{"project_id": orientProjA, "receipt": receipt, "reason": "crash"}
	absent := func(string, string, string) (OccupancySessionState, error) { return OccupancySessionAbsent, nil }
	recResults := make(chan result, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			out, err := ReconcileActivationOccupancy(dm, base, absent)
			recResults <- result{out, err}
		}()
	}
	wg.Wait()
	close(recResults)
	recSeen := map[bool]int{}
	for r := range recResults {
		if r.err != nil {
			t.Fatalf("concurrent reconcile: %v", r.err)
		}
		dup, _ := r.out["duplicate"].(bool)
		recSeen[dup]++
	}
	if recSeen[false] != 1 || recSeen[true] != 1 {
		t.Fatalf("non-vacuous reconcile failed: %+v", recSeen)
	}
	var count int
	if err := dm.QueryRowTracked(`SELECT COUNT(*) FROM activation_occupancy WHERE state = 'stale_released'`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("stale releases = %d, want 1", count)
	}
}

func TestActivationOccupancyRestartAndNoTimeInference(t *testing.T) {
	path := filepath.Join(t.TempDir(), "occupancy.db")
	dm, err := NewDatabaseManager(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := dm.InitSchema(); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{orientProjA, orientProjB} {
		if _, err := dm.SQLDB().Exec(`INSERT INTO projects (id) VALUES (?)`, id); err != nil {
			t.Fatal(err)
		}
	}
	now := 1
	if _, err := dm.SQLDB().Exec(`INSERT INTO agent_orientations
		(agent_id, project_id, address, is_current, created_at, updated_at, created_by)
		VALUES ('alpha', ?, 'alpha-a', 1, ?, ?, 'operator')`, orientProjA, now, now); err != nil {
		t.Fatal(err)
	}

	first := occMustRegister(t, dm, occParams(orientProjA, "alpha", "runtime", "native-1", "restart-key"))
	receipt, _ := first["receipt"].(string)
	epoch, _ := first["epoch"].(int64)
	if err := dm.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := NewDatabaseManager(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	status, err := ActivationOccupancyStatus(reopened, map[string]interface{}{
		"project_id": orientProjA, "receipt": receipt,
	})
	if err != nil || status["state"] != "occupied" || status["epoch"] != epoch {
		t.Fatalf("post-restart status = %+v err=%v", status, err)
	}

	// Elapsed time alone is never stale evidence: even a very old record
	// with an active owner is a blocker, not a release.
	active := func(string, string, string) (OccupancySessionState, error) { return OccupancySessionActive, nil }
	_, err = ReconcileActivationOccupancy(reopened, map[string]interface{}{
		"project_id": orientProjA, "receipt": receipt, "reason": "age only",
	}, active)
	if err == nil || OccupancyErrorCode(err) != "occupancy_active" {
		t.Fatalf("time-only inference = %v", err)
	}

	absent := func(string, string, string) (OccupancySessionState, error) { return OccupancySessionAbsent, nil }
	out, err := ReconcileActivationOccupancy(reopened, map[string]interface{}{
		"project_id": orientProjA, "receipt": receipt, "reason": "authoritative absent",
	}, absent)
	if err != nil || out["state"] != "stale_released" {
		t.Fatalf("post-restart reconcile = %+v err=%v", out, err)
	}
	var note string
	if err := reopened.QueryRowTracked(
		`SELECT reason FROM activation_occupancy WHERE id = ?`, receipt,
	).Scan(&note); err != nil {
		t.Fatal(err)
	}
	if note != "authoritative absent" {
		t.Fatalf("audit reason = %q", note)
	}
}
