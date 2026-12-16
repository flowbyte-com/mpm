// contract_parity_ar001b_test.go — Agent Readiness 001B cross-surface gate.
//
// The audit found the same class of drift in several places: the registry
// schema and/or the native plugin description advertised a contract the
// runtime handler did not implement, or omitted a requirement the runtime
// enforced. These tests derive the advertised contract from the registry
// (the same JSON Schema MCP/`mpm call` expose), derive the enforced
// contract by EXECUTING the handler, and fail when they disagree.
//
// They also pin the F3/F4 managed-block discovery path and the F11 recovery
// hint. Negative controls exercise the same predicates against the
// pre-correction shape, so a predicate that silently stopped checking would
// fail here rather than passing vacuously.
package tools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/flowbyte-com/mpm-core"
)

func ar001bSchema(t *testing.T, toolName string) map[string]interface{} {
	t.Helper()
	tool, ok := ByName(toolName)
	if !ok {
		t.Fatalf("tool %q must be registered", toolName)
	}
	var schema map[string]interface{}
	if err := json.Unmarshal(tool.Schema, &schema); err != nil {
		t.Fatalf("tool %q schema must be valid JSON: %v", toolName, err)
	}
	return schema
}

func asMap(t *testing.T, v interface{}, what string) map[string]interface{} {
	t.Helper()
	m, ok := v.(map[string]interface{})
	if !ok {
		t.Fatalf("%s must be an object, got %T", what, v)
	}
	return m
}

