// handoff_discovery_contract_test.go — issue #310 F2/F10 and read-example
// contract pins for mpm_handoff discovery.
package tools

import (
	"encoding/json"
	"strings"
	"testing"

	mpminternal "github.com/flowbyte-com/mpm-core"
)

type handoffBranchDoc struct {
	Description string                   `json:"description"`
	Effect      string                   `json:"x-mpm-effect"`
	Examples    []map[string]interface{} `json:"examples"`
	Properties  struct {
		Action struct {
			Const string `json:"const"`
		} `json:"action"`
		Params struct {
			Description          string                 `json:"description"`
			AdditionalProperties *bool                  `json:"additionalProperties"`
			Properties           map[string]interface{} `json:"properties"`
			Required             []string               `json:"required"`
		} `json:"params"`
	} `json:"properties"`
}

func decodeHandoffBranches(t *testing.T) map[string]handoffBranchDoc {
	t.Helper()
	tool, ok := ByName("mpm_handoff")
	if !ok {
		t.Fatal("mpm_handoff tool not found in Registry")
	}
	var schema struct {
		OneOf []handoffBranchDoc `json:"oneOf"`
	}
	if err := json.Unmarshal(tool.Schema, &schema); err != nil {
		t.Fatalf("mpm_handoff schema is not valid JSON: %v", err)
	}
	out := make(map[string]handoffBranchDoc, len(schema.OneOf))
	for _, b := range schema.OneOf {
		out[b.Properties.Action.Const] = b
	}
	return out
}

// TestMpmHandoffWriteSchema_PermissiveAndAliasesTruthful pins the F2
// resolution: the write schema no longer falsely claims strict
// additionalProperties:false enforcement; unknown keys are documented as
// ignored and the accepted compatibility identity keys are declared.
func TestMpmHandoffWriteSchema_PermissiveAndAliasesTruthful(t *testing.T) {
	write, ok := decodeHandoffBranches(t)["write"]
	if !ok {
		t.Fatal("write branch missing from mpm_handoff schema")
	}
	if write.Properties.Params.AdditionalProperties != nil && !*write.Properties.Params.AdditionalProperties {
		t.Error("write params declares additionalProperties:false, but the handler does not enforce schema validation and ignores unknown keys")
	}
	if !strings.Contains(strings.ToLower(write.Description), "ignored") {
		t.Errorf("write branch description does not state unknown/alias params are ignored: %q", write.Description)
	}
	if !strings.Contains(strings.ToLower(write.Properties.Params.Description), "unknown params are ignored") {
		t.Errorf("write params description does not state unknown params are ignored: %q", write.Properties.Params.Description)
	}
	for _, alias := range []string{"framework_session_id", "mpm_session_id"} {
		raw, ok := write.Properties.Params.Properties[alias]
		if !ok {
			t.Errorf("write params schema missing accepted compatibility key %q", alias)
			continue
		}
		field, _ := raw.(map[string]interface{})
		desc, _ := field["description"].(string)
		if !strings.Contains(strings.ToLower(desc), "ignored") {
			t.Errorf("%s description should truthfully say it is accepted-but-ignored: %q", alias, desc)
		}
	}
}

// TestMpmHandoffWrite_UnknownKeysIgnoredAndAliasesAccepted pins the
// chosen contract: unknown keys (e.g. note) do not error and are not
// persisted; framework_session_id/mpm_session_id are accepted and
// ignored; session_id remains the persisted association.
func TestMpmHandoffWrite_UnknownKeysIgnoredAndAliasesAccepted(t *testing.T) {
	dm := newTestSharedDM(t)
	res, err := handleMpmHandoff(dm, defaultACForPatch(), map[string]interface{}{
		"action": "write",
		"params": map[string]interface{}{
			"summary":              "permissive contract",
			"session_id":           "sess-permissive-contract",
			"note":                 "unknown key silently ignored",
			"framework_session_id": "fw-ignored-alias",
			"mpm_session_id":       "mpm-ignored-alias",
		},
	})
	if err != nil {
		t.Fatalf("write with unknown keys/aliases must not error: %v", err)
	}
	out, ok := res.(map[string]interface{})
	if !ok {
		t.Fatalf("result is %T, want map", res)
	}
	h, ok := out["handoff"].(*mpminternal.Handoff)
	if !ok || h == nil {
		t.Fatalf("result handoff = %#v, want *Handoff", out["handoff"])
	}
	if h.SessionID != "sess-permissive-contract" {
		t.Errorf("session_id = %q, want sess-permissive-contract", h.SessionID)
	}
	if h.FrameworkSessionID != "" {
		t.Errorf("framework_session_id alias should be ignored, got persisted %q", h.FrameworkSessionID)
	}
	if h.MPMSessionID == "" || h.MPMSessionID == "mpm-ignored-alias" {
		t.Errorf("mpm_session_id should be workspace-allocated and ignore the alias, got %q", h.MPMSessionID)
	}

	// Read-back confirms the row persisted the documented fields only.
	persisted, err := dm.GetHandoffBySessionID("sess-permissive-contract")
	if err != nil {
		t.Fatalf("read back persisted handoff: %v", err)
	}
	if persisted.Summary != "permissive contract" {
		t.Errorf("persisted summary = %q", persisted.Summary)
	}
	if persisted.FrameworkSessionID != "" {
		t.Errorf("persisted framework_session_id = %q, want empty", persisted.FrameworkSessionID)
	}
}

