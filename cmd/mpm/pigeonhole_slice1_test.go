package main

// pigeonhole_slice1_test.go — issue #306 slice 1 CLI/MCP parity,
// newest-first pagination compatibility, explicit states/filters/counts,
// and bounded non-consuming peek through the real mpm binary.

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	_ "github.com/mattn/go-sqlite3"
)

func slice1MsgID(n int) string { return fmt.Sprintf("msg-%016x", n) }

func slice1SeedRow(t *testing.T, db *sql.DB, id, project, sender, recipient, subject, body string,
	ref *string, createdAt int64, readAt, ackAt *int64) {
	t.Helper()
	var refArg interface{}
	if ref != nil {
		refArg = *ref
	}
	var readArg, readByArg interface{}
	if readAt != nil {
		readArg, readByArg = *readAt, recipient
	}
	var ackArg, ackByArg interface{}
	if ackAt != nil {
		ackArg, ackByArg = *ackAt, recipient
	}
	if _, err := db.Exec(`INSERT INTO pigeonhole_messages
		(id, project_id, sender, recipient, subject, body, reference,
		 idempotency_key, created_at, read_at, read_by, acknowledged_at, acknowledged_by)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		id, project, sender, recipient, subject, body, refArg,
		id, createdAt, readArg, readByArg, ackArg, ackByArg); err != nil {
		t.Fatalf("seed pigeonhole row %s: %v", id, err)
	}
}

func TestPigeonholeSlice1CLIMCPParityAndPagination(t *testing.T) {
	const project = "cpj-1515151515151515"
	const other = "cpj-1616161616161616"
	ws := pigeonWorkspace(t, project)
	if out, errOut, code := pigeonRun(t, ws, "assignment", "create-project", "--id", other, "--json"); code != 0 {
		t.Fatalf("create other project: rc=%d %s %s", code, out, errOut)
	}

	db, err := sql.Open("sqlite3", filepath.Join(ws, "src", "db", "mpm.db")+"?_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	ref306 := "https://github.com/flowbyte-com/mpm/pull/306"
	ref311 := "https://github.com/flowbyte-com/mpm/pull/311"
	i64 := func(v int64) *int64 { return &v }

	// Four read/ack combinations in delta's mailbox. A row in another
	// project and a row for an overlapping address must not leak into it.
	d1 := slice1MsgID(1)
	d2 := slice1MsgID(2)
	d3 := slice1MsgID(3)
	d4 := slice1MsgID(4)
	slice1SeedRow(t, db, d1, project, "omega", "delta", "Review request PR306", "0123456789ABCDEF", &ref306, 500, nil, nil)
	slice1SeedRow(t, db, d2, project, "omega", "delta", "review read", "read body", &ref311, 600, i64(601), nil)
	slice1SeedRow(t, db, d3, project, "bravo", "delta", "unread acked", "ack body", nil, 700, nil, i64(701))
	slice1SeedRow(t, db, d4, project, "omega", "delta", "read acked", "done", &ref306, 800, i64(801), i64(802))
	slice1SeedRow(t, db, slice1MsgID(90), other, "omega", "delta", "other project", "other", &ref306, 900, nil, nil)
	slice1SeedRow(t, db, slice1MsgID(91), project, "omega", "delta-2", "overlapping address", "other", &ref306, 950, nil, nil)

	// 105 outstanding messages for alpha (over 100) with exact ordering.
	for i := 1; i <= 105; i++ {
		slice1SeedRow(t, db, slice1MsgID(i+1000), project, "omega", "alpha",
			fmt.Sprintf("alpha %03d", i), "body", nil, int64(1000+i), nil, nil)
	}

	cliCheck := func(args ...string) map[string]interface{} {
		t.Helper()
		full := append([]string{"pigeonhole", "check"}, args...)
		out, errOut, code := pigeonRun(t, ws, full...)
		if code != 0 {
			t.Fatalf("CLI %v: rc=%d %s %s", full, code, out, errOut)
		}
		return pigeonJSON(t, out)
	}
	mcp := func(action string, params map[string]interface{}) map[string]interface{} {
		t.Helper()
		encoded, err := json.Marshal(map[string]interface{}{"action": action, "params": params})
		if err != nil {
			t.Fatal(err)
		}
		out, errOut, code := pigeonRun(t, ws, "call", "mpm_pigeonhole", "--payload", string(encoded))
		if code != 0 {
			t.Fatalf("MCP %s: rc=%d %s %s", action, code, out, errOut)
		}
		return pigeonJSON(t, out)
	}

	wantCounts := map[string]interface{}{
		"total": float64(4), "new_mail": float64(1), "outstanding": float64(2), "unread": float64(2),
		"unread_unacknowledged": float64(1), "read_unacknowledged": float64(1),
		"unread_acknowledged": float64(1), "read_acknowledged": float64(1),
	}

	// Default CLI check: newest-first outstanding, explicit counts, legacy
	// gateway fields intact, no bodies or references in envelopes.
	cliDefault := cliCheck("--project", project, "--address", "delta", "--json")
	for _, field := range []string{"success", "project_id", "address", "messages", "count", "next_cursor", "truncated", "counts", "state"} {
		if _, ok := cliDefault[field]; !ok {
			t.Fatalf("check response missing gateway/new field %q: %+v", field, cliDefault)
		}
	}
	if cliDefault["success"] != true || cliDefault["state"] != "outstanding" ||
		cliDefault["count"] != float64(2) || cliDefault["truncated"] != false ||
		cliDefault["next_cursor"] != "" || cliDefault["project_id"] != project ||
		cliDefault["address"] != "delta" {
		t.Fatalf("default check metadata = %+v", cliDefault)
	}
	if !reflect.DeepEqual(cliDefault["counts"], wantCounts) {
		t.Fatalf("default counts = %+v, want %+v", cliDefault["counts"], wantCounts)
	}
	msgs := cliDefault["messages"].([]interface{})
	if len(msgs) != 2 || msgs[0].(map[string]interface{})["id"] != d2 ||
		msgs[1].(map[string]interface{})["id"] != d1 {
		t.Fatalf("default message order = %+v", msgs)
	}
	for _, raw := range msgs {
		m := raw.(map[string]interface{})
		for _, forbidden := range []string{"body", "reference"} {
			if _, leaked := m[forbidden]; leaked {
				t.Fatalf("check envelope leaked %s: %+v", forbidden, m)
			}
		}
		for _, field := range []string{"id", "sender", "subject", "created_at", "reply_to", "read_at", "read_by", "acknowledged_at", "acknowledged_by"} {
			if _, present := m[field]; !present {
				t.Errorf("check envelope missing %q: %+v", field, m)
			}
		}
	}
	// d2 is read-but-unacknowledged, preserving read attribution.
	if msgs[0].(map[string]interface{})["read_by"] != "delta" ||
		msgs[0].(map[string]interface{})["acknowledged_at"] != nil {
		t.Fatalf("d2 attribution = %+v", msgs[0])
	}

	// Explicit views and filters through both surfaces, with exact parity.
	queries := []string{
		"--project", project, "--address", "delta", "--state", "unread", "--json",
	}
	unread := cliCheck(queries...)
	if unread["state"] != "unread" || unread["count"] != float64(2) {
		t.Fatalf("unread view = %+v", unread)
	}
	uMsgs := unread["messages"].([]interface{})
	if uMsgs[0].(map[string]interface{})["id"] != d3 || uMsgs[1].(map[string]interface{})["id"] != d1 {
		t.Fatalf("unread order = %+v", uMsgs)
	}

	filtered := cliCheck("--project", project, "--address", "delta",
		"--from", "omega", "--subject", "REVIEW", "--reference", ref311,
		"--since", "600", "--state", "read_unacknowledged", "--limit", "1", "--json")
	if filtered["count"] != float64(1) || filtered["truncated"] != false ||
		filtered["messages"].([]interface{})[0].(map[string]interface{})["id"] != d2 {
		t.Fatalf("filtered CLI check = %+v", filtered)
	}
	if !reflect.DeepEqual(filtered["counts"], wantCounts) {
		t.Fatalf("filtered counts should stay mailbox-wide: %+v", filtered["counts"])
	}

	mcpFiltered := mcp("check", map[string]interface{}{
		"project_id": project, "address": "delta", "sender": "omega",
		"subject": "REVIEW", "reference": ref311, "since": 600,
		"state": "read_unacknowledged", "limit": 1,
	})
	if !reflect.DeepEqual(filtered, mcpFiltered) {
		t.Fatalf("CLI/MCP filtered check diverged:\nCLI=%+v\nMCP=%+v", filtered, mcpFiltered)
	}
	mcpDefault := mcp("check", map[string]interface{}{"project_id": project, "address": "delta"})
	if !reflect.DeepEqual(cliDefault, mcpDefault) {
		t.Fatalf("CLI/MCP default check diverged:\nCLI=%+v\nMCP=%+v", cliDefault, mcpDefault)
	}
	mcpUnread := mcp("check", map[string]interface{}{"project_id": project, "address": "delta", "state": "unread"})
	if !reflect.DeepEqual(unread, mcpUnread) {
		t.Fatalf("CLI/MCP unread view diverged:\nCLI=%+v\nMCP=%+v", unread, mcpUnread)
	}

	// Invalid state is a typed refusal on both surfaces.
	out, errOut, code := pigeonRun(t, ws, "pigeonhole", "check", "--project", project, "--address", "delta",
		"--state", "bogus", "--json")
	if code == 0 || !strings.Contains(out+errOut, "pigeonhole_invalid") {
		t.Fatalf("invalid CLI state was accepted: rc=%d %s %s", code, out, errOut)
	}
	badMCP := mcp("check", map[string]interface{}{"project_id": project, "address": "delta", "state": "bogus"})
	if badMCP["success"] != false || badMCP["reason"] != "pigeonhole_invalid" {
		t.Fatalf("invalid MCP state = %+v", badMCP)
	}

	// Address counts parity.
	cliStatusOut, errOut, code := pigeonRun(t, ws, "pigeonhole", "address", "--project", project, "--address", "delta", "--json")
	if code != 0 {
		t.Fatalf("address: rc=%d %s %s", code, cliStatusOut, errOut)
	}
	cliStatus := pigeonJSON(t, cliStatusOut)
	mcpStatus := mcp("address", map[string]interface{}{"project_id": project, "address": "delta"})
	if !reflect.DeepEqual(cliStatus, mcpStatus) || !reflect.DeepEqual(cliStatus["counts"], wantCounts) {
		t.Fatalf("address parity/counts:\nCLI=%+v\nMCP=%+v", cliStatus, mcpStatus)
	}

	// Bounded non-consuming peek: CLI and MCP are identical and leave the
	// read/ack state of d1 untouched.
	cliPeekOut, errOut, code := pigeonRun(t, ws, "pigeonhole", "peek",
		"--project", project, "--address", "delta", "--id", d1, "--max-preview-bytes", "8", "--json")
	if code != 0 {
		t.Fatalf("peek: rc=%d %s %s", code, cliPeekOut, errOut)
	}
	cliPeek := pigeonJSON(t, cliPeekOut)
	if cliPeek["success"] != true || cliPeek["body_preview"] != "01234567" ||
		cliPeek["preview_bytes"] != float64(8) || cliPeek["body_bytes"] != float64(16) ||
		cliPeek["body_truncated"] != true {
		t.Fatalf("peek bounds = %+v", cliPeek)
	}
	peekMsg := cliPeek["message"].(map[string]interface{})
	if peekMsg["id"] != d1 || peekMsg["read_at"] != nil || peekMsg["acknowledged_at"] != nil {
		t.Fatalf("peek metadata = %+v", peekMsg)
	}
	if _, leaked := peekMsg["body"]; leaked {
		t.Fatal("peek message metadata carried the full body")
	}
	mcpPeek := mcp("peek", map[string]interface{}{
		"project_id": project, "address": "delta", "message_id": d1, "max_preview_bytes": 8,
	})
	if !reflect.DeepEqual(cliPeek, mcpPeek) {
		t.Fatalf("CLI/MCP peek diverged:\nCLI=%+v\nMCP=%+v", cliPeek, mcpPeek)
	}
	afterPeek := cliCheck("--project", project, "--address", "delta", "--json")
	if !reflect.DeepEqual(cliDefault, afterPeek) {
		t.Fatalf("peek mutated mailbox state:\nbefore=%+v\nafter=%+v", cliDefault, afterPeek)
	}
	var readAt, ackAt sql.NullInt64
	if err := db.QueryRow(`SELECT read_at, acknowledged_at FROM pigeonhole_messages WHERE id = ?`, d1).Scan(&readAt, &ackAt); err != nil {
		t.Fatal(err)
	}
	if readAt.Valid || ackAt.Valid {
		t.Fatalf("peek wrote attribution: read_at=%v ack_at=%v", readAt, ackAt)
	}
	// Scope refusal through the CLI.
	out, errOut, code = pigeonRun(t, ws, "pigeonhole", "peek", "--project", project,
		"--address", "alpha", "--id", d1, "--json")
	if code == 0 || !strings.Contains(out+errOut, "pigeonhole_not_found") {
		t.Fatalf("out-of-scope CLI peek was accepted: rc=%d %s %s", code, out, errOut)
	}

	// Gateway-compatible pagination on 105 messages: default limit returns
	// the newest 20; the versioned cursor reaches all 105 with a
	// full final page and no duplicates/loss.
	firstDefault := cliCheck("--project", project, "--address", "alpha", "--json")
	dm := firstDefault["messages"].([]interface{})
	if len(dm) != 20 || dm[0].(map[string]interface{})["id"] != slice1MsgID(1105) ||
		dm[19].(map[string]interface{})["id"] != slice1MsgID(1086) ||
		firstDefault["truncated"] != true || firstDefault["next_cursor"] == "" {
		t.Fatalf("default newest-20 page = %+v", firstDefault)
	}
	p1 := cliCheck("--project", project, "--address", "alpha", "--limit", "100", "--json")
	p1Msgs := p1["messages"].([]interface{})
	if len(p1Msgs) != 100 || p1["truncated"] != true ||
		p1Msgs[0].(map[string]interface{})["id"] != slice1MsgID(1105) ||
		p1Msgs[99].(map[string]interface{})["id"] != slice1MsgID(1006) {
		t.Fatalf("page 1 of 105 = len %d metadata %+v", len(p1Msgs), p1)
	}
	cursor, _ := p1["next_cursor"].(string)
	if len(cursor) > 128 {
		t.Fatalf("check cursor is %d bytes, want at most 128", len(cursor))
	}
	rawCursor, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		t.Fatalf("cursor is not base64url: %v", err)
	}
	if parts := strings.Split(string(rawCursor), ":"); len(parts) != 4 ||
		parts[0] != "check" || parts[1] != "v2" || parts[2] != "1006" ||
		parts[3] != slice1MsgID(1006) {
		t.Fatalf("cursor payload = %q", rawCursor)
	}
	p2 := cliCheck("--project", project, "--address", "alpha", "--limit", "100", "--cursor", cursor, "--json")
	p2Msgs := p2["messages"].([]interface{})
	if len(p2Msgs) != 5 || p2["truncated"] != false || p2["next_cursor"] != "" ||
		p2Msgs[0].(map[string]interface{})["id"] != slice1MsgID(1005) ||
		p2Msgs[4].(map[string]interface{})["id"] != slice1MsgID(1001) {
		t.Fatalf("page 2 full final = %+v", p2)
	}
	mcpP2 := mcp("check", map[string]interface{}{
		"project_id": project, "address": "alpha", "limit": 100, "cursor": cursor,
	})
	if !reflect.DeepEqual(p2, mcpP2) {
		t.Fatalf("CLI/MCP cursor page diverged:\nCLI=%+v\nMCP=%+v", p2, mcpP2)
	}
	seen := map[string]bool{}
	for i := 105; i >= 1; i-- {
		id := slice1MsgID(i + 1000)
		if seen[id] {
			t.Fatalf("duplicate %s", id)
		}
		seen[id] = true
	}
	for _, raw := range append(p1Msgs, p2Msgs...) {
		id := raw.(map[string]interface{})["id"].(string)
		if !seen[id] {
			t.Fatalf("unexpected/already-seen id %s in traversal", id)
		}
		delete(seen, id)
	}
	if len(seen) != 0 {
		t.Fatalf("pagination omitted %d messages", len(seen))
	}
	if p2["counts"].(map[string]interface{})["total"] != float64(105) {
		t.Fatalf("alpha counts = %+v", p2["counts"])
	}
}

// TestPigeonholeSlice1LegacyCursorRejectionCLIMCPParity is the CLI/MCP
// parity regression for the cursor upgrade boundary. It seeds the exact
// 25-message fixture from the independent review, presents the baseline
// d377c34c untagged ascending cursor through both surfaces, and requires
// the same fail-closed pigeonhole_invalid refusal with actionable restart
// guidance before any pagination occurs. A fresh check then issues a
// versioned check:v2 cursor (at most 128 bytes) that both surfaces accept
// and that reaches every message exactly once.
func TestPigeonholeSlice1LegacyCursorRejectionCLIMCPParity(t *testing.T) {
	const project = "cpj-aaaaaaaaaaaaaaab"
	ws := pigeonWorkspace(t, project)
	db, err := sql.Open("sqlite3", filepath.Join(ws, "src", "db", "mpm.db")+"?_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	for i := 1; i <= 25; i++ {
		slice1SeedRow(t, db, slice1MsgID(i), project, "omega", "delta",
			fmt.Sprintf("msg %d", i), "b", nil, int64(1000+i), nil, nil)
	}

	// Baseline d377c34c generated this cursor from its first ascending page
	// (rows ...0001..000a, limit 10): base64url("1010:msg-000000000000000a").
	legacy := "MTAxMDptc2ctMDAwMDAwMDAwMDAwMDAwYQ"
	rawLegacy, err := base64.RawURLEncoding.DecodeString(legacy)
	if err != nil || string(rawLegacy) != "1010:"+slice1MsgID(10) {
		t.Fatalf("legacy baseline cursor fixture drifted: %q, %v", rawLegacy, err)
	}

	cliOut, errOut, code := pigeonRun(t, ws, "pigeonhole", "check",
		"--project", project, "--address", "delta", "--limit", "10",
		"--cursor", legacy, "--json")
	if code == 0 {
		t.Fatalf("CLI accepted legacy ascending cursor: %s %s", cliOut, errOut)
	}
	cliErr := pigeonJSON(t, cliOut)
	mcpCall := func(action string, params map[string]interface{}) map[string]interface{} {
		t.Helper()
		encoded, err := json.Marshal(map[string]interface{}{"action": action, "params": params})
		if err != nil {
			t.Fatal(err)
		}
		out, errOut, code := pigeonRun(t, ws, "call", "mpm_pigeonhole", "--payload", string(encoded))
		if code != 0 {
			t.Fatalf("MCP %s: rc=%d %s %s", action, code, out, errOut)
		}
		return pigeonJSON(t, out)
	}
	mcpErr := mcpCall("check", map[string]interface{}{
		"project_id": project, "address": "delta", "limit": 10, "cursor": legacy,
	})
	if cliErr["success"] != false || mcpErr["success"] != false ||
		cliErr["reason"] != "pigeonhole_invalid" || mcpErr["reason"] != "pigeonhole_invalid" {
		t.Fatalf("legacy cursor refusal = CLI %+v MCP %+v", cliErr, mcpErr)
	}
	if !reflect.DeepEqual(cliErr, mcpErr) {
		t.Fatalf("CLI/MCP legacy refusal diverged:\nCLI=%+v\nMCP=%+v", cliErr, mcpErr)
	}
	refusal, _ := cliErr["error"].(string)
	if !strings.Contains(refusal, "legacy unversioned check cursor") ||
		!strings.Contains(refusal, "restart from a fresh check without a cursor") {
		t.Fatalf("legacy refusal lacks actionable restart guidance: %q", refusal)
	}

	// Restarting from a fresh check works on both surfaces and issues a
	// versioned cursor bounded well under the gateway's 128-byte limit.
	cliFreshOut, errOut, code := pigeonRun(t, ws, "pigeonhole", "check",
		"--project", project, "--address", "delta", "--limit", "10", "--json")
	if code != 0 {
		t.Fatalf("fresh CLI check: rc=%d %s %s", code, cliFreshOut, errOut)
	}
	cliFresh := pigeonJSON(t, cliFreshOut)
	if cliFresh["truncated"] != true || cliFresh["count"] != float64(10) {
		t.Fatalf("fresh check first page = %+v", cliFresh)
	}
	cursor, _ := cliFresh["next_cursor"].(string)
	if len(cursor) == 0 || len(cursor) > 128 {
		t.Fatalf("fresh check cursor length=%d, want 1..128", len(cursor))
	}
	rawCursor, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil || !strings.HasPrefix(string(rawCursor), "check:v2:") {
		t.Fatalf("fresh check cursor %q is not a versioned check:v2 cursor", cursor)
	}
	seen := map[string]bool{}
	addPage := func(page map[string]interface{}) {
		t.Helper()
		for _, raw := range page["messages"].([]interface{}) {
			id := raw.(map[string]interface{})["id"].(string)
			if seen[id] {
				t.Fatalf("duplicate message %s in fresh walk", id)
			}
			seen[id] = true
		}
	}
	addPage(cliFresh)
	if cliFresh["messages"].([]interface{})[0].(map[string]interface{})["id"] != slice1MsgID(25) ||
		cliFresh["messages"].([]interface{})[9].(map[string]interface{})["id"] != slice1MsgID(16) {
		t.Fatalf("fresh first page order = %+v", cliFresh["messages"])
	}
	mcpFresh := mcpCall("check", map[string]interface{}{
		"project_id": project, "address": "delta", "limit": 10,
	})
	if !reflect.DeepEqual(cliFresh, mcpFresh) {
		t.Fatalf("CLI/MCP fresh check diverged:\nCLI=%+v\nMCP=%+v", cliFresh, mcpFresh)
	}
	for {
		cliNextOut, errOut, code := pigeonRun(t, ws, "pigeonhole", "check",
			"--project", project, "--address", "delta", "--limit", "10",
			"--cursor", cursor, "--json")
		if code != 0 {
			t.Fatalf("CLI continuation: rc=%d %s %s", code, cliNextOut, errOut)
		}
		cliNext := pigeonJSON(t, cliNextOut)
		mcpNext := mcpCall("check", map[string]interface{}{
			"project_id": project, "address": "delta", "limit": 10, "cursor": cursor,
		})
		if !reflect.DeepEqual(cliNext, mcpNext) {
			t.Fatalf("CLI/MCP cursor continuation diverged:\nCLI=%+v\nMCP=%+v", cliNext, mcpNext)
		}
		addPage(cliNext)
		if cliNext["truncated"] != true {
			if cliNext["next_cursor"] != "" {
				t.Fatalf("final page carried cursor: %+v", cliNext)
			}
			break
		}
		nextCursor, _ := cliNext["next_cursor"].(string)
		if len(nextCursor) == 0 || len(nextCursor) > 128 {
			t.Fatalf("continuation cursor length=%d, want 1..128", len(nextCursor))
		}
		decoded, err := base64.RawURLEncoding.DecodeString(nextCursor)
		if err != nil || !strings.HasPrefix(string(decoded), "check:v2:") {
			t.Fatalf("continuation cursor %q is not a versioned check:v2 cursor", nextCursor)
		}
		cursor = nextCursor
	}
	if len(seen) != 25 {
		t.Fatalf("fresh versioned walk saw %d unique messages, want 25", len(seen))
	}
	for i := 1; i <= 25; i++ {
		if !seen[slice1MsgID(i)] {
			t.Fatalf("fresh versioned walk omitted %s", slice1MsgID(i))
		}
	}
}
