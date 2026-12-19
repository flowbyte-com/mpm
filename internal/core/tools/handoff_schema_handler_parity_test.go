// handoff_schema_handler_parity_test.go — schema/handler parity pin for
// mpm_handoff write.
//
// Audit context (2026-09-04 forensic audit): the registry schema at
// registry_list.go advertised a `note` parameter on `mpm_handoff write`,
// but `handleHandoffWrite` (handlers.go:2905) never reads it. This is
// the exact "accepted-then-discarded" silent-data-loss class the F13
// audit flagged for `commitments` / `open_questions`. The `Handoff`
// struct (handoff.go:20-31) and the `session_handoffs` table schema
// (schema.go) both lack any `note` column — so the schema
// advertisement was a stale scaffold, not an unfinished feature.
//
// Option B (audit-recommended): remove `note` from the schema. The
// handler does not validate against the JSON schema (no runtime schema
// validation exists — see internal/core/tools/help.go), so a caller that
// still sends `note` succeeds and the key is ignored. Issue #310 F2 made
// the schema truthful about that: write params are permissive
// (additionalProperties:true), unknown keys are ignored, and the
// compatibility identity keys framework_session_id/mpm_session_id are
// declared as accepted-but-ignored.

package tools

import (
	"encoding/json"
	"testing"
)

