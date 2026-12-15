package internal

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"strings"
	"testing"
)

func TestActivationOccupancyDDLIsStable(t *testing.T) {
	for _, name := range []string{
		"activation_occupancy", "activation_occupancy_live", "activation_occupancy_history",
	} {
		if !strings.Contains(activationOccupancyDDL, name) {
			t.Fatalf("occupancy DDL is missing %q", name)
		}
	}
	for _, forbidden := range []string{"agent_tasks", "pid", "heartbeat"} {
		if strings.Contains(strings.ToLower(activationOccupancyDDL), forbidden) {
			t.Fatalf("occupancy DDL must not depend on %q", forbidden)
		}
	}
	if regexp.MustCompile(`\blease\b`).MatchString(strings.ToLower(activationOccupancyDDL)) {
		t.Fatal("occupancy DDL must not depend on assignment lease authority")
	}
	sum := sha256.Sum256([]byte(activationOccupancyDDL))
	t.Logf("activation occupancy DDL sha256=%s", hex.EncodeToString(sum[:]))
}

func TestActivationOccupancyMigrationIsIdempotent(t *testing.T) {
	db, cleanup := setupTestDB(t)
	defer cleanup()
	if err := db.InitSchema(); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := db.QueryRowTracked(`SELECT COUNT(*) FROM activation_occupancy`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("occupancy rows = %d, want 0", count)
	}
	if err := db.InitSchema(); err != nil {
		t.Fatalf("second InitSchema: %v", err)
	}
	var sentinels int
	if err := db.QueryRowTracked(
		`SELECT COUNT(*) FROM schema_migrations WHERE id = 'activation_occupancy_v1'`,
	).Scan(&sentinels); err != nil {
		t.Fatal(err)
	}
	if sentinels != 1 {
		t.Fatalf("sentinel rows = %d, want 1", sentinels)
	}
}
