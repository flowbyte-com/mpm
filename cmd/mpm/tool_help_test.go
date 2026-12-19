// cmd/mpm/tool_help_test.go — regression coverage for `mpm help <tool>`.
//
// Pins the W-007 + W-009 contract: the action enum and the top-level
// required-parameter list are extracted from the same JSON Schema the
// runtime dispatcher uses, so they cannot drift.
package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/flowbyte-com/mpm-core/tools"
)

// TestExtractActionEnum_ValidSchema proves the action enum is read
// from the `properties.action.enum` path of the schema.
func TestExtractActionEnum_ValidSchema(t *testing.T) {
	schema := json.RawMessage(`{
		"type": "object",
		"properties": {
			"action": {
				"type": "string",
				"enum": ["save", "query", "shred"]
			}
		}
	}`)
	got := extractActionEnum(schema)
	want := []string{"save", "query", "shred"}
	if !equalStrings(got, want) {
		t.Errorf("extractActionEnum()=%v, want %v", got, want)
	}
}

// TestExtractActionEnum_MissingAction covers the absence-of-action case
// (some tools might not have an action field at all). Must return nil
// — callers fall back to "no actions declared".
func TestExtractActionEnum_MissingAction(t *testing.T) {
	schema := json.RawMessage(`{"type":"object","properties":{"query":{"type":"string"}}}`)
	if got := extractActionEnum(schema); got != nil {
		t.Errorf("extractActionEnum(missing)=%v, want nil", got)
	}
}

// TestExtractActionEnum_Malformed covers the malformed-schema case.
// Must return nil rather than panicking.
func TestExtractActionEnum_Malformed(t *testing.T) {
	schema := json.RawMessage(`{not valid json`)
	if got := extractActionEnum(schema); got != nil {
		t.Errorf("extractActionEnum(malformed)=%v, want nil", got)
	}
}

// TestExtractRequired verifies the `required` top-level field is
// surfaced as a list of names.
func TestExtractRequired(t *testing.T) {
	schema := json.RawMessage(`{
		"type":"object",
		"required":["action","params"],
		"properties":{"action":{"type":"string"},"params":{"type":"object"}}
	}`)
	got := extractRequired(schema)
	want := []string{"action", "params"}
	if !equalStrings(got, want) {
		t.Errorf("extractRequired()=%v, want %v", got, want)
	}
}

// TestExtractProperties_MarksRequired proves the Required flag is set
// only on properties named in the top-level required array.
func TestExtractProperties_MarksRequired(t *testing.T) {
	schema := json.RawMessage(`{
		"type":"object",
		"required":["action"],
		"properties":{
			"action":{"type":"string","description":"verb to invoke"},
			"limit":{"type":"integer","default":10,"description":"max rows"}
		}
	}`)
	props := extractProperties(schema)
	if props == nil {
		t.Fatal("extractProperties() returned nil")
	}
	if !props["action"].Required {
		t.Error("action should be Required=true")
	}
	if props["limit"].Required {
		t.Error("limit should be Required=false")
	}
	if props["action"].Type != "string" {
		t.Errorf("action.Type=%q, want string", props["action"].Type)
	}
	if props["limit"].Type != "integer" {
		t.Errorf("limit.Type=%q, want integer", props["limit"].Type)
	}
	if props["limit"].Default != "10" {
		t.Errorf("limit.Default=%q, want 10", props["limit"].Default)
	}
	if !strings.Contains(props["limit"].Description, "max rows") {
		t.Errorf("limit.Description=%q, missing 'max rows'", props["limit"].Description)
	}
}

// TestExtractProperties_HandlesEnumConstraints proves enums are
// surfaced so `mpm help` can render them inline.
func TestExtractProperties_HandlesEnumConstraints(t *testing.T) {
	schema := json.RawMessage(`{
		"type":"object",
		"properties":{
			"scope":{"type":"string","enum":["local","all","shared"]}
		}
	}`)
	props := extractProperties(schema)
	if got := props["scope"].EnumValues; !equalStrings(got, []string{"local", "all", "shared"}) {
		t.Errorf("scope.EnumValues=%v, want [local all shared]", got)
	}
}

// TestSchemaType_StringAndArray exercises the JSON Schema allowance
// for `type` to be either a single string or a list. We collapse to
// the first non-null entry.
func TestSchemaType_StringAndArray(t *testing.T) {
	if got := schemaType("string"); got != "string" {
		t.Errorf("schemaType(string)=%q, want string", got)
	}
	if got := schemaType([]interface{}{"string", "null"}); got != "string" {
		t.Errorf("schemaType([string,null])=%q, want string", got)
	}
	if got := schemaType([]interface{}{"null", "integer"}); got != "integer" {
		t.Errorf("schemaType([null,integer])=%q, want integer", got)
	}
	if got := schemaType(nil); got != "any" {
		t.Errorf("schemaType(nil)=%q, want any", got)
	}
}

