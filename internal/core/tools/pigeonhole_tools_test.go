package tools

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	mpminternal "github.com/flowbyte-com/mpm-core"
)

func pigeonToolNilPtr(v interface{}) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	return rv.Kind() == reflect.Ptr && rv.IsNil()
}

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

// TestPigeonholeToolCheckProjectValidation pins the shared MCP handler's
// project validation: a live empty project succeeds, unknown and withdrawn
// projects are typed refusals instead of empty inboxes, malformed ids stay
// invalid, and address still reports a withdrawn project rather than
// refusing it.
func TestPigeonholeToolCheckProjectValidation(t *testing.T) {
	dm := newTestDMForTools(t)
	const project = "cpj-1515151515151515"
	const empty = "cpj-1616161616161616"
	pigeonToolsProject(t, dm, project)
	pigeonToolsProject(t, dm, empty)

	emptyCheck := pigeonToolCall(t, dm, "check", map[string]interface{}{"project_id": empty, "address": "delta"})
	if emptyCheck["success"] != true || emptyCheck["count"] != float64(0) {
		t.Fatalf("live empty check = %+v", emptyCheck)
	}
	if msgs, ok := emptyCheck["messages"].([]interface{}); !ok || len(msgs) != 0 {
		t.Fatalf("live empty check messages = %+v", emptyCheck["messages"])
	}

	send := pigeonToolCall(t, dm, "send", map[string]interface{}{
		"project_id": project, "sender": "alpha", "recipient": "delta",
		"subject": "Subject", "body": "body", "idempotency_key": "check-scope-1",
	})
	if send["success"] != true {
		t.Fatalf("send = %+v", send)
	}
	nonempty := pigeonToolCall(t, dm, "check", map[string]interface{}{"project_id": project, "address": "delta"})
	if nonempty["success"] != true || nonempty["count"] != float64(1) {
		t.Fatalf("live nonempty check = %+v", nonempty)
	}

	for _, tc := range []struct {
		name   string
		id     string
		reason string
	}{
		{"unknown", "cpj-0000000000000000", "pigeonhole_not_found"},
		{"malformed", "not-a-project", "pigeonhole_invalid"},
	} {
		res := pigeonToolCall(t, dm, "check", map[string]interface{}{"project_id": tc.id, "address": "delta"})
		if res["success"] != false || res["reason"] != tc.reason {
			t.Fatalf("%s check = %+v, want reason %s", tc.name, res, tc.reason)
		}
	}

	if _, err := dm.SQLDB().Exec(
		`UPDATE projects SET deleted_at = ?, deleted_by = 'test' WHERE id = ?`,
		int64(1796000000), project); err != nil {
		t.Fatalf("withdraw project: %v", err)
	}
	withdrawn := pigeonToolCall(t, dm, "check", map[string]interface{}{"project_id": project, "address": "delta"})
	if withdrawn["success"] != false || withdrawn["reason"] != "pigeonhole_withdrawn" {
		t.Fatalf("withdrawn check = %+v", withdrawn)
	}
	status := pigeonToolCall(t, dm, "address", map[string]interface{}{"project_id": project, "address": "delta"})
	if status["success"] != true || status["project_live"] != false || status["outstanding"] != float64(1) {
		t.Fatalf("withdrawn address = %+v", status)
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

// TestPigeonholeToolHistorySurface pins the four Pigeonholes 002 actions
// on the MCP surface: the same fields the CLI emits, the sender-only show,
// acknowledged-without-read history, and traversal refusals.
func TestPigeonholeToolHistorySurface(t *testing.T) {
	dm := newTestDMForTools(t)
	const project = "cpj-ffffffffffffffff"
	pigeonToolsProject(t, dm, project)

	send := pigeonToolCall(t, dm, "send", map[string]interface{}{
		"project_id": project, "sender": "alpha", "recipient": "charlie",
		"subject": "Review request", "body": "please review", "idempotency_key": "h-req",
	})
	reqID := send["message_id"].(string)
	read := pigeonToolCall(t, dm, "read", map[string]interface{}{"message_id": reqID, "address": "charlie"})
	if read["success"] != true {
		t.Fatalf("read = %+v", read)
	}
	ack := pigeonToolCall(t, dm, "ack", map[string]interface{}{"message_id": reqID, "address": "charlie"})
	if ack["success"] != true {
		t.Fatalf("ack = %+v", ack)
	}
	reply := pigeonToolCall(t, dm, "reply", map[string]interface{}{
		"message_id": reqID, "sender": "charlie", "body": "on it", "idempotency_key": "h-reply",
	})
	replyID := reply["message_id"].(string)
	if r := pigeonToolCall(t, dm, "read", map[string]interface{}{"message_id": replyID, "address": "alpha"}); r["success"] != true {
		t.Fatalf("read reply = %+v", r)
	}
	if a := pigeonToolCall(t, dm, "ack", map[string]interface{}{"message_id": replyID, "address": "alpha"}); a["success"] != true {
		t.Fatalf("ack reply = %+v", a)
	}

	sent := pigeonToolCall(t, dm, "sent", map[string]interface{}{"project_id": project, "address": "alpha"})
	if sent["success"] != true || sent["project_live"] != true {
		t.Fatalf("sent = %+v", sent)
	}
	if sent["count"] != float64(1) || sent["truncated"] != false || sent["next_cursor"] != "" {
		t.Fatalf("sent metadata = %+v", sent)
	}
	envelopes, ok := sent["messages"].([]interface{})
	if !ok || len(envelopes) != 1 {
		t.Fatalf("sent messages = %+v", sent["messages"])
	}
	env := envelopes[0].(map[string]interface{})
	if env["id"] != reqID || env["recipient"] != "charlie" {
		t.Fatalf("sent envelope = %+v", env)
	}
	if env["read_at"] == nil || env["acknowledged_at"] == nil {
		t.Fatalf("sent status not derived from attribution: %+v", env)
	}
	if _, ok := env["body"]; ok {
		t.Fatalf("sent envelope leaked a body: %+v", env)
	}

	hist := pigeonToolCall(t, dm, "history", map[string]interface{}{"project_id": project, "address": "alpha"})
	if hist["success"] != true || hist["count"] != float64(1) {
		t.Fatalf("history = %+v", hist)
	}
	histMessages, ok := hist["messages"].([]interface{})
	if !ok || len(histMessages) != 1 {
		t.Fatalf("history messages = %+v", hist["messages"])
	}
	if histMessages[0].(map[string]interface{})["id"] != replyID {
		t.Fatalf("history id = %+v", histMessages[0])
	}

	show := pigeonToolCall(t, dm, "show", map[string]interface{}{"message_id": reqID, "address": "alpha"})
	if show["success"] != true {
		t.Fatalf("show = %+v", show)
	}
	message := show["message"].(map[string]interface{})
	if message["body"] != "please review" {
		t.Fatalf("show body = %+v", message)
	}
	recipientShow := pigeonToolCall(t, dm, "show", map[string]interface{}{"message_id": reqID, "address": "charlie"})
	if recipientShow["success"] != false || recipientShow["reason"] != "pigeonhole_not_found" {
		t.Fatalf("recipient show = %+v", recipientShow)
	}

	conv := pigeonToolCall(t, dm, "conversation", map[string]interface{}{"message_id": replyID, "address": "alpha"})
	if conv["success"] != true || conv["root_id"] != reqID || conv["focus_id"] != replyID {
		t.Fatalf("conversation = %+v", conv)
	}
	if conv["focus_on_page"] != true || conv["depth_limited"] != false {
		t.Fatalf("conversation flags = %+v", conv)
	}
	nodes, ok := conv["messages"].([]interface{})
	if !ok || len(nodes) != 2 {
		t.Fatalf("conversation nodes = %+v", conv["messages"])
	}
	// The thread is chronological, and equal-second timestamps fall back to
	// the id tie-breaker, so the reply is not promised to be nodes[1].
	byID := map[string]map[string]interface{}{}
	for _, n := range nodes {
		node := n.(map[string]interface{})
		byID[node["id"].(string)] = node
		if _, leaked := node["body"]; leaked {
			t.Fatal("conversation leaked a body")
		}
	}
	if byID[reqID]["depth"] != float64(0) || byID[replyID]["depth"] != float64(1) {
		t.Fatalf("conversation depths = %+v", nodes)
	}
	replyTo, _ := byID[replyID]["reply_to"].(*string)
	if replyTo == nil || *replyTo != reqID {
		t.Fatalf("conversation edge = %+v", byID[replyID])
	}

	// Operation-scoped cursors: a sent cursor must not be accepted by
	// history, and an invalid one is refused with the stable code.
	invalid := pigeonToolCall(t, dm, "history", map[string]interface{}{
		"project_id": project, "address": "alpha", "cursor": "not-a-cursor",
	})
	if invalid["success"] != false || invalid["reason"] != "pigeonhole_invalid" {
		t.Fatalf("invalid cursor = %+v", invalid)
	}

	unknown := pigeonToolCall(t, dm, "sent", map[string]interface{}{
		"project_id": "cpj-0000000000000000", "address": "alpha",
	})
	if unknown["success"] != false || unknown["reason"] != "pigeonhole_not_found" {
		t.Fatalf("unknown project = %+v", unknown)
	}
}

// TestPigeonholeToolSlice1CheckPeek pins the slice 1 MCP surface: newest
// ordering metadata, all four read/ack counts, explicit states/filters,
// and bounded non-consuming peek with exact project/address scope.
func TestPigeonholeToolSlice1CheckPeek(t *testing.T) {
	dm := newTestDMForTools(t)
	const project = "cpj-1313131313131313"
	const other = "cpj-1414141414141414"
	pigeonToolsProject(t, dm, project)
	pigeonToolsProject(t, dm, other)

	sendOne := func(key, sender, subject, body string, ref interface{}) string {
		params := map[string]interface{}{
			"project_id": project, "sender": sender, "recipient": "delta",
			"subject": subject, "body": body, "idempotency_key": key,
		}
		if ref != nil {
			params["reference"] = ref
		}
		res := pigeonToolCall(t, dm, "send", params)
		return res["message_id"].(string)
	}
	idUnread := sendOne("k1", "omega", "first review", "body one", "https://example.test/pr/1")
	idReadUnacked := sendOne("k2", "omega", "second read", "body two", nil)
	idUnreadAcked := sendOne("k3", "bravo", "third acked", "body three", nil)
	longBody := strings.Repeat("x", 2000)
	idLong := sendOne("k4", "omega", "fourth long", longBody, nil)

	if res := pigeonToolCall(t, dm, "read", map[string]interface{}{"message_id": idReadUnacked, "address": "delta"}); res["success"] != true {
		t.Fatalf("read = %+v", res)
	}
	if res := pigeonToolCall(t, dm, "ack", map[string]interface{}{"message_id": idUnreadAcked, "address": "delta"}); res["success"] != true {
		t.Fatalf("ack = %+v", res)
	}

	check := pigeonToolCall(t, dm, "check", map[string]interface{}{"project_id": project, "address": "delta"})
	if check["success"] != true || check["state"] != "outstanding" {
		t.Fatalf("check = %+v", check)
	}
	counts, ok := check["counts"].(map[string]interface{})
	if !ok {
		t.Fatalf("counts = %T %+v", check["counts"], check["counts"])
	}
	wantCounts := map[string]float64{
		"total": 4, "new_mail": 2, "outstanding": 3, "unread": 3,
		"unread_unacknowledged": 2, "read_unacknowledged": 1,
		"unread_acknowledged": 1, "read_acknowledged": 0,
	}
	for k, v := range wantCounts {
		if counts[k] != v {
			t.Errorf("counts[%s] = %v, want %v", k, counts[k], v)
		}
	}
	msgs := check["messages"].([]interface{})
	if len(msgs) != 3 {
		t.Fatalf("outstanding messages = %d: %+v", len(msgs), msgs)
	}
	for _, raw := range msgs {
		m := raw.(map[string]interface{})
		if _, leaked := m["body"]; leaked {
			t.Fatalf("check envelope leaked body: %+v", m)
		}
		if _, leaked := m["reference"]; leaked {
			t.Fatalf("check envelope leaked reference: %+v", m)
		}
		for _, field := range []string{"id", "sender", "subject", "created_at", "reply_to", "read_at", "read_by", "acknowledged_at", "acknowledged_by"} {
			if _, present := m[field]; !present {
				t.Errorf("check envelope missing %q: %+v", field, m)
			}
		}
		if m["id"] == idUnreadAcked {
			t.Errorf("acked message listed in outstanding: %+v", m)
		}
	}

	unread := pigeonToolCall(t, dm, "check", map[string]interface{}{
		"project_id": project, "address": "delta", "state": "unread",
	})
	if unread["success"] != true || unread["state"] != "unread" || unread["count"] != float64(3) {
		t.Fatalf("unread state = %+v", unread)
	}
	readUnacked := pigeonToolCall(t, dm, "check", map[string]interface{}{
		"project_id": project, "address": "delta", "state": "read_unacknowledged",
	})
	if readUnacked["success"] != true || readUnacked["count"] != float64(1) ||
		readUnacked["messages"].([]interface{})[0].(map[string]interface{})["id"] != idReadUnacked {
		t.Fatalf("read unacked state = %+v", readUnacked)
	}
	unreadAcked := pigeonToolCall(t, dm, "check", map[string]interface{}{
		"project_id": project, "address": "delta", "state": "unread_acknowledged",
	})
	if unreadAcked["success"] != true || unreadAcked["count"] != float64(1) ||
		unreadAcked["messages"].([]interface{})[0].(map[string]interface{})["id"] != idUnreadAcked {
		t.Fatalf("unread acked state = %+v", unreadAcked)
	}
	bySender := pigeonToolCall(t, dm, "check", map[string]interface{}{
		"project_id": project, "address": "delta", "sender": "omega", "subject": "REVIEW",
	})
	if bySender["success"] != true || bySender["count"] != float64(1) ||
		bySender["messages"].([]interface{})[0].(map[string]interface{})["id"] != idUnread {
		t.Fatalf("sender+subject filter = %+v", bySender)
	}
	byRef := pigeonToolCall(t, dm, "check", map[string]interface{}{
		"project_id": project, "address": "delta", "reference": "https://example.test/pr/1",
	})
	if byRef["success"] != true || byRef["count"] != float64(1) ||
		byRef["messages"].([]interface{})[0].(map[string]interface{})["id"] != idUnread {
		t.Fatalf("reference filter = %+v", byRef)
	}
	bySince := pigeonToolCall(t, dm, "check", map[string]interface{}{
		"project_id": project, "address": "delta", "since": 1,
	})
	if bySince["success"] != true || bySince["count"] != float64(3) {
		t.Fatalf("since filter = %+v", bySince)
	}
	badState := pigeonToolCall(t, dm, "check", map[string]interface{}{
		"project_id": project, "address": "delta", "state": "bogus",
	})
	if badState["success"] != false || badState["reason"] != "pigeonhole_invalid" {
		t.Fatalf("bad state = %+v", badState)
	}
	badSince := pigeonToolCall(t, dm, "check", map[string]interface{}{
		"project_id": project, "address": "delta", "since": -1,
	})
	if badSince["success"] != false || badSince["reason"] != "pigeonhole_invalid" {
		t.Fatalf("negative since = %+v", badSince)
	}
	badSinceType := pigeonToolCall(t, dm, "check", map[string]interface{}{
		"project_id": project, "address": "delta", "since": "yesterday",
	})
	if badSinceType["success"] != false || badSinceType["reason"] != "pigeonhole_invalid" {
		t.Fatalf("malformed since = %+v", badSinceType)
	}

	status := pigeonToolCall(t, dm, "address", map[string]interface{}{"project_id": project, "address": "delta"})
	if status["success"] != true || status["outstanding"] != float64(3) {
		t.Fatalf("address = %+v", status)
	}
	statusCounts := status["counts"].(map[string]interface{})
	if statusCounts["total"] != float64(4) || statusCounts["new_mail"] != float64(2) {
		t.Fatalf("address counts = %+v", statusCounts)
	}

	// Peek is bounded, metadata-only plus preview, and non-consuming.
	peek := pigeonToolCall(t, dm, "peek", map[string]interface{}{
		"project_id": project, "address": "delta", "message_id": idLong, "max_preview_bytes": 32,
	})
	if peek["success"] != true || peek["project_id"] != project || peek["address"] != "delta" {
		t.Fatalf("peek = %+v", peek)
	}
	if peek["body_preview"] != strings.Repeat("x", 32) ||
		peek["preview_bytes"] != float64(32) || peek["body_bytes"] != float64(2000) ||
		peek["body_truncated"] != true {
		t.Fatalf("peek bounds = %+v", peek)
	}
	msg := peek["message"].(map[string]interface{})
	if msg["id"] != idLong || msg["sender"] != "omega" || msg["recipient"] != "delta" ||
		msg["subject"] != "fourth long" || !pigeonToolNilPtr(msg["read_at"]) || !pigeonToolNilPtr(msg["acknowledged_at"]) {
		t.Fatalf("peek message metadata = %+v", msg)
	}
	if _, leaked := msg["body"]; leaked {
		t.Fatalf("peek metadata carried full body: %+v", msg)
	}
	// Scope and validation refusals.
	for _, params := range []map[string]interface{}{
		{"project_id": project, "address": "alpha", "message_id": idLong},
		{"project_id": other, "address": "delta", "message_id": idLong},
	} {
		res := pigeonToolCall(t, dm, "peek", params)
		if res["success"] != false || res["reason"] != "pigeonhole_not_found" {
			t.Errorf("out-of-scope peek %+v = %+v", params, res)
		}
	}
	badPeek := pigeonToolCall(t, dm, "peek", map[string]interface{}{
		"project_id": project, "address": "delta", "message_id": idLong, "max_preview_bytes": -1,
	})
	if badPeek["success"] != false || badPeek["reason"] != "pigeonhole_invalid" {
		t.Fatalf("negative preview bound = %+v", badPeek)
	}
	badPeekType := pigeonToolCall(t, dm, "peek", map[string]interface{}{
		"project_id": project, "address": "delta", "message_id": idLong, "max_preview_bytes": "small",
	})
	if badPeekType["success"] != false || badPeekType["reason"] != "pigeonhole_invalid" {
		t.Fatalf("malformed preview bound = %+v", badPeekType)
	}
	// Peek left the mailbox state unchanged and did not consume the long message.
	after := pigeonToolCall(t, dm, "check", map[string]interface{}{"project_id": project, "address": "delta"})
	if after["count"] != float64(3) ||
		after["counts"].(map[string]interface{})["new_mail"] != float64(2) {
		t.Fatalf("peek mutated state: %+v", after)
	}
	for _, raw := range after["messages"].([]interface{}) {
		m := raw.(map[string]interface{})
		if m["id"] == idLong && !pigeonToolNilPtr(m["read_at"]) {
			t.Fatalf("peek recorded a read: %+v", m)
		}
	}
}

// TestPigeonholeToolCheckLegacyCursorRejectedAndVersioned pins the MCP
// check surface at the cursor upgrade boundary: a legacy unversioned
// ascending cursor is an actionable pigeonhole_invalid refusal, while a
// fresh check issues a versioned check:v2 cursor (at most 128 bytes) that
// walks every message exactly once.
func TestPigeonholeToolCheckLegacyCursorRejectedAndVersioned(t *testing.T) {
	dm := newTestDMForTools(t)
	const project = "cpj-aaaaaaaaaaaaaaab"
	pigeonToolsProject(t, dm, project)
	db := dm.SQLDB()
	for i := 1; i <= 25; i++ {
		id := fmt.Sprintf("msg-%016x", i)
		if _, err := db.Exec(`INSERT INTO pigeonhole_messages
			(id, project_id, sender, recipient, subject, body, idempotency_key, created_at)
			VALUES (?, ?, 'omega', 'delta', ?, 'body', ?, ?)`,
			id, project, fmt.Sprintf("msg %d", i), id, int64(1000+i)); err != nil {
			t.Fatalf("seed %s: %v", id, err)
		}
	}

	// Exact baseline d377c34c ascending cursor for the 25-message fixture.
	legacy := "MTAxMDptc2ctMDAwMDAwMDAwMDAwMDAwYQ"
	bad := pigeonToolCall(t, dm, "check", map[string]interface{}{
		"project_id": project, "address": "delta", "limit": 10, "cursor": legacy,
	})
	if bad["success"] != false || bad["reason"] != "pigeonhole_invalid" {
		t.Fatalf("legacy cursor = %+v", bad)
	}
	msg, _ := bad["error"].(string)
	if !strings.Contains(msg, "legacy unversioned check cursor") ||
		!strings.Contains(msg, "restart from a fresh check without a cursor") {
		t.Fatalf("legacy cursor refusal lacks actionable guidance: %q", msg)
	}

	cursor := ""
	seen := map[string]bool{}
	pages := 0
	for {
		if pages > 10 {
			t.Fatal("versioned walk did not terminate")
		}
		params := map[string]interface{}{"project_id": project, "address": "delta", "limit": 10}
		if cursor != "" {
			params["cursor"] = cursor
		}
		page := pigeonToolCall(t, dm, "check", params)
		if page["success"] != true {
			t.Fatalf("check = %+v", page)
		}
		for _, raw := range page["messages"].([]interface{}) {
			id := raw.(map[string]interface{})["id"].(string)
			if seen[id] {
				t.Fatalf("duplicate %s in versioned walk", id)
			}
			seen[id] = true
		}
		pages++
		if page["truncated"] != true {
			if page["next_cursor"] != "" {
				t.Fatalf("final page carried cursor: %+v", page)
			}
			break
		}
		cursor, _ = page["next_cursor"].(string)
		if len(cursor) == 0 || len(cursor) > 128 {
			t.Fatalf("check cursor length=%d, want 1..128", len(cursor))
		}
		decoded, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || !strings.HasPrefix(string(decoded), "check:v2:") {
			t.Fatalf("check cursor %q is not versioned check:v2", cursor)
		}
	}
	if pages != 3 || len(seen) != 25 {
		t.Fatalf("versioned walk pages=%d unique=%d, want 3 and 25", pages, len(seen))
	}
}

// TestPigeonholeToolCheckResponseBoundedBelowSpillThreshold reproduces the
// overnight #338 failure: a large requested page (limit=100) serialized over
// the MCP spill threshold (20,480 bytes) and was replaced by a pointer. The
// handler must trim the page below the threshold, keep cursor continuation
// valid, and never rely on the transport spill path.
func TestPigeonholeToolCheckResponseBoundedBelowSpillThreshold(t *testing.T) {
	dm := newTestDMForTools(t)
	const project = "cpj-2020202020202020"
	pigeonToolsProject(t, dm, project)
	sender := strings.Repeat("a", 60)
	subject := strings.Repeat("s", 200)
	for i := 0; i < 70; i++ {
		pigeonToolCall(t, dm, "send", map[string]interface{}{
			"project_id": project, "sender": sender, "recipient": "omega",
			"subject": subject, "body": "body", "idempotency_key": fmt.Sprintf("bounded-%02d", i),
		})
	}
	check := pigeonToolCall(t, dm, "check", map[string]interface{}{
		"project_id": project, "address": "omega", "limit": float64(100),
	})
	raw, err := json.Marshal(check)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) >= DefaultOutputThresholdBytes() {
		t.Fatalf("check response = %d bytes, want below spill threshold %d", len(raw), DefaultOutputThresholdBytes())
	}
	if check["count"].(float64) >= 70 {
		t.Fatalf("check returned all %v messages without trimming: %d bytes", check["count"], len(raw))
	}
	if check["truncated"] != true || check["next_cursor"] == "" {
		t.Fatalf("trimmed check lost cursor continuation: %+v", check)
	}
	next := pigeonToolCall(t, dm, "check", map[string]interface{}{
		"project_id": project, "address": "omega", "limit": float64(100),
		"cursor": check["next_cursor"],
	})
	if next["count"].(float64) == 0 {
		t.Fatalf("cursor continuation returned no messages: %+v", next)
	}
	firstID := check["messages"].([]interface{})[0].(map[string]interface{})["id"]
	for _, m := range next["messages"].([]interface{}) {
		if m.(map[string]interface{})["id"] == firstID {
			t.Fatalf("cursor page repeated first-page message %v", firstID)
		}
	}
}

// TestPigeonholeToolAckScopedToProjectAndRecipient verifies the MCP ack
// action enforces project and recipient scope when project_id is supplied.
func TestPigeonholeToolAckScopedToProjectAndRecipient(t *testing.T) {
	dm := newTestDMForTools(t)
	const projectA = "cpj-2121212121212121"
	const projectB = "cpj-2222222222222222"
	pigeonToolsProject(t, dm, projectA)
	pigeonToolsProject(t, dm, projectB)

	a := pigeonToolCall(t, dm, "send", map[string]interface{}{
		"project_id": projectA, "sender": "alpha", "recipient": "omega",
		"subject": "A", "body": "body", "idempotency_key": "ack-a",
	})
	aID := a["message_id"].(string)
	b := pigeonToolCall(t, dm, "send", map[string]interface{}{
		"project_id": projectB, "sender": "alpha", "recipient": "omega",
		"subject": "B", "body": "body", "idempotency_key": "ack-b",
	})
	bID := b["message_id"].(string)

	wrongProject := pigeonToolCall(t, dm, "ack", map[string]interface{}{
		"project_id": projectA, "message_id": bID, "address": "omega",
	})
	if wrongProject["success"] != false || wrongProject["reason"] != "pigeonhole_not_found" {
		t.Fatalf("cross-project ack = %+v", wrongProject)
	}
	wrongRecipient := pigeonToolCall(t, dm, "ack", map[string]interface{}{
		"project_id": projectA, "message_id": aID, "address": "delta",
	})
	if wrongRecipient["success"] != false || wrongRecipient["reason"] != "pigeonhole_not_found" {
		t.Fatalf("wrong-recipient ack = %+v", wrongRecipient)
	}
	first := pigeonToolCall(t, dm, "ack", map[string]interface{}{
		"project_id": projectA, "message_id": aID, "address": "omega",
	})
	if first["success"] != true || first["already_acknowledged"] != false {
		t.Fatalf("scoped ack = %+v", first)
	}
	repeat := pigeonToolCall(t, dm, "ack", map[string]interface{}{
		"project_id": projectA, "message_id": aID, "address": "omega",
	})
	if repeat["success"] != true || repeat["already_acknowledged"] != true || repeat["acknowledged_at"] != first["acknowledged_at"] {
		t.Fatalf("repeat scoped ack = %+v (first %+v)", repeat, first)
	}
}

// TestPigeonholeToolAckRejectsMalformedScopeTyped pins the exact project-scope
// boundary for MCP acknowledgement: any present project_id must be a valid cpj
// id; explicit null, empty and malformed values are typed refusals and never
// acknowledge the message unscoped.
func TestPigeonholeToolAckRejectsMalformedScopeTyped(t *testing.T) {
	dm := newTestDMForTools(t)
	const project = "cpj-2323232323232323"
	pigeonToolsProject(t, dm, project)
	sent := pigeonToolCall(t, dm, "send", map[string]interface{}{
		"project_id": project, "sender": "alpha", "recipient": "omega",
		"subject": "scope", "body": "body", "idempotency_key": "ack-scope-bad",
	})
	id := sent["message_id"].(string)
	for _, raw := range []interface{}{nil, "", "not-a-project", float64(42)} {
		res := pigeonToolCall(t, dm, "ack", map[string]interface{}{
			"project_id": raw, "message_id": id, "address": "omega",
		})
		if res["success"] != false || res["reason"] != "pigeonhole_invalid" {
			t.Fatalf("ack with project_id=%#v = %+v, want typed pigeonhole_invalid", raw, res)
		}
	}
	valid := pigeonToolCall(t, dm, "ack", map[string]interface{}{
		"project_id": project, "message_id": id, "address": "omega",
	})
	if valid["success"] != true || valid["already_acknowledged"] != false {
		t.Fatalf("malformed refusals changed acknowledgement state: %+v", valid)
	}
}
