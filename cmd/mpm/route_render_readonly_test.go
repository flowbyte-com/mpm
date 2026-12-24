package main

import (
	"bytes"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	mpminternal "github.com/flowbyte-com/mpm-core"
)

// TestFetchTopDirectivesPreservesJournalModeAndFile pins that the route-render
// read-only lookup neither switches a DELETE-mode database into WAL nor
// rewrites the database file while reading.
func TestFetchTopDirectivesPreservesJournalModeAndFile(t *testing.T) {
	workspace := t.TempDir()
	dbDir := filepath.Join(workspace, "src", "db")
	mustMkdir(t, dbDir)
	dbPath := filepath.Join(dbDir, "mpm.db")

	db, err := sql.Open("sqlite3", dbPath+"?_busy_timeout=5000")
	if err != nil {
		t.Fatalf("open fixture db: %v", err)
	}
	if _, err := db.Exec(`PRAGMA journal_mode=DELETE`); err != nil {
		_ = db.Close()
		t.Fatalf("set DELETE journal mode: %v", err)
	}
	if _, err := db.Exec(`CREATE TABLE memories (
		id TEXT PRIMARY KEY,
		content TEXT NOT NULL,
		collection TEXT NOT NULL,
		metadata TEXT,
		created_at INTEGER NOT NULL,
		confidence REAL
	)`); err != nil {
		_ = db.Close()
		t.Fatalf("create memories table: %v", err)
	}
	for i, id := range []string{"directive-ro-1", "directive-ro-2"} {
		if _, err := db.Exec(
			`INSERT INTO memories (id, content, collection, metadata, created_at, confidence)
			 VALUES (?, 'Prime directive sentinel', 'directives', '{}', ?, ?)`,
			id, time.Now().Unix()+int64(i), 0.9-float64(i)*0.1,
		); err != nil {
			_ = db.Close()
			t.Fatalf("seed directive %s: %v", id, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close fixture db: %v", err)
	}
	before, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("read fixture bytes before: %v", err)
	}

	got := fetchTopDirectives(workspace, 5)
	if !strings.Contains(got, "Prime directive sentinel") {
		t.Fatalf("fetchTopDirectives() = %q, want seeded directive", got)
	}

	after, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatalf("read fixture bytes after: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Fatalf("fetchTopDirectives mutated the database file (%d -> %d bytes)", len(before), len(after))
	}

	inspect, err := sql.Open("sqlite3", mpminternal.SqliteReadOnlyDSN(dbPath))
	if err != nil {
		t.Fatalf("open inspection handle: %v", err)
	}
	defer func() { _ = inspect.Close() }()
	var mode string
	if err := inspect.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil {
		t.Fatalf("inspect journal_mode: %v", err)
	}
	if !strings.EqualFold(strings.TrimSpace(mode), "delete") {
		t.Fatalf("journal_mode after fetchTopDirectives = %q, want delete", mode)
	}
}