// TestMpmHandoffReadExampleIsDefaultReadOnly pins that the printed read
// example demonstrates the default read-only form rather than the
// mark_read=true state-changing variant.
func TestMpmHandoffReadExampleIsDefaultReadOnly(t *testing.T) {
	read, ok := decodeHandoffBranches(t)["read"]
	if !ok {
		t.Fatal("read branch missing from mpm_handoff schema")
	}
	if len(read.Examples) == 0 {
		t.Fatal("read branch has no example")
	}
	params, _ := read.Examples[0]["params"].(map[string]interface{})
	if v, ok := params["mark_read"]; ok && v == true {
		t.Error("read example sets mark_read=true; discovery should show the default read-only form")
	}
}

// TestMpmHandoffListSchemaTruthfulLimit pins F10: the schema must state
// the actual omitted/default, 1-500, and <=0/>500 fallback behavior.
func TestMpmHandoffListSchemaTruthfulLimit(t *testing.T) {
	list, ok := decodeHandoffBranches(t)["list"]
	if !ok {
		t.Fatal("list branch missing from mpm_handoff schema")
	}
	desc := strings.ToLower(list.Description)
	if !strings.Contains(desc, "fall back to 50") {
		t.Errorf("list branch description missing fallback-50 behavior: %q", list.Description)
	}
	rawLimit, ok := list.Properties.Params.Properties["limit"]
	if !ok {
		t.Fatal("list limit property missing")
	}
	limitField, _ := rawLimit.(map[string]interface{})
	limitDesc, _ := limitField["description"].(string)
	for _, want := range []string{"Omitted defaults to 10", "1-500", "fall back to 50"} {
		if !strings.Contains(limitDesc, want) {
			t.Errorf("list limit description missing %q: %q", want, limitDesc)
		}
	}
}

// TestHandoffListLimitBoundaries exercises the actual behavior the F10
// schema describes: omitted→10, 0→50, 1→1, 500→500 (all available),
// 501→50 fallback.
func TestHandoffListLimitBoundaries(t *testing.T) {
	dm := newTestSharedDM(t)
	ac := defaultACForPatch()
	const total = 60
	for i := 0; i < total; i++ {
		_, err := handleMpmHandoff(dm, ac, map[string]interface{}{
			"action": "write",
			"params": map[string]interface{}{"summary": "limit-boundary-handoff"},
		})
		if err != nil {
			t.Fatalf("write handoff %d: %v", i, err)
		}
	}

	cases := []struct {
		name   string
		params map[string]interface{}
		want   int
	}{
		{"omitted", map[string]interface{}{}, 10},
		{"zero", map[string]interface{}{"limit": float64(0)}, 50},
		{"negative", map[string]interface{}{"limit": float64(-1)}, 50},
		{"one", map[string]interface{}{"limit": float64(1)}, 1},
		{"int one", map[string]interface{}{"limit": 1}, 1},
		{"five hundred", map[string]interface{}{"limit": float64(500)}, total},
		{"five hundred one", map[string]interface{}{"limit": float64(501)}, 50},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res, err := handleMpmHandoff(dm, ac, map[string]interface{}{
				"action": "list",
				"params": tc.params,
			})
			if err != nil {
				t.Fatalf("list: %v", err)
			}
			out, ok := res.(map[string]interface{})
			if !ok {
				t.Fatalf("result type %T", res)
			}
			got, _ := out["count"].(int)
			if got != tc.want {
				t.Errorf("count = %d, want %d", got, tc.want)
			}
		})
	}
}
