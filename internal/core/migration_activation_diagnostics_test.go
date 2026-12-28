package internal

import (
	"database/sql"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func TestActivationDiagnosticsMigrationAdditiveAndIdempotent(t *testing.T) {
	if strings.Contains(activationDDL, "failure_class") || strings.Contains(activationDDL, "timeout_status") {
		t.Fatal("pinned activation DDL was modified instead of using the additive diagnostics migration")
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
		`CREATE TABLE activation_attempts (
			id TEXT PRIMARY KEY, request_id TEXT NOT NULL, attempt INTEGER NOT NULL,
			claim_epoch INTEGER NOT NULL, owner TEXT NOT NULL, native_session_id TEXT NOT NULL,
			state TEXT NOT NULL DEFAULT 'claimed', created_at INTEGER NOT NULL)`,
		`INSERT INTO activation_requests
		 (id, project_id, requester, target, message_id, reason, idempotency_key, state, epoch, created_at)
		 VALUES ('req-diag-legacy', 'cpj-4444444444444444', 'omega', 'charlie',
		         'msg-diag-legacy', 'legacy', 'legacy-key', 'failed', 4, 10)`,
		`INSERT INTO activation_attempts
		 (id, request_id, attempt, claim_epoch, owner, native_session_id, state, created_at)
		 VALUES ('att-diag-legacy', 'req-diag-legacy', 1, 4, 'mpm-scheduler', 'ses_legacy', 'failed', 10)`,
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
		if err := MigrateActivationDiagnostics(tx); err != nil {
			t.Fatalf("MigrateActivationDiagnostics pass %d: %v", pass, err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	var sentinels int
	if err := db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE id = ?`, activationDiagnosticsSentinelID).Scan(&sentinels); err != nil {
		t.Fatal(err)
	}
	if sentinels != 1 {
		t.Fatalf("sentinel rows = %d, want 1", sentinels)
	}
	var class, code, source, tStatus, evidence string
	if err := db.QueryRow(
		`SELECT failure_class, failure_code, failure_source, timeout_status, timeout_evidence
		   FROM activation_attempts WHERE id = 'att-diag-legacy'`,
	).Scan(&class, &code, &source, &tStatus, &evidence); err != nil {
		t.Fatalf("legacy attempt row unreadable after additive migration: %v", err)
	}
	if class+code+source+tStatus+evidence != "" {
		t.Fatalf("legacy attempt diagnostics defaults not empty: %q %q %q %q %q",
			class, code, source, tStatus, evidence)
	}
	if err := db.QueryRow(
		`SELECT failure_class, failure_code, failure_source, timeout_status, timeout_evidence
		   FROM activation_requests WHERE id = 'req-diag-legacy'`,
	).Scan(&class, &code, &source, &tStatus, &evidence); err != nil {
		t.Fatalf("legacy request row unreadable after additive migration: %v", err)
	}
	if class+code+source+tStatus+evidence != "" {
		t.Fatalf("legacy request diagnostics defaults not empty: %q %q %q %q %q",
			class, code, source, tStatus, evidence)
	}
}
