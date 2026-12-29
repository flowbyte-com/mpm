package main

// pigeonhole_cmds_test.go — Pigeonholes 001 CLI/MCP contract and the
// four-process acceptance test.
//
// The subprocess tests use the freshly-built `mpm` binary (see TestMain)
// and a disposable MPM_WORKSPACE. Each "process" is a real OS process; no
// in-memory object and no manually copied body carries state between
// them. The same database file is the only carrier.
//
// This is a subprocess-level acceptance test. It does NOT claim a real
// model/framework execution; the four "sessions" are independent CLI
// invocations with caller-supplied addresses.

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/flowbyte-com/mpm/internal/testenv"
)

// pigeonRun runs the freshly-built mpm binary in a disposable workspace.
func pigeonRun(t *testing.T, ws string, args ...string) (string, string, int) {
	t.Helper()
	if mpmBin == "" {
		t.Skip("mpm binary not built (see TestMain)")
	}
	cmd := exec.Command(mpmBin, args...)
	cmd.Env = testenv.WithExtra(t, "MPM_WORKSPACE="+ws, "MPM_SCHEDULER_DISABLED=1")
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

// pigeonJSON extracts the last JSON object from CLI output.
func pigeonJSON(t *testing.T, out string) map[string]interface{} {
	t.Helper()
	for i := len(out) - 1; i >= 0; i-- {
		if out[i] == '{' {
			var doc map[string]interface{}
			if err := json.Unmarshal([]byte(out[i:]), &doc); err == nil {
				return doc
			}
		}
	}
	t.Fatalf("no JSON object in output:\n%s", out)
	return nil
}

// pigeonWorkspace prepares a disposable workspace with a project.
func pigeonWorkspace(t *testing.T, project string) string {
	t.Helper()
	ws := t.TempDir()
	out, errOut, code := pigeonRun(t, ws, "assignment", "create-project", "--id", project, "--json")
	if code != 0 {
		t.Fatalf("create project: rc=%d\n%s\n%s", code, out, errOut)
	}
	return ws
}

func pigeonSend(t *testing.T, ws, project, from, to, subject, body, key string) map[string]interface{} {
	t.Helper()
	out, errOut, code := pigeonRun(t, ws, "pigeonhole", "send",
		"--project", project, "--from", from, "--to", to,
		"--subject", subject, "--body", body,
		"--idempotency-key", key, "--json")
	if code != 0 {
		t.Fatalf("send: rc=%d\n%s\n%s", code, out, errOut)
	}
	return pigeonJSON(t, out)
}

// TestPigeonholeCrossProcessFourSessionAcceptance is the mandatory
// Alpha → Delta acceptance: four independent OS processes, no shared
// memory, the database file is the only carrier.
func TestPigeonholeCrossProcessFourSessionAcceptance(t *testing.T) {
	const project = "cpj-1111111111111111"
	ws := pigeonWorkspace(t, project)

	// Process 1: Alpha sends Delta a review request and terminates.
	sent := pigeonSend(t, ws, project, "alpha", "delta", "Review request", "please review my change", "req-1")
	id, _ := sent["message_id"].(string)
	if !strings.HasPrefix(id, "msg-") || sent["duplicate"] != false {
		t.Fatalf("send receipt = %+v", sent)
	}

	// Process 2: Delta discovers and reads the request, then terminates.
	out, errOut, code := pigeonRun(t, ws, "pigeonhole", "check", "--project", project, "--address", "delta", "--json")
	if code != 0 {
		t.Fatalf("delta check: %d %s %s", code, out, errOut)
	}
	check := pigeonJSON(t, out)
	msgs := check["messages"].([]interface{})
	if len(msgs) != 1 || msgs[0].(map[string]interface{})["id"] != id {
		t.Fatalf("delta did not discover the request: %+v", check)
	}
	out, errOut, code = pigeonRun(t, ws, "pigeonhole", "read", "--id", id, "--address", "delta", "--json")
	if code != 0 {
		t.Fatalf("delta read: %d %s %s", code, out, errOut)
	}
	read := pigeonJSON(t, out)
	if read["first_read"] != true {
		t.Fatalf("first read = %+v", read)
	}
	// A fresh process must still see the message (read did not ack).
	out, _, _ = pigeonRun(t, ws, "pigeonhole", "check", "--project", project, "--address", "delta", "--json")
	if n := len(pigeonJSON(t, out)["messages"].([]interface{})); n != 1 {
		t.Fatalf("read removed the message from a fresh process: %d", n)
	}

	// Process 3: Delta acks and sends a correlated reply, then terminates.
	out, errOut, code = pigeonRun(t, ws, "pigeonhole", "ack", "--id", id, "--address", "delta", "--json")
	if code != 0 {
		t.Fatalf("delta ack: %d %s %s", code, out, errOut)
	}
	if pigeonJSON(t, out)["already_acknowledged"] != false {
		t.Fatalf("first ack = %s", out)
	}
	out, errOut, code = pigeonRun(t, ws, "pigeonhole", "reply", "--id", id, "--from", "delta",
		"--body", "on it", "--idempotency-key", "req-1-reply", "--json")
	if code != 0 {
		t.Fatalf("delta reply: %d %s %s", code, out, errOut)
	}
	reply := pigeonJSON(t, out)
	replyID, _ := reply["message_id"].(string)
	if reply["reply_to"] != id {
		t.Fatalf("reply correlation = %+v", reply)
	}
	// A fresh process sees the original acked (not outstanding).
	out, _, _ = pigeonRun(t, ws, "pigeonhole", "check", "--project", project, "--address", "delta", "--json")
	if n := len(pigeonJSON(t, out)["messages"].([]interface{})); n != 0 {
		t.Fatalf("acked message outstanding in a fresh process: %d", n)
	}

	// Process 4: Alpha discovers and reads Delta's reply.
	out, errOut, code = pigeonRun(t, ws, "pigeonhole", "check", "--project", project, "--address", "alpha", "--json")
	if code != 0 {
		t.Fatalf("alpha check: %d %s %s", code, out, errOut)
	}
	check = pigeonJSON(t, out)
	msgs = check["messages"].([]interface{})
	if len(msgs) != 1 {
		t.Fatalf("alpha did not discover the reply: %+v", check)
	}
	env := msgs[0].(map[string]interface{})
	if env["id"] != replyID || env["reply_to"] != id {
		t.Fatalf("alpha envelope = %+v", env)
	}
	out, errOut, code = pigeonRun(t, ws, "pigeonhole", "read", "--id", replyID, "--address", "alpha", "--json")
	if code != 0 {
		t.Fatalf("alpha read: %d %s %s", code, out, errOut)
	}
	if pigeonJSON(t, out)["message"].(map[string]interface{})["body"] != "on it" {
		t.Fatalf("alpha did not read the reply: %s", out)
	}
}

// TestPigeonholeMCPCrossProcess exercises the same service through the
// MCP surface in independent processes.
func TestPigeonholeMCPCrossProcess(t *testing.T) {
	const project = "cpj-2222222222222222"
	ws := pigeonWorkspace(t, project)

	call := func(action string, params map[string]interface{}) map[string]interface{} {
		t.Helper()
		payload, _ := json.Marshal(map[string]interface{}{"action": action, "params": params})
		out, errOut, code := pigeonRun(t, ws, "call", "mpm_pigeonhole", "--payload", string(payload))
		if code != 0 {
			t.Fatalf("%s: rc=%d\n%s\n%s", action, code, out, errOut)
		}
		return pigeonJSON(t, out)
	}
	sent := call("send", map[string]interface{}{
		"project_id": project, "sender": "alpha", "recipient": "delta",
		"subject": "Review request", "body": "please review", "idempotency_key": "mcp-req",
	})
	id := sent["message_id"].(string)
	check := call("check", map[string]interface{}{"project_id": project, "address": "delta"})
	if check["count"].(float64) != 1 {
		t.Fatalf("mcp check = %+v", check)
	}
	read := call("read", map[string]interface{}{"message_id": id, "address": "delta"})
	if read["message"].(map[string]interface{})["body"] != "please review" {
		t.Fatalf("mcp read = %+v", read)
	}
	ack := call("ack", map[string]interface{}{"message_id": id, "address": "delta"})
	if ack["already_acknowledged"] != false {
		t.Fatalf("mcp ack = %+v", ack)
	}
	reply := call("reply", map[string]interface{}{
		"message_id": id, "sender": "delta", "body": "on it", "idempotency_key": "mcp-reply",
	})
	if reply["reply_to"] != id {
		t.Fatalf("mcp reply = %+v", reply)
	}
	status := call("address", map[string]interface{}{"project_id": project, "address": "delta"})
	if status["outstanding"].(float64) != 0 {
		t.Fatalf("mcp address = %+v", status)
	}
}

// TestPigeonholeCrossProcessConcurrency proves concurrent same-key sends
// converge on exactly one logical message across OS processes.
func TestPigeonholeCrossProcessConcurrency(t *testing.T) {
	const project = "cpj-3333333333333333"
	ws := pigeonWorkspace(t, project)
	const n = 6
	ids := make([]string, n)
	errs := make([]string, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			out, errOut, code := pigeonRun(t, ws, "pigeonhole", "send",
				"--project", project, "--from", "alpha", "--to", "delta",
				"--subject", "Concurrent", "--body", "body",
				"--idempotency-key", "same-key", "--json")
			if code != 0 {
				errs[i] = out + errOut
				return
			}
			ids[i], _ = pigeonJSON(t, out)["message_id"].(string)
		}(i)
	}
	wg.Wait()
	first := ""
	for i := 0; i < n; i++ {
		if errs[i] != "" {
			t.Fatalf("concurrent send %d failed: %s", i, errs[i])
		}
		if first == "" {
			first = ids[i]
		} else if ids[i] != first {
			t.Fatalf("concurrent sends produced %s and %s", first, ids[i])
		}
	}
	// Exactly one row in the durable store.
	out, _, _ := pigeonRun(t, ws, "pigeonhole", "check", "--project", project, "--address", "delta", "--json")
	if n := len(pigeonJSON(t, out)["messages"].([]interface{})); n != 1 {
		t.Fatalf("concurrent sends stored %d messages", n)
	}
	// A conflicting retry is refused (not a second message).
	out, errOut, code := pigeonRun(t, ws, "pigeonhole", "send",
		"--project", project, "--from", "alpha", "--to", "delta",
		"--subject", "Concurrent", "--body", "different",
		"--idempotency-key", "same-key", "--json")
	if code == 0 || !strings.Contains(out+errOut, "pigeonhole_conflict") {
		t.Fatalf("conflicting retry was not refused: rc=%d %s %s", code, out, errOut)
	}
}

