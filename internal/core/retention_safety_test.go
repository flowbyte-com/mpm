package internal

import (
	"encoding/json"
	"math"
	"path/filepath"
	"testing"
	"time"
)

func insertRetentionFixture(t *testing.T, dm *DatabaseManager, id, collection string, weight float64, ageDays int) {
	t.Helper()
	ts := time.Now().AddDate(0, 0, -ageDays).Unix()
	if _, err := dm.SQLDB().Exec(`INSERT INTO memories
		(id, collection, content, weight, created_at, updated_at, is_long_term, is_prime_directive, synthetic, reinforcement_count)
		VALUES (?, ?, ?, ?, ?, ?, 0, 0, 0, 0)`, id, collection, "fixture "+id, weight, ts, ts); err != nil {
		t.Fatalf("insert fixture %s: %v", id, err)
	}
}

func activeCount(t *testing.T, dm *DatabaseManager, id string) int {
	t.Helper()
	var n int
	if err := dm.SQLDB().QueryRow(`SELECT count(*) FROM memories WHERE id=? AND deleted_at IS NULL`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func storedWeight(t *testing.T, dm *DatabaseManager, id string) float64 {
	t.Helper()
	var w float64
	if err := dm.SQLDB().QueryRow(`SELECT weight FROM memories WHERE id=?`, id).Scan(&w); err != nil {
		t.Fatal(err)
	}
	return w
}

func TestMH001AProtectedFromAutoPrunePredicates(t *testing.T) {
	dm := NewTestDM(t)
	cases := []struct {
		id         string
		collection string
		weight     float64
		setup      string
		want       bool
	}{
		{"ordinary", "memories", 1, "", false},
		{"decision", "decisions", 1, "", true},
		{"theory", "theories", 1, "", true},
		{"skill", "skills", 1, "", true},
		{"directive", "directives", 10, "", true},
		{"changelog", "changelog", 1, "", true},
		{"ltm", "memories", 1, "UPDATE memories SET is_long_term=1 WHERE id='ltm'", true},
		{"highweight", "memories", 10, "", true},
		{"synthetic", "memories", 1, "UPDATE memories SET synthetic=1 WHERE id='synthetic'", true},
		{"reviewed", "memories", 1, "INSERT INTO memory_reviews (memory_id,reviewed_at,decision) VALUES ('reviewed',1,'keep')", true},
		{"retrieved", "memories", 1, "INSERT INTO retrieval_metadata (node_id,node_type,reuse_count,last_retrieved_at) VALUES ('retrieved','memory',2,CAST(strftime('%s','now') AS INTEGER))", true},
		{"success", "memories", 1, "INSERT INTO retrieval_metadata (node_id,node_type,success_count,updated_at) VALUES ('success','memory',1,CAST(strftime('%s','now') AS INTEGER))", true},
		{"challenged", "memories", 1, "UPDATE memories SET metadata='{\"status\":\"challenged\"}' WHERE id='challenged'", true},
		{"explicit_protection", "memories", 1, "UPDATE memories SET metadata='{\"retention\":\"protected\"}' WHERE id='explicit_protection'", true},
	}
	for _, c := range cases {
		insertRetentionFixture(t, dm, c.id, c.collection, c.weight, 40)
		if c.setup != "" {
			if _, err := dm.SQLDB().Exec(c.setup); err != nil {
				t.Fatalf("setup %s: %v", c.id, err)
			}
		}
	}
	for _, c := range cases {
		got, err := IsGenericRetentionProtected(dm.SQLDB(), c.id)
		if err != nil {
			t.Fatalf("probe %s: %v", c.id, err)
		}
		if got != c.want {
			t.Errorf("%s protected=%v want %v", c.id, got, c.want)
		}
	}
}

func TestMH001AAutoPruneProtectsDurableClasses(t *testing.T) {
	dm := NewTestDM(t)
	insertRetentionFixture(t, dm, "ordinary", "memories", 1, 40)
	insertRetentionFixture(t, dm, "decision", "decisions", 1, 40)
	insertRetentionFixture(t, dm, "theory", "theories", 1, 40)
	store := &MemoryStore{DM: dm, DB: &SQLiteConnection{DB: dm.SQLDB()}}
	pruned, err := store.AutoPrunePolicy(AutoPruneConfig{ApprovedIDs: allApprovedIDs(t, store), NeverAccessedMaxDays: 30})
	if err != nil {
		t.Fatalf("auto prune: %v", err)
	}
	if pruned != 1 {
		t.Errorf("pruned=%d want 1", pruned)
	}
	if activeCount(t, dm, "ordinary") != 0 {
		t.Error("ordinary memory should be soft-deleted")
	}
	if activeCount(t, dm, "decision") != 1 || activeCount(t, dm, "theory") != 1 {
		t.Error("decision/theory must survive generic auto-prune")
	}
}

func TestMH001ADomainDeleteAndShredGuards(t *testing.T) {
	dm := NewTestDM(t)
	insertRetentionFixture(t, dm, "ordinary", "memories", 1, 1)
	insertRetentionFixture(t, dm, "decision", "decisions", 1, 1)
	if _, err := dm.SoftDeleteMemory("decision"); err == nil {
		t.Error("generic soft delete of a decision must be refused")
	}
	if _, err := dm.ShredMemoryWithCascade("decision"); err == nil {
		t.Error("generic shred of a decision must be refused")
	}
	if _, err := dm.SoftDeleteMemory("ordinary"); err != nil {
		t.Fatalf("ordinary soft delete: %v", err)
	}
}

func TestMH001ATierAgeingAndWatermark(t *testing.T) {
	dm := NewTestDM(t)
	for id, w := range map[string]float64{
		"w1": 1, "w2": 2, "w5": 5, "w95": 9.5, "w10": 10, "w20": 20,
		"wneg": -3, "whalf": 0.5,
	} {
		insertRetentionFixture(t, dm, id, "memories", w, 1)
	}
	store := &MemoryStore{DM: dm, DB: &SQLiteConnection{DB: dm.SQLDB()}}
	rows, _ := dm.SQLDB().Query(`SELECT m.id, m.weight FROM memories m WHERE ` + AgeingEligibleSQL("m"))
	for rows.Next() {
		var id string
		var w float64
		_ = rows.Scan(&id, &w)
		t.Logf("eligible %s=%v", id, w)
	}
	rows.Close()
	n, err := store.DecayWeights(nil, 7)
	if err != nil {
		t.Fatalf("ageing: %v", err)
	}
	if n != 3 {
		t.Errorf("aged=%d want 3", n)
	}
	for id, want := range map[string]float64{
		"w1": 1, "w2": 1, "w5": 4, "w95": 8.5, "w10": 10, "w20": 20,
		"wneg": -3, "whalf": 0.5,
	} {
		if got := storedWeight(t, dm, id); math.Abs(got-want) > 1e-9 {
			t.Errorf("%s weight=%v want %v", id, got, want)
		}
	}
	var watermark int64
	if err := dm.SQLDB().QueryRow(`SELECT COALESCE(CAST(json_extract(raw_json,'$.value') AS INTEGER),0) FROM system_config WHERE key=?`, MaintenanceLastWeightAgeingAtKey).Scan(&watermark); err != nil {
		t.Fatal(err)
	}
	if watermark == 0 {
		t.Fatal("watermark not persisted")
	}
	if again, err := store.DecayWeights(nil, 7); err != nil || again != 0 {
		t.Errorf("second same-interval run aged=%d err=%v", again, err)
	}
	var after int64
	_ = dm.SQLDB().QueryRow(`SELECT COALESCE(CAST(json_extract(raw_json,'$.value') AS INTEGER),0) FROM system_config WHERE key=?`, MaintenanceLastWeightAgeingAtKey).Scan(&after)
	if after != watermark {
		t.Error("second same-interval run advanced watermark")
	}
}

func TestMH001AGCDryRunClaimsNoCooldown(t *testing.T) {
	dm := NewTestDM(t)
	var before int
	_ = dm.SQLDB().QueryRow(`SELECT count(*) FROM system_config WHERE key='last_gc_at'`).Scan(&before)
	first, err := dm.RunGC(GCOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if !first.DryRun || first.CooldownSkip {
		t.Errorf("first dry-run: %+v", first)
	}
	second, err := dm.RunGC(GCOptions{DryRun: true})
	if err != nil {
		t.Fatal(err)
	}
	if second.CooldownSkip {
		t.Error("second dry-run claimed/observed a cooldown")
	}
	var after int
	_ = dm.SQLDB().QueryRow(`SELECT count(*) FROM system_config WHERE key='last_gc_at'`).Scan(&after)
	if after != before {
		t.Error("dry-run mutated last_gc_at")
	}
}

func TestMH001AReviewedCandidateManifestAndApproval(t *testing.T) {
	dm := NewTestDM(t)
	insertRetentionFixture(t, dm, "cand-a", "memories", 1, 40)
	insertRetentionFixture(t, dm, "cand-b", "memories", 1, 40)
	dir := t.TempDir()
	now := time.Now()
	m, err := BuildMaintenanceManifest(dm.SQLDB(), dir, filepath.Join(dir, "db"), "test-release", "soft_delete", now, 50)
	if err != nil {
		t.Fatal(err)
	}
	if m.CandidateCount != 2 || m.PreviewCount != 2 {
		t.Fatalf("manifest candidates=%d preview=%d", m.CandidateCount, m.PreviewCount)
	}
	path := filepath.Join(dir, "manifest.json")
	if err := WriteManifest(path, m); err != nil {
		t.Fatal(err)
	}
	loaded, err := ReadManifest(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.ManifestDigest != m.ManifestDigest {
		t.Fatal("digest changed after round trip")
	}
	if err := CreateApproval(dm, loaded, []string{"cand-a"}, now); err != nil {
		t.Fatal(err)
	}
	applied, err := ApplyApprovedRetention(dm, path, "soft_delete", "test-release", now, false)
	if err != nil || applied != 1 {
		t.Fatalf("apply applied=%d err=%v", applied, err)
	}
	if activeCount(t, dm, "cand-a") != 0 || activeCount(t, dm, "cand-b") != 1 {
		t.Error("only the approved candidate should be soft-deleted")
	}
	if _, err := ApplyApprovedRetention(dm, path, "soft_delete", "test-release", now, false); err == nil {
		t.Error("consumed approval must not be replayable")
	}
}

func TestMH001AMarkMemoryAccessedThrottled(t *testing.T) {
	dm := NewTestDM(t)
	insertRetentionFixture(t, dm, "access", "memories", 1, 1)
	now := time.Now()
	if err := dm.MarkMemoryAccessed("access", now); err != nil {
		t.Fatal(err)
	}
	var first int64
	_ = dm.SQLDB().QueryRow(`SELECT last_accessed_at FROM memories WHERE id='access'`).Scan(&first)
	_ = dm.MarkMemoryAccessed("access", now)
	var second int64
	_ = dm.SQLDB().QueryRow(`SELECT last_accessed_at FROM memories WHERE id='access'`).Scan(&second)
	if first == 0 || second != first {
		t.Errorf("access timestamps first=%d second=%d", first, second)
	}
}

func approvalRow(t *testing.T, dm *DatabaseManager, digest string) map[string]interface{} {
	t.Helper()
	var raw string
	if err := dm.SQLDB().QueryRow(`SELECT raw_json FROM system_config WHERE key=?`, MaintenanceApprovalPrefix+digest).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func saveApprovalRow(t *testing.T, dm *DatabaseManager, digest string, m map[string]interface{}) {
	t.Helper()
	b, err := jsonMarshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dm.SQLDB().Exec(`UPDATE system_config SET raw_json=? WHERE key=?`, string(b), MaintenanceApprovalPrefix+digest); err != nil {
		t.Fatal(err)
	}
}

func newApprovalFixture(t *testing.T) (*DatabaseManager, string, string) {
	dm := NewTestDM(t)
	insertRetentionFixture(t, dm, "ap-a", "memories", 1, 40)
	insertRetentionFixture(t, dm, "ap-b", "memories", 1, 40)
	insertRetentionFixture(t, dm, "ap-new", "memories", 1, 40)
	m, err := BuildMaintenanceManifest(dm.SQLDB(), "ws-a", "db-a", "test-release", "soft_delete", time.Now(), 50)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "m.json")
	if err := WriteManifest(path, m); err != nil {
		t.Fatal(err)
	}
	return dm, path, m.ManifestDigest
}

func TestMH001AApprovalSubcases(t *testing.T) {
	now := time.Now()

	t.Run("missing approval", func(t *testing.T) {
		dm, path, _ := newApprovalFixture(t)
		if _, err := ApplyApprovedRetention(dm, path, "soft_delete", "test-release", now, false); err == nil {
			t.Error("missing approval must refuse")
		}
	})

	t.Run("wrong digest", func(t *testing.T) {
		dm, path, digest := newApprovalFixture(t)
		m, _ := ReadManifest(path)
		if err := CreateApproval(dm, m, []string{"ap-a"}, now); err != nil {
			t.Fatal(err)
		}
		a := approvalRow(t, dm, digest)
		a["manifest_digest"] = "wrong"
		saveApprovalRow(t, dm, digest, a)
		if _, err := ApplyApprovedRetention(dm, path, "soft_delete", "test-release", now, false); err == nil {
			t.Error("wrong digest must refuse")
		}
	})

	t.Run("wrong database", func(t *testing.T) {
		dm, path, digest := newApprovalFixture(t)
		m, _ := ReadManifest(path)
		if err := CreateApproval(dm, m, []string{"ap-a"}, now); err != nil {
			t.Fatal(err)
		}
		a := approvalRow(t, dm, digest)
		a["database_id"] = map[string]interface{}{"workspace": "other"}
		saveApprovalRow(t, dm, digest, a)
		if _, err := ApplyApprovedRetention(dm, path, "soft_delete", "test-release", now, false); err == nil {
			t.Error("wrong database identity must refuse")
		}
	})

	t.Run("expired", func(t *testing.T) {
		dm, path, digest := newApprovalFixture(t)
		m, _ := ReadManifest(path)
		if err := CreateApproval(dm, m, []string{"ap-a"}, now); err != nil {
			t.Fatal(err)
		}
		a := approvalRow(t, dm, digest)
		a["expires_at"] = float64(now.Add(-time.Hour).Unix())
		saveApprovalRow(t, dm, digest, a)
		if _, err := ApplyApprovedRetention(dm, path, "soft_delete", "test-release", now, false); err == nil {
			t.Error("expired approval must refuse")
		}
	})

	t.Run("wrong operation", func(t *testing.T) {
		dm, path, digest := newApprovalFixture(t)
		m, _ := ReadManifest(path)
		if err := CreateApproval(dm, m, []string{"ap-a"}, now); err != nil {
			t.Fatal(err)
		}
		if _, err := ApplyApprovedRetention(dm, path, "hard_delete", "test-release", now, false); err == nil {
			t.Error("soft approval must not authorise hard deletion")
		}
		_ = digest
	})

	t.Run("partial approval and newly eligible row", func(t *testing.T) {
		dm, path, _ := newApprovalFixture(t)
		m, _ := ReadManifest(path)
		if err := CreateApproval(dm, m, []string{"ap-a"}, now); err != nil {
			t.Fatal(err)
		}
		if _, err := ApplyApprovedRetention(dm, path, "soft_delete", "test-release", now, false); err != nil {
			t.Fatal(err)
		}
		if activeCount(t, dm, "ap-a") != 0 || activeCount(t, dm, "ap-b") != 1 || activeCount(t, dm, "ap-new") != 1 {
			t.Error("only the explicitly approved id should be retired")
		}
	})

	t.Run("changed and newly protected approved row", func(t *testing.T) {
		dm, path, _ := newApprovalFixture(t)
		m, _ := ReadManifest(path)
		if err := CreateApproval(dm, m, []string{"ap-a", "ap-b"}, now); err != nil {
			t.Fatal(err)
		}
		if _, err := dm.SQLDB().Exec(`UPDATE memories SET weight=3 WHERE id='ap-a'`); err != nil {
			t.Fatal(err)
		}
		if err := dm.MarkMemoryAccessed("ap-b", now); err != nil {
			t.Fatal(err)
		}
		if _, err := ApplyApprovedRetention(dm, path, "soft_delete", "test-release", now, false); err != nil {
			t.Fatal(err)
		}
		if activeCount(t, dm, "ap-a") != 1 || activeCount(t, dm, "ap-b") != 1 {
			t.Error("changed or newly protected approved row must be skipped")
		}
	})

	t.Run("access degradation after approval", func(t *testing.T) {
		dm, path, _ := newApprovalFixture(t)
		m, _ := ReadManifest(path)
		if err := CreateApproval(dm, m, []string{"ap-a"}, now); err != nil {
			t.Fatal(err)
		}
		if _, err := dm.SQLDB().Exec(`INSERT INTO system_audit_log (id,level,component,message,created_at) VALUES ('deg-1','error','retrieval','access_write_failed',?)`, now.Add(time.Minute).Unix()); err != nil {
			t.Fatal(err)
		}
		if _, err := ApplyApprovedRetention(dm, path, "soft_delete", "test-release", now, false); err == nil {
			t.Error("known access degradation after approval must require fresh review")
		}
	})

	t.Run("approval reuse and restore replay", func(t *testing.T) {
		dm, path, _ := newApprovalFixture(t)
		m, _ := ReadManifest(path)
		if err := CreateApproval(dm, m, []string{"ap-a"}, now); err != nil {
			t.Fatal(err)
		}
		if _, err := ApplyApprovedRetention(dm, path, "soft_delete", "test-release", now, false); err != nil {
			t.Fatal(err)
		}
		if _, err := dm.SQLDB().Exec(`UPDATE memories SET deleted_at=NULL WHERE id='ap-a'`); err != nil {
			t.Fatal(err)
		}
		if _, err := ApplyApprovedRetention(dm, path, "soft_delete", "test-release", now, false); err == nil {
			t.Error("consumed approval must not be replayable after restore")
		}
	})

	t.Run("dry run then authorised execution", func(t *testing.T) {
		dm, path, _ := newApprovalFixture(t)
		m, _ := ReadManifest(path)
		if err := CreateApproval(dm, m, []string{"ap-a"}, now); err != nil {
			t.Fatal(err)
		}
		n, err := ApplyApprovedRetention(dm, path, "soft_delete", "test-release", now, true)
		if err != nil || n != 1 {
			t.Fatalf("dry run applied=%d err=%v", n, err)
		}
		if activeCount(t, dm, "ap-a") != 1 {
			t.Fatal("dry run mutated the row")
		}
		if _, err := ApplyApprovedRetention(dm, path, "soft_delete", "test-release", now, false); err != nil {
			t.Fatal(err)
		}
		if activeCount(t, dm, "ap-a") != 0 {
			t.Error("authorised execution after preview should retire the row")
		}
	})
}
