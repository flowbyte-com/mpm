package internal

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

// TestAgentOrientationDDLIsByteIdentical pins the approved Pigeonholes 003
// storage. The hash is SHA-256 of the DDL string exactly as declared; any
// edit — including reformatting or a CHECK-clause "tidy" — fails here.
//
// The approved text is the design of record's §4 DDL with ONE deliberate
// amendment: the project/address ownership index covers RETAINED rows
// rather than only live rows, so a revoked orientation cannot release its
// address to another logical agent. See the migration's doc comment.
func TestAgentOrientationDDLIsByteIdentical(t *testing.T) {
	const approved = "d55345cf051c71979b69743a1c672c26a81bd878c255ab87c0f37264bcdcb271"
	sum := sha256.Sum256([]byte(agentOrientationDDL))
	if got := hex.EncodeToString(sum[:]); got != approved {
		t.Fatalf("agent orientation DDL drifted from the approved text\n got: %s\nwant: %s", got, approved)
	}
}

// orientationIndexExists reports whether a named sqlite_master object exists.
func orientationIndexExists(t *testing.T, dm *DatabaseManager, name string) bool {
	t.Helper()
	var n int
	if err := dm.SQLDB().QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name = ?`, name,
	).Scan(&n); err != nil {
		t.Fatalf("look up index %s: %v", name, err)
	}
	return n == 1
}

// TestAgentOrientationMigrationCreatesTheTable proves the fresh-database
// path creates the table, its indexes and the sentinel, and that a second
// run is a no-op.
func TestAgentOrientationMigrationCreatesTheTable(t *testing.T) {
	dm := NewTestLocalOnlyDM(t)
	db := dm.SQLDB()

	var n int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM schema_migrations WHERE id = 'agent_orientation_v1'`,
	).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("agent_orientation_v1 sentinel count = %d, want 1", n)
	}
	var tables int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='agent_orientations'`,
	).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 1 {
		t.Fatalf("agent_orientations table count = %d, want 1", tables)
	}
	for _, index := range []string{
		"idx_agent_orientation_current",
		"idx_agent_orientation_address",
		"idx_agent_orientation_project",
	} {
		if !orientationIndexExists(t, dm, index) {
			t.Fatalf("%s missing after migration", index)
		}
	}

	// A rerun inside a transaction is a no-op, not a second DDL attempt.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateAgentOrientation(tx); err != nil {
		tx.Rollback()
		t.Fatalf("idempotent rerun: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM schema_migrations WHERE id = 'agent_orientation_v1'`,
	).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("sentinel count after rerun = %d, want 1", n)
	}
}

