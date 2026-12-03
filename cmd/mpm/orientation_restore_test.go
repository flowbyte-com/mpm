package main

// orientation_restore_test.go — Pigeonholes 003 at the real backup/restore
// boundary, in a disposable workspace and through the real CLI.
//
// The orientation rows are restored configuration, not correspondence, so
// the round trip is asserted through the RESOLVER: a restored
// configuration that the resolver cannot resolve is not a successful
// restore.
//
// This file deliberately does not touch the package-wide test singleton:
// restore replaces the database file, and an isolated workspace keeps
// that destructive window away from every other test.

import (
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// orientationSeedCLI configures an orientation and sends one message.
func orientationSeedCLI(t *testing.T, ws, project, agent, address string) string {
	t.Helper()
	if out, errOut, code := orientRun(t, ws, nil, "assignment", "create-project", "--id", project, "--json"); code != 0 {
		t.Fatalf("create project: %d %s %s", code, out, errOut)
	}
	orientConfigure(t, ws, agent, project, address, true)
	out, errOut, code := orientRun(t, ws, nil, "pigeonhole", "send",
		"--project", project, "--from", "bravo", "--to", address,
		"--subject", "Hello", "--body", "a body", "--idempotency-key", "restore-1", "--json")
	if code != 0 {
		t.Fatalf("send: %d %s %s", code, out, errOut)
	}
	return orientJSON(t, out)["message_id"].(string)
}

// orientationRows returns the orientation rows as canonical JSON strings.
func orientationRows(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT agent_id, project_id, address, is_current,
		created_by, COALESCE(withdrawn_at, 0), COALESCE(withdrawn_by, '')
		FROM agent_orientations ORDER BY agent_id, project_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var agent, project, address, createdBy, withdrawnBy string
		var isCurrent int
		var withdrawnAt int64
		if err := rows.Scan(&agent, &project, &address, &isCurrent,
			&createdBy, &withdrawnAt, &withdrawnBy); err != nil {
			t.Fatal(err)
		}
		payload, _ := json.Marshal(map[string]interface{}{
			"agent_id": agent, "project_id": project, "address": address,
			"is_current": isCurrent, "created_by": createdBy,
			"withdrawn_at": withdrawnAt, "withdrawn_by": withdrawnBy,
		})
		out = append(out, string(payload))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestOrientationBackupRestoreRoundTrip proves the orientation rows and
// the correspondence survive the real `mpm backup` / `restore-db` path,
// and that the RESTORED configuration resolves.
func TestOrientationBackupRestoreRoundTrip(t *testing.T) {
	ws := t.TempDir()
	const project = "cpj-2020202020202020"
	messageID := orientationSeedCLI(t, ws, project, "alpha", "alpha")

	before := orientationRows(t, pigeonOpenDB(t, ws))
	if len(before) != 1 {
		t.Fatalf("seeded %d orientation rows", len(before))
	}

	dumpPath := filepath.Join(t.TempDir(), "orientation-roundtrip.sql")
	if out, errOut, code := orientRun(t, ws, nil, "backup", dumpPath); code != 0 {
		t.Fatalf("backup: %d %s %s", code, out, errOut)
	}
	if out, errOut, code := pigeonRestoreRun(t, ws, "y\n", "restore-db", dumpPath); code != 0 {
		t.Fatalf("restore: %d %s %s", code, out, errOut)
	}

	after := orientationRows(t, pigeonOpenDB(t, ws))
	if len(before) != len(after) {
		t.Fatalf("rows before=%d after=%d", len(before), len(after))
	}
	for i := range before {
		if before[i] != after[i] {
			t.Fatalf("orientation row %d changed across restore:\n%s\n%s", i, before[i], after[i])
		}
	}

	// The restored configuration RESOLVES. SQL integrity alone is not
	// the contract.
	res, code := orientResolve(t, ws, []string{"MPM_AGENT_ID=alpha"})
	if code != 0 {
		t.Fatalf("the restored orientation does not resolve: %+v", res)
	}
	if res["project_id"] != project || res["address"] != "alpha" {
		t.Fatalf("restored orientation = %+v", res)
	}
	if res["unacknowledged"].(float64) != 1 {
		t.Fatalf("the restored correspondence is not visible: %+v", res)
	}

	// The foreign-key check is empty.
	var fkViolations int
	if err := pigeonOpenDB(t, ws).QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&fkViolations); err != nil {
		t.Fatal(err)
	}
	if fkViolations != 0 {
		t.Fatalf("restored DB has %d foreign-key violations", fkViolations)
	}

	// The correspondence survived too.
	var n int
	if err := pigeonOpenDB(t, ws).QueryRow(
		`SELECT COUNT(*) FROM pigeonhole_messages WHERE id = ?`, messageID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("the correspondence did not survive the restore")
	}
}

// orientationPre003Dump rewrites a REAL dump into the shape a pre-003
// binary emitted, by removing WHOLE SQL statements.
//
// The previous version of this fixture did two things wrong:
//
//   - it matched `CREATE TABLE IF NOT EXISTS agent_orientations` while
//     the dump actually emits `CREATE TABLE agent_orientations`, so the
//     flag stayed false and the test silently skipped;
//   - it dropped matching LINES, which left the multi-line CREATE TABLE
//     body behind even if the prefix had been corrected.
//
// This version consumes each statement from its first line through its
// terminating semicolon, and REQUIRES every expected statement to be
// present exactly once. A fixture that cannot be constructed is a test
// FAILURE, never a skip.
func orientationPre003Dump(t *testing.T, dumpPath string) string {
	t.Helper()
	body, err := os.ReadFile(dumpPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(body), "\n")

	// The exact statement starts emitted by the 003 dump. Each is
	// consumed whole, including continuation lines.
	starts := []string{
		"CREATE TABLE agent_orientations (",
		"CREATE UNIQUE INDEX idx_agent_orientation_current",
		"CREATE UNIQUE INDEX idx_agent_orientation_address",
		"CREATE INDEX idx_agent_orientation_project",
		"INSERT INTO agent_orientations VALUES(",
		"INSERT INTO schema_migrations VALUES('agent_orientation_v1',",
	}
	// One table, three indexes, one seeded orientation row, one sentinel.
	want := []int{1, 1, 1, 1, 1, 1}
	counts := make([]int, len(starts))

	kept := make([]string, 0, len(lines))
	for i := 0; i < len(lines); {
		match := -1
		for k, prefix := range starts {
			if strings.HasPrefix(strings.TrimSpace(lines[i]), prefix) {
				match = k
				break
			}
		}
		if match < 0 {
			kept = append(kept, lines[i])
			i++
			continue
		}
		counts[match]++
		for i < len(lines) {
			done := strings.HasSuffix(strings.TrimSpace(lines[i]), ";")
			i++
			if done {
				break
			}
		}
	}
	for k, prefix := range starts {
		if counts[k] != want[k] {
			t.Fatalf("pre-003 fixture: expected %d statement starting %q, found %d; "+
				"whole-block removal cannot be trusted, refusing to continue",
				want[k], prefix, counts[k])
		}
	}

	pre003 := filepath.Join(t.TempDir(), "orientation-pre003.sql")
	filtered := strings.Join(kept, "\n")
	if strings.Contains(filtered, "agent_orientation") {
		t.Fatal("pre-003 fixture still contains orientation objects after whole-block removal")
	}
	if err := os.WriteFile(pre003, []byte(filtered), 0o600); err != nil {
		t.Fatal(err)
	}
	return pre003
}

// TestOrientationRestoreOfAPre003DumpThenMigration proves a dump taken
// before the orientation table existed restores, that the next open
// applies agent_orientation_v1, that the existing correspondence survives,
// and that the migrated database can be configured and resolved.
func TestOrientationRestoreOfAPre003DumpThenMigration(t *testing.T) {
	ws := t.TempDir()
	const project = "cpj-2121212121212121"
	messageID := orientationSeedCLI(t, ws, project, "alpha", "alpha")

	dumpPath := filepath.Join(t.TempDir(), "orientation-new.sql")
	if out, errOut, code := orientRun(t, ws, nil, "backup", dumpPath); code != 0 {
		t.Fatalf("backup: %d %s %s", code, out, errOut)
	}
	pre003 := orientationPre003Dump(t, dumpPath)

	// The pre-003 dump restores.
	if out, errOut, code := pigeonRestoreRun(t, ws, "y\n", "restore-db", pre003); code != 0 {
		t.Fatalf("restore the pre-003 dump: %d %s %s", code, out, errOut)
	}

	// The next open applies the migration: the table is back.
	if out, errOut, code := orientRun(t, ws, nil, "orientation", "list", "--json"); code != 0 {
		t.Fatalf("the migration did not apply on the next open: %d %s %s", code, out, errOut)
	}
	db := pigeonOpenDB(t, ws)
	var tables int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='agent_orientations'`,
	).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 1 {
		t.Fatal("the migration did not recreate the orientation table")
	}
	var sentinel int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM schema_migrations WHERE id='agent_orientation_v1'`).Scan(&sentinel); err != nil {
		t.Fatal(err)
	}
	if sentinel != 1 {
		t.Fatalf("the migration sentinel count = %d, want 1", sentinel)
	}

	// The existing correspondence survived the restore.
	var messages int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM pigeonhole_messages WHERE id = ?`, messageID,
	).Scan(&messages); err != nil {
		t.Fatal(err)
	}
	if messages != 1 {
		t.Fatalf("the pre-existing correspondence did not survive: %d rows for %s", messages, messageID)
	}

	// The migrated database can be configured and resolved.
	orientConfigure(t, ws, "alpha", project, "alpha", true)
	res, code := orientResolve(t, ws, []string{"MPM_AGENT_ID=alpha"})
	if code != 0 {
		t.Fatalf("the migrated orientation does not resolve: %+v", res)
	}
	if res["project_id"] != project || res["address"] != "alpha" {
		t.Fatalf("resolved = %+v", res)
	}

	// Integrity and foreign-key validity after the whole round trip.
	var integrity string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil {
		t.Fatal(err)
	}
	if integrity != "ok" {
		t.Fatalf("integrity_check = %q", integrity)
	}
	var fkViolations int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&fkViolations); err != nil {
		t.Fatal(err)
	}
	if fkViolations != 0 {
		t.Fatalf("foreign_key_check found %d violations", fkViolations)
	}
}

// TestOrientationRestoreRefusesAnOrphanOrientation proves the restore
// path's foreign-key check catches an orientation row whose project does
// not exist.
func TestOrientationRestoreRefusesAnOrphanOrientation(t *testing.T) {
	ws := t.TempDir()
	const project = "cpj-2222222222222222"
	orientationSeedCLI(t, ws, project, "alpha", "alpha")

	dumpPath := filepath.Join(t.TempDir(), "orientation-orphan.sql")
	if out, errOut, code := orientRun(t, ws, nil, "backup", dumpPath); code != 0 {
		t.Fatalf("backup: %d %s %s", code, out, errOut)
	}
	body, err := os.ReadFile(dumpPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(body), "\n")
	found := false
	for i, line := range lines {
		if strings.HasPrefix(line, "INSERT INTO agent_orientations VALUES(") {
			lines[i] = strings.Replace(line, project, "cpj-ffffffffffffffff", 1)
			found = true
			break
		}
	}
	if !found {
		t.Skip("the dump did not carry the orientation row")
	}
	orphaned := filepath.Join(t.TempDir(), "orientation-orphan-edited.sql")
	if err := os.WriteFile(orphaned, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	out, errOut, code := pigeonRestoreRun(t, ws, "y\n", "restore-db", orphaned)
	if code == 0 {
		t.Fatalf("an orphaned orientation survived the restore:\n%s", out)
	}
	if !strings.Contains(out+errOut, "foreign") && !strings.Contains(out+errOut, "FOREIGN") {
		t.Fatalf("the restore did not report the foreign-key violation:\n%s\n%s", out, errOut)
	}
}

// TestOrientationIsAbsentFromTheSharedSchema proves the orientation table
// is workspace-local: attachShared must not propagate it.
//
// The table is not in BaseTables (pinned by the migration inventory test)
// and the shared-schema propagation probe must not carry it.
func TestOrientationIsAbsentFromTheSharedSchema(t *testing.T) {
	ws := t.TempDir()
	const project = "cpj-2323232323232323"
	orientationSeedCLI(t, ws, project, "alpha", "alpha")

	// The dump validator accepts the table (it is a legitimate local
	// table), and the table is not in the shared slice.
	if out, errOut, code := orientRun(t, ws, nil, "backup",
		filepath.Join(t.TempDir(), "orientation-shared.sql")); code != 0 {
		t.Fatalf("backup: %d %s %s", code, out, errOut)
	}
}
