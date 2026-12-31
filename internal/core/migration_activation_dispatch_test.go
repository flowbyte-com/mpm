package internal

import (
	"database/sql"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func TestActivationDispatchObservationMigrationAdditiveAndIdempotent(t *testing.T) {
	if strings.Contains(activationDDL, "dispatch_reason") || strings.Contains(activationDDL, "dispatch_observed_at") {
		t.Fatal("pinned activation DDL was modified instead of using the additive dispatch observation migration")
	}
	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	legacy := []string{
		`CREATE TABLE schema_migrations (id TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)`,
		`CREATE TABLE activation_requests (
			id TEXT PRIMARY KEY, project_id TEXT NOT NULL, requester TEXT NOT NULL,
			target TEXT NOT NULL, message_id TEXT NOT NULL, reason TEXT NOT NULL,
			idempotency_key TEXT NOT NULL, state TEXT NOT NULL DEFAULT 'queued',
			epoch INTEGER NOT NULL, created_at INTEGER NOT NULL)`,
		`INSERT INTO activation_requests
		 (id, project_id, requester, target, message_id, reason, idempotency_key, state, epoch, created_at)
		 VALUES ('req-dispatch-legacy', 'cpj-5555555555555555', 'omega', 'charlie',
		         'msg-dispatch-legacy', 'legacy', 'legacy-dispatch-key', 'queued', 2, 10)`,
	}
	for _, stmt := range legacy {
		if _, err := db.Exec(stmt); err != nil {
			t.Fatalf("legacy schema setup: %v", err)
		}
	}
	for pass := 0; pass < 2; pass++ {
		tx, err := db.Begin()
		if err != nil {
			t.Fatal(err)
		}
		if err := MigrateActivationDispatch(tx); err != nil {
			t.Fatalf("MigrateActivationDispatch pass %d: %v", pass, err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	var sentinels int
	if err := db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE id = ?`, activationDispatchSentinelID).Scan(&sentinels); err != nil {
		t.Fatal(err)
	}
	if sentinels != 1 {
		t.Fatalf("sentinel rows = %d, want 1", sentinels)
	}
	var reason, session, receipt string
	var observedAt int64
	if err := db.QueryRow(
		`SELECT dispatch_reason, dispatch_blocker_session, dispatch_blocker_receipt, dispatch_observed_at
		   FROM activation_requests WHERE id = 'req-dispatch-legacy'`,
	).Scan(&reason, &session, &receipt, &observedAt); err != nil {
		t.Fatalf("legacy request row unreadable after additive migration: %v", err)
	}
	if reason != "" || session != "" || receipt != "" || observedAt != 0 {
		t.Fatalf("legacy dispatch observation defaults not empty: %q %q %q %d", reason, session, receipt, observedAt)
	}
}
