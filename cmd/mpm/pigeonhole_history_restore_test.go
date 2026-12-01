package main

// pigeonhole_history_restore_test.go — Pigeonholes 002 at the backup /
// restore boundary. Disposable workspaces only; the package-wide test
// singleton is never involved because restore replaces the database file.

import (
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// pigeonIndexCount reports how many of the named indexes exist.
func pigeonIndexCount(t *testing.T, ws string, names ...string) int {
	t.Helper()
	db, err := sql.Open("sqlite3", pigeonDBPath(ws)+"?_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	n := 0
	for _, name := range names {
		var found int
		if err := db.QueryRow(
			`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name = ?`, name,
		).Scan(&found); err != nil {
			t.Fatal(err)
		}
		n += found
	}
	return n
}

func pigeonHistorySentinelCount(t *testing.T, ws string) int {
	t.Helper()
	db, err := sql.Open("sqlite3", pigeonDBPath(ws)+"?_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM schema_migrations WHERE id = 'pigeonholes_history_v1'`,
	).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

var pigeonHistoryIndexes = []string{"idx_pigeonhole_sent", "idx_pigeonhole_acknowledged"}

// TestPigeonholeHistoryBackupRestorePreservesIndexes proves a new-format
// dump carries the two indexes and the restore keeps them, with every row
// byte-identical.
func TestPigeonholeHistoryBackupRestorePreservesIndexes(t *testing.T) {
	ws := t.TempDir()
	project := "cpj-1616161616161616"
	pigeonSeedCLI(t, ws, project, "hrt")
	before := pigeonRowSnapshot(t, pigeonOpenDB(t, ws))

	dumpPath := filepath.Join(t.TempDir(), "pigeonhole-002.sql")
	if out, errOut, code := pigeonRun(t, ws, "backup", dumpPath); code != 0 {
		t.Fatalf("backup: %d %s %s", code, out, errOut)
	}
	body, err := os.ReadFile(dumpPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, index := range pigeonHistoryIndexes {
		if !strings.Contains(string(body), "CREATE INDEX "+index) {
			t.Fatalf("the new-format dump does not carry %s", index)
		}
	}
	if !strings.Contains(string(body), "pigeonholes_history_v1") {
		t.Fatal("the new-format dump does not carry the history sentinel")
	}

	if out, errOut, code := pigeonRestoreRun(t, ws, "y\n", "restore-db", dumpPath); code != 0 {
		t.Fatalf("restore: %d %s %s", code, out, errOut)
	}
	if got := pigeonIndexCount(t, ws, pigeonHistoryIndexes...); got != 2 {
		t.Fatalf("indexes after restore = %d, want 2", got)
	}
	if got := pigeonHistorySentinelCount(t, ws); got != 1 {
		t.Fatalf("sentinel after restore = %d, want 1", got)
	}
	after := pigeonRowSnapshot(t, pigeonOpenDB(t, ws))
	if len(before) != len(after) {
		t.Fatalf("rows before=%d after=%d", len(before), len(after))
	}
	for i := range before {
		if before[i] != after[i] {
			t.Fatalf("row %d changed across restore:\n%s\n%s", i, before[i], after[i])
		}
	}
	var violations int
	if err := pigeonOpenDB(t, ws).QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&violations); err != nil {
		t.Fatal(err)
	}
	if violations != 0 {
		t.Fatalf("restored DB has %d foreign-key violations", violations)
	}
}

// TestPigeonholeHistoryRestoreFromPre002Dump proves a 001-format dump
// restores, the next open applies the index delta, and correspondence is
// usable afterwards.
func TestPigeonholeHistoryRestoreFromPre002Dump(t *testing.T) {
	ws := t.TempDir()
	project := "cpj-1717171717171717"
	_, replyID := pigeonSeedCLI(t, ws, project, "pre002")
	before := pigeonRowSnapshot(t, pigeonOpenDB(t, ws))

	dumpPath := filepath.Join(t.TempDir(), "pigeonhole-pre002.sql")
	if out, errOut, code := pigeonRun(t, ws, "backup", dumpPath); code != 0 {
		t.Fatalf("backup: %d %s %s", code, out, errOut)
	}
	body, err := os.ReadFile(dumpPath)
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	skipStatement := false
	for _, line := range strings.Split(string(body), "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "CREATE INDEX idx_pigeonhole_sent") ||
			strings.HasPrefix(trimmed, "CREATE INDEX idx_pigeonhole_acknowledged") {
			skipStatement = true
		}
		if skipStatement {
			if strings.HasSuffix(trimmed, ";") {
				skipStatement = false
			}
			continue
		}
		if strings.Contains(line, "pigeonholes_history_v1") {
			continue
		}
		kept = append(kept, line)
	}
	pre002 := filepath.Join(t.TempDir(), "pigeonhole-pre002-stripped.sql")
	if err := os.WriteFile(pre002, []byte(strings.Join(kept, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, errOut, code := pigeonRestoreRun(t, ws, "y\n", "restore-db", pre002); code != 0 {
		t.Fatalf("pre-002 restore: %d %s %s", code, out, errOut)
	}

	// The next CLI open applies pigeonholes_history_v1.
	out, errOut, code := pigeonRun(t, ws, "pigeonhole", "address", "--project", project, "--address", "delta", "--json")
	if code != 0 {
		t.Fatalf("reopen after pre-002 restore: %d %s %s", code, out, errOut)
	}
	if got := pigeonIndexCount(t, ws, pigeonHistoryIndexes...); got != 2 {
		t.Fatalf("indexes after pre-002 migration = %d, want 2", got)
	}
	if got := pigeonHistorySentinelCount(t, ws); got != 1 {
		t.Fatalf("sentinel after pre-002 migration = %d, want 1", got)
	}
	after := pigeonRowSnapshot(t, pigeonOpenDB(t, ws))
	if len(before) != len(after) {
		t.Fatalf("rows before=%d after=%d", len(before), len(after))
	}

	// The restored reply still traverses from its parent, and the new
	// views work on the migrated database.
	correct := pigeonMustCLI(t, ws, "conversation", "--id", replyID, "--address", "delta", "--json")
	if correct["root_id"] == nil || len(pigeonMessageIDs(t, correct)) != 2 {
		t.Fatalf("conversation after pre-002 migration = %+v", correct)
	}
	hist := pigeonMustCLI(t, ws, "history", "--project", project, "--address", "delta", "--json")
	if len(pigeonMessageIDs(t, hist)) != 1 {
		t.Fatalf("history after pre-002 migration = %+v", hist)
	}
}
