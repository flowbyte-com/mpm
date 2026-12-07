package internal

import (
	"fmt"
	"path/filepath"
	"testing"
	"time"
)

// TestRemediationB2_KeepPredicateGrouping pins the SQL precedence fix: a
// reviewed keep row must be excluded by both the generic retention and the
// ageing predicates, including the NULL-expiry and high-weight variants
// that previously slipped through the ungrouped OR.
func TestRemediationB2_KeepPredicateGrouping(t *testing.T) {
	dm := NewTestDM(t)
	insertRetentionFixture(t, dm, "ordinary", "memories", 1.0, 100)
	insertRetentionFixture(t, dm, "keep-old", "memories", 1.0, 100)
	insertRetentionFixture(t, dm, "keep-null-expiry", "memories", 2.0, 0)
	insertRetentionFixture(t, dm, "keep-huge", "memories", 5.0, 100)
	for _, id := range []string{"keep-old", "keep-null-expiry", "keep-huge"} {
		if _, err := dm.SQLDB().Exec(`INSERT INTO memory_reviews (memory_id,reviewed_at,decision) VALUES (?,?, 'keep')`, id, time.Now().Unix()); err != nil {
			t.Fatalf("review %s: %v", id, err)
		}
	}
	for _, id := range []string{"keep-old", "keep-null-expiry", "keep-huge"} {
		var n int
		if err := dm.SQLDB().QueryRow(`SELECT count(*) FROM memories m WHERE m.id=? AND `+GenericRetentionEligibleSQL("m", false), id).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("reviewed keep row %s is eligible for generic retention", id)
		}
	}
	var n int
	if err := dm.SQLDB().QueryRow(`SELECT count(*) FROM memories m WHERE m.id='keep-huge' AND ` + AgeingEligibleSQL("m")).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Error("reviewed keep row is eligible for weight ageing")
	}
	if err := dm.SQLDB().QueryRow(`SELECT count(*) FROM memories m WHERE m.id='ordinary' AND ` + GenericRetentionEligibleSQL("m", false)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Errorf("ordinary comparison row must remain eligible, got %d", n)
	}
}

// TestRemediationB3_ConsolidationPreservesDecisions reproduces Charlie's
// 55-decision fixture. Unreviewed consolidation mutates nothing; an approved
// ordinary set retires only those ordinary rows.
func TestRemediationB3_ConsolidationPreservesDecisions(t *testing.T) {
	store := newTestStore(t)
	emb := `[1,0,0]`
	ts := time.Now().AddDate(0, 0, -100).Unix()
	insert := func(id, collection string) {
		t.Helper()
		if _, err := store.DB.Exec(`INSERT INTO memories
			(id, collection, content, weight, created_at, updated_at, tags, embedding, metadata)
			VALUES (?, ?, ?, 2, ?, ?, '["same"]', ?, '{"status":"active"}')`,
			id, collection, "same", ts, ts, emb); err != nil {
			t.Fatalf("insert %s: %v", id, err)
		}
	}
	decisions := make([]string, 0, 55)
	for i := 0; i < 55; i++ {
		id := fmt.Sprintf("dec-rem-%02d", i)
		decisions = append(decisions, id)
		insert(id, "decisions")
	}
	approved := make([]string, 0, 10)
	for i := 0; i < 10; i++ {
		id := fmt.Sprintf("ord-rem-%02d", i)
		approved = append(approved, id)
		insert(id, "memories")
	}

	if n, err := store.ConsolidateMemories(0.85, 50); err != nil || n != 0 {
		t.Fatalf("unreviewed consolidation mutated %d rows (err=%v)", n, err)
	}
	for _, id := range decisions {
		if activeCountInStore(t, store, id) != 1 {
			t.Errorf("decision %s was retired by unreviewed consolidation", id)
		}
	}
	if _, err := store.ConsolidateMemories(0.85, 50, approved...); err != nil {
		t.Fatalf("approved consolidation: %v", err)
	}
	for _, id := range decisions {
		if activeCountInStore(t, store, id) != 1 {
			t.Errorf("decision %s was retired by approved consolidation", id)
		}
	}
}

func TestRemediationB8_MissingCandidateIsSkipped(t *testing.T) {
	dm := NewTestDM(t)
	insertRetentionFixture(t, dm, "ord-keep", "memories", 1.0, 100)
	insertRetentionFixture(t, dm, "ord-missing", "memories", 1.0, 100)
	now := time.Now()
	dir := t.TempDir()
	m, err := BuildMaintenanceManifest(dm.SQLDB(), "ws", "db", "test-release", "soft_delete", now, 50)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "manifest.json")
	if err := WriteManifest(path, m); err != nil {
		t.Fatal(err)
	}
	if _, err := dm.SQLDB().Exec(`DELETE FROM memories WHERE id='ord-missing'`); err != nil {
		t.Fatal(err)
	}
	ts := time.Now().AddDate(0, 0, -100).Unix()
	if _, err := dm.SQLDB().Exec(fmt.Sprintf(`INSERT INTO memories (id,collection,content,created_at,updated_at,weight)
		VALUES ('ord-new','memories','new',%d,%d,1)`, ts, ts)); err != nil {
		t.Fatal(err)
	}
	if err := CreateApproval(dm, m, []string{"ord-missing", "ord-keep"}, now); err != nil {
		t.Fatal(err)
	}
	var skipped int
	applied, err := ApplyApprovedRetention(dm, path, "soft_delete", "test-release", now, false, &skipped)
	if err != nil {
		t.Fatalf("application failed instead of skipping missing candidate: %v", err)
	}
	if applied != 1 {
		t.Errorf("applied %d rows, want 1", applied)
	}
	if skipped != 1 {
		t.Errorf("skipped %d rows, want 1", skipped)
	}
	if activeCount(t, dm, "ord-keep") != 0 {
		t.Error("eligible approved row was not soft-deleted")
	}
	if activeCount(t, dm, "ord-new") != 1 {
		t.Error("newly eligible unapproved row was mutated")
	}
}

func activeCountInStore(t *testing.T, store *MemoryStore, id string) int {
	t.Helper()
	var n int
	if err := store.DB.QueryRow(`SELECT count(*) FROM memories WHERE id=? AND deleted_at IS NULL`, id).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
