package tools

import (
	"strings"
	"testing"
	"time"

	mpminternal "github.com/flowbyte-com/mpm-core"
)

func compactionWakeToolsID(hex string) string {
	return "wk-" + strings.Repeat("0", 32-len(hex)) + hex
}

func seedCompactionWakeTools(t *testing.T, dm *mpminternal.DatabaseManager, id string, target int64, fired int) {
	t.Helper()
	if _, err := dm.SQLDB().Exec(`
		INSERT INTO scheduled_wakes (id, target_time, reason, fired, fired_at, created_by, metadata)
		VALUES (?, ?, ?, ?, ?, 'mpm-scheduler', ?)
	`, id, target, mpminternal.RemoteCompactionWakeReason, fired, func() interface{} {
		if fired == 1 {
			return target + 10
		}
		return nil
	}(), `{"kind":"cron","source":"cron","task_id":"epistemic-compaction","directive_id":"mpm-seed-epistemic-compaction-policy"}`); err != nil {
		t.Fatalf("seed compaction wake: %v", err)
	}
}

func compactionWakeFixedIdentity() map[string]interface{} {
	return map[string]interface{}{
		"project_id": mpminternal.OmegaWorkingContextProjectID,
		"agent_id":   mpminternal.OmegaWorkingContextAgentID,
	}
}

func TestCompactionWakeStatusHandlerFixedScopeAndReadOnly(t *testing.T) {
	dm := newTestIsolatedDM(t)
	now := time.Now()
	id := compactionWakeToolsID("11111111111111111111111111111111")
	seedCompactionWakeTools(t, dm, id, now.Add(-2*time.Hour).Unix(), 0)
	before := wakeMetadataStringForTools(t, dm, id)

	params := compactionWakeFixedIdentity()
	res, err := handleMpmSystem(dm, mpminternal.ActiveContext{}, map[string]interface{}{
		"action": "compaction_wake_status",
		"params": params,
	})
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	m := res.(map[string]interface{})
	if m["success"] != true || m["action"] != "compaction_wake_status" ||
		m["project_id"] != mpminternal.OmegaWorkingContextProjectID ||
		m["agent_id"] != mpminternal.OmegaWorkingContextAgentID {
		t.Fatalf("status envelope = %+v", m)
	}
	wakes, _ := m["wakes"].([]map[string]interface{})
	if len(wakes) != 1 || wakes[0]["id"] != id || wakes[0]["stale"] != false {
		t.Fatalf("status wakes = %+v", wakes)
	}
	if _, ok := m["pressure"].(mpminternal.EpistemicPressureData); !ok {
		t.Fatalf("status pressure type = %T", m["pressure"])
	}
	if got := wakeMetadataStringForTools(t, dm, id); got != before {
		t.Fatalf("status handler mutated metadata: %q != %q", got, before)
	}

	// Identity and scope overrides are refused.
	for name, mutate := range map[string]func(map[string]interface{}){
		"wrong_project": func(p map[string]interface{}) { p["project_id"] = "cpj-0000000000000000" },
		"wrong_agent":   func(p map[string]interface{}) { p["agent_id"] = "alpha" },
		"missing_agent": func(p map[string]interface{}) { delete(p, "agent_id") },
		"unknown":       func(p map[string]interface{}) { p["limit"] = 5 },
	} {
		p := compactionWakeFixedIdentity()
		mutate(p)
		if _, err := handleMpmSystem(dm, mpminternal.ActiveContext{}, map[string]interface{}{
			"action": "compaction_wake_status", "params": p,
		}); err == nil {
			t.Errorf("%s status accepted", name)
		}
	}
}

func wakeMetadataStringForTools(t *testing.T, dm *mpminternal.DatabaseManager, id string) string {
	t.Helper()
	var meta string
	if err := dm.QueryRowTracked(`SELECT COALESCE(metadata, '') FROM scheduled_wakes WHERE id = ?`, id).Scan(&meta); err != nil {
		t.Fatalf("read wake metadata: %v", err)
	}
	return meta
}

