package main

// pigeonhole_ack_batch_test.go — issue #306 operator cleanup slice at the
// CLI boundary: bounded inspect/filter selection, non-consuming preview
// (--dry-run), and atomic exact-(project, address) batch acknowledgement
// through the freshly-built mpm binary in disposable workspaces.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func ackBatchCLI(t *testing.T, ws string, args ...string) map[string]interface{} {
	t.Helper()
	full := append([]string{"pigeonhole"}, args...)
	full = append(full, "--json")
	out, errOut, code := pigeonRun(t, ws, full...)
	if code == 0 {
		t.Fatalf("expected refusal, got rc=0: %s %s", out, errOut)
	}
	return pigeonJSON(t, out)
}

func ackBatchRowState(t *testing.T, db *sql.DB, id string) (sql.NullInt64, sql.NullInt64, sql.NullString, sql.NullString) {
	t.Helper()
	var readAt, ackAt sql.NullInt64
	var readBy, ackBy sql.NullString
	if err := db.QueryRow(`SELECT read_at, acknowledged_at, read_by, acknowledged_by
		FROM pigeonhole_messages WHERE id = ?`, id).Scan(&readAt, &ackAt, &readBy, &ackBy); err != nil {
		t.Fatalf("read row %s: %v", id, err)
	}
	return readAt, ackAt, readBy, ackBy
}

