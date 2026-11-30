package main

// pigeonhole_restore_test.go — Pigeonholes 001 at the real backup/restore
// boundary, in a disposable workspace and through the real CLI. This file
// deliberately does not touch the package-wide test singleton: restore
// replaces the database file, and an isolated workspace keeps that
// destructive window away from every other test.

import (
	"database/sql"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"

	"github.com/flowbyte-com/mpm/internal/testenv"
)

// pigeonRestoreRun runs the built binary with stdin (restore-db prompts).
func pigeonRestoreRun(t *testing.T, ws, stdin string, args ...string) (string, string, int) {
	t.Helper()
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	cmd := exec.Command(mpmBin, args...)
	cmd.Env = testenv.WithExtra(t, "MPM_WORKSPACE="+ws, "MPM_SCHEDULER_DISABLED=1")
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr strings.Builder
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			t.Fatalf("run %v: %v", args, err)
		}
	}
	return stdout.String(), stderr.String(), code
}

func pigeonDBPath(ws string) string { return filepath.Join(ws, "src", "db", "mpm.db") }

func pigeonOpenDB(t *testing.T, ws string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite3", pigeonDBPath(ws)+"?_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// pigeonSeedCLI creates a project, one read+acked original and one reply.
func pigeonSeedCLI(t *testing.T, ws, project, prefix string) (origID, replyID string) {
	t.Helper()
	if out, errOut, code := pigeonRun(t, ws, "assignment", "create-project", "--id", project, "--json"); code != 0 {
		t.Fatalf("create project: %d %s %s", code, out, errOut)
	}
	sent := pigeonSend(t, ws, project, "alpha", "delta", "Review request", "please review", prefix+"-orig")
	origID = sent["message_id"].(string)
	if out, errOut, code := pigeonRun(t, ws, "pigeonhole", "read", "--id", origID, "--address", "delta", "--json"); code != 0 {
		t.Fatalf("read: %d %s %s", code, out, errOut)
	}
	if out, errOut, code := pigeonRun(t, ws, "pigeonhole", "ack", "--id", origID, "--address", "delta", "--json"); code != 0 {
		t.Fatalf("ack: %d %s %s", code, out, errOut)
	}
	out, errOut, code := pigeonRun(t, ws, "pigeonhole", "reply", "--id", origID, "--from", "delta",
		"--body", "on it", "--idempotency-key", prefix+"-reply", "--json")
	if code != 0 {
		t.Fatalf("reply: %d %s %s", code, out, errOut)
	}
	replyID = pigeonJSON(t, out)["message_id"].(string)
	return origID, replyID
}

// pigeonRowSnapshot returns the durable correspondence rows as canonical
// JSON strings, ordered by id.
func pigeonRowSnapshot(t *testing.T, db *sql.DB) []string {
	t.Helper()
	rows, err := db.Query(`SELECT id, project_id, sender, recipient, subject, body,
		COALESCE(reference,''), COALESCE(reply_to,''), created_at,
		COALESCE(read_at,0), COALESCE(read_by,''),
		COALESCE(acknowledged_at,0), COALESCE(acknowledged_by,'')
		FROM pigeonhole_messages ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id, project, sender, recipient, subject, body, ref, reply, readBy, ackBy string
		var created, readAt, ackAt int64
		if err := rows.Scan(&id, &project, &sender, &recipient, &subject, &body,
			&ref, &reply, &created, &readAt, &readBy, &ackAt, &ackBy); err != nil {
			t.Fatal(err)
		}
		payload, _ := json.Marshal(map[string]interface{}{
			"id": id, "project": project, "sender": sender, "recipient": recipient,
			"subject": subject, "body": body, "reference": ref, "reply_to": reply,
			"created_at": created, "read_at": readAt, "read_by": readBy,
			"ack_at": ackAt, "ack_by": ackBy,
		})
		out = append(out, string(payload))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestPigeonholeBackupRestoreRoundTrip proves rows, ids, reply links and
// read/ack state survive the real `mpm backup` / `restore-db` path.
func TestPigeonholeBackupRestoreRoundTrip(t *testing.T) {
	ws := t.TempDir()
	project := "cpj-7777777777777777"
	pigeonSeedCLI(t, ws, project, "rt")

	before := pigeonRowSnapshot(t, pigeonOpenDB(t, ws))
	if len(before) != 2 {
		t.Fatalf("seeded %d rows", len(before))
	}
	dumpPath := filepath.Join(t.TempDir(), "pigeonhole-roundtrip.sql")
	if out, errOut, code := pigeonRun(t, ws, "backup", dumpPath); code != 0 {
		t.Fatalf("backup: %d %s %s", code, out, errOut)
	}
	if out, errOut, code := pigeonRestoreRun(t, ws, "y\n", "restore-db", dumpPath); code != 0 {
		t.Fatalf("restore: %d %s %s", code, out, errOut)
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
	var fkViolations int
	if err := pigeonOpenDB(t, ws).QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&fkViolations); err != nil {
		t.Fatal(err)
	}
	if fkViolations != 0 {
		t.Fatalf("restored DB has %d foreign-key violations", fkViolations)
	}
}

// TestPigeonholeRestoreAllowsReplyBeforeParent proves the restore path
// replays a reply before its parent (foreign keys are disabled during the
// restore and checked at the end).
func TestPigeonholeRestoreAllowsReplyBeforeParent(t *testing.T) {
	ws := t.TempDir()
	project := "cpj-8888888888888888"
	_, replyID := pigeonSeedCLI(t, ws, project, "order")
	dumpPath := filepath.Join(t.TempDir(), "pigeonhole-order.sql")
	if out, errOut, code := pigeonRun(t, ws, "backup", dumpPath); code != 0 {
		t.Fatalf("backup: %d %s %s", code, out, errOut)
	}
	body, err := os.ReadFile(dumpPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(body), "\n")
	var replyIdx, parentIdx int
	for i, line := range lines {
		if strings.HasPrefix(line, "INSERT INTO pigeonhole_messages VALUES(") {
			if strings.Contains(line, replyID) {
				replyIdx = i
			} else {
				parentIdx = i
			}
		}
	}
	if replyIdx == 0 || parentIdx == 0 {
		t.Skip("the dump did not carry both pigeonhole rows")
	}
	lines[parentIdx], lines[replyIdx] = lines[replyIdx], lines[parentIdx]
	reordered := filepath.Join(t.TempDir(), "pigeonhole-order-reordered.sql")
	if err := os.WriteFile(reordered, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, errOut, code := pigeonRestoreRun(t, ws, "y\n", "restore-db", reordered); code != 0 {
		t.Fatalf("restore reply-before-parent: %d %s %s", code, out, errOut)
	}
	var n int
	if err := pigeonOpenDB(t, ws).QueryRow(
		`SELECT COUNT(*) FROM pigeonhole_messages WHERE id = ?`, replyID).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("the reordered reply did not survive the restore")
	}
}

// TestPigeonholeRestoreRefusesCrossProjectReply proves a dump carrying a
// cross-project reply fails the foreign-key check.
func TestPigeonholeRestoreRefusesCrossProjectReply(t *testing.T) {
	ws := t.TempDir()
	project := "cpj-9999999999999999"
	_, replyID := pigeonSeedCLI(t, ws, project, "cross")
	dumpPath := filepath.Join(t.TempDir(), "pigeonhole-cross.sql")
	if out, errOut, code := pigeonRun(t, ws, "backup", dumpPath); code != 0 {
		t.Fatalf("backup: %d %s %s", code, out, errOut)
	}
	body, err := os.ReadFile(dumpPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(body), "\n")
	found := false
	for i, line := range lines {
		if strings.HasPrefix(line, "INSERT INTO pigeonhole_messages VALUES(") && strings.Contains(line, replyID) {
			lines[i] = strings.Replace(line, project, "cpj-aaaaaaaaaaaaaaab", 1)
			found = true
			break
		}
	}
	if !found {
		t.Skip("the dump did not carry the reply row")
	}
	path := filepath.Join(t.TempDir(), "pigeonhole-cross.sql")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, errOut, code := pigeonRestoreRun(t, ws, "y\n", "restore-db", path); code == 0 {
		t.Fatalf("a cross-project reply dump was accepted: %s %s", out, errOut)
	}
}

// TestPigeonholeRestoreFromPreFeatureDump proves an older dump without
// the table restores, the next open migrates the mailbox in, and sending
// works afterwards.
func TestPigeonholeRestoreFromPreFeatureDump(t *testing.T) {
	ws := t.TempDir()
	project := "cpj-aaaaaaaaaaaaaaac"
	pigeonSeedCLI(t, ws, project, "pre")
	dumpPath := filepath.Join(t.TempDir(), "pigeonhole-pre.sql")
	if out, errOut, code := pigeonRun(t, ws, "backup", dumpPath); code != 0 {
		t.Fatalf("backup: %d %s %s", code, out, errOut)
	}
	body, err := os.ReadFile(dumpPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(body), "\n")
	kept := make([]string, 0, len(lines))
	skipStatement := false
	for _, line := range lines {
		if strings.HasPrefix(line, "CREATE TABLE pigeonhole_messages") ||
			strings.HasPrefix(line, "CREATE INDEX idx_pigeonhole") {
			skipStatement = true
		}
		if skipStatement {
			if strings.HasSuffix(strings.TrimSpace(line), ";") {
				skipStatement = false
			}
			continue
		}
		if strings.HasPrefix(line, "INSERT INTO pigeonhole_messages") ||
			strings.Contains(line, "pigeonholes_v1") {
			continue
		}
		kept = append(kept, line)
	}
	if strings.Contains(strings.Join(kept, "\n"), "pigeonhole_messages") {
		t.Skip("the dump did not strip cleanly")
	}
	path := filepath.Join(t.TempDir(), "pigeonhole-pre.sql")
	if err := os.WriteFile(path, []byte(strings.Join(kept, "\n")), 0o600); err != nil {
		t.Fatal(err)
	}
	if out, errOut, code := pigeonRestoreRun(t, ws, "y\n", "restore-db", path); code != 0 {
		t.Fatalf("pre-feature restore: %d %s %s", code, out, errOut)
	}
	// The next CLI invocation opens the restored DB and applies the
	// migration.
	if out, errOut, code := pigeonRun(t, ws, "pigeonhole", "address", "--project", project, "--address", "delta", "--json"); code != 0 {
		t.Fatalf("reopen after pre-feature restore: %d %s %s", code, out, errOut)
	}
	sent := pigeonSend(t, ws, project, "alpha", "delta", "After restore", "works", "post-restore")
	if sent["message_id"] == nil {
		t.Fatalf("send after pre-feature restore = %+v", sent)
	}
}
