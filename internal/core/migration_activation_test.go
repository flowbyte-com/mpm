package internal

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"
)

func TestActivationDDLIsStable(t *testing.T) {
	if !strings.Contains(activationDDL, "activation_epochs") ||
		!strings.Contains(activationDDL, "activation_requests") ||
		!strings.Contains(activationDDL, "activation_attempts") {
		t.Fatal("activation DDL is missing a ledger table")
	}
	if strings.Contains(strings.ToLower(activationDDL), "agent_tasks") ||
		strings.Contains(strings.ToLower(activationDDL), "lease") {
		t.Fatal("activation DDL must not depend on assignment or lease authority")
	}
	sum := sha256.Sum256([]byte(activationDDL))
	t.Logf("activation DDL sha256=%s", hex.EncodeToString(sum[:]))
}

func TestActivationMigrationIsIdempotent(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()
	if err := db.InitSchema(); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRowTracked(`SELECT COUNT(*) FROM activation_epochs`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("epoch rows = %d, want 1", count)
	}
	if err := db.InitSchema(); err != nil {
		t.Fatalf("second InitSchema: %v", err)
	}
	if err := db.QueryRowTracked(`SELECT COUNT(*) FROM activation_epochs`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("epoch rows after re-init = %d, want 1", count)
	}
}