func TestPigeonholeAckBatchCLIPreviewApplyScopeAndRefusals(t *testing.T) {
	const projectA = "cpj-3131313131313131"
	const projectB = "cpj-3232323232323232"
	ws := pigeonWorkspace(t, projectA)
	if out, errOut, code := pigeonRun(t, ws, "assignment", "create-project", "--id", projectB, "--json"); code != 0 {
		t.Fatalf("create project B: rc=%d %s %s", code, out, errOut)
	}
	db, err := sql.Open("sqlite3", filepath.Join(ws, "src", "db", "mpm.db")+"?_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	i64 := func(v int64) *int64 { return &v }
	a1, a2, a3, a4, a5 := slice1MsgID(1), slice1MsgID(2), slice1MsgID(3), slice1MsgID(4), slice1MsgID(5)
	b1 := slice1MsgID(10)

	// Project A/alpha: mixed read/ack states plus an unselected message.
	slice1SeedRow(t, db, a1, projectA, "omega", "alpha", "read unacked", "body", nil, 100, i64(101), nil)
	slice1SeedRow(t, db, a2, projectA, "omega", "alpha", "unread unacked", "body", nil, 200, nil, nil)
	slice1SeedRow(t, db, a3, projectA, "omega", "alpha", "read acked", "body", nil, 300, i64(301), i64(302))
	slice1SeedRow(t, db, a4, projectA, "omega", "alpha", "unselected read", "body", nil, 400, i64(401), nil)
	slice1SeedRow(t, db, a5, projectA, "omega", "alpha", "single ack legacy", "body", nil, 450, i64(451), nil)
	// Decoys: same address in project B, overlapping address in project A.
	slice1SeedRow(t, db, b1, projectB, "omega", "alpha", "other project", "body", nil, 500, i64(501), nil)
	slice1SeedRow(t, db, slice1MsgID(11), projectA, "omega", "alpha-2", "overlap address", "body", nil, 600, i64(601), nil)

	// Bounded inspect/filter already exposes the read-but-unacknowledged
	// cleanup candidates without mutating state.
	out, errOut, code := pigeonRun(t, ws, "pigeonhole", "check",
		"--project", projectA, "--address", "alpha", "--state", "read_unacknowledged", "--json")
	if code != 0 {
		t.Fatalf("check filter: rc=%d %s %s", code, out, errOut)
	}
	candidates := pigeonJSON(t, out)
	if candidates["count"] != float64(3) {
		t.Fatalf("read_unacknowledged candidates = %+v", candidates)
	}

	// ── Preview via --dry-run: no mutation, explicit scope/status/counts. ──
	out, errOut, code = pigeonRun(t, ws, "pigeonhole", "ack",
		"--project", projectA, "--address", "alpha",
		"--id", a1, "--id", a2, "--id", a3, "--id", a1,
		"--dry-run", "--json")
	if code != 0 {
		t.Fatalf("preview: rc=%d %s %s", code, out, errOut)
	}
	preview := pigeonJSON(t, out)
	if preview["success"] != true || preview["dry_run"] != true ||
		preview["project_id"] != projectA || preview["address"] != "alpha" ||
		preview["project_live"] != true {
		t.Fatalf("preview envelope = %+v", preview)
	}
	if preview["selected"] != float64(3) || preview["duplicates_removed"] != float64(1) ||
		preview["would_acknowledge"] != float64(2) ||
		preview["newly_acknowledged"] != float64(0) ||
		preview["already_acknowledged"] != float64(1) {
		t.Fatalf("preview counters = %+v", preview)
	}
	items := preview["items"].([]interface{})
	if len(items) != 3 {
		t.Fatalf("preview items = %+v", items)
	}
	if items[0].(map[string]interface{})["status"] != "would_acknowledge" ||
		items[1].(map[string]interface{})["status"] != "would_acknowledge" ||
		items[2].(map[string]interface{})["status"] != "already_acknowledged" {
		t.Fatalf("preview item statuses = %+v", items)
	}
	beforeCounts := preview["counts_before"].(map[string]interface{})
	afterCounts := preview["counts_after"].(map[string]interface{})
	if beforeCounts["outstanding"] != float64(4) || beforeCounts["read_unacknowledged"] != float64(3) ||
		afterCounts["outstanding"] != float64(2) || afterCounts["read_unacknowledged"] != float64(2) ||
		afterCounts["read_acknowledged"] != float64(2) || afterCounts["total"] != float64(5) {
		t.Fatalf("preview counts before=%+v after=%+v", beforeCounts, afterCounts)
	}
	for _, id := range []string{a1, a2, a3, a4, a5, b1, slice1MsgID(11)} {
		readAt, ackAt, _, _ := ackBatchRowState(t, db, id)
		if id == a1 && (readAt.Valid != true || ackAt.Valid) {
			t.Fatalf("preview changed %s: read=%v ack=%v", id, readAt.Valid, ackAt.Valid)
		}
		if id == a2 && (readAt.Valid || ackAt.Valid) {
			t.Fatalf("preview changed %s: read=%v ack=%v", id, readAt.Valid, ackAt.Valid)
		}
		if id == a3 && (!ackAt.Valid || ackAt.Int64 != 302) {
			t.Fatalf("preview changed a3 ack: %+v", ackAt)
		}
	}
	afterPreviewCheck := pigeonMustCLI(t, ws, "check", "--project", projectA, "--address", "alpha", "--json")
	if afterPreviewCheck["counts"].(map[string]interface{})["outstanding"] != float64(4) {
		t.Fatalf("preview changed mailbox counts: %+v", afterPreviewCheck["counts"])
	}

	// Human preview is explicit and does not look like an apply.
	out, errOut, code = pigeonRun(t, ws, "pigeonhole", "ack",
		"--project", projectA, "--address", "alpha", "--id", a1, "--dry-run")
	if code != 0 {
		t.Fatalf("human preview: rc=%d %s %s", code, out, errOut)
	}
	if !strings.Contains(out, "preview (dry run") || !strings.Contains(out, projectA) ||
		!strings.Contains(out, "address alpha") || !strings.Contains(out, "would_acknowledge") {
		t.Fatalf("human preview output = %q", out)
	}

	// ── Unsafe selections refuse typed and leave state unchanged. ──
	missingProject := ackBatchCLI(t, ws, "ack", "--address", "alpha", "--id", a1, "--id", a2)
	if missingProject["success"] != false || missingProject["reason"] != "pigeonhole_invalid" {
		t.Fatalf("missing project batch refusal = %+v", missingProject)
	}
	missingProjectPreview := ackBatchCLI(t, ws, "ack", "--address", "alpha", "--id", a1, "--dry-run")
	if missingProjectPreview["reason"] != "pigeonhole_invalid" {
		t.Fatalf("missing project preview refusal = %+v", missingProjectPreview)
	}
	noIDs := ackBatchCLI(t, ws, "ack", "--project", projectA, "--address", "alpha", "--dry-run")
	if noIDs["reason"] != "pigeonhole_invalid" {
		t.Fatalf("empty selection refusal = %+v", noIDs)
	}
	malformedID := ackBatchCLI(t, ws, "ack", "--project", projectA, "--address", "alpha", "--id", a1, "--id", "not-a-msg")
	if malformedID["reason"] != "pigeonhole_invalid" {
		t.Fatalf("malformed id refusal = %+v", malformedID)
	}
	wrongProject := ackBatchCLI(t, ws, "ack", "--project", projectB, "--address", "alpha", "--id", a1)
	if wrongProject["reason"] != "pigeonhole_not_found" {
		t.Fatalf("cross-project refusal = %+v", wrongProject)
	}
	wrongAddress := ackBatchCLI(t, ws, "ack", "--project", projectA, "--address", "alpha-2", "--id", a1)
	if wrongAddress["reason"] != "pigeonhole_not_found" {
		t.Fatalf("cross-address refusal = %+v", wrongAddress)
	}
	nonexistent := ackBatchCLI(t, ws, "ack", "--project", projectA, "--address", "alpha", "--id", slice1MsgID(999))
	if nonexistent["reason"] != "pigeonhole_not_found" {
		t.Fatalf("nonexistent id refusal = %+v", nonexistent)
	}
	atomicArgs := []string{"ack", "--project", projectA, "--address", "alpha", "--id", a1}
	atomicArgs = append(atomicArgs, "--id", b1)
	mixedProject := ackBatchCLI(t, ws, atomicArgs...)
	if mixedProject["reason"] != "pigeonhole_not_found" {
		t.Fatalf("mixed-project refusal = %+v", mixedProject)
	}
	// The valid id in that refused batch must remain unacknowledged.
	if _, ackAt, _, _ := ackBatchRowState(t, db, a1); ackAt.Valid {
		t.Fatal("refused batch partially acknowledged a1")
	}
	tooManyArgs := []string{"ack", "--project", projectA, "--address", "alpha"}
	for i := 0; i < 101; i++ {
		tooManyArgs = append(tooManyArgs, "--id", fmt.Sprintf("msg-%016x", i+1000))
	}
	tooMany := ackBatchCLI(t, ws, tooManyArgs...)
	if tooMany["reason"] != "pigeonhole_invalid" {
		t.Fatalf("over-bound refusal = %+v", tooMany)
	}

	// ── Apply the scoped selection: atomic, idempotent, retained. ──
	out, errOut, code = pigeonRun(t, ws, "pigeonhole", "ack",
		"--project", projectA, "--address", "alpha",
		"--id", a1, "--id", a2, "--id", a3, "--json")
	if code != 0 {
		t.Fatalf("apply: rc=%d %s %s", code, out, errOut)
	}
	applied := pigeonJSON(t, out)
	if applied["dry_run"] != false || applied["newly_acknowledged"] != float64(2) ||
		applied["already_acknowledged"] != float64(1) || applied["would_acknowledge"] != float64(2) {
		t.Fatalf("applied result = %+v", applied)
	}
	for i, want := range []string{"acknowledged", "acknowledged", "already_acknowledged"} {
		if got := applied["items"].([]interface{})[i].(map[string]interface{})["status"]; got != want {
			t.Errorf("applied item %d status = %v, want %s", i, got, want)
		}
	}
	// a3 keeps its original durable acknowledgement timestamp.
	if _, ackAt, _, _ := ackBatchRowState(t, db, a3); !ackAt.Valid || ackAt.Int64 != 302 {
		t.Fatalf("a3 acknowledgement timestamp changed: %+v", ackAt)
	}
	// Unselected mail, the other project's same-label mailbox, and the
	// overlapping address are untouched.
	if _, ackAt, _, _ := ackBatchRowState(t, db, a4); ackAt.Valid {
		t.Fatal("unselected a4 was acknowledged")
	}
	if _, ackAt, _, _ := ackBatchRowState(t, db, b1); ackAt.Valid {
		t.Fatal("other project mailbox b1 was acknowledged")
	}
	if _, ackAt, _, _ := ackBatchRowState(t, db, slice1MsgID(11)); ackAt.Valid {
		t.Fatal("overlapping address mailbox was acknowledged")
	}
	// Verify via check/history that only a4 remains outstanding and the
	// acknowledged rows are retained in history.
	remaining := pigeonMustCLI(t, ws, "check", "--project", projectA, "--address", "alpha", "--json")
	if remaining["count"] != float64(2) ||
		remaining["counts"].(map[string]interface{})["outstanding"] != float64(2) {
		t.Fatalf("remaining inbox = %+v", remaining)
	}
	remainingIDs := pigeonMessageIDs(t, remaining)
	if len(remainingIDs) != 2 || remainingIDs[0] != a5 || remainingIDs[1] != a4 {
		t.Fatalf("remaining ids = %v, want [%s %s]", remainingIDs, a5, a4)
	}
	history := pigeonMustCLI(t, ws, "history", "--project", projectA, "--address", "alpha", "--json")
	if history["count"] != float64(3) {
		t.Fatalf("history after batch ack = %+v", history)
	}
	// No rows were deleted.
	var totalRows int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pigeonhole_messages WHERE id IN (?,?,?,?,?)`,
		a1, a2, a3, a4, a5).Scan(&totalRows); err != nil || totalRows != 5 {
		t.Fatalf("rows retained = %d, %v", totalRows, err)
	}

	// Repeat apply is idempotent and preserves the first ack timestamps.
	_, a1AckBefore, _, _ := ackBatchRowState(t, db, a1)
	out, errOut, code = pigeonRun(t, ws, "pigeonhole", "ack",
		"--project", projectA, "--address", "alpha",
		"--id", a1, "--id", a2, "--id", a3, "--json")
	if code != 0 {
		t.Fatalf("repeat apply: rc=%d %s %s", code, out, errOut)
	}
	repeat := pigeonJSON(t, out)
	if repeat["newly_acknowledged"] != float64(0) || repeat["already_acknowledged"] != float64(3) {
		t.Fatalf("repeat apply result = %+v", repeat)
	}
	if _, a1AckAfter, _, _ := ackBatchRowState(t, db, a1); a1AckAfter.Int64 != a1AckBefore.Int64 {
		t.Fatalf("repeat apply changed a1 ack timestamp: %d -> %d", a1AckBefore.Int64, a1AckAfter.Int64)
	}

	// The existing single-id acknowledgement wire shape is unchanged.
	singleOut, errOut, code := pigeonRun(t, ws, "pigeonhole", "ack",
		"--id", a5, "--address", "alpha", "--json")
	if code != 0 {
		t.Fatalf("single ack: rc=%d %s %s", code, singleOut, errOut)
	}
	var single map[string]interface{}
	if err := json.Unmarshal([]byte(singleOut), &single); err != nil {
		t.Fatalf("single ack JSON: %v\n%s", err, singleOut)
	}
	if single["success"] != true || single["message_id"] != a5 ||
		single["already_acknowledged"] != false {
		t.Fatalf("single ack shape = %+v", single)
	}
	if _, present := single["items"]; present {
		t.Fatalf("single ack gained batch fields: %+v", single)
	}
}

// TestPigeonholeDryRunRejectedOnNonAckVerbs pins the narrow safety guard:
// --dry-run is a preview mode for ack only, so every other verb must refuse
// it before writing or recording read attribution instead of silently
// ignoring it and proceeding.
func TestPigeonholeDryRunRejectedOnNonAckVerbs(t *testing.T) {
	const project = "cpj-4141414141414141"
	ws := pigeonWorkspace(t, project)
	db, err := sql.Open("sqlite3", filepath.Join(ws, "src", "db", "mpm.db")+"?_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	m1, m2 := slice1MsgID(1), slice1MsgID(2)
	slice1SeedRow(t, db, m1, project, "omega", "alpha", "inbound", "body", nil, 100, nil, nil)
	slice1SeedRow(t, db, m2, project, "alpha", "omega", "outbound", "body", nil, 200, nil, nil)

	cases := []struct {
		verb string
		args []string
	}{
		{"send", []string{"send", "--project", project, "--from", "omega", "--to", "alpha",
			"--subject", "s", "--body", "b", "--idempotency-key", "dry-send"}},
		{"check", []string{"check", "--project", project, "--address", "alpha"}},
		{"read", []string{"read", "--id", m1, "--address", "alpha"}},
		{"reply", []string{"reply", "--id", m1, "--from", "alpha", "--body", "r",
			"--idempotency-key", "dry-reply"}},
		{"address", []string{"address", "--project", project, "--address", "alpha"}},
		{"sent", []string{"sent", "--project", project, "--address", "alpha"}},
		{"history", []string{"history", "--project", project, "--address", "alpha"}},
		{"show", []string{"show", "--id", m2, "--address", "alpha"}},
		{"conversation", []string{"conversation", "--id", m1, "--address", "alpha"}},
		{"peek", []string{"peek", "--project", project, "--address", "alpha", "--id", m1}},
	}
	for _, tc := range cases {
		t.Run(tc.verb, func(t *testing.T) {
			args := append([]string{"pigeonhole"}, tc.args...)
			args = append(args, "--dry-run", "--json")
			out, errOut, code := pigeonRun(t, ws, args...)
			if code != 1 {
				t.Fatalf("%s --dry-run: rc=%d, want 1\nstdout=%s\nstderr=%s", tc.verb, code, out, errOut)
			}
			doc := pigeonJSON(t, out)
			if doc["success"] != false || doc["reason"] != "pigeonhole_invalid" {
				t.Fatalf("%s --dry-run refusal = %+v", tc.verb, doc)
			}
			msg, _ := doc["error"].(string)
			if !strings.Contains(msg, "--dry-run") || !strings.Contains(msg, tc.verb) {
				t.Fatalf("%s --dry-run refusal error = %q", tc.verb, msg)
			}
		})
	}

	// The human (non-JSON) path refuses just as loudly.
	out, errOut, code := pigeonRun(t, ws, "pigeonhole", "send",
		"--project", project, "--from", "omega", "--to", "alpha",
		"--subject", "s", "--body", "b", "--idempotency-key", "dry-send-human", "--dry-run")
	if code == 0 || !strings.Contains(errOut, "--dry-run") || !strings.Contains(out+errOut, "send") {
		t.Fatalf("human send --dry-run: rc=%d stdout=%q stderr=%q", code, out, errOut)
	}

	// No verb wrote anything or attributed a read.
	var rows int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pigeonhole_messages`).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("row count after refused verbs = %d, %v", rows, err)
	}
	for _, id := range []string{m1, m2} {
		readAt, ackAt, _, _ := ackBatchRowState(t, db, id)
		if readAt.Valid || ackAt.Valid {
			t.Fatalf("refused verb mutated %s: read=%v ack=%v", id, readAt.Valid, ackAt.Valid)
		}
	}

	// ack remains the one verb that accepts --dry-run as a non-mutating preview.
	out, errOut, code = pigeonRun(t, ws, "pigeonhole", "ack",
		"--project", project, "--address", "alpha", "--id", m1, "--dry-run", "--json")
	if code != 0 {
		t.Fatalf("ack --dry-run: rc=%d stdout=%s stderr=%s", code, out, errOut)
	}
	preview := pigeonJSON(t, out)
	if preview["success"] != true || preview["dry_run"] != true {
		t.Fatalf("ack --dry-run preview = %+v", preview)
	}
}
