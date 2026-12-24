// wake_context_activity_truncation_test.go — issue #283.
//
// The public read_wake_context handler result map must expose the
// recent_activity array and its truncation indicator, matching the
// WakeContextData wire contract and the other capped arrays. These tests
// exercise both an ordinary under-cap response and a budget-shed response
// through the real handler.
package tools

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	mpminternal "github.com/flowbyte-com/mpm-core"
)

const activityTruncProject = "cpj-eeeeeeeeeeeeeeee"

func seedActivityTruncPigeonhole(t *testing.T, dm *mpminternal.DatabaseManager, recipient string) map[string]interface{} {
	t.Helper()
	pigeonToolsProject(t, dm, activityTruncProject)
	send := pigeonToolCall(t, dm, "send", map[string]interface{}{
		"project_id":      activityTruncProject,
		"sender":          "alpha",
		"recipient":       recipient,
		"subject":         "activity truncation fixture",
		"body":            "fixture body",
		"idempotency_key": "activity-trunc-1",
	})
	if send["success"] != true {
		t.Fatalf("seed pigeonhole message: %+v", send)
	}
	return map[string]interface{}{
		"pigeonhole_project_id": activityTruncProject,
		"pigeonhole_address":    recipient,
	}
}

func activityTruncWire(t *testing.T, res interface{}) (map[string]interface{}, string) {
	t.Helper()
	raw := mustMarshalJSON(res)
	var wire map[string]interface{}
	if err := json.Unmarshal([]byte(raw), &wire); err != nil {
		t.Fatalf("unmarshal response: %v (raw=%s)", err, raw)
	}
	return wire, raw
}

func TestReadWakeContextExposesRecentActivityOrdinary(t *testing.T) {
	dm := newTestSharedDM(t)
	t.Setenv("MPM_AGENT_ID", "")
	seedOutcome(t, dm, "act-ordinary-1", "mpm_memory", "save", "success", time.Now().Unix())
	hint := seedActivityTruncPigeonhole(t, dm, "bravo")

	params := map[string]interface{}{}
	for k, v := range hint {
		params[k] = v
	}
	res, err := handleMpmContext(dm, mpminternal.ActiveContext{}, map[string]interface{}{
		"action": "read_wake_context",
		"params": params,
	})
	if err != nil {
		t.Fatalf("read_wake_context: %v", err)
	}
	wire, raw := activityTruncWire(t, res)
	if len(raw) > mpminternal.MaxWakeContextBytes {
		t.Fatalf("ordinary response is %d bytes, over %d", len(raw), mpminternal.MaxWakeContextBytes)
	}

	rawActivity, ok := wire["recent_activity"]
	if !ok {
		t.Fatalf("recent_activity key missing: %s", raw)
	}
	activity, ok := rawActivity.([]interface{})
	if !ok {
		t.Fatalf("recent_activity has type %T, want array", rawActivity)
	}
	if len(activity) != 1 {
		t.Fatalf("recent_activity length = %d, want 1: %v", len(activity), activity)
	}
	first, ok := activity[0].(map[string]interface{})
	if !ok || first["id"] != "act-ordinary-1" {
		t.Fatalf("recent_activity[0] = %v, want seeded event act-ordinary-1", activity[0])
	}
	truncated, ok := wire["recent_activity_truncated"]
	if !ok {
		t.Fatalf("recent_activity_truncated key missing: %s", raw)
	}
	if truncated != false {
		t.Fatalf("recent_activity_truncated = %v, want false", truncated)
	}

	orientation, ok := wire["orientation"].(map[string]interface{})
	if !ok {
		t.Fatalf("orientation missing or not an object: %v", wire["orientation"])
	}
	if tr, present := orientation["truncated"]; present && tr != false {
		t.Fatalf("ordinary orientation truncated = %v, want false/absent", tr)
	}
	pigeonholes, ok := wire["pigeonholes"].(map[string]interface{})
	if !ok {
		t.Fatalf("pigeonholes missing or not an object: %v", wire["pigeonholes"])
	}
	if pigeonholes["checked"] != true {
		t.Fatalf("ordinary pigeonholes.checked = %v, want true", pigeonholes["checked"])
	}
	if pigeonholes["truncated"] != false {
		t.Fatalf("ordinary pigeonholes.truncated = %v, want false", pigeonholes["truncated"])
	}
	messages, _ := pigeonholes["messages"].([]interface{})
	if len(messages) != 1 {
		t.Fatalf("ordinary pigeonholes.messages length = %d, want 1", len(messages))
	}
}