// TestFormatDefault_EmptyForAbsent proves the empty-string sentinel
// is returned so callers can suppress the field in output.
func TestFormatDefault_EmptyForAbsent(t *testing.T) {
	if got := formatDefault(nil); got != "" {
		t.Errorf("formatDefault(nil)=%q, want empty", got)
	}
	if got := formatDefault(""); got != "" {
		t.Errorf("formatDefault(empty string)=%q, want empty", got)
	}
	if got := formatDefault(float64(10)); got != "10" {
		t.Errorf("formatDefault(10)=%q, want 10", got)
	}
}

// equalStrings is a tiny helper so we don't pull in reflect.DeepEqual
// just for this.
func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// TestExtractActionBranches_MpmHandoff verifies that discovery reads the
// action-specific shapes from the registered schema, not a parallel list.
func TestExtractActionBranches_MpmHandoff(t *testing.T) {
	tool, ok := tools.ByName("mpm_handoff")
	if !ok {
		t.Fatal("mpm_handoff not in registry")
	}
	branches := extractActionBranches(tool.Schema)
	if len(branches) != 4 {
		t.Fatalf("extractActionBranches returned %d branches, want 4", len(branches))
	}
	byName := map[string]actionDoc{}
	for _, b := range branches {
		byName[b.Name] = b
	}
	write, ok := byName["write"]
	if !ok {
		t.Fatal("write branch missing")
	}
	if write.Effect != "state-changing" {
		t.Errorf("write effect = %q, want state-changing", write.Effect)
	}
	if !write.ParamsRequired {
		t.Error("write params should be required")
	}
	if len(write.Examples) == 0 {
		t.Error("write branch has no examples")
	}
	fields := map[string]paramDoc{}
	for _, p := range write.Params {
		fields[p.Name] = p
	}
	if !fields["summary"].Required || fields["summary"].Type != "string" {
		t.Errorf("summary doc = %+v, want required string", fields["summary"])
	}
	for _, optional := range []string{"session_id", "state", "commitments", "open_questions"} {
		p, ok := fields[optional]
		if !ok {
			t.Errorf("write branch missing param %q", optional)
			continue
		}
		if p.Required {
			t.Errorf("write param %q should be optional", optional)
		}
	}
	if fields["state"].Default != "clean" || len(fields["state"].EnumValues) != 4 {
		t.Errorf("state doc = %+v, want default clean and 4 enum values", fields["state"])
	}
	if fields["commitments"].Type != "array<string>" {
		t.Errorf("commitments type = %q, want array<string>", fields["commitments"].Type)
	}
	if fields["open_questions"].Type != "array<string>" {
		t.Errorf("open_questions type = %q, want array<string>", fields["open_questions"].Type)
	}
}

// TestRenderToolHelp_MpmHandoffActionable pins the human/CLI discovery page
// content: action-specific requirements, accepted enum values, effect
// distinction, valid example and the read-only discovery boundary.
func TestRenderToolHelp_MpmHandoffActionable(t *testing.T) {
	tool, ok := tools.ByName("mpm_handoff")
	if !ok {
		t.Fatal("mpm_handoff not in registry")
	}
	out := renderToolHelp(tool)
	for _, want := range []string{
		"mpm call mpm_handoff --help",
		"write [state-changing]",
		"read [read-only by default; state-changing with mark_read=true]",
		"list [read-only]",
		"shred [state-changing]",
		"Required in params: summary",
		"session_id",
		"commitments",
		"open_questions",
		"default=clean",
		"enum=clean|crashed|interrupted|force_end",
		"array<string>",
		`"action":"write"`,
		"Discovery is read-only",
		"grants no authority",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("tool help missing %q\n%s", want, out)
		}
	}
	// Every printed example must be valid JSON in the canonical envelope.
	for _, line := range strings.Split(out, "\n") {
		trimmed := strings.TrimSpace(line)
		if !strings.HasPrefix(trimmed, "mpm call mpm_handoff --payload ") {
			continue
		}
		quoted := strings.TrimPrefix(trimmed, "mpm call mpm_handoff --payload ")
		if quoted == "'<json>'" {
			continue
		}
		if len(quoted) < 2 || quoted[0] != '\'' || quoted[len(quoted)-1] != '\'' {
			t.Errorf("example is not shell-single-quoted: %s", trimmed)
			continue
		}
		payload := strings.ReplaceAll(quoted[1:len(quoted)-1], `'\''`, `'`)
		var env map[string]interface{}
		if err := json.Unmarshal([]byte(payload), &env); err != nil {
			t.Errorf("example payload is not valid JSON: %v\n%s", err, payload)
		}
		if env["action"] == nil {
			t.Errorf("example payload has no action: %s", payload)
		}
	}
}

