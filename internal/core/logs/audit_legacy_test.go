package logs

import (
	"context"
	"database/sql"
	"path/filepath"
	"testing"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

func TestFetchAuditIncludesLegacyTextTimestamps(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "mpm.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	testSchema(t, db)
	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	legacyTS := now.Add(-time.Hour).Format("2006-01-02 15:04:05")
	if _, err := db.Exec(`INSERT INTO system_audit_log (id, level, component, message, created_at)
		VALUES ('legacy-audit-row', 'error', 'security', 'legacy timestamp audit', ?)`, legacyTS); err != nil {
		t.Fatal(err)
	}
	ro, err := sql.Open("sqlite3", "file:"+dbPath+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer ro.Close()
	resp, err := Query(context.Background(), Options{
		DB: ro, Now: func() time.Time { return now },
	}, Request{
		Sources: []string{"audit"},
		Since:   now.Add(-2 * time.Hour).Unix(),
		Until:   now.Unix(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Entries) != 1 || resp.Entries[0].ID != "legacy-audit-row" {
		t.Fatalf("legacy text timestamp audit row not projected: entries=%+v sources=%+v", resp.Entries, resp.Sources)
	}
	if resp.Entries[0].TS != formatTS(time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)) {
		t.Fatalf("legacy audit timestamp = %q", resp.Entries[0].TS)
	}
}