func TestReadWakeContextExposesRecentActivityWhenShed(t *testing.T) {
	dm := newTestSharedDM(t)
	t.Setenv("MPM_AGENT_ID", "")

	// A large shared global rule is never shed; it provides the
	// non-sheddable bulk that makes the later tiers necessary. The size
	// is tuned to fit under the 32 KiB cap once the shed tiers drop, so
	// this exercises the recent_activity tier rather than the residual
	// oversize warning path.
	const ruleBytes = 25000
	if _, err := dm.RecordGlobalRule("RULE_MARKER "+strings.Repeat("r", ruleBytes), nil, 10, "test"); err != nil {
		t.Fatalf("seed global rule: %v", err)
	}
	now := time.Now().Unix()
	for i := 0; i < 10; i++ {
		seedOutcome(t, dm, "act-shed-"+string(rune('a'+i)), "mpm_handoff", "write", "success", now+int64(i))
	}
	hint := seedActivityTruncPigeonhole(t, dm, "bravo")

	params := map[string]interface{}{}
	for k, v := range hint {
		params[k] = v
	}
	res, err := handleMpmContext(dm, mpminternal.ActiveContext{}, map[string]interface{}{
		"action": "read_wake_context",
		"params": params,
	})
	if err != nil {
		t.Fatalf("read_wake_context: %v", err)
	}
	wire, raw := activityTruncWire(t, res)
	if len(raw) > mpminternal.MaxWakeContextBytes {
		t.Fatalf("shed response is %d bytes, over %d", len(raw), mpminternal.MaxWakeContextBytes)
	}

	if wire["recent_activity_truncated"] != true {
		t.Fatalf("recent_activity_truncated = %v, want true (raw=%s)", wire["recent_activity_truncated"], raw)
	}
	activity, ok := wire["recent_activity"].([]interface{})
	if !ok {
		t.Fatalf("shed recent_activity has type %T, want array", wire["recent_activity"])
	}
	if len(activity) != 0 {
		t.Fatalf("shed recent_activity length = %d, want 0", len(activity))
	}

	orientation, _ := wire["orientation"].(map[string]interface{})
	if orientation["status"] != string(mpminternal.OrientationBudgetOmitted) {
		t.Fatalf("shed orientation.status = %v, want %q", orientation["status"], mpminternal.OrientationBudgetOmitted)
	}
	if orientation["checked"] != false || orientation["truncated"] != true {
		t.Fatalf("shed orientation flags = %+v, want checked=false truncated=true", orientation)
	}
	reason, _ := orientation["reason"].(string)
	if !strings.Contains(reason, "mpm orientation resolve") {
		t.Fatalf("shed orientation reason %q lacks recovery instruction", reason)
	}

	pigeonholes, _ := wire["pigeonholes"].(map[string]interface{})
	if pigeonholes["checked"] != true {
		t.Fatalf("shed pigeonholes.checked = %v, want true", pigeonholes["checked"])
	}
	if pigeonholes["truncated"] != true {
		t.Fatalf("shed pigeonholes.truncated = %v, want true", pigeonholes["truncated"])
	}
	messages, _ := pigeonholes["messages"].([]interface{})
	if len(messages) != 0 {
		t.Fatalf("shed pigeonholes.messages length = %d, want 0", len(messages))
	}

	if wire["recent_topics_truncated"] != false {
		t.Fatalf("recent_topics_truncated = %v, want false (activity tier alone should clear the cap)", wire["recent_topics_truncated"])
	}
	globalRules, _ := wire["global_rules"].([]interface{})
	if len(globalRules) != 1 {
		t.Fatalf("global_rules length = %d, want 1", len(globalRules))
	}
	rule, _ := globalRules[0].(map[string]interface{})
	content, _ := rule["content"].(string)
	if !strings.Contains(content, "RULE_MARKER") {
		t.Fatalf("non-sheddable rule marker did not survive shedding")
	}
}
