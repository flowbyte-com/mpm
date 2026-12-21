package tools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	mpminternal "github.com/flowbyte-com/mpm-core"
)

func continuityToolRaw(t *testing.T, dm mpminternal.CoreDB, action string, params map[string]interface{}) (interface{}, error) {
	t.Helper()
	return handleMpmContinuity(dm, mpminternal.ActiveContext{
		MPMSessionID: "mpm-continuity-test", FrameworkName: "opencode", Model: "test-model",
	}, map[string]interface{}{"action": action, "params": params})
}

func continuityToolCall(t *testing.T, dm mpminternal.CoreDB, action string, params map[string]interface{}) map[string]interface{} {
	t.Helper()
	raw, err := continuityToolRaw(t, dm, action, params)
	if err != nil {
		t.Fatalf("mpm_continuity %s: %v", action, err)
	}
	out, ok := raw.(map[string]interface{})
	if !ok {
		t.Fatalf("mpm_continuity %s returned %T", action, raw)
	}
	return out
}

func continuityFixedParams(extra map[string]interface{}) map[string]interface{} {
	out := map[string]interface{}{
		"project_id": mpminternal.OmegaWorkingContextProjectID,
		"agent_id":   mpminternal.OmegaWorkingContextAgentID,
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

func continuitySeedFixedProject(t *testing.T, dm *mpminternal.DatabaseManager) {
	t.Helper()
	pigeonToolsProject(t, dm, mpminternal.OmegaWorkingContextProjectID)
	now := time.Now().Unix()
	for _, target := range []string{"alpha", "charlie"} {
		if _, err := dm.SQLDB().Exec(
			`INSERT OR IGNORE INTO agent_orientations
			 (agent_id, project_id, address, is_current, created_at, updated_at, created_by)
			 VALUES (?, ?, ?, 1, ?, ?, 'operator')`,
			target, mpminternal.OmegaWorkingContextProjectID, target, now, now,
		); err != nil {
			t.Fatalf("seed orientation %s: %v", target, err)
		}
	}
}

func continuityPendingEntry(t *testing.T, dm mpminternal.CoreDB, key string) map[string]interface{} {
	t.Helper()
	read := continuityToolCall(t, dm, "read", continuityFixedParams(nil))
	if read["success"] != true || read["has_checkpoint"] != true {
		t.Fatalf("read for recovery = %+v", read)
	}
	cp, ok := read["checkpoint"].(map[string]interface{})
	if !ok {
		t.Fatalf("checkpoint = %#v", read["checkpoint"])
	}
	entries, ok := cp["active_commissions"].([]interface{})
	if !ok {
		t.Fatalf("active_commissions = %#v", cp["active_commissions"])
	}
	for _, raw := range entries {
		entry, ok := raw.(map[string]interface{})
		if !ok {
			t.Fatalf("commission entry = %#v", raw)
		}
		if entry["idempotency_key"] == key {
			return entry
		}
	}
	t.Fatalf("pending commission %q not found in %+v", key, entries)
	return nil
}

func continuityReplaceContent(t *testing.T, dm mpminternal.CoreDB, expected int64, key string, commissions []map[string]interface{}, next []string) map[string]interface{} {
	t.Helper()
	params := continuityFixedParams(map[string]interface{}{
		"expected_revision":    expected,
		"idempotency_key":      key,
		"objective":            "recover interrupted Omega operations",
		"verified_baseline":    []interface{}{"fixed baseline"},
		"active_commissions":   commissions,
		"next_actions":         next,
		"authority_references": []interface{}{"mpm://decision/0123456789abcdef"},
		"blockers":             []interface{}{},
		"evidence_references":  []interface{}{"https://github.com/flowbyte-com/mpm/issues/336"},
		"hypotheses":           []interface{}{},
	})
	out := continuityToolCall(t, dm, "replace", params)
	if out["success"] != true {
		t.Fatalf("replace expected=%d key=%s = %+v", expected, key, out)
	}
	return out
}

func TestContinuityToolRegisteredAndFixedScope(t *testing.T) {
	tool, ok := ByName("mpm_continuity")
	if !ok {
		t.Fatal("mpm_continuity is not registered")
	}
	var schema struct {
		Properties map[string]struct {
			Enum []string `json:"enum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(tool.Schema, &schema); err != nil {
		t.Fatalf("schema: %v", err)
	}
	actions := schema.Properties["action"].Enum
	if len(actions) != 2 || actions[0] != "read" || actions[1] != "replace" {
		t.Fatalf("action enum = %v", actions)
	}

	dm := newTestDMForTools(t)
	continuitySeedFixedProject(t, dm)

	read := continuityToolCall(t, dm, "read", continuityFixedParams(nil))
	if read["success"] != true || read["exists"] != false || read["has_checkpoint"] != false || read["checkpoint"] != nil {
		t.Fatalf("empty read = %+v", read)
	}

	// Identity is fixed; caller overrides and unknown fields are refused at
	// the backend tool boundary as well as the gateway boundary.
	if _, err := continuityToolRaw(t, dm, "read", map[string]interface{}{
		"project_id": "cpj-0000000000000000", "agent_id": "omega",
	}); err == nil {
		t.Fatal("cross-project read accepted")
	}
	if _, err := continuityToolRaw(t, dm, "read", map[string]interface{}{
		"project_id": mpminternal.OmegaWorkingContextProjectID, "agent_id": "alpha",
	}); err == nil {
		t.Fatal("non-Omega read accepted")
	}
	if _, err := continuityToolRaw(t, dm, "read", map[string]interface{}{
		"project_id": mpminternal.OmegaWorkingContextProjectID, "agent_id": "omega", "thread_id": "ct-other",
	}); err == nil {
		t.Fatal("thread override accepted")
	}

	valid := map[string]interface{}{
		"expected_revision": 0,
		"idempotency_key":   "wc-tool-1",
		"objective":         "tool roundtrip",
		"verified_baseline": []interface{}{"baseline verified"},
		"active_commissions": []map[string]interface{}{{
			"status": "pending_send", "idempotency_key": "commission-key", "target": "alpha",
			"subject": "GO", "body": "implement #336", "reference": "https://github.com/flowbyte-com/mpm/issues/336",
		}},
		"next_actions":         []interface{}{"send commission"},
		"authority_references": []interface{}{"mpm://decision/0123456789abcdef"},
		"blockers":             []interface{}{"none"},
		"evidence_references":  []interface{}{"https://github.com/flowbyte-com/mpm/issues/336"},
		"hypotheses":           []interface{}{"independent review will pass"},
	}
	first := continuityToolCall(t, dm, "replace", continuityFixedParams(valid))
	if first["success"] != true || first["duplicate"] != false || first["revision"] != int64(1) {
		t.Fatalf("first replace = %+v", first)
	}
	read = continuityToolCall(t, dm, "read", continuityFixedParams(nil))
	if read["success"] != true || read["has_checkpoint"] != true || read["revision"] != int64(1) {
		t.Fatalf("read after replace = %+v", read)
	}
	cp := read["checkpoint"].(map[string]interface{})
	if cp["objective"] != "tool roundtrip" {
		t.Fatalf("checkpoint objective = %v", cp["objective"])
	}
	writer, _ := cp["writer"].(map[string]interface{})
	if writer["actor_kind"] != "agent" || writer["mpm_session_id"] != "mpm-continuity-test" || writer["framework_name"] != "opencode" || writer["model_name"] != "test-model" {
		t.Fatalf("writer = %+v", writer)
	}

	// Identical retry returns the same receipt; stale/conflicting are typed
	// success:false envelopes with current metadata.
	retry := continuityToolCall(t, dm, "replace", continuityFixedParams(valid))
	if retry["success"] != true || retry["duplicate"] != true || retry["checkpoint_id"] != first["checkpoint_id"] {
		t.Fatalf("retry = %+v", retry)
	}
	staleParams := map[string]interface{}{}
	for k, v := range valid {
		staleParams[k] = v
	}
	staleParams["idempotency_key"] = "wc-tool-2"
	stale := continuityToolCall(t, dm, "replace", continuityFixedParams(staleParams))
	if stale["success"] != false || stale["reason"] != "revision_conflict" || stale["current_revision"] != int64(1) {
		t.Fatalf("stale = %+v", stale)
	}
	conflict := map[string]interface{}{}
	for k, v := range valid {
		conflict[k] = v
	}
	conflict["objective"] = "different objective"
	keyConflict := continuityToolCall(t, dm, "replace", continuityFixedParams(conflict))
	if keyConflict["success"] != false || keyConflict["reason"] != "idempotency_conflict" || keyConflict["current_revision"] != int64(1) {
		t.Fatalf("key conflict = %+v", keyConflict)
	}

	// Wrong types and invalid shapes are refused rather than coerced.
	if _, err := continuityToolRaw(t, dm, "replace", continuityFixedParams(map[string]interface{}{
		"expected_revision": "0", "idempotency_key": "k", "objective": "o",
	})); err == nil {
		t.Fatal("string expected_revision accepted")
	}
	if _, err := continuityToolRaw(t, dm, "replace", continuityFixedParams(map[string]interface{}{
		"expected_revision": 0.5, "idempotency_key": "k", "objective": "o",
	})); err == nil {
		t.Fatal("fractional expected_revision accepted")
	}
	badCommission := map[string]interface{}{
		"expected_revision": 1, "idempotency_key": "bad-commission", "objective": "o",
		"active_commissions": []map[string]interface{}{{"status": "pending_send", "target": "alpha"}},
	}
	if out := continuityToolCall(t, dm, "replace", continuityFixedParams(badCommission)); out["success"] != false || out["reason"] != "invalid_input" {
		t.Fatalf("pending without key = %+v", out)
	}
	oversize := map[string]interface{}{
		"expected_revision": 1, "idempotency_key": "oversize", "objective": "o",
	}
	overItems := make([]interface{}, 12)
	for i := range overItems {
		overItems[i] = strings.Repeat("x", 400)
	}
	oversize["verified_baseline"] = overItems
	if out := continuityToolCall(t, dm, "replace", continuityFixedParams(oversize)); out["success"] != false || out["reason"] != "oversize" {
		t.Fatalf("oversize = %+v", out)
	}
}

func TestContinuityPendingEnvelopeRejectsUnreplayableReferencesAndTargets(t *testing.T) {
	dm := newTestDMForTools(t)
	continuitySeedFixedProject(t, dm)

	invalid := []struct {
		name       string
		commission map[string]interface{}
	}{
		{"pending_send decision reference", map[string]interface{}{
			"status": "pending_send", "idempotency_key": "bad-send-decision", "target": "alpha",
			"subject": "s", "reference": "mpm://decision/abc123",
		}},
		{"pending_send evidence reference", map[string]interface{}{
			"status": "pending_send", "idempotency_key": "bad-send-evidence", "target": "alpha",
			"subject": "s", "reference": "mpm://evidence/abc123",
		}},
		{"pending_reply decision reference", map[string]interface{}{
			"status": "pending_reply", "idempotency_key": "bad-reply-decision",
			"reply_to": "msg-0123456789abcdef", "reference": "mpm://decision/abc123",
		}},
		{"pending_reply evidence reference", map[string]interface{}{
			"status": "pending_reply", "idempotency_key": "bad-reply-evidence",
			"reply_to": "msg-0123456789abcdef", "reference": "mpm://evidence/abc123",
		}},
		{"pending_activation bad target grammar", map[string]interface{}{
			"status": "pending_activation", "idempotency_key": "bad-act-target",
			"target": "bad target", "message_id": "msg-0123456789abcdef", "reason": "r",
		}},
		{"pending_activation reserved omega", map[string]interface{}{
			"status": "pending_activation", "idempotency_key": "bad-act-omega",
			"target": "omega", "message_id": "msg-0123456789abcdef", "reason": "r",
		}},
		{"pending_activation reserved Omega", map[string]interface{}{
			"status": "pending_activation", "idempotency_key": "bad-act-Omega",
			"target": "Omega", "message_id": "msg-0123456789abcdef", "reason": "r",
		}},
	}
	for i, tc := range invalid {
		params := continuityFixedParams(map[string]interface{}{
			"expected_revision":  0,
			"idempotency_key":    "wc-reject-" + strconv.Itoa(i),
			"objective":          "reject unreplayable pending envelope",
			"active_commissions": []map[string]interface{}{tc.commission},
		})
		out := continuityToolCall(t, dm, "replace", params)
		if out["success"] != false || out["reason"] != "invalid_input" {
			t.Errorf("%s: outcome = %+v, want invalid_input", tc.name, out)
		}
	}
	if out := continuityToolCall(t, dm, "read", continuityFixedParams(nil)); out["has_checkpoint"] != false {
		t.Fatalf("rejected pending envelopes created a checkpoint: %+v", out)
	}

	// Valid correspondence-replayable typed references and context-only
	// authority/evidence references remain accepted.
	valid := map[string]interface{}{
		"expected_revision":    0,
		"idempotency_key":      "wc-valid-typed",
		"objective":            "valid typed references",
		"authority_references": []interface{}{"mpm://decision/0123456789abcdef", "mpm://evidence/0123456789abcdef"},
		"evidence_references":  []interface{}{"mpm://evidence/0123456789abcdef", "mpm://decision/0123456789abcdef"},
		"active_commissions": []map[string]interface{}{{
			"status": "pending_send", "idempotency_key": "valid-send-typed", "target": "alpha",
			"subject": "s", "reference": "mpm://memory/0123456789abcdef",
		}},
	}
	out := continuityToolCall(t, dm, "replace", continuityFixedParams(valid))
	if out["success"] != true {
		t.Fatalf("valid typed pending/context references refused: %+v", out)
	}
	entry := continuityPendingEntry(t, dm, "valid-send-typed")
	sent := pigeonToolCall(t, dm, "send", map[string]interface{}{
		"project_id": mpminternal.OmegaWorkingContextProjectID, "sender": "omega",
		"recipient": entry["target"], "subject": entry["subject"], "reference": entry["reference"],
		"idempotency_key": entry["idempotency_key"],
	})
	if sent["success"] != true || sent["duplicate"] != false {
		t.Fatalf("exact typed envelope replay = %+v", sent)
	}
}

func TestContinuityRecoveryOutgoingCommissionAndActivation(t *testing.T) {
	t.Run("commission_before_and_after_crash", func(t *testing.T) {
		dm := newTestDMForTools(t)
		continuitySeedFixedProject(t, dm)

		// Durable pre-action intent before any side effect.
		intent := map[string]interface{}{
			"status": "pending_send", "idempotency_key": "omega-commission-1",
			"target": "alpha", "subject": "GO 336", "body": "implement #336",
			"reference": "https://github.com/flowbyte-com/mpm/issues/336",
		}
		continuityReplaceContent(t, dm, 0, "wc-intent-1", []map[string]interface{}{intent}, []string{"send commission"})

		// Crash BEFORE send: no message exists yet. Startup recovery reads the
		// intent and sends using the stored exact envelope/key.
		entry := continuityPendingEntry(t, dm, "omega-commission-1")
		if entry["status"] != "pending_send" || entry["target"] != "alpha" {
			t.Fatalf("pending send intent = %+v", entry)
		}
		if n := continuityMessageCount(t, dm, "omega-commission-1"); n != 0 {
			t.Fatalf("message existed before recovery send: %d", n)
		}
		sentParams := map[string]interface{}{
			"project_id": mpminternal.OmegaWorkingContextProjectID, "sender": "omega",
			"recipient": entry["target"], "subject": entry["subject"], "body": entry["body"],
			"reference": entry["reference"], "idempotency_key": entry["idempotency_key"],
		}
		sent1 := pigeonToolCall(t, dm, "send", sentParams)
		if sent1["success"] != true || sent1["duplicate"] != false {
			t.Fatalf("recovery send = %+v", sent1)
		}
		msg1, _ := sent1["message_id"].(string)
		if !strings.HasPrefix(msg1, "msg-") || continuityMessageCount(t, dm, "omega-commission-1") != 1 {
			t.Fatalf("recovery send receipt=%+v count=%d", sent1, continuityMessageCount(t, dm, "omega-commission-1"))
		}
		sentEntry := map[string]interface{}{
			"status": "sent", "message_id": msg1, "idempotency_key": "omega-commission-1", "target": "alpha",
		}
		continuityReplaceContent(t, dm, 1, "wc-sent-1", []map[string]interface{}{sentEntry}, []string{})

		// Second intent: the send commits but its response is lost. Startup
		// recovery replays the exact stored envelope/key and gets the same
		// durable message id with duplicate:true and no second row.
		intent2 := map[string]interface{}{
			"status": "pending_send", "idempotency_key": "omega-commission-2",
			"target": "alpha", "subject": "GO 336 follow-up", "body": "lower priority",
		}
		continuityReplaceContent(t, dm, 2, "wc-intent-2", []map[string]interface{}{intent2}, []string{"send follow-up"})
		entry2 := continuityPendingEntry(t, dm, "omega-commission-2")
		send2Params := map[string]interface{}{
			"project_id": mpminternal.OmegaWorkingContextProjectID, "sender": "omega",
			"recipient": entry2["target"], "subject": entry2["subject"], "body": entry2["body"],
			"idempotency_key": entry2["idempotency_key"],
		}
		original := pigeonToolCall(t, dm, "send", send2Params)
		if original["success"] != true || original["duplicate"] != false {
			t.Fatalf("original send = %+v", original)
		}
		msg2, _ := original["message_id"].(string)
		recovered := pigeonToolCall(t, dm, "send", send2Params)
		if recovered["success"] != true || recovered["duplicate"] != true || recovered["message_id"] != msg2 {
			t.Fatalf("lost-response retry = %+v", recovered)
		}
		if n := continuityMessageCount(t, dm, "omega-commission-2"); n != 1 {
			t.Fatalf("lost-response retry duplicated message: %d", n)
		}
		// Conflicting reuse of the recovered key with a changed body is
		// refused, never a second operation.
		conflict := map[string]interface{}{}
		for k, v := range send2Params {
			conflict[k] = v
		}
		conflict["body"] = "changed body"
		if out := pigeonToolCall(t, dm, "send", conflict); out["success"] != false || out["reason"] != "pigeonhole_conflict" {
			t.Fatalf("conflicting retry = %+v", out)
		}
		continuityReplaceContent(t, dm, 3, "wc-sent-2", []map[string]interface{}{{
			"status": "sent", "message_id": msg2, "idempotency_key": "omega-commission-2", "target": "alpha",
		}}, []string{})
	})

	t.Run("activation_before_and_after_crash", func(t *testing.T) {
		setActivationTestPolicy(t)
		dm := newTestDMForTools(t)
		continuitySeedFixedProject(t, dm)

		// Pending Omega-sent commission addressed to charlie supplies the
		// activation provenance; activation itself is still absent.
		trigger := pigeonToolCall(t, dm, "send", map[string]interface{}{
			"project_id": mpminternal.OmegaWorkingContextProjectID, "sender": "omega",
			"recipient": "charlie", "subject": "activation trigger 1", "body": "review #336",
			"idempotency_key": "omega-activation-trigger-1",
		})
		msg1, _ := trigger["message_id"].(string)
		if out := continuityToolCall(t, dm, "read", continuityFixedParams(nil)); out["has_checkpoint"] != false {
			t.Fatalf("unexpected initial context: %+v", out)
		}
		intent1 := map[string]interface{}{
			"status": "pending_activation", "idempotency_key": "omega-activation-1",
			"target": "charlie", "message_id": msg1, "reason": "independent review",
		}
		continuityReplaceContent(t, dm, 0, "wc-act-intent-1", []map[string]interface{}{intent1}, []string{"request activation"})
		entry := continuityPendingEntry(t, dm, "omega-activation-1")
		if entry["status"] != "pending_activation" || entry["message_id"] != msg1 {
			t.Fatalf("pending activation intent = %+v", entry)
		}
		if n := continuityActivationCount(t, dm, "omega-activation-1"); n != 0 {
			t.Fatalf("activation existed before recovery: %d", n)
		}
		reqParams := map[string]interface{}{
			"project_id": mpminternal.OmegaWorkingContextProjectID, "target": entry["target"],
			"message_id": entry["message_id"], "reason": entry["reason"],
			"idempotency_key": entry["idempotency_key"],
		}
		req1 := activationCall(t, dm, "request", reqParams)
		if req1["success"] != true || req1["duplicate"] != false {
			t.Fatalf("activation recovery request = %+v", req1)
		}
		receipt1, _ := req1["receipt"].(string)
		if !strings.HasPrefix(receipt1, "req-") || continuityActivationCount(t, dm, "omega-activation-1") != 1 {
			t.Fatalf("recovery request = %+v count=%d", req1, continuityActivationCount(t, dm, "omega-activation-1"))
		}
		continuityReplaceContent(t, dm, 1, "wc-act-queued-1", []map[string]interface{}{{
			"status": "queued", "message_id": msg1, "receipt": receipt1,
			"idempotency_key": "omega-activation-1", "target": "charlie", "reason": "independent review",
		}}, []string{})

		// Second activation: durable activation commits, response/receipt is
		// lost. Recovery retries the exact stored request and receives the
		// same receipt with duplicate:true, with no second activation row.
		trigger2 := pigeonToolCall(t, dm, "send", map[string]interface{}{
			"project_id": mpminternal.OmegaWorkingContextProjectID, "sender": "omega",
			"recipient": "charlie", "subject": "activation trigger 2", "body": "second review",
			"idempotency_key": "omega-activation-trigger-2",
		})
		msg2, _ := trigger2["message_id"].(string)
		continuityReplaceContent(t, dm, 2, "wc-act-intent-2", []map[string]interface{}{{
			"status": "pending_activation", "idempotency_key": "omega-activation-2",
			"target": "charlie", "message_id": msg2, "reason": "second review",
		}}, []string{"request second activation"})
		entry2 := continuityPendingEntry(t, dm, "omega-activation-2")
		req2Params := map[string]interface{}{
			"project_id": mpminternal.OmegaWorkingContextProjectID, "target": entry2["target"],
			"message_id": entry2["message_id"], "reason": entry2["reason"],
			"idempotency_key": entry2["idempotency_key"],
		}
		orig2 := activationCall(t, dm, "request", req2Params)
		if orig2["success"] != true || orig2["duplicate"] != false {
			t.Fatalf("original activation = %+v", orig2)
		}
		receipt2, _ := orig2["receipt"].(string)
		retry2 := activationCall(t, dm, "request", req2Params)
		if retry2["success"] != true || retry2["duplicate"] != true || retry2["receipt"] != receipt2 {
			t.Fatalf("lost-response activation retry = %+v", retry2)
		}
		if n := continuityActivationCount(t, dm, "omega-activation-2"); n != 1 {
			t.Fatalf("lost-response activation retry duplicated row: %d", n)
		}
		status := activationCall(t, dm, "status", map[string]interface{}{"receipt": receipt2})
		if status["success"] != true || status["state"] != "queued" {
			t.Fatalf("recovered activation status = %+v", status)
		}
		continuityReplaceContent(t, dm, 3, "wc-act-queued-2", []map[string]interface{}{{
			"status": "queued", "message_id": msg2, "receipt": receipt2,
			"idempotency_key": "omega-activation-2", "target": "charlie", "reason": "second review",
		}}, []string{})
	})
}

func continuityMessageCount(t *testing.T, dm mpminternal.CoreDB, key string) int {
	t.Helper()
	var n int
	if err := dm.QueryRowTracked(
		`SELECT COUNT(*) FROM pigeonhole_messages WHERE project_id = ? AND sender = 'omega' AND idempotency_key = ?`,
		mpminternal.OmegaWorkingContextProjectID, key,
	).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func continuityActivationCount(t *testing.T, dm mpminternal.CoreDB, key string) int {
	t.Helper()
	var n int
	if err := dm.QueryRowTracked(
		`SELECT COUNT(*) FROM activation_requests WHERE project_id = ? AND requester = 'omega' AND idempotency_key = ?`,
		mpminternal.OmegaWorkingContextProjectID, key,
	).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestContinuityPendingReplyRecovery(t *testing.T) {
	dm := newTestDMForTools(t)
	continuitySeedFixedProject(t, dm)

	incoming := pigeonToolCall(t, dm, "send", map[string]interface{}{
		"project_id": mpminternal.OmegaWorkingContextProjectID, "sender": "charlie",
		"recipient": "omega", "subject": "Please reply", "body": "status?",
		"idempotency_key": "charlie-incoming-1",
	})
	if incoming["success"] != true {
		t.Fatalf("seed incoming message = %+v", incoming)
	}
	originalID, _ := incoming["message_id"].(string)
	if !strings.HasPrefix(originalID, "msg-") {
		t.Fatalf("incoming message id = %q", originalID)
	}

	// Durable pre-action intent. The envelope stores reply_to (the gateway
	// maps that to omega_pigeonhole_reply.message_id), body, reference and
	// the exact stable idempotency key.
	intent := map[string]interface{}{
		"status": "pending_reply", "idempotency_key": "omega-reply-1",
		"reply_to": originalID, "subject": "Re: Please reply",
		"body": "on it", "reference": "https://github.com/flowbyte-com/mpm/pull/337",
	}
	continuityReplaceContent(t, dm, 0, "wc-reply-intent-1", []map[string]interface{}{intent}, []string{"send reply"})
	entry := continuityPendingEntry(t, dm, "omega-reply-1")
	if entry["status"] != "pending_reply" || entry["reply_to"] != originalID {
		t.Fatalf("pending reply intent = %+v", entry)
	}
	if n := continuityMessageCount(t, dm, "omega-reply-1"); n != 0 {
		t.Fatalf("reply existed before recovery: %d", n)
	}

	replyParams := map[string]interface{}{
		"message_id": entry["reply_to"], "sender": "omega",
		"subject": entry["subject"], "body": entry["body"],
		"reference": entry["reference"], "idempotency_key": entry["idempotency_key"],
	}
	reply1 := pigeonToolCall(t, dm, "reply", replyParams)
	if reply1["success"] != true || reply1["duplicate"] != false || reply1["reply_to"] != originalID {
		t.Fatalf("recovery reply = %+v", reply1)
	}
	replyID, _ := reply1["message_id"].(string)
	if !strings.HasPrefix(replyID, "msg-") || replyID == originalID {
		t.Fatalf("recovery reply id = %q original=%q", replyID, originalID)
	}
	if n := continuityMessageCount(t, dm, "omega-reply-1"); n != 1 {
		t.Fatalf("reply row count after recovery = %d", n)
	}

	// Lost response: retrying the exact stored envelope/key returns the same
	// durable message id with duplicate:true and still one row.
	recovered := pigeonToolCall(t, dm, "reply", replyParams)
	if recovered["success"] != true || recovered["duplicate"] != true || recovered["message_id"] != replyID || recovered["reply_to"] != originalID {
		t.Fatalf("lost-response reply retry = %+v", recovered)
	}
	if n := continuityMessageCount(t, dm, "omega-reply-1"); n != 1 {
		t.Fatalf("lost-response reply duplicated row: %d", n)
	}

	// Conflicting reuse of the recovered key is refused, never a second reply.
	conflict := map[string]interface{}{}
	for k, v := range replyParams {
		conflict[k] = v
	}
	conflict["body"] = "changed body"
	if out := pigeonToolCall(t, dm, "reply", conflict); out["success"] != false || out["reason"] != "pigeonhole_conflict" {
		t.Fatalf("conflicting reply retry = %+v", out)
	}
	if n := continuityMessageCount(t, dm, "omega-reply-1"); n != 1 {
		t.Fatalf("conflicting reply wrote a row: %d", n)
	}

	continuityReplaceContent(t, dm, 1, "wc-reply-sent-1", []map[string]interface{}{{
		"status": "sent", "message_id": replyID, "idempotency_key": "omega-reply-1",
		"reply_to": originalID,
	}}, []string{})
}

func TestContinuityStaleRevokedOrUnprovenIntentCreatesNoFreshAction(t *testing.T) {
	withdrawProject := func(t *testing.T, dm *mpminternal.DatabaseManager) {
		t.Helper()
		if _, err := dm.SQLDB().Exec(
			`UPDATE projects SET deleted_at = ? WHERE id = ?`,
			time.Now().Unix(), mpminternal.OmegaWorkingContextProjectID,
		); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("stale_pending_send_withdrawn_project", func(t *testing.T) {
		dm := newTestDMForTools(t)
		continuitySeedFixedProject(t, dm)
		intent := map[string]interface{}{
			"status": "pending_send", "idempotency_key": "stale-send-1",
			"target": "alpha", "subject": "GO", "body": "implement",
		}
		continuityReplaceContent(t, dm, 0, "wc-stale-send", []map[string]interface{}{intent}, []string{"send"})
		entry := continuityPendingEntry(t, dm, "stale-send-1")
		withdrawProject(t, dm)
		out := pigeonToolCall(t, dm, "send", map[string]interface{}{
			"project_id": mpminternal.OmegaWorkingContextProjectID, "sender": "omega",
			"recipient": entry["target"], "subject": entry["subject"], "body": entry["body"],
			"idempotency_key": entry["idempotency_key"],
		})
		if out["success"] != false {
			t.Fatalf("stale pending send succeeded after project withdrawal: %+v", out)
		}
		if n := continuityMessageCount(t, dm, "stale-send-1"); n != 0 {
			t.Fatalf("stale pending send created %d message row(s)", n)
		}
	})

	t.Run("stale_pending_reply_withdrawn_project", func(t *testing.T) {
		dm := newTestDMForTools(t)
		continuitySeedFixedProject(t, dm)
		incoming := pigeonToolCall(t, dm, "send", map[string]interface{}{
			"project_id": mpminternal.OmegaWorkingContextProjectID, "sender": "charlie",
			"recipient": "omega", "subject": "Question", "body": "status?",
			"idempotency_key": "incoming-stale-reply",
		})
		originalID, _ := incoming["message_id"].(string)
		intent := map[string]interface{}{
			"status": "pending_reply", "idempotency_key": "stale-reply-1",
			"reply_to": originalID, "body": "reply body",
		}
		continuityReplaceContent(t, dm, 0, "wc-stale-reply", []map[string]interface{}{intent}, []string{"reply"})
		entry := continuityPendingEntry(t, dm, "stale-reply-1")
		withdrawProject(t, dm)
		out := pigeonToolCall(t, dm, "reply", map[string]interface{}{
			"message_id": entry["reply_to"], "sender": "omega",
			"body": entry["body"], "idempotency_key": entry["idempotency_key"],
		})
		if out["success"] != false {
			t.Fatalf("stale pending reply succeeded after project withdrawal: %+v", out)
		}
		if n := continuityMessageCount(t, dm, "stale-reply-1"); n != 0 {
			t.Fatalf("stale pending reply created %d message row(s)", n)
		}
	})

	t.Run("revoked_pending_reply_wrong_original", func(t *testing.T) {
		dm := newTestDMForTools(t)
		continuitySeedFixedProject(t, dm)
		// Original is addressed to alpha, not Omega; a persisted reply intent
		// cannot retarget it.
		other := pigeonToolCall(t, dm, "send", map[string]interface{}{
			"project_id": mpminternal.OmegaWorkingContextProjectID, "sender": "charlie",
			"recipient": "alpha", "subject": "Not Omega's", "body": "hello",
			"idempotency_key": "incoming-for-alpha",
		})
		originalID, _ := other["message_id"].(string)
		intent := map[string]interface{}{
			"status": "pending_reply", "idempotency_key": "revoked-reply-1",
			"reply_to": originalID, "body": "reply body",
		}
		continuityReplaceContent(t, dm, 0, "wc-revoked-reply", []map[string]interface{}{intent}, []string{"reply"})
		entry := continuityPendingEntry(t, dm, "revoked-reply-1")
		out := pigeonToolCall(t, dm, "reply", map[string]interface{}{
			"message_id": entry["reply_to"], "sender": "omega",
			"body": entry["body"], "idempotency_key": entry["idempotency_key"],
		})
		if out["success"] != false {
			t.Fatalf("pending reply against another address succeeded: %+v", out)
		}
		if n := continuityMessageCount(t, dm, "revoked-reply-1"); n != 0 {
			t.Fatalf("revoked pending reply created %d message row(s)", n)
		}
	})

	t.Run("stale_pending_activation_consumed_provenance", func(t *testing.T) {
		setActivationTestPolicy(t)
		dm := newTestDMForTools(t)
		continuitySeedFixedProject(t, dm)
		trigger := pigeonToolCall(t, dm, "send", map[string]interface{}{
			"project_id": mpminternal.OmegaWorkingContextProjectID, "sender": "omega",
			"recipient": "charlie", "subject": "activation trigger", "body": "review",
			"idempotency_key": "trigger-consumed-1",
		})
		messageID, _ := trigger["message_id"].(string)
		intent := map[string]interface{}{
			"status": "pending_activation", "idempotency_key": "stale-activation-1",
			"target": "charlie", "message_id": messageID, "reason": "review",
		}
		continuityReplaceContent(t, dm, 0, "wc-stale-activation", []map[string]interface{}{intent}, []string{"activate"})
		entry := continuityPendingEntry(t, dm, "stale-activation-1")
		// The pending provenance message is consumed before recovery, so the
		// stale intent no longer has current authority to activate.
		if out := pigeonToolCall(t, dm, "read", map[string]interface{}{
			"message_id": messageID, "address": "charlie",
		}); out["success"] != true {
			t.Fatalf("consume provenance = %+v", out)
		}
		out := activationCall(t, dm, "request", map[string]interface{}{
			"project_id": mpminternal.OmegaWorkingContextProjectID,
			"target":     entry["target"], "message_id": entry["message_id"],
			"reason": entry["reason"], "idempotency_key": entry["idempotency_key"],
		})
		if out["success"] != false {
			t.Fatalf("stale activation intent succeeded after provenance consumed: %+v", out)
		}
		if n := continuityActivationCount(t, dm, "stale-activation-1"); n != 0 {
			t.Fatalf("stale activation created %d activation row(s)", n)
		}
	})

	t.Run("revoked_pending_activation_target_and_selection", func(t *testing.T) {
		cfgPath := setActivationTestPolicy(t)
		dm := newTestDMForTools(t)
		continuitySeedFixedProject(t, dm)
		trigger := pigeonToolCall(t, dm, "send", map[string]interface{}{
			"project_id": mpminternal.OmegaWorkingContextProjectID, "sender": "omega",
			"recipient": "charlie", "subject": "activation trigger", "body": "review",
			"idempotency_key": "trigger-revoked-1",
		})
		messageID, _ := trigger["message_id"].(string)
		intent := map[string]interface{}{
			"status": "pending_activation", "idempotency_key": "revoked-activation-1",
			"target": "charlie", "message_id": messageID, "reason": "review",
			"model": "test/model", "variant": "max",
		}
		continuityReplaceContent(t, dm, 0, "wc-revoked-activation", []map[string]interface{}{intent}, []string{"activate"})
		entry := continuityPendingEntry(t, dm, "revoked-activation-1")
		// Operator revokes charlie's approved target and the max variant after
		// the intent was persisted.
		revokedPolicy := `{"targets":{"alpha":{"workspace":"` + filepath.Dir(cfgPath) + `","agent":"build","timeout_seconds":30,"approved_choices":[{"model":"test/model","variant":"default","default":true}]}}}`
		if err := os.WriteFile(cfgPath, []byte(revokedPolicy), 0o600); err != nil {
			t.Fatal(err)
		}
		reqParams := map[string]interface{}{
			"project_id": mpminternal.OmegaWorkingContextProjectID,
			"target":     entry["target"], "message_id": entry["message_id"],
			"reason": entry["reason"], "idempotency_key": entry["idempotency_key"],
			"model": entry["model"], "variant": entry["variant"],
		}
		if out := activationCall(t, dm, "request", reqParams); out["success"] != false {
			t.Fatalf("revoked activation target/selection succeeded: %+v", out)
		}
		if n := continuityActivationCount(t, dm, "revoked-activation-1"); n != 0 {
			t.Fatalf("revoked activation created %d activation row(s)", n)
		}
	})

	t.Run("unproven_pending_activation_policy_unavailable", func(t *testing.T) {
		setActivationTestPolicy(t)
		dm := newTestDMForTools(t)
		continuitySeedFixedProject(t, dm)
		trigger := pigeonToolCall(t, dm, "send", map[string]interface{}{
			"project_id": mpminternal.OmegaWorkingContextProjectID, "sender": "omega",
			"recipient": "charlie", "subject": "activation trigger", "body": "review",
			"idempotency_key": "trigger-unproven-1",
		})
		messageID, _ := trigger["message_id"].(string)
		intent := map[string]interface{}{
			"status": "pending_activation", "idempotency_key": "unproven-activation-1",
			"target": "charlie", "message_id": messageID, "reason": "review",
		}
		continuityReplaceContent(t, dm, 0, "wc-unproven-activation", []map[string]interface{}{intent}, []string{"activate"})
		entry := continuityPendingEntry(t, dm, "unproven-activation-1")
		// Operator authority becomes unreadable/unproven after the intent.
		t.Setenv("MPM_ACTIVATION_LAUNCH_CONFIG", filepath.Join(t.TempDir(), "missing-policy.json"))
		out := activationCall(t, dm, "request", map[string]interface{}{
			"project_id": mpminternal.OmegaWorkingContextProjectID,
			"target":     entry["target"], "message_id": entry["message_id"],
			"reason": entry["reason"], "idempotency_key": entry["idempotency_key"],
		})
		if out["success"] != false {
			t.Fatalf("activation intent succeeded without proven policy: %+v", out)
		}
		if n := continuityActivationCount(t, dm, "unproven-activation-1"); n != 0 {
			t.Fatalf("unproven activation created %d activation row(s)", n)
		}
	})
}
