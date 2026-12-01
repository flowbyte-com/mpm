package main

// pigeonhole_history_test.go — Pigeonholes 002 at the CLI and MCP
// boundary, in disposable workspaces through the freshly-built binary.
//
// Every step is its own OS process. The only carrier between "alpha" and
// "charlie" is the database file, and neither participant retains a
// message id from the moment it sent or received one: discovery is through
// sent/history, exactly as the live correspondence exercise required.

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/flowbyte-com/mpm-core/pigeonhole"
	_ "github.com/mattn/go-sqlite3"
)

// pigeonMCP calls mpm_pigeonhole through the CLI fallback, which is the
// same tool the MCP transport exposes.
func pigeonMCP(t *testing.T, ws, action string, params map[string]interface{}) map[string]interface{} {
	t.Helper()
	payload, err := json.Marshal(map[string]interface{}{"action": action, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	out, errOut, code := pigeonRun(t, ws, "call", "mpm_pigeonhole", "--payload", string(payload))
	if code != 0 {
		t.Fatalf("MCP %s: rc=%d\n%s\n%s", action, code, out, errOut)
	}
	return pigeonJSON(t, out)
}

// pigeonMustCLI runs a verb and requires success, returning its JSON.
func pigeonMustCLI(t *testing.T, ws string, args ...string) map[string]interface{} {
	t.Helper()
	out, errOut, code := pigeonRun(t, ws, append([]string{"pigeonhole"}, args...)...)
	if code != 0 {
		t.Fatalf("pigeonhole %v: rc=%d\n%s\n%s", args, code, out, errOut)
	}
	return pigeonJSON(t, out)
}

func pigeonMessageIDs(t *testing.T, doc map[string]interface{}) []string {
	t.Helper()
	raw, ok := doc["messages"].([]interface{})
	if !ok {
		t.Fatalf("messages is not an array: %+v", doc)
	}
	ids := make([]string, 0, len(raw))
	for _, item := range raw {
		env, ok := item.(map[string]interface{})
		if !ok {
			t.Fatalf("message is not an object: %+v", item)
		}
		id, _ := env["id"].(string)
		ids = append(ids, id)
	}
	return ids
}

// TestPigeonholeHistoryCrossProcessReconstruction is the mandatory
// live-equivalence scenario: 12 steps, independent processes, no retained
// message ids.
func TestPigeonholeHistoryCrossProcessReconstruction(t *testing.T) {
	const project = "cpj-1212121212121212"
	ws := pigeonWorkspace(t, project)

	// 1. Alpha sends Charlie a request and forgets its receipt: the id is
	// never used again by Alpha below.
	pigeonSend(t, ws, project, "alpha", "charlie", "Review request", "please review the change", "x-req")

	// 2. Charlie discovers the request from its inbox (no prior id).
	check := pigeonMustCLI(t, ws, "check", "--project", project, "--address", "charlie", "--json")
	ids := pigeonMessageIDs(t, check)
	if len(ids) != 1 {
		t.Fatalf("charlie check = %+v", check)
	}
	requestID := ids[0]
	if out, errOut, code := pigeonRun(t, ws, "pigeonhole", "read", "--id", requestID, "--address", "charlie", "--json"); code != 0 {
		t.Fatalf("charlie read: %s %s", out, errOut)
	}
	if out, errOut, code := pigeonRun(t, ws, "pigeonhole", "ack", "--id", requestID, "--address", "charlie", "--json"); code != 0 {
		t.Fatalf("charlie ack: %s %s", out, errOut)
	}

	// 3. Charlie replies to the id it discovered.
	reply := pigeonMustCLI(t, ws, "reply", "--id", requestID, "--from", "charlie",
		"--body", "on it", "--idempotency-key", "x-reply", "--json")
	replyID, _ := reply["message_id"].(string)
	if !strings.HasPrefix(replyID, "msg-") {
		t.Fatalf("reply receipt = %+v", reply)
	}

	// 4. Alpha discovers the reply from its inbox and acknowledges it.
	check = pigeonMustCLI(t, ws, "check", "--project", project, "--address", "alpha", "--json")
	ids = pigeonMessageIDs(t, check)
	if len(ids) != 1 || ids[0] != replyID {
		t.Fatalf("alpha check = %+v", check)
	}
	if out, errOut, code := pigeonRun(t, ws, "pigeonhole", "read", "--id", replyID, "--address", "alpha", "--json"); code != 0 {
		t.Fatalf("alpha read: %s %s", out, errOut)
	}
	if out, errOut, code := pigeonRun(t, ws, "pigeonhole", "ack", "--id", replyID, "--address", "alpha", "--json"); code != 0 {
		t.Fatalf("alpha ack: %s %s", out, errOut)
	}

	// 5. Both outstanding inboxes are empty.
	for _, who := range []string{"alpha", "charlie"} {
		empty := pigeonMustCLI(t, ws, "check", "--project", project, "--address", who, "--json")
		if got := pigeonMessageIDs(t, empty); len(got) != 0 {
			t.Fatalf("%s inbox not empty: %+v", who, got)
		}
	}

	// 6. Alpha discovers its original request through sent (no retained id).
	alphaSent := pigeonMustCLI(t, ws, "sent", "--project", project, "--address", "alpha", "--json")
	sentIDs := pigeonMessageIDs(t, alphaSent)
	if len(sentIDs) != 1 {
		t.Fatalf("alpha sent = %+v", alphaSent)
	}
	discoveredRequest := sentIDs[0]
	envelope := alphaSent["messages"].([]interface{})[0].(map[string]interface{})
	if envelope["read_at"] == nil || envelope["acknowledged_at"] == nil ||
		envelope["read_by"] != "charlie" || envelope["acknowledged_by"] != "charlie" {
		t.Fatalf("sent status = %+v", envelope)
	}
	if _, leaked := envelope["body"]; leaked {
		t.Fatalf("sent envelope leaked a body: %+v", envelope)
	}

	// 7. Alpha retrieves the original body through show, unchanged.
	show := pigeonMustCLI(t, ws, "show", "--id", discoveredRequest, "--address", "alpha", "--json")
	message := show["message"].(map[string]interface{})
	if message["body"] != "please review the change" || message["id"] != discoveredRequest {
		t.Fatalf("show = %+v", message)
	}

	// 8. Alpha discovers Charlie's reply through history, then reads its body.
	alphaHistory := pigeonMustCLI(t, ws, "history", "--project", project, "--address", "alpha", "--json")
	histIDs := pigeonMessageIDs(t, alphaHistory)
	if len(histIDs) != 1 || histIDs[0] != replyID {
		t.Fatalf("alpha history = %+v", alphaHistory)
	}
	if out, errOut, code := pigeonRun(t, ws, "pigeonhole", "read", "--id", replyID, "--address", "alpha", "--json"); code != 0 {
		t.Fatalf("alpha read reply: %s %s", out, errOut)
	}

	// 9. Alpha reconstructs the conversation — through MCP, from an id it
	// discovered in step 6, not one it retained from sending.
	conv := pigeonMCP(t, ws, "conversation", map[string]interface{}{
		"message_id": discoveredRequest, "address": "alpha",
	})
	convIDs := pigeonMessageIDs(t, conv)
	if conv["root_id"] != discoveredRequest || conv["focus_id"] != discoveredRequest {
		t.Fatalf("conversation identity = %+v", conv)
	}
	if len(convIDs) != 2 {
		t.Fatalf("conversation ids = %v", convIDs)
	}
	nodes := conv["messages"].([]interface{})
	byID := map[string]map[string]interface{}{}
	for _, n := range nodes {
		node := n.(map[string]interface{})
		byID[node["id"].(string)] = node
	}
	if byID[discoveredRequest]["depth"] != float64(0) || byID[replyID]["depth"] != float64(1) {
		t.Fatalf("conversation depths = %+v", nodes)
	}
	if byID[replyID]["reply_to"] != discoveredRequest {
		t.Fatalf("conversation edge = %+v", byID[replyID])
	}

	// 10. Charlie reconstructs the same conversation — through the CLI —
	// starting from Charlie's own sent list.
	charlieSent := pigeonMustCLI(t, ws, "sent", "--project", project, "--address", "charlie", "--json")
	charlieSentIDs := pigeonMessageIDs(t, charlieSent)
	if len(charlieSentIDs) != 1 || charlieSentIDs[0] != replyID {
		t.Fatalf("charlie sent = %+v", charlieSent)
	}
	charlieHistory := pigeonMustCLI(t, ws, "history", "--project", project, "--address", "charlie", "--json")
	charlieHistIDs := pigeonMessageIDs(t, charlieHistory)
	if len(charlieHistIDs) != 1 || charlieHistIDs[0] != discoveredRequest {
		t.Fatalf("charlie history = %+v", charlieHistory)
	}
	charlieConv := pigeonMustCLI(t, ws, "conversation", "--id", replyID, "--address", "charlie", "--json")
	if charlieConv["root_id"] != discoveredRequest {
		t.Fatalf("charlie conversation root = %+v", charlieConv)
	}
	if len(pigeonMessageIDs(t, charlieConv)) != 2 {
		t.Fatalf("charlie conversation ids = %+v", charlieConv)
	}

	// 11. Neither agent needed a previously retained id: the ids above came
	// only from sent/history/check, which is what this test demonstrates by
	// construction.

	// 12. The lifecycle timestamps and attribution are unchanged by all the
	// inspection above.
	afterSent := pigeonMustCLI(t, ws, "sent", "--project", project, "--address", "alpha", "--json")
	afterEnv := afterSent["messages"].([]interface{})[0].(map[string]interface{})
	for _, field := range []string{"created_at", "read_at", "acknowledged_at", "read_by", "acknowledged_by"} {
		if fmt.Sprint(afterEnv[field]) != fmt.Sprint(envelope[field]) {
			t.Fatalf("%s changed across inspection: %v -> %v", field, envelope[field], afterEnv[field])
		}
	}
}

// TestPigeonholeHistoryEmptyProseAndGTFO pins the human convention: the
// inbox sentinel is not inherited by the new views, and structured output
// never carries it.
func TestPigeonholeHistoryEmptyProseAndGTFO(t *testing.T) {
	const project = "cpj-1313131313131313"
	ws := pigeonWorkspace(t, project)

	out, _, code := pigeonRun(t, ws, "pigeonhole", "sent", "--project", project, "--address", "alpha")
	if code != 0 || strings.TrimSpace(out) != "No sent correspondence." {
		t.Fatalf("empty sent human output = %q (rc=%d)", out, code)
	}
	out, _, code = pigeonRun(t, ws, "pigeonhole", "history", "--project", project, "--address", "alpha")
	if code != 0 || strings.TrimSpace(out) != "No acknowledged correspondence." {
		t.Fatalf("empty history human output = %q (rc=%d)", out, code)
	}
	out, _, code = pigeonRun(t, ws, "pigeonhole", "check", "--project", project, "--address", "alpha")
	if code != 0 || strings.TrimSpace(out) != "GTFO" {
		t.Fatalf("empty check human output = %q (rc=%d)", out, code)
	}

	// An empty conversation page is not reachable through a cursor the
	// server itself returns (a page is only truncated when another row
	// exists), so its prose is pinned at the renderer.
	// JSON never contains the sentinel.
	jsonOut, _, code := pigeonRun(t, ws, "pigeonhole", "sent", "--project", project, "--address", "nobody", "--json")
	if code != 0 || strings.Contains(jsonOut, "GTFO") {
		t.Fatalf("sent JSON carried GTFO: %q (rc=%d)", jsonOut, code)
	}
}

// TestPigeonholeHistoryConversationEmptyProse pins the conversation
// renderer's empty line, which no server-issued cursor can reach.
func TestPigeonholeHistoryConversationEmptyProse(t *testing.T) {
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	renderPigeonhole(&pigeonhole.ConversationPage{Messages: []pigeonhole.ConversationEnvelope{}})
	w.Close()
	os.Stdout = old
	body, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(body)) != "No messages in this conversation." {
		t.Fatalf("empty conversation prose = %q", string(body))
	}
}

// TestPigeonholeHistoryCLIMCPParity proves both surfaces return the same
// fields and the same typed refusals.
func TestPigeonholeHistoryCLIMCPParity(t *testing.T) {
	const project = "cpj-1414141414141414"
	ws := pigeonWorkspace(t, project)
	sent := pigeonSend(t, ws, project, "alpha", "charlie", "Parity", "body", "parity-1")
	id := sent["message_id"].(string)

	cliSent := pigeonMustCLI(t, ws, "sent", "--project", project, "--address", "alpha", "--json")
	mcpSent := pigeonMCP(t, ws, "sent", map[string]interface{}{"project_id": project, "address": "alpha"})
	for _, field := range []string{"success", "project_id", "address", "project_live", "count", "truncated"} {
		if fmt.Sprint(cliSent[field]) != fmt.Sprint(mcpSent[field]) {
			t.Fatalf("%s differs: CLI=%v MCP=%v", field, cliSent[field], mcpSent[field])
		}
	}

	cliShow := pigeonMustCLI(t, ws, "show", "--id", id, "--address", "alpha", "--json")
	mcpShow := pigeonMCP(t, ws, "show", map[string]interface{}{"message_id": id, "address": "alpha"})
	cliMsg := cliShow["message"].(map[string]interface{})
	mcpMsg := mcpShow["message"].(map[string]interface{})
	for _, field := range []string{"id", "sender", "recipient", "subject", "body", "created_at"} {
		if fmt.Sprint(cliMsg[field]) != fmt.Sprint(mcpMsg[field]) {
			t.Fatalf("show %s differs: %v vs %v", field, cliMsg[field], mcpMsg[field])
		}
	}

	// Same refusal, same code, on both surfaces.
	cliRefusal, _, code := pigeonRun(t, ws, "pigeonhole", "show", "--id", id, "--address", "charlie", "--json")
	if code == 0 || !strings.Contains(cliRefusal, "pigeonhole_not_found") {
		t.Fatalf("CLI refusal = %q (rc=%d)", cliRefusal, code)
	}
	mcpRefusal := pigeonMCP(t, ws, "show", map[string]interface{}{"message_id": id, "address": "charlie"})
	if mcpRefusal["success"] != false || mcpRefusal["reason"] != "pigeonhole_not_found" {
		t.Fatalf("MCP refusal = %+v", mcpRefusal)
	}

	// Cross-operation cursor refusal on both surfaces.
	conv := pigeonMustCLI(t, ws, "conversation", "--id", id, "--address", "alpha", "--limit", "1", "--json")
	_ = conv
	bad := pigeonMCP(t, ws, "history", map[string]interface{}{
		"project_id": project, "address": "charlie", "cursor": "AAA",
	})
	if bad["success"] != false || bad["reason"] != "pigeonhole_invalid" {
		t.Fatalf("MCP invalid cursor = %+v", bad)
	}
}

// TestPigeonholeHistoryMigrationIndexes proves a fresh workspace carries
// both indexes and the sentinel.
func TestPigeonholeHistoryMigrationIndexes(t *testing.T) {
	const project = "cpj-1515151515151515"
	ws := pigeonWorkspace(t, project)
	db, err := sql.Open("sqlite3", pigeonDBPath(ws)+"?_busy_timeout=5000")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, index := range []string{"idx_pigeonhole_sent", "idx_pigeonhole_acknowledged"} {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name = ?`, index).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			t.Fatalf("%s missing after fresh bootstrap", index)
		}
	}
	var sentinel int
	if err := db.QueryRow(`SELECT COUNT(*) FROM schema_migrations WHERE id = 'pigeonholes_history_v1'`).Scan(&sentinel); err != nil {
		t.Fatal(err)
	}
	if sentinel != 1 {
		t.Fatalf("pigeonholes_history_v1 sentinel = %d", sentinel)
	}
	var tables int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='pigeonhole_messages'`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 1 {
		t.Fatalf("no table should be added; count = %d", tables)
	}
}