// TestPigeonholeWithdrawalReceipts pins the transaction clarification at
// the CLI boundary: retries recover receipts, new mail is refused, and
// read/ack remain available.
func TestPigeonholeWithdrawalReceipts(t *testing.T) {
	const project = "cpj-4444444444444444"
	ws := pigeonWorkspace(t, project)
	sent := pigeonSend(t, ws, project, "alpha", "delta", "Subject", "body", "keep-1")
	id := sent["message_id"].(string)

	// Withdraw through a direct connection to the DISPOSABLE database.
	script := `import sqlite3,sys
con=sqlite3.connect(sys.argv[1])
con.execute("UPDATE projects SET deleted_at=1796000000, deleted_by='test' WHERE id=?", (sys.argv[2],))
con.commit()
print(con.total_changes)`
	dbPath := filepath.Join(ws, "src", "db", "mpm.db")
	cmd := exec.Command("python3", "-c", script, dbPath, project)
	if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "1" {
		t.Fatalf("withdraw: %v %s", err, out)
	}
	// Identical retry recovers the durable receipt.
	dup := pigeonSend(t, ws, project, "alpha", "delta", "Subject", "body", "keep-1")
	if dup["message_id"] != id || dup["duplicate"] != true {
		t.Fatalf("retry after withdrawal = %+v", dup)
	}
	// New mail is refused.
	out, errOut, code := pigeonRun(t, ws, "pigeonhole", "send",
		"--project", project, "--from", "alpha", "--to", "delta",
		"--subject", "New", "--body", "body", "--idempotency-key", "new-1", "--json")
	if code == 0 || !strings.Contains(out+errOut, "pigeonhole_withdrawn") {
		t.Fatalf("new mail after withdrawal: rc=%d %s %s", code, out, errOut)
	}
	// Existing mail is readable and ackable.
	if out, errOut, code := pigeonRun(t, ws, "pigeonhole", "read", "--id", id, "--address", "delta", "--json"); code != 0 {
		t.Fatalf("read after withdrawal: %d %s %s", code, out, errOut)
	}
	if out, errOut, code := pigeonRun(t, ws, "pigeonhole", "ack", "--id", id, "--address", "delta", "--json"); code != 0 {
		t.Fatalf("ack after withdrawal: %d %s %s", code, out, errOut)
	}
}

