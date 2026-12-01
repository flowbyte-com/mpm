package internal

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
)

// TestPigeonholesDDLIsByteIdentical pins the approved Pigeonholes 001
// storage. The hash is SHA-256 of the DDL string exactly as declared; any
// edit — including reformatting or a CHECK-clause "tidy" — fails here.
func TestPigeonholesDDLIsByteIdentical(t *testing.T) {
	const approved = "1e77e551162ee46f688845231515599bd46c24cbf35ae16950e6b33a636cea2e"
	sum := sha256.Sum256([]byte(pigeonholesDDL))
	if got := hex.EncodeToString(sum[:]); got != approved {
		t.Fatalf("pigeonhole DDL drifted from the approved text\n got: %s\nwant: %s", got, approved)
	}
}

// TestPigeonholesMigrationCreatesTheMailbox proves the fresh-database
// path creates the table, indexes and sentinel, and that a second run is a
// no-op.
func TestPigeonholesMigrationCreatesTheMailbox(t *testing.T) {
	dm := NewTestLocalOnlyDM(t)
	db := dm.SQLDB()

	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE id = 'pigeonholes_v1'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("pigeonholes_v1 sentinel count = %d", n)
	}
	for _, object := range []string{"pigeonhole_messages", "idx_pigeonhole_outstanding", "idx_pigeonhole_reply"} {
		var kind string
		if err := db.QueryRow(`SELECT type FROM sqlite_master WHERE name = ?`, object).Scan(&kind); err != nil {
			t.Fatalf("%s missing: %v", object, err)
		}
	}
	// A rerun inside a transaction is a no-op, not a second DDL attempt.
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := MigratePigeonholes(tx); err != nil {
		tx.Rollback()
		t.Fatalf("idempotent rerun: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	// The table is local-only: it must not be in BaseTables, or
	// attachShared would broadcast correspondence into the shared schema.
	for _, table := range BaseTables {
		if table == "pigeonhole_messages" {
			t.Fatal("pigeonhole_messages must not be in BaseTables")
		}
	}
}