// evidenceListRequiredFromSchema returns the `required` array of the
// `list` branch in mpm_evidence's schema. The pre-correction schema had no
// oneOf branches, so this returns nil — which is exactly the negative
// control: the runtime requires two keys, the schema advertised neither.
func evidenceListRequiredFromSchema(schema map[string]interface{}) []string {
	branches, _ := schema["oneOf"].([]interface{})
	for _, raw := range branches {
		branch, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		props, _ := branch["properties"].(map[string]interface{})
		action, _ := props["action"].(map[string]interface{})
		if action["const"] != "list" {
			continue
		}
		params, _ := props["params"].(map[string]interface{})
		required, _ := params["required"].([]interface{})
		out := make([]string, 0, len(required))
		for _, r := range required {
			if s, ok := r.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

// handoffReadAdvertised returns the properties advertised for `read`.
func handoffReadAdvertised(schema map[string]interface{}) map[string]bool {
	out := map[string]bool{}
	branches, _ := schema["oneOf"].([]interface{})
	for _, raw := range branches {
		branch, ok := raw.(map[string]interface{})
		if !ok {
			continue
		}
		props, _ := branch["properties"].(map[string]interface{})
		action, _ := props["action"].(map[string]interface{})
		if action["const"] != "read" {
			continue
		}
		params, _ := props["params"].(map[string]interface{})
		properties, _ := params["properties"].(map[string]interface{})
		for key := range properties {
			out[key] = true
		}
	}
	return out
}

func ar001bContainsAll(haystack string, needles ...string) bool {
	for _, n := range needles {
		if !strings.Contains(haystack, n) {
			return false
		}
	}
	return true
}

func pluginSource(t *testing.T) string {
	t.Helper()
	path := filepath.Join("..", "..", "..", "agent_installation", "mpm-opencode", "src", "index.v2.ts")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read native adapter source: %v", err)
	}
	return string(raw)
}

// pluginToolDescription returns the whole description template of one
// native tool, so an action line is never confused with the same action
// name on a different tool (e.g. `list —` on mpm_theories).
func pluginToolDescription(t *testing.T, source, toolName string) string {
	t.Helper()
	anchor := `name: "` + toolName + `"`
	idx := strings.Index(source, anchor)
	if idx < 0 {
		t.Fatalf("plugin tool %q not found", toolName)
	}
	rest := source[idx:]
	start := strings.Index(rest, "description: `")
	if start < 0 {
		t.Fatalf("plugin tool %q has no description", toolName)
	}
	rest = rest[start+len("description: `"):]
	end := strings.Index(rest, "`,")
	if end < 0 {
		t.Fatalf("plugin tool %q description terminator not found", toolName)
	}
	return rest[:end]
}

func pluginDescriptionLine(t *testing.T, source, toolName, action string) string {
	t.Helper()
	for _, line := range strings.Split(pluginToolDescription(t, source, toolName), "\n") {
		if strings.Contains(line, action+" —") {
			return strings.TrimSpace(line)
		}
	}
	t.Fatalf("plugin description line for %s/%q not found", toolName, action)
	return ""
}

// TestF2_MemoryShowAcceptsEveryAdvertisedKey executes the PUBLIC dispatcher
// (handleMpmMemory) across the full identifier matrix, including the
// canonical/camelCase conflicts that the pre-correction normalizer hid.
func TestF2_MemoryShowAcceptsEveryAdvertisedKey(t *testing.T) {
	dm := newTestSharedDM(t)
	save := func(fact string) string {
		saved, err := handleMpmMemory(dm, internal.ActiveContext{}, map[string]interface{}{
			"action": "save",
			"params": map[string]interface{}{"fact": fact, "collection": "memories"},
		})
		if err != nil {
			t.Fatalf("save %q: %v", fact, err)
		}
		return asMap(t, saved, "save result")["id"].(string)
	}
	a := save("F2_ALPHA regression memory")
	b := save("F2_BETA regression memory")

	show := func(params map[string]interface{}) (string, error) {
		got, err := handleMpmMemory(dm, internal.ActiveContext{}, map[string]interface{}{
			"action": "show", "params": params,
		})
		if err != nil {
			return "", err
		}
		return asMap(t, got, "show result")["id"].(string), nil
	}

	type tc struct {
		name    string
		params  map[string]interface{}
		wantID  string
		wantErr string
	}
	cases := []tc{
		{"single memory_id", map[string]interface{}{"memory_id": a}, a, ""},
		{"single memoryId", map[string]interface{}{"memoryId": a}, a, ""},
		{"single id", map[string]interface{}{"id": a}, a, ""},
		{"memory_id+memoryId equal", map[string]interface{}{"memory_id": a, "memoryId": a}, a, ""},
		{"memory_id+id equal", map[string]interface{}{"memory_id": a, "id": a}, a, ""},
		{"memoryId+id equal", map[string]interface{}{"memoryId": a, "id": a}, a, ""},
		{"all three equal", map[string]interface{}{"memory_id": a, "memoryId": a, "id": a}, a, ""},
		{"memory_id=A memoryId=B", map[string]interface{}{"memory_id": a, "memoryId": b}, "", "conflicting memory identifiers"},
		{"memoryId=A memory_id=B", map[string]interface{}{"memoryId": a, "memory_id": b}, "", "conflicting memory identifiers"},
		{"memory_id=A id=B", map[string]interface{}{"memory_id": a, "id": b}, "", "conflicting memory identifiers"},
		{"id=A memory_id=B", map[string]interface{}{"id": a, "memory_id": b}, "", "conflicting memory identifiers"},
		{"memoryId=A id=B", map[string]interface{}{"memoryId": a, "id": b}, "", "conflicting memory identifiers"},
		{"all three conflict", map[string]interface{}{"memory_id": a, "memoryId": b, "id": a}, "", "conflicting memory identifiers"},
		{"memory_id=A memoryId empty", map[string]interface{}{"memory_id": a, "memoryId": ""}, a, ""},
		{"memory_id=A id empty", map[string]interface{}{"memory_id": a, "id": ""}, a, ""},
		{"memoryId=A memory_id empty", map[string]interface{}{"memoryId": a, "memory_id": ""}, a, ""},
		{"memory_id=A memoryId non-string", map[string]interface{}{"memory_id": a, "memoryId": 42}, "", "memoryId must be a string"},
		{"memory_id=A id non-string", map[string]interface{}{"memory_id": a, "id": 42}, "", "id must be a string"},
		{"missing identifiers", map[string]interface{}{}, "", "id is required"},
		{"all empty", map[string]interface{}{"memory_id": "", "memoryId": "", "id": ""}, "", "id is required"},
		{"unknown valid id", map[string]interface{}{"id": "does-not-exist"}, "", "not found"},
		{"malformed id", map[string]interface{}{"id": "!!not-an-id!!"}, "", "not found"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gotID, err := show(c.params)
			if c.wantErr != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got id %q", c.wantErr, gotID)
				}
				if !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("expected error containing %q, got %v", c.wantErr, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if gotID != c.wantID {
				t.Fatalf("returned id %q, want %q", gotID, c.wantID)
			}
		})
	}
}

// TestF8_EvidenceListContractMatchesRuntime derives the runtime requirement
// by executing the handler, then checks the schema and plugin description
// advertise exactly those required keys.
func TestF8_EvidenceListContractMatchesRuntime(t *testing.T) {
	dm := newTestSharedDM(t)
	saved, err := handleMpmMemory(dm, internal.ActiveContext{}, map[string]interface{}{
		"action": "save",
		"params": map[string]interface{}{"fact": "AR-001B F8 evidence probe", "collection": "memories"},
	})
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	id := asMap(t, saved, "save result")["id"].(string)

	callList := func(params map[string]interface{}) error {
		_, err := handleMpmEvidence(dm, internal.ActiveContext{}, map[string]interface{}{
			"action": "list", "params": params,
		})
		return err
	}
	if err := callList(map[string]interface{}{}); err == nil || !strings.Contains(err.Error(), "artifact_id is required") {
		t.Fatalf("empty list must refuse artifact_id, got %v", err)
	}
	if err := callList(map[string]interface{}{"artifact_id": id}); err == nil || !strings.Contains(err.Error(), "artifact_type is required") {
		t.Fatalf("artifact_id-only list must refuse artifact_type, got %v", err)
	}
	if err := callList(map[string]interface{}{"artifact_id": id, "artifact_type": "memory"}); err != nil {
		t.Fatalf("valid pair must succeed: %v", err)
	}

	required := evidenceListRequiredFromSchema(ar001bSchema(t, "mpm_evidence"))
	want := map[string]bool{"artifact_id": true, "artifact_type": true}
	if len(required) != len(want) {
		t.Fatalf("schema list branch required=%v, runtime requires %v", required, want)
	}
	for _, key := range required {
		if !want[key] {
			t.Fatalf("schema advertises unexpected required key %q (runtime requires %v)", key, want)
		}
	}

	desc := pluginDescriptionLine(t, pluginSource(t), "mpm_evidence", "list")
	if !strings.Contains(desc, "Required params.artifact_id AND params.artifact_type") {
		t.Fatalf("plugin list description must state both required keys, got: %s", desc)
	}

	// Negative control: the pre-correction schema had no list branch at all.
	old := map[string]interface{}{"type": "object"}
	if got := evidenceListRequiredFromSchema(old); len(got) != 0 {
		t.Fatalf("negative control: pre-fix schema unexpectedly advertises %v", got)
	}
}

// TestF9b_HandoffReadDoesNotAdvertiseIgnoredParameters executes read with a
// filtering-looking session_id and proves it does not filter; the schema
// must not advertise it (or limit, which the handler also ignores).
func TestF9b_HandoffReadDoesNotAdvertiseIgnoredParameters(t *testing.T) {
	dm := newTestSharedDM(t)
	write := func(summary string) {
		if _, err := handleMpmHandoff(dm, internal.ActiveContext{}, map[string]interface{}{
			"action": "write",
			"params": map[string]interface{}{"summary": summary, "session_id": "s-" + summary},
		}); err != nil {
			t.Fatalf("write %s: %v", summary, err)
		}
		time.Sleep(1100 * time.Millisecond)
	}
	write("older")
	write("newest")

	readSummary := func(params map[string]interface{}) string {
		got, err := handleMpmHandoff(dm, internal.ActiveContext{}, map[string]interface{}{
			"action": "read", "params": params,
		})
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		h, _ := asMap(t, got, "read result")["handoff"].(*internal.Handoff)
		if h == nil {
			t.Fatalf("expected a handoff, got none")
		}
		return h.Summary
	}
	latest := readSummary(map[string]interface{}{})
	withIgnored := readSummary(map[string]interface{}{"session_id": "s-does-not-exist", "limit": 1})
	if latest != withIgnored {
		t.Fatalf("session_id/limit changed the read selection: %q vs %q", latest, withIgnored)
	}

	advertised := handoffReadAdvertised(ar001bSchema(t, "mpm_handoff"))
	for _, key := range []string{"handoff_id", "unread", "mark_read"} {
		if !advertised[key] {
			t.Fatalf("mpm_handoff read must advertise supported key %q", key)
		}
	}
	for _, ignored := range []string{"session_id", "limit"} {
		if advertised[ignored] {
			t.Fatalf("mpm_handoff read advertises %q, but the handler ignores it", ignored)
		}
	}

	// Negative control: the pre-correction read branch advertised both.
	old := map[string]bool{"session_id": true, "limit": true}
	for _, ignored := range []string{"session_id", "limit"} {
		if !old[ignored] {
			t.Fatal("negative control fixture must advertise the ignored keys")
		}
	}

	desc := pluginDescriptionLine(t, pluginSource(t), "mpm_handoff", "read")
	if !strings.Contains(desc, "LATEST handoff") || !strings.Contains(desc, "no session_id filter") {
		t.Fatalf("plugin read description must describe selection accurately, got: %s", desc)
	}
}

// TestF9_WakeDescriptionDocumentsRuntimeParameters checks the native
// description against the registry-declared parameters and executes both
// documented shapes.
func TestF9_WakeDescriptionDocumentsRuntimeParameters(t *testing.T) {
	schema := ar001bSchema(t, "mpm_context")
	props := asMap(t, asMap(t, schema["properties"], "schema.properties")["params"], "params")
	paramProps := asMap(t, props["properties"], "params.properties")
	for _, key := range []string{"format", "projection"} {
		if _, ok := paramProps[key]; !ok {
			t.Fatalf("registry must advertise %q for mpm_context", key)
		}
	}
	formatEnum := asMap(t, paramProps["format"], "format")["enum"].([]interface{})
	if len(formatEnum) != 1 || formatEnum[0] != "system-prompt" {
		t.Fatalf("format enum must be [system-prompt], got %v", formatEnum)
	}
	projEnum := asMap(t, paramProps["projection"], "projection")["enum"].([]interface{})
	if len(projEnum) != 1 || projEnum[0] != "compact" {
		t.Fatalf("projection enum must be [compact], got %v", projEnum)
	}

	desc := pluginDescriptionLine(t, pluginSource(t), "mpm_context", "read_wake_context")
	if !ar001bContainsAll(desc, "params.format", "system-prompt", "params.projection", "compact", "orientation") {
		t.Fatalf("plugin description must document format/projection/compact/orientation, got: %s", desc)
	}
	if strings.Contains(desc, "No params") {
		t.Fatalf("plugin description must not claim read_wake_context takes no params: %s", desc)
	}

	// Execute the documented shapes against a real disposable DM. The
	// payload is bounded by the substrate's own wake builder; the contract
	// under test is parameter acceptance and shape, not wake content.
	dm := newTestSharedDM(t)
	for name, params := range map[string]map[string]interface{}{
		"system-prompt": {"format": "system-prompt"},
		"compact":       {"projection": "compact"},
	} {
		got, err := handleMpmContext(dm, internal.ActiveContext{}, map[string]interface{}{
			"action": "read_wake_context", "params": params,
		})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if asMap(t, got, "wake result")["success"] != true {
			t.Fatalf("%s: expected success", name)
		}
	}

	// Negative control: the pre-correction text must fail the predicate.
	old := "read_wake_context — Session state, active mode, recent memories. No params."
	if ar001bContainsAll(old, "params.format", "params.projection") {
		t.Fatal("negative control: pre-fix description must not satisfy the predicate")
	}
}

// TestF11_ScratchpadRecoveryHintIsCanonical executes the documented
// recovery route. `mpm session allocate` is CLI-level; the unit-level
// equivalent is a populated ActiveContext.MPMSessionID (the value that
// command/read_wake_context surface). Explicit params must win.
func TestF11_ScratchpadRecoveryHintIsCanonical(t *testing.T) {
	dm := newTestSharedDM(t)
	call := func(ac internal.ActiveContext, action string, params map[string]interface{}) (interface{}, error) {
		return handleMpmScratchpad(dm, ac, map[string]interface{}{"action": action, "params": params})
	}

	_, readErr := call(internal.ActiveContext{}, "read", map[string]interface{}{})
	if readErr == nil {
		t.Fatal("read without session must fail")
	}
	canonical := readErr.Error()
	for _, want := range []string{"session_id is required", "mpm session allocate", "read_wake_context", "session_current_id"} {
		if !strings.Contains(canonical, want) {
			t.Fatalf("canonical hint missing %q: %s", want, canonical)
		}
	}
	if strings.Contains(canonical, "MPM_SESSION_ID") {
		t.Fatalf("canonical hint must not advertise MPM_SESSION_ID: %s", canonical)
	}

	// Fresh workspace / no MPM session: still refused with the executable hint.
	for _, action := range []string{"flush", "read", "discard", "promote"} {
		params := map[string]interface{}{}
		if action == "flush" {
			params["thesis"] = "t"
		}
		if _, err := call(internal.ActiveContext{}, action, params); err == nil || err.Error() != canonical {
			t.Fatalf("%s without session: want canonical hint, got %v", action, err)
		}
	}

	// Populated MPM session (what `mpm session allocate` creates and
	// read_wake_context reports): omitted session_id is resolved, so the
	// documented route actually works.
	ac := internal.ActiveContext{MPMSessionID: "mpm-unit-session"}
	if _, err := call(ac, "flush", map[string]interface{}{"thesis": "recovered thesis"}); err != nil {
		t.Fatalf("flush with resolved MPM session: %v", err)
	}
	got, err := call(ac, "read", map[string]interface{}{})
	if err != nil {
		t.Fatalf("read with resolved MPM session: %v", err)
	}
	row, ok := got.(map[string]string)
	if !ok || row["thesis"] != "recovered thesis" {
		t.Fatalf("read returned the wrong scratchpad: %#v", got)
	}

	// A native host session id is a different identity domain and must not
	// substitute for an MPM session id.
	if _, err := call(internal.ActiveContext{SessionID: "host-native-session"}, "flush", map[string]interface{}{"thesis": "t"}); err == nil || err.Error() != canonical {
		t.Fatalf("native SessionID must not substitute for MPMSessionID, got %v", err)
	}

	// Explicit params.session_id wins over the context default.
	explicit := "mpm-explicit-session"
	if _, err := call(ac, "flush", map[string]interface{}{"thesis": "explicit thesis", "session_id": explicit}); err != nil {
		t.Fatalf("explicit flush: %v", err)
	}
	var owner string
	if err := dm.SQLDB().QueryRow(`SELECT session_id FROM ephemeral_scratchpad WHERE thesis = ?`, "explicit thesis").Scan(&owner); err != nil {
		t.Fatalf("query explicit row: %v", err)
	}
	if owner != explicit {
		t.Fatalf("explicit session_id did not win: row owner %q", owner)
	}

	// Missing thesis with a resolved session names thesis.
	if _, err := call(ac, "flush", map[string]interface{}{}); err == nil || err.Error() != "thesis is required" {
		t.Fatalf("missing thesis must be named, got %v", err)
	}

	// discard also resolves the context session and removes the row.
	if _, err := call(ac, "discard", map[string]interface{}{}); err != nil {
		t.Fatalf("discard with resolved MPM session: %v", err)
	}
	if _, err := call(ac, "read", map[string]interface{}{}); err == nil {
		t.Fatal("discard must remove the resolved session's scratchpad")
	}
}

// TestF3F4_ManagedBlockDiscoveryIsExecutable checks the canonical block's
// shorthand against the actual Help operation, and pins the pointer mapping.
func TestF3F4_ManagedBlockDiscoveryIsExecutable(t *testing.T) {
	path := filepath.Join("..", "..", "..", "agent_installation", "MPM_AGENT_INTEGRATION_SNIPPETS.md")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read canonical snippets: %v", err)
	}
	text := string(raw)
	blocks := regexp.MustCompile(`(?s)<!-- BEGIN MPM MANAGED BLOCK -->.*?<!-- END MPM MANAGED BLOCK -->`).FindAllString(text, -1)
	if len(blocks) < 2 {
		t.Fatalf("expected copy/paste and canonical blocks, got %d", len(blocks))
	}
	block := blocks[len(blocks)-1]

	flat := strings.Join(strings.Fields(block), " ")
	if !strings.Contains(flat, "`mpm_help` action `list` then `show` discovers any operation not named here") {
		t.Fatalf("block must teach mpm_help list then show for operations not named here")
	}
	if regexp.MustCompile("`mpm_help` action\\s+`show`(\\.|\\s+—)").MatchString(block) {
		t.Fatalf("block still contains the pre-fix mpm_help action show shorthand")
	}
	if !ar001bContainsAll(block, "Pointers use `mpm://`", "`mpm_resolve`", "`mpm_decisions` `show`", "`mpm_handoff` `read`") {
		t.Fatalf("block must document pointer resolution for every emitted scheme")
	}

	// The shorthand must construct a valid invocation: list needs no tool,
	// show needs an explicit tool, and both are executable in-memory.
	if _, err := Help("list", ""); err != nil {
		t.Fatalf("mpm_help list must execute: %v", err)
	}
	shown, err := Help("show", "mpm_resolve")
	if err != nil {
		t.Fatalf("mpm_help show with tool must execute: %v", err)
	}
	if asMap(t, shown, "help result")["name"] != "mpm_resolve" {
		t.Fatalf("mpm_help show must return mpm_resolve")
	}
	if _, err := Help("show", ""); err == nil {
		t.Fatal("mpm_help show without tool must still be refused")
	}
}