// TestPigeonholeCheckProjectValidation pins CLI and MCP check project
// validation: valid live empty/nonempty projects keep their pages, unknown
// and withdrawn projects are typed refusals instead of empty inboxes, and
// malformed ids remain pigeonhole_invalid.
func TestPigeonholeCheckProjectValidation(t *testing.T) {
	const project = "cpj-7777777777777777"
	const emptyProject = "cpj-8888888888888888"
	ws := pigeonWorkspace(t, project)
	if out, errOut, code := pigeonRun(t, ws, "assignment", "create-project", "--id", emptyProject, "--json"); code != 0 {
		t.Fatalf("create empty project: rc=%d\n%s\n%s", code, out, errOut)
	}

	// Live project with no correspondence remains a successful empty page.
	out, errOut, code := pigeonRun(t, ws, "pigeonhole", "check", "--project", emptyProject, "--address", "delta", "--json")
	if code != 0 {
		t.Fatalf("live empty check: rc=%d %s %s", code, out, errOut)
	}
	emptyDoc := pigeonJSON(t, out)
	if emptyDoc["success"] != true || emptyDoc["count"] != float64(0) {
		t.Fatalf("live empty check = %+v", emptyDoc)
	}
	if msgs, ok := emptyDoc["messages"].([]interface{}); !ok || len(msgs) != 0 {
		t.Fatalf("live empty messages = %+v", emptyDoc["messages"])
	}
	mcpEmpty := pigeonMCP(t, ws, "check", map[string]interface{}{"project_id": emptyProject, "address": "delta"})
	if mcpEmpty["success"] != true || mcpEmpty["count"] != float64(0) {
		t.Fatalf("mcp live empty check = %+v", mcpEmpty)
	}

	pigeonSend(t, ws, project, "alpha", "delta", "Subject", "body", "check-scope-1")
	out, errOut, code = pigeonRun(t, ws, "pigeonhole", "check", "--project", project, "--address", "delta", "--json")
	if code != 0 {
		t.Fatalf("live nonempty check: rc=%d %s %s", code, out, errOut)
	}
	nonempty := pigeonJSON(t, out)
	if nonempty["success"] != true || nonempty["count"] != float64(1) {
		t.Fatalf("live nonempty check = %+v", nonempty)
	}

	// Unknown and malformed project ids refuse on CLI and MCP.
	for _, tc := range []struct {
		name   string
		id     string
		reason string
	}{
		{"unknown", "cpj-0000000000000000", "pigeonhole_not_found"},
		{"malformed", "not-a-project", "pigeonhole_invalid"},
	} {
		out, _, code := pigeonRun(t, ws, "pigeonhole", "check", "--project", tc.id, "--address", "delta", "--json")
		if code == 0 {
			t.Fatalf("%s CLI check succeeded: %s", tc.name, out)
		}
		doc := pigeonJSON(t, out)
		if doc["success"] != false || doc["reason"] != tc.reason {
			t.Fatalf("%s CLI check = %+v, want reason %s", tc.name, doc, tc.reason)
		}
		mcp := pigeonMCP(t, ws, "check", map[string]interface{}{"project_id": tc.id, "address": "delta"})
		if mcp["success"] != false || mcp["reason"] != tc.reason {
			t.Fatalf("%s MCP check = %+v, want reason %s", tc.name, mcp, tc.reason)
		}
	}
	// Human unknown output is a refusal, never the empty-inbox sentinel.
	out, errOut, code = pigeonRun(t, ws, "pigeonhole", "check", "--project", "cpj-0000000000000000", "--address", "delta")
	if code == 0 || !strings.Contains(out+errOut, "pigeonhole_not_found") || strings.Contains(out, "GTFO") {
		t.Fatalf("human unknown check: rc=%d out=%q err=%q", code, out, errOut)
	}

	// Withdraw the project; check refuses it while address preserves the
	// accepted withdrawn-status projection.
	script := `import sqlite3,sys
con=sqlite3.connect(sys.argv[1])
con.execute("UPDATE projects SET deleted_at=1796000000, deleted_by='test' WHERE id=?", (sys.argv[2],))
con.commit()
print(con.total_changes)`
	dbPath := filepath.Join(ws, "src", "db", "mpm.db")
	cmd := exec.Command("python3", "-c", script, dbPath, project)
	if out, err := cmd.CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "1" {
		t.Fatalf("withdraw: %v %s", err, out)
	}
	out, errOut, code = pigeonRun(t, ws, "pigeonhole", "check", "--project", project, "--address", "delta", "--json")
	if code == 0 {
		t.Fatalf("withdrawn CLI check succeeded: %s", out)
	}
	doc := pigeonJSON(t, out)
	if doc["success"] != false || doc["reason"] != "pigeonhole_withdrawn" {
		t.Fatalf("withdrawn CLI check = %+v", doc)
	}
	mcpWithdrawn := pigeonMCP(t, ws, "check", map[string]interface{}{"project_id": project, "address": "delta"})
	if mcpWithdrawn["success"] != false || mcpWithdrawn["reason"] != "pigeonhole_withdrawn" {
		t.Fatalf("withdrawn MCP check = %+v", mcpWithdrawn)
	}
	status, errOut, code := pigeonRun(t, ws, "pigeonhole", "address", "--project", project, "--address", "delta", "--json")
	if code != 0 {
		t.Fatalf("withdrawn address: rc=%d %s %s", code, status, errOut)
	}
	statusDoc := pigeonJSON(t, status)
	if statusDoc["success"] != true || statusDoc["project_live"] != false || statusDoc["outstanding"] != float64(1) {
		t.Fatalf("withdrawn address = %+v", statusDoc)
	}
}

