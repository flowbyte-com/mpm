package internal

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

// TestPigeonholesHistoryDDLIsByteIdentical pins the approved Pigeonholes
// 002 storage delta. The hash is SHA-256 of the DDL string exactly as
// declared; any edit — including reformatting or a CHECK-clause "tidy" —
// fails here.
func TestPigeonholesHistoryDDLIsByteIdentical(t *testing.T) {
	const approved = "808db51032a7365d85b2f5ba35d0998031088e33816f0eceba6d642e2f1916ed"
	sum := sha256.Sum256([]byte(pigeonholesHistoryDDL))
	if got := hex.EncodeToString(sum[:]); got != approved {
		t.Fatalf("pigeonhole history DDL drifted from the approved text\n got: %s\nwant: %s", got, approved)
	}
}

// pigeonIndexExists reports whether a named sqlite_master object exists.
func pigeonIndexExists(t *testing.T, dm *DatabaseManager, name string) bool {
	t.Helper()
	var n int
	if err := dm.SQLDB().QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name = ?`, name,
	).Scan(&n); err != nil {
		t.Fatalf("look up index %s: %v", name, err)
	}
	return n == 1
}

// TestPigeonholesHistoryMigrationCreatesTheIndexes proves the fresh-
// database path adds both indexes and the sentinel, and that a second run
// inside a transaction is a no-op rather than a second DDL attempt.
func TestPigeonholesHistoryMigrationCreatesTheIndexes(t *testing.T) {
	dm := NewTestLocalOnlyDM(t)

	var n int
	if err := dm.SQLDB().QueryRow(
		`SELECT COUNT(*) FROM schema_migrations WHERE id = 'pigeonholes_history_v1'`,
	).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("pigeonholes_history_v1 sentinel count = %d, want 1", n)
	}
	for _, index := range []string{"idx_pigeonhole_sent", "idx_pigeonhole_acknowledged"} {
		if !pigeonIndexExists(t, dm, index) {
			t.Fatalf("%s missing after migration", index)
		}
	}

	tx, err := dm.SQLDB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := MigratePigeonholesHistory(tx); err != nil {
		tx.Rollback()
		t.Fatalf("idempotent rerun: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	for _, index := range []string{"idx_pigeonhole_sent", "idx_pigeonhole_acknowledged"} {
		if !pigeonIndexExists(t, dm, index) {
			t.Fatalf("%s missing after idempotent rerun", index)
		}
	}
}

// TestPigeonholesHistoryMigrationIsAtomic proves the index DDL and the
// sentinel share one transaction: when the sentinel insert fails, the
// indexes created earlier in the same transaction are rolled back, so the
// database can never observe "indexes applied but sentinel missing" (which
// a retry would treat as a completed migration) nor a sentinel that claims
// an unapplied delta.
func TestPigeonholesHistoryMigrationIsAtomic(t *testing.T) {
	dm := NewTestLocalOnlyDM(t)
	db := dm.SQLDB()

	// Remove the delta so the migration is eligible to run again.
	if _, err := db.Exec(`DELETE FROM schema_migrations WHERE id = 'pigeonholes_history_v1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP INDEX idx_pigeonhole_sent`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP INDEX idx_pigeonhole_acknowledged`); err != nil {
		t.Fatal(err)
	}
	// Fail the sentinel insert, and only that insert, after the DDL has
	// already run inside the same transaction.
	if _, err := db.Exec(`
		CREATE TRIGGER test_fail_history_sentinel
		BEFORE INSERT ON schema_migrations
		WHEN NEW.id = 'pigeonholes_history_v1'
		BEGIN
			SELECT RAISE(ABORT, 'injected sentinel failure');
		END;`); err != nil {
		t.Fatal(err)
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	err = MigratePigeonholesHistory(tx)
	if err == nil {
		tx.Rollback()
		t.Fatal("the injected sentinel failure was not reported")
	}
	if !strings.Contains(err.Error(), "pigeonholes_history_v1") {
		tx.Rollback()
		t.Fatalf("error does not name the sentinel: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}

	for _, index := range []string{"idx_pigeonhole_sent", "idx_pigeonhole_acknowledged"} {
		if pigeonIndexExists(t, dm, index) {
			t.Fatalf("%s survived the rollback: the DDL is not in the sentinel transaction", index)
		}
	}
	var sentinel int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM schema_migrations WHERE id = 'pigeonholes_history_v1'`,
	).Scan(&sentinel); err != nil {
		t.Fatal(err)
	}
	if sentinel != 0 {
		t.Fatalf("sentinel count after rollback = %d, want 0", sentinel)
	}
}

// TestPigeonholesHistorySentinelGatesTheDDL proves the sentinel is the
// completion record: when it is present but the indexes are not (the state
// a sentinel-first write would leave after a crash), the migration does not
// quietly return to a half-applied schema — it is skipped, which is why the
// migration must write the sentinel after the DDL. The test pins the
// contract from the other direction: the sentinel is what suppresses the
// DDL, so the two cannot be reordered without changing behaviour here.
func TestPigeonholesHistorySentinelGatesTheDDL(t *testing.T) {
	dm := NewTestLocalOnlyDM(t)
	db := dm.SQLDB()
	if _, err := db.Exec(`DROP INDEX idx_pigeonhole_sent`); err != nil {
		t.Fatal(err)
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := MigratePigeonholesHistory(tx); err != nil {
		tx.Rollback()
		t.Fatalf("rerun with sentinel present: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if pigeonIndexExists(t, dm, "idx_pigeonhole_sent") {
		t.Fatal("the migration re-created the index despite the sentinel; the sentinel does not gate the DDL")
	}
}

// TestPigeonholesHistoryInventory pins the added inventory: two indexes,
// no table, and the Pigeonholes 001 table DDL untouched.
func TestPigeonholesHistoryInventory(t *testing.T) {
	dm := NewTestLocalOnlyDM(t)
	db := dm.SQLDB()

	var indexes int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master
		  WHERE type='index' AND tbl_name='pigeonhole_messages'
		    AND name IN ('idx_pigeonhole_sent','idx_pigeonhole_acknowledged')`,
	).Scan(&indexes); err != nil {
		t.Fatal(err)
	}
	if indexes != 2 {
		t.Fatalf("new index count = %d, want 2", indexes)
	}

	// No table was added by this migration, and the 001 table is still the
	// approved one.
	var tables int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='pigeonhole_messages'`,
	).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 1 {
		t.Fatalf("pigeonhole_messages table count = %d, want 1", tables)
	}
	var sqlText string
	if err := db.QueryRow(
		`SELECT sql FROM sqlite_master WHERE type='table' AND name='pigeonhole_messages'`,
	).Scan(&sqlText); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sqlText, "UNIQUE (id, project_id)") {
		t.Fatal("the 001 table DDL changed; this migration must be index-only")
	}

	for _, table := range BaseTables {
		if table == "pigeonhole_messages" {
			t.Fatal("pigeonhole_messages must not be in BaseTables")
		}
	}
}
