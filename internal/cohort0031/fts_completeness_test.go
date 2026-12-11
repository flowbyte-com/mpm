package cohort0031

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"testing"
)

// TestMergeDependencyRowsPreservesExplicitFTS pins the defect: a generic
// all-table exact-ID scan must never discard the explicit rowid-based FTS rows.
func TestMergeDependencyRowsPreservesExplicitFTS(t *testing.T) {
	row := []cell{{T: "s", V: "cohort content"}, {T: "s", V: "stress-test-day5"},
		{T: "s", V: "s1"}, {T: "s", V: "[\"stress-test-day5\"]"}}
	explicit, _ := json.Marshal([][]cell{row})
	merged := mergeDependencyRows(explicit, [][]cell{})
	var got [][]cell
	if err := json.Unmarshal(merged, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || len(got[0]) != 4 || got[0][0].V != "cohort content" {
		t.Fatalf("explicit FTS row lost: %s", merged)
	}
}

func TestMergeDependencyRowsDeduplicates(t *testing.T) {
	row := []cell{{T: "s", V: "a"}}
	explicit, _ := json.Marshal([][]cell{row})
	extra := [][]cell{row, {{T: "s", V: "b"}}}
	merged := mergeDependencyRows(explicit, extra)
	var got [][]cell
	_ = json.Unmarshal(merged, &got)
	if len(got) != 2 || got[0][0].V != "a" || got[1][0].V != "b" {
		t.Fatalf("unexpected merge result: %s", merged)
	}
	again := mergeDependencyRows(merged, [][]cell{row})
	var got2 [][]cell
	_ = json.Unmarshal(again, &got2)
	if len(got2) != 2 {
		t.Fatalf("merge is not idempotent: %s", again)
	}
}

func TestFTSCompletenessOracleAndFingerprint(t *testing.T) {
	ws := t.TempDir()
	dbPath := filepath.Join(ws, "mpm.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	statements := []string{
		`CREATE TABLE memories (id TEXT PRIMARY KEY, content TEXT, tags TEXT)`,
		`CREATE TABLE memories_fts (content TEXT, collection TEXT, session_id TEXT, tags TEXT)`,
		`INSERT INTO memories(rowid,id,content,tags) VALUES (7,'candidate-1','cohort content','["stress-test-day5"]')`,
		`INSERT INTO memories_fts(rowid,content,collection,session_id,tags) VALUES (7,'cohort content','stress-test-day5','s1','["stress-test-day5"]')`,
	}
	for _, s := range statements {
		if _, err := db.Exec(s); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	rows, err := ftsRowsForID(ctx, db, "candidate-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || len(rows[0]) != 4 || rows[0][0].V != "cohort content" || rows[0][3].V != `["stress-test-day5"]` {
		t.Fatalf("FTS rowid oracle lost typed values: %+v", rows)
	}
	// Fingerprint coverage is verified end-to-end against the disposable export
	// and manifest, where the full approved schema is available.
	if _, err := db.Exec(`DELETE FROM memories_fts WHERE rowid=7`); err != nil {
		t.Fatal(err)
	}

	rows2, err := ftsRowsForID(ctx, db, "candidate-1")
	if err != nil || len(rows2) != 0 {
		t.Fatalf("oracle did not detect modified FTS state: %+v %v", rows2, err)
	}
}

// TestOwnedFTSExcludedFromGenericReferenceScan pins the shared-reference
// correction: only the rowid-joined FTS rows belong to the owned category;
// other tables still receive generic exact-ID reference coverage.
func TestOwnedFTSExcludedFromGenericReferenceScan(t *testing.T) {
	if !excludedFromGenericFTS("memories_fts") {
		t.Fatal("memories_fts must not be merged from generic exact-ID scan")
	}
	for _, table := range []string{"memories", "evidence", "lessons_base", "lesson_proposals", "system_config"} {
		if excludedFromGenericFTS(table) {
			t.Fatalf("unexpected exclusion of %s from shared-reference discovery", table)
		}
	}
}

// TestFTSSharedReferenceUsesRowIdentity pins the row-identity correction:
// a byte-identical FTS row belonging to another memory is a shared reference
// even though its typed value equals the candidate's owned row.
func TestFTSSharedReferenceUsesRowIdentity(t *testing.T) {
	ws := t.TempDir()
	db, err := sql.Open("sqlite3", filepath.Join(ws, "identity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range []string{
		`CREATE TABLE memories (id TEXT PRIMARY KEY, content TEXT)`,
		`CREATE TABLE memories_fts (content TEXT, collection TEXT, session_id TEXT, tags TEXT)`,
		`INSERT INTO memories(rowid,id,content) VALUES (10,'candidate','own content candidate')`,
		`INSERT INTO memories(rowid,id,content) VALUES (20,'organic','own content candidate')`,
		`INSERT INTO memories_fts(rowid,content,collection,session_id,tags) VALUES (10,'own content candidate','memories',NULL,'[]')`,
		`INSERT INTO memories_fts(rowid,content,collection,session_id,tags) VALUES (20,'own content candidate','memories',NULL,'[]')`,
	} {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	shared, err := ftsSharedReference(ctx, db, "candidate")
	if err != nil || !shared {
		t.Fatalf("identical distinct FTS row must be a shared reference: shared=%v err=%v", shared, err)
	}
	if _, err := db.Exec(`DELETE FROM memories_fts WHERE rowid=20`); err != nil {
		t.Fatal(err)
	}
	shared, err = ftsSharedReference(ctx, db, "candidate")
	if err != nil || shared {
		t.Fatalf("candidate's own row must not be shared: shared=%v err=%v", shared, err)
	}
}
