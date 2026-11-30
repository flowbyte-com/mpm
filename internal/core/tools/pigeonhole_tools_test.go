package tools

import (
	"encoding/json"
	"strings"
	"testing"

	mpminternal "github.com/flowbyte-com/mpm-core"
)

func pigeonToolsProject(t *testing.T, dm *mpminternal.DatabaseManager, id string) {
	t.Helper()
	if _, err := dm.SQLDB().Exec(`INSERT INTO projects (id) VALUES (?)`, id); err != nil {
		t.Fatalf("seed project: %v", err)
	}
}

func pigeonToolCall(t *testing.T, dm *mpminternal.DatabaseManager, action string, params map[string]interface{}) map[string]interface{} {
	t.Helper()
	raw, err := handleMpmPigeonhole(dm, mpminternal.ActiveContext{}, map[string]interface{}{
		"action": action,
		"params": params,
	})
	if err != nil {
		t.Fatalf("mpm_pigeonhole %s: %v", action, err)
	}
	response, ok := raw.(map[string]interface{})
	if !ok {
		t.Fatalf("%s returned %T, want a map", action, raw)
	}
	return response
}

// TestPigeonholeToolLifecycle pins the MCP contract and that it shares
// the service with the CLI.
func TestPigeonholeToolLifecycle(t *testing.T) {
	dm := newTestDMForTools(t)
	const project = "cpj-cccccccccccccccc"
	pigeonToolsProject(t, dm, project)

	send := pigeonToolCall(t, dm, "send", map[string]interface{}{
		"project_id": project, "sender": "alpha", "recipient": "delta",
		"subject": "Review request", "body": "please review", "idempotency_key": "req-1",
	})
	if send["success"] != true || send["duplicate"] != false {
		t.Fatalf("send = %+v", send)
	}
	id, _ := send["message_id"].(string)
	if !strings.HasPrefix(id, "msg-") {
		t.Fatalf("message_id = %q", id)
	}
	dup := pigeonToolCall(t, dm, "send", map[string]interface{}{
		"project_id": project, "sender": "alpha", "recipient": "delta",
		"subject": "Review request", "body": "please review", "idempotency_key": "req-1",
	})
	if dup["message_id"] != id || dup["duplicate"] != true {
		t.Fatalf("duplicate send = %+v", dup)
	}

	check := pigeonToolCall(t, dm, "check", map[string]interface{}{"project_id": project, "address": "delta"})
	msgs, ok := check["messages"].([]interface{})
	if !ok || len(msgs) != 1 {
		t.Fatalf("check = %+v", check)
	}
	first := msgs[0].(map[string]interface{})
	if _, hasBody := first["body"]; hasBody {
		t.Fatal("check envelope carries a body")
	}
	if first["subject"] != "Review request" {
		t.Fatalf("envelope = %+v", first)
	}

	read := pigeonToolCall(t, dm, "read", map[string]interface{}{"message_id": id, "address": "delta"})
	if read["first_read"] != true {
		t.Fatalf("read = %+v", read)
	}
	message := read["message"].(map[string]interface{})
	if message["body"] != "please review" {
		t.Fatalf("message = %+v", message)
	}
	check = pigeonToolCall(t, dm, "check", map[string]interface{}{"project_id": project, "address": "delta"})
	msgs, _ = check["messages"].([]interface{})
	if len(msgs) != 1 {
		t.Fatalf("read acknowledged implicitly: %+v", check)
	}
	ack := pigeonToolCall(t, dm, "ack", map[string]interface{}{"message_id": id, "address": "delta"})
	if ack["already_acknowledged"] != false {
		t.Fatalf("ack = %+v", ack)
	}
	check = pigeonToolCall(t, dm, "check", map[string]interface{}{"project_id": project, "address": "delta"})
	msgs, _ = check["messages"].([]interface{})
	if len(msgs) != 0 {
		t.Fatalf("acked message still listed: %+v", check)
	}

	reply := pigeonToolCall(t, dm, "reply", map[string]interface{}{
		"message_id": id, "sender": "delta", "body": "on it", "idempotency_key": "reply-1",
	})
	if reply["reply_to"] != id {
		t.Fatalf("reply = %+v", reply)
	}
	status := pigeonToolCall(t, dm, "address", map[string]interface{}{"project_id": project, "address": "delta"})
	if status["project_live"] != true || status["outstanding"] != float64(0) {
		t.Fatalf("address = %+v", status)
	}
}

// TestPigeonholeToolEmptyCheckIsTyped pins the structured empty result:
// an empty typed array, never GTFO.
func TestPigeonholeToolEmptyCheckIsTyped(t *testing.T) {
	dm := newTestDMForTools(t)
	const project = "cpj-dddddddddddddddd"
	pigeonToolsProject(t, dm, project)
	check := pigeonToolCall(t, dm, "check", map[string]interface{}{"project_id": project, "address": "nobody"})
	msgs, ok := check["messages"].([]interface{})
	if !ok || len(msgs) != 0 {
		t.Fatalf("empty check = %+v", check)
	}
	if check["next_cursor"] != "" || check["truncated"] != false {
		t.Fatalf("empty check metadata = %+v", check)
	}
	encoded, err := json.Marshal(check)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), "GTFO") {
		t.Fatal("the structured empty result contains GTFO")
	}
	if !strings.Contains(string(encoded), `"messages":[]`) {
		t.Fatalf("empty messages is not a typed empty array: %s", encoded)
	}
}

// TestPigeonholeToolRefusalsAreTyped pins the machine-readable refusal
// envelope and the absence of any assignment side effect.
func TestPigeonholeToolRefusalsAreTyped(t *testing.T) {
	dm := newTestDMForTools(t)
	const project = "cpj-eeeeeeeeeeeeeeee"
	pigeonToolsProject(t, dm, project)
	send := pigeonToolCall(t, dm, "send", map[string]interface{}{
		"project_id": project, "sender": "alpha", "recipient": "delta",
		"subject": "Subject", "body": "body", "idempotency_key": "k",
	})
	id := send["message_id"].(string)
	conflict := pigeonToolCall(t, dm, "send", map[string]interface{}{
		"project_id": project, "sender": "alpha", "recipient": "delta",
		"subject": "Subject", "body": "different", "idempotency_key": "k",
	})
	if conflict["success"] != false || conflict["reason"] != "pigeonhole_conflict" {
		t.Fatalf("conflict = %+v", conflict)
	}
	wrong := pigeonToolCall(t, dm, "read", map[string]interface{}{"message_id": id, "address": "alpha"})
	if wrong["success"] != false || wrong["reason"] != "pigeonhole_not_found" {
		t.Fatalf("wrong recipient = %+v", wrong)
	}
	var tasks, attempts, sessions int
	dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM agent_tasks`).Scan(&tasks)
	dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM agent_task_sessions`).Scan(&attempts)
	dm.SQLDB().QueryRow(`SELECT COUNT(*) FROM agent_task_events`).Scan(&sessions)
	if tasks != 0 || attempts != 0 || sessions != 0 {
		t.Fatalf("pigeonhole created assignment state: tasks=%d sessions=%d events=%d", tasks, attempts, sessions)
	}
}