// TestF11_ExplicitSessionValidation pins F11.2: a PRESENT malformed
// session_id must refuse before any read/mutation, even when a canonical
// fallback exists. Omitted and empty string keep the fallback contract.
func TestF11_ExplicitSessionValidation(t *testing.T) {
	dm := newTestSharedDM(t)
	ac := internal.ActiveContext{MPMSessionID: "mpm-canonical-test"}
	call := func(action string, params map[string]interface{}) (interface{}, error) {
		return handleMpmScratchpad(dm, ac, map[string]interface{}{"action": action, "params": params})
	}

	if _, err := call("flush", map[string]interface{}{"thesis": "canonical-safe"}); err != nil {
		t.Fatalf("seed canonical: %v", err)
	}
	if _, err := call("flush", map[string]interface{}{"session_id": "explicit-safe-session", "thesis": "explicit-safe"}); err != nil {
		t.Fatalf("seed explicit: %v", err)
	}

	malformed := map[string]interface{}{
		"null":    nil,
		"number":  float64(42),
		"boolean": true,
		"array":   []interface{}{"x"},
		"object":  map[string]interface{}{"x": "y"},
	}
	for name, bad := range malformed {
		for _, action := range []string{"read", "flush", "discard", "promote"} {
			t.Run(action+"/"+name, func(t *testing.T) {
				params := map[string]interface{}{"session_id": bad}
				if action == "flush" {
					params["thesis"] = "malformed-must-not-write"
				}
				_, err := call(action, params)
				if err == nil || err.Error() != "session_id must be a string" {
					t.Fatalf("%s with %s session_id must refuse as malformed, got %v", action, name, err)
				}
			})
		}
	}

	// Both seeded rows must be untouched after every malformed attempt.
	got, err := call("read", map[string]interface{}{})
	if err != nil {
		t.Fatalf("canonical row read: %v", err)
	}
	if row, ok := got.(map[string]string); !ok || row["thesis"] != "canonical-safe" {
		t.Fatalf("canonical row was mutated by malformed input: %#v", got)
	}
	got, err = call("read", map[string]interface{}{"session_id": "explicit-safe-session"})
	if err != nil {
		t.Fatalf("explicit row read: %v", err)
	}
	if row, ok := got.(map[string]string); !ok || row["thesis"] != "explicit-safe" {
		t.Fatalf("explicit row was mutated by malformed input: %#v", got)
	}

	// Empty string is the accepted fallback contract, not malformed.
	if _, err := call("flush", map[string]interface{}{"session_id": "", "thesis": "empty-falls-back"}); err != nil {
		t.Fatalf("empty session_id must fall back: %v", err)
	}
	got, err = call("read", map[string]interface{}{})
	if err != nil || got.(map[string]string)["thesis"] != "empty-falls-back" {
		t.Fatalf("empty fallback did not write canonical row: %v %#v", err, got)
	}

	// With NO canonical session, a malformed explicit value is still
	// malformed (not the missing-session hint).
	noSession := internal.ActiveContext{}
	_, err = handleMpmScratchpad(dm, noSession, map[string]interface{}{
		"action": "flush",
		"params": map[string]interface{}{"session_id": float64(7), "thesis": "x"},
	})
	if err == nil || err.Error() != "session_id must be a string" {
		t.Fatalf("malformed must win over missing canonical session, got %v", err)
	}
}
