package cohort0031

import (
	"database/sql"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadOnlyDBEscapesURIReservedPath(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "cohort#db%?copy.db")
	if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
		t.Fatalf("mkdir fixture: %v", err)
	}
	uri := (&url.URL{Scheme: "file", Path: dbPath, RawQuery: "_busy_timeout=5000"}).String()
	seed, err := sql.Open("sqlite3", uri)
	if err != nil {
		t.Fatalf("open seed db: %v", err)
	}
	if _, err := seed.Exec(`CREATE TABLE cohort_probe (id INTEGER PRIMARY KEY, state TEXT NOT NULL)`); err != nil {
		_ = seed.Close()
		t.Fatalf("create probe table: %v", err)
	}
	if _, err := seed.Exec(`INSERT INTO cohort_probe (id, state) VALUES (1, 'running')`); err != nil {
		_ = seed.Close()
		t.Fatalf("seed probe row: %v", err)
	}
	if err := seed.Close(); err != nil {
		t.Fatalf("close seed db: %v", err)
	}

	for _, tc := range []struct {
		name string
		open func(string) (*sql.DB, error)
	}{
		{name: "openReadOnlyDB", open: openReadOnlyDB},
		{name: "openDB read-only", open: func(path string) (*sql.DB, error) { return openDB(path, true) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, err := tc.open(dbPath)
			if err != nil {
				t.Fatalf("open escaped read-only path: %v", err)
			}
			defer func() { _ = db.Close() }()
			var state string
			if err := db.QueryRow(`SELECT state FROM cohort_probe WHERE id = 1`).Scan(&state); err != nil {
				t.Fatalf("query escaped read-only path: %v", err)
			}
			if state != "running" {
				t.Fatalf("state = %q, want running", state)
			}
			if _, err := db.Exec(`UPDATE cohort_probe SET state = 'mutated' WHERE id = 1`); err == nil {
				t.Fatal("cohort read-only open accepted a write")
			} else if !strings.Contains(strings.ToLower(err.Error()), "readonly") {
				t.Fatalf("write error = %v, want readonly", err)
			}
		})
	}
}
