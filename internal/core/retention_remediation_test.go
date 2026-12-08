package internal

import (
	"testing"
)

// allApprovedIDs returns the active ordinary-memory ids that pass the shared
// protection predicate. It is a test helper for the reviewed-candidate
// contract: production callers must obtain ids from a signed manifest.
func allApprovedIDs(t *testing.T, store *MemoryStore) []string {
	t.Helper()
	rows, err := store.DB.Query(`SELECT m.id FROM memories m
		WHERE m.deleted_at IS NULL AND m.collection = 'memories'
		  AND NOT ` + ProtectionForDBM(store.DB.DB))
	if err != nil {
		t.Fatalf("approved ids: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("approved id scan: %v", err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("approved ids iterate: %v", err)
	}
	return out
}

// allApprovedIDsForDM is the DatabaseManager variant of allApprovedIDs.
func allApprovedIDsForDM(t *testing.T, dm *DatabaseManager) []string {
	t.Helper()
	rows, err := dm.SQLDB().Query(`SELECT m.id FROM memories m
		WHERE m.deleted_at IS NULL AND m.collection = 'memories'
		  AND NOT ` + ProtectionForDBM(dm.db))
	if err != nil {
		t.Fatalf("approved ids: %v", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("approved id scan: %v", err)
		}
		out = append(out, id)
	}
	return out
}
