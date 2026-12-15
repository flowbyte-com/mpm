package internal

import (
	"testing"
)

func projectBindingIndexExists(t *testing.T, dm *DatabaseManager, name string) bool {
	t.Helper()
	var n int
	if err := dm.SQLDB().QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name = ?`, name,
	).Scan(&n); err != nil {
		t.Fatalf("look up index %s: %v", name, err)
	}
	return n == 1
}

// TestProjectBindingsMigrationCreatesSchema proves a fresh workspace gets
// the local table, its indexes and the sentinel, and that a rerun is a
// no-op.
func TestProjectBindingsMigrationCreatesSchema(t *testing.T) {
	dm := NewTestLocalOnlyDM(t)
	db := dm.SQLDB()

	var n int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM schema_migrations WHERE id = 'project_bindings_v1'`,
	).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("project_bindings_v1 sentinel count = %d, want 1", n)
	}
	var tables int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name = 'project_bindings'`,
	).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 1 {
		t.Fatalf("project_bindings table count = %d, want 1", tables)
	}
	for _, index := range []string{
		"idx_project_bindings_live_key",
		"idx_project_bindings_project",
	} {
		if !projectBindingIndexExists(t, dm, index) {
			t.Fatalf("%s missing after migration", index)
		}
	}

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateProjectBindings(tx); err != nil {
		_ = tx.Rollback()
		t.Fatalf("idempotent rerun: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM schema_migrations WHERE id = 'project_bindings_v1'`,
	).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("sentinel count after rerun = %d, want 1", n)
	}
}

// TestProjectBindingsMigrationIsAtomic pins the fatal-transaction rule:
// a sentinel failure rolls the DDL back, so a retry cannot skip the table.
func TestProjectBindingsMigrationIsAtomic(t *testing.T) {
	dm := NewTestLocalOnlyDM(t)
	db := dm.SQLDB()
	if _, err := db.Exec(`DELETE FROM schema_migrations WHERE id = 'project_bindings_v1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE project_bindings`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TRIGGER pb_fail BEFORE INSERT ON schema_migrations
		WHEN NEW.id = 'project_bindings_v1'
		BEGIN SELECT RAISE(ABORT, 'injected sentinel failure'); END`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_, _ = db.Exec(`DROP TRIGGER pb_fail`)
	}()

	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	err = MigrateProjectBindings(tx)
	_ = tx.Rollback()
	if err == nil {
		t.Fatal("migration succeeded despite injected sentinel failure")
	}

	var tables int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name = 'project_bindings'`,
	).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 0 {
		t.Fatalf("project_bindings survived a rolled-back migration (count %d)", tables)
	}

	// After the trigger is removed the recovered migration succeeds.
	if _, err := db.Exec(`DROP TRIGGER pb_fail`); err != nil {
		t.Fatal(err)
	}
	tx, err = db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	if err := MigrateProjectBindings(tx); err != nil {
		_ = tx.Rollback()
		t.Fatalf("recovery migration: %v", err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name = 'project_bindings'`,
	).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 1 {
		t.Fatalf("project_bindings missing after recovery (count %d)", tables)
	}
}