// TestExtractActionBranches_MpmEvidenceCombinesBaseParams pins the issue
// #310 F3 renderer fix: mpm_evidence actions declare only required names
// on their params while the field definitions live in the shared
// top-level params.properties. The branch must combine both instead of
// printing "(no action-specific params declared)".
func TestExtractActionBranches_MpmEvidenceCombinesBaseParams(t *testing.T) {
	tool, ok := tools.ByName("mpm_evidence")
	if !ok {
		t.Fatal("mpm_evidence not in registry")
	}
	branches := extractActionBranches(tool.Schema)
	if len(branches) != 3 {
		t.Fatalf("extractActionBranches returned %d branches, want 3", len(branches))
	}
	byName := map[string]actionDoc{}
	for _, b := range branches {
		byName[b.Name] = b
	}
	add, ok := byName["add"]
	if !ok {
		t.Fatal("add branch missing")
	}
	if !equalStrings(add.RequiredNames, []string{"artifact_id", "type", "source_group", "created_by"}) {
		t.Errorf("add RequiredNames = %v", add.RequiredNames)
	}
	addFields := map[string]paramDoc{}
	for _, p := range add.Params {
		addFields[p.Name] = p
	}
	for _, req := range []string{"artifact_id", "type", "source_group", "created_by"} {
		p, ok := addFields[req]
		if !ok {
			t.Errorf("add missing required field %q", req)
			continue
		}
		if !p.Required {
			t.Errorf("add field %q should be required", req)
		}
	}
	// Base params properties supply the field docs/types, including
	// optional fields and enums.
	if p := addFields["source_group"]; p.Type != "string" || len(p.EnumValues) == 0 || p.Description == "" {
		t.Errorf("add source_group doc = %+v, want string enum with description from base params", p)
	}
	if p, ok := addFields["strength"]; !ok || p.Required {
		t.Errorf("add optional base field strength = %+v (present=%v), want optional number", p, ok)
	}

	list, ok := byName["list"]
	if !ok {
		t.Fatal("list branch missing")
	}
	if !equalStrings(list.RequiredNames, []string{"artifact_id", "artifact_type"}) {
		t.Errorf("list RequiredNames = %v", list.RequiredNames)
	}
	listFields := map[string]paramDoc{}
	for _, p := range list.Params {
		listFields[p.Name] = p
	}
	for _, req := range []string{"artifact_id", "artifact_type"} {
		if p, ok := listFields[req]; !ok || !p.Required {
			t.Errorf("list field %q missing or not required: %+v", req, p)
		}
	}

	sg, ok := byName["source_groups"]
	if !ok {
		t.Fatal("source_groups branch missing")
	}
	if len(sg.RequiredNames) != 0 {
		t.Errorf("source_groups RequiredNames = %v, want none", sg.RequiredNames)
	}
}

// TestRenderToolHelp_MpmEvidenceActionable pins the human-readable page
// for required-only branches.
func TestRenderToolHelp_MpmEvidenceActionable(t *testing.T) {
	tool, ok := tools.ByName("mpm_evidence")
	if !ok {
		t.Fatal("mpm_evidence not in registry")
	}
	out := renderToolHelp(tool)
	for _, want := range []string{
		"add",
		"list",
		"source_groups",
		"artifact_id",
		"artifact_type",
		"source_group",
		"created_by",
		"strength",
		"Required in params: artifact_id, type, source_group, created_by",
		"Required in params: artifact_id, artifact_type",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("mpm_evidence help missing %q\n%s", want, out)
		}
	}
	// The add/list sections must not claim no params are declared.
	if strings.Count(out, "(no action-specific params declared)") > 0 {
		t.Errorf("mpm_evidence help falsely claims a branch has no action-specific params\n%s", out)
	}
}

// TestRenderToolHelp_MpmTheoriesNestedParamsOneOf pins the issue #310 F3
// nested params.oneOf rendering (mpm_theories declares its per-shape
// fields under params.oneOf rather than top-level action oneOf).
func TestRenderToolHelp_MpmTheoriesNestedParamsOneOf(t *testing.T) {
	tool, ok := tools.ByName("mpm_theories")
	if !ok {
		t.Fatal("mpm_theories not in registry")
	}
	out := renderToolHelp(tool)
	for _, want := range []string{
		"oneOf[1]:",
		"required: hypothesis",
		"hypothesis",
		"validation_criteria",
		"oneOf[2]:",
		"required: conclusion",
		"conclusion",
		"winner_id",
		"theoryId",
		"source_type",
		"At least one outcome is required",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("mpm_theories help missing %q\n%s", want, out)
		}
	}
}

// TestRenderToolHelp_SystemAndWorkBranchesPreserved guards the existing
// top-level action branch rendering for representative aggregators
// (F3: preserve system/work and handoff discovery).
func TestRenderToolHelp_SystemAndWorkBranchesPreserved(t *testing.T) {
	cases := []struct {
		tool string
		want []string
	}{
		{
			tool: "mpm_system",
			want: []string{
				"Action-specific input:",
				"gc_run",
				"aggressive",
				"default=true",
				"max_age_hours",
				"query_audit_log",
			},
		},
		{
			tool: "mpm_work",
			want: []string{
				"Action-specific input:",
				"create",
				"title",
				"Required in params: title",
				"work_id",
				"enum=open|done|cancelled|all",
				"resolve_contradiction",
			},
		},
	}
	for _, tc := range cases {
		tool, ok := tools.ByName(tc.tool)
		if !ok {
			t.Fatalf("%s not in registry", tc.tool)
		}
		out := renderToolHelp(tool)
		for _, want := range tc.want {
			if !strings.Contains(out, want) {
				t.Errorf("%s help missing %q\n%s", tc.tool, want, out)
			}
		}
	}
}