func TestCompactionWakeDisposeHandlerStaleReplayAndRefusals(t *testing.T) {
	dm := newTestIsolatedDM(t)
	now := time.Now()
	id := compactionWakeToolsID("22222222222222222222222222222222")
	seedCompactionWakeTools(t, dm, id, now.Add(-26*time.Hour).Unix(), 0)

	params := compactionWakeFixedIdentity()
	params["wake_id"] = id
	res, err := handleMpmSystem(dm, mpminternal.ActiveContext{}, map[string]interface{}{
		"action": "compaction_wake_dispose", "params": params,
	})
	if err != nil {
		t.Fatalf("stale dispose: %v", err)
	}
	m := res.(map[string]interface{})
	if m["success"] != true || m["outcome"] != "stale_retired" || m["duplicate"] != false {
		t.Fatalf("stale dispose envelope = %+v", m)
	}
	if m["action"] != "compaction_wake_dispose" || m["project_id"] != mpminternal.OmegaWorkingContextProjectID ||
		m["agent_id"] != mpminternal.OmegaWorkingContextAgentID {
		t.Fatalf("stale dispose identity/action = %+v", m)
	}
	if _, ok := m["drain"]; ok {
		t.Fatalf("stale dispose compacted: %+v", m)
	}

	replay, err := handleMpmSystem(dm, mpminternal.ActiveContext{}, map[string]interface{}{
		"action": "compaction_wake_dispose", "params": params,
	})
	if err != nil {
		t.Fatalf("replay dispose: %v", err)
	}
	if replay.(map[string]interface{})["duplicate"] != true {
		t.Fatalf("replay not duplicate: %+v", replay)
	}

	// Refusals are structured success:false envelopes.
	missing := compactionWakeFixedIdentity()
	missing["wake_id"] = compactionWakeToolsID("99999999999999999999999999999999")
	refused, err := handleMpmSystem(dm, mpminternal.ActiveContext{}, map[string]interface{}{
		"action": "compaction_wake_dispose", "params": missing,
	})
	if err != nil {
		t.Fatalf("missing wake returned transport error: %v", err)
	}
	if refused.(map[string]interface{})["success"] != false || refused.(map[string]interface{})["status"] != "wake_not_found" {
		t.Fatalf("missing wake refusal = %+v", refused)
	}

	// Malformed input / overrides are hard errors.
	for name, mutate := range map[string]func(map[string]interface{}){
		"missing_wake_id": func(p map[string]interface{}) { delete(p, "wake_id") },
		"bad_wake_id":     func(p map[string]interface{}) { p["wake_id"] = "wk-short" },
		"max_batches_hi":  func(p map[string]interface{}) { p["max_batches"] = float64(9) },
		"max_batches_lo":  func(p map[string]interface{}) { p["max_batches"] = float64(0) },
		"max_batches_fr":  func(p map[string]interface{}) { p["max_batches"] = 1.5 },
		"force":           func(p map[string]interface{}) { p["force"] = true },
		"project":         func(p map[string]interface{}) { p["project_id"] = "cpj-0000000000000000" },
		"agent":           func(p map[string]interface{}) { p["agent_id"] = "alpha" },
	} {
		p := compactionWakeFixedIdentity()
		p["wake_id"] = id
		mutate(p)
		if _, err := handleMpmSystem(dm, mpminternal.ActiveContext{}, map[string]interface{}{
			"action": "compaction_wake_dispose", "params": p,
		}); err == nil {
			t.Errorf("%s dispose accepted", name)
		}
	}
}

func TestCompactionWakeDisposeHandlerTimelyBelowThreshold(t *testing.T) {
	dm := newTestIsolatedDM(t)
	now := time.Now()
	// One raw memory is below the default 100 threshold: force=false stops
	// at the pressure gate without invoking synthesis.
	if _, err := dm.SQLDB().Exec(`
		INSERT INTO memories (id, collection, content, created_at, updated_at)
		VALUES ('rc-tools-raw-1', 'memories', 'single raw row', ?, ?)
	`, now.UTC().Format(time.RFC3339Nano), now.UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	id := compactionWakeToolsID("33333333333333333333333333333333")
	seedCompactionWakeTools(t, dm, id, now.Add(-2*time.Minute).Unix(), 1)

	params := compactionWakeFixedIdentity()
	params["wake_id"] = id
	params["max_batches"] = float64(2)
	res, err := handleMpmSystem(dm, mpminternal.ActiveContext{}, map[string]interface{}{
		"action": "compaction_wake_dispose", "params": params,
	})
	if err != nil {
		t.Fatalf("timely dispose: %v", err)
	}
	m := res.(map[string]interface{})
	if m["success"] != true || m["outcome"] != "stopped" || m["max_batches"] != 2 {
		t.Fatalf("timely envelope = %+v", m)
	}
	drain, ok := m["drain"].(map[string]interface{})
	if !ok {
		t.Fatalf("drain type = %T", m["drain"])
	}
	if drain["force"] != false || drain["stop_reason"] != "threshold_reached" ||
		drain["batches_processed"] != 0 || drain["raw_remaining"] != 1 {
		t.Fatalf("timely drain = %+v", drain)
	}
	if got := wakeMetadataStringForTools(t, dm, id); !strings.Contains(got, mpminternal.RemoteCompactionDispositionMetadataKey) {
		t.Fatalf("disposition not persisted: %s", got)
	}
	// Sanity: the stored kind/task fields survive.
	meta := wakeMetadataStringForTools(t, dm, id)
	for _, needle := range []string{`"kind":"cron"`, `"task_id":"epistemic-compaction"`} {
		if !strings.Contains(meta, needle) {
			t.Fatalf("stored wake metadata lost %s: %s", needle, meta)
		}
	}
}

func TestCompactionWakeDisposeHandlerGuard(t *testing.T) {
	dm := newTestIsolatedDM(t)
	// A non-fixed agent identity is refused before any backend work.
	if _, err := handleMpmSystem(dm, mpminternal.ActiveContext{}, map[string]interface{}{
		"action": "compaction_wake_dispose",
		"params": map[string]interface{}{
			"project_id": mpminternal.OmegaWorkingContextProjectID,
			"agent_id":   "not-omega",
			"wake_id":    compactionWakeToolsID("44444444444444444444444444444444"),
		},
	}); err == nil {
		t.Fatal("non-fixed agent was accepted")
	}
}
