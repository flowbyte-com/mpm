package internal

import (
	"database/sql"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func TestActivationSelectionMigrationAdditiveAndIdempotent(t *testing.T) {
	// The pinned S1 DDL remains unchanged; selection provenance lives only
	// in the additive migration.
	if strings.Contains(activationDDL, "requested_model") || strings.Contains(activationDDL, "selected_model") {
		t.Fatal("pinned activation DDL was modified instead of using the additive migration")
	}

	db, err := sql.Open("sqlite3", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	legacy := []string{
		`CREATE TABLE schema_migrations (id TEXT PRIMARY KEY, applied_at INTEGER NOT NULL)`,
		`CREATE TABLE projects (id TEXT PRIMARY KEY)`,
		`INSERT INTO projects (id) VALUES ('cpj-4444444444444444')`,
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
		 VALUES ('req-00000000000000f1', 'cpj-4444444444444444', 'omega', 'charlie',
		         'msg-00000000000000f1', 'legacy', 'legacy-key', 'queued', 4, 10)`,
		`INSERT INTO activation_attempts
		 (id, request_id, attempt, claim_epoch, owner, native_session_id, state, created_at)
		 VALUES ('att-00000000000000f1', 'req-00000000000000f1', 1, 4, 'mpm-scheduler', 'ses_legacy', 'succeeded', 10)`,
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
		if err := MigrateActivationSelection(tx); err != nil {
			t.Fatalf("MigrateActivationSelection pass %d: %v", pass, err)
		}
		if err := tx.Commit(); err != nil {
			t.Fatal(err)
		}
	}
	var sentinels int
	if err := db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE id = ?`, activationSelectionSentinelID).Scan(&sentinels); err != nil {
		t.Fatal(err)
	}
	if sentinels != 1 {
		t.Fatalf("sentinel rows = %d, want 1", sentinels)
	}
	var reqModel, reqVariant, selModel, selVariant, effModel, effVariant string
	if err := db.QueryRow(
		`SELECT requested_model, requested_variant, selected_model, selected_variant,
		        effective_model, effective_variant
		   FROM activation_requests WHERE id = 'req-00000000000000f1'`,
	).Scan(&reqModel, &reqVariant, &selModel, &selVariant, &effModel, &effVariant); err != nil {
		t.Fatalf("legacy request row unreadable after additive migration: %v", err)
	}
	if reqModel+reqVariant+selModel+selVariant+effModel+effVariant != "" {
		t.Fatalf("legacy request selection defaults not empty: %q %q %q %q %q %q",
			reqModel, reqVariant, selModel, selVariant, effModel, effVariant)
	}
	var attSel, attVar, attEff, attEffVar string
	if err := db.QueryRow(
		`SELECT selected_model, selected_variant, effective_model, effective_variant
		   FROM activation_attempts WHERE id = 'att-00000000000000f1'`,
	).Scan(&attSel, &attVar, &attEff, &attEffVar); err != nil {
		t.Fatalf("legacy attempt row unreadable after additive migration: %v", err)
	}
	if attSel+attVar+attEff+attEffVar != "" {
		t.Fatalf("legacy attempt selection defaults not empty")
	}
}
