package tools

import (
	"encoding/json"
	"testing"

	mpminternal "github.com/flowbyte-com/mpm-core"
)

const orientToolProject = "cpj-dddddddddddddddd"

func orientationToolCall(t *testing.T, dm *mpminternal.DatabaseManager, action string, params map[string]interface{}) map[string]interface{} {
	t.Helper()
	raw, err := handleMpmOrientation(dm, mpminternal.ActiveContext{}, map[string]interface{}{
		"action": action,
		"params": params,
	})
	if err != nil {
		t.Fatalf("mpm_orientation %s: %v", action, err)
	}
	return orientationToolToMap(t, raw)
}

// orientationToolToMap normalises the handler result through JSON, so the
// test asserts on the WIRE form — the same form the CLI emits.
func orientationToolToMap(t *testing.T, raw interface{}) map[string]interface{} {
	t.Helper()
	b, err := json.Marshal(raw)
	if err != nil {
		t.Fatalf("marshal result: %v", err)
	}
	var out map[string]interface{}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatalf("unmarshal result: %v", err)
	}
	return out
}

// TestOrientationToolIsRegistered proves the tool is in the registry, so
// both `mpm call mpm_orientation` and the MCP server can reach it.
func TestOrientationToolIsRegistered(t *testing.T) {
	tool, ok := ByName("mpm_orientation")
	if !ok {
		t.Fatal("mpm_orientation is not in the tool registry")
	}
	var schema map[string]interface{}
	if err := json.Unmarshal(tool.Schema, &schema); err != nil {
		t.Fatalf("schema is not valid JSON: %v", err)
	}
	props, _ := schema["properties"].(map[string]interface{})
	action, _ := props["action"].(map[string]interface{})
	enum, _ := action["enum"].([]interface{})
	if len(enum) != 1 || enum[0] != "resolve" {
		t.Fatalf("the action enum is %v, want [resolve]", enum)
	}
}

// TestOrientationToolHasNoWriteAction proves the agent-facing surface
// cannot configure or revoke an orientation.
func TestOrientationToolHasNoWriteAction(t *testing.T) {
	dm := newTestDMForTools(t)
	for _, action := range []string{"configure", "revoke", "list", "set", "update", "delete"} {
		_, err := handleMpmOrientation(dm, mpminternal.ActiveContext{}, map[string]interface{}{
			"action": action,
			"params": map[string]interface{}{
				"agent_id": "alpha", "project_id": orientToolProject, "address": "alpha",
			},
		})
		if err == nil {
			t.Fatalf("the action %q was accepted: the MCP surface must expose no write action", action)
		}
	}
}

// TestOrientationToolResolve pins the read-only resolve contract.
func TestOrientationToolResolve(t *testing.T) {
	dm := newTestDMForTools(t)
	pigeonToolsProject(t, dm, orientToolProject)
	if _, err := dm.SQLDB().Exec(`
		INSERT INTO agent_orientations
			(agent_id, project_id, address, is_current, created_at, updated_at, created_by)
		VALUES ('alpha', ?, 'alpha', 1, 1, 1, 'operator')`, orientToolProject); err != nil {
		t.Fatal(err)
	}

	out := orientationToolCall(t, dm, "resolve", map[string]interface{}{"agent_id": "alpha"})
	if out["success"] != true {
		t.Fatalf("resolve = %+v", out)
	}
	if out["status"] != string(mpminternal.OrientationOK) {
		t.Fatalf("status = %v", out["status"])
	}
	if out["agent_id"] != "alpha" || out["project_id"] != orientToolProject || out["address"] != "alpha" {
		t.Fatalf("resolve = %+v", out)
	}
	retrieve, ok := out["retrieve"].(map[string]interface{})
	if !ok {
		t.Fatalf("retrieve = %v", out["retrieve"])
	}
	if retrieve["tool"] != "mpm_pigeonhole" || retrieve["action"] != "check" {
		t.Fatalf("retrieve = %+v", retrieve)
	}
	params, ok := retrieve["params"].(map[string]interface{})
	if !ok || params["project_id"] != orientToolProject || params["address"] != "alpha" {
		t.Fatalf("retrieve params = %+v", retrieve["params"])
	}
	// The wire form carries no correspondence body.
	if _, hasBody := out["body"]; hasBody {
		t.Fatal("the orientation result carries a body")
	}
}