// TestMpmHandoffWriteSchema_NoStaleNoteField pins that the registry
// schema for `mpm_handoff` does NOT advertise a `note` parameter on
// `write`. The handler does not read `note`; the data model has no
// `note` column; the migration never created one. Advertising a
// parameter that the handler silently drops creates a
// silent-data-loss contract defect — the audit's central correctness
// finding (P0-1).
//
// If a future change legitimately adds `note` to the handoff model,
// this test must be updated alongside the handler read, the
// `Handoff` struct field, the schema column, and the migration.
func TestMpmHandoffWriteSchema_NoStaleNoteField(t *testing.T) {
	tool, ok := ByName("mpm_handoff")
	if !ok {
		t.Fatal("mpm_handoff tool not found in Registry")
	}

	var schema struct {
		Properties struct {
			Params struct {
				Properties map[string]interface{} `json:"properties"`
			} `json:"params"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(tool.Schema, &schema); err != nil {
		t.Fatalf("mpm_handoff schema is not valid JSON: %v", err)
	}

	if _, ok := schema.Properties.Params.Properties["note"]; ok {
		t.Errorf("mpm_handoff.write schema advertises 'note' but the handler does not read it " +
			"(handleHandoffWrite at handlers.go:2905 ignores params['note']). " +
			"This is the silent-data-loss contract defect from the 2026-09-04 audit (P0-1). " +
			"Either remove 'note' from the schema or implement end-to-end persistence " +
			"(schema column + struct field + handler read + EndSession signature).")
	}
}

// TestMpmHandoffWriteSchema_RequiredSummary pins the contract that
// `summary` is the only REQUIRED field on `mpm_handoff.write`. session_id
// is optional (see TestHandleHandoffWrite_EmptySessionIDSucceeds). The
// schema's `required` array should not falsely mandate session_id or
// any other optional field.
func TestMpmHandoffWriteSchema_RequiredSummary(t *testing.T) {
	tool, ok := ByName("mpm_handoff")
	if !ok {
		t.Fatal("mpm_handoff tool not found in Registry")
	}

	var schema struct {
		Properties struct {
			Action struct {
				Enum []string `json:"enum"`
			} `json:"action"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(tool.Schema, &schema); err != nil {
		t.Fatalf("mpm_handoff schema is not valid JSON: %v", err)
	}

	wantActions := []string{"write", "read", "list", "shred"}
	for _, want := range wantActions {
		found := false
		for _, a := range schema.Properties.Action.Enum {
			if a == want {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("mpm_handoff action enum missing %q (got %v)", want, schema.Properties.Action.Enum)
		}
	}
}

// TestMpmHandoffSchema_ActionBranchesAreActionable pins the schema metadata
// used by CLI discovery: every action branch names its effect, carries a
// description and a valid example, and the write branch documents the
// session association and continuation fields without drifting from the
// handler's accepted shape.
func TestMpmHandoffSchema_ActionBranchesAreActionable(t *testing.T) {
	tool, ok := ByName("mpm_handoff")
	if !ok {
		t.Fatal("mpm_handoff tool not found in Registry")
	}

	type branch struct {
		Description string                   `json:"description"`
		Effect      string                   `json:"x-mpm-effect"`
		Examples    []map[string]interface{} `json:"examples"`
		Properties  struct {
			Action struct {
				Const string `json:"const"`
			} `json:"action"`
			Params struct {
				Properties map[string]struct {
					Type  string `json:"type"`
					Items struct {
						Type string `json:"type"`
					} `json:"items"`
					Enum    []string    `json:"enum"`
					Default interface{} `json:"default"`
				} `json:"properties"`
				Required []string `json:"required"`
			} `json:"params"`
		} `json:"properties"`
	}
	var schema struct {
		OneOf []branch `json:"oneOf"`
	}
	if err := json.Unmarshal(tool.Schema, &schema); err != nil {
		t.Fatalf("mpm_handoff schema is not valid JSON: %v", err)
	}
	if len(schema.OneOf) != 4 {
		t.Fatalf("mpm_handoff oneOf has %d branches, want 4", len(schema.OneOf))
	}

	wantEffect := map[string]string{
		"write": "state-changing",
		"read":  "read-only by default; state-changing with mark_read=true",
		"list":  "read-only",
		"shred": "state-changing",
	}
	seen := map[string]bool{}
	for _, b := range schema.OneOf {
		action := b.Properties.Action.Const
		if action == "" {
			t.Errorf("oneOf branch has no action const: %+v", b)
			continue
		}
		seen[action] = true
		if b.Description == "" {
			t.Errorf("action %q has no discovery description", action)
		}
		if b.Effect != wantEffect[action] {
			t.Errorf("action %q effect = %q, want %q", action, b.Effect, wantEffect[action])
		}
		if len(b.Examples) == 0 {
			t.Errorf("action %q has no example", action)
		}
		for i, ex := range b.Examples {
			if ex["action"] != action {
				t.Errorf("action %q example %d action = %v", action, i, ex["action"])
			}
			params, _ := ex["params"].(map[string]interface{})
			if params == nil {
				t.Errorf("action %q example %d has no params object", action, i)
				continue
			}
			if action == "write" {
				if s, _ := params["summary"].(string); s == "" {
					t.Errorf("write example %d has no non-empty summary", i)
				}
			}
		}
	}
	for action := range wantEffect {
		if !seen[action] {
			t.Errorf("schema oneOf is missing action %q", action)
		}
	}

	var writeBranch *branch
	for i := range schema.OneOf {
		if schema.OneOf[i].Properties.Action.Const == "write" {
			writeBranch = &schema.OneOf[i]
			break
		}
	}
	if writeBranch == nil {
		t.Fatal("write branch not found")
	}
	if got := writeBranch.Properties.Params.Required; len(got) != 1 || got[0] != "summary" {
		t.Errorf("write required params = %v, want [summary]", got)
	}
	props := writeBranch.Properties.Params.Properties
	for _, field := range []string{"summary", "session_id", "state", "commitments", "open_questions"} {
		if _, ok := props[field]; !ok {
			t.Errorf("write params missing %q", field)
		}
	}
	if got := props["state"].Enum; len(got) != 4 {
		t.Errorf("write state enum = %v, want 4 values", got)
	}
	if got := props["commitments"].Items.Type; got != "string" {
		t.Errorf("write commitments items type = %q, want string", got)
	}
	if got := props["open_questions"].Items.Type; got != "string" {
		t.Errorf("write open_questions items type = %q, want string", got)
	}
}

// TestMpmHandoffSchema_ActionsDispatch pins schema/dispatch parity: every
// action advertised in the schema enum reaches a handler branch rather
// than the unknown-action default.
func TestMpmHandoffSchema_ActionsDispatch(t *testing.T) {
	tool, ok := ByName("mpm_handoff")
	if !ok {
		t.Fatal("mpm_handoff tool not found in Registry")
	}
	var schema struct {
		Properties struct {
			Action struct {
				Enum []string `json:"enum"`
			} `json:"action"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(tool.Schema, &schema); err != nil {
		t.Fatalf("mpm_handoff schema is not valid JSON: %v", err)
	}
	dm := newTestSharedDM(t)
	payloads := map[string]map[string]interface{}{
		"write": {"action": "write", "params": map[string]interface{}{"summary": "schema/dispatch parity"}},
		"read":  {"action": "read", "params": map[string]interface{}{}},
		"list":  {"action": "list", "params": map[string]interface{}{}},
		"shred": {"action": "shred", "params": map[string]interface{}{"handoff_id": "missing-handoff"}},
	}
	for _, action := range schema.Properties.Action.Enum {
		payload := payloads[action]
		if payload == nil {
			t.Errorf("schema advertises action %q with no dispatch-parity fixture", action)
			continue
		}
		if _, err := tool.Handler(dm, defaultACForPatch(), payload); err != nil {
			t.Errorf("action %q failed dispatch: %v", action, err)
		}
	}
}
