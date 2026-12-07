package main

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	mpminternal "github.com/flowbyte-com/mpm-core"
	"github.com/flowbyte-com/mpm/internal/buildinfo"
)

// approveAllForTest builds a production-shaped manifest and approval for all
// currently eligible ordinary-memory rows in a disposable workspace.
const testReleaseCommit = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func approveAllForTest(t *testing.T, workspace, operation string) (string, string) {
	t.Helper()
	// go test does not stamp build provenance; pin a valid test identity so
	// the release-binding guard is exercised rather than bypassed.
	original := buildinfo.Commit
	buildinfo.Commit = testReleaseCommit
	t.Cleanup(func() { buildinfo.Commit = original })
	dbPath := filepath.Join(workspace, "src/db/mpm.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open DB: %v", err)
	}
	defer db.Close()
	dm := mpminternal.NewDatabaseManagerForDB(db)

	rows, err := db.Query(`SELECT m.id FROM memories m
		WHERE m.deleted_at IS NULL AND m.collection = 'memories'
		  AND NOT ` + mpminternal.ProtectionForDBM(db))
	if err != nil {
		t.Fatalf("eligible ids: %v", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			t.Fatalf("eligible id scan: %v", err)
		}
		ids = append(ids, id)
	}
	rows.Close()

	m, err := mpminternal.BuildMaintenanceManifest(db, workspace, dbPath, testReleaseCommit, operation, time.Now(), 1000)
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	path := filepath.Join(t.TempDir(), "manifest.json")
	if err := mpminternal.WriteManifest(path, m); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	if err := mpminternal.CreateApproval(dm, m, ids, time.Now()); err != nil {
		t.Fatalf("approval: %v", err)
	}
	if len(ids) == 0 {
		t.Logf("approved manifest has zero eligible ids")
	}
	return path, m.ManifestDigest
}

func approvalArgs(path, digest string) []string {
	return []string{"--manifest=" + path, "--approval=" + digest}
}

var _ = fmt.Sprintf

// approveIDsForTest approves an explicit subset of a freshly built manifest.
func approveIDsForTest(t *testing.T, workspace, operation string, ids []string) (string, string) {
	t.Helper()
	original := buildinfo.Commit
	buildinfo.Commit = testReleaseCommit
	t.Cleanup(func() { buildinfo.Commit = original })
	dbPath := filepath.Join(workspace, "src/db/mpm.db")
	db, err := sql.Open("sqlite3", dbPath)
	if err != nil {
		t.Fatalf("open DB: %v", err)
	}
	defer db.Close()
	dm := mpminternal.NewDatabaseManagerForDB(db)
	m, err := mpminternal.BuildMaintenanceManifest(db, workspace, dbPath, testReleaseCommit, operation, time.Now(), 1000)
	if err != nil {
		t.Fatalf("manifest: %v", err)
	}
	path := filepath.Join(t.TempDir(), "manifest.json")
	if err := mpminternal.WriteManifest(path, m); err != nil {
		t.Fatalf("write manifest: %v", err)
	}
	if err := mpminternal.CreateApproval(dm, m, ids, time.Now()); err != nil {
		t.Fatalf("approval: %v", err)
	}
	return path, m.ManifestDigest
}