// TestPigeonholeEmptySurface pins GTFO for the human inbox and typed
// empty arrays for JSON (and never GTFO there).
func TestPigeonholeEmptySurface(t *testing.T) {
	const project = "cpj-5555555555555555"
	ws := pigeonWorkspace(t, project)
	out, errOut, code := pigeonRun(t, ws, "pigeonhole", "check", "--project", project, "--address", "nobody")
	if code != 0 || strings.TrimSpace(out) != "GTFO" {
		t.Fatalf("human empty check = %q (rc=%d err=%s)", out, code, errOut)
	}
	out, _, code = pigeonRun(t, ws, "pigeonhole", "check", "--project", project, "--address", "nobody", "--json")
	if code != 0 {
		t.Fatalf("json empty check rc=%d", code)
	}
	doc := pigeonJSON(t, out)
	msgs, ok := doc["messages"].([]interface{})
	if !ok || len(msgs) != 0 {
		t.Fatalf("json empty = %+v", doc)
	}
	if strings.Contains(out, "GTFO") {
		t.Fatal("JSON output contains GTFO")
	}
}

// TestPigeonholeWakeHintBounded pins the explicit, bounded wake hint:
// both params or neither, at most three envelopes, no bodies or
// references, and no implicit read/ack.
func TestPigeonholeWakeHintBounded(t *testing.T) {
	const project = "cpj-6666666666666666"
	ws := pigeonWorkspace(t, project)
	for i := 0; i < 4; i++ {
		pigeonSend(t, ws, project, "alpha", "delta", fmt.Sprintf("Subject %d", i), "SECRET BODY", fmt.Sprintf("k%d", i))
	}
	payload := fmt.Sprintf(`{"action":"read_wake_context","params":{"pigeonhole_project_id":%q,"pigeonhole_address":"delta"}}`, project)
	out, errOut, code := pigeonRun(t, ws, "call", "mpm_context", "--payload", payload)
	if code != 0 {
		t.Fatalf("wake hint: %d %s %s", code, out, errOut)
	}
	doc := pigeonJSON(t, out)
	hint, ok := doc["pigeonholes"].(map[string]interface{})
	if !ok {
		t.Fatalf("wake payload has no pigeonholes field: %s", out)
	}
	if hint["checked"] != true {
		t.Fatalf("hint not checked: %+v", hint)
	}
	msgs := hint["messages"].([]interface{})
	if len(msgs) > 3 {
		t.Fatalf("hint carries %d messages", len(msgs))
	}
	if !strings.Contains(strings.ToLower(fmt.Sprint(hint)), "truncated:true") && hint["truncated"] != true {
		t.Fatalf("hint did not report truncation: %+v", hint)
	}
	if strings.Contains(out, "SECRET BODY") {
		t.Fatal("wake hint leaked a message body")
	}
	// No read/ack was performed by the hint.
	out, _, _ = pigeonRun(t, ws, "pigeonhole", "check", "--project", project, "--address", "delta", "--json")
	if n := len(pigeonJSON(t, out)["messages"].([]interface{})); n != 4 {
		t.Fatalf("hint mutated read/ack state: outstanding=%d", n)
	}
	// Unscoped wake still carries the field as checked:false.
	out, _, _ = pigeonRun(t, ws, "call", "mpm_context", "--payload", `{"action":"read_wake_context"}`)
	hint = pigeonJSON(t, out)["pigeonholes"].(map[string]interface{})
	if hint["checked"] != false || len(hint["messages"].([]interface{})) != 0 {
		t.Fatalf("unscoped hint = %+v", hint)
	}
	// One param only is a usage error.
	out, errOut, code = pigeonRun(t, ws, "call", "mpm_context", "--payload", fmt.Sprintf(`{"action":"read_wake_context","params":{"pigeonhole_project_id":%q}}`, project))
	if code == 0 || !strings.Contains(out+errOut, "both") {
		t.Fatalf("one-param hint was accepted: rc=%d %s %s", code, out, errOut)
	}
}

func TestPigeonholeHelpDocumentsAckProjectScope(t *testing.T) {
	ws := t.TempDir()
	out, errOut, code := pigeonRun(t, ws, "pigeonhole", "help")
	if code != 0 {
		t.Fatalf("pigeonhole help rc=%d err=%s", code, errOut)
	}
	if !strings.Contains(out, "ack      explicitly confirm receipt") ||
		!strings.Contains(out, "--id <msg-id> --address <addr> [--project <cpj-id>] [--json]") {
		t.Fatalf("ack help does not advertise optional --project scope:\n%s", out)
	}
}