// TestOrientationToolTypedRefusals pins the refusal vocabulary and that
// a refusal carries no partial orientation.
func TestOrientationToolTypedRefusals(t *testing.T) {
	dm := newTestDMForTools(t)
	pigeonToolsProject(t, dm, orientToolProject)

	cases := []struct {
		name   string
		params map[string]interface{}
		want   mpminternal.OrientationStatus
	}{
		{"missing agent", map[string]interface{}{}, mpminternal.OrientationMissingAgentContext},
		{"empty agent", map[string]interface{}{"agent_id": ""}, mpminternal.OrientationInvalidAgentContext},
		{"unknown agent", map[string]interface{}{"agent_id": "nobody"}, mpminternal.OrientationUnknownAgent},
		{"bad project", map[string]interface{}{"agent_id": "alpha", "project_id": "nope"}, mpminternal.OrientationInvalidProjectContext},
		{"unknown project", map[string]interface{}{"agent_id": "alpha", "project_id": "cpj-0000000000000000"}, mpminternal.OrientationUnknownAgent},
		{"empty address", map[string]interface{}{"agent_id": "alpha", "address": ""}, mpminternal.OrientationInvalidAddressContext},
		{"empty session", map[string]interface{}{"agent_id": "alpha", "session_id": ""}, mpminternal.OrientationInvalidSessionContext},
		{"stale session", map[string]interface{}{"agent_id": "alpha", "session_id": "not-current"}, mpminternal.OrientationUnknownAgent},
	}
	for _, tc := range cases {
		out := orientationToolCall(t, dm, "resolve", tc.params)
		if out["success"] != false {
			t.Fatalf("%s: success = %v", tc.name, out["success"])
		}
		if out["status"] != string(tc.want) {
			t.Fatalf("%s: status = %v, want %v", tc.name, out["status"], tc.want)
		}
		if out["project_id"] != nil && out["project_id"] != "" {
			t.Fatalf("%s: a refusal claimed a project: %+v", tc.name, out)
		}
		if out["address"] != nil && out["address"] != "" {
			t.Fatalf("%s: a refusal claimed an address: %+v", tc.name, out)
		}
	}
}

// TestOrientationToolRejectsWrongScalarTypes pins the strict parameter
// validation.
func TestOrientationToolRejectsWrongScalarTypes(t *testing.T) {
	dm := newTestDMForTools(t)
	cases := []map[string]interface{}{
		{"agent_id": 42},
		{"agent_id": true},
		{"agent_id": []interface{}{"alpha"}},
		{"agent_id": "alpha", "project_id": 7},
		{"agent_id": "alpha", "address": 1.5},
		{"agent_id": "alpha", "session_id": true},
	}
	for i, params := range cases {
		out := orientationToolCall(t, dm, "resolve", params)
		if out["success"] != false {
			t.Fatalf("case %d: a wrong scalar type was accepted: %+v", i, out)
		}
		if out["status"] == string(mpminternal.OrientationOK) {
			t.Fatalf("case %d: a wrong scalar type resolved: %+v", i, out)
		}
	}
}

// TestOrientationToolRejectsUnknownParameters proves the parameter
// surface is exactly the four documented inputs.
func TestOrientationToolRejectsUnknownParameters(t *testing.T) {
	dm := newTestDMForTools(t)
	for _, key := range []string{"confirm", "project", "agent", "is_current", "current"} {
		out := orientationToolCall(t, dm, "resolve", map[string]interface{}{
			"agent_id": "alpha",
			key:        "anything",
		})
		if out["success"] != false {
			t.Fatalf("the unknown parameter %q was accepted: %+v", key, out)
		}
	}
}

// TestOrientationToolEnvelopeIsStrict proves the payload envelope shape
// is enforced.
func TestOrientationToolEnvelopeIsStrict(t *testing.T) {
	dm := newTestDMForTools(t)
	if _, err := handleMpmOrientation(dm, mpminternal.ActiveContext{}, nil); err == nil {
		t.Fatal("a null payload was accepted")
	}
	if _, err := handleMpmOrientation(dm, mpminternal.ActiveContext{}, map[string]interface{}{
		"action": "resolve",
		"agent":  "alpha",
	}); err == nil {
		t.Fatal("a top-level field outside the params envelope was accepted")
	}
}