// TestAgentOrientationMigrationIsAtomic proves the table DDL and the
// sentinel share one transaction: when the sentinel insert fails, the
// table created earlier in the same transaction is rolled back, so the
// database can never observe "table applied but sentinel missing" (which
// a retry would treat as a completed migration) nor a sentinel that claims
// an unapplied delta.
func TestAgentOrientationMigrationIsAtomic(t *testing.T) {
	dm := NewTestLocalOnlyDM(t)
	db := dm.SQLDB()

	// Remove the delta so the migration is eligible to run again.
	if _, err := db.Exec(`DELETE FROM schema_migrations WHERE id = 'agent_orientation_v1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE agent_orientations`); err != nil {
		t.Fatal(err)
	}
	// Fail the sentinel insert, and only that insert, after the DDL has
	// already run inside the same transaction.
	if _, err := db.Exec(`
		CREATE TRIGGER test_fail_orientation_sentinel
		BEFORE INSERT ON schema_migrations
		WHEN NEW.id = 'agent_orientation_v1'
		BEGIN
			SELECT RAISE(ABORT, 'injected sentinel failure');
		END;`); err != nil {
		t.Fatal(err)
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	err = MigrateAgentOrientation(tx)
	if err == nil {
		tx.Rollback()
		t.Fatal("the injected sentinel failure was not reported")
	}
	if !strings.Contains(err.Error(), "agent_orientation_v1") {
		tx.Rollback()
		t.Fatalf("error does not name the sentinel: %v", err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}

	var tables int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='agent_orientations'`,
	).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 0 {
		t.Fatal("the table survived the rollback: the DDL is not in the sentinel transaction")
	}
	var sentinel int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM schema_migrations WHERE id = 'agent_orientation_v1'`,
	).Scan(&sentinel); err != nil {
		t.Fatal(err)
	}
	if sentinel != 0 {
		t.Fatalf("sentinel count after rollback = %d, want 0", sentinel)
	}
}

// TestAgentOrientationSentinelGatesTheDDL proves the sentinel is the
// completion record: when it is present but the table is not (the state a
// sentinel-first write would leave after a crash), the migration does not
// quietly return to a half-applied schema — it is skipped, which is why the
// migration must write the sentinel after the DDL.
func TestAgentOrientationSentinelGatesTheDDL(t *testing.T) {
	dm := NewTestLocalOnlyDM(t)
	db := dm.SQLDB()
	if _, err := db.Exec(`DROP TABLE agent_orientations`); err != nil {
		t.Fatal(err)
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateAgentOrientation(tx); err != nil {
		tx.Rollback()
		t.Fatalf("rerun with sentinel present: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	var tables int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='agent_orientations'`,
	).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 0 {
		t.Fatal("the migration re-created the table despite the sentinel; the sentinel does not gate the DDL")
	}
}

// TestAgentOrientationInventory pins the added inventory: one table, three
// indexes, and the table is NOT in BaseTables.
//
// BaseTables is the slice attachShared propagates into the cross-workspace
// `shared` schema. Orientation is workspace-local, so it must never be
// broadcast: the shared schema would otherwise leak one workspace's
// agent→mailbox mapping into every workspace that reads it.
func TestAgentOrientationInventory(t *testing.T) {
	dm := NewTestLocalOnlyDM(t)
	db := dm.SQLDB()

	var indexes int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master
		  WHERE type='index' AND tbl_name='agent_orientations'
		    AND name IN ('idx_agent_orientation_current','idx_agent_orientation_address','idx_agent_orientation_project')`,
	).Scan(&indexes); err != nil {
		t.Fatal(err)
	}
	if indexes != 3 {
		t.Fatalf("orientation index count = %d, want 3", indexes)
	}

	for _, table := range BaseTables {
		if table == "agent_orientations" {
			t.Fatal("agent_orientations must not be in BaseTables")
		}
	}

	// The table is in the canonical restore allow-list: a legitimate
	// backup dump declares it and must not be refused by the validator.
	found := false
	for _, name := range CanonicalMPMSchema {
		if name == "agent_orientations" {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("agent_orientations is missing from CanonicalMPMSchema, so a legitimate restore dump would be refused")
	}
}

// TestAgentOrientationAddressOwnershipSurvivesRevocation is the storage
// half of the address-continuity safeguard.
//
// The proposal's index list made the project/address ownership unique only
// over LIVE rows. That would release the address on revocation and let
// another logical agent acquire a mailbox that already holds the first
// agent's historical correspondence. The approved clarification requires
// ownership over RETAINED rows, and this test pins that at the storage
// level: the unique index is not partial.
func TestAgentOrientationAddressOwnershipSurvivesRevocation(t *testing.T) {
	dm := NewTestLocalOnlyDM(t)
	db := dm.SQLDB()

	if _, err := db.Exec(`INSERT INTO projects (id) VALUES ('cpj-aaaaaaaaaaaaaaaa')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
		INSERT INTO agent_orientations
			(agent_id, project_id, address, is_current, created_at, updated_at, created_by)
		VALUES ('alpha', 'cpj-aaaaaaaaaaaaaaaa', 'alpha', 1, 1, 1, 'operator')`); err != nil {
		t.Fatal(err)
	}
	// Revoke the relationship: the row is retained.
	if _, err := db.Exec(`
		UPDATE agent_orientations
		   SET withdrawn_at = 1, withdrawn_by = 'operator'
		 WHERE agent_id = 'alpha' AND project_id = 'cpj-aaaaaaaaaaaaaaaa'`); err != nil {
		t.Fatal(err)
	}
	// Another logical agent must NOT be able to acquire the address.
	_, err := db.Exec(`
		INSERT INTO agent_orientations
			(agent_id, project_id, address, is_current, created_at, updated_at, created_by)
		VALUES ('bravo', 'cpj-aaaaaaaaaaaaaaaa', 'alpha', 0, 1, 1, 'operator')`)
	if err == nil {
		t.Fatal("a revoked orientation released its address to another logical agent")
	}

	// The ownership index must not be partial on withdrawn_at.
	var sqlText string
	if err := db.QueryRow(
		`SELECT sql FROM sqlite_master WHERE type='index' AND name='idx_agent_orientation_address'`,
	).Scan(&sqlText); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(sqlText, "withdrawn_at IS NULL") {
		t.Fatalf("the address ownership index only covers live rows: %s", sqlText)
	}
}

// TestAgentOrientationCurrentUniqueness pins the at-most-one-current
// rule at the storage level.
func TestAgentOrientationCurrentUniqueness(t *testing.T) {
	dm := NewTestLocalOnlyDM(t)
	db := dm.SQLDB()

	if _, err := db.Exec(`INSERT INTO projects (id) VALUES ('cpj-aaaaaaaaaaaaaaaa')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO projects (id) VALUES ('cpj-bbbbbbbbbbbbbbbb')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
		INSERT INTO agent_orientations
			(agent_id, project_id, address, is_current, created_at, updated_at, created_by)
		VALUES ('alpha', 'cpj-aaaaaaaaaaaaaaaa', 'alpha', 1, 1, 1, 'operator')`); err != nil {
		t.Fatal(err)
	}
	// A second current selection for the same agent is refused.
	_, err := db.Exec(`
		INSERT INTO agent_orientations
			(agent_id, project_id, address, is_current, created_at, updated_at, created_by)
		VALUES ('alpha', 'cpj-bbbbbbbbbbbbbbbb', 'alpha-b', 1, 1, 1, 'operator')`)
	if err == nil {
		t.Fatal("two current project selections were accepted for one logical agent")
	}
}
